package horde

// horde commit <task dir> -m <message>: commits the lead's post-accept edits in the task's tree, where a hook refuses
// the lead's own git commit. Only paths the profile's Post-accept paths name, only on the accepted head or a descendant
// that horde ship would accept; it stages and commits in that one tree and never pushes.

import (
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"

	"horde/internal/repo"
	"horde/internal/report"
	"horde/internal/ship"
)

const commitUsage = "usage: horde commit <task dir> -m <message>"

func runCommit(args []string, stdout, stderr io.Writer) int {
	var task, msg string
	switch {
	case len(args) == 3 && args[1] == "-m":
		task, msg = args[0], args[2]
	case len(args) == 3 && args[0] == "-m":
		msg, task = args[1], args[2]
	}
	if task == "" || strings.HasPrefix(task, "-") {
		fmt.Fprintln(stderr, commitUsage)
		return 64
	}
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: commit: "+format+"\n", a...)
		return 1
	}
	if strings.TrimSpace(msg) == "" {
		return refuse("empty message")
	}
	dir, err := report.ResolveTask(task)
	if err != nil {
		return refuse("%s", report.FirstLine(err.Error()))
	}
	sc, problems := report.AcceptCheck(dir, stderr, false)
	status, _ := report.ReportStatus(dir)
	switch {
	case len(problems) > 0:
		return refuse("no accepted head: %s", report.FirstLine(problems[0]))
	case !report.AcceptedStatus(status):
		return refuse("no accepted head: the report says status %q", status)
	case sc.Head == "" || sc.Dirty:
		return refuse("no accepted head: the stop check recorded no committed head; the executor must claim completion again")
	case sc.Tree == "":
		return refuse("no accepted head: stop-check.json names no tree; the executor must claim completion again")
	}
	common, err := repo.CommonDir(dir)
	if err != nil {
		return refuse("%s", report.FirstLine(err.Error()))
	}
	main := filepath.Dir(common)
	if treeCommon, err := repo.CommonDir(sc.Tree); err != nil || !repo.SamePath(treeCommon, common) {
		return refuse("the tree %s that stop-check.json names is not a tree of this repository", sc.Tree)
	}
	head, err := repo.GitOut("-C", sc.Tree, "rev-parse", "HEAD")
	if err != nil {
		return refuse("git rev-parse HEAD in %s: %s", sc.Tree, report.FirstLine(err.Error()))
	}
	globs := ship.PostAcceptPaths(filepath.Join(main, ".horde", "profile.md"))
	if why := ship.PostAcceptRefusal(main, dir, sc.Head, head, globs); why != "" {
		return refuse("the tree's HEAD %.12s is not the accepted head %.12s or a descendant past it only in Post-accept paths (%s)", head, sc.Head, why)
	}
	out, err := exec.Command("git", "-C", sc.Tree, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames").Output()
	if err != nil {
		return refuse("git status in %s: %v", sc.Tree, err)
	}
	var paths, outside []string
	for _, e := range strings.Split(string(out), "\x00") {
		if len(e) < 4 {
			continue
		}
		p := e[3:] // "XY path"; --no-renames: never a second path
		paths = append(paths, p)
		matched := false
		for _, g := range globs {
			matched = matched || repo.MatchPostAcceptGlob(g, p)
		}
		if !matched {
			outside = append(outside, p)
		}
	}
	if len(paths) == 0 {
		return refuse("no changes in %s", sc.Tree)
	}
	if len(outside) > 0 {
		verb, allowed := "is", "none"
		if len(outside) > 1 {
			verb = "are"
		}
		if len(globs) > 0 {
			allowed = strings.Join(globs, ", ")
		}
		return refuse("%s %s outside Post-accept paths (%s)", strings.Join(outside, ", "), verb, allowed)
	}
	// literal pathspecs: a path with glob characters stages itself only
	add := exec.Command("git", "-C", sc.Tree, "--literal-pathspecs", "add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul")
	add.Stdin = strings.NewReader(strings.Join(paths, "\x00"))
	if b, err := add.CombinedOutput(); err != nil {
		return refuse("git add in %s failed: %s", sc.Tree, report.FirstLine(strings.TrimSpace(string(b))+" "+err.Error()))
	}
	if b, err := exec.Command("git", "-C", sc.Tree, "commit", "-q", "-m", msg).CombinedOutput(); err != nil {
		return refuse("git commit in %s failed (the paths stay staged): %s", sc.Tree, report.FirstLine(strings.TrimSpace(string(b))+" "+err.Error()))
	}
	tip, _ := repo.GitOut("-C", sc.Tree, "rev-parse", "HEAD")
	branch, _ := repo.GitOut("-C", sc.Tree, "symbolic-ref", "--short", "-q", "HEAD")
	fmt.Fprintf(stdout, "committed %.12s on %s: %d path(s); not pushed\n", tip, branch, len(paths))
	return 0
}
