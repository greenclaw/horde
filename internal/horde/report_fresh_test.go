package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"horde/internal/report"
	"horde/internal/testkit"
)

// A plain report check run from the executor's worktree applies the freshness rule as the stop hook does;
// an explicit --fresh still names the tree.
func TestPlainCheckAppliesFreshnessFromTheCurrentDirectory(t *testing.T) {
	mainDir, wt := testkit.Repo(t)
	taskDir := filepath.Join(mainDir, ".horde", "tasks", "T1")
	os.MkdirAll(taskDir, 0o755)
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(testkit.SampleBrief, "§", "`"))
	writeReport(t, taskDir, goodReport())
	passed := time.Now().Add(-time.Hour)
	ledgerDir := filepath.Join(mainDir, ".horde", "ledger")
	os.MkdirAll(ledgerDir, 0o755)
	testkit.Write(t, filepath.Join(ledgerDir, "S1.jsonl"), ledgerLine(t, passed, true, "go test ./..."))
	changed := filepath.Join(wt, "late.txt")
	testkit.Write(t, changed, "before\n")
	testkit.Git(t, wt, "add", "late.txt")
	testkit.Git(t, wt, "commit", "-q", "-m", "late")
	testkit.Write(t, changed, "after the check\n")
	later := passed.Add(10 * time.Minute)
	os.Chtimes(changed, later, later)

	other, _ := testkit.Repo(t)
	old := passed.Add(-time.Hour)
	filepath.Walk(other, func(p string, _ os.FileInfo, _ error) error { os.Chtimes(p, old, old); return nil })

	t.Chdir(wt)
	if code, out := horde(t, "report", "check", taskDir); code != 1 || !strings.Contains(out, "late.txt changed at") || !strings.Contains(out, "run the check again") {
		t.Errorf("plain check from the worktree: want the freshness refusal: %d %s", code, out)
	}
	if code, out := horde(t, "report", "check", taskDir, "--fresh", other); code != 0 {
		t.Errorf("explicit --fresh must win: %d %s", code, out)
	}
	// and it is other's files that are dated, not the rule skipped
	late := filepath.Join(other, "other.txt")
	testkit.Write(t, late, "before\n")
	testkit.Git(t, other, "add", "other.txt")
	testkit.Git(t, other, "commit", "-q", "-m", "other")
	testkit.Write(t, late, "after the check\n")
	os.Chtimes(late, later, later)
	if code, out := horde(t, "report", "check", taskDir, "--fresh", other); code != 1 || !strings.Contains(out, "other.txt changed at") {
		t.Errorf("--fresh other: want other's change dated: %d %s", code, out)
	}
}

// The lead's hint names the executor's tree, so a plain check run from the main checkout dates the right files.
func TestClaimedEventTextNamesTheExecutorTree(t *testing.T) {
	sc := report.StopCheck{OK: true, Tree: "/x/wt", Session: "S1"}
	if got := claimedEventText("T1", "/m/.horde/tasks/T1", sc); !strings.HasSuffix(got, "read: horde report check /m/.horde/tasks/T1 --fresh /x/wt --session S1") {
		t.Error(got)
	}
	sc.Tree = "/x/my wt"
	if got := claimedEventText("T1", "/m/.horde/tasks/T1", sc); !strings.HasSuffix(got, "--fresh '/x/my wt' --session S1") {
		t.Error(got)
	}
	sc.Tree = ""
	if got := claimedEventText("T1", "/m/.horde/tasks/T1", sc); !strings.HasSuffix(got, "read: horde report check /m/.horde/tasks/T1") {
		t.Error(got)
	}
}
