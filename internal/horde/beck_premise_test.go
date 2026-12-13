package horde

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"horde/internal/testkit"
)

// A beck must record its premise check (BECK-PREMISE, 2026-12-13): the sandbox lets it write premise-check.json and
// nothing else in that directory (pipe-guard.jsonl lives there too).
func TestBeckSettingsPremiseState(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	p, err := beckPrepare(main, false)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Sandbox struct {
			Filesystem struct{ AllowWrite []string }
		}
	}
	readJSON(t, p.settings, &s)
	dir := filepath.Join(os.Getenv("HOME"), ".local", "share", "claude-managed-settings")
	want := []string{filepath.Join(dir, "premise-check.json")}
	if !reflect.DeepEqual(s.Sandbox.Filesystem.AllowWrite, want) {
		t.Errorf("allowWrite = %q, want %q", s.Sandbox.Filesystem.AllowWrite, want)
	}
	// the file only: no other path under the directory anywhere in the settings
	if n := strings.Count(testkit.Read(t, p.settings), dir); n != 1 {
		t.Errorf("settings name %s %d times, want once (the premise-check.json entry)", dir, n)
	}
}
