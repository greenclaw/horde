package ship

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/buildinfo"
	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const ShipUsage = "usage: horde ship [--keep] <task> [<pr>]\n       horde ship --check <task>\n       horde ship [--keep] --tasks <task> <task>...\n" +
	"       horde ship [--keep] --tasks <task>... <pr> --review <file> --head <sha>\n       horde ship --no-task <pr>"

func VersionString() string {
	if buildinfo.Version != "" && buildinfo.Version != buildinfo.Commit {
		return buildinfo.Version + " (" + buildinfo.Commit + ")"
	}
	return buildinfo.Commit
}

// PrInfo is what GitHub shows of a pull request's head branch.
type PrInfo struct {
	Oid   string `json:"headRefOid"`
	Ref   string `json:"headRefName"`
	Cross bool   `json:"isCrossRepository"`
}

const (
	shipCallTimeout = 10 * time.Second // one gh or ls-remote call
	shipPollEvery   = 3 * time.Second
	shipWaitLimit   = 30 * time.Second
)

// ShipSleep and ShipNow are replaced by tests (the shape of sleep and now in scripts/ship/main.go).
var (
	ShipSleep = time.Sleep
	ShipNow   = time.Now
)

var sha40Re = regexp.MustCompile(`^[0-9a-f]{40}$`)

// PrHead reads the head of a pull request from GitHub in the main checkout.
var PrHead = func(main string, pr int, timeout time.Duration) (PrInfo, error) {
	var info PrInfo
	args := []string{"pr", "view", strconv.Itoa(pr), "--json", "headRefOid,headRefName,isCrossRepository"}
	out, err := repo.DoneRunFor(timeout, nil, main, "gh", args...)
	if err == nil {
		err = ghJSON(out, &info, args...)
	}
	return info, err
}

// ghJSON decodes the JSON document gh printed into v, for the error the call is named by args. gh 2.106 prints a
// multi-line "hint: ..." block on stderr beside its answer when it runs under an agent; only stdout is read, and even
// there only the document counts: it is the first line that begins with { or [ from which json.Decoder reads a whole
// JSON value (it may span lines and stops at its end), so text printed before or after it is never data.
func ghJSON(out string, v any, args ...string) error {
	why, start := "no JSON document", 0
	for _, line := range strings.SplitAfter(out, "\n") {
		if strings.HasPrefix(line, "{") || strings.HasPrefix(line, "[") {
			var doc json.RawMessage
			if err := json.NewDecoder(strings.NewReader(out[start:])).Decode(&doc); err != nil {
				why = err.Error() // not a document, such as a "[notice]" line: try the next candidate
			} else if err := json.Unmarshal(doc, v); err != nil {
				why = err.Error()
				break
			} else {
				return nil
			}
		}
		start += len(line)
	}
	return fmt.Errorf("gh %s: unreadable answer (%s): %q", strings.Join(args, " "), why, out[:min(len(out), 200)])
}

// PushedHead is the sha origin holds for exactly refs/heads/<ref>; "" when it cannot be told (a note says why
// when origin could not be read) or the branch is absent.
func PushedHead(main, ref string, stderr io.Writer) string {
	out, err := repo.DoneRunFor(shipCallTimeout, nil, main, "git", "ls-remote", "origin", "refs/heads/"+ref)
	if err != nil {
		line, _, _ := strings.Cut(err.Error(), "\n")
		fmt.Fprintf(stderr, "note: could not read origin's branch %s (%s); not checking for GitHub lag\n", ref, line)
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "refs/heads/"+ref && sha40Re.MatchString(f[0]) {
			return f[0]
		}
	}
	return ""
}

type waitedRecord struct {
	Old      string `json:"old"`
	Pushed   string `json:"pushed"`
	Seconds  int    `json:"seconds"`
	CaughtUp bool   `json:"caught_up"` // the wait ended because GitHub showed the pushed or a newer head
}

