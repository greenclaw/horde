package horde

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/skills"
	"github.com/greenclaw/horde/workflows"
)

// shipped is one thing horde install copies from this binary into the Claude Code config directory: the delegate skill
// (a directory with a record of its checksums) or a workflow (a file with its checksum in the last line).
type shipped struct {
	label string // starts every line about it; bin/horde-ship prints the lines of these labels alone
	path  string // its place under the config directory and under a horde clone alike, with slashes
	// state reads what is at dst. own: horde install wrote it and nobody edited it; current: it is this version's.
	state func(dst string) (own, current bool)
	write func(dst string) error // creates this version's copy at a free path
}

// shippedItems lists what horde install copies: the delegate skill and every embedded workflow.
func shippedItems() ([]shipped, error) {
	files, err := embeddedSkill()
	if err != nil {
		return nil, err
	}
	items := []shipped{{
		label: "skill", path: "skills/delegate",
		state: func(dst string) (own, current bool) { return skillState(dst, files) },
		write: func(dst string) error { return writeSkill(dst, files) },
	}}
	entries, err := workflows.Files.ReadDir(".")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		data, err := workflows.Files.ReadFile(e.Name())
		if err != nil {
			return nil, err
		}
		body := string(data)
		items = append(items, shipped{
			label: "workflow", path: "workflows/" + e.Name(),
			state: func(dst string) (own, current bool) { return workflowState(dst, body) },
			// not WriteAtomicMode: a killed one leaves its temporary file among the user's workflows
			write: func(dst string) error { return os.WriteFile(dst, []byte(stampWorkflow(body)), 0o644) },
		})
	}
	return items, nil
}

// installShipped puts this binary's copy of it under claudeDir, never a link, in a horde clone too: a link makes
// whatever lies in the checkout live for every project (t:#21). What is at its place (dst) now decides:
//   - this version's copy: nothing is written;
//   - an older copy nobody edited, or a link to the same path of a horde clone (older installs made one): replaced;
//   - any other link, one that cannot be followed included: left alone with a "<label> not updated" line, no error; so is
//     everything in a linked directory (skills, workflows) that cannot be followed or is a horde clone's, whose tracked
//     files a copy would replace;
//   - anything else, such as an edited copy: moved to <data dir>/<label>-backup/<name>-<time>, outside the directory
//     where Claude Code would load it (backupShipped). When that fails nothing is replaced.
//
// The copy is built beside dst, its checksums included, and renamed into place, so a killed install leaves dst whole or
// absent and never half a copy that looks edited. The next one first puts back an old copy it finds without a dst: the only
// copy is never deleted. Nothing else in dst's directory is read or changed.
func installShipped(it shipped, claudeDir string, stdout io.Writer) (err error) {
	dst := filepath.Join(claudeDir, filepath.FromSlash(it.path))
	parent, name := filepath.Split(dst)
	parent = filepath.Clean(parent)
	if why := closedParent(parent, it); why != "" {
		fmt.Fprintf(stdout, "%s not updated: %s %s; to take this version's, remove the link and run horde install again\n", it.label, parent, why)
		return nil
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	lock, err := os.Open(parent) // two installs at once share the names below
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock %s: %w", parent, err)
	}

	next, old := filepath.Join(parent, "."+name+"-new"), filepath.Join(parent, "."+name+"-old")
	fi, err := os.Lstat(dst)
	if errors.Is(err, fs.ErrNotExist) { // an install killed between the renames below left the only copy at old
		if err := os.Rename(old, dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		fi, err = os.Lstat(dst)
	}
	exists, edited := err == nil, false
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case fi.Mode()&fs.ModeSymlink != 0:
		foreign, err := foreignLink(dst, it)
		if err != nil {
			return err
		}
		if foreign != "" {
			fmt.Fprintf(stdout, "%s not updated: %s is %s; to take this version's, remove the link and run horde install again\n", it.label, dst, foreign)
			return nil
		}
	default:
		own, current := it.state(dst)
		if current {
			fmt.Fprintf(stdout, "%s up to date: %s\n", it.label, dst)
			return errors.Join(os.RemoveAll(next), removeOld(old))
		}
		edited = !own
	}

	if err := os.RemoveAll(next); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(next)) }() // no-op once renamed
	if err := it.write(next); err != nil {
		return err
	}
	if edited {
		data, err := repo.DataDir()
		if err != nil {
			return err
		}
		backup := filepath.Join(data, it.label+"-backup", name+"-"+time.Now().UTC().Format("20060102T150405.000Z"))
		if err := backupShipped(dst, backup); err != nil {
			return fmt.Errorf("%s was edited and cannot be backed up, so it stays: %w", dst, err)
		}
		// before the next step: an install killed there has named the backup
		fmt.Fprintf(stdout, "%s backup:     %s (%s was edited, or not written by horde install)\n", it.label, backup, dst)
	}
	if exists {
		if err := removeOld(old); err != nil { // a leftover: dst and next are both whole now
			return err
		}
		if err := os.Rename(dst, old); err != nil {
			return fmt.Errorf("%s cannot be moved out of the way, so it stays: %w", dst, err)
		}
	}
	if err := os.Rename(next, dst); err != nil {
		if exists {
			err = errors.Join(err, os.Rename(old, dst))
		}
		return err
	}
	fmt.Fprintf(stdout, "%s installed:  %s\n", it.label, dst)
	return removeOld(old)
}

