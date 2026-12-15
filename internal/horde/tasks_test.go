package horde

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tasksRepo builds a repository with one task per state and a directory without a brief.
func tasksRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	tasks := filepath.Join(repo, ".horde", "tasks")
	day := func(d int) time.Time { return time.Date(2026, 11, d, 12, 0, 0, 0, time.Local) }
	mk := func(id string, d int, files map[string]string) {
		dir := filepath.Join(tasks, id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, day(d), day(d)); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("A-open", 1, map[string]string{"brief.md": "b"})
	mk("B-reported", 2, map[string]string{"brief.md": "b", "report.json": `{"status":"success","summary":"ok"}`})
	mk("C-blocked", 3, map[string]string{"brief.md": "b", "report.json": `{"status":"blocked","summary":"` + strings.Repeat("x", 80) + `"}`})
	mk("D-failed", 4, map[string]string{"brief.md": "b", "report.json": `{"status":"failed","summary":"broke"}`})
	mk("E-bad", 5, map[string]string{"brief.md": "b", "report.json": `{nope`})
	mk("F-shipfail", 6, map[string]string{"brief.md": "b", "report.json": `{"status":"success"}`, "ship.json": `{"ok":false,"last_line":"CI red"}`})
	mk("G-shipped", 7, map[string]string{"brief.md": "b", "ship.json": `{"ok":true,"pr":12}`})
	mk("H-closed", 8, map[string]string{"brief.md": "b", "ship.json": `{"ok":true,"pr":1}`, "closed.json": `{"reason":"superseded"}`})
	mk("I-nobrief", 9, map[string]string{"report.json": `{"status":"success"}`})
	return repo
}

func TestTasksOutput(t *testing.T) {
	repo := tasksRepo(t)
	run1 := func(args ...string) string {
		var out, errb bytes.Buffer
		if code := run(append([]string{"tasks"}, args...), &out, &errb); code != 0 || errb.Len() != 0 {
			t.Fatalf("code %d stderr %q", code, errb.String())
		}
		return out.String()
	}
	want := "A-open  open  2026-11-01  \n" +
		"B-reported  reported  2026-11-02  \n" +
		"C-blocked  blocked  2026-11-03  " + strings.Repeat("x", 60) + "\n" +
		"D-failed  failed  2026-11-04  broke\n" +
		"E-bad  reported  2026-11-05  report.json unreadable\n" +
		"F-shipfail  ship-failed  2026-11-06  CI red\n"
	got := run1(repo)
	if got != want {
		t.Fatalf("tasks:\n%s\nwant:\n%s", got, want)
	}
	if again := run1(repo); again != got {
		t.Fatal("two runs differ")
	}
	wantAll := want + "G-shipped  shipped  2026-11-07  pr:#12\n" + "H-closed  closed  2026-11-08  superseded\n"
	if all := run1("--all", repo); all != wantAll {
		t.Fatalf("tasks --all:\n%s\nwant:\n%s", all, wantAll)
	}
	// nothing unfinished: no output
	empty := t.TempDir()
	if out, err := exec.Command("git", "-C", empty, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if out := run1(empty); out != "" {
		t.Fatalf("empty repo printed %q", out)
	}
}

func TestClose(t *testing.T) {
	repo := tasksRepo(t)
	dir := filepath.Join(repo, ".horde", "tasks", "A-open")
	var out, errb bytes.Buffer
	if code := run([]string{"close", dir, "not", "needed"}, &out, &errb); code != 0 {
		t.Fatalf("close: %d %s", code, errb.String())
	}
	data, _ := os.ReadFile(filepath.Join(dir, "closed.json"))
	if !strings.Contains(string(data), `"reason": "not needed"`) || !strings.Contains(string(data), "closed_at") {
		t.Fatalf("closed.json: %s", data)
	}
	refuse := func(name string, args ...string) {
		t.Helper()
		var o, e bytes.Buffer
		if code := run(append([]string{"close"}, args...), &o, &e); code != 1 || strings.Count(e.String(), "\n") != 1 {
			t.Errorf("%s: code %d stderr %q", name, code, e.String())
		}
	}
	refuse("no brief", filepath.Join(repo, ".horde", "tasks", "I-nobrief"), "why")
	refuse("empty reason", filepath.Join(repo, ".horde", "tasks", "B-reported"), "  ")
	refuse("already closed", dir, "again")
}