// readPRHead reads the PR head and, when origin holds a different sha for its branch (GitHub lags a push),
// re-reads it every shipPollEvery until it equals the pushed sha or moves off the first read (a newer push),
// for at most shipWaitLimit from the first read. refuse is a message when GitHub never caught up.
func readPRHead(main string, pr int, stderr io.Writer) (head string, w *waitedRecord, refuse string, err error) {
	start := ShipNow()
	info, err := PrHead(main, pr, shipCallTimeout)
	if err != nil || !sha40Re.MatchString(info.Oid) {
		if err == nil {
			err = fmt.Errorf("GitHub answered %q", info.Oid)
		}
		return "", nil, "", err
	}
	head = info.Oid
	if info.Cross || info.Ref == "" {
		return head, nil, "", nil
	}
	pushed := PushedHead(main, info.Ref, stderr)
	if pushed == "" || pushed == head {
		return head, nil, "", nil
	}
	fmt.Fprintf(stderr, "waiting for GitHub to show the pushed head %s on pr:#%d\n", pushed, pr)
	w = &waitedRecord{Old: head, Pushed: pushed}
	var lastErr error
	for {
		left := shipWaitLimit - ShipNow().Sub(start)
		if left > 0 {
			ShipSleep(min(shipPollEvery, left))
			left = shipWaitLimit - ShipNow().Sub(start)
		}
		if left <= 0 {
			msg := fmt.Sprintf("not accepted, nothing was run: GitHub still shows %s on pr:#%d after %d s but the pushed branch is at %s", head, pr, int(ShipNow().Sub(start)/time.Second), pushed)
			if lastErr != nil {
				msg += fmt.Sprintf(" (last re-read failed: %v)", lastErr)
			}
			return head, w, msg + "; run horde ship again", nil
		}
		again, e := PrHead(main, pr, min(shipCallTimeout, left))
		if e == nil && !sha40Re.MatchString(again.Oid) {
			e = fmt.Errorf("GitHub answered %q", again.Oid)
		}
		lastErr = e
		w.Seconds = int(ShipNow().Sub(start) / time.Second)
		if e == nil && (again.Oid == pushed || again.Oid != head) { // caught up, or a newer push moved it
			w.CaughtUp = true
			return again.Oid, w, "", nil
		}
	}
}

// Shell runs the ship command as `<shell> -c <command>`.
var Shell = "sh"

var (
	digitsRe = regexp.MustCompile(`^[0-9]+$`)
)

// ShipCommand reads the ship command from the profile; "" means the project has none.
func ShipCommand(profile string) string {
	v := shipValue(profile)
	if strings.EqualFold(v, "none") || strings.HasPrefix(v, "TODO") {
		return ""
	}
	return v
}

// ShipCommandNone reports an explicit `none` (labelled or quoted forms included); TODO and an absent line are not.
func ShipCommandNone(profile string) bool { return strings.EqualFold(shipValue(profile), "none") }

// shipValue is what stands after the key on the Ship command line, minus a trailing HTML comment and one pair of quotes
// around the whole value (repo.Unquote), "" when absent; no parenthesis or quote inside it is cut.
func shipValue(profile string) string {
	data, _ := os.ReadFile(profile)
	for _, line := range strings.Split(string(data), "\n") {
		rest, ok := strings.CutPrefix(line, "Ship command")
		if !ok {
			continue
		}
		_, v, ok := strings.Cut(afterLabel(rest), ":")
		if !ok {
			return ""
		}
		v = strings.TrimSpace(repo.CommentRe.ReplaceAllString(strings.TrimSpace(v), ""))
		return repo.Unquote(v)
	}
	return ""
}

// afterLabel is rest without the note in parentheses, nested ones included, that a template puts between a key and its
// colon; rest itself when it starts with none.
func afterLabel(rest string) string {
	rest = strings.TrimLeft(rest, " \t")
	depth := 0
	for i, c := range rest {
		switch {
		case c == '(':
			depth++
		case i == 0:
			return rest
		case c == ')':
			if depth--; depth == 0 {
				return rest[i+1:]
			}
		}
	}
	return rest
}

// PostAcceptPaths reads the Post-accept paths globs from the profile; nil means none are allowed.
func PostAcceptPaths(profile string) []string {
	data, _ := os.ReadFile(profile)
	return repo.ParsePostAcceptPaths(data)
}

// regenPath is the profile's Regenerable path, "" when off or unreadable: a bad value leaves a conflict in it refused
// (the gate, which names the value, never regenerates with it).
func regenPath(profile string) string {
	data, _ := os.ReadFile(profile)
	r, err := repo.ParseRegenerable(data)
	if err != nil {
		return ""
	}
	return r.Path
}

// PostAcceptRefusal is horde ship's head rule for horde commit: "" when head is acceptedHead or a descendant whose
// commits after it touch only globs (checkPostAccept, with the brief's Base and no pull request), else the reason.
func PostAcceptRefusal(main, taskDir, acceptedHead, head string, globs []string) string {
	if head == acceptedHead {
		return ""
	}
	base, err := briefBase(main, taskDir, os.Stderr)
	if err != nil {
		return err.Error()
	}
	_, reason, _ := checkPostAccept(main, base, acceptedHead, head, 0, globs, "")
	return reason
}

