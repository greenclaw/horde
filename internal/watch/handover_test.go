package watch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/feedback"
	"github.com/greenclaw/horde/internal/testkit"
)

func runHandoverCmd(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := RunHandover(args, &out, &errb)
	return code, out.String(), errb.String()
}

func makeTask(t *testing.T, repoMain, id string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(repoMain, ".horde", "tasks", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	for name, body := range files {
		p := filepath.Join(dir, name)
		testkit.Write(t, p, body)
		if err := os.Chtimes(p, day, day); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHandoverAllFourSections(t *testing.T) {
	r := ownerRig(t, twoIssues)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.Local)
	oldNow := handoverNow
	t.Cleanup(func() { handoverNow = oldNow })
	handoverNow = func() time.Time { return now }

	// 1. Tasks: unfinished vs finished vs directory without brief.
	makeTask(t, r.main, "T-open", map[string]string{"brief.md": "b"})
	makeTask(t, r.main, "T-reported", map[string]string{"brief.md": "b", "report.json": `{"status":"success"}`})
	makeTask(t, r.main, "T-blocked", map[string]string{"brief.md": "b", "report.json": `{"status":"blocked","summary":"waiting"}`})
	makeTask(t, r.main, "T-shipfail", map[string]string{"brief.md": "b", "ship.json": `{"ok":false,"last_line":"CI red"}`})
	makeTask(t, r.main, "T-shipped", map[string]string{"brief.md": "b", "ship.json": `{"ok":true,"pr":42}`})
	makeTask(t, r.main, "T-closed", map[string]string{"brief.md": "b", "closed.json": `{"reason":"obsolete"}`})
	makeTask(t, r.main, "T-nobrief", map[string]string{"report.json": `{"status":"success"}`})

	// 2. Reminders: due today, future, repo-less, other repo (all open included, as horde remind list), done (excluded).
	today := now.Format("2006-01-02")
	future := now.AddDate(0, 0, 5).Format("2006-01-02")
	otherRepo := filepath.Join(t.TempDir(), "other-repo")
	if err := os.MkdirAll(otherRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	recRem := func(due, repoPath, text string) string {
		id, err := recordReminder(reminderRow{Due: due, Repo: repoPath, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	remDue := recRem(today, r.main, "check due item")
	remFuture := recRem(future, r.main, "check future item")
	remGlobal := recRem(future, "", "global reminder")
	remDone := recRem(today, r.main, "finished reminder")
	remOther := recRem(today, otherRepo, "other repo reminder")
	doneAt := now.Add(-time.Hour)
	writeHandoverClaim(t, r.home, takeClaim{ID: remDone, Session: "s1", Profile: "personal", At: doneAt, LeaseUntil: now.Add(time.Hour), DoneAt: &doneAt})

	// 3. Feedback: unclaimed, held (7d), active (2h), expired, corrupt claim, seeded-but-held (included), done (excluded), seeded unclaimed (excluded), stop-refused (excluded).
	recFB := func(kind, text string) string {
		if err := feedback.RecordFeedback(feedback.FeedbackRow{Kind: kind, Repo: r.main, Text: text}); err != nil {
			t.Fatal(err)
		}
		rows := testkit.FbRows[feedback.FeedbackRow](t, r.home)
		return feedback.FeedbackID(rows[len(rows)-1])
	}
	fbUnclaimed := recFB("note", "unclaimed bug\nsecond line")
	fbHeld := recFB("note", "waiting for owner")
	fbActive := recFB("digest", "digest finding")
	fbExpired := recFB("note", "expired claim note")
	fbCorrupt := recFB("note", "corrupt claim note")
	fbDone := recFB("note", "already fixed")
	fbSeeded := recFB("note", "old seeded note")
	fbSeededHeld := recFB("note", "seeded but held note")
	fbInternal := recFB("stop-refused", "internal stop refusal")

	holdUntil := now.Add(7 * 24 * time.Hour)
	shortUntil := now.Add(2 * time.Hour)
	expiredUntil := now.Add(-time.Minute)
	writeHandoverClaim(t, r.home, takeClaim{ID: fbHeld, Session: "s1", Profile: "personal", At: now, LeaseUntil: holdUntil})
	writeHandoverClaim(t, r.home, takeClaim{ID: fbActive, Session: "s2", Profile: "personal", At: now, LeaseUntil: shortUntil})
	writeHandoverClaim(t, r.home, takeClaim{ID: fbExpired, Session: "s1", Profile: "personal", At: now.Add(-3 * time.Hour), LeaseUntil: expiredUntil})
	testkit.Write(t, filepath.Join(r.home, "claims", fbCorrupt+".json"), "{not json")
	writeHandoverClaim(t, r.home, takeClaim{ID: fbDone, Session: "s1", Profile: "personal", At: now, LeaseUntil: holdUntil, DoneAt: &doneAt})
	writeHandoverClaim(t, r.home, takeClaim{ID: fbSeededHeld, Session: "s3", Profile: "personal", At: now, LeaseUntil: holdUntil})
	if err := saveWatchState(filepath.Join(r.home, "watch.json"), watchState{
		Seeded: []string{fbSeeded, fbSeededHeld},
		Offers: map[string]map[string]*watchOffer{},
	}); err != nil {
		t.Fatal(err)
	}

	// Run from the worktree as well as passing r.main explicitly.
	for _, arg := range []string{r.main, r.wt} {
		code, out, errOut := runHandoverCmd(arg)
		if code != 0 || errOut != "" {
			t.Fatalf("handover %s: exit %d stderr %q\nstdout:\n%s", arg, code, errOut, out)
		}

		// Check all four section headings appear in order.
		h1 := strings.Index(out, "Unfinished tasks:\n")
		h2 := strings.Index(out, "\nReminders:\n")
		h3 := strings.Index(out, "\nFeedback (held or unclaimed):\n")
		h4 := strings.Index(out, "\nOwner issues (acme/widget):\n")
		if h1 != 0 || h2 <= h1 || h3 <= h2 || h4 <= h3 {
			t.Fatalf("section headings missing or out of order (%d, %d, %d, %d):\n%s", h1, h2, h3, h4, out)
		}

		// Included lines.
		for _, want := range []string{
			"T-open  open  2026-12-10  ",
			"T-reported  reported  2026-12-10  ",
			"T-blocked  blocked  2026-12-10  waiting",
			"T-shipfail  ship-failed  2026-12-10  CI red",
			remDue + "  " + today + "  main  check due item",
			remFuture + "  " + future + "  main  check future item",
			remGlobal + "  " + future + "    global reminder",
			remOther + "  " + today + "  other-repo  other repo reminder",
			fbUnclaimed + "  unclaimed  main  unclaimed bug",
			fbHeld + "  held by s1 until " + holdUntil.Format("2006-01-02") + " (liveness not checked)  main  waiting for owner",
			fbActive + "  held by s2 until " + shortUntil.Format("2006-01-02") + " (liveness not checked)  main  digest finding",
			fbExpired + "  unclaimed (expired " + expiredUntil.Format("2006-01-02") + ")  main  expired claim note",
			fbCorrupt + "  unclaimed (corrupt claim)  main  corrupt claim note",
			fbSeededHeld + "  held by s3 until " + holdUntil.Format("2006-01-02") + " (liveness not checked)  main  seeded but held note",
			"#60  first question",
			"#61  second question",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}

		// Excluded lines.
		for _, unwanted := range []string{
			"T-shipped", "T-closed", "T-nobrief",
			remDone,
			fbDone, fbSeeded, fbInternal, "second line",
		} {
			if strings.Contains(out, unwanted) {
				t.Errorf("unexpected %q in:\n%s", unwanted, out)
			}
		}
	}

	// Strictly read-only: no feedback.seen and no claims/.lock created.
	for _, path := range []string{
		filepath.Join(r.home, "feedback.seen"),
		filepath.Join(r.home, "claims", ".lock"),
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("handover created %s (err=%v)", path, err)
		}
	}
}

func writeHandoverClaim(t *testing.T, home string, c takeClaim) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, "claims"), 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(home, "claims", c.ID+".json"), string(b)+"\n")
}

func TestHandoverEmptyAndReadOnlyDataDir(t *testing.T) {
	r := ownerRig(t, twoIssues)
	testkit.Git(t, r.main, "remote", "remove", "origin")

	// Make HORDE_HOME read-only (no claims dir, no files inside) to prove handover never writes.
	if err := os.Chmod(r.home, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(r.home, 0o700) })

	code, out, errOut := runHandoverCmd(r.main)
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d stderr %q\nstdout:\n%s", code, errOut, out)
	}
	want := "Unfinished tasks:\n(none)\n\n" +
		"Reminders:\n(none)\n\n" +
		"Feedback (held or unclaimed):\n(none)\n\n" +
		"Open owner questions:\n(none)\n\n" +
		"Owner issues:\n(none: no GitHub origin)\n"
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	if r.ghCalls() != 0 {
		t.Errorf("gh called %d times with no GitHub origin", r.ghCalls())
	}
}

