package horde

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

var skillFiles = []string{"SKILL.md", "oneshot-after.sh", "oneshot-before.sh"}

// hordeClone is a fake horde clone: its module line and a delegate skill in the main checkout.
func hordeClone(t *testing.T) (mainDir, worktree, skillDir string) {
	t.Helper()
	mainDir, worktree = testkit.Repo(t)
	skillDir = filepath.Join(mainDir, "skills", "delegate")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(mainDir, "go.mod"), "module github.com/greenclaw/horde\n")
	testkit.Write(t, filepath.Join(skillDir, "SKILL.md"), "# delegate\n")
	return mainDir, worktree, skillDir
}

// fakePath makes a directory of fake programs (name -> script body) the whole PATH.
func fakePath(t *testing.T, programs map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range programs {
		testkit.Executable(t, filepath.Join(dir, name), "#!/bin/sh\n"+body+"\n")
	}
	t.Setenv("PATH", dir)
	return dir
}

// outsideClone is installFixture with a directory of no repository as cwd.
func outsideClone(t *testing.T) (binDir, claudeDir string) {
	t.Helper()
	binDir, claudeDir, _ = installFixture(t)
	t.Chdir(t.TempDir())
	return binDir, claudeDir
}

// installOK runs horde install into the two directories and returns its output.
func installOK(t *testing.T, binDir, claudeDir string) string {
	t.Helper()
	code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
	if code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	return out
}

// wantCurrentSkill checks that dst is a real directory with exactly this version's skill and its record, and that the
// install left nothing else in the skills directory.
func wantCurrentSkill(t *testing.T, dst string) {
	t.Helper()
	if fi, err := os.Lstat(dst); err != nil || !fi.IsDir() {
		t.Fatalf("%s is not a real directory: %v %v", dst, fi, err)
	}
	record, err := loadRecord(dst)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range skillFiles {
		got := testkit.Read(t, filepath.Join(dst, name))
		if got != testkit.Read(t, filepath.Join(repoRoot(t), "skills", "delegate", name)) {
			t.Errorf("%s is not this version's", name)
		}
		if record[name] != repo.Sum(got) {
			t.Errorf("the record does not hold %s", name)
		}
		fi, err := os.Stat(filepath.Join(dst, name))
		if err != nil {
			t.Fatal(err)
		}
		if exec := fi.Mode().Perm() == 0o755; exec != strings.HasSuffix(name, ".sh") {
			t.Errorf("%s has mode %o", name, fi.Mode().Perm())
		}
	}
	if entries, _ := os.ReadDir(dst); len(entries) != len(skillFiles)+1 || len(record) != len(skillFiles) {
		t.Errorf("%s holds %v, record %v", dst, entries, record)
	}
	if entries, _ := os.ReadDir(filepath.Dir(dst)); len(entries) != 1 {
		t.Errorf("left in the skills directory: %v", entries)
	}
}

