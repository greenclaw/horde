package horde

// horde commit --from <dir>: puts the lead's finished files, laid out in <dir> as in the repository, into the task's
// tree. The executor can write that tree and the lead's rights reach further, so every target is checked before the
// first write, and every write goes through os.Root and replaces the file by rename, never writing through a link.

import (
	"bytes"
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
}

// planFrom reads every file under from and checks it against the globs and the tree; it changes nothing.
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

// check fills l with the files that differ from the tree's and the directories they need.
func (l *leadFiles) check(files []leadFile, tree string) error {
	var rels []string
	for i := range files {
		f := &files[i]
		rels = append(rels, f.rel)
		if err := l.target(f); err != nil {
			return err
		}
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

// target checks f's path in the tree component by component, and reads the file there.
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

// write puts the files into the tree and stops at the first failure; undo takes back what it did.
func (l *leadFiles) write() error {
	for _, d := range l.dirs {
		if err := l.tree.Mkdir(d, 0o755); err != nil {
			return err
		}
		l.made = append(l.made, d)
	}
	for _, f := range l.files {
		if err := l.replace(f.rel, f.data, f.mode); err != nil {
			return err
		}
		l.written = append(l.written, f)
	}
	return nil
}

// replace writes a temporary file beside rel and renames it over rel: a failure leaves rel as it was, and another
// name (hard link) of the old file keeps its content.
func (l *leadFiles) replace(rel string, data []byte, mode fs.FileMode) error {
	tmp := path.Join(path.Dir(rel), fmt.Sprintf(".horde-commit-%d.tmp", os.Getpid()))
	w, err := l.tree.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	err = errors.Join(err, w.Chmod(mode), w.Close()) // Chmod: the umask does not count
	if err == nil {
		err = l.tree.Rename(tmp, rel)
	}
	if err != nil {
		return errors.Join(err, l.tree.Remove(tmp))
	}
	return nil
}

// undo puts the written files back, removes the created ones and their directories, and names what it could not.
func (l *leadFiles) undo() (left []string) {
	for _, f := range slices.Backward(l.written) {
		var err error
		if f.exists {
			err = l.replace(f.rel, f.old, f.mode)
		} else if err = l.tree.Remove(f.rel); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		if err != nil {
			left = append(left, f.rel)
		}
	}
	for _, d := range slices.Backward(l.made) {
		if err := l.tree.Remove(d); err != nil && !errors.Is(err, fs.ErrNotExist) {
			left = append(left, d)
		}
	}
	return left
}

// staged checks that the index differs from head in exactly the files written: git add skips a file flagged
// assume-unchanged, and one that differs only in line ends git normalizes, without a word.
func (l *leadFiles) staged(tree, head string) error {
	out, err := exec.Command("git", "-C", tree, "diff-index", "--cached", "--name-only", "-z", "--no-renames", head).Output()
	if err != nil {
		return err
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	want := l.paths()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("it staged %q, not %q", got, want)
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
