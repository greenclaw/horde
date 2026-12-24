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
)

// installSkill puts this binary's delegate skill at dst as a copy, never a link, in a horde clone too: a link makes
// whatever lies in the checkout live for every project (t:#21). What is at dst now decides:
//   - this version's copy: nothing is written;
//   - an older copy nobody edited, or a link into a horde clone (older installs made one): replaced;
//   - any other link, a dead one included: left alone with a "skill not updated" line, no error;
//   - anything else, such as an edited copy: moved to <data dir>/skill-backup/delegate-<time>, outside the skills
//     directory, where Claude Code would load it. When that fails nothing is replaced.
//
// The copy is built beside dst, its record included, and renamed into place, so a killed install leaves dst whole or
// absent and never half a copy that looks edited; the next one removes what was left beside it. Every line starts with
// "skill ": bin/horde-ship prints those alone.
func installSkill(dst string, stdout io.Writer) (err error) {
	parent := filepath.Dir(dst)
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

	next, old := filepath.Join(parent, ".delegate-new"), filepath.Join(parent, ".delegate-old")
	files, err := embeddedSkill()
	if err != nil {
		return err
	}
	fi, err := os.Lstat(dst)
	exists, edited := err == nil, false
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case fi.Mode()&fs.ModeSymlink != 0:
		foreign, err := foreignLink(dst)
		if err != nil {
			return err
		}
		if foreign != "" {
			fmt.Fprintf(stdout, "skill not updated: %s is %s; to take this version's, remove the link and run horde install again\n", dst, foreign)
			return nil
		}
	default:
		own, current := skillState(dst, files)
		if current {
			fmt.Fprintf(stdout, "skill up to date: %s\n", dst)
			return errors.Join(os.RemoveAll(next), os.RemoveAll(old))
		}
		edited = !own
	}

	if err := errors.Join(os.RemoveAll(next), os.RemoveAll(old)); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(next)) }() // no-op once renamed
	if err := writeSkill(next, files); err != nil {
		return err
	}
	if edited {
		data, err := repo.DataDir()
		if err != nil {
			return err
		}
		old = filepath.Join(data, "skill-backup", "delegate-"+time.Now().UTC().Format("20060102T150405.000Z"))
		if err := os.MkdirAll(filepath.Dir(old), 0o700); err != nil {
			return fmt.Errorf("%s was edited and cannot be backed up, so it stays: %w", dst, err)
		}
	}
	if exists {
		if err := os.Rename(dst, old); err != nil {
			return fmt.Errorf("%s cannot be moved out of the way, so it stays: %w", dst, err)
		}
	}
	if edited { // before the next step: an install killed there has named the backup
		fmt.Fprintf(stdout, "skill backup:     %s (%s was edited, or not written by horde install)\n", old, dst)
	}
	if err := os.Rename(next, dst); err != nil {
		if exists {
			err = errors.Join(err, os.Rename(old, dst))
		}
		return err
	}
	fmt.Fprintf(stdout, "skill installed:  %s\n", dst)
	if exists && !edited {
		return os.RemoveAll(old) // of a link, the link alone
	}
	return nil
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

// foreignLink says what the link dst is when it does not lead to the skill of a horde clone or a worktree of one; ""
// when it does. The module line tells: another project's skills/delegate is not horde's.
func foreignLink(dst string) (string, error) {
	target, err := os.Readlink(dst)
	if err != nil {
		return "", err
	}
	if !repo.FileExists(filepath.Join(dst, "SKILL.md")) {
		return "a dead link to " + target, nil
	}
	dir, err := filepath.EvalSymlinks(dst)
	if err != nil {
		return "", err
	}
	root := filepath.Dir(filepath.Dir(dir))
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err == nil && dir == filepath.Join(root, "skills", "delegate") &&
		slices.Contains(strings.Split(string(mod), "\n"), "module github.com/greenclaw/horde") {
		return "", nil
	}
	return "a link to " + target, nil
}

// skillState reads the directory dst. own: it holds nothing but files horde install wrote and nobody edited, each with
// the checksum its record holds or this version's; what cannot be read is not own. current: it is exactly files, with
// their record and execute bits.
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