// skillBackups lists what horde install moved out of the way under the data directory.
func skillBackups(t *testing.T) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(os.Getenv("HORDE_HOME"), "skill-backup", "delegate-*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// olderSkill turns the installed copy into one an older horde wrote: another text, and a file this binary lacks.
func olderSkill(t *testing.T, dst string) {
	t.Helper()
	testkit.Write(t, filepath.Join(dst, "SKILL.md"), "old version\n")
	testkit.Write(t, filepath.Join(dst, "retired.md"), "retired\n")
	rec, err := loadRecord(dst)
	if err != nil {
		t.Fatal(err)
	}
	rec["SKILL.md"], rec["retired.md"] = repo.Sum("old version\n"), repo.Sum("retired\n")
	if err := saveRecord(dst, rec); err != nil {
		t.Fatal(err)
	}
}

func TestInstallCopiesTheSkill(t *testing.T) {
	t.Setenv("HORDE_HOME", t.TempDir())
	binDir, claudeDir := outsideClone(t)
	dst := filepath.Join(claudeDir, "skills", "delegate")
	if out := installOK(t, binDir, claudeDir); !strings.Contains(out, dst) {
		t.Errorf("stdout does not name %s:\n%s", dst, out)
	}
	wantCurrentSkill(t, dst)
	if got := hookCommands(t, filepath.Join(claudeDir, "settings.json")); len(got) != 5 {
		t.Errorf("hooks = %v, want five events", got)
	}
	// an older version's copy nobody edited is replaced whole, the file this version no longer has included
	olderSkill(t, dst)
	installOK(t, binDir, claudeDir)
	wantCurrentSkill(t, dst)
	// a lost execute bit is no edit, and the next install repairs it
	if err := os.Chmod(filepath.Join(dst, "oneshot-after.sh"), 0o644); err != nil {
		t.Fatal(err)
	}
	installOK(t, binDir, claudeDir)
	wantCurrentSkill(t, dst)
	if b := skillBackups(t); len(b) != 0 {
		t.Errorf("horde's own files were backed up as an edit: %v", b)
	}
}

// A link an older horde install made gives way to the copy, inside the clone and outside; the clone is not touched.
func TestInstallReplacesALinkIntoAClone(t *testing.T) {
	for _, inside := range []bool{true, false} {
		for _, worktreeLink := range []bool{false, true} {
			t.Run(fmt.Sprintf("inside=%v worktree=%v", inside, worktreeLink), func(t *testing.T) {
				t.Setenv("HORDE_HOME", t.TempDir())
				binDir, claudeDir := outsideClone(t)
				mainDir, worktree, skillDir := hordeClone(t)
				if worktreeLink {
					skillDir = filepath.Join(worktree, "skills", "delegate")
					if err := os.MkdirAll(skillDir, 0o755); err != nil {
						t.Fatal(err)
					}
					testkit.Write(t, filepath.Join(worktree, "go.mod"), "module github.com/greenclaw/horde\n")
					testkit.Write(t, filepath.Join(skillDir, "SKILL.md"), "# delegate\n")
				}
				if inside {
					t.Chdir(mainDir)
				}
				dst := filepath.Join(claudeDir, "skills", "delegate")
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(skillDir, dst); err != nil {
					t.Fatal(err)
				}
				installOK(t, binDir, claudeDir)
				wantCurrentSkill(t, dst)
				if entries, _ := os.ReadDir(skillDir); len(entries) != 1 || testkit.Read(t, filepath.Join(skillDir, "SKILL.md")) != "# delegate\n" {
					t.Errorf("the clone's skill changed: %v", entries)
				}
				before, err := os.Stat(dst)
				if err != nil {
					t.Fatal(err)
				}
				out := installOK(t, binDir, claudeDir) // a second run changes nothing
				after, err := os.Stat(dst)
				if err != nil {
					t.Fatal(err)
				}
				if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || !strings.Contains(out, "skill up to date") {
					t.Errorf("the second run wrote the skill again:\n%s", out)
				}
				wantCurrentSkill(t, dst)
				if b := skillBackups(t); len(b) != 0 {
					t.Errorf("backups: %v", b)
				}
			})
		}
	}
}

func TestInstallLeavesAForeignOrDeadLink(t *testing.T) {
	for name, target := range map[string]func(t *testing.T) string{
		"a foreign link": func(t *testing.T) string {
			dir := t.TempDir()
			testkit.Write(t, filepath.Join(dir, "SKILL.md"), "another skill\n")
			return dir
		},
		"another repository's skills/delegate": func(t *testing.T) string {
			mainDir, _, skillDir := hordeClone(t)
			testkit.Write(t, filepath.Join(mainDir, "go.mod"), "module example.com/other\n")
			return skillDir
		},
		"a dead link": func(t *testing.T) string { return filepath.Join(t.TempDir(), "gone") },
	} {
		t.Run(name, func(t *testing.T) {
			binDir, claudeDir := outsideClone(t)
			dst := filepath.Join(claudeDir, "skills", "delegate")
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				t.Fatal(err)
			}
			link := target(t)
			if err := os.Symlink(link, dst); err != nil {
				t.Fatal(err)
			}
			out := installOK(t, binDir, claudeDir)
			if !strings.Contains(out, "skill not updated: ") || !strings.Contains(out, link) {
				t.Errorf("stdout does not say the link stayed:\n%s", out)
			}
			if strings.Contains(out, "dead link") != (name == "a dead link") {
				t.Errorf("a dead link must be named, only then:\n%s", out)
			}
			if now, _ := os.Readlink(dst); now != link {
				t.Errorf("link %q -> %q", link, now)
			}
			if got := hookCommands(t, filepath.Join(claudeDir, "settings.json")); len(got) != 5 {
				t.Errorf("hooks = %v, want five events", got)
			}
		})
	}
}

