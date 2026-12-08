package horde

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"horde/internal/testkit"
)

// executable puts a script at path. The first run of a newly written executable costs about 90 ms on macOS (the system
// assesses each new file), a hard link to a file that already ran costs nothing extra, so every text is written once
// per test run under testkit.TestRoot and linked from there. The shared copy is read-only: a test that rewrote a fake in place
// would change it for every later test, so such a rewrite fails instead; call executable again to replace a fake.
func executable(t *testing.T, path, text string) {
	t.Helper()
	h := sha256.Sum256([]byte(text))
	shared := filepath.Join(testkit.TestRoot, "exe", hex.EncodeToString(h[:]))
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