// checkPostAccept verifies that prHead is a descendant of acceptedHead in main and that every changed path matches
// one of globs. Without merges on prHead's first-parent line every commit must be a non-merge; with them (the lead
// merged base, the brief's Base branch), the changes are read against a clean merge of base into acceptedHead.
// lead is true when the refusal names the lead's own next step (no new claim from the executor).
// pr names the pull request in a refusal; 0 when there is none yet or when prHead is a task tip rather than the PR head. regen is the profile's Regenerable path, "" when off.
func checkPostAccept(main, base, acceptedHead, prHead string, pr int, globs []string, regen string) (rec *postAcceptRecord, reason string, lead bool) {
	if _, err := repo.GitOut("-C", main, "cat-file", "-e", prHead+"^{commit}"); err != nil {
		label := "PR head"
		if pr == 0 {
			label = "tip"
		}
		return nil, fmt.Sprintf("%s %s not found locally; git fetch first", label, prHead), true
	}
	ancCmd := exec.Command("git", "-C", main, "merge-base", "--is-ancestor", acceptedHead, prHead)
	if _, err := ancCmd.Output(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil, "not a descendant", false
		}
		if ee != nil && strings.TrimSpace(string(ee.Stderr)) != "" {
			return nil, "git failed: " + strings.TrimSpace(string(ee.Stderr)), false
		}
		return nil, fmt.Sprintf("git failed: %v", err), false
	}
	leadMerges, err := repo.GitOut("-C", main, "rev-list", "--first-parent", "--merges", acceptedHead+".."+prHead)
	if err != nil {
		return nil, fmt.Sprintf("git rev-list --merges failed: %v", err), false
	}
	if fields := strings.Fields(leadMerges); len(fields) > 0 {
		return checkBaseMerge(main, base, acceptedHead, prHead, pr, fields, globs, regen)
	}
	merges, err := repo.GitOut("-C", main, "rev-list", "--merges", acceptedHead+".."+prHead)
	if err != nil {
		return nil, fmt.Sprintf("git rev-list --merges failed: %v", err), false
	}
	if fields := strings.Fields(merges); len(fields) > 0 {
		return nil, "merge commit " + fields[0], false
	}
	files, reason, _ := postAcceptFiles(main, acceptedHead, prHead, globs)
	if reason != "" {
		return nil, reason, false
	}
	return &postAcceptRecord{From: acceptedHead, To: prHead, Files: files}, "", false
}

// checkBaseMerge is checkPostAccept when the lead merged on prHead's first-parent line. B is the newest second parent
// of those merges that origin/<base> contains (what the lead's merges brought in from base, never the PR's own commits
// even once base holds them), T a clean merge of B into acceptedHead, and T..prHead may touch only Post-accept paths.
// Without such a parent (side-branch merges only) T is acceptedHead, so whatever the merges brought lands in T..prHead.
// A conflict only in regen, the Regenerable path the gate regenerated, lets T..prHead touch it too (repo.MergedBase).
func checkBaseMerge(main, base, acceptedHead, prHead string, pr int, merges, globs []string, regen string) (*postAcceptRecord, string, bool) {
	gitFailed := func(err error) (*postAcceptRecord, string, bool) {
		return nil, baseMergeStep + "git failed (" + err.Error() + "); fix it and run horde ship again", true
	}
	// the accepted head must be on the first-parent line, else the walk lists other merges (a task merged into base)
	line, err := repo.GitOut("-C", main, "rev-list", "--first-parent", acceptedHead+".."+prHead)
	if err != nil {
		return gitFailed(err)
	}
	walk := strings.Fields(line)
	parent, err := repo.GitOut("-C", main, "rev-parse", "--verify", "--quiet", walk[len(walk)-1]+"^1^{commit}")
	if err != nil {
		return gitFailed(err)
	}
	if parent != acceptedHead {
		where := "the pull request head's"
		if pr == 0 {
			where = "the tip's"
		}
		return nil, "merge commit " + merges[0] + ", and the accepted head is not on " + where + " first-parent line", false
	}
	if !usableRef(base) {
		where := "the pull request"
		if pr == 0 {
			where = "the tip"
		}
		return nil, baseMergeStep + "merge commit " + merges[0] + " in " + where + ", but the brief's Base line names no branch; " +
			"write it as Base: <branch> @ <sha> and run horde ship again", true
	}
	if err := fetchOriginBranch(NetTimeout, main, base); err != nil {
		line, _, _ := strings.Cut(err.Error(), "\n")
		return nil, baseMergeStep + "git fetch origin " + base + " failed (" + line + "); check the brief's Base branch and the fetch, then run horde ship again", true
	}
	// once base holds the PR head, every parent of the merges is in base too: a side branch would pass as base
	inBase := exec.Command("git", "-C", main, "merge-base", "--is-ancestor", prHead, "refs/remotes/origin/"+base)
	if err := inBase.Run(); err == nil {
		what := fmt.Sprintf("pull request pr:#%d", pr)
		if pr == 0 {
			what = "the tip " + prHead
		}
		return nil, what + " is already in " + base + inBaseAgain, true
	} else if ee := (*exec.ExitError)(nil); !errors.As(err, &ee) || ee.ExitCode() != 1 {
		return gitFailed(fmt.Errorf("git merge-base --is-ancestor %s origin/%s: %v", prHead, base, err))
	}
	from, b := acceptedHead, ""
	for _, m := range merges { // newest first
		p2, err := repo.GitOut("-C", main, "rev-parse", "--verify", "--quiet", m+"^2^{commit}")
		if err != nil {
			return gitFailed(err)
		}
		anc := exec.Command("git", "-C", main, "merge-base", "--is-ancestor", p2, "refs/remotes/origin/"+base)
		if err := anc.Run(); err == nil {
			b = p2
			break
		} else if ee := (*exec.ExitError)(nil); !errors.As(err, &ee) || ee.ExitCode() != 1 {
			return gitFailed(fmt.Errorf("git merge-base --is-ancestor %s origin/%s: %v", p2, base, err))
		}
	}
	allowed, regenerated := globs, false
	if b != "" {
		var err error
		from, allowed, regenerated, err = repo.MergedBase(main, acceptedHead, b, regen, globs)
		if errors.Is(err, repo.ErrNeedsResolution) {
			return nil, "the merge of " + base + " needed conflict resolution; the executor must claim completion again", true
		} else if err != nil {
			return nil, baseMergeStep + err.Error() + "; fix it and run horde ship again", true
		}
	}
	files, reason, failed := postAcceptFiles(main, from, prHead, allowed)
	if reason != "" {
		if failed {
			return nil, baseMergeStep + reason + "; fix it and run horde ship again", true
		}
		return nil, reason, false
	}
	rec := &postAcceptRecord{From: acceptedHead, To: prHead, Files: files, Base: b, Merges: merges}
	if regenerated {
		rec.Regenerated = regen
	}
	return rec, "", false
}

