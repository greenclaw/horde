package ship

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

// A second horde ship with Ship command: merge refuses immediately without waiting when another merge holds the lock.
func TestShipMergeRefusesWhileLocked(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	testkit.Git(t, mainDir, "config", "user.name", "Test")
	testkit.Git(t, mainDir, "config", "user.email", "test@example.com")
	base := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	wt := filepath.Join(mainDir, ".worktrees", "feature-task-T1")
	testkit.Git(t, mainDir, "worktree", "add", "-q", "-b", "feature/task/T1", wt, base)
	testkit.Write(t, filepath.Join(wt, "a.txt"), "from T1\n")
	testkit.Git(t, wt, "add", "a.txt")
	testkit.Git(t, wt, "commit", "-q", "-m", "work")
	tip := testkit.Git(t, wt, "rev-parse", "HEAD")
	dir := filepath.Join(mainDir, ".horde", "tasks", "T1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	common, err := repo.CommonDir(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	lf, err := os.OpenFile(filepath.Join(common, "horde-merge.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	task := shipTask{dir: dir, id: "T1", main: mainDir, base: "main", branch: "feature/task/T1", tip: tip, tree: wt}
	var out, errb bytes.Buffer
	code := shipMerge(task, true, &out, &errb)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if code != 1 || len(lines) != 1 || !strings.Contains(lines[0], "another horde ship merge is in progress") {
		t.Fatalf("shipMerge ran while horde-merge.lock was held (code=%d stdout=%q stderr=%q)", code, out.String(), errb.String())
	}
	if merged := testkit.Git(t, mainDir, "rev-parse", "main"); merged != base {
		t.Fatalf("main moved from %s to %s while lock was held", base, merged)
	}
}
