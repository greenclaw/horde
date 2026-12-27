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

// shipMerge releases horde-merge.lock after writing ship.json and before cleanup runs.
func TestShipMergeReleasesLockBeforeCleanup(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	testkit.Git(t, mainDir, "config", "user.name", "Test")
	testkit.Git(t, mainDir, "config", "user.email", "test@example.com")
	base := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	wt := filepath.Join(mainDir, ".worktrees", "feature-task-T2")
	testkit.Git(t, mainDir, "worktree", "add", "-q", "-b", "feature/task/T2", wt, base)
	testkit.Write(t, filepath.Join(wt, "a.txt"), "from T2\n")
	testkit.Git(t, wt, "add", "a.txt")
	testkit.Git(t, wt, "commit", "-q", "-m", "work")
	tip := testkit.Git(t, wt, "rev-parse", "HEAD")
	dir := filepath.Join(mainDir, ".horde", "tasks", "T2")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "brief.md"), "# Task T2: test\nBase: main @ "+base+"\n\n## Run config\nMode: session\n")
	testkit.Write(t, filepath.Join(dir, "stop-check.json"), testkit.JsonLine(t, map[string]any{"ok": true, "head": tip, "tree": wt}))

	common, err := repo.CommonDir(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(common, "horde-merge.lock")
	probe := filepath.Join(t.TempDir(), "lock.state")
	bin := t.TempDir()
	t.Setenv("LOCK_PATH", lockPath)
	t.Setenv("PROBE_FILE", probe)
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	t.Setenv("HORDE_HOME", t.TempDir())
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// cleanup calls agent-deck; probe whether horde-merge.lock can be taken non-blockingly there.
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), "#!/bin/sh\n"+
		"if [ \"$1\" = \"profile\" ] && [ \"$2\" = \"list\" ]; then echo '"+testkit.DeckProfiles+"'; exit 0; fi\n"+
		"if [ \"$1\" = \"-p\" ]; then shift 2; fi\n"+
		"if [ \"$1 $2\" = \"list --json\" ]; then\n"+
		"  python3 -c 'import fcntl, os, sys; fd=os.open(sys.argv[1], os.O_RDWR); fcntl.flock(fd, fcntl.LOCK_EX|fcntl.LOCK_NB); print(\"unlocked\")' \"$LOCK_PATH\" > \"$PROBE_FILE\" 2>&1 || true\n"+
		"  echo '[]'; exit 0\n"+
		"fi\n"+
		"exit 0\n")
	testkit.Executable(t, filepath.Join(bin, "tmux"), "#!/bin/sh\nexit 0\n")

	task := shipTask{dir: dir, id: "T2", main: mainDir, base: "main", branch: "feature/task/T2", tip: tip, tree: wt}
	var out, errb bytes.Buffer
	if code := shipMerge(task, false, &out, &errb); code != 0 {
		t.Fatalf("shipMerge failed (code=%d stdout=%q stderr=%q)", code, out.String(), errb.String())
	}
	if got := strings.TrimSpace(testkit.Read(t, probe)); got != "unlocked" {
		t.Fatalf("horde-merge.lock was still held during cleanup (got %q)", got)
	}
}
