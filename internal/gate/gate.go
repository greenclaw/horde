package gate

// Gate: `horde gate <task dir>` runs the steps between an executor's claim and the lead's ship: acceptance, then
// either the opus risk list (written and sent to the executor) or, once the executor has answered it, one headless
// reviewer per kind the brief names, recorded on the accepted head; every finding of those reports goes back to the
// executor as the next fix round, until every kind is clean or an exception needs the lead (exit 3). It changes no
// report and ships nothing. Anything it could not finish writes no record and ends in exit 2.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"

	_ "embed"
)

//go:embed templates/risk.md
var riskTmpl string

//go:embed templates/review.md
var reviewTmpl string

// reviewSchema is the JSON schema a reviewer run answers through (measured in issue 195: SGR-H1); claude gets it inline.
//
//go:embed templates/review.schema.json
var reviewSchema string

// claimAgain ends the instructions of every risk list and round: only that line is a claim (hooks.completionClaim).
const claimAgain = "claim completion again with the line `Report: <path to report.json>`"

// rerunChanged tells an executor to skip a passed Done-when command when no commit since can change its result.
const rerunChanged = "run again every Done-when command whose result a commit since its last passed run can change (no commit since: none)"

const (
	gateUsage  = "usage: horde gate [--reviewer-model sonnet|opus] <task dir> | --risk-delivered <task dir> | --record <check> <task dir> pass|fail <file> --started <sha>"
	riskName   = "risk-check.md"
	RiskHeader = "# Risk list: a self-check, not a fix round\n\n" +
		"Answer every item below in report.json as a decisions_made or deviations entry: fixed (with the commit), or not a\n" +
		"defect (with the reason). Then commit what you changed, " + rerunChanged + " and " + claimAgain + ". This is not a\n" +
		"fix round.\n\n"
)

// variables so that a test can shorten them
var (
	riskTimeout   = 10 * time.Minute
	ReviewTimeout = 20 * time.Minute
)

var RenameFile = os.Rename // a test makes it fail

// gateRun is one run on one accepted claim.
type gateRun struct {
	dir, tree, base, head, mode string
	branch                      string // the brief's Base branch, "" when it names none
	standard                    string
	regen                       repo.Regenerable // the profile's, for the reviewer's prompt
	globs                       []string         // the profile's Post-accept paths: a review whose later commits touch only these is carried over
	allow, deny                 []string         // the tool rules of every agent
	stdout, stderr              io.Writer
	ctx                         context.Context // cancelled by SIGINT, SIGTERM or SIGHUP: every agent's group is killed
	mu                          sync.Mutex      // reviewers print and record from their own goroutines
	startOnce                   sync.Once
	start                       string // the start of every task range, rangeStart's
	effOnce                     sync.Once
	eff                         *effBase        // the brief's Base branch as origin holds it, baseBranch's
	sentNote                    string          // appended to the "sent" line of a delivered round: what the lead still owns
	claimed                     string          // the stop check's head; head moves off it only to a regeneration's merge or a postTo tip
	regenTo                     string          // the merge an earlier run's regeneration made from the claimed head (regen.json), "" when none
	postTo                      string          // the tip the lead's Post-accept-only commits moved the tree to from the claimed head, "" when none
	mergeNote                   string          // put before a merge round's line: why the gate's regeneration failed
	baseCarry                   map[string]bool // baseMergeCarry's answer per review head, once per run
}