// skillEdits are the ways a real directory at the skill's place is not horde's own copy.
var skillEdits = map[string]func(t *testing.T, dst string){
	"an edited file":        func(t *testing.T, dst string) { testkit.Write(t, filepath.Join(dst, "SKILL.md"), "my edit\n") },
	"a foreign file beside": func(t *testing.T, dst string) { testkit.Write(t, filepath.Join(dst, "notes.md"), "my edit\n") },
	"a directory beside": func(t *testing.T, dst string) {
		if err := os.Mkdir(filepath.Join(dst, "refs"), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(dst, "refs", "a.md"), "my edit\n")
	},
	"a link beside": func(t *testing.T, dst string) {
		testkit.Write(t, filepath.Join(dst, "a.md"), "my edit\n")
		if err := os.Symlink("a.md", filepath.Join(dst, "b.md")); err != nil {
			t.Fatal(err)
		}
	},
	"no record": func(t *testing.T, dst string) {
		if err := os.Remove(filepath.Join(dst, recordName)); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(dst, "SKILL.md"), "my edit\n")
	},
	"an unreadable record": func(t *testing.T, dst string) { testkit.Write(t, filepath.Join(dst, recordName), "my edit\n") },
}

func TestInstallMovesAnEditedSkillToABackup(t *testing.T) {
	for name, touch := range skillEdits {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HORDE_HOME", t.TempDir())
			binDir, claudeDir, _ := installFixture(t) // inside a clone
			dst := filepath.Join(claudeDir, "skills", "delegate")
			installOK(t, binDir, claudeDir)
			touch(t, dst)
			if err := os.Chmod(filepath.Join(dst, "oneshot-after.sh"), 0o700); err != nil {
				t.Fatal(err)
			}
			out := installOK(t, binDir, claudeDir)
			wantCurrentSkill(t, dst)
			b := skillBackups(t)
			if len(b) != 1 || !strings.Contains(out, b[0]) {
				t.Fatalf("backups %v, stdout:\n%s", b, out)
			}
			var all strings.Builder
			if err := filepath.WalkDir(b[0], func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					all.WriteString(testkit.Read(t, p))
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(all.String(), "my edit\n") {
				t.Errorf("the edit is not in %s", b[0])
			}
			for p, want := range map[string]os.FileMode{filepath.Dir(b[0]): 0o700, b[0]: 0o700, filepath.Join(b[0], "oneshot-after.sh"): 0o700, filepath.Join(b[0], "oneshot-before.sh"): 0o755} {
				if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
					t.Errorf("%s: want mode %o, got %v %v", p, want, fi, err)
				}
			}
		})
	}
}

