package gate

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// the lead's own horde review leaves session_id and transcript empty; an old row without them still reads
func TestReviewRowTraceFields(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	if _, err := RecordReview(taskDir, "reviewer", testkit.ReviewFile(t, testkit.GateClean), "abc", &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	line := strings.TrimSpace(testkit.Read(t, filepath.Join(taskDir, "reviews.jsonl")))
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatal(err)
	}
	if v, ok := m["from"]; !ok || v != "" {
		t.Errorf("from: %v", m)
	}
	if v, ok := m["session_id"]; !ok || v != "" {
		t.Errorf("session_id: %v", m)
	}
	if v, ok := m["transcript"]; !ok || v != "" {
		t.Errorf("transcript: %v", m)
	}
	delete(m, "from")
	delete(m, "session_id")
	delete(m, "transcript")
	m["head"] = "old"
	old, _ := json.Marshal(m)
	testkit.Write(t, filepath.Join(taskDir, "reviews.jsonl"), line+"\n"+string(old)+"\n")
	if rows, err := ReadReviewRows(taskDir); err != nil || len(rows) != 2 || rows[1].Head != "old" {
		t.Errorf("%v %v", rows, err)
	}
}

func TestUnverifiedDecisions(t *testing.T) {
	brief := "# T\n## Decisions already made (do not revisit)\n- a (Unverified - check first)\n- b\n  - c unverified\n## Scope\n- d unverified\n"
	if got := strings.Join(unverifiedDecisions([]byte(brief)), "|"); got != "- a (Unverified - check first)|- c unverified" {
		t.Errorf("%q", got)
	}
	if got := unverifiedDecisions([]byte("# T\n- x unverified\n")); len(got) != 0 {
		t.Errorf("%q", got)
	}
}