func RunGate(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	repo.KeepAwake()
	if len(args) > 0 && args[0] == "--record" {
		return runRecord(args[1:], stdout, stderr)
	}
	model, delivered := "sonnet", false
	var tasks []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--risk-delivered":
			delivered = true
		case a == "--reviewer-model" && i+1 < len(args):
			i++
			model = args[i]
		case strings.HasPrefix(a, "-"):
			fmt.Fprintln(stderr, gateUsage)
			return 64
		default:
			tasks = append(tasks, a)
		}
	}
	if len(tasks) != 1 || model != "sonnet" && model != "opus" {
		fmt.Fprintln(stderr, gateUsage)
		return 64
	}
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: gate: "+format+"\n", a...)
		return 1
	}
	dir, err := report.ResolveTask(tasks[0])
	if err != nil {
		return refuse("%v", err)
	}
	// The kernel drops the lock when the process dies, so it never goes stale; horde take's helper waits, this one must not.
	lock, err := os.OpenFile(filepath.Join(dir, "gate.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return refuse("%v", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
		fmt.Fprintf(stdout, "a gate is already running for %s\n", filepath.Base(dir))
		return 1
	} else if err != nil {
		return refuse("lock: %v", err)
	}
	if delivered {
		return riskDeliveredByLead(dir, stdout, stderr)
	}

	eff := newEffBase(dir, func(line string) { fmt.Fprintln(stdout, line) })
	var claimTree claimTreeCheck
	preSC, preErr := report.ReadStopCheck(dir)
	preOK := preErr == nil && preSC.OK && !preSC.GaveUp && !preSC.Dirty && preSC.Head != "" && preSC.Tree != "" &&
		preSC.ReportSHA256 != "" && preSC.ReportSHA256 == report.FileSum(filepath.Join(dir, "report.json"))
	if preOK {
		claimTree = checkClaimTree(dir, preSC, eff.resolve)
	}
	// Whether the tree moved since the claim is checkClaimTree's question, stricter than `report check --accept`.
	sc, code := report.Accept(dir, stdout)
	if code != 0 {
		return 1
	}
	switch {
	case sc.Dirty:
		fmt.Fprintln(stdout, "commit first: the stop check saw uncommitted changes")
		return 1
	case sc.Head == "" || sc.Tree == "":
		return refuse("stop-check.json names no head or no tree; the executor must claim completion again")
	case preOK && (sc.Head != preSC.Head || sc.Tree != preSC.Tree || sc.ReportSHA256 != preSC.ReportSHA256 || sc.CheckedAt != preSC.CheckedAt):
		return refuse("stop-check.json changed during acceptance; run horde gate again")
	case !preOK:
		claimTree = checkClaimTree(dir, sc, eff.resolve)
	}
	if claimTree.treeErr != nil {
		if claimTree.profileErr != nil {
			return refuse("%v; Post-accept commits cannot be told apart: %v", claimTree.treeErr, claimTree.profileErr)
		}
		if claimTree.postTo == "" {
			switch {
			case errors.Is(claimTree.regenErr, errBaseUnresolved):
				return refuse("%v (regen.json: %s); run horde gate again once origin can be read", claimTree.treeErr, repo.OneLine(claimTree.regenErr.Error(), 200))
			case claimTree.regenErr != nil:
				return refuse("%v (regen.json: %s); the executor must claim completion again", claimTree.treeErr, repo.OneLine(claimTree.regenErr.Error(), 200))
			case claimTree.regenTo == "":
				return refuse("%v; the executor must claim completion again", claimTree.treeErr)
			}
		}
	}
	regenTo, postTo := claimTree.regenTo, claimTree.postTo
	if preOK {
		// Re-check that the tree is still clean at the proven head after report.Accept ran.
		want := sc.Head
		if regenTo != "" {
			want = regenTo
		} else if postTo != "" {
			want = postTo
		}
		if err := treeAt(sc.Tree, want); err != nil {
			return refuse("the tree changed during acceptance: %v; run horde gate again", err)
		}
	}
	briefPath := filepath.Join(dir, "brief.md")
	brief, err := report.ParseBrief(briefPath)
	if err != nil {
		return refuse("%v", err)
	}
	if brief.Base == "" {
		return refuse("the brief names no \"Base: <branch> @ <commit>\"")
	}
	kinds, err := requiredReviewKinds(dir)
	if err != nil {
		return refuse("%v", err)
	}
	// The agents run in process groups of their own, out of reach of the terminal's Ctrl-C: horde kills them itself.
	// A closed stdout/stderr pipe must not kill horde by SIGPIPE while agents run on: catching SIGPIPE via signal.Notify
	// (never signal.Ignore, which child processes inherit across exec) makes Go's epipecheck return EPIPE instead of
	// terminating, and pipeWriter cancels ctx on EPIPE from stdout/stderr alone so a child's broken stdin pipe never
	// aborts the gate.
	if !signal.Ignored(syscall.SIGPIPE) {
		pipeSig := make(chan os.Signal, 1)
		signal.Notify(pipeSig, syscall.SIGPIPE)
		defer signal.Stop(pipeSig)
	}
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	ctx, cancel := context.WithCancel(sigCtx)
	defer cancel()
	ps := &pipeState{cancel: cancel, stderr: stderr}
	stdout, stderr = pipeWriter{w: stdout, state: ps}, pipeWriter{w: stderr, state: ps, lock: true}
	g := &gateRun{dir: dir, tree: sc.Tree, base: brief.Base, head: sc.Head, claimed: sc.Head, regenTo: regenTo, postTo: postTo, stdout: stdout, stderr: stderr, ctx: ctx, eff: eff}
	if regenTo != "" {
		g.head = regenTo // every phase reads the tree, which is at the merge; the claimed head's reviews carry to it (carries)
	}
	if postTo != "" {
		g.head = postTo // every phase reads the tree, which is at the tip; the claimed head's reviews carry to it (carries)
	}
	text, err := os.ReadFile(briefPath)
	if err != nil {
		return refuse("%v", err)
	}
	if m := report.ModeRe.FindSubmatch(text); m != nil {
		g.mode = string(m[1])
	}
	header, _, _ := bytes.Cut(text, []byte("\n## ")) // only the header names the branch, as in ship and done
	if m := report.BaseBranchRe.FindSubmatch(header); m != nil {
		g.branch = string(m[1])
	}
	profile, err := os.ReadFile(filepath.Join(dir, "..", "..", "profile.md"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return refuse("%v", err)
	}
	g.allow, g.deny = toolRules(g.tree)
	g.standard = profileStandard(profile)
	g.globs = repo.ParsePostAcceptPaths(profile)
	g.regen, _ = repo.ParseRegenerable(profile) // only for the prompt; a bad value is named where the gate would regenerate

	rows, bad, err := deliveredRows(dir)
	if err != nil {
		return refuse("%v", err)
	}
	if bad > 0 {
		fmt.Fprintf(stdout, "sends.jsonl: %d unreadable row(s) skipped\n", bad)
	}
	var risk sentRow // the last proven delivery, else the last possible one: an unproven resend does not undo a proven one
	for _, r := range rows {
		if filepath.Base(r.File) == riskName && (r.Proven() || !risk.Proven()) {
			risk = r
		}
	}
	if risk.at.IsZero() && bad > 0 { // one of them may be the delivery: never send the list twice
		fmt.Fprintf(stdout, "risk list: failed (sends.jsonl has %d unreadable row(s), one may be its delivery; repair or remove them)\ngate: incomplete (risk list: sends.jsonl unreadable)\n", bad)
		return 2
	}
	if risk.at.IsZero() {
		fmt.Fprintf(stdout, "gate: phase risk list, head %.7s\n", g.head)
		return g.riskPhase()
	}
	claimed, err := time.Parse(time.RFC3339Nano, sc.CheckedAt)
	if err != nil {
		return refuse("stop-check.json has no readable checked_at; the executor must claim completion again")
	}
	answers := func(r sentRow) bool {
		// A mailbox letter that exists on disk and is still untaken has not been read yet: a claim never answers it.
		// Missing (e.g. pruned >7d after read) or unreadable letters fall back to the timestamp rule.
		if mail.IsMailID(r.SendID) && mail.IsUntaken(r.SendID) {
			return false
		}
		return claimed.Truncate(time.Second).After(r.at) // a send row has whole seconds
	}
	if !answers(risk) {
		if !risk.Proven() { // it may never arrive: waiting would never end
			return g.lead("risk list delivery unproven: look, then send it again with horde send")
		}
		fmt.Fprintln(stdout, "waiting for the executor's answers to the risk list\nrisk list: waiting for answers\ngate: waiting")
		return 0
	}
	if r, ok := lastRound(rows); ok {
		n := executor.FixRoundFile.FindStringSubmatch(filepath.Base(r.File))[1]
		switch {
		case answers(r) && (r.Proven() || r.Head != "" && r.Head != g.head && r.Head != g.claimed):
		case answers(r): // without a commit nothing shows that the executor saw the round
			return g.lead("fix round " + n + " delivery unproven and the claim shows no commit since the send: read the executor's answers; send the round again with horde send only when it is not in its transcript")
		case !r.Proven(): // it may never arrive: waiting would never end
			return g.lead("fix round " + n + " delivery unproven: look, then send it again with horde send")
		default:
			fmt.Fprintf(stdout, "waiting for the executor's answers to %s\ngate: waiting for the fix round\n", filepath.Base(r.File))
			return 0
		}
	}
	fmt.Fprintf(stdout, "gate: phase review, head %.7s\n", g.head)
	return g.reviewPhase(kinds, model, rows, bad)
}

// pipeState cancels the gate's context and prints one notice to unwrapped stderr on the first EPIPE from stdout/stderr.
type pipeState struct {
	cancel context.CancelFunc
	once   sync.Once
	mu     sync.Mutex
	stderr io.Writer
}

func (s *pipeState) onPipe() {
	s.once.Do(func() {
		if s.stderr != nil {
			s.mu.Lock()
			_, _ = fmt.Fprintln(s.stderr, "horde: gate: output pipe closed, stopping")
			s.mu.Unlock()
		}
		s.cancel()
	})
}

// pipeWriter wraps stdout or stderr so an EPIPE triggers pipeState.onPipe.
type pipeWriter struct {
	w     io.Writer
	state *pipeState
	lock  bool // true for stderr, which shares state.stderr
}

func (p pipeWriter) Write(b []byte) (int, error) {
	if p.lock {
		p.state.mu.Lock()
	}
	n, err := p.w.Write(b)
	if p.lock {
		p.state.mu.Unlock()
	}
	if errors.Is(err, syscall.EPIPE) {
		p.state.onPipe()
	}
	return n, err
}

// treeAt says why tree is not exactly head (committed, no tracked change, no untracked file), or nil. Every agent of a run reads the tree,
// so it is checked before the first agent and again before each answer is kept.
func treeAt(tree, head string) error {
	at, err := repo.GitOut("-C", tree, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if at != head {
		return fmt.Errorf("the tree %s moved from the accepted head %.7s to %.7s", tree, head, at)
	}
	st, err := repo.GitOut("-C", tree, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return err
	}
	if st != "" {
		return fmt.Errorf("the tree %s has uncommitted changes to tracked files or untracked files", tree)
	}
	return nil
}

// claimTreeCheck is checkClaimTree's result for the executor's tree against a stop check's head.
type claimTreeCheck struct {
	postTo, regenTo               string
	treeErr, profileErr, regenErr error
}

// checkClaimTree checks whether sc.Tree is still clean at sc.Head, or moved to a Post-accept-only tip (postAcceptTip)
// or the gate's own regeneration merge (regenHead, regen.json). An unreadable profile cannot tell Post-accept commits
// apart and is returned as profileErr.
func checkClaimTree(dir string, sc report.StopCheck, base func() repo.Base) claimTreeCheck {
	var c claimTreeCheck
	if c.treeErr = treeAt(sc.Tree, sc.Head); c.treeErr == nil {
		return c
	}
	// a lead's horde commit of Post-accept paths moved the clean tree on from the claimed head; the claim stands for
	// that tip (repo.PostAcceptOnly, as horde ship's PostAcceptRefusal). An unreadable profile cannot tell such
	// commits apart, and a new claim would not help: named here, while an unmoved tree keeps the refusal below.
	profile, perr := os.ReadFile(filepath.Join(dir, "..", "..", "profile.md"))
	if perr != nil && !errors.Is(perr, os.ErrNotExist) {
		c.profileErr = perr
		return c
	}
	if c.postTo = postAcceptTip(sc, repo.ParsePostAcceptPaths(profile)); c.postTo == "" {
		// else a regeneration moved the tree to its merge; the claim stands for it (regen.json, repo.RegenMerged)
		c.regenTo, c.regenErr = regenHead(dir, sc, base)
	}
	return c
}

// postAcceptTip is the tree's HEAD when the tree is clean and every commit from the claimed head to it is a non-merge
// touching only the profile's Post-accept paths (repo.PostAcceptOnly); "" otherwise.
func postAcceptTip(sc report.StopCheck, globs []string) string {
	at, err := repo.GitOut("-C", sc.Tree, "rev-parse", "HEAD")
	if err != nil || at == sc.Head {
		return ""
	}
	if st, err := repo.GitOut("-C", sc.Tree, "status", "--porcelain", "--untracked-files=normal"); err != nil || st != "" {
		return ""
	}
	if !repo.PostAcceptOnly(sc.Tree, sc.Head, at, globs) {
		return ""
	}
	return at
}

// changedFiles is the files changed from rangeStart to the head, one per line, as the risk agent and the
// dev-review-gate call get them.
func (g *gateRun) changedFiles() (string, error) {
	return repo.GitOut("-C", g.tree, "diff", "--name-only", g.rangeStart()+".."+g.head)
}

// rangeFetchTimeout bounds the fetch of rangeStart; a variable so that a test can shorten it.
var rangeFetchTimeout = time.Minute

// rangeStart is the start of every task range the gate uses (the changed files, the risk agent's and the reviewers'
// diffs, the dev-review-gate files), found once per run: the merge-base of the head with origin's base branch,
// fetched as the base check fetches it, so a newer base the executor merged in is not read as the task's change
// (feedback 2026-12-10). Without that (no origin remote, a failed fetch, no merge-base) the merge-base with the local
// base branch, else the brief's Base commit, with one warning line naming what was used; it never fails the gate. A
// merge-base older than the brief's Base (base commits not yet on origin) gives way to the Base. The branch is
// baseBranch's: origin's default branch for a Base branch merged and deleted. An interrupted run warns nothing: its
// next agent call ends it.
func (g *gateRun) rangeStart() string {
	g.startOnce.Do(func() {
		var why string
		var refs []string
		branch := g.baseBranch()
		if !usableRef(branch) {
			why = "the brief's Base line names no branch"
		} else {
			var ref string
			common, err := repo.CommonDir(g.dir)
			if err == nil {
				ctx, cancel := context.WithTimeout(g.ctx, rangeFetchTimeout)
				ref, err = baseRef(ctx, filepath.Dir(common), branch)
				if g.ctx.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) { // gitIn names its own, longer limit
					err = fmt.Errorf("git fetch origin %s timed out after %s", branch, rangeFetchTimeout)
				}
				cancel()
			}
			switch {
			case g.ctx.Err() != nil:
				g.start = g.base
				return
			case err != nil:
				why = repo.OneLine(err.Error(), 200)
			case ref == branch:
				why = "no origin remote"
			default:
				refs = append(refs, "refs/remotes/"+ref)
			}
			refs = append(refs, "refs/heads/"+branch)
		}
		for _, ref := range refs {
			mb, err := repo.GitOut("-C", g.tree, "merge-base", g.head, ref)
			if err != nil {
				if why == "" {
					why = fmt.Sprintf("no merge-base of %.7s and %s", g.head, ref)
				}
				continue
			}
			g.start = mb
			if mb != g.base && isAncestor(g.tree, mb, g.base) && isAncestor(g.tree, g.base, g.head) {
				g.start = g.base // the head's base is newer than that ref
			}
			if why != "" {
				g.say(fmt.Sprintf("warning: %s; the task's range starts at %.7s, from the local %s", why, g.start, branch))
			}
			return
		}
		g.start = g.base
		g.say(fmt.Sprintf("warning: %s; the task's range starts at the brief's Base %.7s", why, g.base))
	})
	return g.start
}

// effBase resolves the brief's Base branch once per invocation (repo.EffectiveBase) and prints its note once.
type effBase struct {
	once              sync.Once
	ctx               context.Context
	say               func(string)
	main, branch, sha string
	res               repo.Base
}

// newEffBase is the resolver of the task in dir, from the header of its brief; say prints the note.
func newEffBase(dir string, say func(string)) *effBase {
	b := &effBase{ctx: context.Background(), say: say}
	if brief, err := os.ReadFile(filepath.Join(dir, "brief.md")); err == nil {
		header, _, _ := strings.Cut(string(brief), "\n## ") // only the header names the branch, as in RunGate
		if m := report.BaseBranchRe.FindStringSubmatch(header); m != nil {
			b.branch = m[1]
		}
		if m := report.BaseRe.FindStringSubmatch(header); m != nil {
			b.sha = m[1]
		}
	}
	b.res.Name = b.branch
	if common, err := repo.CommonDir(dir); err == nil {
		b.main = filepath.Dir(common)
	}
	return b
}

// resolve is the effective base (repo.EffectiveBase): the brief's branch, or origin's default branch for one gone from
// origin. It prints the note once, or a warning when the branch is gone but the default branch could not be read.
func (b *effBase) resolve() repo.Base {
	b.once.Do(func() {
		if b.main == "" || !usableRef(b.branch) {
			return
		}
		b.res = repo.EffectiveBase(b.ctx, b.main, b.branch, b.sha)
		switch {
		case b.say == nil:
		case b.res.Note != "":
			b.say(b.res.Note)
		case b.res.Gone && b.res.Err != nil:
			b.say(fmt.Sprintf("warning: base: %s is gone from origin, but origin's default branch could not be read (%s); using %s", b.branch, repo.OneLine(b.res.Err.Error(), 200), b.branch))
		}
	})
	return b.res
}

// baseBranch is the brief's Base branch as origin holds it (effBase), resolved once per run under the run's context
// and printed through say, without an origin/ prefix; a gateRun built without one resolves its own branch and Base.
func (g *gateRun) baseBranch() string { return strings.TrimPrefix(g.effective().Name, "origin/") }

// effective is the run's effective base (effBase.resolve).
func (g *gateRun) effective() repo.Base {
	g.effOnce.Do(func() {
		if g.eff == nil {
			g.eff = &effBase{branch: g.branch, sha: g.base, res: repo.Base{Name: g.branch}}
			if common, err := repo.CommonDir(g.dir); err == nil {
				g.eff.main = filepath.Dir(common)
			}
		}
		g.eff.ctx, g.eff.say = g.ctx, g.say
	})
	return g.eff.resolve()
}

// isAncestor: a is b or an ancestor of b in tree.
func isAncestor(tree, a, b string) bool {
	return exec.Command("git", "-C", tree, "merge-base", "--is-ancestor", a, b).Run() == nil
}

// sentRow is a message of sends.jsonl that reached the executor, with its time read.
type sentRow struct {
	executor.SendRow
	at time.Time
}

// deliveredRows are the messages of sends.jsonl that reached the executor (or, for a fix round or the risk list, may
// have), oldest first, and how many rows could not be read: a line that is not JSON, or a delivered message whose time
// does not parse. A row is written at the verdict and dated by the arrival, so two sends at once can be out of order.
func deliveredRows(dir string) (rows []sentRow, bad int, err error) {
	data, err := os.ReadFile(filepath.Join(dir, "sends.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		var r executor.SendRow
		switch {
		case strings.TrimSpace(line) == "":
		case json.Unmarshal([]byte(line), &r) != nil:
			bad++
		case r.Kind == "message":
			at, err := time.Parse(time.RFC3339, r.At)
			if err != nil {
				if r.Proven() || maySent(r) {
					bad++
				}
				continue
			}
			r.Result, at = mail.ResolveRow(r.SendID, r.Result, at)
			if r.Proven() || maySent(r) {
				rows = append(rows, sentRow{r, at})
			}
		}
	}
	slices.SortStableFunc(rows, func(a, b sentRow) int { return a.at.Compare(b.at) })
	return rows, bad, nil
}

// riskDeliveredByLead records the delivery horde cannot see: SendMessage to a subagent.
func riskDeliveredByLead(dir string, stdout, stderr io.Writer) int {
	path := filepath.Join(dir, riskName)
	_, err := executor.SendFileText(path)
	if err == nil {
		sc, _ := report.ReadStopCheck(dir) // the head is for the reader of the row only
		err = executor.AppendSendRow(dir, executor.SendRow{At: time.Now().UTC().Format(time.RFC3339), Kind: "message", File: path, Head: sc.Head, Result: "delivered: by the lead (--risk-delivered)"})
	}
	if err != nil {
		fmt.Fprintln(stderr, "horde: gate:", err)
		return 1
	}
	fmt.Fprintln(stdout, "gate: risk list recorded as delivered")
	return 0
}

// sendFailText omits prefix when runSend already reported that the message WAS delivered or MAY have been delivered
// (missing sends.jsonl row), so gate output never contradicts itself.
func sendFailText(prefix, sendErr string) string {
	if strings.Contains(sendErr, "WAS delivered") || strings.Contains(sendErr, "MAY have been delivered") {
		return sendErr
	}
	return prefix + sendErr
}

func (g *gateRun) riskPhase() int {
	failed := func(why string) int {
		why = executor.FoldLines(why)
		fmt.Fprintf(g.stdout, "risk list: failed (%s)\ngate: incomplete (risk list: %s)\n", why, why)
		return 2
	}
	if g.ctx.Err() != nil {
		fmt.Fprintln(g.stdout, "interrupted")
		return 130
	}
	path := filepath.Join(g.dir, riskName)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		files, err := g.changedFiles()
		if err != nil {
			if g.ctx.Err() != nil {
				fmt.Fprintln(g.stdout, "risk list: not written\ninterrupted")
				return 130
			}
			return failed(err.Error())
		}
		status, _ := report.ReportStatus(g.dir)
		prompt, err := render(riskTmpl, map[string]any{"Brief": filepath.Join(g.dir, "brief.md"), "From": g.rangeStart(), "Head": g.head, "Files": files, "Allowed": g.allowedText(), "Status": status})
		if err != nil {
			return failed(err.Error())
		}
		run, err := g.claude("opus", "medium", riskTimeout, prompt, g.rangeStart(), nil, "", "risk list: asking opus")
		if err == nil {
			if err = treeAt(g.tree, g.head); err != nil {
				err = fmt.Errorf("%w during the risk list%s", err, run.trace())
			}
		}
		if err == nil { // the run's trace, for the owner's audit (horde status); written first, so a list never lacks it
			err = repo.WriteJSON(filepath.Join(g.dir, "risk.json"), map[string]string{
				"ts": time.Now().UTC().Format(time.RFC3339), "head": g.head, "session_id": run.SessionID, "transcript": run.Transcript})
		}
		if err == nil {
			err = repo.WriteAtomic(path, []byte(RiskHeader+run.Answer+"\n"))
		}
		if errors.Is(err, errInterrupted) {
			fmt.Fprintln(g.stdout, "risk list: not written\ninterrupted")
			return 130
		}
		if err != nil {
			return failed(err.Error())
		}
		fmt.Fprintln(g.stdout, "risk list: written to "+path+refusedCount(run.Refused))
	} else if err != nil {
		return failed(err.Error())
	}
	if g.mode == "subagent" {
		fmt.Fprintf(g.stdout, "send risk-check.md to the executor with SendMessage, then run horde gate --risk-delivered %s\n", repo.ShellWord(g.dir))
		return 2
	}
	if g.ctx.Err() != nil {
		fmt.Fprintln(g.stdout, "interrupted")
		return 130
	}
	var sendErr bytes.Buffer
	if executor.RunSend([]string{g.dir, path}, g.stdout, io.MultiWriter(g.stderr, &sendErr)) != 0 {
		if g.ctx.Err() != nil {
			fmt.Fprintln(g.stdout, "interrupted")
			return 130
		}
		return failed(sendFailText("not delivered: ", sendErr.String()))
	}
	fmt.Fprintln(g.stdout, "risk list: sent\ngate: risk list sent")
	return 0
}

// reviewPhase runs, in parallel, every kind that has no record on the head, then prints the summary of all of them.
func (g *gateRun) reviewPhase(kinds []string, model string, delivered []sentRow, bad int) int {
	if g.ctx.Err() != nil {
		fmt.Fprintln(g.stdout, "interrupted")
		return 130
	}
	rows, err := ReadReviewRows(g.dir)
	if err != nil {
		fmt.Fprintln(g.stderr, "horde: gate:", err)
		return 1
	}
	if why := g.answeredWithoutChange(rows, kinds, delivered); why != "" {
		return g.lead(why)
	}
	lines := make([]string, len(kinds))
	missing := make([]string, len(kinds))
	files := make([]string, len(kinds)) // the report of each kind on the head
	var wg sync.WaitGroup
	for i, kind := range kinds {
		var onHead, prev *reviewRow
		oi, pi := latestReview(g.tree, rows, kind, g.head)
		if oi >= 0 {
			onHead = &rows[oi]
		}
		if pi >= 0 {
			prev = &rows[pi]
		}
		if same := onHead == nil && g.sameTreeReview(kind, prev); same && g.rerunDue(rows, prev) {
			onHead, prev = prev, nil // the re-run reads what the report on prev's head read
			if _, pi := latestReview(g.tree, rows, kind, onHead.Head); pi >= 0 {
				prev = &rows[pi]
			}
		} else if same {
			row, err := g.recordSameTree(*prev)
			if err != nil {
				lines[i], missing[i] = fmt.Sprintf("review %s: failed (%s)", kind, executor.FoldLines(err.Error())), "review "+kind
				continue
			}
			onHead = &row
		}
		if onHead == nil {
			if why := g.carries(kind, prev); why != "" {
				onHead = prev
				fmt.Fprintf(g.stdout, "review %s: carried over from %.7s (%s)\n", kind, prev.Head, why)
			}
		}
		var recorded string
		again := false
		if onHead != nil {
			recorded = filepath.Join(g.dir, "reviews", filepath.Base(onHead.File))
			again = g.rerunDue(rows, onHead)
		}
		switch {
		case onHead != nil && !again:
			files[i] = recorded
			lines[i] = g.summary(kind, files[i])
		case kind == "dev-review-gate":
			lines[i] = "review dev-review-gate: failed (" + g.devReviewCall() + ")"
			missing[i] = "review " + kind
		default:
			wg.Add(1)
			go func() {
				defer wg.Done()
				file, note, err := recorded, "", error(nil)
				if onHead == nil {
					file, note, err = g.review(kind, model, prev, delivered, "")
				}
				if data, rerr := os.ReadFile(file); err == nil && rerr == nil { // once per kind and run
					if prose := parseReview(string(data)).prose; prose != "" {
						g.say(fmt.Sprintf("review %s: text before \"No findings.\" in %s, asking once more", kind, file))
						file, note, err = g.review(kind, model, prev, delivered, prose)
					}
				}
				if err != nil {
					lines[i], missing[i] = fmt.Sprintf("review %s: failed (%s)", kind, executor.FoldLines(err.Error())), "review "+kind
					g.say(lines[i])
					return
				}
				files[i], lines[i] = file, g.summary(kind, file)
				if note != "" {
					lines[i] += "\n" + note
				}
			}()
		}
	}
	wg.Wait()
	fmt.Fprintln(g.stdout, "\nrisk list: sent\n"+strings.Join(lines, "\n"))
	if g.ctx.Err() != nil { // an interrupted kind has no record (the next run repeats it), and decide must not start baseCheck, fixRound or ship after a signal
		fmt.Fprintln(g.stdout, "interrupted")
		return 130
	}
	missing = slices.DeleteFunc(missing, func(s string) bool { return s == "" })
	devMissing := slices.Contains(missing, "review dev-review-gate")
	if len(missing) == 0 || devMissing {
		// Re-read deliveries once after the reviewers finish: a concurrent horde send may have delivered a round meanwhile.
		fresh, fbad, ferr := deliveredRows(g.dir)
		if ferr != nil {
			fmt.Fprintf(g.stdout, "gate: incomplete (sends.jsonl: %s)\n", executor.FoldLines(ferr.Error()))
			return 2
		}
		if fbad > bad {
			return g.lead(fmt.Sprintf("sends.jsonl gained %d unreadable row(s) while the reviewers ran; one may be a round's delivery: repair or remove them", fbad-bad))
		}
		if why := newRoundWhy(delivered, fresh, "while the reviewers ran"); why != "" {
			return g.lead(why)
		}
		delivered, bad = fresh, fbad
	}
	if len(missing) > 0 {
		note := ""
		if devMissing { // a merge round only when nothing else is missing (mergeMayGo)
			var code int
			var sent bool
			if note, code, sent = g.devMissingBase(kinds, files, delivered, bad); sent {
				return code
			}
		}
		fmt.Fprintf(g.stdout, "gate: incomplete (%s%s)\n", strings.Join(missing, ", "), note)
		return 2
	}
	return g.decide(kinds, files, delivered, bad)
}

// rerunDue: row, the one record of its kind on its head, has prose before "No findings." and asks for the re-run a failed
// or interrupted run did not finish.
func (g *gateRun) rerunDue(rows []reviewRow, row *reviewRow) bool {
	data, err := os.ReadFile(filepath.Join(g.dir, "reviews", filepath.Base(row.File)))
	return row.Kind != "dev-review-gate" && err == nil && parseReview(string(data)).prose != "" &&
		len(slices.DeleteFunc(slices.Clone(rows), func(r reviewRow) bool { return r.Kind != row.Kind || r.Head != row.Head })) == 1
}

// sameTreeReview: prev, the nearest earlier review of kind, is of a head with the head's own tree: a merge or a commit that
// changes no file leaves a reviewer nothing to read (sameTree). Not for dev-review-gate, which the gate does not run, and not for the
// gate's own regenerated merge, which has its own carry.
func (g *gateRun) sameTreeReview(kind string, prev *reviewRow) bool {
	return prev != nil && kind != "dev-review-gate" && !g.regenCarry(prev) && sameTree(g.tree, prev.Head, g.head, g.rangeStart())
}

// answeredWithoutChange is why the lead decides when a sameTreeReview is not clean, "" otherwise: the executor answered
// its findings in the report only, and another round would send the same ones. A report off the format is the lead's too,
// unless its re-run is still due.
func (g *gateRun) answeredWithoutChange(rows []reviewRow, kinds []string, delivered []sentRow) string {
	for _, kind := range kinds {
		on, before := latestReview(g.tree, rows, kind, g.head)
		if on >= 0 || before < 0 || !g.sameTreeReview(kind, &rows[before]) || g.rerunDue(rows, &rows[before]) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(g.dir, "reviews", filepath.Base(rows[before].File)))
		p := parseReview(string(data))
		if err != nil {
			p.bad = err.Error()
		}
		switch r, ok := lastRound(delivered); {
		case p.bad != "":
			return "unparsed review " + kind + ": " + repo.OneLine(p.bad, 120)
		case len(p.findings) > 0 && ok:
			return fmt.Sprintf("fix round %s was answered without a code change", executor.FixRoundFile.FindStringSubmatch(filepath.Base(r.File))[1])
		case len(p.findings) > 0:
			return "the findings of review " + kind + " were answered without a code change"
		}
	}
	return ""
}

