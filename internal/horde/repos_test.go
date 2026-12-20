package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// useHome gives the test its own registry directory.
func useHome(t *testing.T) string {
	t.Helper()
	h := t.TempDir()
	t.Setenv("HORDE_HOME", h)
	return h
}

func runCmd(args ...string) (int, string, string) {
	var o, e bytes.Buffer
	c := run(args, &o, &e)
	return c, o.String(), e.String()
}

func TestInitRegistersOnce(t *testing.T) {
	home := useHome(t)
	mainDir, wt := testkit.Repo(t)
	for _, d := range []string{mainDir, wt, mainDir} {
		if c, _, e := runCmd("init", d); c != 0 {
			t.Fatal(c, e)
		}
	}
	if got := testkit.Read(t, filepath.Join(home, "repos")); got != mainDir+"\n" {
		t.Errorf("registry = %q, want %q", got, mainDir+"\n")
	}
}

func TestInitAllRefreshesOutdatedAndKeepsEdited(t *testing.T) {
	useHome(t)
	a, _ := testkit.Repo(t)
	b, _ := testkit.Repo(t)
	for _, d := range []string{a, b} {
		if c, _, e := runCmd("init", d); c != 0 {
			t.Fatal(c, e)
		}
	}
	old := "<!-- horde-version: 0 -->\nold\n"
	testkit.Write(t, filepath.Join(a, ".horde", "HORDE.md"), old)
	recordInstalled(t, a, "HORDE.md", old)
	testkit.Write(t, filepath.Join(b, ".horde", "HORDE.md"), "<!-- horde-version: 0 -->\nmine\n")
	c, out, e := runCmd("init", "--all")
	if c != 0 {
		t.Fatal(c, out, e)
	}
	if testkit.Read(t, filepath.Join(a, ".horde", "HORDE.md")) != hordeMD {
		t.Error("outdated unedited file not replaced")
	}
	if testkit.Read(t, filepath.Join(b, ".horde", "HORDE.md")) != "<!-- horde-version: 0 -->\nmine\n" {
		t.Error("edited file was touched")
	}
	if !strings.Contains(out, a+"\n") || !strings.Contains(out, b+"\n") || !strings.Contains(out, "edited locally") {
		t.Errorf("output:\n%s", out)
	}
}

func TestInitAllSkipsMissingPathAndKeepsIt(t *testing.T) {
	home := useHome(t)
	gone := filepath.Join(t.TempDir(), "gone")
	lost, _ := testkit.Repo(t) // a repository that lost .horde/
	reg := gone + "\n" + lost + "\n"
	testkit.Write(t, filepath.Join(home, "repos"), reg)
	c, out, _ := runCmd("init", "--all")
	if c != 0 {
		t.Fatal(c, out)
	}
	if !strings.Contains(out, "skipped: "+gone+":") || !strings.Contains(out, "skipped: "+lost+":") {
		t.Errorf("output:\n%s", out)
	}
	if testkit.Read(t, filepath.Join(home, "repos")) != reg {
		t.Error("registry changed")
	}
	if _, err := os.Stat(filepath.Join(lost, ".horde")); err == nil {
		t.Error("--all created .horde/")
	}
}

func TestRegisterAfterAMissingFinalNewline(t *testing.T) {
	home := useHome(t)
	mainDir, _ := testkit.Repo(t)
	testkit.Write(t, filepath.Join(home, "repos"), "/p/a")
	if c, _, e := runCmd("init", mainDir); c != 0 {
		t.Fatal(c, e)
	}
	if got, want := testkit.Read(t, filepath.Join(home, "repos")), "/p/a\n"+mainDir+"\n"; got != want {
		t.Errorf("registry = %q, want %q", got, want)
	}
}

func TestInitAllNamesTheGitErrorAndGoesOn(t *testing.T) {
	t.Setenv("LC_ALL", "C") // the assertion reads git's English message
	useHome(t)
	a, _ := testkit.Repo(t)
	b, _ := testkit.Repo(t)
	for _, d := range []string{a, b} {
		if c, _, e := runCmd("init", d); c != 0 {
			t.Fatal(c, e)
		}
	}
	testkit.Write(t, filepath.Join(a, ".git", "config"), "[broken\n")
	old := "<!-- horde-version: 0 -->\nold\n"
	testkit.Write(t, filepath.Join(b, ".horde", "HORDE.md"), old)
	recordInstalled(t, b, "HORDE.md", old)
	c, out, e := runCmd("init", "--all")
	if c != 0 || !strings.Contains(out, "skipped: "+a+":") || !strings.Contains(e, a) || !strings.Contains(e, "bad config") {
		t.Errorf("%d\nstdout:\n%s\nstderr:\n%s", c, out, e)
	}
	if testkit.Read(t, filepath.Join(b, ".horde", "HORDE.md")) != hordeMD {
		t.Error("the next repository was not updated")
	}
}

func TestInitAllEmptyRegistry(t *testing.T) {
	useHome(t)
	c, out, _ := runCmd("init", "--all")
	if c != 0 || !strings.Contains(out, "no repositories registered; run horde init in each one once") {
		t.Errorf("%d %q", c, out)
	}
}

func TestInitAllWithDirIsUsageError(t *testing.T) {
	useHome(t)
	if c, _, e := runCmd("init", "--all", "/x"); c != 64 || !strings.Contains(e, "usage") {
		t.Errorf("%d %q", c, e)
	}
}
