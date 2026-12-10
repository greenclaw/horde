package horde

// horde commit <task dir> -m <message>: commits the lead's post-accept edits in the task's tree, where a hook refuses
// the lead's own git commit. Only paths the profile's Post-accept paths name, only on the accepted head or a descendant
// that horde ship would accept; it stages and commits in that one tree and never pushes.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"horde/internal/deck"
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
	undo, err := withGitConfig(commitGitConfig)
	if err != nil {
		return refuse("%v", err)
	}
	defer undo()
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
	case sc.Head == "":
		return refuse("no accepted head: the stop check recorded no head; the executor must claim completion again")
	case sc.Tree == "":
		return refuse("no accepted head: stop-check.json names no tree; the executor must claim completion again")
	}
	common, err := repo.CommonDir(dir)
	if err != nil {
		return refuse("%s", report.FirstLine(err.Error()))
	}
	main := filepath.Dir(common)
	// stop-check.json is executor-writable: the tree it names must be the worktree checked out on the task's branch, and
	// every git call runs at that worktree's root (status paths are root-relative, add pathspecs cwd-relative)
	wts, err := deck.ListWorktrees(main)
	if err != nil {
		return refuse("%s", report.FirstLine(err.Error()))
	}
	wt, err := deck.WorktreeByTask(wts, filepath.Base(dir))
	if err != nil {
		return refuse("%s", report.FirstLine(err.Error()))
	}
	if top, err := repo.GitOut("-C", sc.Tree, "rev-parse", "--show-toplevel"); err != nil || !repo.SamePath(top, wt.Path) {
		return refuse("the tree %s that stop-check.json names is not the worktree %s of the task branch %s", sc.Tree, wt.Path, wt.Branch)
	}
	tree := wt.Path
	if key, err := repoDriver(tree); err != nil || key != "" {
		if err != nil {
			return refuse("git config in %s: %s", tree, report.FirstLine(err.Error()))
		}
		return refuse("the repository's own git config defines %s; horde commit runs no filter or merge driver", key)
	}
	head, err := repo.GitOut("-C", tree, "rev-parse", "HEAD")
	if err != nil {
		return refuse("git rev-parse HEAD in %s: %s", tree, report.FirstLine(err.Error()))
	}
	globs := ship.PostAcceptPaths(filepath.Join(main, ".horde", "profile.md"))
	if why := ship.PostAcceptRefusal(main, dir, sc.Head, head, globs); why != "" {
		return refuse("the tree's HEAD %.12s is not the accepted head %.12s or a descendant past it only in Post-accept paths (%s)", head, sc.Head, why)
	}
	// --ignore-submodules=dirty: no child git status inside a nested repository, whose own config could name a filter
	out, err := exec.Command("git", "-C", tree, "status", "--porcelain=v2", "-z", "--untracked-files=all", "--no-renames",
		"--ignore-submodules=dirty").Output()
	if err != nil {
		return refuse("git status in %s: %v", tree, err)
	}
	var paths, outside, nested []string
	for _, e := range strings.Split(string(out), "\x00") {
		var p string
		sub := false
		switch f := strings.Split(e, " "); {
		case e == "":
			continue
		case f[0] == "1" && len(f) >= 9: // 1 XY sub mH mI mW hH hI path; --no-renames: never a "2" entry
			p, sub = strings.Join(f[8:], " "), strings.HasPrefix(f[2], "S")
		case f[0] == "u" && len(f) >= 11: // u XY sub m1 m2 m3 mW h1 h2 h3 path
			p, sub = strings.Join(f[10:], " "), strings.HasPrefix(f[2], "S")
		case f[0] == "?":
			p = e[2:]
			sub = strings.HasSuffix(p, "/") // with --untracked-files=all only a nested repository stays a directory
		default:
			return refuse("git status in %s: unexpected entry %q", tree, repo.FirstRunes(e, 80))
		}
		paths = append(paths, p)
		if sub {
			nested = append(nested, strings.TrimSuffix(p, "/"))
		}
		matched := false
		for _, g := range globs {
			matched = matched || repo.MatchPostAcceptGlob(g, p)
		}
		if !matched {
			outside = append(outside, p)
		}
	}
	// git add and git commit run git inside a submodule under its own config: horde commit commits none
	if len(nested) > 0 {
		return refuse("%s: a nested repository or submodule; horde commit commits none", strings.Join(nested, ", "))
	}
	if len(paths) == 0 {
		return refuse("no changes in %s", tree)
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
	// the executor's index as it is, restored when the add or the commit fails (a hook, signing): its next claim must
	// not find paths staged that it never staged
	index, err := repo.GitOut("-C", tree, "write-tree")
	if err != nil {
		return refuse("the index of %s cannot be saved (unmerged paths?): %s", tree, report.FirstLine(err.Error()))
	}
	failed := func(what string, err error) int {
		why := report.FirstLine(err.Error())
		if _, rerr := repo.GitOut("-C", tree, "read-tree", index); rerr != nil {
			return refuse("%s in %s failed (%s), and restoring its index to tree %s failed too: %s", what, tree, why, index, report.FirstLine(rerr.Error()))
		}
		return refuse("%s in %s failed, its index is restored: %s", what, tree, why)
	}
	// literal pathspecs: a path with glob characters stages itself only
	add := exec.Command("git", "-C", tree, "--literal-pathspecs", "add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul")
	add.Stdin = strings.NewReader(strings.Join(paths, "\x00"))
	if b, err := add.CombinedOutput(); err != nil {
		return failed("git add", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(b))))
	}
	// no hook runs (commitGitConfig, --no-verify); stdin is /dev/null, so a prompt fails instead of waiting
	if _, err := repo.DoneRunFor(commitTimeout, nil, tree, "git", "commit", "-q", "--no-verify", "-m", msg); err != nil {
		return failed("git commit", err)
	}
	tip, _ := repo.GitOut("-C", tree, "rev-parse", "HEAD")
	fmt.Fprintf(stdout, "committed %.12s on %s: %d path(s); not pushed\n", tip, wt.Branch, len(paths))
	return 0
}