// recordSameTree records prev, a clean sameTreeReview, on the head. The row keeps the report's time, by which the next
// review lists the rounds sent since (sentSince).
func (g *gateRun) recordSameTree(prev reviewRow) (reviewRow, error) {
	row := prev
	row.Head, row.MadeOn = g.head, cmp.Or(prev.MadeOn, prev.Head)
	g.mu.Lock()
	defer g.mu.Unlock()
	name, err := recordReview(g.dir, filepath.Join(g.dir, "reviews", filepath.Base(prev.File)), row, g.stdout)
	if err != nil {
		return row, err
	}
	row.File = name
	fmt.Fprintf(g.stdout, "review %s: the review of %.7s counts for %.7s (the same files)\n", row.Kind, row.MadeOn, g.head)
	return row, nil
}

// sameTree: every commit after a up to b, but for the base's own (those start reaches), holds a's files, and each merge
// among them is what git makes of its parents. A change made and undone in between is not that: it goes public in the
// history, where a reviewer can read it. Nor is a merge that keeps a's files by dropping what the base brought: it
// reverts the base. False when git cannot say.
func sameTree(dir, a, b, start string) bool {
	tree, err := repo.GitOut("-C", dir, "rev-parse", "--verify", a+"^{tree}")
	if err != nil {
		return false
	}
	trees, err := repo.GitOut("-C", dir, "log", "--format=%T", a+".."+b, "^"+start)
	if err != nil || trees == "" || slices.ContainsFunc(strings.Fields(trees), func(t string) bool { return t != tree }) {
		return false
	}
	hand, err := repo.HandMerges(dir, a+".."+b, "^"+start)
	return err == nil && len(hand) == 0
}

