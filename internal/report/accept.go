package report

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"horde/internal/repo"
)

// ReportStatus reads the executor's status and summary from report.json.
func ReportStatus(dir string) (status, summary string) {
	var r struct{ Status, Summary string }
	data, _ := os.ReadFile(filepath.Join(dir, "report.json"))
	_ = json.Unmarshal(data, &r)
	return r.Status, r.Summary
}

// AcceptedStatus: a valid report that says blocked or failed is not accepted work.
func AcceptedStatus(s string) bool { return s == "success" || s == "partial_success" }

// acceptVerdict runs after every --accept rule passed.
func acceptVerdict(dir string, stdout io.Writer) int {
	status, summary := ReportStatus(dir)
	if AcceptedStatus(status) {
		fmt.Fprintln(stdout, "ok, status: "+status)
		return 0
	}
	fmt.Fprintf(stdout, "not accepted: the executor reports status %s\n%s\n", status, summary)
	return 1
}

var ErrStopHead = errors.New("stop-check.json head is not a commit id")

// CommitIDRe is a full object id of a SHA-1 or a SHA-256 repository.
var CommitIDRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// ReadStopCheck reads a task's stop check for a caller that hands its head to git. The file is executor-writable, so a
// head that is not a commit id is blanked and reported as ErrStopHead.
func ReadStopCheck(dir string) (StopCheck, error) {
	var sc StopCheck
	data, err := os.ReadFile(filepath.Join(dir, "stop-check.json"))
	if err != nil {
		return sc, err
	}
	if err := json.Unmarshal(data, &sc); err != nil {
		return sc, err
	}
	if sc.Head != "" && !CommitIDRe.MatchString(sc.Head) {
		sc.Head = ""
		return sc, ErrStopHead
	}
	return sc, nil
}

// AcceptCheck is what --accept adds: the stop hook must have checked this very report and not given up. It also
// returns the stop check it read. clock is false at ship time: a rebase rewrites modification times, so there the
// commit decides, not the clock.
func AcceptCheck(dir string, stderr io.Writer, clock bool) (StopCheck, []string) {
	var sc StopCheck
	problems := acceptProblems(dir, stderr, clock, &sc)
	return sc, problems
}

