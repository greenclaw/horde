package ship

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

// TaskState derives a task's state from the files in its directory, first match wins.
// file is the one that decided the state; finished means closed or shipped.
func TaskState(dir string) (state, detail, file string, finished bool) {
	read := func(name string, v any) bool {
		data, err := os.ReadFile(filepath.Join(dir, name))
		return err == nil && json.Unmarshal(data, v) == nil
	}
	exists := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	switch {
	case exists("closed.json"):
		var c struct{ Reason string }
		read("closed.json", &c)
		return "closed", c.Reason, "closed.json", true
	case exists("ship.json"):
		var s ShipRecord
		if !read("ship.json", &s) {
			return "ship-failed", "ship.json unreadable", "ship.json", false
		}
		if s.OK {
			if s.PR == 0 && s.Proof != "" { // recorded by horde done: there is no pull request
				return "shipped", s.Proof, "ship.json", true
			}
			return "shipped", fmt.Sprintf("pr:#%d", s.PR), "ship.json", true
		}
		return "ship-failed", s.LastLine, "ship.json", false
	case exists("report.json"):
		data, err := os.ReadFile(filepath.Join(dir, "report.json"))
		if err != nil {
			return "reported", "report.json unreadable", "report.json", false
		}
		var rs struct{ Status, Summary string }
		_ = json.Unmarshal(data, &rs)
		if rs.Status == "blocked" || rs.Status == "failed" {
			summary := rs.Summary
			if r := []rune(summary); len(r) > 60 {
				summary = string(r[:60])
			}
			return rs.Status, summary, "report.json", false
		}
		var v any
		if json.Unmarshal(data, &v) != nil {
			return "reported", "report.json unreadable", "report.json", false
		}
		if r, ok := v.(map[string]any); ok && report.IsSkeleton(r) {
			return "open", "report.json not filled in yet", "report.json", false
		}
		return "reported", "", "report.json", false
	}
	return "open", "", "brief.md", false
}

// Ended reports whether a task has ended: closed.json exists, or ship.json exists and cannot be read or parsed as
// JSON, records ok: true, or has neither sends.jsonl nor stop-check.json modified strictly after it. A failed ship
// followed by a send or a new claim reopens the task.
func Ended(taskDir string) bool {
	if repo.FileExists(filepath.Join(taskDir, "closed.json")) {
		return true
	}
	shipPath := filepath.Join(taskDir, "ship.json")
	fi, err := os.Stat(shipPath)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil || fi.IsDir() {
		return true
	}
	data, err := os.ReadFile(shipPath)
	var s ShipRecord
	if err != nil || json.Unmarshal(data, &s) != nil || s.OK {
		return true
	}
	shipMod := fi.ModTime()
	for _, name := range []string{"sends.jsonl", "stop-check.json"} {
		if af, err := os.Stat(filepath.Join(taskDir, name)); err == nil && af.ModTime().After(shipMod) {
			return false
		}
	}
	return true
}

var (
	leadSessionRe = regexp.MustCompile(`(?m)Lead session:[ \t]*(.*)`)
	nextFieldRe   = regexp.MustCompile(`\s{2,}\S[^:]*:|\s+Base:`) // the next header field: two or more spaces, then a key
)

// briefLead is the Lead session field of a brief's header (the text before the first "## " section); "" when absent.
// ponytail: internal/watch briefLeadSession cuts only at Base:; lift one parser to internal/report when a third reader appears
func briefLead(path string) string {
	data, _ := os.ReadFile(path)
	header, _, _ := strings.Cut(string(data), "\n## ")
	m := leadSessionRe.FindStringSubmatch(header)
	if m == nil {
		return ""
	}
	val := m[1]
	if loc := nextFieldRe.FindStringIndex(val); loc != nil {
		val = val[:loc[0]]
	}
	return strings.TrimSpace(val)
}

// listLocalBranches returns the short names of all local branches (refs/heads/*) in main.
func listLocalBranches(main string) (map[string]bool, error) {
	out, err := repo.DoneRun(main, "git", "for-each-ref", "--format=%(refname)", "refs/heads")
	if err != nil {
		return nil, err
	}
	branches := map[string]bool{}
	if out == "" {
		return branches, nil
	}
	for _, line := range strings.Split(out, "\n") {
		if name, ok := strings.CutPrefix(line, "refs/heads/"); ok && name != "" {
			branches[name] = true
		}
	}
	return branches, nil
}

