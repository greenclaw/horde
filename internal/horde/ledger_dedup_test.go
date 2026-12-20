package horde

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

func idCount(rows []map[string]any, id string) int {
	n := 0
	for _, r := range rows {
		if r["id"] == id {
			n++
		}
	}
	return n
}

// One Bash call leaves one row: the failure pair shares a tool_use_id, in either order.
func TestFailingPairLeavesOneRowInEitherOrder(t *testing.T) {
	for name, order := range map[string][2]string{"failure first": {"PostToolUseFailure", "PostToolUse"}, "completion first": {"PostToolUse", "PostToolUseFailure"}} {
		mainDir, _ := testkit.TaskFixture(t)
		extra := map[string]map[string]any{"PostToolUseFailure": liveFailure, "PostToolUse": liveFailed}
		for _, h := range order {
			hookRun(t, "post-tool", liveEvent(mainDir, h, extra[h]))
		}
		rows := testkit.ReadLedger(t, ledgerPath(mainDir))
		if len(rows) != 1 || rows[0]["ok"] == true || rows[0]["exit"] != float64(1) {
			t.Errorf("%s: %v", name, rows)
		}
	}
}

func TestDifferentIDsLeaveTwoRows(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", liveFailure))
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", map[string]any{"error": "Exit code 1", "tool_use_id": "toolu_B"}))
	if rows := testkit.ReadLedger(t, ledgerPath(mainDir)); len(rows) != 2 {
		t.Errorf("%v", rows)
	}
}

func TestRowsWithoutIDAreAlwaysAppended(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	for i := 0; i < 2; i++ {
		hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", map[string]any{"error": "Exit code 1", "tool_use_id": ""}))
	}
	if rows := testkit.ReadLedger(t, ledgerPath(mainDir)); len(rows) != 2 {
		t.Errorf("%v", rows)
	}
}

// Documented limit: only the last 16 KB is searched, so a twin further back is appended again.
func TestTwinBeyondTheTailIsAppended(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", liveFailure))
	path := ledgerPath(mainDir)
	for i := 0; i < 20; i++ {
		report.AppendLedger(path, report.Entry{TS: time.Now(), OK: true, Cmd: strings.Repeat("x", 1000), ID: fmt.Sprint("filler", i)})
	}
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", liveFailed))
	if n := idCount(testkit.ReadLedger(t, path), "toolu_A"); n != 2 {
		t.Errorf("rows with the id: %d", n)
	}
	// a twin inside the tail is still skipped
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", liveFailure))
	if n := idCount(testkit.ReadLedger(t, path), "toolu_A"); n != 2 {
		t.Errorf("rows with the id after the third event: %d", n)
	}
}