// inBaseAgain ends checkBaseMerge's refusal of a head that base already holds.
const inBaseAgain = "; horde ship cannot tell what the merges brought in; the executor must claim completion again"

// baseMergeStep starts a refusal of the base-merge check whose next step is the lead's, not a new claim.
const baseMergeStep = "base merge: "

// postAcceptFiles lists the paths changed from..to and refuses the first one outside globs; failed: git itself failed.
func postAcceptFiles(main, from, to string, globs []string) (files []string, reason string, failed bool) {
	diffCmd := exec.Command("git", "-C", main, "diff", "--name-only", "-z", "--no-renames", "--ignore-submodules=none", from+".."+to)
	diffOut, err := diffCmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && strings.TrimSpace(string(ee.Stderr)) != "" {
			return nil, "git diff failed: " + strings.TrimSpace(string(ee.Stderr)), true
		}
		return nil, fmt.Sprintf("git diff failed: %v", err), true
	}
	parts := strings.Split(string(diffOut), "\x00")
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	files = make([]string, 0, len(parts))
	files = append(files, parts...)
	if p := repo.PostAcceptOutside(files, globs); p != "" {
		return nil, p + " is outside Post-accept paths", false
	}
	return files, "", false
}

// ShipPRTarget is prTarget (ship_integration.go); tests replace it.
var ShipPRTarget = prTarget

// briefBase is the branch of the brief's Base line as horde reads it on origin (effectiveBase), "" when it names none.
func briefBase(main, taskDir string, w io.Writer) (string, error) {
	brief, _ := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	header, _, _ := strings.Cut(string(brief), "\n## ")
	return effectiveBase(main, header, w)
}

// baseCache is the effective base of each Base line (main checkout, branch and commit) a run already resolved.
type baseCache map[string]string

// base is effectiveBase, resolved and noted once per Base line in the run.
func (c baseCache) base(main, header string, w io.Writer) (string, error) {
	key := main + "\x00" + report.BaseBranchRe.FindString(header)
	if b, ok := c[key]; ok {
		return b, nil
	}
	b, err := effectiveBase(main, header, w)
	if err == nil {
		c[key] = b
	}
	return b, err
}

// effectiveBase is the branch of a brief header's Base line, "" when it names none, as horde reads it on origin:
// origin's default branch for a branch merged into it and deleted (repo.EffectiveBase), with its note printed on w. An error
// when a failed call leaves open where a stacked task goes: nothing ships on the brief's branch then.
func effectiveBase(main, header string, w io.Writer) (string, error) {
	m := report.BaseBranchRe.FindStringSubmatch(header)
	if m == nil {
		return "", nil
	}
	sha := ""
	if s := report.BaseRe.FindStringSubmatch(header); s != nil {
		sha = s[1]
	}
	branch := strings.TrimPrefix(m[1], "origin/")
	b := repo.EffectiveBase(context.Background(), main, branch, sha)
	if b.NoBase {
		return "", fmt.Errorf("the base of this task is unknown: %w; run horde ship again", b.Err)
	}
	switch {
	case w == nil:
	case b.Note != "":
		fmt.Fprintln(w, b.Note)
	case b.Gone && b.Err != nil:
		fmt.Fprintf(w, "warning: base: %s is gone from origin, but origin's default branch could not be read (%s); using %s\n", branch, repo.OneLine(b.Err.Error(), 200), branch)
	}
	return b.Name, nil
}

// lastLine remembers the last non-empty line written through it.
type lastLine struct{ buf, last string }

func (l *lastLine) Write(p []byte) (int, error) {
	l.buf += string(p)
	for {
		line, rest, ok := strings.Cut(l.buf, "\n")
		if !ok {
			break
		}
		if s := strings.TrimRight(line, " \r"); s != "" {
			l.last = s
		}
		l.buf = rest
	}
	return len(p), nil
}

