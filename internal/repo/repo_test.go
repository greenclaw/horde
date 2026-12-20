package repo

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestFailedWriteLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.MkdirAll(filepath.Join(target, "child"), 0o755); err != nil { // rename onto a non-empty directory fails
		t.Fatal(err)
	}
	if err := WriteAtomic(target, []byte("x")); err == nil {
		t.Fatal("rename onto a directory must fail")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("temp file left behind: %v", entries)
	}
}

func TestWrittenFilesFollowUmask(t *testing.T) {
	for _, c := range []struct {
		umask int
		want  os.FileMode
	}{{0o022, 0o644}, {0o077, 0o600}} {
		old := syscall.Umask(c.umask)
		path := filepath.Join(t.TempDir(), "f")
		err := WriteAtomic(path, []byte("x"))
		syscall.Umask(old)
		if err != nil {
			t.Fatal(err)
		}
		if fi, _ := os.Stat(path); fi.Mode().Perm() != c.want {
			t.Errorf("umask %o: mode %o, want %o", c.umask, fi.Mode().Perm(), c.want)
		}
	}
}

func TestDataDirPrecedence(t *testing.T) {
	t.Setenv("HORDE_HOME", "/h")
	t.Setenv("XDG_DATA_HOME", "/x")
	if d, _ := DataDir(); d != "/h" {
		t.Error(d)
	}
	t.Setenv("HORDE_HOME", "")
	if d, _ := DataDir(); d != "/x/horde" {
		t.Error(d)
	}
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("HOME", "/home/u")
	if d, _ := DataDir(); d != "/home/u/.local/share/horde" {
		t.Error(d)
	}
}

func TestAppendLineAddsMissingNewline(t *testing.T) {
	p := filepath.Join(t.TempDir(), "r.jsonl")
	testkit.Write(t, p, "a")
	if err := AppendLine(p, []byte("b\n")); err != nil || testkit.Read(t, p) != "a\nb\n" {
		t.Errorf("%v %q", err, testkit.Read(t, p))
	}
}
