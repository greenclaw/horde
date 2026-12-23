package horde

// horde commit --from <dir>: puts the lead's finished files, laid out in <dir> as in the repository, into the task's
// tree. The executor can write that tree and the lead's rights reach further, so every target is checked before the
// first write, and every write goes through os.Root and replaces the file by rename, never writing through a link.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
)

// leadFile is one file of --from that differs from the tree's.
type leadFile struct {
	rel       string
	data, old []byte
	exists    bool        // in the tree, with content old
	mode      fs.FileMode // the tree's file's, 0644 for a new one
}

// leadFiles is a checked --from: what to write into the tree, and what was written, for undo.
type leadFiles struct {
	tree    *os.Root
	dirs    []string // to create, parents first
	files   []leadFile
	made    []string
	written []leadFile
	stray   []string // temporary files a failed write could not remove
}

// planFrom reads every file under from (whole files, no deletion or rename; requires a clean tree) and checks it against
// the globs and the tree before the first write; it changes nothing.
func planFrom(from, tree string, globs []string) (*leadFiles, error) {
	files, err := readFrom(from)
	if err != nil {
		return nil, err
	}
	var rels []string
	for _, f := range files {
		rels = append(rels, f.rel)
	}
	if out := repo.PostAcceptOutside(rels, globs); out != "" {
		allowed := "none"
		if len(globs) > 0 {
			allowed = strings.Join(globs, ", ")
		}
		return nil, fmt.Errorf("%s is outside Post-accept paths (%s)", out, allowed)
	}
	root, err := os.OpenRoot(tree)
	if err != nil {
		return nil, err
	}
	l := &leadFiles{tree: root}
	if err := l.check(files, tree); err != nil {
		root.Close()
		return nil, err
	}
	return l, nil
}

// check fills l with the files that differ from the tree's and the directories they need; it refuses when no file differs.
func (l *leadFiles) check(files []leadFile, tree string) error {
	var rels []string
	for i := range files {
		f := &files[i]
		rels = append(rels, f.rel)
		if err := l.target(f); err != nil {
			return err
		}
	}
	flagged, err := gitFlagged(tree, rels)
	if err != nil {
		return err
	}
	if len(flagged) > 0 {
		return fmt.Errorf("%s: flagged assume-unchanged or skip-worktree in the tree's index, so git add would pass over it; "+
			"send the executor a fix round, or leave it out of --from", strings.Join(flagged, ", "))
	}
	ignored, err := gitIgnored(tree, rels)
	if err != nil {
		return err
	}
	if len(ignored) > 0 {
		return fmt.Errorf("%s: git ignores it, so it cannot be committed", strings.Join(ignored, ", "))
	}
	for _, f := range files {
		if !f.exists || !bytes.Equal(f.old, f.data) {
			l.files = append(l.files, f)
		}
	}
	if len(l.files) == 0 {
		return errors.New("nothing to commit: the --from directory holds no file that differs from the tree's")
	}
	return nil
}

// readFrom reads the regular files under dir; anything else there, or a .git path, is an error.
func readFrom(dir string) ([]leadFile, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var files []leadFile
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case strings.EqualFold(d.Name(), ".git"):
			return fmt.Errorf("%s: a .git path; horde commit writes none", p)
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file", p)
		}
		data, err := root.ReadFile(p)
		files = append(files, leadFile{rel: p, data: data, mode: 0o644})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("--from %s: %w", dir, err)
	}
	return files, nil
}

