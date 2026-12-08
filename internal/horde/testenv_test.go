package horde

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// hermeticGit keeps the developer's git setup out of the repositories tests create, as on a CI runner: no global or
// system config (a global hooksPath ran hooks on every test commit and push) and no background maintenance. On macOS
// it also puts the real git first on PATH: /usr/bin/git is an Xcode stub that doubles the cost of every spawn.
func hermeticGit(dir string) {
	config := filepath.Join(dir, "gitconfig")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(config, []byte("[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n"), 0o644); err != nil {
		panic(err)
	}
	os.Setenv("GIT_CONFIG_GLOBAL", config)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if runtime.GOOS != "darwin" {
		return
	}
	if path, err := exec.LookPath("git"); err != nil || path != "/usr/bin/git" {
		return // the developer already chose another git
	}
	out, err := exec.Command("xcrun", "-f", "git").Output() // without developer tools it exits 1, as the stub would fail
	if err != nil {
		return
	}
	bin := filepath.Join(dir, "gitbin") // a dir of its own: nothing else from the toolchain joins PATH
	RealGit = filepath.Join(bin, "git")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		panic(err)
	}
	if err := os.Symlink(strings.TrimSpace(string(out)), RealGit); err != nil {
		panic(err)
	}
	os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// executable puts a script at path. The first run of a newly written executable costs about 90 ms on macOS (the system
// assesses each new file), a hard link to a file that already ran costs nothing extra, so every text is written once
// per test run under testRoot and linked from there. The shared copy is read-only: a test that rewrote a fake in place
// would change it for every later test, so such a rewrite fails instead; call executable again to replace a fake.
func executable(t *testing.T, path, text string) {
	t.Helper()
	h := sha256.Sum256([]byte(text))
	shared := filepath.Join(TestRoot, "exe", hex.EncodeToString(h[:]))
	if _, err := os.Stat(shared); err != nil {
		if err := os.MkdirAll(filepath.Dir(shared), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(shared+".tmp", []byte(text), 0o555); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(shared+".tmp", shared); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Link(shared, path); err != nil { // another file system: a plain copy
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}