// Finder's .DS_Store and a temporary file of a killed older install are no edit.
func TestInstallIgnoresStrayFiles(t *testing.T) {
	t.Setenv("HORDE_HOME", t.TempDir())
	binDir, claudeDir := outsideClone(t)
	dst := filepath.Join(claudeDir, "skills", "delegate")
	installOK(t, binDir, claudeDir)
	testkit.Write(t, filepath.Join(dst, ".DS_Store"), "x")
	if out := installOK(t, binDir, claudeDir); !strings.Contains(out, "skill up to date") {
		t.Errorf("a stray file makes the copy look old:\n%s", out)
	}
	testkit.Write(t, filepath.Join(dst, ".horde-tmp-1-2"), "x")
	olderSkill(t, dst)
	installOK(t, binDir, claudeDir)
	wantCurrentSkill(t, dst)
	if b := skillBackups(t); len(b) != 0 {
		t.Errorf("backed up as an edit: %v", b)
	}
}

// Killed between the renames, .delegate-old is the only copy: an install that then fails must put it back, not lose it.
func TestInstallKeepsTheOnlyCopyWhenItFails(t *testing.T) {
	t.Setenv("HORDE_HOME", t.TempDir())
	binDir, claudeDir := outsideClone(t)
	dst := filepath.Join(claudeDir, "skills", "delegate")
	installOK(t, binDir, claudeDir)
	olderSkill(t, dst)
	if err := os.Rename(dst, filepath.Join(filepath.Dir(dst), ".delegate-old")); err != nil {
		t.Fatal(err)
	}
	stuck := filepath.Join(filepath.Dir(dst), ".delegate-new", "stuck") // cannot be removed: the new copy has no place
	if err := os.MkdirAll(stuck, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(stuck, "f"), "x")
	if err := os.Chmod(stuck, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(stuck, 0o755) })
	if code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir); code != 1 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	if got, err := os.ReadFile(filepath.Join(dst, "SKILL.md")); string(got) != "old version\n" {
		t.Errorf("the only copy is lost: %q %v", got, err)
	}
}

func TestInstallBacksUpAFileInTheSkillsPlace(t *testing.T) {
	t.Setenv("HORDE_HOME", t.TempDir())
	binDir, claudeDir := outsideClone(t)
	dst := filepath.Join(claudeDir, "skills", "delegate")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, dst, "my file\n")
	if err := os.Chmod(dst, 0o640); err != nil { // not the mode the backup is first written with
		t.Fatal(err)
	}
	out := installOK(t, binDir, claudeDir)
	wantCurrentSkill(t, dst)
	b := skillBackups(t)
	if len(b) != 1 || !strings.Contains(out, b[0]) {
		t.Fatalf("backups %v, stdout:\n%s", b, out)
	}
	kept := filepath.Join(b[0], "delegate")
	if fi, err := os.Stat(kept); err != nil || fi.Mode().Perm() != 0o640 || testkit.Read(t, kept) != "my file\n" {
		t.Errorf("the file is not in the backup as it was: %v %v", fi, err)
	}
}

// A read-only directory in the old skill does not keep the old copy from being removed.
func TestInstallRemovesAnOldCopyWithAReadOnlyDirectory(t *testing.T) {
	t.Setenv("HORDE_HOME", t.TempDir())
	binDir, claudeDir := outsideClone(t)
	dst := filepath.Join(claudeDir, "skills", "delegate")
	installOK(t, binDir, claudeDir)
	refs := filepath.Join(dst, "refs")
	if err := os.Mkdir(refs, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(refs, "a.md"), "my edit\n")
	if err := os.Chmod(refs, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // or the temporary directories cannot be removed
		left, _ := filepath.Glob(filepath.Join(os.Getenv("HORDE_HOME"), "skill-backup", "*", "refs"))
		for _, d := range append(left, refs, filepath.Join(filepath.Dir(dst), ".delegate-old", "refs")) {
			os.Chmod(d, 0o755)
		}
	})
	installOK(t, binDir, claudeDir)
	wantCurrentSkill(t, dst)
	b := skillBackups(t)
	if len(b) != 1 || testkit.Read(t, filepath.Join(b[0], "refs", "a.md")) != "my edit\n" {
		t.Fatalf("backups %v", b)
	}
	if fi, err := os.Stat(filepath.Join(b[0], "refs")); err != nil || fi.Mode().Perm() != 0o555 {
		t.Errorf("the backup lost the mode: %v %v", fi, err)
	}
}