func (l *lastLine) result() string {
	if s := strings.TrimRight(l.buf, " \r"); s != "" {
		return s
	}
	return l.last
}

// holdDone passes lines through but keeps a DONE line, and the blank lines after it, until it knows that nothing else
// follows: ship prints its cleanup lines before that last line.
// ponytail: output is line-buffered; pass partial lines through if a ship command ever shows progress without newlines.
type holdDone struct {
	w          io.Writer
	line, held string
}

func (h *holdDone) Write(p []byte) (int, error) {
	h.line += string(p)
	for {
		line, rest, ok := strings.Cut(h.line, "\n")
		if !ok {
			return len(p), nil
		}
		h.line = rest
		h.take(line + "\n")
	}
}

func (h *holdDone) take(line string) {
	switch s := strings.TrimRight(line, " \r\n"); {
	case s == "" && h.held != "":
		h.held += line
	case s == "DONE":
		h.release()
		h.held = line
	default:
		h.release()
		io.WriteString(h.w, line)
	}
}

// end takes the line that has no newline, once the command has finished.
func (h *holdDone) end() {
	if h.line != "" {
		h.take(h.line)
		h.line = ""
	}
}

func (h *holdDone) release() {
	io.WriteString(h.w, h.held)
	h.held = ""
}

type postAcceptRecord struct {
	From  string   `json:"from"`
	To    string   `json:"to"`
	Files []string `json:"files"`
	// set only when the lead merged on the PR head's first-parent line: files is then read from a clean merge of Base
	Base   string   `json:"base,omitempty"`
	Merges []string `json:"merges,omitempty"`
	// the Regenerable path, when the merge of Base conflicted only in it and the diff may touch it (horde gate regenerated it)
	Regenerated string `json:"regenerated,omitempty"`
}

type ShipRecord struct {
	PR         int               `json:"pr"`
	Command    string            `json:"command"`
	StartedAt  string            `json:"started_at"`
	FinishedAt string            `json:"finished_at"`
	Exit       int               `json:"exit"`
	LastLine   string            `json:"last_line"`
	OK         bool              `json:"ok"`
	PRHead     string            `json:"pr_head"`
	Head       string            `json:"head"`
	Tip        string            `json:"tip,omitempty"` // horde done without a pull request: the merged branch tip, when it is not Head
	PostAccept *postAcceptRecord `json:"post_accept,omitempty"`
	Waited     *waitedRecord     `json:"waited,omitempty"`
	Proof      string            `json:"proof,omitempty"` // no pull request: how horde done proved the merge, or the base Ship command merge merged into
}

// closedRefusal returns the refusal reason when taskDir holds closed.json, "" otherwise.
func closedRefusal(taskDir string) string {
	path := filepath.Join(taskDir, "closed.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		return fmt.Sprintf("the task is closed (closed.json unreadable: %v); remove %s to make it shippable again", err, path)
	}
	var c struct{ Reason string }
	if err := json.Unmarshal(data, &c); err == nil && strings.TrimSpace(c.Reason) != "" {
		return fmt.Sprintf("the task is closed (%s); remove %s to make it shippable again", repo.OneLine(strings.TrimSpace(c.Reason), 200), path)
	}
	return fmt.Sprintf("the task is closed (closed.json exists); remove %s to make it shippable again", path)
}

// preShip runs every pre-ship check that needs no pull request and returns all their refusal reasons, in order, with
// the number of checks run; profile, when given, adds the check that it names a ship command. The checks that need the
// pull request head run after it, in RunShip.
func preShip(taskDir, profile string, stderr io.Writer) (sc report.StopCheck, summary string, reasons []string, checks int) {
	one := func(why string) []string {
		if why == "" {
			return nil
		}
		return []string{why}
	}
	accepted := false // a stop check that does not accept the work names no accepted head for the review check
	all := []func() []string{
		func() []string { return one(closedRefusal(taskDir)) },
		func() []string {
			var problems []string
			sc, problems = report.AcceptCheck(taskDir)
			if len(problems) == 0 && sc.Head == "" && !leadCommits(taskDir) {
				problems = []string{"stop-check.json has no head, so what was accepted is unknown; the executor must commit its work and claim completion again"}
			}
			accepted = len(problems) == 0
			return append(report.ReportProblems(taskDir), problems...)
		},
		func() []string {
			var status string
			if status, summary = report.ReportStatus(taskDir); status == "" || report.AcceptedStatus(status) {
				return nil // no status: the report is unreadable or unfilled, which the check above names
			}
			return []string{"the executor reports status " + status + "\n" + summary}
		},
		func() []string { return one(gate.ReviewGate(taskDir, sc.Head, !accepted || headRuleOff(taskDir, sc))) },
		func() []string { return one(gate.CritiqueRefusal(taskDir)) },
		func() []string { return one(stackRefusal(taskDir)) }, // ship_stack.go
	}
	if profile != "" {
		all = append(all, func() []string {
			if ShipCommand(profile) == "" {
				return []string{"this project has no ship command: set the Ship command line in " + profile}
			}
			return nil
		})
	}
	for _, check := range all {
		reasons = append(reasons, check()...)
	}
	return sc, summary, reasons, len(all)
}

