package report

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// gitAt runs git with the committer date (and so the reflog time) set to when.
func gitAt(t *testing.T, dir string, when time.Time, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
	date := fmt.Sprintf("GIT_COMMITTER_DATE=@%d +0000", when.Unix())
	cmd.Env = append(os.Environ(), date, strings.Replace(date, "COMMITTER", "AUTHOR", 1))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func touch(t *testing.T, path string, when time.Time) {
	t.Helper()
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

// The fixture's own reflog entries are dated now, so the story runs in the future: a commit at t1, the check at
// check, everything after it at t3.
var (
	t1    = time.Now().Add(time.Hour)
	check = t1.Add(time.Hour)
	t3    = check.Add(time.Hour)
)

func freshAt(t *testing.T, tree string, changed []string, base string) bool {
	t.Helper()
	newest, name, err := newestChange(tree, changed, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("newest %s %s", name, newest)
	return check.After(newest)
}

// A tree whose branch has one commit since base adding f.txt at t1.
func committedTree(t *testing.T) (wt, base, f string) {
	_, wt = testkit.Repo(t)
	base = testkit.Git(t, wt, "rev-parse", "HEAD")
	f = filepath.Join(wt, "f.txt")
	testkit.Write(t, f, "f\n")
	touch(t, f, t1)
	gitAt(t, wt, t1, "add", "f.txt")
	gitAt(t, wt, t1, "commit", "-q", "-m", "f")
	return wt, base, f
}

func TestFreshnessIgnoresAnIdenticalRewrite(t *testing.T) {
	t.Run("committed since base", func(t *testing.T) {
		wt, base, f := committedTree(t)
		testkit.Write(t, f, "f\n")
		touch(t, f, t3)
		if !freshAt(t, wt, nil, base) {
			t.Error("an identical rewrite of a clean tracked file after the check must leave it fresh")
		}
	})
	t.Run("listed only in changed_files", func(t *testing.T) {
		wt, base, _ := committedTree(t)
		a := filepath.Join(wt, "a.txt")
		testkit.Write(t, a, "a\n")
		touch(t, a, t3)
		if !freshAt(t, wt, []string{"a.txt"}, base) {
			t.Error("an identical rewrite of a listed clean tracked file must leave it fresh")
		}
	})
	t.Run("no reflog: mtime as before", func(t *testing.T) {
		wt, base, f := committedTree(t)
		logs := testkit.Git(t, wt, "rev-parse", "--path-format=absolute", "--git-path", "logs/HEAD")
		if err := os.Remove(logs); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, f, "f\n")
		touch(t, f, t3)
		if freshAt(t, wt, nil, base) {
			t.Error("without a reflog the rewrite must void the check")
		}
	})
}

func TestFreshnessStillVoidedByEdits(t *testing.T) {
	t.Run("edit after the check, committed", func(t *testing.T) {
		wt, base, f := committedTree(t)
		testkit.Write(t, f, "f2\n")
		touch(t, f, t3)
		gitAt(t, wt, t3, "commit", "-q", "-a", "-m", "f2")
		if freshAt(t, wt, nil, base) {
			t.Error("a committed edit after the check must void it")
		}
	})
	t.Run("edit after the check, uncommitted", func(t *testing.T) {
		wt, base, f := committedTree(t)
		testkit.Write(t, f, "f2\n")
		touch(t, f, t3)
		if freshAt(t, wt, nil, base) {
			t.Error("an uncommitted edit after the check must void it")
		}
	})
	t.Run("edit before the check, committed after it", func(t *testing.T) {
		wt, base, f := committedTree(t)
		testkit.Write(t, f, "f2\n")
		touch(t, f, check.Add(-time.Minute))
		gitAt(t, wt, t3, "commit", "-q", "-a", "-m", "f2")
		if !freshAt(t, wt, nil, base) {
			t.Error("an edit made before the check keeps its early mtime when committed after it")
		}
	})
	t.Run("untracked changed_files entry edited after the check", func(t *testing.T) {
		wt, base, _ := committedTree(t)
		u := filepath.Join(wt, "u.txt")
		testkit.Write(t, u, "u\n")
		touch(t, u, t3)
		if freshAt(t, wt, []string{"u.txt"}, base) {
			t.Error("an untracked listed file edited after the check must void it")
		}
	})
}

// A broken or pruned reflog entry older than the moves that matter ends the walk there; it does not lose the dating.
func TestFreshnessSurvivesABadReflogEntry(t *testing.T) {
	for name, line := range map[string]string{
		"unparsable line": "garbage\n",
		"pruned commit":   strings.Repeat("de", 20) + " %s t <t@example.invalid> %d +0000\treset: gone\n",
	} {
		t.Run(name, func(t *testing.T) {
			wt, base, _ := committedTree(t)
			logs := testkit.Git(t, wt, "rev-parse", "--path-format=absolute", "--git-path", "logs/HEAD")
			lines := strings.SplitAfter(testkit.Read(t, logs), "\n")
			if strings.Contains(line, "%s") {
				line = fmt.Sprintf(line, base, t1.Add(-time.Minute).Unix())
			}
			// right before the commit of f.txt (the last entry), after the entries at Base where the walk would stop
			n := len(lines) - 2 // SplitAfter leaves "" after the final newline
			testkit.Write(t, logs, strings.Join(lines[:n], "")+line+strings.Join(lines[n:], ""))
			a := filepath.Join(wt, "a.txt")
			testkit.Write(t, a, "a\n")
			touch(t, a, t3)
			if !freshAt(t, wt, []string{"a.txt"}, base) {
				t.Error("an identical rewrite must stay fresh past a bad older reflog entry")
			}
		})
	}
}

// A listed symlink is judged by its own state: retargeted after the check (uncommitted) onto a clean file that was
// rewritten identically, it voids the check by the target's mtime, as before.
func TestFreshnessListedSymlinkKeepsMtime(t *testing.T) {
	wt, base, f := committedTree(t)
	l := filepath.Join(wt, "l")
	if err := os.Symlink("a.txt", l); err != nil {
		t.Fatal(err)
	}
	gitAt(t, wt, t1, "add", "l")
	gitAt(t, wt, t1, "commit", "-q", "-m", "l")
	os.Remove(l)
	if err := os.Symlink("f.txt", l); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, f, "f\n")
	touch(t, f, t3)
	if freshAt(t, wt, []string{"l"}, base) {
		t.Error("a symlink retargeted after the check must not be dated by its clean target's reflog")
	}
}

// HEAD moves after the check bring g.txt, committed upstream at t1: its commit time is early, the move is late.
func TestFreshnessVoidedByHeadMovesAfterTheCheck(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
	}{
		{"merge --no-ff", []string{"merge", "-q", "--no-ff", "-m", "m", "main"}},
		{"fast-forward", []string{"merge", "-q", "--ff-only", "main"}},
		{"checkout", []string{"checkout", "-q", "--detach", "main"}},
		{"reset --hard", []string{"reset", "-q", "--hard", "main"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			mainDir, wt := testkit.Repo(t)
			base := testkit.Git(t, wt, "rev-parse", "HEAD")
			testkit.Write(t, filepath.Join(mainDir, "g.txt"), "g\n")
			gitAt(t, mainDir, t1, "add", "g.txt")
			gitAt(t, mainDir, t1, "commit", "-q", "-m", "g")
			gitAt(t, wt, t3, c.args...)
			g := filepath.Join(wt, "g.txt")
			touch(t, g, t3) // the move wrote it after the check
			if freshAt(t, wt, nil, base) {
				t.Errorf("%s after the check must void it", c.name)
			}
		})
	}
}