// commitTimeout bounds git commit.
const commitTimeout = 10 * time.Minute

// commitGitConfig holds for every git process horde commit starts, its own and ship.PostAcceptRefusal's. The executor
// can write the repository's git dir (hooks, config) and the lead runs horde commit with its own rights: no hook, no
// fsmonitor, no pager and no signing program of the repository's may run. A beck runs it inside its sandbox (it is not
// in beckExcluded), so planted code gains nothing there either.
var commitGitConfig = [][2]string{
	{"core.hooksPath", "/dev/null"}, {"core.fsmonitor", "false"}, {"core.pager", "cat"}, {"commit.gpgSign", "false"},
}

// withGitConfig adds kv to this process's GIT_CONFIG_COUNT entries, which git reads like -c, and returns the undo.
func withGitConfig(kv [][2]string) (func(), error) {
	count, had := os.LookupEnv("GIT_CONFIG_COUNT")
	n := 0
	if had {
		var err error
		if n, err = strconv.Atoi(count); err != nil || n < 0 {
			return nil, fmt.Errorf("GIT_CONFIG_COUNT is %q, not a count", count)
		}
	}
	for i, p := range kv {
		os.Setenv(fmt.Sprintf("GIT_CONFIG_KEY_%d", n+i), p[0])
		os.Setenv(fmt.Sprintf("GIT_CONFIG_VALUE_%d", n+i), p[1])
	}
	os.Setenv("GIT_CONFIG_COUNT", strconv.Itoa(n+len(kv)))
	return func() {
		for i := range kv {
			os.Unsetenv(fmt.Sprintf("GIT_CONFIG_KEY_%d", n+i))
			os.Unsetenv(fmt.Sprintf("GIT_CONFIG_VALUE_%d", n+i))
		}
		if had {
			os.Setenv("GIT_CONFIG_COUNT", count)
		} else {
			os.Unsetenv("GIT_CONFIG_COUNT")
		}
	}, nil
}

// repoDriver names the first filter or merge driver the repository's own config (local or worktree scope, includes
// counted) defines: git status and add run filters and merge-tree runs merge drivers, chosen by .gitattributes, and a
// sandbox can write both; a driver of the user's global config (git-lfs) is out of its reach. "" when there is none.
func repoDriver(tree string) (string, error) {
	cmd := exec.Command("git", "-C", tree, "config", "--show-scope", "--get-regexp", `^(filter\.|merge\..*\.driver$)`)
	out, err := cmd.Output()
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && ee.ExitCode() == 1 {
		return "", nil // no such key
	} else if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		scope, rest, _ := strings.Cut(line, "\t")
		if scope == "local" || scope == "worktree" {
			key, _, _ := strings.Cut(rest, " ")
			return key, nil
		}
	}
	return "", nil
}