// leadCommits: the brief says exactly Mode: subagent, whose work the lead commits after the stop check. Any other executor
// commits itself; a brief that cannot be read or names no mode is held to the head rule too.
func leadCommits(taskDir string) bool {
	brief, _ := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	m := report.ModeRe.FindSubmatch(brief)
	return m != nil && string(m[1]) == "subagent"
}

// headRuleOff: the stop check saw no commit that holds all the work, and the lead makes one after it. Otherwise only the
// accepted head ships: a stray untracked file (dirty) is no reason to let another head through (2026-12-24).
func headRuleOff(taskDir string, sc report.StopCheck) bool {
	return (sc.Head == "" || sc.Dirty) && leadCommits(taskDir)
}

// dirtyNote is said when a dirty stop check leaves the head rule on.
const dirtyNote = "the executor's tree had uncommitted changes at the stop check; only the accepted head ships"

// leadCheckRefusals are the lead checks without a pass on head, the commit of the task in taskDir that Ship command merge or
// pr-merge would ship: they run no script that could read the records, as a project's own ship command can. notes are the
// passes made on another commit.
func leadCheckRefusals(taskDir, main string, sc report.StopCheck, head string, pa *postAcceptRecord) (whys, notes []string) {
	claimed := sc.Head
	if sc.Dirty { // the lead committed work after it that no check of it saw
		claimed = ""
	}
	// a base merge on the claimed head and nothing else; with other files a record on the claimed head has to carry
	merged := pa != nil && len(pa.Merges) > 0 && !slices.ContainsFunc(pa.Files, func(f string) bool { return f != pa.Regenerated })
	return gate.LeadCheckRefusals(taskDir, main, claimed, head, merged, PostAcceptPaths(filepath.Join(main, ".horde", "profile.md")))
}

func printLines(w io.Writer, prefix string, lines []string) {
	for _, l := range lines {
		fmt.Fprintln(w, prefix+l)
	}
}

// reasonList follows the "not accepted, nothing was run:" header: one reason on its line, several one per line below.
func reasonList(reasons []string) string {
	if len(reasons) == 1 {
		return " " + reasons[0]
	}
	return "\n" + strings.Join(reasons, "\n")
}

func RunShip(args []string, stdout, stderr io.Writer) int {
	repo.KeepAwake()
	return shipPR(args, "", stdout, stderr)
}

