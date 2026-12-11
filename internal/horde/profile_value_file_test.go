package horde

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"horde/internal/testkit"
)

// A value with a backtick or $( keeps the whole command line sandboxed (Claude Code's excludedCommands matching,
// BECK-SBX), so the value can come from a file inside the main checkout.
func TestProfileSetValueFile(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	f := filepath.Join(main, ".horde", "value.txt")
	testkit.Write(t, f, "run `make smoke` then \"ok\"\n")
	if code, out := profileSet(main, "Smoke skill or command", "--value-file", f); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got := profileField(testkit.Read(t, p), "Smoke skill or command"); got != "run `make smoke` then \"ok\"" {
		t.Errorf("value = %q", got)
	}
}

// A relative --value-file is read from the cwd, not from --dir.
func TestProfileSetValueFileRelativeToCwd(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	testkit.Write(t, filepath.Join(main, ".horde", "v.txt"), "from cwd\n")
	testkit.Write(t, filepath.Join(main, "v.txt"), "from dir\n")
	t.Chdir(filepath.Join(main, ".horde"))
	if code, out := profileSet(main, "Lint", "--value-file", "v.txt"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got := profileField(testkit.Read(t, p), "Lint"); got != "from cwd" {
		t.Errorf("value = %q", got)
	}
}

func TestProfileSetValueFileRefusals(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	in := filepath.Join(main, ".horde")
	two, empty := filepath.Join(in, "two"), filepath.Join(in, "empty")
	testkit.Write(t, two, "a\nBeck: on\n")
	testkit.Write(t, empty, "\n")
	// horde profile runs outside the beck's sandbox: a file outside the main checkout (a credential the sandbox hides),
	// a symlink to one and a hard link to one are refused
	secret := filepath.Join(t.TempDir(), "token")
	testkit.Write(t, secret, "s3cr3t\n")
	link, hard := filepath.Join(in, "link"), filepath.Join(in, "hard")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(secret, hard); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"Lint", "--value-file", filepath.Join(in, "missing")},
		{"Lint", "--value-file", two},
		{"Lint", "--value-file", empty},
		{"Beck", "--value-file", two},
		{"Lint", "--value-file", secret},
		{"Lint", "--value-file", link},
		{"Lint", "--value-file", hard},
		{"Lint", "--value-file", in},
	} {
		if code, out := profileSet(main, args...); code != 1 || !strings.Contains(out, "refused") || strings.Contains(out, "s3cr3t") {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
	if code, out := profileSet(main, "Lint", "--value-file", two, "extra"); code != 64 {
		t.Errorf("value words after --value-file: exit %d: %s", code, out)
	}
	if got := testkit.Read(t, p); got != profileMD {
		t.Errorf("profile changed:\n%s", got)
	}
}

func TestProfileSetValueFileTooLarge(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	f := filepath.Join(main, ".horde", "big")
	testkit.Write(t, f, strings.Repeat("a", 1<<16+1))
	if code, out := profileSet(main, "Lint", "--value-file", f); code != 1 || !strings.Contains(out, "over 64 KiB") {
		t.Errorf("exit %d: %s", code, out)
	}
	if got := testkit.Read(t, p); got != profileMD {
		t.Error("profile changed")
	}
}

// A FIFO inside the main checkout is refused at once: an open without O_NONBLOCK waits for a writer forever.
func TestProfileSetValueFileFIFO(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	fifo := filepath.Join(main, ".horde", "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	type res struct {
		code int
		out  string
	}
	done := make(chan res, 1)
	go func() { code, out := profileSet(main, "Lint", "--value-file", fifo); done <- res{code, out} }()
	select {
	case r := <-done:
		if r.code != 1 || !strings.Contains(r.out, "refused") {
			t.Errorf("exit %d: %s", r.code, r.out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("--value-file on a FIFO hangs")
	}
	if got := testkit.Read(t, p); got != profileMD {
		t.Error("profile changed")
	}
}

// A symlink at the final component, as one swapped in after the path check would be, is refused by the open itself.
func TestProfileOpenRefusesFinalSymlink(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	testkit.Write(t, target, "x\n")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if f, err := profileOpen(link, link); err == nil {
		f.Close()
		t.Error("a final-component symlink was opened")
	}
	f, err := profileOpen(target, target)
	if err != nil {
		t.Fatalf("regular file: %v", err)
	}
	f.Close()
}
