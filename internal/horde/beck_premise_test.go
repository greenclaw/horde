package horde

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A beck must record its premise check (BECK-PREMISE, 2026-12-13): the sandbox lets it write premise-check.json and
// nothing else in that directory (pipe-guard.jsonl lives there too).
func TestBeckSettingsPremiseState(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	p, err := beckPrepare(main, false, false)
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
	// the file only: no other string under the directory anywhere in the parsed settings
	var all any
	readJSON(t, p.settings, &all)
	var under []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			if strings.Contains(v, dir) {
				under = append(under, v)
			}
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			for _, e := range v {
				walk(e)
			}
		}
	}
	walk(all)
	if !reflect.DeepEqual(under, want) {
		t.Errorf("settings strings under %s = %q, want only %q", dir, under, want)
	}
}
