package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListReviewTraces(t *testing.T) {
	dir := t.TempDir()
	if got := listReviewTraces(dir); got != "none" {
		t.Errorf("%q", got)
	}
	os.WriteFile(filepath.Join(dir, "risk.json"), []byte(`{"head":"abcdef0123","session_id":"s","transcript":"/t/s.jsonl"}`), 0o644)
	os.WriteFile(filepath.Join(dir, "reviews.jsonl"), []byte(`{"kind":"reviewer","file":"a","transcript":"/t/1.jsonl"}
{"kind":"reviewer","head":"bbbbbbb999","file":"b","transcript":""}
{"kind":"security","file":""}
`), 0o644)
	got := listReviewTraces(dir)
	for _, want := range []string{
		"risk (head abcdef0): " + filepath.Join(dir, "risk-check.md") + " (missing: ",
		"transcript=/t/s.jsonl",
		"reviewer (head bbbbbbb): " + filepath.Join(dir, "reviews", "b") + " transcript=none",
		"security (head ): unknown (the row names no file) transcript=none",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	os.WriteFile(filepath.Join(dir, "risk-check.md"), []byte("x"), 0o644)
	if got := listReviewTraces(dir); strings.Contains(got, "missing") {
		t.Errorf("%s", got)
	}
}
