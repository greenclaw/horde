package report

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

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
	if n := len(testkit.ReadLedger(t, path)); n != calls {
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
		if err != nil || len(testkit.ReadLedger(t, path)) != 1 {
			t.Errorf("the row is appended anyway: %v", err)
		}
		t.Logf("returned after %s", time.Since(start))
	case <-time.After(time.Second):
		t.Fatal("AppendLedger waits for a held lock")
	}
}