// target checks f's path in the tree component by component (refusing symlinks, non-regular files, and case or Unicode
// spelling mismatches), and reads the file there.
func (l *leadFiles) target(f *leadFile) error {
	parts := strings.Split(f.rel, "/")
	for i := range parts {
		p := path.Join(parts[:i+1]...)
		last := i == len(parts)-1
		info, err := l.tree.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			if !last && !slices.Contains(l.dirs, p) {
				l.dirs = append(l.dirs, p)
			}
			continue // everything below is new too
		}
		if err != nil {
			return err
		}
		// a filesystem that folds case or Unicode forms finds another path under this name
		siblings, err := fs.ReadDir(l.tree.FS(), path.Dir(p))
		if err != nil {
			return err
		}
		switch {
		case !slices.ContainsFunc(siblings, func(e fs.DirEntry) bool { return e.Name() == parts[i] }):
			return fmt.Errorf("%s is spelled differently in the tree (letter case or Unicode form)", p)
		case info.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s in the tree is a symlink", p)
		case !last && !info.IsDir():
			return fmt.Errorf("%s in the tree is not a directory", p)
		case last && !info.Mode().IsRegular():
			return fmt.Errorf("%s in the tree is not a regular file", p)
		}
		if last {
			f.exists, f.mode = true, info.Mode().Perm()
			if f.old, err = l.tree.ReadFile(p); err != nil {
				return err
			}
		}
	}
	return nil
}

// gitFlagged is those of rels flagged assume-unchanged or skip-worktree: git status and git add pass over an edit of one.
// Flags on other files do not matter and survive unstage.
func gitFlagged(tree string, rels []string) ([]string, error) {
	out, err := exec.Command("git", "-C", tree, "ls-files", "-v", "-z").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files in %s: %w", tree, err)
	}
	var flagged []string
	for _, e := range strings.Split(string(out), "\x00") { // "<tag> <path>": H plain, S skip-worktree, lower case assume-unchanged
		if e != "" && !strings.HasPrefix(e, "H ") && slices.Contains(rels, e[2:]) {
			flagged = append(flagged, e[2:])
		}
	}
	return flagged, nil
}

// gitIgnored is those of rels git ignores in the tree; a tracked file is never ignored.
func gitIgnored(tree string, rels []string) ([]string, error) {
	if len(rels) == 0 {
		return nil, nil
	}
	cmd := exec.Command("git", "-C", tree, "check-ignore", "-z", "--stdin")
	cmd.Stdin = strings.NewReader("./" + strings.Join(rels, "\x00./") + "\x00") // "./": a leading ":" is no pathspec magic
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ee.ExitCode() == 1 { // none
			return nil, nil
		}
		return nil, fmt.Errorf("git check-ignore in %s: %s", tree, repo.FirstRunes(strings.TrimSpace(string(ee.Stderr)), 200))
	}
	if err != nil {
		return nil, err
	}
	ignored := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	for i := range ignored {
		ignored[i] = strings.TrimPrefix(ignored[i], "./")
	}
	return ignored, nil
}

func (l *leadFiles) paths() []string {
	var out []string
	for _, f := range l.files {
		out = append(out, f.rel)
	}
	return out
}

// write puts the files into the tree and stops at the first failure or when ctx is done; undo takes back what it did.
func (l *leadFiles) write(ctx context.Context) error {
	for _, d := range l.dirs {
		if err := l.in(d, func(dir *os.Root, name string) error { return dir.Mkdir(name, 0o755) }); err != nil {
			return err
		}
		l.made = append(l.made, d)
	}
	for _, f := range l.files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := l.replace(f.rel, f.data, f.mode); err != nil {
			return err
		}
		l.written = append(l.written, f)
	}
	return nil
}

// in calls do with rel's directory, opened component by component, and rel's name in it: a component the executor
// swapped for a symlink since the check is an error (os.Root alone follows one that stays inside the tree), and a later
// swap no longer matters.
func (l *leadFiles) in(rel string, do func(dir *os.Root, name string) error) error {
	dir, err := l.tree.OpenRoot(".")
	if err != nil {
		return err
	}
	defer func() { dir.Close() }()
	parts := strings.Split(rel, "/")
	for i, part := range parts[:len(parts)-1] {
		info, err := dir.Lstat(part)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s in the tree is no longer a directory", path.Join(parts[:i+1]...))
		}
		next, err := dir.OpenRoot(part)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		dir.Close()
		dir = next
		if opened, err := dir.Stat("."); err != nil || !os.SameFile(info, opened) {
			return fmt.Errorf("%s in the tree changed while it was opened", path.Join(parts[:i+1]...))
		}
	}
	if err := do(dir, parts[len(parts)-1]); err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	return nil
}

