package horde

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/skills"
)

// findDelegateSkill locates <main>/skills/delegate when cwd is in a horde clone or a worktree of it. Another project's
// skills/delegate is not horde's: its module line tells.
func findDelegateSkill(cwd string) (string, bool) {
	if !filepath.IsAbs(cwd) {
		return "", false
	}
	for d := filepath.Clean(cwd); ; d = filepath.Dir(d) {
		if main, found := repo.CheckoutAt(d); found {
			mod, err := os.ReadFile(filepath.Join(main, "go.mod"))
			skillDir := filepath.Join(main, "skills", "delegate")
			ok := err == nil && slices.Contains(strings.Split(string(mod), "\n"), "module github.com/greenclaw/horde") &&
				repo.FileExists(filepath.Join(skillDir, "SKILL.md"))
			return skillDir, ok
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

// skillPlan is how horde install puts the delegate skill at dst, decided before it writes anything.
type skillPlan struct {
	dst  string
	src  string // the clone's skill to link to; "" outside a clone: the embedded files are copied
	link bool   // dst is a symlink now
	copy bool   // dst is horde's own unedited copy now, and the link replaces it
	kept string // why dst stays untouched; "" when it is written
}

// planSkill decides how horde install places the delegate skill at dst before anything is written. In a horde clone or
// its worktree (findDelegateSkill), dst becomes a symlink to the main checkout's skill, replacing an existing symlink
// or horde's own unedited copy and refusing anything else. Elsewhere it copies the embedded files (skills.Files, .sh
// mode 0755) with checksums in installed.json over horde's own unedited copy only; an edited copy, a foreign file, or
// any symlink (dead ones named) is left untouched with a line explaining how to take the new version.
func planSkill(cwd, dst string) (skillPlan, error) {
	p := skillPlan{dst: dst}
	src, inClone := findDelegateSkill(cwd)
	if inClone {
		p.src = src
	}
	fi, err := os.Lstat(dst)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return p, nil
	case err != nil:
		return p, err
	}
	p.link = fi.Mode()&os.ModeSymlink != 0
	switch {
	case inClone && !p.link && ownSkillCopy(dst, true) && repo.FileExists(filepath.Join(dst, "SKILL.md")):
		p.copy = true // go install came first, the clone later
	case inClone && !p.link:
		return p, fmt.Errorf("%s already exists and is not a symlink; move it away to link this clone's skill", dst)
	case inClone:
	case p.link:
		target, err := os.Readlink(dst)
		if err != nil {
			return p, err
		}
		p.kept = "a link to " + target
		if !repo.FileExists(filepath.Join(dst, "SKILL.md")) {
			p.kept = "a dead link to " + target
		}
	case !ownSkillCopy(dst, false):
		p.kept = "edited, or not written by horde install"
	}
	return p, nil
}

// ownSkillCopy reports whether dst is a copy horde install wrote and nobody edited, told as horde init tells its managed
// files: each skill file there has the checksum its record (installed.json) holds, or is this version's. An empty
// directory counts; one that holds only other files does not. With only, any other file beside the skill's says no.
func ownSkillCopy(dst string, only bool) bool {
	entries, err := os.ReadDir(dst)
	if err != nil {
		return false // a file, or unreadable
	}
	record, err := loadRecord(dst)
	if err != nil {
		return false
	}
	known := len(entries) == 0
	for _, e := range entries {
		want, err := fs.ReadFile(skills.Files, "delegate/"+e.Name())
		if err != nil && record[e.Name()] == "" {
			if only && e.Name() != recordName {
				return false
			}
			continue // not a skill file
		}
		got, err := os.ReadFile(filepath.Join(dst, e.Name()))
		if err != nil || !e.Type().IsRegular() || string(got) != string(want) && repo.Sum(string(got)) != record[e.Name()] {
			return false
		}
		known = true
	}
	return known
}

// write links or copies the skill as planned and says what it did.
func (p skillPlan) write(stdout io.Writer) error {
	if p.kept != "" {
		fmt.Fprintf(stdout, "skill left as it is: %s (%s); to take this version's, move it away and run horde install again\n", p.dst, p.kept)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p.dst), 0o755); err != nil {
		return err
	}
	if p.src != "" {
		if p.link {
			if err := os.Remove(p.dst); err != nil {
				return err
			}
		}
		if p.copy { // planSkill saw nothing in it but files horde wrote
			if err := os.RemoveAll(p.dst); err != nil {
				return err
			}
		}
		if err := os.Symlink(p.src, p.dst); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "installed skill:  %s -> %s\n", p.dst, p.src)
		return nil
	}
	files, err := fs.ReadDir(skills.Files, "delegate")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.dst, 0o755); err != nil {
		return err
	}
	record := map[string]string{}
	for _, f := range files {
		data, err := fs.ReadFile(skills.Files, "delegate/"+f.Name())
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(f.Name(), ".sh") { // embed does not keep modes
			mode = 0o755
		}
		if err := repo.WriteAtomicMode(filepath.Join(p.dst, f.Name()), data, mode); err != nil {
			return err
		}
		record[f.Name()] = repo.Sum(string(data))
	}
	if err := saveRecord(p.dst, record); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "installed skill:  %s\n", p.dst)
	return nil
}
