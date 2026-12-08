package horde

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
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
		mainDir, _ := TaskFixture(t)
		extra := map[string]map[string]any{"PostToolUseFailure": liveFailure, "PostToolUse": liveFailed}
		for _, h := range order {
			hookRun(t, "post-tool", liveEvent(mainDir, h, extra[h]))
		}
		rows := ReadLedger(t, ledgerPath(mainDir))
		if len(rows) != 1 || rows[0]["ok"] == true || rows[0]["exit"] != float64(1) {
			t.Errorf("%s: %v", name, rows)
		}
	}
}

func TestDifferentIDsLeaveTwoRows(t *testing.T) {
	mainDir, _ := TaskFixture(t)
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", liveFailure))
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", map[string]any{"error": "Exit code 1", "tool_use_id": "toolu_B"}))
	if rows := ReadLedger(t, ledgerPath(mainDir)); len(rows) != 2 {
		t.Errorf("%v", rows)
	}
}

func TestRowsWithoutIDAreAlwaysAppended(t *testing.T) {
	mainDir, _ := TaskFixture(t)
	for i := 0; i < 2; i++ {
		hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", map[string]any{"error": "Exit code 1", "tool_use_id": ""}))
	}
	if rows := ReadLedger(t, ledgerPath(mainDir)); len(rows) != 2 {
		t.Errorf("%v", rows)
	}
}

// Documented limit: only the last 16 KB is searched, so a twin further back is appended again.
func TestTwinBeyondTheTailIsAppended(t *testing.T) {
	mainDir, _ := TaskFixture(t)
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", liveFailure))
	path := ledgerPath(mainDir)
	for i := 0; i < 20; i++ {
		AppendLedger(path, Entry{TS: time.Now(), OK: true, Cmd: strings.Repeat("x", 1000), ID: fmt.Sprint("filler", i)})
	}
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", liveFailed))
	if n := idCount(ReadLedger(t, path), "toolu_A"); n != 2 {
		t.Errorf("rows with the id: %d", n)
	}
	// a twin inside the tail is still skipped
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", liveFailure))
	if n := idCount(ReadLedger(t, path), "toolu_A"); n != 2 {
		t.Errorf("rows with the id after the third event: %d", n)
	}
}

// Each writer opens the file itself, so flock treats them as it treats two hook processes.
func TestOverlappingAppendsWithOneIDLeaveOneRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "S1.jsonl")
	const calls = 300
	defer func(n int) { ledgerLockTries = n }(ledgerLockTries)
	ledgerLockTries = 10000 // the loser waits however loaded the machine is
	for i := 0; i < calls; i++ {
		e := Entry{TS: time.Now(), Cmd: "go test ./...", ID: fmt.Sprintf("toolu_%d", i)}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				AppendLedger(path, e)
			}()
		}
		close(start)
		wg.Wait()
	}
	if n := len(ReadLedger(t, path)); n != calls {
		t.Errorf("%d rows for %d ids", n, calls)
	}
}

// Only a busy lock is worth a retry; a closed file stands for a filesystem where flock itself fails.
func TestFlockErrorIsNotRetried(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "S1.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	defer func(n int) { ledgerLockTries = n }(ledgerLockTries)
	ledgerLockTries = 5000 // at least 5 s if retried
	start := time.Now()
	lockLedger(f)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("retried an error that is not \"busy\": %s", d)
	}
}

// It passes on code that takes no lock at all: it guards only against a blocking lock.
func TestHeldLedgerLockDoesNotHoldTheHook(t *testing.T) {
	path := filepath.Join(t.TempDir(), "S1.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- AppendLedger(path, Entry{TS: time.Now(), Cmd: "go test ./...", ID: "toolu_A"}) }()
	select {
	case err := <-done:
		if err != nil || len(ReadLedger(t, path)) != 1 {
			t.Errorf("the row is appended anyway: %v", err)
		}
		t.Logf("returned after %s", time.Since(start))
	case <-time.After(time.Second):
		t.Fatal("appendLedger waits for a held lock")
	}
}
