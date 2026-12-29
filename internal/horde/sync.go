package horde

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/greenclaw/horde/internal/repo"
)

const syncUsage = "usage: horde sync [dir]"

// runSync is horde sync: it fast-forwards the main checkout of dir's repository (never an executor worktree) to origin's
// default branch, and only that, printing `sync: <old short> -> <new short>` or `sync: up to date`.
// A dispatcher's way to keep its main checkout current (its git merge, pull, checkout, reset and rebase are denied,
// beckGitDeny; `horde sync` and `horde sync *` are in beckExcluded). It refuses, changing nothing, unless the main
// checkout is on that branch with a clean tracked tree, no merge, rebase, cherry-pick or revert in progress, origin is a
// descendant of HEAD, the repository's own config defines no filter or merge driver (repo.RepoDriver), and this process can
// write every path the fast-forward changes (in a sandbox the closed entries are not writable, so a sandboxed run refuses
// instead of half-updating the tree).
func runSync(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 || len(args) == 1 && strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, syncUsage)
		return 64
	}
	dir := "."
	if len(args) == 1 {
		dir = args[0]
	}
	msg, err := syncMain(dir)
	if err != nil {
		fmt.Fprintln(stdout, "sync: refused:", err)
		return 1
	}
	fmt.Fprintln(stdout, "sync:", msg)
	return 0
}

func syncMain(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	main, err := beckMain(abs)
	if err != nil {
		return "", err
	}
	if d, err := repo.RepoDriver(main); err != nil {
		return "", fmt.Errorf("cannot read the git config of %s: %v", main, err)
	} else if d != "" {
		return "", fmt.Errorf("the repository's own config defines %s, which git would run on the update; update %s yourself", d, main)
	}
	env, err := repo.GitConfigEnv(os.Environ(), repo.SafeGit)
	if err != nil {
		return "", err
	}
	gitRaw := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = main, env
		out, err := cmd.Output()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				err = fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
			}
			return "", err
		}
		return string(out), nil
	}
	git := func(args ...string) (string, error) {
		out, err := gitRaw(args...)
		return strings.TrimSpace(out), err
	}
	sym, err := git("ls-remote", "--symref", "origin", "HEAD")
	if err != nil {
		return "", err
	}
	def := ""
	if ref, _, ok := strings.Cut(sym, "\tHEAD"); ok {
		def = strings.TrimPrefix(strings.TrimPrefix(ref, "ref:"), " ")
		def = strings.TrimPrefix(strings.TrimSpace(def), "refs/heads/")
	}
	if def == "" || strings.ContainsAny(def, " \n") {
		return "", fmt.Errorf("origin names no default branch (git ls-remote --symref origin HEAD: %q)", sym)
	}
	branch, err := git("symbolic-ref", "-q", "--short", "HEAD")
	if err != nil || branch != def {
		return "", fmt.Errorf("%s is on %q, not on origin's default branch %s", main, branch, def)
	}
	for _, f := range []string{"MERGE_HEAD", "rebase-merge", "rebase-apply", "CHERRY_PICK_HEAD", "REVERT_HEAD", "sequencer", "BISECT_LOG"} {
		p, err := git("rev-parse", "--git-path", f)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(main, p)
		}
		if _, err := os.Lstat(p); err == nil {
			return "", fmt.Errorf("%s is in progress in %s", f, main)
		}
	}
	if st, err := gitRaw("status", "--porcelain", "--untracked-files=no"); err != nil {
		return "", err
	} else if st = strings.TrimRight(st, "\r\n"); st != "" {
		return "", fmt.Errorf("tracked files are changed in %s: %s", main, repo.OneLine(st, 200))
	}
	remote := "refs/remotes/origin/" + def
	if _, err := git("fetch", "-q", "origin", "+refs/heads/"+def+":"+remote); err != nil {
		return "", err
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	tip, err := git("rev-parse", remote)
	if err != nil {
		return "", err
	}
	if head == tip {
		return "up to date", nil
	}
	anc := exec.Command("git", "merge-base", "--is-ancestor", "HEAD", remote)
	anc.Dir, anc.Env = main, env
	if err := anc.Run(); err != nil {
		if ee := (*exec.ExitError)(nil); !errors.As(err, &ee) || ee.ExitCode() != 1 {
			return "", fmt.Errorf("git merge-base --is-ancestor HEAD %s: %v", remote, err)
		}
		return "", fmt.Errorf("HEAD %s is not an ancestor of origin/%s %s (diverged or ahead); nothing changed", head[:7], def, tip[:7])
	}
	names, err := gitRaw("diff", "--no-renames", "--name-only", "-z", "HEAD", remote)
	if err != nil {
		return "", err
	}
	if bad := syncUnwritable(main, strings.Split(strings.Trim(names, "\x00"), "\x00")); len(bad) > 0 {
		return "", fmt.Errorf("cannot write %s (a sandboxed run cannot write the closed entries: run horde sync %s bare); nothing changed", strings.Join(bad, ", "), repo.ShellWord(main))
	}
	if _, err := git("merge", "--ff-only", "-q", remote); err != nil {
		return "", err
	}
	return head[:7] + " -> " + tip[:7], nil
}

// syncUnwritable names every path (relative to main) the fast-forward would change that this process cannot write: an
// existing file (a symlink is replaced, so only its directory counts) and the nearest existing directory above it, by
// access(2), which the macOS sandbox answers too (a denyWrite path reads as not writable); a path not on disk yet by
// creating it (its missing directories, then the file with O_EXCL) and removing it again, since a sandbox rule can be a
// glob (<main>/*.go) or name a path that does not exist, which access(2) on the directory cannot see.
func syncUnwritable(main string, rel []string) []string {
	const wOK = 2
	var bad []string
	for _, r := range rel {
		if r == "" {
			continue
		}
		p := filepath.Join(main, r)
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink == 0 && syscall.Access(p, wOK) != nil {
			bad = append(bad, r)
			continue
		}
		d := filepath.Dir(p)
		for {
			if _, err := os.Lstat(d); err == nil || d == main || d == filepath.Dir(d) {
				break
			}
			d = filepath.Dir(d)
		}
		if syscall.Access(d, wOK) != nil {
			bad = append(bad, r)
			continue
		}
		if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) && !syncProbeCreate(d, p) {
			bad = append(bad, r)
		}
	}
	return bad
}

// syncProbeCreate creates p (a file) and every missing directory between d (which exists) and it, then removes all it
// created; false when any step fails. ponytail: a kill between create and remove leaves an empty file or directory, which
// git then names as an untracked file in the way.
func syncProbeCreate(d, p string) bool {
	var made []string
	defer func() {
		for i := len(made) - 1; i >= 0; i-- {
			os.Remove(made[i])
		}
	}()
	rel, err := filepath.Rel(d, filepath.Dir(p))
	if err != nil {
		return false
	}
	cur := d
	if rel != "." {
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			cur = filepath.Join(cur, part)
			if err := os.Mkdir(cur, 0o755); err != nil {
				return false
			}
			made = append(made, cur)
		}
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return false
	}
	made = append(made, p)
	return f.Close() == nil
}
