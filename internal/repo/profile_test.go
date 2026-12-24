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

func TestUnquoteOnlyAroundTheWholeValue(t *testing.T) {
	for in, want := range map[string]string{
		`"make ship"`: "make ship", "'a \"b\" c'": `a "b" c`, "` x `": "x", `""`: "", `"`: `"`, "a": "a",
		`"echo" a && echo "b"`: `"echo" a && echo "b"`, "'a', 'b'": "'a', 'b'", "`a` `b`": "`a` `b`",
	} {
		if got := Unquote(in); got != want {
			t.Errorf("Unquote(%s) = %s, want %s", in, got, want)
		}
	}
	if got := ParsePostAcceptPaths([]byte("Post-accept paths: `docs/**`, `*.md`\n")); strings.Join(got, " ") != "docs/** *.md" {
		t.Errorf("globs %q", got)
	}
}

// git replace shows another commit than the one GitHub holds under the same id: horde's git calls read the real one.
func TestGitCallsIgnoreReplaceObjects(t *testing.T) {
	dir := t.TempDir()
	gitT(t, dir, "init", "-q")
	commit := func(name string) string {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		gitT(t, dir, "add", name)
		gitT(t, dir, "commit", "-q", "-m", name)
		return gitT(t, dir, "rev-parse", "HEAD")
	}
	from := commit("a.txt")
	docs := commit("docs/a.md")
	gitT(t, dir, "reset", "-q", "--hard", from)
	head := commit("code.go")
	gitT(t, dir, "replace", head, docs)
	if PostAcceptOnly(dir, from, head, []string{"docs/**"}) {
		t.Error("PostAcceptOnly read the replacement, not the commit")
	}
	if out, err := GitOut("-C", dir, "log", "-1", "--format=%s", head); err != nil || out != "code.go" {
		t.Errorf("GitOut: %q %v", out, err)
	}
	if out, err := DoneRun(dir, "git", "log", "-1", "--format=%s", head); err != nil || out != "code.go" {
		t.Errorf("DoneRun: %q %v", out, err)
	}
}

// .git/info/grafts gives a commit other parents than the ones GitHub holds: horde's git calls read the real history.
func TestGitCallsIgnoreGrafts(t *testing.T) {
	dir := t.TempDir()
	gitT(t, dir, "init", "-q")
	var ids []string
	for _, m := range []string{"one", "two", "three"} {
		gitT(t, dir, "commit", "-q", "--allow-empty", "-m", m)
		ids = append(ids, gitT(t, dir, "rev-parse", "HEAD"))
	}
	if err := os.MkdirAll(filepath.Join(dir, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "info", "grafts"), []byte(ids[2]+" "+ids[0]+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := GitOut("-C", dir, "log", "--format=%s"); err != nil || out != "three\ntwo\none" {
		t.Errorf("GitOut: %q %v", out, err)
	}
	if out, err := DoneRun(dir, "git", "log", "--format=%s"); err != nil || out != "three\ntwo\none" {
		t.Errorf("DoneRun: %q %v", out, err)
	}
}