func TestHandoverPartialFailuresStillPrintOtherSections(t *testing.T) {
	t.Run("gh_fails", func(t *testing.T) {
		r := ownerRig(t, twoIssues)
		makeTask(t, r.main, "T-open", map[string]string{"brief.md": "b"})
		today := time.Now().Format("2006-01-02")
		remID, err := recordReminder(reminderRow{Due: today, Repo: r.main, Text: "a reminder"})
		if err != nil {
			t.Fatal(err)
		}
		fbID := r.note("a feedback note")
		testkit.Write(t, filepath.Join(r.fake, "gh.fail"), "")

		code, out, errOut := runHandoverCmd(r.main)
		if code != 1 || errOut != "" {
			t.Fatalf("exit %d stderr %q\nstdout:\n%s", code, errOut, out)
		}
		for _, want := range []string{
			"Unfinished tasks:\nT-open  open",
			"Reminders:\n" + remID + "  " + today + "  main  a reminder",
			"Feedback (held or unclaimed):\n" + fbID + "  unclaimed  main  a feedback note",
			"Owner issues (acme/widget):\nerror: ",
			"gh auth login required",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
		// Error inside Owner issues must be a single line even when GH_HINT is multi-line.
		_, ownerSec, _ := strings.Cut(out, "Owner issues (acme/widget):\n")
		if lines := strings.Split(strings.TrimRight(ownerSec, "\n"), "\n"); len(lines) != 1 {
			t.Errorf("expected single error line, got %d lines:\n%s", len(lines), ownerSec)
		}
	})

	t.Run("gh_bad_json", func(t *testing.T) {
		r := ownerRig(t, "not json")
		t.Setenv("GH_HINT", "")
		makeTask(t, r.main, "T-open", map[string]string{"brief.md": "b"})

		code, out, _ := runHandoverCmd(r.main)
		if code != 1 {
			t.Fatalf("exit %d, want 1\n%s", code, out)
		}
		if !strings.Contains(out, "T-open  open") || !strings.Contains(out, "Owner issues (acme/widget):\nerror: ") || !strings.Contains(out, "unreadable answer") {
			t.Fatalf("got:\n%s", out)
		}
	})

	t.Run("corrupt_watch_state", func(t *testing.T) {
		r := ownerRig(t, twoIssues)
		makeTask(t, r.main, "T-open", map[string]string{"brief.md": "b"})
		today := time.Now().Format("2006-01-02")
		remID, err := recordReminder(reminderRow{Due: today, Repo: r.main, Text: "a reminder"})
		if err != nil {
			t.Fatal(err)
		}
		r.note("should not dump unseeded backlog on corrupt watch state")
		testkit.Write(t, filepath.Join(r.home, "watch.json"), "{corrupt")

		code, out, _ := runHandoverCmd(r.main)
		if code != 1 {
			t.Fatalf("exit %d, want 1\n%s", code, out)
		}
		for _, want := range []string{
			"Unfinished tasks:\nT-open  open",
			"Reminders:\n" + remID,
			"Feedback (held or unclaimed):\nerror: ",
			"watch.json is corrupt",
			"Owner issues (acme/widget):\nacme/widget#60  first question",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
	})

	t.Run("unreadable_tasks_dir", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("chmod 000 does not block root")
		}
		r := ownerRig(t, twoIssues)
		tasksDir := filepath.Join(r.main, ".horde", "tasks")
		if err := os.MkdirAll(tasksDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(tasksDir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(tasksDir, 0o755) })
		fbID := r.note("still shown")

		code, out, _ := runHandoverCmd(r.main)
		if code != 1 {
			t.Fatalf("exit %d, want 1\n%s", code, out)
		}
		for _, want := range []string{
			"Unfinished tasks:\nerror: ",
			"Reminders:\n(none)",
			"Feedback (held or unclaimed):\n" + fbID,
			"Owner issues (acme/widget):\nacme/widget#60  first question",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
	})

	t.Run("unreadable_reminders_file", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("chmod 000 does not block root")
		}
		r := ownerRig(t, twoIssues)
		remPath := filepath.Join(r.home, "reminders.jsonl")
		testkit.Write(t, remPath, "{}\n")
		if err := os.Chmod(remPath, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(remPath, 0o600) })
		fbID := r.note("still shown")

		code, out, _ := runHandoverCmd(r.main)
		if code != 1 {
			t.Fatalf("exit %d, want 1\n%s", code, out)
		}
		for _, want := range []string{
			"Unfinished tasks:\n(none)",
			"Reminders:\nerror: ",
			"Feedback (held or unclaimed):\n" + fbID,
			"Owner issues (acme/widget):\nacme/widget#60  first question",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
	})

	t.Run("unreadable_feedback_file", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("chmod 000 does not block root")
		}
		r := ownerRig(t, twoIssues)
		fbPath := filepath.Join(r.home, "feedback.jsonl")
		testkit.Write(t, fbPath, "{}\n")
		if err := os.Chmod(fbPath, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(fbPath, 0o600) })
		makeTask(t, r.main, "T-open", map[string]string{"brief.md": "b"})

		code, out, _ := runHandoverCmd(r.main)
		if code != 1 {
			t.Fatalf("exit %d, want 1\n%s", code, out)
		}
		for _, want := range []string{
			"Unfinished tasks:\nT-open  open",
			"Reminders:\n(none)",
			"Feedback (held or unclaimed):\nerror: ",
			"Owner issues (acme/widget):\nacme/widget#60  first question",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
	})
}

