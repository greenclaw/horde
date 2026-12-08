package repo

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// GitOut runs git and returns trimmed stdout; a failure carries git's own stderr, or the exec error when git did not start.
func GitOut(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(ee.Stderr)))
	case err != nil:
		return "", fmt.Errorf("cannot run git: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// CommonDir is the repository's shared git directory, the same for the main checkout and every worktree.
func CommonDir(dir string) (string, error) { return CommonDirBy(GitOut, dir) }

// CommonDirBy is CommonDir with the caller's way to run git.
func CommonDirBy(git func(args ...string) (string, error), dir string) (string, error) {
	common, err := git("-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	bare, err := git("--git-dir="+common, "rev-parse", "--is-bare-repository")
	if err != nil {
		return "", err
	}
	if bare == "true" {
		return "", fmt.Errorf("unsupported layout: %s is a bare repository, horde needs a repository with a main checkout", common)
	}
	if filepath.Base(common) != ".git" {
		return "", fmt.Errorf("unsupported layout: git dir %s has no main checkout next to it", common)
	}
	return common, nil
}

// WriteAtomic writes through a temp file in the same directory and renames it over path, so a crash never leaves a half-written file.
// The temp file is created 0o644 before the umask, like os.WriteFile did.
func WriteAtomic(path string, data []byte) error {
	return WriteAtomicMode(path, data, 0o644)
}

// WriteAtomicMode writes data to path atomically with perm. Executable modes (any execute bit set)
// are enforced with Chmod before rename; non-executable modes follow the process umask.
func WriteAtomicMode(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	var f *os.File
	var err error
	for i := 0; i < 100; i++ { // O_EXCL: retry on a name clash
		name := filepath.Join(dir, fmt.Sprintf(".horde-tmp-%d-%d", os.Getpid(), time.Now().UnixNano()))
		if f, err = os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm); !errors.Is(err, os.ErrExist) {
			break
		}
	}
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if perm&0o111 != 0 {
		if err := f.Chmod(perm); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// MainCheckout finds the main checkout from a working directory with file operations only (no git process).
// It returns the checkout only when it holds a .horde/ directory.
func MainCheckout(cwd string) (string, bool) {
	if !filepath.IsAbs(cwd) {
		return "", false
	}
	for d := filepath.Clean(cwd); ; d = filepath.Dir(d) {
		if main, found := CheckoutAt(d); found {
			fi, err := os.Stat(filepath.Join(main, ".horde"))
			return main, err == nil && fi.IsDir()
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

// CheckoutAt resolves the .git entry of d: a directory is a main checkout; a file points at a worktree's git dir,
// whose commondir leads to the shared git dir; a file without commondir (a submodule) is its own main checkout.
func CheckoutAt(d string) (string, bool) {
	git := filepath.Join(d, ".git")
	fi, err := os.Lstat(git)
	if err != nil {
		return "", false
	}
	if fi.IsDir() {
		return d, true
	}
	data, err := os.ReadFile(git)
	if err != nil {
		return "", false
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return "", false
	}
	gitdir = strings.TrimSpace(gitdir)
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(d, gitdir)
	}
	common, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return d, true
	}
	c := strings.TrimSpace(string(common))
	if !filepath.IsAbs(c) {
		c = filepath.Join(gitdir, c)
	}
	return filepath.Dir(filepath.Clean(c)), true
}
