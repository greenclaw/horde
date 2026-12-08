package horde

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"horde/internal/repo"
	"horde/internal/report"
)

// taskState derives a task's state from the files in its directory, first match wins.
// file is the one that decided the state; finished means closed or shipped.
func taskState(dir string) (state, detail, file string, finished bool) {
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
		var s shipRecord
		if !read("ship.json", &s) {
			return "ship-failed", "ship.json unreadable", "ship.json", false
		}
		if s.OK {
			if s.PR == 0 && s.Proof != "" { // recorded by horde done: there is no pull request
				return "shipped", s.Proof, "ship.json", true
			}
			return "shipped", fmt.Sprintf("#%d", s.PR), "ship.json", true
		}
		return "ship-failed", s.LastLine, "ship.json", false
	case exists("report.json"):
		if status, summary := report.ReportStatus(dir); status == "blocked" || status == "failed" {
			if rs := []rune(summary); len(rs) > 60 {
				summary = string(rs[:60])
			}
			return status, summary, "report.json", false
		}
		var v any
		if !read("report.json", &v) {
			return "reported", "report.json unreadable", "report.json", false
		}
		return "reported", "", "report.json", false
	}
	return "open", "", "brief.md", false
}

// runTasks prints one line per unfinished task: ID, state, date of the deciding file, detail.
func runTasks(args []string, stdout, stderr io.Writer) int {
	all := false
	if len(args) > 0 && args[0] == "--all" {
		all, args = true, args[1:]
	}
	if len(args) > 1 {
		fmt.Fprintln(stderr, "usage: horde tasks [--all] [dir]")
		return 64
	}
	dir := "."
	if len(args) == 1 {
		dir = args[0]
	}
	common, err := repo.CommonDir(dir)
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	root := filepath.Join(filepath.Dir(common), ".horde", "tasks")
	entries, err := os.ReadDir(root) // sorted by name
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	for _, e := range entries {
		td := filepath.Join(root, e.Name())
		if fi, err := os.Stat(filepath.Join(td, "brief.md")); err != nil || fi.IsDir() {
			continue
		}
		state, detail, file, finished := taskState(td)
		if finished && !all {
			continue
		}
		fi, err := os.Stat(filepath.Join(td, file))
		if err != nil {
			continue
		}
		fmt.Fprintf(stdout, "%s  %s  %s  %s\n", e.Name(), state, fi.ModTime().Format("2006-01-02"), detail)
	}
	return 0
}

// runClose ends a task that will not ship by writing closed.json, then cleans up after it.
func runClose(args []string, stdout, stderr io.Writer) int {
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