func TestHandoverOwnerIssuesTruncationNote(t *testing.T) {
	issues := make([]ownerIssue, ownerLimit)
	for i := range issues {
		issues[i] = ownerIssue{Number: i + 1, Title: fmt.Sprintf("issue %d", i+1)}
	}
	b, err := json.Marshal(issues)
	if err != nil {
		t.Fatal(err)
	}
	r := ownerRig(t, string(b))
	code, out, errOut := runHandoverCmd(r.main)
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d stderr %q\n%s", code, errOut, out)
	}
	wantNote := fmt.Sprintf("(truncated at %d issues: gh issue list -R acme/widget --label owner)", ownerLimit)
	if !strings.Contains(out, "#100  issue 100") || !strings.Contains(out, wantNote) {
		t.Fatalf("missing last issue or truncation note in:\n%s", out)
	}
}

func TestHandoverUsageAndNonRepo(t *testing.T) {
	for _, args := range [][]string{{"--bogus"}, {"a", "b"}} {
		code, out, errOut := runHandoverCmd(args...)
		if code != 64 || out != "" || !strings.Contains(errOut, "usage: horde handover [dir]") {
			t.Errorf("%v: exit %d stdout=%q stderr=%q", args, code, out, errOut)
		}
	}
	code, out, errOut := runHandoverCmd(t.TempDir())
	if code != 1 || out != "" || !strings.Contains(errOut, "horde:") {
		t.Errorf("non-repo: exit %d stdout=%q stderr=%q", code, out, errOut)
	}

	// Default dir "." from inside a worktree.
	r := ownerRig(t, twoIssues)
	makeTask(t, r.main, "T-cwd", map[string]string{"brief.md": "b"})
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(r.wt); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	code, out, errOut = runHandoverCmd()
	if code != 0 || errOut != "" || !strings.Contains(out, "T-cwd  open") || !strings.Contains(out, "#60  first question") {
		t.Fatalf("default cwd: exit %d stderr=%q\nstdout:\n%s", code, errOut, out)
	}
}

