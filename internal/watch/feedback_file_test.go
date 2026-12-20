package watch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/feedback"
	"github.com/greenclaw/horde/internal/testkit"
)

// A beck's line holding a backtick or a redirect stays sandboxed, where feedback.jsonl is not writable, so a text with
// one comes from a file inside the main checkout (2026-12-14).
func TestFeedbackFile(t *testing.T) {
	dir := testkit.FbHome(t)
	main, _ := testkit.Repo(t)
	t.Chdir(main)
	if err := os.MkdirAll(filepath.Join(main, ".horde"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, ".horde", "note.md"), "\n run `make x` and $(y)\n\n")
	if code, out := horde(t, "feedback", "--file", ".horde/note.md"); code != 0 || out != "recorded\n" {
		t.Fatalf("%d %q", code, out)
	}
	rows := testkit.FbRows[feedback.FeedbackRow](t, dir)
	if len(rows) != 1 || rows[0].Text != "run `make x` and $(y)" || rows[0].Kind != "note" {
		t.Fatalf("%+v", rows)
	}
}

func TestFeedbackFileRefusals(t *testing.T) {
	dir := testkit.FbHome(t)
	main, _ := testkit.Repo(t)
	t.Chdir(main)
	in := filepath.Join(main, ".horde")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "token")
	testkit.Write(t, secret, "s3cr3t\n")
	link, hard, big, empty := filepath.Join(in, "link"), filepath.Join(in, "hard"), filepath.Join(in, "big"), filepath.Join(in, "empty")
	// both links inside the main checkout: the link count alone refuses it
	inner, inner2 := filepath.Join(in, "inner"), filepath.Join(in, "inner2")
	testkit.Write(t, inner, "x\n")
	if err := os.Link(inner, inner2); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(secret, hard); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, big, strings.Repeat("a", 1<<16+1))
	testkit.Write(t, empty, " \n")
	testkit.Write(t, filepath.Join(main, ".env"), "TOKEN=s3cr3t\n")
	// a case-insensitive volume (macOS) opens .GIT/config as .git/config; a case-sensitive one (CI) gets a real .GIT/config,
	// so either way the name alone must refuse it
	if _, err := os.Stat(filepath.Join(main, ".GIT")); os.IsNotExist(err) {
		if err := os.Mkdir(filepath.Join(main, ".GIT"), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(main, ".GIT", "config"), "url = https://s3cr3t@example.com/x\n")
	}
	for _, c := range []struct{ path, want string }{
		{secret, "outside the main checkout"},
		{link, "outside the main checkout"},
		{hard, "more than one hard link"},
		{inner2, "more than one hard link"},
		{big, "over 64 KiB"},
		{in, "not a regular file"},
		{filepath.Join(in, "missing"), "no such file"},
		{empty, "text is empty"},
		{filepath.Join(main, ".env"), "secret file"},
		{filepath.Join(main, ".git", "config"), "secret file"},
		{filepath.Join(main, ".GIT", "config"), "secret file"},
	} {
		code, out := horde(t, "feedback", "--file", c.path)
		if code != 1 || !strings.Contains(out, c.want) || strings.Contains(out, "s3cr3t") {
			t.Errorf("%s: %d %q", c.path, code, out)
		}
	}
	for _, args := range [][]string{{"feedback", "--file"}, {"feedback", "--file", big, "x"}, {"feedback", "summary", "--file", big}} {
		if code, out := horde(t, args...); code != 64 || !strings.Contains(out, "usage: horde feedback") {
			t.Errorf("%q: %d %q", args, code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "feedback.jsonl")); err == nil {
		t.Errorf("a refused --file recorded a row: %v", testkit.FbRows[feedback.FeedbackRow](t, dir))
	}
}

// A repository horde init never set up (no .horde/) is refused: a stray .git file can name any repository.
func TestFeedbackFileNeedsHorde(t *testing.T) {
	dir := testkit.FbHome(t)
	main, _ := testkit.Repo(t)
	os.RemoveAll(filepath.Join(main, ".horde"))
	t.Chdir(main)
	testkit.Write(t, filepath.Join(main, "n"), "x\n")
	if code, out := horde(t, "feedback", "--file", "n"); code != 1 || !strings.Contains(out, "no .horde/") {
		t.Errorf("%d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "feedback.jsonl")); err == nil {
		t.Error("recorded without .horde/")
	}
}

// Outside a git repository there is no main checkout to hold the file to.
func TestFeedbackFileOutsideRepo(t *testing.T) {
	dir := testkit.FbHome(t)
	d := t.TempDir()
	t.Chdir(d)
	testkit.Write(t, filepath.Join(d, "n"), "x\n")
	if code, out := horde(t, "feedback", "--file", "n"); code != 1 || !strings.Contains(out, "--file") {
		t.Errorf("%d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "feedback.jsonl")); err == nil {
		t.Error("recorded outside a repository")
	}
}