// shipPR is RunShip; base is the task's effective base when the caller has resolved it and printed its note, else "".
func shipPR(args []string, base string, stdout, stderr io.Writer) int {
	keep := len(args) > 0 && args[0] == "--keep"
	if keep {
		args = args[1:]
	}
	noTask := len(args) > 0 && args[0] == "--no-task"
	if noTask {
		args = args[1:]
	}
	isFlag := func(a string) bool { return strings.HasPrefix(a, "-") }
	if !keep && !noTask && len(args) == 2 && args[0] == "--check" && args[1] != "" && !isFlag(args[1]) && !bareNumber(args[1]) {
		return shipCheck(args[1], stdout, stderr) // ship_tasks.go
	}
	if !noTask && len(args) > 0 && args[0] == "--tasks" { // ship_tasks.go
		return shipTasks(args[1:], keep, stdout, stderr)
	}
	if !noTask && len(args) == 1 && args[0] != "" && !isFlag(args[0]) {
		return shipOpen(args[0], keep, stdout, stderr)
	}
	if keep && noTask || slices.ContainsFunc(args, isFlag) || len(args) != 2-btoi(noTask) || !digitsRe.MatchString(args[len(args)-1]) {
		fmt.Fprintln(stderr, ShipUsage)
		return 64
	}
	pr, err := strconv.Atoi(args[len(args)-1])
	if err != nil {
		fmt.Fprintln(stderr, ShipUsage)
		return 64
	}
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: "+format+"\n", a...)
		return code
	}
	var taskDir, probe string
	if noTask {
		probe = "."
	} else {
		if taskDir, err = report.ResolveTask(args[0]); err != nil {
			return fail(1, "%v", err)
		}
		probe = taskDir
	}
	common, err := repo.CommonDir(probe)
	if err != nil {
		return fail(1, "%v", err)
	}
	main := filepath.Dir(common)

	profilePath := filepath.Join(main, ".horde", "profile.md")
	var sc report.StopCheck
	if !noTask {
		var reasons []string
		if sc, _, reasons, _ = preShip(taskDir, profilePath, stderr); len(reasons) > 0 {
			fmt.Fprintln(stdout, "not accepted, nothing was run:"+reasonList(reasons))
			return 1
		}
	}
	command := ShipCommand(profilePath)
	if command == "" { // --no-task: a task's ship refused above
		return fail(1, "this project has no ship command: set the Ship command line in %s", profilePath)
	}
	if command == mergeCommand {
		return fail(1, "%s", mergeRefusal(main, taskDir))
	}
	if command == prMergeCommand { // ship_pr_merge.go
		if noTask {
			return fail(1, "Ship command pr-merge merges only an accepted head, and nobody accepted the head of pull request pr:#%d: merge it yourself", pr)
		}
		if why := uncommittedRefusal(command, sc); why != "" {
			return notAccepted(stdout, why)
		}
	}
	head, waited, refuse, err := readPRHead(main, pr, stderr)
	if err != nil {
		return fail(3, "the head of pull request pr:#%d is unknown (%v); refusing to ship on a guess", pr, err)
	}
	if refuse != "" {
		fmt.Fprintln(stdout, refuse)
		return 1
	}
	if why, err := prTextRefusal(main, pr); why != "" || err != nil {
		return notAccepted(stdout, cmp.Or(why, fmt.Sprint(err)))
	}
	if !noTask {
		if base == "" {
			// its note says when the merge of a gone Base branch is not proven
			if base, err = briefBase(main, taskDir, stderr); err != nil {
				return notAccepted(stdout, err)
			}
		}
		// a pull request opened into the parent's branch would merge there, where nothing ships from any more
		brief, _ := os.ReadFile(filepath.Join(taskDir, "brief.md")) // preShip has read it
		if parents, stacked, err := shippedBase(taskDir, brief); err != nil {
			return notAccepted(stdout, fmt.Sprintf("the base of this task is unknown: %v; run horde ship again", err))
		} else if stacked {
			base = parents
			if command != prMergeCommand { // mergePR checks the target itself, and lets a merged pull request go on to the clean-up
				if why, _ := ShipPRTarget(main, pr, base); why != "" {
					return notAccepted(stdout, why)
				}
			}
		}
		if command == prMergeCommand && !usableRef(base) {
			return notAccepted(stdout, "the brief's Base line names no branch")
		}
	}
	var postAccept *postAcceptRecord
	headOff := !noTask && headRuleOff(taskDir, sc)
	if !noTask {
		switch {
		case headOff && sc.Head == "":
			fmt.Fprintln(stderr, "note: stop-check.json has no head (written by an older binary); treated as an uncommitted tree, the head rule is skipped")
		case headOff:
			fmt.Fprintln(stderr, "note: the executor's tree had uncommitted changes at the stop check (the lead commits afterwards); the head rule is skipped")
		case sc.Dirty:
			fmt.Fprintln(stderr, "note: "+dirtyNote)
		}
		if !headOff && head != sc.Head {
			globs, regen := PostAcceptPaths(profilePath), regenPath(profilePath)
			if len(globs) == 0 && regen == "" {
				fmt.Fprintf(stdout, "not accepted, nothing was run: the pull request head is %s but the accepted work is at %s; the executor must claim completion again on the new head\n", head, sc.Head)
				return 1
			}
			var reason string
			var lead bool
			postAccept, reason, lead = checkPostAccept(main, base, sc.Head, head, pr, globs, regen)
			if reason == "" && postAccept != nil && len(postAccept.Merges) > 0 {
				// commits that base brought in ship only into base itself
				if why, unknown := ShipPRTarget(main, pr, base); unknown {
					reason, lead = baseMergeStep+why+"; run horde ship again", true
				} else if why != "" {
					reason, lead = baseMergeStep+why+"; ship it into "+base+" or have the executor claim completion again", true
				}
			}
			if reason != "" {
				if command == prMergeCommand {
					reason = mergedInstead(main, taskDir, "", base, pr, head, reason)
				}
				if lead {
					fmt.Fprintf(stdout, "not accepted, nothing was run: %s\n", reason)
				} else {
					fmt.Fprintf(stdout, "not accepted, nothing was run: the pull request head is %s but the accepted work is at %s (%s); the executor must claim completion again on the new head\n", head, sc.Head, reason)
				}
				return 1
			}
		}
	}
	if command == prMergeCommand {
		whys, notes := leadCheckRefusals(taskDir, main, sc, head, postAccept)
		if len(whys) > 0 {
			fmt.Fprintln(stdout, "not accepted, nothing was run:"+reasonList(whys))
			return 1
		}
		printLines(stdout, "", notes)
	}
	var env []string
	var beforeMerge func() string
	if !noTask { // a project's script reads the lead checks' records as $HORDE_TASK_DIR/preship/<check>.json
		if why := closedRefusal(taskDir); why != "" {
			return notAccepted(stdout, why)
		}
		env = []string{"HORDE_TASK_DIR=" + taskDir, "HORDE_HEAD=" + sc.Head}
		if !headOff { // else the lead commits work after sc.Head that no carried check saw
			if err := gate.CarryLeadChecks(taskDir, main, sc.Head, PostAcceptPaths(profilePath)); err != nil {
				fmt.Fprintf(stderr, "horde: warning: a lead check's pass is not carried to the accepted head: %v\n", err) // the script finds no record and decides
			}
		}
		beforeMerge = func() string {
			if why := closedRefusal(taskDir); why != "" {
				return why
			}
			if command == prMergeCommand {
				if whys, _ := leadCheckRefusals(taskDir, main, sc, head, postAccept); len(whys) > 0 {
					return strings.Join(whys, "; ")
				}
			}
			return ""
		}
		if command == prMergeCommand {
			if whys, _ := leadCheckRefusals(taskDir, main, sc, head, postAccept); len(whys) > 0 {
				fmt.Fprintln(stdout, "not accepted, nothing was run:"+reasonList(whys))
				return 1
			}
		}
		if why := closedRefusal(taskDir); why != "" {
			return notAccepted(stdout, why)
		}
	}
	rec, out := runShipCommand(main, command, base, pr, head, stdout, stderr, beforeMerge, env...)
	rec.PostAccept, rec.Waited = postAccept, waited
	code := rec.Exit
	path := filepath.Join(taskDir, "ship.json")
	if noTask {
		path = filepath.Join(main, ".horde", "ships", strconv.Itoa(pr)+".json")
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err := repo.WriteJSONMode(path, rec, 0o600); err != nil { // last_line is the ship command's own output
		return fail(1, "cannot write %s: %v", path, err)
	}
	switch {
	case code != 0:
		return code
	case !rec.OK:
		return fail(1, "the ship command exited 0 but its last line is %q, not DONE: not shipped", rec.LastLine)
	}
	switch {
	case keep:
		fmt.Fprintf(stdout, "cleanup skipped (--keep): run horde done %s when the worktree is no longer needed\n", taskDir)
	case !noTask:
		cleanup(taskDir, stdout) // what it leaves behind is printed and never changes the result of the ship
	}
	if noTask {
		openRecords(main, nil, pr, stdout, stderr)
	} else {
		releaseHint(taskDir, stdout)
		taskOpenRecords(taskDir, true, stdout, stderr)
	}
	out.release() // the held DONE: after the cleanup lines, and only for a recorded success
	return 0
}