// carries says why prev, the nearest earlier review of kind, stands for the head ("" when it does not): the head is the
// gate's regenerated merge of it, every later commit touches only Post-accept paths (repo.PostAcceptOnly), or the
// base was merged in and the task-side patch is unchanged outside them (baseMergeCarry, gate_carry.go). A review with
// findings or off the format is not carried (dev-review-gate goes to the lead anyway): a docs commit may answer its
// findings, and the same findings must not go out again.
func (g *gateRun) carries(kind string, prev *reviewRow) string {
	if prev == nil {
		return ""
	}
	if kind != "dev-review-gate" {
		data, err := os.ReadFile(filepath.Join(g.dir, "reviews", filepath.Base(prev.File)))
		if p := parseReview(string(data)); err != nil || p.bad != "" || len(p.findings) > 0 {
			return ""
		}
	}
	switch {
	case g.regenCarry(prev):
		return "the gate's regenerated merge of it, regen.json"
	case repo.PostAcceptOnly(g.tree, prev.Head, g.head, g.globs):
		return postAcceptWhy
	case g.baseMergeCarry(prev.Head):
		return "base merge; task patch unchanged outside Post-accept paths"
	}
	return ""
}

// regenCarry: prev is a review of the claimed head and the head is the merge the gate's regeneration made from it
// (regen.json, held to repo.RegenMerged on entry); the merge brings only the base and the regenerated file.
func (g *gateRun) regenCarry(prev *reviewRow) bool {
	return g.regenTo != "" && g.head == g.regenTo && prev.Head == g.claimed
}

