package repo

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// carryRepo: main has code.go and docs/a.md; the task branch appends to code.go and writes docs/a.md (R); main then
// prepends to code.go (the task's hunk moves) and adds x.go; the task merges main (M). It returns dir, R and M.
func carryRepo(t *testing.T) (dir, r, m string) {
	t.Helper()
	dir = t.TempDir()
	put := func(name, content string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(dir, name), content)
		testkit.Git(t, dir, "add", name)
	}
	testkit.Git(t, dir, "init", "-q", "-b", "main")
	put("code.go", "a\nb\nc\n")
	put("docs/a.md", "doc\n")
	testkit.Git(t, dir, "commit", "-q", "-m", "init")
	testkit.Git(t, dir, "checkout", "-q", "-b", "task")
	put("code.go", "a\nb\nc\ntask\n")
	put("docs/a.md", "doc\ntask\n")
	testkit.Git(t, dir, "commit", "-q", "-m", "task")
	r = testkit.Git(t, dir, "rev-parse", "HEAD")
	testkit.Git(t, dir, "checkout", "-q", "main")
	put("code.go", "base\na\nb\nc\n")
	put("x.go", "x\n")
	testkit.Git(t, dir, "commit", "-q", "-m", "base moved")
	testkit.Git(t, dir, "checkout", "-q", "task")
	testkit.Git(t, dir, "merge", "-q", "--no-edit", "main")
	return dir, r, testkit.Git(t, dir, "rev-parse", "HEAD")
}

func TestBaseMergeCarry(t *testing.T) {
	docs := []string{"docs/**"}
	t.Run("clean merge, hunk moved", func(t *testing.T) {
		dir, r, m := carryRepo(t)
		if found, same, err := BaseMergeCarry(dir, r, m, "refs/heads/main", nil); !found || !same || err != nil {
			t.Fatalf("%v %v %v", found, same, err)
		}
	})
	t.Run("docs change after the merge", func(t *testing.T) {
		dir, r, _ := carryRepo(t)
		testkit.Write(t, filepath.Join(dir, "docs/a.md"), "doc\ntask\nmore\n")
		testkit.Git(t, dir, "commit", "-q", "-am", "docs")
		head := testkit.Git(t, dir, "rev-parse", "HEAD")
		if found, same, err := BaseMergeCarry(dir, r, head, "refs/heads/main", docs); !found || !same || err != nil {
			t.Fatalf("docs globs: %v %v %v", found, same, err)
		}
		if _, same, err := BaseMergeCarry(dir, r, head, "refs/heads/main", nil); same || err != nil {
			t.Fatalf("no globs: %v %v", same, err)
		}
	})
	t.Run("code change after the merge", func(t *testing.T) {
		dir, r, _ := carryRepo(t)
		testkit.Write(t, filepath.Join(dir, "new.go"), "n\n")
		testkit.Git(t, dir, "add", "new.go")
		testkit.Git(t, dir, "commit", "-q", "-m", "code")
		head := testkit.Git(t, dir, "rev-parse", "HEAD")
		if found, same, err := BaseMergeCarry(dir, r, head, "refs/heads/main", docs); !found || same || err != nil {
			t.Fatalf("%v %v %v", found, same, err)
		}
	})
	t.Run("whitespace-only code change after the merge", func(t *testing.T) {
		dir, r, _ := carryRepo(t)
		testkit.Write(t, filepath.Join(dir, "code.go"), "base\na\nb\nc\n  task\n")
		testkit.Git(t, dir, "commit", "-q", "-am", "indent")
		head := testkit.Git(t, dir, "rev-parse", "HEAD")
		if found, same, err := BaseMergeCarry(dir, r, head, "refs/heads/main", docs); !found || same || err != nil {
			t.Fatalf("%v %v %v", found, same, err)
		}
	})
	t.Run("no base merge", func(t *testing.T) {
		dir, r, _ := carryRepo(t)
		if found, same, err := BaseMergeCarry(dir, testkit.Git(t, dir, "rev-parse", "main~1"), r, "refs/heads/main", docs); found || same || err != nil {
			t.Fatalf("%v %v %v", found, same, err)
		}
	})
	t.Run("git error", func(t *testing.T) {
		dir, r, m := carryRepo(t)
		if _, same, err := BaseMergeCarry(dir, r, m, "refs/heads/gone", docs); same || err == nil {
			t.Fatalf("%v %v", same, err)
		}
	})
}
