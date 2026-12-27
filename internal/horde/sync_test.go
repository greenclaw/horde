package horde

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// syncRepo is a main checkout (with a worktree) whose origin is one commit ahead: a.txt changed, sub/c.txt added.
func syncRepo(t *testing.T) (mainDir, wt, oldHead, newHead string) {
	t.Helper()
	mainDir, wt = testkit.Repo(t)
	base := filepath.Dir(mainDir)
	origin, other := filepath.Join(base, "origin.git"), filepath.Join(base, "other")
	testkit.Git(t, base, "clone", "-q", "--bare", mainDir, origin)
	testkit.Git(t, mainDir, "remote", "add", "origin", origin)
	testkit.Git(t, mainDir, "fetch", "-q", "origin")
	testkit.Git(t, base, "clone", "-q", origin, other)
	testkit.Write(t, filepath.Join(other, "a.txt"), "new\n")
	if err := os.MkdirAll(filepath.Join(other, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(other, "sub", "c.txt"), "c\n")
	testkit.Git(t, other, "add", "-A")
	testkit.Git(t, other, "commit", "-q", "-m", "ahead")
	testkit.Git(t, other, "push", "-q", "origin", "main")
	return mainDir, wt, testkit.Git(t, mainDir, "rev-parse", "HEAD"), testkit.Git(t, other, "rev-parse", "HEAD")
}

func runSyncCmd(t *testing.T, dir string) (int, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run([]string{"sync", dir}, &out, &errb)
	return code, out.String() + errb.String()
}

func TestSyncFastForwards(t *testing.T) {
	mainDir, wt, oldHead, newHead := syncRepo(t)
	wtHead := testkit.Git(t, wt, "rev-parse", "HEAD")
	code, out := runSyncCmd(t, wt) // from an executor's worktree: the main checkout moves, the worktree does not
	if code != 0 || strings.TrimSpace(out) != "sync: "+oldHead[:7]+" -> "+newHead[:7] {
		t.Fatalf("exit %d: %s", code, out)
	}
	if h := testkit.Git(t, mainDir, "rev-parse", "HEAD"); h != newHead {
		t.Errorf("HEAD %s, want %s", h, newHead)
	}
	if got := testkit.Read(t, filepath.Join(mainDir, "sub", "c.txt")); got != "c\n" {
		t.Errorf("sub/c.txt = %q", got)
	}
	if h := testkit.Git(t, wt, "rev-parse", "HEAD"); h != wtHead {
		t.Errorf("worktree moved: %s", h)
	}
	if code, out := runSyncCmd(t, mainDir); code != 0 || strings.TrimSpace(out) != "sync: up to date" {
		t.Errorf("second run: exit %d: %s", code, out)
	}
}

func TestSyncRefuses(t *testing.T) {
	cases := []struct {
		name, want string
		prep       func(t *testing.T, mainDir string)
	}{
		{"dirty tracked file", "tracked files are changed", func(t *testing.T, m string) {
			testkit.Write(t, filepath.Join(m, "a.txt"), "dirty\n")
		}},
		{"another branch", "not on origin's default branch main", func(t *testing.T, m string) {
			testkit.Git(t, m, "checkout", "-q", "-b", "other")
		}},
		{"diverged", "is not an ancestor of origin/main", func(t *testing.T, m string) {
			testkit.Write(t, filepath.Join(m, "b.txt"), "local\n")
			testkit.Git(t, m, "add", "b.txt")
			testkit.Git(t, m, "commit", "-q", "-m", "local")
		}},
		{"merge in progress", "MERGE_HEAD is in progress", func(t *testing.T, m string) {
			testkit.Write(t, filepath.Join(m, ".git", "MERGE_HEAD"), testkit.Git(t, m, "rev-parse", "HEAD")+"\n")
		}},
		{"sequencer in progress", "sequencer is in progress", func(t *testing.T, m string) {
			if err := os.MkdirAll(filepath.Join(m, ".git", "sequencer"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"bisect in progress", "BISECT_LOG is in progress", func(t *testing.T, m string) {
			testkit.Write(t, filepath.Join(m, ".git", "BISECT_LOG"), "")
		}},
		{"repository filter driver", "defines filter.x.clean", func(t *testing.T, m string) {
			testkit.Git(t, m, "config", "filter.x.clean", "cat")
		}},
		{"unwritable changed file", "cannot write a.txt", func(t *testing.T, m string) {
			if err := os.Chmod(filepath.Join(m, "a.txt"), 0o444); err != nil {
				t.Fatal(err)
			}
		}},
		{"unwritable directory of a new file", "a.txt, sub/c.txt", func(t *testing.T, m string) {
			if err := os.Chmod(m, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(m, 0o755) })
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mainDir, _, _, _ := syncRepo(t)
			c.prep(t, mainDir)
			head, branch := testkit.Git(t, mainDir, "rev-parse", "HEAD"), testkit.Git(t, mainDir, "symbolic-ref", "--short", "HEAD")
			status := testkit.Git(t, mainDir, "status", "--porcelain")
			a := testkit.Read(t, filepath.Join(mainDir, "a.txt"))
			code, out := runSyncCmd(t, mainDir)
			if code != 1 || !strings.Contains(out, "sync: refused") || !strings.Contains(out, c.want) {
				t.Fatalf("exit %d, want 1 naming %q: %s", code, c.want, out)
			}
			if h := testkit.Git(t, mainDir, "rev-parse", "HEAD"); h != head {
				t.Errorf("HEAD moved to %s", h)
			}
			if b := testkit.Git(t, mainDir, "symbolic-ref", "--short", "HEAD"); b != branch {
				t.Errorf("branch %s, was %s", b, branch)
			}
			if s := testkit.Git(t, mainDir, "status", "--porcelain"); s != status {
				t.Errorf("status %q, was %q", s, status)
			}
			if got := testkit.Read(t, filepath.Join(mainDir, "a.txt")); got != a {
				t.Errorf("a.txt = %q, was %q", got, a)
			}
			if _, err := os.Stat(filepath.Join(mainDir, "sub")); err == nil {
				t.Errorf("sub/ was created")
			}
		})
	}
}

// TestSyncSandboxedNewPath runs the binary under a macOS sandbox that denies a glob, as beckDenies writes for a Code dirs
// glob (<main>/*.go): a fast-forward that adds a new top-level .go file must refuse before git writes anything.
func TestSyncSandboxedNewPath(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS only")
	}
	if _, err := exec.LookPath("sandbox-exec"); err != nil {
		t.Skip("no sandbox-exec")
	}
	bin := testkit.Binary(t)
	mainDir, _, oldHead, _ := syncRepo(t)
	other := filepath.Join(filepath.Dir(mainDir), "other")
	testkit.Write(t, filepath.Join(other, "new.go"), "package x\n")
	testkit.Git(t, other, "add", "-A")
	testkit.Git(t, other, "commit", "-q", "-m", "new.go")
	testkit.Git(t, other, "push", "-q", "origin", "main")
	profile := "(version 1)(allow default)(deny file-write* (regex #\"^" + regexp.QuoteMeta(mainDir) + "/[^/]*\\.go$\"))"
	out, err := exec.Command("sandbox-exec", "-p", profile, bin, "sync", mainDir).CombinedOutput()
	if ee := (*exec.ExitError)(nil); err == nil || !errors.As(err, &ee) || ee.ExitCode() != 1 || !strings.Contains(string(out), "cannot write new.go") {
		t.Fatalf("err %v: %s", err, out)
	}
	if h := testkit.Git(t, mainDir, "rev-parse", "HEAD"); h != oldHead {
		t.Errorf("HEAD moved to %s", h)
	}
	if s := testkit.Git(t, mainDir, "status", "--porcelain", "--untracked-files=all"); s != "" {
		t.Errorf("tree changed: %q", s)
	}
	if got := testkit.Read(t, filepath.Join(mainDir, "a.txt")); got != "a\n" {
		t.Errorf("a.txt = %q", got)
	}
}

func TestSyncRefusesUnwritableLeadingSpace(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	base := filepath.Dir(mainDir)
	origin, other := filepath.Join(base, "origin.git"), filepath.Join(base, "other")
	spaced := " notes.md"
	testkit.Write(t, filepath.Join(mainDir, spaced), "v1\n")
	testkit.Git(t, mainDir, "add", "--", spaced)
	testkit.Git(t, mainDir, "commit", "-q", "-m", "spaced")
	testkit.Git(t, base, "clone", "-q", "--bare", mainDir, origin)
	testkit.Git(t, mainDir, "remote", "add", "origin", origin)
	testkit.Git(t, base, "clone", "-q", origin, other)
	testkit.Write(t, filepath.Join(other, spaced), "v2\n")
	testkit.Git(t, other, "add", "--", spaced)
	testkit.Git(t, other, "commit", "-q", "-m", "update spaced")
	testkit.Git(t, other, "push", "-q", "origin", "main")
	if err := os.Chmod(filepath.Join(mainDir, spaced), 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(mainDir, spaced), 0o644) })

	head := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	code, out := runSyncCmd(t, mainDir)
	if code != 1 || !strings.Contains(out, "cannot write "+spaced) {
		t.Fatalf("exit %d, want 1 naming %q: %s", code, "cannot write "+spaced, out)
	}
	if h := testkit.Git(t, mainDir, "rev-parse", "HEAD"); h != head {
		t.Errorf("HEAD moved to %s", h)
	}
}

func TestSyncUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"sync", "a", "b"}, &out, &errb); code != 64 {
		t.Errorf("exit %d", code)
	}
}