func (g *gateRun) say(line string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fmt.Fprintln(g.stdout, line)
}

// review runs one reviewer and records its report on the head. prev, an earlier record on an ancestor, makes it a
// review of the change since then, or of the whole range when the files are the same (sameTree refused it) or a merge
// since then cannot be held against git's own result. Each merge since then that is not git's own result
// (repo.HandMerges) is named with the git show --remerge-diff that prints what its author decided, dropped lines of the
// base included: the range shows only what the merge took. prose, the
// text an earlier answer had before "No findings.", is quoted back with the request to write it as an F line when it
// describes a defect (a re-run must not drop it).
// note, when not empty, says the record exists but review-<kind>.md could not be written; file is then the recorded copy.
func (g *gateRun) review(kind, model string, prev *reviewRow, delivered []sentRow, prose string) (file, note string, err error) {
	// An earlier round's file must not read as this round's answer; its recorded copy stays in reviews/.
	file = filepath.Join(g.dir, "review-"+kind+".md")
	if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	data := map[string]any{"Kind": kind, "Brief": filepath.Join(g.dir, "brief.md"), "From": g.rangeStart(), "Head": g.head, "Prev": "", "SameAs": "", "Uncompared": "", "Risk": "",
		"UserMD": userInstructions(), "Standard": g.standard, "Allowed": g.allowedText(), "Prose": prose}
	briefData, err := os.ReadFile(filepath.Join(g.dir, "brief.md"))
	if err != nil {
		return "", "", err
	}
	data["Unverified"] = unverifiedDecisions(briefData)
	if prev != nil {
		sent, err := g.sentSince(prev.TS, delivered)
		if err != nil {
			return "", "", err
		}
		data["Prev"], data["Delivered"] = filepath.Join(g.dir, "reviews", filepath.Base(prev.File)), sent
		trees, err := repo.GitOut("-C", g.tree, "rev-parse", prev.Head+"^{tree}", g.head+"^{tree}")
		if err != nil {
			return "", "", err
		}
		if t := strings.Fields(trees); t[0] == t[1] { // the diff from prev is empty, and what a merge dropped shows only against the base
			data["SameAs"] = prev.Head
		} else {
			data["From"] = prev.Head
		}
	}
	since := g.rangeStart()
	if prev != nil {
		since = prev.Head
	}
	merges, err := g.handMerges(since)
	if err != nil {
		g.say(fmt.Sprintf("warning: review %s: what a merge since %.7s dropped cannot be shown (%s); the review reads the whole range", kind, since, repo.OneLine(err.Error(), 200)))
		data["Uncompared"], data["From"] = repo.OneLine(err.Error(), 200), g.rangeStart()
	}
	data["Merges"], data["Regen"] = merges, g.regen
	if risk := filepath.Join(g.dir, riskName); report.FileSum(risk) != "" {
		data["Risk"] = risk
	}
	var report map[string]any
	raw, err := os.ReadFile(filepath.Join(g.dir, "report.json"))
	if err == nil {
		err = json.Unmarshal(raw, &report)
	}
	if err != nil {
		return "", "", err
	}
	claims, err := json.MarshalIndent(map[string]any{"decisions_made": report["decisions_made"], "deviations": report["deviations"], "residual_risk": report["residual_risk"]}, "", "  ")
	if err != nil {
		return "", "", err
	}
	data["Claims"], data["Status"] = string(claims), report["status"]
	prompt, err := render(reviewTmpl, data)
	if err != nil {
		return "", "", err
	}
	from := data["From"].(string)
	started := fmt.Sprintf("review %s: started (%s, %.7s..%.7s)", kind, model, from, g.head)
	run, err := g.claude(model, "high", ReviewTimeout, prompt, from, merges, strings.TrimSpace(reviewSchema), started)
	answer, err := withRefused(run.Answer, run.Refused, err)
	if err != nil {
		return "", "", err
	}
	if why := verdictProblem(answer); why == "no Verdict line" {
		return "", "", fmt.Errorf("the answer has no Verdict: line: %s%s", repo.OneLine(answer, 200), run.trace())
	} else if why != "" {
		return "", "", fmt.Errorf("%s: %s%s", why, repo.OneLine(answer, 200), run.trace())
	}
	if err := treeAt(g.tree, g.head); err != nil {
		return "", "", fmt.Errorf("%w during the review; it read another tree%s", err, run.trace())
	}
	// The file gets its name only together with the record.
	tmp := file + ".tmp"
	if err := repo.WriteAtomic(tmp, []byte(answer+"\n")); err != nil {
		return "", "", err
	}
	defer os.Remove(tmp) // no-op once renamed
	g.mu.Lock()
	defer g.mu.Unlock()
	name, err := recordReview(g.dir, tmp, reviewRow{Kind: kind, Head: g.head, From: from, SessionID: run.SessionID, Transcript: run.Transcript}, g.stdout)
	if err != nil {
		return "", "", err
	}
	if err := RenameFile(tmp, file); err != nil {
		recorded := filepath.Join(g.dir, "reviews", name)
		return recorded, fmt.Sprintf("review %s: recorded, but %s could not be written (%v); the report is in %s", kind, file, executor.FoldLines(err.Error()), recorded), nil
	}
	return file, "", nil
}

