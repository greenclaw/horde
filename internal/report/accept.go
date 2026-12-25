package report

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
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

// Accept is the acceptance of a claim whose tree the caller checks itself (horde gate): the report's rules and AcceptCheck.
// It prints the verdict to stdout and returns the stop check it read and the exit code (0 when accepted, 1 otherwise).
func Accept(dir string, stdout io.Writer) (StopCheck, int) {
	sc, ap := AcceptCheck(dir)
	problems := append(ReportProblems(dir), ap...)
	if len(problems) == 0 {
		return sc, acceptVerdict(dir, stdout)
	}
	fmt.Fprintln(stdout, strings.Join(problems, "\n"))
	return sc, 1
}

// AcceptCheck is what acceptance adds to the report's own rules: the stop hook must have checked this very report and not
// given up. It also returns the stop check it read. Whether the tree moved since is asked by `report check --accept`
// (movedSince), horde gate, ship and commit, each in its own way.
func AcceptCheck(dir string) (StopCheck, []string) {
	sc, err := ReadStopCheck(dir)
	why := ""
	var pathErr *os.PathError
	switch {
	case errors.As(err, &pathErr):
		why = "stop-check.json: no stop check recorded; the executor never claimed completion through the hook (its last message must hold the line \"Report: " + filepath.Join(dir, "report.json") + "\")"
	case errors.Is(err, ErrStopHead):
		why = err.Error()
	case err != nil:
		why = "stop-check.json: not valid JSON; the stop check must be redone"
	case sc.GaveUp:
		why = "stop-check.json: the stop hook gave up after three identical refusals, so the work was never accepted; its problems:\n- " + strings.Join(sc.Problems, "\n- ")
	case !sc.OK:
		why = "stop-check.json: the last stop check did not pass"
	case sc.ReportSHA256 == "" || sc.ReportSHA256 != FileSum(filepath.Join(dir, "report.json")):
		why = "stop-check.json: report.json changed after the stop check; the executor must claim completion again"
	default:
		return sc, nil
	}
	return sc, []string{why}
}

// movedSince says why the tree the stop check saw is no longer what the executor claimed, nil when it is. The head must be
// the claimed one, but for commits that touch only the profile's Post-accept paths. A tree clean at the claim must be clean
// still. In one that was dirty (Commit: none) no file git names may have a modification time after the claim. What git
// cannot answer is a refusal; a tree that is gone is a note.
func movedSince(dir string, sc StopCheck, stderr io.Writer) []string {
	refuse := func(format string, a ...any) []string {
		return []string{"stop-check.json: " + fmt.Sprintf(format, a...)}
	}
	const again = "; the executor must claim completion again"
	if sc.Tree != "" {
		if _, err := os.Stat(sc.Tree); errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "note: the tree %s that the stop check used no longer exists; changes after the stop check were not checked\n", sc.Tree)
			return nil
		}
	}
	if sc.Head == "" || sc.Tree == "" {
		return refuse("it names no head or no tree" + again)
	}
	top, err := repo.GitOut("-C", sc.Tree, "rev-parse", "--show-toplevel")
	if err != nil {
		return refuse("%s", FirstLine(err.Error()))
	}
	if !repo.SamePath(top, sc.Tree) { // git would answer for the checkout around it
		return refuse("%s is not the root of a git checkout%s", sc.Tree, again)
	}
	head, err := repo.GitOut("-C", sc.Tree, "rev-parse", "HEAD")
	if err != nil {
		return refuse("%s", FirstLine(err.Error()))
	}
	profile, err := os.ReadFile(filepath.Join(dir, "..", "..", "profile.md"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return refuse("Post-accept paths cannot be read: %v", err)
	}
	globs := repo.ParsePostAcceptPaths(profile)
	if head != sc.Head && !repo.PostAcceptOnly(sc.Tree, sc.Head, head, globs) {
		// PostAcceptOnly answers false for a git failure too: read the same commits once more for the reason.
		if len(globs) > 0 {
			if _, err := repo.GitOut("-C", sc.Tree, "log", "--format=", "--name-only", "--no-renames", "--ignore-submodules=none", sc.Head+".."+head); err != nil {
				return refuse("whether %.7s..%.7s touches only Post-accept paths cannot be told: %s", sc.Head, head, FirstLine(err.Error()))
			}
		}
		return refuse("the HEAD of %s moved from the claimed %.7s to %.7s%s", sc.Tree, sc.Head, head, again)
	}
	files, err := Uncommitted(sc.Tree)
	if err != nil {
		return refuse("%s: %s", sc.Tree, FirstLine(err.Error()))
	}
	if !sc.Dirty {
		if len(files) == 0 {
			return nil
		}
		if code := repo.PostAcceptOutside(files, globs); code != "" {
			return refuse("%s changed after the stop check and is not committed%s", code, again)
		}
		return refuse("%s changed after the stop check and is not committed; commit it with horde commit", files[0])
	}
	at, err := time.Parse(time.RFC3339Nano, sc.CheckedAt)
	if err != nil {
		return refuse("checked_at %q is no time, so a change after the stop check cannot be told%s", sc.CheckedAt, again)
	}
	for _, f := range files {
		if strings.HasPrefix(f, ".horde/") { // never committed, and horde writes the stop check there itself
			continue
		}
		fi, err := os.Lstat(filepath.Join(sc.Tree, f))
		// ponytail: times only. A file deleted since or put back to HEAD, one added with an old time (cp -p, mv) and an edit inside
		// a directory git names whole (a submodule, a nested repository) pass. Record git's own list at the claim if that matters.
		if errors.Is(err, os.ErrNotExist) || err == nil && fi.IsDir() {
			continue
		}
		if err != nil {
			return refuse("%v%s", err, again)
		}
		if fi.ModTime().After(at) {
			return refuse("%s changed at %s, after the stop check at %s%s", f, fi.ModTime().Format(time.RFC3339), at.Format(time.RFC3339), again)
		}
	}
	return nil
}

// Uncommitted are the modified and the untracked, not ignored, files of tree; more are further options of git status.
// git only warns about what it cannot read (a directory without permission) and exits 0, so anything it says on stderr is
// an error here.
func Uncommitted(tree string, more ...string) ([]string, error) {
	// not repo.GitOut: its trim would eat the first entry's leading space
	cmd := exec.Command("git", append([]string{"-C", tree, "--no-optional-locks", "status", "--porcelain", "-z", "--no-renames", "--untracked-files=all"}, more...)...)
	var said strings.Builder
	cmd.Stderr = &said
	out, err := cmd.Output()
	if err != nil || said.Len() > 0 {
		return nil, fmt.Errorf("cannot tell whether it is clean: git status: %s", cmp.Or(strings.TrimSpace(said.String()), fmt.Sprint(err)))
	}
	var files []string
	for _, e := range strings.Split(string(out), "\x00") {
		if e != "" {
			files = append(files, e[min(3, len(e)):]) // "XY path"
		}
	}
	return files, nil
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
