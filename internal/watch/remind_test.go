package watch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

func rmRows(t *testing.T, dir string) []reminderRow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "reminders.jsonl"))
	if err != nil {
		return nil
	}
	var rows []reminderRow
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var r reminderRow
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("bad row %q: %v", l, err)
		}
		rows = append(rows, r)
	}
	return rows
}

func TestRemindRecordsAndPrintsID(t *testing.T) {
	dir := testkit.FbHome(t)
	mainDir, wt := testkit.Repo(t)
	old, _ := os.Getwd()
	if err := os.Chdir(wt); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)

	today := time.Now().Format("2006-01-02")
	code, out := horde(t, "remind", today, "check", "VERIFY-EXP", "results")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	id := strings.TrimSpace(out)
	rows := rmRows(t, dir)
	if len(rows) != 1 {
		t.Fatalf("got %d rows: %+v", len(rows), rows)
	}
	r := rows[0]
	if r.Due != today || r.Repo != mainDir || r.Text != "check VERIFY-EXP results" || r.TS == "" {
		t.Fatalf("unexpected row: %+v", r)
	}
	sumBytes := sha256.Sum256([]byte(r.TS + "\n" + r.Due + "\n" + r.Repo + "\n" + r.Text))
	wantID := "rm-" + hex.EncodeToString(sumBytes[:])[:10]
	if id != wantID {
		t.Errorf("id %q, want %q", id, wantID)
	}
	if fi, err := os.Stat(filepath.Join(dir, "reminders.jsonl")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode: %v %v", fi, err)
	}

	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if code, _ := horde(t, "remind", today, "outside repo"); code != 0 {
		t.Fatal("must work outside a repository")
	}
	if rows := rmRows(t, dir); len(rows) != 2 || rows[1].Repo != "" {
		t.Errorf("outside repo: %+v", rows)
	}
}

func TestRemindRefusesBadOrPastDateAndUsage(t *testing.T) {
	dir := testkit.FbHome(t)
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	for _, date := range []string{yesterday, "not-a-date", "2026-02-30", "2026-12-1", "12-01-2026"} {
		code, out := horde(t, "remind", date, "something")
		if code != 1 {
			t.Errorf("%q: want exit 1, got %d: %s", date, code, out)
		}
	}
	today := time.Now().Format("2006-01-02")
	if code, out := horde(t, "remind", today, "   "); code != 1 {
		t.Errorf("empty text: want exit 1, got %d: %s", code, out)
	}
	for _, args := range [][]string{{"remind"}, {"remind", today}, {"remind", "--bogus", "x"}, {"remind", "list", "--bogus"}} {
		if code, out := horde(t, args...); code != 64 || !strings.Contains(out, "usage: horde remind") {
			t.Errorf("%v: want 64 with usage, got %d: %s", args, code, out)
		}
	}
	if code, out := horde(t, "remind", "--help"); code != 0 || !strings.Contains(out, "usage: horde remind") {
		t.Errorf("--help: %d %q", code, out)
	}
	if len(rmRows(t, dir)) != 0 {
		t.Errorf("refusals must not write rows: %+v", rmRows(t, dir))
	}
}

func TestRemindListOpenAndAll(t *testing.T) {
	r := newDeckRig(t)
	today := time.Now().Format("2006-01-02")
	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	old, _ := os.Getwd()
	if err := os.Chdir(r.main); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)

	_, out1 := horde(t, "remind", today, "open check")
	_, out2 := horde(t, "remind", tomorrow, "closed check")
	id1, id2 := strings.TrimSpace(out1), strings.TrimSpace(out2)

	r.take(0, "took "+id2, id2)
	r.take(0, "done "+id2, "--done", id2)

	code, out := horde(t, "remind", "list")
	if code != 0 {
		t.Fatalf("list exit %d: %s", code, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 1 || lines[0] != id1+"  "+today+"  main  open check" {
		t.Fatalf("list got:\n%s", out)
	}

	code, outAll := horde(t, "remind", "list", "--all")
	if code != 0 {
		t.Fatalf("list --all exit %d: %s", code, outAll)
	}
	linesAll := strings.Split(strings.TrimSpace(outAll), "\n")
	if len(linesAll) != 2 || linesAll[0] != id1+"  "+today+"  main  open check" || linesAll[1] != id2+"  "+tomorrow+"  main  closed check" {
		t.Fatalf("list --all got:\n%s", outAll)
	}
}

func TestRemindIDIncludesRepo(t *testing.T) {
	a := reminderRow{TS: "2026-12-01T10:00:00Z", Due: "2026-12-01", Repo: "/repo/a", Text: "same"}
	b := reminderRow{TS: "2026-12-01T10:00:00Z", Due: "2026-12-01", Repo: "/repo/b", Text: "same"}
	if reminderID(a) == reminderID(b) {
		t.Fatalf("same id %s for two repos", reminderID(a))
	}
}

func TestRemindAppendAfterMissingNewline(t *testing.T) {
	dir := testkit.FbHome(t)
	rPath := filepath.Join(dir, "reminders.jsonl")
	testkit.Write(t, rPath, `{"ts":"2026-12-27T00:00:00Z","due":"2026-12-28","text":"half`)

	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	code, out := horde(t, "remind", tomorrow, "verify rollout")
	if code != 0 {
		t.Fatalf("remind: exit %d: %s", code, out)
	}
	id := strings.TrimSpace(out)
	code, listed := horde(t, "remind", "list", "--all")
	if code != 0 {
		t.Fatalf("remind list: exit %d: %s", code, listed)
	}
	if !strings.Contains(listed, id) {
		t.Fatalf("new reminder %s missing after missing trailing newline:\n%s\nfile:\n%s", id, listed, testkit.Read(t, rPath))
	}
}