// handMerges are the merges after since up to the head, the base's own left out, whose git show --remerge-diff a reviewer
// must read (repo.HandMerges), the gate's own regeneration included. An error names what could not be compared, beside the
// merges that could: also a merge that command prints no patch for, as a run could never prove that it read it.
func (g *gateRun) handMerges(since string) ([]string, error) {
	hand, err := repo.HandMerges(g.tree, since+".."+g.head, "^"+g.rangeStart())
	var named []string
	for _, m := range hand {
		out, serr := repo.GitOut("-C", g.tree, "show", "--no-color", "--format=", "--remerge-diff", m)
		if serr == nil && !hasPatch(out, false, false) {
			serr = fmt.Errorf("git show --remerge-diff %.7s prints no patch", m)
		}
		if serr != nil {
			err = errors.Join(err, serr)
			continue
		}
		named = append(named, m)
	}
	return named, err
}

// profileStandard is the profile's Reviewer standard, or the repository's CLAUDE.md when it names none.
func profileStandard(profile []byte) string {
	line, _ := repo.ProfileLine(profile, "Reviewer standard")
	if _, v, ok := strings.Cut(line, ":"); ok && repo.ProfileValue(v) != "" {
		return repo.ProfileValue(v)
	}
	return "the CLAUDE.md of this repository"
}

