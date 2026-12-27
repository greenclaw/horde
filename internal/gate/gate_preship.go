package gate

// Lead checks before ship: checks the lead runs on the accepted head before it ships (a live smoke on a database copy,
// a docs fact-check). The profile's "Lead checks before ship:" lists them; a brief whose Live smoke owner is "lead before
// ship" adds smoke. `horde gate --record <check> <task dir> pass|fail <file> --started <sha>` records the
// lead's result in <task dir>/preship/<check>.json, and a clean gate ships only when each one passed on the head. So does horde ship with
// Ship command merge or pr-merge (LeadCheckRefusals); a project's script gets HORDE_TASK_DIR and can read the same records.

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const recordUsage = "usage: horde gate --record <check> <task dir> pass|fail <file> --started <sha>"

// checkNameRe is a lead check's name; it is also a file name under preship/.
var checkNameRe = regexp.MustCompile(`^[a-z0-9-]+$`)

// startedRe is a commit sha as --started takes it, abbreviated to 7 characters or more, in lower case.
var startedRe = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// PreshipRecord is <task dir>/preship/<check>.json: the lead's result of one check on one head.
type PreshipRecord struct {
	Check   string `json:"check"`
	Result  string `json:"result"` // pass or fail
	Head    string `json:"head"`
	MadeOn  string `json:"made_on,omitempty"` // the head the check ran on (set on every pass recorded by horde gate --record, and when horde ship moves a pass to Head)
	Started string `json:"started,omitempty"` // the head the check began on (--started); for the reader, no rule reads it
	File    string `json:"file"`              // the lead's notes, absolute
	SHA256  string `json:"sha256"`
	TS      string `json:"ts"`
}

func (r PreshipRecord) madeOn() string { return cmp.Or(r.MadeOn, r.Head) }

// LeadCheckRoundHeader heads a round of failed lead checks; its findings are the lead's notes, not a review's.
const LeadCheckRoundHeader = "# Fix round %d: a failed lead check on %.7s, written by horde gate\n\n" +
	"The lead ran the check(s) below on this head before ship and they failed; each finding is the lead's notes. Fix or\n" +
	"answer each one in report.json as a decisions_made entry: fixed (with the commit) or not a defect (with the reason).\n" +
	"Make one commit, rerun every Done-when command, run horde report check and " + claimAgain + ".\n"

