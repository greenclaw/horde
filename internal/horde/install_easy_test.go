package horde

import (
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

func TestInstallOutsideTheCloneCopiesTheSkill(t *testing.T) {
	binDir, claudeDir := outsideClone(t)
	dst := filepath.Join(claudeDir, "skills", "delegate")
	install := func() string {
		t.Helper()
		code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
		if code != 0 {
			t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
		}
		return out
	}
	current := func() {
		t.Helper()
		for _, name := range skillFiles {
			if got, want := testkit.Read(t, filepath.Join(dst, name)), testkit.Read(t, filepath.Join(repoRoot(t), "skills", "delegate", name)); got != want {
				t.Errorf("%s is not this version's", name)
			}
			fi, err := os.Stat(filepath.Join(dst, name))
			if err != nil {
				t.Fatal(err)
			}
			if exec := fi.Mode().Perm() == 0o755; exec != strings.HasSuffix(name, ".sh") {
				t.Errorf("%s has mode %o", name, fi.Mode().Perm())
			}
		}
	}
	if out := install(); !strings.Contains(out, dst) {
		t.Errorf("stdout does not name %s:\n%s", dst, out)
	}
	current()
	if got := hookCommands(t, filepath.Join(claudeDir, "settings.json")); len(got) != 5 {
		t.Errorf("hooks = %v, want five events", got)
	}
	install() // a second run on its own copy
	current()

	// an older version's copy nobody edited is replaced
	testkit.Write(t, filepath.Join(dst, "SKILL.md"), "old version\n")
	rec, err := loadRecord(dst)
	if err != nil {
		t.Fatal(err)
	}
	rec["SKILL.md"] = repo.Sum("old version\n")
	if err := saveRecord(dst, rec); err != nil {
		t.Fatal(err)
	}
	install()
	current()

	// an edited copy stays whole, and the output says how to take the new one
	testkit.Write(t, filepath.Join(dst, "SKILL.md"), "my edit\n")
	testkit.Write(t, filepath.Join(dst, "oneshot-after.sh"), "old script\n")
	rec["oneshot-after.sh"] = repo.Sum("old script\n")
	if err := saveRecord(dst, rec); err != nil {
		t.Fatal(err)
	}
	out := install()
	if testkit.Read(t, filepath.Join(dst, "SKILL.md")) != "my edit\n" || testkit.Read(t, filepath.Join(dst, "oneshot-after.sh")) != "old script\n" {
		t.Error("an edited copy was changed")
	}
	if !strings.Contains(out, "left as it is") || !strings.Contains(out, "run horde install again") {
		t.Errorf("stdout does not say the copy stayed and how to take the new one:\n%s", out)
	}
}

func TestInstallOutsideTheCloneLeavesWhatHordeDidNotWrite(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, dst string){
		"a foreign skill": func(t *testing.T, dst string) {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(dst, "SKILL.md"), "another skill\n")
		},
		"a foreign file beside": func(t *testing.T, dst string) {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(dst, "notes.md"), "mine\n")
		},
		"a link into a clone": func(t *testing.T, dst string) {
			_, _, skillDir := hordeClone(t)
			if err := os.Symlink(skillDir, dst); err != nil {
				t.Fatal(err)
			}
		},
		"a dead link": func(t *testing.T, dst string) {
			if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), dst); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			binDir, claudeDir := outsideClone(t)
			dst := filepath.Join(claudeDir, "skills", "delegate")
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				t.Fatal(err)
			}
			setup(t, dst)
			link, _ := os.Readlink(dst)
			before, _ := os.ReadDir(dst)
			skill, _ := os.ReadFile(filepath.Join(dst, "SKILL.md"))
			code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
			if code != 0 || !strings.Contains(out, "left as it is") {
				t.Errorf("exit %d, stdout=%q stderr=%q", code, out, errb)
			}
			if strings.Contains(out, "dead link") != (name == "a dead link") {
				t.Errorf("a dead link must be named, only then:\n%s", out)
			}
			after, _ := os.ReadDir(dst)
			now, _ := os.ReadFile(filepath.Join(dst, "SKILL.md"))
			if l, _ := os.Readlink(dst); l != link || len(after) != len(before) || string(now) != string(skill) {
				t.Errorf("%s changed: link %q -> %q, entries %v -> %v", dst, link, l, before, after)
			}
			if got := hookCommands(t, filepath.Join(claudeDir, "settings.json")); len(got) != 5 {
				t.Errorf("hooks = %v, want five events", got)
			}
		})
	}
}

// Another project's skills/delegate is never linked into the user's Claude Code directory.
func TestInstallInAnotherRepositoryDoesNotLinkItsSkill(t *testing.T) {
	mainDir, _, _ := hordeClone(t)
	binDir, claudeDir, _ := installFixture(t)
	testkit.Write(t, filepath.Join(mainDir, "go.mod"), "module example.com/other\n")
	t.Chdir(mainDir)
	if code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir); code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	dst := filepath.Join(claudeDir, "skills", "delegate")
	if link, err := os.Readlink(dst); err == nil {
		t.Errorf("%s links to %s", dst, link)
	}
	if testkit.Read(t, filepath.Join(dst, "SKILL.md")) == "# delegate\n" {
		t.Error("the other repository's skill was installed")
	}
}

// go install and horde install first, a clone later: horde's own unedited copy gives way to the clone's link.
func TestInstallInTheCloneReplacesItsOwnCopy(t *testing.T) {
	for _, c := range []struct {
		name  string
		touch func(t *testing.T, dst string)
		want  int
	}{
		{"unedited", func(*testing.T, string) {}, 0},
		{"edited", func(t *testing.T, dst string) { testkit.Write(t, filepath.Join(dst, "SKILL.md"), "my edit\n") }, 1},
		{"a foreign file beside", func(t *testing.T, dst string) { testkit.Write(t, filepath.Join(dst, "notes.md"), "mine\n") }, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			binDir, claudeDir := outsideClone(t)
			if code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir); code != 0 {
				t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
			}
			dst := filepath.Join(claudeDir, "skills", "delegate")
			c.touch(t, dst)
			before, _ := os.ReadDir(dst)
			mainDir, _, skillDir := hordeClone(t)
			t.Chdir(mainDir)
			code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
			if code != c.want {
				t.Fatalf("exit %d, want %d, stdout=%q stderr=%q", code, c.want, out, errb)
			}
			link, _ := os.Readlink(dst)
			if c.want == 0 {
				if link != skillDir {
					t.Errorf("link = %q, want %q", link, skillDir)
				}
				return
			}
			if after, _ := os.ReadDir(dst); link != "" || len(after) != len(before) {
				t.Errorf("a refused install changed %s: link %q, %v -> %v", dst, link, before, after)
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