func acceptProblems(dir string, stderr io.Writer, clock bool, out *StopCheck) []string {
	sc := out
	var err error
	*sc, err = ReadStopCheck(dir)
	var pathErr *os.PathError
	switch {
	case errors.As(err, &pathErr):
		return []string{"stop-check.json: no stop check recorded; the executor never claimed completion through the hook (it must finish with a message naming report.json)"}
	case errors.Is(err, ErrStopHead):
		return []string{err.Error()}
	case err != nil:
		return []string{"stop-check.json: not valid JSON; the stop check must be redone"}
	}
	switch {
	case sc.GaveUp:
		return []string{"stop-check.json: the stop hook gave up after three identical refusals, so the work was never accepted; its problems:\n- " + strings.Join(sc.Problems, "\n- ")}
	case !sc.OK:
		return []string{"stop-check.json: the last stop check did not pass"}
	case sc.ReportSHA256 == "" || sc.ReportSHA256 != FileSum(filepath.Join(dir, "report.json")):
		return []string{"stop-check.json: report.json changed after the stop check; the executor must claim completion again"}
	}
	if sc.Tree == "" || !clock {
		return nil
	}
	if _, err := os.Stat(sc.Tree); err != nil {
		fmt.Fprintf(stderr, "note: the tree %s that the stop check used no longer exists; changes after the stop check were not checked\n", sc.Tree)
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, sc.CheckedAt)
	if err != nil {
		return nil
	}
	var files []string
	if data, err := os.ReadFile(filepath.Join(dir, "report.json")); err == nil {
		var r map[string]any
		if json.Unmarshal(data, &r) == nil {
			files = changedList(r)
		}
	}
	brief, _ := ParseBrief(filepath.Join(dir, "brief.md"))
	newest, name, err := newestChange(sc.Tree, files, brief.Base)
	if err != nil {
		return []string{"stop-check.json: cannot date the changed files: " + FirstLine(err.Error()) + "; claim completion again from the task's tree"}
	}
	if !newest.After(at) {
		return nil
	}
	refuse := func(name string, newest time.Time, why string) []string {
		return []string{fmt.Sprintf("stop-check.json: %s changed at %s, after the stop check at %s%s; the executor must claim completion again", name, newest.Format(time.RFC3339), at.Format(time.RFC3339), why)}
	}
	// A change under the profile's Post-accept paths (a lead's docs fix) does not void the check, as horde ship
	// accepts commits touching only them.
	rule, err := readDocsRule(dir, sc.Tree)
	if err != nil {
		return refuse(name, newest, " (Post-accept paths not applied: "+FirstLine(err.Error())+")")
	}
	if len(rule.globs) == 0 {
		return refuse(name, newest, "")
	}
	for _, c := range commandChecks(dir) {
		if rule.readsDocs(c) {
			return refuse(name, newest, " (Post-accept paths exemption off: the Docs check "+c+" reads them)")
		}
	}
	// Only a deletion after the stop check turns the exemption off: since its head, when HEAD descends from it.
	since := brief.Base
	if sc.Head != "" && exec.Command("git", "-C", sc.Tree, "merge-base", "--is-ancestor", sc.Head, "HEAD").Run() == nil {
		since = sc.Head
	}
	dated, gone, err := datedOutside(sc.Tree, presentFiles(sc.Tree, files), since, rule.globs)
	if err != nil {
		return refuse(name, newest, " (Post-accept paths not applied: "+FirstLine(err.Error())+")")
	}
	var code datedFile
	var exempt []string
	for _, f := range dated {
		switch {
		case !f.mod.After(at):
		case f.docs:
			if !slices.Contains(exempt, f.rel) {
				exempt = append(exempt, f.rel)
			}
		case f.mod.After(code.mod):
			code = f
		}
	}
	if code.rel != "" {
		why := ""
		if gone != "" && isDocs(rule.globs, code.rel) {
			why = " (Post-accept paths exemption off: " + gone + " is gone)"
		}
		return refuse(code.rel, code.mod, why)
	}
	if len(exempt) > 0 {
		fmt.Fprintf(stderr, "note: changed after the stop check, exempt as Post-accept paths: %s\n", strings.Join(exempt, ", "))
	}
	return nil
}

type StopCheck struct {
	OK           bool     `json:"ok"`
	GaveUp       bool     `json:"gave_up,omitempty"`
	Problems     []string `json:"problems,omitempty"`
	CheckedAt    string   `json:"checked_at"`
	ReportSHA256 string   `json:"report_sha256,omitempty"`
	Tree         string   `json:"tree,omitempty"`
	Head         string   `json:"head,omitempty"` // HEAD of the checked tree; empty in a file written by an older binary
	Dirty        bool     `json:"dirty"`          // tracked files of that tree had uncommitted changes
	Key          string   `json:"key"`
	Session      string   `json:"session"`
}

// commandChecks is the command checks of the task's report.json.
func commandChecks(dir string) []string {
	var r struct {
		DoneWhen []struct{ Check, Kind string } `json:"done_when"`
	}
	data, _ := os.ReadFile(filepath.Join(dir, "report.json"))
	_ = json.Unmarshal(data, &r) // the schema check already refused a broken report
	var out []string
	for _, d := range r.DoneWhen {
		if d.Kind == "command" {
			out = append(out, d.Check)
		}
	}
	return out
}

// presentFiles drops the listed changed files that are not on disk: a deletion the stop check already saw must not
// turn the exemption off; one after it shows in git's diff since the stop check's head.
func presentFiles(tree string, changed []string) []string {
	top, err := repo.GitOut("-C", tree, "rev-parse", "--show-toplevel")
	if err != nil {
		return changed // datedOutside reports the same failure
	}
	exists := func(f string) bool {
		p, ok := expandHomePath(strings.TrimSpace(f))
		if !ok {
			return true // let datedOutside judge it
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(top, p)
		}
		_, err := os.Lstat(p)
		return err == nil
	}
	var out []string
	for _, f := range changed {
		first, _, _ := strings.Cut(strings.TrimSpace(f), " ") // "main.go (what changed)"
		if exists(f) || exists(first) {
			out = append(out, f)
		}
	}
	return out
}