// sentSince are the fix-round and risk files that reached the executor since ts. SendMessage to a subagent leaves no
// row, so there a fix-round file written since then counts.
func (g *gateRun) sentSince(ts string, delivered []sentRow) ([]string, error) {
	since, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return nil, fmt.Errorf("the earlier review's time %q is unreadable, so the files sent since it are unknown", ts)
	}
	var files []string
	for _, r := range delivered {
		if name := filepath.Base(r.File); !r.at.Before(since) && (name == riskName || executor.FixRoundFile.MatchString(name)) {
			files = append(files, r.File)
		}
	}
	if g.mode == "subagent" {
		all, err := filepath.Glob(filepath.Join(g.dir, "fix-round-*.md"))
		if err != nil {
			return nil, err
		}
		for _, f := range all {
			fi, err := os.Stat(f)
			if err != nil {
				return nil, err
			}
			if !fi.ModTime().Before(since) {
				files = append(files, f)
			}
		}
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}

// summary is the summary line of a recorded report.
func (g *gateRun) summary(kind, file string) string {
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Sprintf("review %s: recorded, but unreadable (%v)", kind, err)
	}
	verdict := verdictProblem(string(data))
	if verdict == "" {
		verdict = gateVerdict(string(data))
	}
	return fmt.Sprintf("review %s: %s %s%s %s", kind, verdict, parseReview(string(data)).counts(), refusedNote(string(data)), file)
}