// replace writes a temporary file beside rel and renames it over rel: a failure leaves rel as it was, and another
// name (hard link) of the old file keeps its content. A temporary file it cannot remove goes to l.stray.
func (l *leadFiles) replace(rel string, data []byte, mode fs.FileMode) error {
	return l.in(rel, func(dir *os.Root, name string) error {
		tmp := fmt.Sprintf(".horde-commit-%d.tmp", os.Getpid())
		w, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		err = errors.Join(err, w.Chmod(mode), w.Close()) // Chmod: the umask does not count
		if err == nil {
			err = dir.Rename(tmp, name)
		}
		if err != nil && dir.Remove(tmp) != nil {
			l.stray = append(l.stray, path.Join(path.Dir(rel), tmp))
		}
		return err
	})
}

// remove removes rel; one already gone is no error.
func (l *leadFiles) remove(rel string) error {
	err := l.in(rel, func(dir *os.Root, name string) error { return dir.Remove(name) })
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// undo puts the written files back, removes the created ones, their directories and stray temporary files, and names
// what it could not.
func (l *leadFiles) undo() (left []string) {
	for _, f := range slices.Backward(l.written) {
		var err error
		if f.exists {
			err = l.replace(f.rel, f.old, f.mode)
		} else {
			err = l.remove(f.rel)
		}
		if err != nil {
			left = append(left, f.rel)
		}
	}
	slices.Reverse(l.made) // children first
	for _, rel := range slices.Concat(l.stray, l.made) {
		if l.remove(rel) != nil {
			left = append(left, rel)
		}
	}
	return left
}

// staged checks that the index differs from head in exactly the files written: git add skips a file that differs only
// in line ends git normalizes without a word.
func (l *leadFiles) staged(tree, head string) error {
	out, err := exec.Command("git", "-C", tree, "diff-index", "--cached", "--name-only", "-z", "--no-renames", head).Output()
	if err != nil {
		return err
	}
	got, want := strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 }), l.paths()
	missing := slices.DeleteFunc(slices.Clone(want), func(p string) bool { return slices.Contains(got, p) })
	extra := slices.DeleteFunc(got, func(p string) bool { return slices.Contains(want, p) })
	if len(missing) > 0 {
		return fmt.Errorf("%s: git sees no change, the file differs only in what git normalizes (line ends); "+
			"give it the tree's line ends or leave it out of --from", strings.Join(missing, ", "))
	}
	if len(extra) > 0 {
		return fmt.Errorf("%s: staged by another process meanwhile", strings.Join(extra, ", "))
	}
	return nil
}

// unstage puts the index entries of the files back to head's; the tree was clean, and every other entry keeps its flags.
func (l *leadFiles) unstage(tree, head string) error {
	cmd := exec.Command("git", "-C", tree, "--literal-pathspecs", "reset", "-q", "--pathspec-from-file=-", "--pathspec-file-nul", head)
	cmd.Stdin = strings.NewReader(strings.Join(l.paths(), "\x00"))
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git reset: %w: %s", err, strings.TrimSpace(string(b)))
	}
	return nil
}

// numstat is one "+added -removed path" line per file of the commit head..tip.
func numstat(tree, head, tip string) (string, error) {
	out, err := repo.GitOut("-C", tree, "-c", "core.quotePath=false", "diff", "--numstat", "--no-renames", "--no-ext-diff", "--no-textconv", head, tip)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if f := strings.SplitN(line, "\t", 3); len(f) == 3 { // "-" for both counts of a binary file
			fmt.Fprintf(&b, "+%s -%s %s\n", f[0], f[1], f[2])
		}
	}
	return b.String(), nil
}
