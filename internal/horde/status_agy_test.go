package horde

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"horde/internal/testkit"
)

func TestAgyTitleMatches(t *testing.T) {
	for title, want := range map[string]bool{
		"Implement Task LEDGER-12":             true,
		"LEDGER-12 Fix Round 2":                true,
		"Task LEDGER-12: implement. Brief: /x": true,
		"LEDGER-123 x":                         false,
		"Implement Task XLEDGER-12":            false,
		"LEDGER-12_b":                          false,
		"(untitled)":                           false,
		"fix (LEDGER-12)":                      true,
		"LEDGER-123 then LEDGER-12 later":      true,
	} {
		if got := agyTitleMatches(title, "LEDGER-12"); got != want {
			t.Errorf("agyTitleMatches(%q) = %v, want %v", title, got, want)
		}
	}
}

func agyRig(t *testing.T, id string) *statusRig {
	t.Helper()
	r := newStatusRig(t, id, "task/"+id)
	testkit.Write(t, filepath.Join(r.fake, "output.txt"), "ok\n")
	testkit.Write(t, filepath.Join(r.fake, "all.json"), fmt.Sprintf(`[{"id":"sess-x","title":%q,"path":%q,"profile":"personal","tool":"antigravity"}]`, id, r.worktree))
	testkit.Write(t, filepath.Join(r.fake, "profile.json"), `[{"id":"sess-x","status":"idle","status_source":"live","tmux_session":"tmux-x","tool":"antigravity"}]`)
	return r
}

func agyConvDir() string {
	return filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "conversations")
}

func TestStatusAntigravityFixRoundTitleNewestWins(t *testing.T) {
	r := agyRig(t, "LEDGER-12")
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), strings.Join([]string{
		"ID SIZE MODIFIED STATUS TITLE",
		"conv-impl-uuid 1.0 MB 2026-12-01 15:40 idle Implement Task LEDGER-12",
		"conv-fix-uuid 1.0 MB 2026-12-01 15:46 active LEDGER-12 Fix Round 2",
		"conv-other-uuid 1.0 MB 2026-12-01 15:47 active LEDGER-123 x",
	}, "\n")+"\n")
	for id, age := range map[string]time.Duration{"conv-impl-uuid": 10 * time.Minute, "conv-fix-uuid": 0, "conv-other-uuid": 0} {
		p := filepath.Join(agyConvDir(), id+".db")
		testkit.Write(t, p, "x")
		ts := time.Now().Add(-age)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	// the LEDGER-123 conversation is newest but must not count; the fix round (fresh) wins over the old one
	var out, errBuf bytes.Buffer
	if code := runStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "state: working (activity ") {
		t.Errorf("want working, got:\n%s", out.String())
	}
	// only the unrelated LEDGER-123 conversation: unknown
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), "ID SIZE MODIFIED STATUS TITLE\nconv-other-uuid 1.0 MB 2026-12-01 15:47 active LEDGER-123 x\n")
	out.Reset()
	runStatus([]string{r.taskDir}, &out, &errBuf)
	if !strings.Contains(out.String(), "state: unknown: no antigravity conversation titled for task LEDGER-12") {
		t.Errorf("want unknown, got:\n%s", out.String())
	}
}

// agySummariesDB builds a WAL-mode conversation_summaries.db like agy's (full columns, no -shm left
// behind), with one row per [id, nesting_depth, workspace uri, title].
func agySummariesDB(t *testing.T, cli string, rows [][4]string) {
	t.Helper()
	sql := "pragma journal_mode=wal; create table conversation_summaries (conversation_id text, title text, workspace_uris text, nesting_depth integer not null default 0);"
	for _, r := range rows {
		sql += fmt.Sprintf("insert into conversation_summaries values ('%s','%s','[\"%s\"]',%s);", r[0], r[3], r[2], r[1])
	}
	db := filepath.Join(cli, "conversation_summaries.db")
	if out, err := exec.Command("sqlite3", db, sql).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	_ = os.Remove(db + "-shm")
}

func dirNames(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return strings.Join(names, ",")
}

func TestStatusAntigravityWorkspaceBeatsOtherTitle(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	r := agyRig(t, "WS-1")
	cli := filepath.Dir(agyConvDir())
	agySummariesDB(t, cli, [][4]string{
		{"conv-ws-uuid", "0", "file://" + r.worktree, ""},
		{"conv-title-uuid", "0", "file:///elsewhere", "Implement Task WS-1"},
		{"conv-sub-uuid", "1", "file://" + r.worktree, ""},
	})
	before := dirNames(t, cli)
	// workspace conversation is old (idle); a title match of another tree and a fresh subagent row must not win
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), "ID SIZE MODIFIED STATUS TITLE\nconv-ws-uuid 1.0 MB 2026-12-01 15:40 idle (untitled)\nconv-title-uuid 1.0 MB 2026-12-01 15:47 active Implement Task WS-1\n")
	for _, id := range []string{"conv-ws-uuid", "conv-title-uuid", "conv-sub-uuid"} {
		testkit.Write(t, filepath.Join(agyConvDir(), id+".db"), "x")
	}
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(filepath.Join(agyConvDir(), "conv-ws-uuid.db"), old, old); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if code := runStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "state: idle (activity ") || strings.Contains(out.String(), "workspace lookup failed") ||
		!strings.Contains(out.String(), "; 1 conversations in this workspace, none titled for WS-1; newest taken") {
		t.Errorf("workspace conversation (idle) should win by workspace, got:\n%s", out.String())
	}
	if after := dirNames(t, cli); after != before {
		t.Errorf("agy dir was written: %q -> %q", before, after)
	}
}

