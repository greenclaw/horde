package feedback

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestRecordAddsMissingNewline(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HORDE_HOME", dir)
	path := filepath.Join(dir, "feedback.jsonl")
	first := `{"ts":"2026-12-01T00:00:00Z","kind":"note","text":"first"}`
	if err := os.WriteFile(path, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, _, err := Record(FeedbackRow{Kind: "note", Text: "second"}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %o, want 600", fi.Mode().Perm())
	}
	lines := strings.Split(strings.TrimSuffix(testkit.Read(t, path), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d line(s), want 2:\n%q", len(lines), testkit.Read(t, path))
	}
	if lines[0] != first {
		t.Errorf("line 0 = %q, want %q", lines[0], first)
	}
	var got FeedbackRow
	if err := json.Unmarshal([]byte(lines[1]), &got); err != nil || got.Text != "second" {
		t.Errorf("line 1 = %q (err %v), want text \"second\"", lines[1], err)
	}
}