// A backup that cannot be made whole is removed, and the edited skill stays.
func TestInstallKeepsAnEditItCannotCopy(t *testing.T) {
	t.Setenv("HORDE_HOME", t.TempDir())
	binDir, claudeDir := outsideClone(t)
	dst := filepath.Join(claudeDir, "skills", "delegate")
	installOK(t, binDir, claudeDir)
	secret := filepath.Join(dst, "unreadable")
	testkit.Write(t, secret, "x")
	if err := os.Chmod(secret, 0); err != nil {
		t.Fatal(err)
	}
	if code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir); code != 1 || !strings.Contains(errb, "so it stays") {
		t.Errorf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Error(err)
	}
	if b := skillBackups(t); len(b) != 0 {
		t.Errorf("half a backup is left: %v", b)
	}
}

func TestInstallReplacesNothingWithoutABackup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HORDE_HOME", home)
	binDir, claudeDir := outsideClone(t)
	dst := filepath.Join(claudeDir, "skills", "delegate")
	installOK(t, binDir, claudeDir)
	testkit.Write(t, filepath.Join(dst, "SKILL.md"), "my edit\n")
	testkit.Write(t, filepath.Join(home, "skill-backup"), "a file where the directory belongs\n")
	if err := os.Remove(filepath.Join(binDir, "horde")); err != nil {
		t.Fatal(err)
	}
	code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
	if code != 1 || !strings.Contains(errb, "skill-backup") {
		t.Errorf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	if testkit.Read(t, filepath.Join(dst, "SKILL.md")) != "my edit\n" {
		t.Error("the edited skill was replaced")
	}
	if entries, _ := os.ReadDir(filepath.Dir(dst)); len(entries) != 1 {
		t.Errorf("left in the skills directory: %v", entries)
	}
	if repo.FileExists(filepath.Join(binDir, "horde")) {
		t.Error("the binary was installed although the skill could not be")
	}
}

// An install killed at any point leaves nothing the next one, of a newer version, takes for an edit.
func TestInstallAfterAnInterruptedOne(t *testing.T) {
	for name, interrupt := range map[string]func(t *testing.T, dst string){
		"while it built the copy": func(t *testing.T, dst string) {
			half := filepath.Join(filepath.Dir(dst), ".delegate-new")
			if err := os.Mkdir(half, 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(half, "SKILL.md"), "half of a ver")
		},
		"between the two renames": func(t *testing.T, dst string) {
			if err := os.Rename(dst, filepath.Join(filepath.Dir(dst), ".delegate-old")); err != nil {
				t.Fatal(err)
			}
		},
		"before it removed the old copy": func(t *testing.T, dst string) {
			if err := os.CopyFS(filepath.Join(filepath.Dir(dst), ".delegate-old"), os.DirFS(dst)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HORDE_HOME", t.TempDir())
			binDir, claudeDir := outsideClone(t)
			dst := filepath.Join(claudeDir, "skills", "delegate")
			installOK(t, binDir, claudeDir)
			olderSkill(t, dst)
			interrupt(t, dst)
			installOK(t, binDir, claudeDir)
			wantCurrentSkill(t, dst)
			if b := skillBackups(t); len(b) != 0 {
				t.Errorf("horde's own files were backed up as an edit: %v", b)
			}
		})
	}
}