func TestAgyWorkspaceURIForms(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	tree := filepath.Join(t.TempDir(), "my tree é")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	cli := t.TempDir()
	conv := filepath.Join(cli, "conversations")
	agySummariesDB(t, cli, [][4]string{
		{"enc", "0", (&url.URL{Scheme: "file", Path: tree}).String(), ""},
		{"localhost", "0", (&url.URL{Scheme: "file", Host: "localhost", Path: tree}).String(), ""},
		{"other-host", "0", (&url.URL{Scheme: "file", Host: "box", Path: tree}).String(), ""},
		{"sub", "2", (&url.URL{Scheme: "file", Path: tree}).String(), ""},
	})
	convs, err := agyWorkspaceConvs(conv, tree)
	var ids []string
	for _, c := range convs {
		ids = append(ids, c.id)
	}
	if err != nil || strings.Join(ids, ",") != "enc,localhost" {
		t.Errorf("got %v, %v; want enc,localhost", ids, err)
	}
}

func TestStatusAntigravityWorkspaceFailureShownWhenTitleMatches(t *testing.T) {
	r := agyRig(t, "WF-1") // no conversation_summaries.db in the fake home
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), "ID SIZE MODIFIED STATUS TITLE\nconv-wf-uuid 1.0 MB 2026-12-01 15:40 idle WF-1 fix\n")
	testkit.Write(t, filepath.Join(agyConvDir(), "conv-wf-uuid.db"), "x")
	var out, errBuf bytes.Buffer
	if code := runStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "state: working (activity ") || !strings.Contains(out.String(), "workspace lookup failed") || !strings.Contains(out.String(), "matched by title") {
		t.Errorf("want title match with a visible workspace failure, got:\n%s", out.String())
	}
}

func setAgyConvs(t *testing.T, ages map[string]time.Duration) {
	t.Helper()
	for id, age := range ages {
		p := filepath.Join(agyConvDir(), id+".db")
		testkit.Write(t, p, "x")
		ts := time.Now().Add(-age)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
}

// Reviewers (untitled) run in the executor's tree and are newer than the executor: the titled one is the executor.
func TestStatusAntigravityTitledWorkspaceConvBeatsNewerUntitled(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	r := agyRig(t, "RV-1")
	agySummariesDB(t, filepath.Dir(agyConvDir()), [][4]string{
		{"conv-exec-uuid", "0", "file://" + r.worktree, "RV-1 Fix Round 1"},
		{"conv-rev1-uuid", "0", "file://" + r.worktree, ""},
		{"conv-rev2-uuid", "0", "file://" + r.worktree, "Review the diff"},
	})
	setAgyConvs(t, map[string]time.Duration{"conv-exec-uuid": 10 * time.Minute, "conv-rev1-uuid": 0, "conv-rev2-uuid": time.Minute})
	var out, errBuf bytes.Buffer
	if code := runStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "state: idle (activity ") || strings.Contains(out.String(), "none titled") {
		t.Errorf("titled executor conversation (idle) should win over newer reviewers, got:\n%s", out.String())
	}
}

func TestAgyWorkspaceConvsFormatChangeIsAnError(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	cli := t.TempDir()
	db := filepath.Join(cli, "conversation_summaries.db")
	sql := "create table conversation_summaries (conversation_id text, title text, workspace_uris text, nesting_depth integer not null default 0); insert into conversation_summaries values ('a','','not json',0);"
	if out, err := exec.Command("sqlite3", db, sql).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := agyWorkspaceConvs(filepath.Join(cli, "conversations"), "/x"); err == nil || !strings.Contains(err.Error(), "none with readable workspace_uris") {
		t.Errorf("want a format error, got %v", err)
	}
}

func TestStatusAntigravityBothRoutesFailKeepsBothErrors(t *testing.T) {
	r := agyRig(t, "BF-1") // no summaries db
	testkit.Write(t, filepath.Join(r.fake, "agy.fail"), "daemon down\n")
	var out, errBuf bytes.Buffer
	runStatus([]string{r.taskDir}, &out, &errBuf)
	if !strings.Contains(out.String(), "agy conversations list: ") || !strings.Contains(out.String(), "workspace lookup also failed: conversation_summaries.db") {
		t.Errorf("want both errors, got:\n%s", out.String())
	}
}

func TestNewestAgyConvReportsWhyNoneUsable(t *testing.T) {
	_, err := newestAgyConv(t.TempDir(), []string{"gone-1", "gone-2"})
	if err == nil || !strings.Contains(err.Error(), "no activity time for 2 conversations") {
		t.Errorf("got %v", err)
	}
	if id, err := newestAgyConv(t.TempDir(), nil); id != "" || err != nil {
		t.Errorf("empty list: got %q, %v", id, err)
	}
}