// leadChecks are the task's lead checks in order: the profile's list, then smoke when the brief's Live smoke owner is
// "lead before ship" and the list lacks it. A missing profile lists none; an unreadable one, or a name off the form, is
// an error: a check silently dropped would ship without it.
func leadChecks(dir string) ([]string, error) {
	common, err := repo.CommonDir(dir)
	if err != nil {
		return nil, err
	}
	profile, err := os.ReadFile(filepath.Join(filepath.Dir(common), ".horde", "profile.md"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var checks []string
	for _, n := range strings.Split(profileKey(profile, "Lead checks before ship"), ",") {
		if n = strings.TrimSpace(n); n == "" || slices.Contains(checks, n) {
			continue
		}
		if !checkNameRe.MatchString(n) {
			return nil, fmt.Errorf("the profile's Lead checks before ship names %q; a check name is [a-z0-9-]+", n)
		}
		checks = append(checks, n)
	}
	// the gate and horde ship refuse a task without a brief before they get here
	brief, err := os.ReadFile(filepath.Join(dir, "brief.md"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if owner, _ := briefSmoke(brief); leadBeforeShip(owner) && !slices.Contains(checks, "smoke") {
		checks = append(checks, "smoke")
	}
	return checks, nil
}

func leadBeforeShip(owner string) bool { return strings.HasPrefix(owner, "lead before ship") }

// readPreship is the record of check; an empty one when there is none.
func readPreship(dir, check string) (PreshipRecord, error) {
	var rec PreshipRecord
	data, err := os.ReadFile(filepath.Join(dir, "preship", check+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return rec, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &rec)
	}
	if err != nil {
		return rec, fmt.Errorf("preship/%s.json: %w", check, err)
	}
	return rec, nil
}

// recordedAfter reports whether ts (RFC 3339) is strictly later than head's committer time (both truncated to whole
// seconds, since git commit timestamps have whole-second precision); false when either cannot be read.
func recordedAfter(tree, head, ts string) bool {
	at, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return false
	}
	c, err := repo.GitOut("-C", tree, "log", "-1", "--format=%cI", head)
	ct, cerr := time.Parse(time.RFC3339, c)
	return err == nil && cerr == nil && at.Truncate(time.Second).After(ct.Truncate(time.Second))
}

// leadCheckOnHead reports whether rec, the record of check, is about head, the commit to ship, where claimed is the
// stop check's head. A record on head counts when made_on is empty or names head. A record on the claimed head stands
// for a merge of the base made from it (merged) and, for a pass, for a tip of the lead's Post-accept-only commits when
// made_on names that tip or (for records written before made_on was set on every pass) when ts is strictly later than
// head's committer time (horde gate --record keeps a pass there on the claimed head, a fail on the tip is recorded on
// the tip). An older pass, on the claimed head or one before it, never saw those paths and counts by passCarries,
// which leaves out the check docs (carried): to claimed (covering base merge plus docs), to head when !merged
// (covering a pass made on an earlier Post-accept tip), or when rec.Head is claimed and made_on is a Post-accept-only
// descendant of claimed (covering a pass made on a docs tip followed by a base merge or a dropped/amended tip).
func leadCheckOnHead(tree, check string, rec PreshipRecord, claimed, head string, merged bool, globs []string) (onHead, carried bool) {
	if rec.Head == head && (rec.MadeOn == "" || rec.MadeOn == head) || rec.Head != "" && rec.Head == claimed && (merged || rec.Result == "pass" && (rec.MadeOn == head || rec.MadeOn == "" && recordedAfter(tree, head, rec.TS))) {
		return true, false
	}
	carried = passCarries(tree, check, rec, claimed, globs) ||
		!merged && head != claimed && passCarries(tree, check, rec, head, globs) ||
		rec.Result == "pass" && rec.Head != "" && rec.Head == claimed && rec.MadeOn != "" && resultCarries(tree, check, claimed, rec.MadeOn, globs)
	return carried, carried
}

// LeadCheckRefusals are the reasons why head may not ship yet, one for each lead check of the task without a pass on it by
// the gate's rule (leadCheckOnHead). It is for the ship commands built into horde (merge, pr-merge), which run no
// script that could read the records. tree is any checkout of the repository; claimed is "" for a stop check that names no
// committed head. notes name each pass that counts but was made on another commit than head.
func LeadCheckRefusals(dir, tree, claimed, head string, merged bool, globs []string) (whys, notes []string) {
	checks, err := leadChecks(dir)
	if err != nil {
		return []string{"lead checks: " + repo.OneLine(err.Error(), 200)}, nil
	}
	g := &gateRun{dir: dir, tree: tree, claimed: claimed, head: head, globs: globs}
	closed := sync.OnceValue(g.recordClosed)
	for _, c := range checks {
		rec, err := readPreship(dir, c)
		if err != nil {
			whys = append(whys, "lead check "+c+": "+repo.OneLine(err.Error(), 200))
		} else if on, _ := leadCheckOnHead(tree, c, rec, claimed, head, merged, globs); !on || rec.Result != "pass" {
			if way := closed(); way != "" {
				whys = append(whys, fmt.Sprintf("lead check %s on %.7s: %s; horde gate --record takes no result for that head: %s", c, head, g.noPass(rec), way))
			} else {
				whys = append(whys, g.awaiting(c, rec))
			}
		} else if ran := cmp.Or(rec.MadeOn, rec.Started, rec.Head); ran != head { // Started: older records written before runRecord set MadeOn on every pass
			why := "it did not see the base merged in since"
			if repo.PostAcceptOnly(tree, ran, head, globs) {
				why = postAcceptWhy
			}
			notes = append(notes, fmt.Sprintf("lead check %s: its pass was made on %.7s, not on the head %.7s (%s)", c, ran, head, why))
		}
	}
	return whys, notes
}

// recordClosed is the way on when horde gate --record takes no result that would count for the head (runRecord): the
// head is neither the claimed one, nor a Post-accept-only tip of it, nor the gate's regenerated merge of it (regenTo is set
// then), but, say, a merge of the base by the lead. "" when it takes one.
func (g *gateRun) recordClosed() string {
	const claim = "the executor must claim completion again on that head, then run the check there and record it"
	if g.claimed == "" {
		return claim
	}
	if g.head == g.claimed || repo.PostAcceptOnly(g.tree, g.claimed, g.head, g.globs) {
		return ""
	}
	sc, err := report.ReadStopCheck(g.dir)
	if err == nil {
		g.regenTo, err = regenHead(g.dir, sc, newEffBase(g.dir, func(string) {}).resolve)
	}
	switch {
	case errors.Is(err, errBaseUnresolved): // a new claim would drop what regen.json carries
		return "regen.json: " + repo.OneLine(err.Error(), 200) + "; run horde ship again once origin can be read"
	case err != nil:
		return claim + " (regen.json: " + repo.OneLine(err.Error(), 200) + ")"
	case g.regenTo == g.head:
		return ""
	}
	return claim
}

// noPass is why rec gives the head no pass.
func (g *gateRun) noPass(rec PreshipRecord) string {
	switch {
	case rec.Head != "" && rec.Head != g.head:
		return fmt.Sprintf("its %s record is on %.7s, not the head", rec.Result, rec.Head)
	case rec.Head != "":
		return fmt.Sprintf("its record says %q", rec.Result)
	}
	return "no result recorded"
}

// preship runs after a clean base check: send a fix round with every check that failed on the head (the head will
// change, so a check still missing would be spent on it), else stop at the first check without a pass on the head, go
// on (stop false) when all passed.
func (g *gateRun) preship(delivered []sentRow, bad int) (code int, stop bool) {
	checks, err := leadChecks(g.dir)
	if err != nil {
		return g.lead("lead checks: " + repo.OneLine(err.Error(), 200)), true
	}
	var failed []PreshipRecord
	missing := ""
	for _, c := range checks {
		rec, err := readPreship(g.dir, c)
		onHead, carried := leadCheckOnHead(g.tree, c, rec, g.claimed, g.head, g.regenTo == g.head, g.globs)
		if err == nil && carried {
			fmt.Fprintf(g.stdout, "lead check %s: carried over from %.7s (%s)\n", c, rec.madeOn(), postAcceptWhy)
		}
		switch {
		case err != nil:
			return g.lead("lead check " + c + ": " + repo.OneLine(err.Error(), 200)), true
		case onHead && rec.Result == "pass":
		case onHead && rec.Result == "fail":
			failed = append(failed, rec)
		case missing == "":
			missing = g.awaiting(c, rec)
		}
	}
	switch {
	case len(failed) == 0 && missing != "":
		return g.lead(missing), true
	case len(failed) == 0:
		return 0, false
	}
	var body strings.Builder
	for _, rec := range failed {
		text, err := os.ReadFile(rec.File)
		switch {
		case err != nil:
			return g.lead("lead check " + rec.Check + ": its notes are unreadable (" + repo.OneLine(err.Error(), 200) + "); record it again"), true
		case report.FileSum(rec.File) != rec.SHA256:
			return g.lead("lead check " + rec.Check + ": " + rec.File + " changed since it was recorded; record it again"), true
		}
		body.WriteString("\n" + leadFinding(rec.Check, string(text)))
	}
	names := make([]string, len(failed))
	for i, rec := range failed {
		names[i] = rec.Check
	}
	if g.mode == "subagent" {
		return g.lead("Mode: subagent: lead check " + strings.Join(names, ", ") + " failed; send the executor its notes with SendMessage yourself"), true
	}
	return g.fixRound(body.String(), len(failed), delivered, bad, leadRound, ""), true
}

// awaiting is the lead call for a check without a pass on the head: what to run and, last, the exact record command with
// the head to run it on as --started. For a check other than smoke and docs the lead may record the executor's own run
// of the check's exact command, as the executor's word (t:#354); whether its command is the check's is the lead's to say, since
// the profile names checks, not commands. That run was on the claimed head, which --record takes unless a regeneration merged the base in. It is not
// offered after a fail the lead recorded, on whatever head: a commit touching only Post-accept paths keeps an older run
// valid for the next claim, so the run may be older than the fail and its fix.
func (g *gateRun) awaiting(check string, rec PreshipRecord) string {
	what := ""
	if check == "smoke" {
		if brief, err := os.ReadFile(filepath.Join(g.dir, "brief.md")); err == nil {
			if _, bullets := briefSmoke(brief); len(bullets) > 0 {
				what = "; Smoke: " + strings.Join(bullets, "; ")
			}
		}
	}
	short := func(sha string) string {
		s, err := repo.GitOut("-C", g.tree, "rev-parse", "--short=7", sha) // longer where 7 characters are ambiguous
		if err != nil {
			return sha
		}
		return s
	}
	other := ": repeat an earlier or a refused run"
	if check != "smoke" && check != "docs" && g.regenTo != g.head && rec.Result != "fail" {
		other = ", or for the executor's own run of the check's exact command on " + short(g.claimed) + ": record that one with --started " +
			short(g.claimed) + " and name it in the notes as the executor's own word; repeat any other earlier or a refused run"
	}
	return fmt.Sprintf("lead check %s on %.7s: %s%s; run it (--started is true only for a run begun after this line on that head%s), then horde gate --record %s %s pass|fail <notes file> --started %s", check, g.head, g.noPass(rec), what, other, check, g.dir, short(g.head))
}

// leadFinding is one finding of a failed check: [smoke] and [docs] by name, [check] <name>: for any other; the notes'
// first line on the label line, the rest indented under it.
func leadFinding(check, text string) string {
	label := "- [check] " + check + ": "
	if check == "smoke" || check == "docs" {
		label = "- [" + check + "] "
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n")), "\n")
	if lines[0] == "" {
		lines[0] = "failed (the lead's notes are empty)"
	}
	out := label + lines[0] + "\n"
	for _, l := range lines[1:] {
		out += "  " + l + "\n"
	}
	return out
}

// startedAt is the full sha of the commit --started names in tree. A ref spelled like a sha is refused: git would take
// it before the abbreviation.
func startedAt(tree, sha string) (string, error) {
	sha = strings.ToLower(sha)
	if !startedRe.MatchString(sha) {
		return "", errors.New("not a commit sha of 7 characters or more")
	}
	full, err := repo.GitOut("-C", tree, "rev-parse", "--verify", sha+"^{commit}")
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(full, sha) {
		return "", fmt.Errorf("it names the commit %.7s, not a sha of its own", full)
	}
	return full, nil
}

// runRecord is `horde gate --record`: the lead's result of one lead check on the task's accepted head. The check runs for
// long on the executor's tree, so --started names the head it began on, and the result is refused unless that is the
// tree's HEAD now or a head from which resultCarries carries it there. HEAD, not the record's head: a pass on
// a post-accept tip or a regenerated merge is stored under the claimed head. A tree with uncommitted files is refused
// too, and one git cannot read whole: the check ran on code no commit holds. Edits made and undone during the run cannot be seen here, nor whether
// --started is true. A refusal writes nothing.
func runRecord(args []string, stdout, stderr io.Writer) int {
	if len(args) != 4 && (len(args) != 6 || args[4] != "--started") || args[2] != "pass" && args[2] != "fail" {
		fmt.Fprintln(stderr, recordUsage)
		return 64
	}
	check, result := args[0], args[2]
	older := "" // a refused fail writes nothing: what its refusal says of a pass that stays
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: gate --record: %s%s\n", fmt.Sprintf(format, a...), older)
		return 1
	}
	dir, err := report.ResolveTask(args[1])
	if err != nil {
		return refuse("%v", err)
	}
	checks, err := leadChecks(dir)
	if err != nil {
		return refuse("%v", err)
	}
	if !slices.Contains(checks, check) {
		list := strings.Join(checks, ", ")
		if list == "" {
			list = "none"
		}
		return refuse("%q is not a lead check of this task (its lead checks: %s; the profile's Lead checks before ship, plus smoke for a Live smoke owner \"lead before ship\")", check, list)
	}
	if prev, err := readPreship(dir, check); err == nil && result == "fail" && prev.Result == "pass" {
		older = fmt.Sprintf("; an earlier pass of %s, on %.7s, is still on record and may count: record this check again before the next gate or ship", check, prev.madeOn())
	}
	file, err := filepath.Abs(args[3])
	if err != nil {
		return refuse("%v", err)
	}
	if fi, err := os.Stat(file); err != nil || !fi.Mode().IsRegular() {
		return refuse("no notes file %s", file)
	}
	sc, err := report.ReadStopCheck(dir)
	if err != nil {
		return refuse("%v", err)
	}
	if sc.Head == "" || sc.Tree == "" {
		return refuse("stop-check.json names no head or no tree: the executor must claim completion first")
	}
	if len(args) == 4 {
		return refuse("--started <sha> is missing: the head of the executor's tree when the check began. Run git -C %s rev-parse --short HEAD before the check starts, then the check, then record it with that sha; a check begun without it is run again", sc.Tree)
	}
	// before HEAD is read, so a commit made in between shows as a moved HEAD
	dirty, err := report.Uncommitted(sc.Tree, "--ignore-submodules=none") // a changed submodule counts whatever the repository's config says
	if err != nil {
		return refuse("the executor's tree %s: %s", sc.Tree, repo.OneLine(err.Error(), 200))
	}
	if len(dirty) > 0 {
		names := strings.Join(dirty[:min(3, len(dirty))], ", ")
		if len(dirty) > 3 {
			names += fmt.Sprintf(" and %d more", len(dirty)-3)
		}
		return refuse("the executor's tree %s has uncommitted files (%s): the check ran on code that is in no commit; once the tree is clean, run the check again", sc.Tree, names)
	}
	// the check ran on the executor's tree: a tree that moved since the claim ran something else, unless the gate's
	// regeneration moved it (regen.json) or the lead's Post-accept-only commits did (postAcceptTip). The record stays on
	// the claimed head, the HORDE_HEAD a ship command reads it by; the gate carries it to the merge or the tip.
	at, err := repo.GitOut("-C", sc.Tree, "rev-parse", "HEAD")
	moved, head := err != nil || at != sc.Head, sc.Head
	madeOn := "" // the head a pass ran on (claimed head, Post-accept tip or regenerated merge), so it never stands for a later docs tip
	regen, next := "", "wait for its claim, then check that head"
	profile, perr := os.ReadFile(filepath.Join(dir, "..", "..", "profile.md"))
	if perr != nil && !errors.Is(perr, os.ErrNotExist) {
		return refuse("%v", perr)
	}
	globs := repo.ParsePostAcceptPaths(profile)
	if moved && err == nil {
		moved = postAcceptTip(sc, globs) != at
		if !moved && result == "fail" {
			head = at // a fail on the tip is the tip's, so the gate sends it; a pass stays on the claimed head (HORDE_HEAD)
		}
	}
	if moved && err == nil {
		to, rerr := regenHead(dir, sc, newEffBase(dir, func(line string) { fmt.Fprintln(stdout, line) }).resolve)
		switch {
		case rerr == nil && to == at:
			moved, madeOn = false, at
		case rerr != nil:
			regen = " (regen.json: " + repo.OneLine(rerr.Error(), 200) + ")"
			if errors.Is(rerr, errBaseUnresolved) {
				next = "run horde gate --record again once origin can be read"
			}
		}
	}
	if moved {
		return refuse("the executor's tree %s is not at the claimed head %.7s (%s)%s: %s", sc.Tree, sc.Head, cmpOr(at, err), regen, next)
	}
	started, err := startedAt(sc.Tree, args[5])
	if err != nil {
		return refuse("--started %q: %s", args[5], repo.OneLine(err.Error(), 200))
	}
	if started != at && !resultCarries(sc.Tree, check, started, at, globs) {
		return refuse("the check began on %.7s and the executor's tree is now at %.7s: the result may mix both; run the check again on %.7s", started, at, at)
	}
	if result == "pass" {
		madeOn = started
	}
	rec := PreshipRecord{Check: check, Result: result, Head: head, MadeOn: madeOn, Started: started, File: file, SHA256: report.FileSum(file), TS: time.Now().UTC().Format(time.RFC3339)}
	if err := os.MkdirAll(filepath.Join(dir, "preship"), 0o700); err != nil {
		return refuse("%v", err)
	}
	path := filepath.Join(dir, "preship", check+".json")
	if err := repo.WriteJSONMode(path, rec, 0o600); err != nil {
		return refuse("%v", err)
	}
	fmt.Fprintf(stdout, "gate: recorded %s %s on %.7s in %s\n", check, result, head, path)
	return 0
}

func cmpOr(at string, err error) string {
	if err != nil {
		return repo.OneLine(err.Error(), 200)
	}
	return "it is at " + at
}