// removeOld removes the old copy once a whole new one is in place.
func removeOld(old string) error {
	if err := removeTree(old); err != nil {
		return fmt.Errorf("a whole copy is in place, but the old copy %s cannot be removed, remove it by hand: %w", old, err)
	}
	return nil
}

// removeTree is os.RemoveAll (of a link, the link alone) that makes directories writable first: a user's read-only one
// would stop every later install at the same leftover.
func removeTree(dir string) error {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o700) // what still cannot be removed is reported below
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// backupShipped copies dst, a directory or a file in its place, to the new directory backup and compares the two; the
// caller removes dst. A copy and not a rename: the data directory may be on another volume. Only the user can read backup
// and its parent (an edited copy may hold anything), what is in it keeps its modes. A failed copy leaves nothing there.
func backupShipped(dst, backup string) error {
	if err := os.MkdirAll(filepath.Dir(backup), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(backup, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dst)
	to := backup
	switch {
	case err != nil:
	case fi.IsDir():
		err = os.CopyFS(to, os.DirFS(dst))
	case fi.Mode().IsRegular():
		to = filepath.Join(backup, filepath.Base(dst))
		var data []byte
		if data, err = os.ReadFile(dst); err == nil {
			err = os.WriteFile(to, data, 0o600)
		}
	default:
		err = fmt.Errorf("it is neither a directory nor a file (%s)", fi.Mode().Type())
	}
	if err == nil {
		err = matchCopy(dst, to)
	}
	if err != nil {
		return errors.Join(err, removeTree(backup))
	}
	return nil
}

// matchCopy proves that src and everything under it is in its copy and gives it the modes, which os.CopyFS does not keep;
// only a directory src itself leaves its copy's mode alone.
func matchCopy(src, copied string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == src && d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		to := filepath.Join(copied, rel)
		fi, err := d.Info()
		if err != nil {
			return err
		}
		var a, b string
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			var errA, errB error
			a, errA = os.Readlink(path)
			b, errB = os.Readlink(to)
			err = errors.Join(errA, errB)
		case fi.Mode().IsRegular():
			dataA, errA := os.ReadFile(path)
			dataB, errB := os.ReadFile(to)
			a, b, err = string(dataA), string(dataB), errors.Join(errA, errB)
		}
		if err != nil {
			return err
		}
		if a != b {
			return fmt.Errorf("the copy %s differs from %s", to, path)
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return nil
		}
		return os.Chmod(to, fi.Mode().Perm())
	})
}

// embeddedSkill is the skill in this binary: file name -> content.
func embeddedSkill() (map[string]string, error) {
	entries, err := fs.ReadDir(skills.Files, "delegate")
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for _, e := range entries {
		data, err := fs.ReadFile(skills.Files, "delegate/"+e.Name())
		if err != nil {
			return nil, err
		}
		files[e.Name()] = string(data)
	}
	return files, nil
}

// skillExecutable tells the scripts by name: embed does not keep modes.
func skillExecutable(name string) bool { return strings.HasSuffix(name, ".sh") }

// writeSkill creates dir with files and their record (installed.json: name -> checksum).
func writeSkill(dir string, files map[string]string) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	record := map[string]string{}
	for name, content := range files {
		mode := os.FileMode(0o644)
		if skillExecutable(name) {
			mode = 0o755
		}
		if err := repo.WriteAtomicMode(filepath.Join(dir, name), []byte(content), mode); err != nil {
			return err
		}
		record[name] = repo.Sum(content)
	}
	return saveRecord(dir, record)
}

