package repo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A submodule pointer outside the globs is never hidden by diff.ignoreSubmodules (risk list, REVIEW-CARRY).
func TestPostAcceptOnlySubmodulePointer(t *testing.T) {
	dir := t.TempDir()
	gitT(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "add", "a.txt")
	gitT(t, dir, "commit", "-q", "-m", "a")
	from := gitT(t, dir, "rev-parse", "HEAD")
	gitT(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+from+",sub")
	gitT(t, dir, "commit", "-q", "-m", "sub")
	gitT(t, dir, "config", "diff.ignoreSubmodules", "all")
	if PostAcceptOnly(dir, from, gitT(t, dir, "rev-parse", "HEAD"), []string{"docs/**"}) {
		t.Fatal("a submodule pointer outside the globs was carried over")
	}
	gitT(t, dir, "config", "--unset", "diff.ignoreSubmodules")
	head := gitT(t, dir, "rev-parse", "HEAD")
	for _, n := range []string{"docs/a.md", "docs/b.md", "docs/c.md"} { // several commits: no name may arrive "\n"-prefixed
		if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
		gitT(t, dir, "add", n)
		gitT(t, dir, "commit", "-q", "-m", n)
	}
	if !PostAcceptOnly(dir, head, gitT(t, dir, "rev-parse", "HEAD"), []string{"docs/**"}) {
		t.Fatal("three docs-only commits were not carried over")
	}
	if PostAcceptOutside([]string{"docs/a.md", "c.go"}, []string{"docs/**"}) != "c.go" || PostAcceptOutside([]string{"docs/a.md"}, []string{"docs/**"}) != "" {
		t.Fatal("PostAcceptOutside")
	}
}