// cleanupPending reports whether a shipped session-mode task still has a linked worktree or a task branch waiting for
// horde done. Subagent tasks and tasks whose tree is the main checkout are skipped (horde done does not clean them).
// Unreadable brief.md or stop-check.json files are warned on stderr instead of silently treated as absent.
func cleanupPending(main, td, id string, wts []deck.WorktreeEntry, branches map[string]bool, stderr io.Writer) bool {
	brief, err := os.ReadFile(filepath.Join(td, "brief.md"))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "horde: warning: %s: brief.md: %v\n", id, err)
		}
		return false
	}
	if m := report.ModeRe.FindSubmatch(brief); m == nil || string(m[1]) != "session" {
		return false
	}
	var scTree string
	noStop := false
	switch sc, err := report.ReadStopCheck(td); {
	case err == nil || errors.Is(err, report.ErrStopHead):
		switch {
		case sc.Tree == "":
		case !filepath.IsAbs(sc.Tree):
			fmt.Fprintf(stderr, "horde: warning: %s: stop-check.json tree %q is not an absolute path\n", id, sc.Tree)
		case repo.SamePath(sc.Tree, main):
			return false
		default:
			scTree = sc.Tree
		}
	case errors.Is(err, os.ErrNotExist):
		noStop = true
	default:
		fmt.Fprintf(stderr, "horde: warning: %s: stop-check.json: %v\n", id, err)
	}
	wantBranches := taskBranches(id)
	for _, wt := range wts {
		if repo.SamePath(wt.Path, main) {
			if scTree == "" && slices.Contains(wantBranches, wt.Branch) {
				return false
			}
			continue
		}
		if scTree != "" && repo.SamePath(wt.Path, scTree) {
			return true
		}
		if slices.Contains(wantBranches, wt.Branch) {
			return true
		}
	}
	// A branch without a worktree is horde done's to clear unless stop-check.json names no tree (findLeftover refuses
	// that). A leftover agent-deck session without a branch is not listed: seeing it takes an agent-deck call.
	if scTree != "" || noStop {
		for _, b := range wantBranches {
			if branches[b] {
				return true
			}
		}
	}
	return false
}

// RunTasks prints one line per unfinished task (and shipped session-mode tasks whose worktree or task branch still
// exists, marked cleanup pending): ID, state, date of the deciding file, detail. --lead keeps the tasks whose brief
// names that Lead session.
func RunTasks(args []string, stdout, stderr io.Writer) int {
	const usage = "usage: horde tasks [--all] [--lead <title>] [dir]"
	all, lead, dir := false, "", ""
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--all":
			all = true
		case a == "--lead" && i+1 < len(args) && args[i+1] != "" && !strings.HasPrefix(args[i+1], "-"):
			i++
			lead = args[i]
		case strings.HasPrefix(a, "--lead=") && a != "--lead=" && !strings.HasPrefix(a, "--lead=-"):
			lead = strings.TrimPrefix(a, "--lead=")
		case strings.HasPrefix(a, "-") || dir != "":
			fmt.Fprintln(stderr, usage)
			return 64
		default:
			dir = a
		}
	}
	if dir == "" {
		dir = "."
	}
	common, err := repo.CommonDir(dir)
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	main := filepath.Dir(common)
	root := filepath.Join(main, ".horde", "tasks")
	entries, err := os.ReadDir(root) // sorted by name
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	type taskRow struct {
		id, td, state, detail, file string
		finished                    bool
	}
	var rows []taskRow
	hasShipped := false
	for _, e := range entries {
		td := filepath.Join(root, e.Name())
		if fi, err := os.Stat(filepath.Join(td, "brief.md")); err != nil || fi.IsDir() {
			continue
		}
		if lead != "" && briefLead(filepath.Join(td, "brief.md")) != lead {
			continue
		}
		state, detail, file, finished := TaskState(td)
		if state == "shipped" {
			hasShipped = true
		} else if finished && !all {
			continue
		}
		rows = append(rows, taskRow{id: e.Name(), td: td, state: state, detail: detail, file: file, finished: finished})
	}
	var wts []deck.WorktreeEntry
	var branches map[string]bool
	if hasShipped {
		if wts, err = deck.ListWorktrees(main); err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		if branches, err = listLocalBranches(main); err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
	}
	for _, r := range rows {
		if r.state == "shipped" && cleanupPending(main, r.td, r.id, wts, branches, stderr) {
			r.finished = false
			if r.detail != "" {
				r.detail += ", "
			}
			r.detail += "cleanup pending: horde done " + repo.ShellWord(r.td)
		}
		if r.finished && !all {
			continue
		}
		fi, err := os.Stat(filepath.Join(r.td, r.file))
		if err != nil {
			continue
		}
		fmt.Fprintf(stdout, "%s  %s  %s  %s\n", r.id, r.state, fi.ModTime().Format("2006-01-02"), r.detail)
	}
	return 0
}

// RunClose ends a task that will not ship by writing closed.json, then cleans up after it.
func RunClose(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		fmt.Fprintln(stderr, "usage: horde close <task dir> <reason...>")
		return 64
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: "+format+"\n", a...)
		return 1
	}
	dir := args[0]
	reason := strings.TrimSpace(strings.Join(args[1:], " "))
	switch _, err := os.Stat(filepath.Join(dir, "brief.md")); {
	case err != nil:
		return fail("%s has no brief.md", dir)
	case reason == "":
		return fail("empty reason")
	}
	if _, err := os.Stat(filepath.Join(dir, "closed.json")); err == nil {
		return fail("%s is already closed", dir)
	}
	data, err := json.MarshalIndent(map[string]string{"reason": reason, "closed_at": time.Now().Format(time.RFC3339)}, "", "  ")
	if err != nil {
		return fail("%v", err)
	}
	if err := repo.WriteAtomic(filepath.Join(dir, "closed.json"), append(data, '\n')); err != nil {
		return fail("%v", err)
	}
	if task, err := filepath.Abs(dir); err == nil {
		cleanup(task, stdout) // what it leaves behind is printed and never changes the result of the close
	}
	return 0
}