// foreignLink says what the link dst is when it does not lead to it.path of a horde clone or a worktree of one; "" when
// it does. The module line tells: another project's skills/delegate is not horde's.
func foreignLink(dst string, it shipped) (string, error) {
	target, err := os.Readlink(dst)
	if err != nil {
		return "", err
	}
	to, err := filepath.EvalSymlinks(dst)
	if err != nil {
		return brokenLink(target, err), nil
	}
	if inClone(to, it) {
		return "", nil
	}
	return "a link to " + target, nil
}

// brokenLink says what a link to target is that err keeps from being followed: dead only when the target does not exist.
func brokenLink(target string, err error) string {
	if errors.Is(err, fs.ErrNotExist) {
		return "a dead link to " + target
	}
	return fmt.Sprintf("a link to %s that cannot be followed (%v)", target, err)
}

// closedParent says why nothing may be written through parent, the directory of it's place: a link that cannot be
// followed, or one into a horde clone; "" for any other, a link to the user's own directory included.
func closedParent(parent string, it shipped) string {
	to, err := filepath.EvalSymlinks(parent)
	if err != nil {
		if target, linkErr := os.Readlink(parent); linkErr == nil {
			return "is " + brokenLink(target, err)
		}
		return "" // no link: not there yet, or MkdirAll names the error
	}
	if inClone(filepath.Join(to, filepath.Base(it.path)), it) {
		return "lies in a horde clone (" + to + ")"
	}
	return ""
}

// inClone reports whether place, a path without links, is it.path of a horde clone or a worktree of one.
func inClone(place string, it shipped) bool {
	root := filepath.Dir(filepath.Dir(place))
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	return err == nil && place == filepath.Join(root, filepath.FromSlash(it.path)) &&
		slices.Contains(strings.Split(string(mod), "\n"), "module github.com/greenclaw/horde")
}

// skillState reads the directory dst. own: it holds nothing but files horde install wrote and nobody edited, each with
// the checksum its record holds or this version's; what cannot be read is not own. current: it is exactly files, with
// their record and execute bits. Finder's .DS_Store and the temporary file of a killed older install count for neither.
func skillState(dst string, files map[string]string) (own, current bool) {
	entries, err := os.ReadDir(dst)
	if err != nil {
		return false, false // a file, or unreadable
	}
	record, err := loadRecord(dst)
	if err != nil {
		return false, false
	}
	sums := map[string]string{}
	for name, content := range files {
		sums[name] = repo.Sum(content)
	}
	entries = slices.DeleteFunc(entries, func(e fs.DirEntry) bool {
		return e.Type().IsRegular() && (e.Name() == ".DS_Store" || strings.HasPrefix(e.Name(), ".horde-tmp-"))
	})
	current = len(entries) == len(files)+1 && maps.Equal(record, sums)
	for _, e := range entries {
		name := e.Name()
		fi, err := e.Info()
		if err != nil || !fi.Mode().IsRegular() {
			return false, false
		}
		if name == recordName {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dst, name))
		if err != nil {
			return false, false
		}
		sum := repo.Sum(string(data))
		if sum != record[name] && sum != sums[name] {
			return false, false
		}
		current = current && sum == sums[name] && (fi.Mode().Perm()&0o100 != 0) == skillExecutable(name)
	}
	return true, current
}

// workflowStamp ends an installed workflow: the checksum of the lines above it. It is the workflow's record, in the file
// itself, so one rename puts both in place and the user's workflows directory gets no file that is not a workflow.
const workflowStamp = "// horde install: sha256 %s of the lines above\n"

func stampWorkflow(body string) string { return body + fmt.Sprintf(workflowStamp, repo.Sum(body)) }

// workflowState is shipped.state of a workflow whose text in this version is body: own when the stamp fits the lines
// above it, or when dst is body itself, copied by hand.
func workflowState(dst, body string) (own, current bool) {
	data, err := os.ReadFile(dst)
	if err != nil {
		return false, false // a directory, or unreadable
	}
	text := string(data)
	above := text[:strings.LastIndexByte(strings.TrimSuffix(text, "\n"), '\n')+1]
	return text == body || text == stampWorkflow(above), text == stampWorkflow(body)
}