func TestHandoverSerializesAgainstClaimLock(t *testing.T) {
	check := func(t *testing.T, r *deckRig, id string) {
		t.Helper()
		unlock, err := lockClaims(r.home)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct {
			code int
			out  string
			err  string
		}, 1)
		go func() {
			code, out, errOut := runHandoverCmd(r.main)
			done <- struct {
				code int
				out  string
				err  string
			}{code, out, errOut}
		}()

		select {
		case res := <-done:
			unlock()
			t.Fatalf("handover returned while lockClaims was held: exit %d out=%q err=%q", res.code, res.out, res.err)
		case <-time.After(100 * time.Millisecond):
		}

		now := time.Now()
		writeHandoverClaim(t, r.home, takeClaim{ID: id, Session: "s1", Profile: "personal", At: now, LeaseUntil: now.Add(time.Hour), DoneAt: &now})
		unlock()

		res := <-done
		if res.code != 0 || res.err != "" {
			t.Fatalf("exit %d err=%q\n%s", res.code, res.err, res.out)
		}
		if strings.Contains(res.out, id) {
			t.Fatalf("handover saw pre-unlock state instead of completed --done claim %s:\n%s", id, res.out)
		}
	}

	t.Run("reminders", func(t *testing.T) {
		r := ownerRig(t, "[]")
		today := time.Now().Format("2006-01-02")
		remID, err := recordReminder(reminderRow{Due: today, Repo: r.main, Text: "closing reminder"})
		if err != nil {
			t.Fatal(err)
		}
		check(t, r, remID)
	})

	// No reminders at all, so handoverReminders never acquires the lock; proves handoverFeedback locks on its own.
	t.Run("feedback", func(t *testing.T) {
		r := ownerRig(t, "[]")
		fbID := r.note("closing feedback")
		check(t, r, fbID)
	})
}
