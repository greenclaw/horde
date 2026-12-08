package horde

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// reportStatus reads the executor's status and summary from report.json.
func reportStatus(dir string) (status, summary string) {
	var r struct{ Status, Summary string }
	data, _ := os.ReadFile(filepath.Join(dir, "report.json"))
	_ = json.Unmarshal(data, &r)
	return r.Status, r.Summary
}

// acceptedStatus: a valid report that says blocked or failed is not accepted work.
func acceptedStatus(s string) bool { return s == "success" || s == "partial_success" }

// acceptVerdict runs after every --accept rule passed.
func acceptVerdict(dir string, stdout io.Writer) int {
	status, summary := reportStatus(dir)
	if acceptedStatus(status) {
		fmt.Fprintln(stdout, "ok, status: "+status)
		return 0
	}
	fmt.Fprintf(stdout, "not accepted: the executor reports status %s\n%s\n", status, summary)
	return 1
}

var errStopHead = errors.New("stop-check.json head is not a commit id")

// commitIDRe is a full object id of a SHA-1 or a SHA-256 repository.
var commitIDRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// readStopCheck reads a task's stop check for a caller that hands its head to git. The file is executor-writable, so a
// head that is not a commit id is blanked and reported as errStopHead.
func readStopCheck(dir string) (stopCheck, error) {
	var sc stopCheck
	data, err := os.ReadFile(filepath.Join(dir, "stop-check.json"))
	if err != nil {
		return sc, err
	}
	if err := json.Unmarshal(data, &sc); err != nil {
		return sc, err
	}
	if sc.Head != "" && !commitIDRe.MatchString(sc.Head) {
		sc.Head = ""
		return sc, errStopHead
	}
	return sc, nil
}

// acceptCheck is what --accept adds: the stop hook must have checked this very report and not given up. It also
// returns the stop check it read. clock is false at ship time: a rebase rewrites modification times, so there the
// commit decides, not the clock.
func acceptCheck(dir string, stderr io.Writer, clock bool) (stopCheck, []string) {
	var sc stopCheck
	problems := acceptProblems(dir, stderr, clock, &sc)
	return sc, problems
}

func acceptProblems(dir string, stderr io.Writer, clock bool, out *stopCheck) []string {
	sc := out
	var err error
	*sc, err = readStopCheck(dir)
	var pathErr *os.PathError
	switch {
	case errors.As(err, &pathErr):
		return []string{"stop-check.json: no stop check recorded; the executor never claimed completion through the hook (it must finish with a message naming report.json)"}
	case errors.Is(err, errStopHead):
		return []string{err.Error()}
	case err != nil:
		return []string{"stop-check.json: not valid JSON; the stop check must be redone"}
	}
	switch {
	case sc.GaveUp:
		return []string{"stop-check.json: the stop hook gave up after three identical refusals, so the work was never accepted; its problems:\n- " + strings.Join(sc.Problems, "\n- ")}
	case !sc.OK:
		return []string{"stop-check.json: the last stop check did not pass"}
	case sc.ReportSHA256 == "" || sc.ReportSHA256 != fileSum(filepath.Join(dir, "report.json")):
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
	brief, _ := parseBrief(filepath.Join(dir, "brief.md"))
	newest, name, err := newestChange(sc.Tree, files, brief.base)
	if err != nil {
		return []string{"stop-check.json: cannot date the changed files: " + firstLine(err.Error()) + "; claim completion again from the task's tree"}
	}
	if newest.After(at) {
		return []string{fmt.Sprintf("stop-check.json: %s changed at %s, after the stop check at %s; the executor must claim completion again", name, newest.Format(time.RFC3339), at.Format(time.RFC3339))}
	}
	return nil
}