// runShipCommand runs the profile's ship command for pr in the main checkout and returns its record; out holds a DONE
// line that the caller releases after its cleanup. env is added to its environment (a task's HORDE_TASK_DIR and HORDE_HEAD).
// The reserved pr-merge runs in this process (mergePR); base is the branch it may merge into.
func runShipCommand(main, command, base string, pr int, head string, stdout, stderr io.Writer, beforeMerge func() string, env ...string) (rec ShipRecord, out *holdDone) {
	command = strings.ReplaceAll(command, "{pr}", strconv.Itoa(pr))
	last := &lastLine{}
	out = &holdDone{w: stdout}
	both := io.MultiWriter(out, last)
	started := time.Now()
	code := 0
	if command == prMergeCommand {
		code = mergePR(main, base, pr, head, both, beforeMerge)
	} else {
		cmd := exec.Command(Shell, "-c", command)
		cmd.Dir = main
		cmd.Env = append(append(os.Environ(), "HORDE_PR="+strconv.Itoa(pr), "HORDE_PR_HEAD="+head), env...)
		cmd.Stdout = both
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			code = 1
			if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0 {
				code = cmd.ProcessState.ExitCode()
			} else {
				fmt.Fprintf(stderr, "horde: ship command: %v\n", err)
			}
		}
	}
	out.end()
	rec = ShipRecord{PR: pr, Command: command, StartedAt: started.Format(time.RFC3339), FinishedAt: time.Now().Format(time.RFC3339),
		Exit: code, LastLine: last.result(), PRHead: head}
	rec.OK = code == 0 && rec.LastLine == "DONE"
	rec.Head, _ = repo.GitOut("-C", main, "rev-parse", "HEAD")
	return rec, out
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

type fetchError struct {
	msg string
	err error
}

func (e fetchError) Error() string { return e.msg }
func (e fetchError) Unwrap() error { return e.err }

// fetchOriginBranch fetches origin's branch into refs/remotes/origin/<branch> using an explicit refspec so a
// single-branch clone or a custom fetch refspec still updates it. Errors keep the wording of `git fetch origin <branch>`.
func fetchOriginBranch(timeout time.Duration, dir, branch string) error {
	spec := "+refs/heads/" + branch + ":refs/remotes/origin/" + branch
	if _, err := repo.DoneRunFor(timeout, nil, dir, "git", "fetch", "origin", spec); err != nil {
		msg := err.Error()
		if rest, ok := strings.CutPrefix(msg, "git fetch origin "+spec+": "); ok {
			msg = "git fetch origin " + branch + ": " + rest
		}
		msg = strings.Replace(msg, "couldn't find remote ref refs/heads/"+branch, "couldn't find remote ref "+branch, 1)
		return fetchError{msg: msg, err: err}
	}
	return nil
}