func TestInstallKeepsABinaryOnPath(t *testing.T) {
	_, claudeDir := outsideClone(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := fakePath(t, map[string]string{"horde": ":"})
	bin := filepath.Join(dir, "horde")
	executablePath = func() (string, error) { return bin, nil } // installFixture restores it
	code, out, errb := runInstallT(t, "--claude-dir", claudeDir)
	if code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	local := filepath.Join(home, ".local", "bin", "horde")
	if repo.FileExists(local) {
		t.Errorf("copied to %s although %s is on PATH", local, bin)
	}
	if got := hookCommands(t, filepath.Join(claudeDir, "settings.json"))["Stop"]; len(got) != 1 || got[0] != "|"+bin+" hook stop|60" {
		t.Errorf("Stop hook = %v, want %s", got, bin)
	}
	if strings.Contains(out, "PATH") {
		t.Errorf("a PATH note although %s is on it:\n%s", dir, out)
	}

	// --dir copies as before
	other := filepath.Join(t.TempDir(), "bin")
	if code, out, errb := runInstallT(t, "--dir", other, "--claude-dir", claudeDir); code != 0 || !repo.FileExists(filepath.Join(other, "horde")) {
		t.Errorf("--dir: exit %d, stdout=%q stderr=%q", code, out, errb)
	}
}

func TestInstallCopiesABinaryOffPath(t *testing.T) {
	_, claudeDir := outsideClone(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	fakePath(t, nil)
	local := filepath.Join(home, ".local", "bin")
	code, out, errb := runInstallT(t, "--claude-dir", claudeDir)
	if code != 0 || !repo.FileExists(filepath.Join(local, "horde")) {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	if !strings.Contains(out, local+" is not on your PATH") {
		t.Errorf("stdout does not say %s is not on PATH:\n%s", local, out)
	}
	t.Setenv("PATH", local)
	if _, out, _ := runInstallT(t, "--claude-dir", claudeDir); strings.Contains(out, "not on your PATH") {
		t.Errorf("on PATH, yet:\n%s", out)
	}
	// an older horde earlier on PATH would run instead of the installed one
	older := fakePath(t, map[string]string{"horde": ":"})
	t.Setenv("PATH", older+":"+local)
	if _, out, _ := runInstallT(t, "--claude-dir", claudeDir); !strings.Contains(out, "runs "+filepath.Join(older, "horde")) {
		t.Errorf("stdout does not name the other horde:\n%s", out)
	}
}

// The README's update: the new binary in GOPATH/bin, off PATH, is run by its path and replaces the older copy that the
// first install put on PATH.
func TestInstallUpdatesTheCopyOnPath(t *testing.T) {
	_, claudeDir := outsideClone(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	local := filepath.Join(home, ".local", "bin")
	t.Setenv("PATH", local)
	gobin := t.TempDir()
	bin := filepath.Join(gobin, "horde")
	executablePath = func() (string, error) { return bin, nil } // installFixture restores it
	for _, version := range []string{"old", "new"} {
		testkit.Write(t, bin, version)
		if code, out, errb := runInstallT(t, "--claude-dir", claudeDir); code != 0 {
			t.Fatalf("%s: exit %d, stdout=%q stderr=%q", version, code, out, errb)
		}
		if got := testkit.Read(t, filepath.Join(local, "horde")); got != version {
			t.Errorf("the horde on PATH is %q, want %q", got, version)
		}
	}
}

func TestInstallNamesMissingPrograms(t *testing.T) {
	binDir, claudeDir := outsideClone(t)
	install := func() string {
		t.Helper()
		code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
		if code != 0 {
			t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
		}
		if !strings.HasSuffix(out, "\nnext: cd <your project> && horde init\n") {
			t.Errorf("last line is not the next step:\n%s", out)
		}
		return out
	}
	lines := func(out string) (names []string) {
		for _, l := range strings.Split(out, "\n") {
			if rest, ok := strings.CutPrefix(l, "missing: "); ok {
				name, _, _ := strings.Cut(rest, " ")
				names = append(names, name)
			}
		}
		return names
	}
	fakePath(t, nil)
	out := install()
	if got := strings.Join(lines(out), " "); got != "git gh claude agent-deck tmux" {
		t.Errorf("missing = %q:\n%s", got, out)
	}
	for _, want := range []string{"curl -fsSL https://claude.ai/install.sh | bash", "https://raw.githubusercontent.com/asheshgoplani/agent-deck/main/install.sh", "gh auth login"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	all := map[string]string{"git": ":", "gh": ":", "claude": ":", "agent-deck": ":", "tmux": ":"}
	fakePath(t, all)
	if out := install(); len(lines(out)) != 0 || strings.Contains(out, "gh auth login") {
		t.Errorf("nothing is missing, yet:\n%s", out)
	}
	all["gh"] = "[ \"$1 $2\" = 'auth status' ] && exit 1; exit 0"
	fakePath(t, all)
	// a failing gh auth status can also mean offline or a stale second account: the line must not claim more
	if out := install(); len(lines(out)) != 0 || !strings.Contains(out, "gh auth login") || !strings.Contains(out, "offline") || strings.Contains(out, "cannot open") {
		t.Errorf("gh auth status fails, but:\n%s", out)
	}
	all["git"] = "echo 'xcode-select: note: No developer tools were found' >&2; exit 1" // the macOS stub
	fakePath(t, all)
	if got := strings.Join(lines(install()), " "); got != "git" {
		t.Errorf("missing = %q, want git", got)
	}
}

func TestInitNamesTheNextStep(t *testing.T) {
	fakePath(t, map[string]string{"git": "PATH='" + os.Getenv("PATH") + "' exec git \"$@\""}) // no agent-deck
	mainDir, worktree := testkit.Repo(t)
	init := func(dir string) string {
		t.Helper()
		var out, errb strings.Builder
		if code := run([]string{"init", dir}, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
		return out.String()
	}
	out := init(worktree) // the session belongs in the main checkout, wherever init ran
	for _, want := range []string{"agent-deck launch " + repo.RealPath(mainDir) + " -c claude\n", "Enter", "Ctrl+Q", "delegate ticket 12"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	if out := init(mainDir); strings.Contains(out, "agent-deck launch") || !strings.Contains(out, "up to date") {
		t.Errorf("a second init repeats the next step:\n%s", out)
	}
}

// With agent-deck profiles on the machine the printed commands name one, never agent-deck's default by silence.
func TestInitNamesTheProfile(t *testing.T) {
	for _, c := range []struct {
		name, env, profiles string
		want                []string
	}{
		{"resolved", "work", "", []string{"agent-deck -p work launch ", "run agent-deck -p work,"}},
		{"several, unresolved", "", "", []string{"agent-deck -p <profile> launch ", "run agent-deck -p <profile>,", "default, personal, work"}},
		{"the only one", "", `[{"name":"mine"}]`, []string{"agent-deck -p mine launch "}},
		{"none yet", "", "null", []string{"  agent-deck launch ", "run agent-deck,"}},
		// a failed read is not "no profile yet": without -p the session would land in the default one, unsaid
		{"unreadable", "", "broken", []string{"agent-deck -p <profile> launch ", "run agent-deck -p <profile>,", "could not be read", "invalid character"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			newBeckFake(t)
			mainDir, _ := testkit.Repo(t)
			t.Setenv("AGENTDECK_PROFILE", c.env)
			t.Setenv("FAKE_PROFILES", c.profiles)
			var out, errb strings.Builder
			if code := run([]string{"init", mainDir}, &out, &errb); code != 0 {
				t.Fatalf("exit %d: %s", code, errb.String())
			}
			for _, w := range c.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("stdout lacks %q:\n%s", w, out.String())
				}
			}
		})
	}
}

// repoRoot is this repository's root, whatever the test's cwd is now.
func repoRoot(t *testing.T) string {
	t.Helper()
	return testRepoRoot
}

var testRepoRoot = func() string {
	root, err := filepath.Abs("../..")
	if err != nil {
		panic(err)
	}
	return root
}()
