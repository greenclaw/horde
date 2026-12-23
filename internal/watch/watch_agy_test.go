package watch

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

func watchAgyRig(t *testing.T, task string) (r *deckRig, convDir, brief, wt string) {
	t.Helper()
	r = newDeckRig(t)
	convDir = r.setupAgy()
	r.registerRepos(r.main)
	r.tick() // seed empty repo first
	wt = r.taskTree("feature/task/"+task, task)
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "agy-x", title: task, profile: "personal", path: wt, status: "waiting", tool: "antigravity"},
	)
	brief = r.writeBrief(r.main, task, "my-lead")
	return r, convDir, brief, wt
}

func TestWatchStalledAntigravityFoundByWorkspace(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	r, convDir, brief, wt := watchAgyRig(t, "WSW1")
	testkit.AgySummariesDB(t, filepath.Dir(convDir), [][4]string{{"conv-wsw-uuid", "0", "file://" + wt, "WSW1 Fix Round 2"}})
	oldTime := time.Now().Add(-20 * time.Minute).Truncate(time.Second)
	p := filepath.Join(convDir, "conv-wsw-uuid.db")
	testkit.Write(t, p, "db")
	if err := os.Chtimes(p, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	out := r.tick()
	msg := r.sent("lead-1")
	if !strings.Contains(msg, "WSW1: Antigravity executor idle since "+oldTime.Format(time.RFC3339)) || r.received("lead-1", stalledEventID(repo.Canon(brief), oldTime)) != 1 {
		t.Fatalf("workspace route should find the conversation:\n%s\nout:\n%s", msg, out)
	}
	if strings.Contains(out, "workspace lookup failed") {
		t.Errorf("unexpected warn:\n%s", out)
	}
}

func TestWatchAntigravityWorkspaceFailureWarns(t *testing.T) {
	r, convDir, _, _ := watchAgyRig(t, "WSW2") // no summaries db: the title route answers
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), "ID SIZE MODIFIED STATUS TITLE\nconv-wsw2-uuid 1.0 MB 2026-12-01 15:40 idle WSW2 Fix Round 1\n")
	oldTime := time.Now().Add(-20 * time.Minute)
	p := filepath.Join(convDir, "conv-wsw2-uuid.db")
	testkit.Write(t, p, "db")
	if err := os.Chtimes(p, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	out := r.tick()
	if !strings.Contains(out, "WSW2: antigravity workspace lookup failed, matched by title: ") {
		t.Errorf("want the workspace failure warned, got:\n%s", out)
	}
}

func TestWatchAntigravityIdleAfterFailedShip(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	r, convDir, taskDir, wt := watchAgyRig(t, "WSW3")
	testkit.AgySummariesDB(t, filepath.Dir(convDir), [][4]string{{"conv-wsw3-uuid", "0", "file://" + wt, "WSW3 Fix Round 2"}})

	now := time.Now().Truncate(time.Second)
	oldClaimAt := now.Add(-60 * time.Minute)
	shipAt := now.Add(-50 * time.Minute)
	sendAt := now.Add(-40 * time.Minute)
	idleAt := now.Add(-20 * time.Minute)

	chtimes := func(p string, ts time.Time) {
		t.Helper()
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	sc := report.StopCheck{OK: true, Tree: wt, ReportSHA256: "old", Head: "head1", CheckedAt: oldClaimAt.Format(time.RFC3339)}
	r.writeStopCheck(taskDir, sc)
	chtimes(filepath.Join(taskDir, "stop-check.json"), oldClaimAt)
	shipPath := filepath.Join(taskDir, "ship.json")
	testkit.Write(t, shipPath, `{"ok":false,"last_line":"CI red"}`)
	chtimes(shipPath, shipAt)
	sendsPath := filepath.Join(taskDir, "sends.jsonl")
	testkit.Write(t, sendsPath, `{"at":"`+sendAt.UTC().Format(time.RFC3339)+`","kind":"fix-round","file":"/x/fix-round-1.md","result":"written"}`+"\n")
	chtimes(sendsPath, sendAt)
	dbPath := filepath.Join(convDir, "conv-wsw3-uuid.db")
	testkit.Write(t, dbPath, "db")
	chtimes(dbPath, idleAt)

	out := r.tick()
	msg := r.sent("lead-1")
	wantID := stalledEventID(repo.Canon(taskDir), idleAt)
	if !strings.Contains(msg, "WSW3: Antigravity executor idle since "+idleAt.Format(time.RFC3339)) || r.received("lead-1", wantID) != 1 {
		t.Fatalf("idle notice not delivered for reopened Antigravity task:\nmsg:\n%s\nout:\n%s", msg, out)
	}
}
