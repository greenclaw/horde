package digest

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/feedback"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

func (e digestEnv) repo(side string) string {
	if side == "work" {
		return filepath.Join(e.home, "work", "acme")
	}
	return filepath.Join(e.home, "projects", "app")
}

func (e digestEnv) register(t *testing.T, sides ...string) {
	t.Helper()
	for _, s := range sides {
		appendFile(t, filepath.Join(e.data, "repos"), e.repo(s)+"\n")
	}
}

func (e digestEnv) feedback(t *testing.T, ts, kind, repo, text string) {
	t.Helper()
	appendFile(t, filepath.Join(e.data, "feedback.jsonl"), testkit.JsonLine(t, feedback.FeedbackRow{TS: ts, Kind: kind, Repo: repo, Text: text}))
}

// report writes a task report and the stop check that dates it. The files themselves are written now: their
// modification times must not matter.
func (e digestEnv) report(t *testing.T, side, task, checkedAt string, body any) string {
	t.Helper()
	dir := filepath.Join(e.repo(side), ".horde", "tasks", task)
	appendFile(t, filepath.Join(dir, "report.json"), testkit.JsonLine(t, body))
	appendFile(t, filepath.Join(dir, "stop-check.json"), testkit.JsonLine(t, report.StopCheck{OK: true, CheckedAt: checkedAt}))
	return filepath.Join(dir, "report.json")
}

func (e digestEnv) ledger(t *testing.T, side, session, ts string, ok bool, id, cmd string) {
	t.Helper()
	at, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		t.Fatal(err)
	}
	// written raw, not through report.AppendLedger, so a twin row of one call can exist as in old ledgers
	appendFile(t, filepath.Join(e.repo(side), ".horde", "ledger", session+".jsonl"), testkit.JsonLine(t, report.Entry{TS: at, OK: ok, ID: id, Cmd: cmd}))
}

func TestDigestLedgerRepeats(t *testing.T) {
	e := newDigestEnv(t)
	e.register(t, "personal")
	ts := "2026-11-15T10:00:00+03:00"
	// session S1: a run of 2, a success, a lone failure, then a run of 3
	for i, ok := range []bool{false, false, true, false, true, false, false, false} {
		e.ledger(t, "personal", "S1", ts, ok, "a"+string(rune('0'+i)), "go test ./...")
	}
	e.ledger(t, "personal", "S2", ts, false, "b1", "go test ./...")
	e.ledger(t, "personal", "S2", ts, false, "b2", "go test ./...")
	// the same call twice is one row; different commands do not make a run
	e.ledger(t, "personal", "S3", ts, false, "t1", "twin")
	e.ledger(t, "personal", "S3", ts, false, "t1", "twin")
	e.ledger(t, "personal", "S3", ts, false, "x1", "other")
	e.ledger(t, "personal", "S3", ts, false, "y1", "twin")
	// a twin's success row does not hide the failure
	e.ledger(t, "personal", "S4", ts, false, "m1", "make")
	e.ledger(t, "personal", "S4", ts, true, "m1", "make")
	e.ledger(t, "personal", "S4", ts, false, "m2", "make")
	// outside the window, and half inside it
	e.ledger(t, "personal", "S5", "2026-11-01T10:00:00Z", false, "o1", "old")
	e.ledger(t, "personal", "S5", "2026-11-01T10:00:00Z", false, "o2", "old")
	e.ledger(t, "personal", "S5", ts, false, "o3", "old")
	// an odd field does not drop the row; a broken line and a broken time are counted
	s6 := filepath.Join(e.repo("personal"), ".horde", "ledger", "S6.jsonl")
	odd := `{"ts":"2026-11-15T10:00:00Z","ok":false,"exit":"one","cmd":"odd","agent":5}` + "\n"
	appendFile(t, s6, odd+odd+"{half\n"+`{"ts":"x","cmd":"odd"}`+"\n")

	d := digestJSON(t, "personal")
	if len(d.LedgerRepeats) != 3 || d.Totals["ledger_repeats"] != 5 {
		t.Fatalf("totals %v repeats %+v", d.Totals, d.LedgerRepeats)
	}
	first, second := d.LedgerRepeats[0], d.LedgerRepeats[1]
	if want := []string{"skipped in ledgers: 1 rows that are not a JSON object, 1 events without a parseable timestamp"}; !reflect.DeepEqual(d.Notes, want) {
		t.Errorf("notes %q", d.Notes)
	}
	if first.Command != "go test ./..." || first.Runs != 3 || !reflect.DeepEqual(first.Sessions, []string{"S1", "S2"}) {
		t.Errorf("first %+v", first)
	}
	if second.Command != "make" || d.LedgerRepeats[2].Command != "odd" || second.Runs != 1 || !reflect.DeepEqual(second.Sessions, []string{"S4"}) {
		t.Errorf("second %+v", second)
	}
	out, _, _ := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	if want := "## Ledger repeats (5)\ngo test ./...\n  runs 3, sessions S1, S2\n"; !strings.Contains(out, want) {
		t.Errorf("missing %q in:\n%s", want, out)
	}
}

func TestDigestFeedbackByKind(t *testing.T) {
	e := newDigestEnv(t)
	app := e.repo("personal")
	long := "n5\n" + strings.Repeat("y", 300)
	// out of file order: "last" is by time
	e.feedback(t, "2026-11-15T10:00:05+03:00", "note", app, long)
	for _, n := range []string{"1", "2", "3", "4"} {
		e.feedback(t, "2026-11-15T10:00:0"+n+"+03:00", "note", app, "n"+n)
	}
	e.feedback(t, "2026-11-15T10:00:00Z", "launch-refused", "", "no repo is personal")
	e.feedback(t, "2026-11-15T10:00:00Z", "stop-refused", e.repo("work"), "SECRET")
	e.feedback(t, "2026-11-01T10:00:00Z", "note", app, "too old")
	e.feedback(t, winUntil, "note", app, "too new")
	e.feedback(t, "soon", "note", app, "no time")
	appendFile(t, filepath.Join(e.data, "feedback.jsonl"), "{half\n\n")
	// an odd field does not drop the row
	appendFile(t, filepath.Join(e.data, "feedback.jsonl"), `{"ts":"2026-11-15T10:00:00Z","kind":"odd","repo":"","session":7,"text":"kept"}`+"\n")

	d := digestJSON(t, "personal")
	if len(d.Feedback) != 3 || d.Totals["feedback"] != 7 {
		t.Fatalf("totals %v feedback %+v", d.Totals, d.Feedback)
	}
	note := d.Feedback[0]
	if note.Kind != "note" || note.Total != 5 || len(note.Latest) != 3 {
		t.Fatalf("note %+v", note)
	}
	if got := []string{note.Latest[0].Text, note.Latest[1].Text, note.Latest[2].Text}; !reflect.DeepEqual(got, []string{"n3", "n4", "n5⏎" + strings.Repeat("y", 197)}) {
		t.Errorf("latest %q", got)
	}
	if d.Feedback[1].Kind != "launch-refused" || d.Feedback[2].Latest[0].Text != "kept" {
		t.Errorf("other kinds %+v", d.Feedback[1:])
	}
	want := []string{"skipped in feedback: 1 rows that are not a JSON object, 1 events without a parseable timestamp"}
	if !reflect.DeepEqual(d.Notes, want) {
		t.Errorf("notes %q", d.Notes)
	}
	w := digestJSON(t, "work")
	if len(w.Feedback) != 1 || w.Feedback[0].Latest[0].Text != "SECRET" {
		t.Errorf("work feedback %+v", w.Feedback)
	}
}

func TestDigestReportLessons(t *testing.T) {
	e := newDigestEnv(t)
	e.register(t, "personal")
	e.report(t, "personal", "T-1", "2026-11-15T10:00:00Z", obj{"lessons": []any{"learned\nthis", 7, ""}, "deviations": []any{"went another way"},
		"residual_risk": []any{"may break"}, "decisions_made": []any{"not listed"}})
	old := e.report(t, "personal", "T-2", "2026-11-01T10:00:00Z", obj{"lessons": []any{"too old"}})
	inside, _ := time.Parse(time.RFC3339, "2026-11-15T10:00:00Z")
	if err := os.Chtimes(old, inside, inside); err != nil { // a touched or copied report does not come back
		t.Fatal(err)
	}
	bad := filepath.Join(e.repo("personal"), ".horde", "tasks", "T-3", "report.json")
	appendFile(t, bad, "{half")
	appendFile(t, filepath.Join(filepath.Dir(bad), "stop-check.json"), `{"checked_at":"2026-11-15T10:00:00.5+03:00","ok":"odd"}`)
	tasks := filepath.Join(e.repo("personal"), ".horde", "tasks")
	// no stop check: skipped
	appendFile(t, filepath.Join(tasks, "T-4", "report.json"), `{"lessons":["never checked"]}`)
	// a symlinked report.json or stop-check.json is not followed
	elsewhere := e.report(t, "work", "T-9", "2026-11-15T10:00:00Z", obj{"lessons": []any{"SECRET"}})
	appendFile(t, filepath.Join(tasks, "T-5", "stop-check.json"), `{"checked_at":"2026-11-15T10:00:00Z"}`)
	appendFile(t, filepath.Join(tasks, "T-6", "report.json"), `{"lessons":["linked check"]}`)
	for link, target := range map[string]string{
		filepath.Join(tasks, "T-5", "report.json"):     elsewhere,
		filepath.Join(tasks, "T-6", "stop-check.json"): filepath.Join(filepath.Dir(elsewhere), "stop-check.json"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	// an unreadable check time is counted
	appendFile(t, filepath.Join(tasks, "T-7", "stop-check.json"), `{"checked_at":"yesterday"}`)
	appendFile(t, filepath.Join(tasks, "T-8", "stop-check.json"), `{half`)

	out, errs, code := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	want := "## Report lessons (3)\napp/T-1 lessons: learned this\napp/T-1 deviations: went another way\napp/T-1 residual_risk: may break\n"
	if code != 0 || !strings.Contains(out, want) {
		t.Errorf("exit %d, out:\n%s", code, out)
	}
	for _, absent := range []string{"too old", "not listed", "never checked", "linked check", "SECRET"} {
		if strings.Contains(out, absent) {
			t.Errorf("%q must not be listed:\n%s", absent, out)
		}
	}
	for _, note := range []string{"T-5/report.json: not a regular file", "T-6/stop-check.json: not a regular file",
		"skipped in reports: 1 rows that are not a JSON object, 1 events without a parseable timestamp"} {
		if !strings.Contains(out, note) {
			t.Errorf("missing note %q:\n%s", note, out)
		}
	}
	if !strings.Contains(errs, bad) {
		t.Errorf("an unreadable report must be named on stderr, got %q", errs)
	}
}

func TestDigestPremise(t *testing.T) {
	e := newDigestEnv(t)
	def := filepath.Join(e.home, ".local", "share", "claude-managed-settings", "premise-check.json")
	args := []string{"--side", "personal", "--since", winSince, "--until", winUntil}
	if out, errs, code := digestRun(t, args...); code != 0 || errs != "" || strings.Contains(out, "Premise") {
		t.Errorf("missing file: %d %q %q", code, out, errs)
	}
	state := `{"claude_version":"2.1.332","at":"2026-11-26T13:20:26+0300","results":[
		{"rule":"glob","holds":true,"output":"ok"},{"rule":"equals","holds":false,"output":"====\n"}]}`
	appendFile(t, def, state)
	out, errs, code := digestRun(t, args...)
	const checked = " (claude 2.1.332, checked 2026-11-26T13:20:26+0300); output: "
	want := "## Premise check (obsolete 1, holds 1)\nOBSOLETE equals" + checked + "====\nHOLDS glob" + checked + "ok\n"
	if code != 0 || errs != "" || !strings.Contains(out, want) || !strings.Contains(out, "totals: premise 1 obsolete of 2,") {
		t.Errorf("obsolete: %d %q\n%s", code, errs, out)
	}
	// rules that all hold are not a signal on their own, and are listed next to other signals
	testkit.Write(t, def, `{"results":[{"rule":"glob","holds":true}]}`)
	if out, _, _ := digestRun(t, args...); out != "no new signals for personal since "+winSince+"\n" {
		t.Errorf("all rules hold: %q", out)
	}
	e.feedback(t, "2026-11-15T10:00:00Z", "note", "", "something")
	if out, _, _ := digestRun(t, args...); !strings.Contains(out, "## Premise check (obsolete 0, holds 1)\nHOLDS glob") {
		t.Errorf("held rules are listed: %q", out)
	}
	if d := digestJSON(t, "personal"); len(d.Premise) != 1 || !d.Premise[0].Holds || d.Totals["premise"] != 0 {
		t.Errorf("json: %+v %v", d.Premise, d.Totals)
	}
	other := filepath.Join(e.home, "old.json")
	appendFile(t, other, `{"results":[{"rule":"old-rule","holds":false}]}`)
	if d := digestJSON(t, "personal", "--premise-state", other); len(d.Premise) != 1 || d.Premise[0].Rule != "old-rule" || d.Totals["premise"] != 1 {
		t.Errorf("override: %+v %v", d.Premise, d.Totals)
	}
	if _, errs, code := digestRun(t, append(args, "--premise-state", other+".nope")...); code != 0 || !strings.Contains(errs, "old.json.nope") {
		t.Errorf("a missing override is mentioned: %d %q", code, errs)
	}
	for _, bad := range []string{`{"results":{"rule":"x"}}`, `{}`, `{"results":[{"rule":"x"}]}`, `{"results":[{"holds":false}]}`, `{"results":[{"rule":"x","holds":"no"}]}`, `[`} {
		path := filepath.Join(t.TempDir(), "p.json")
		appendFile(t, path, bad)
		if _, errs, code := digestRun(t, append(args, "--premise-state", path)...); code != 1 || !strings.Contains(errs, path) {
			t.Errorf("%s: exit %d, stderr %q", bad, code, errs)
		}
	}
}

func TestDigestSeen(t *testing.T) {
	e := newDigestEnv(t)
	now := time.Now()
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
	e.transcript(t, "personal", "s1.jsonl",
		refusal(at(-13*24*time.Hour), "recent", cdText),
		refusal(at(-15*24*time.Hour), "older", cdText))
	seen := filepath.Join(e.data, "digest-personal.seen")

	out, errs, code := digestRun(t, "--side", "personal")
	if code != 0 || !strings.Contains(out, "refusals 1,") {
		t.Fatalf("first run covers 14 days: %d %q %s", code, errs, out)
	}
	mark, err := time.Parse(time.RFC3339, strings.TrimSpace(testkit.Read(t, seen)))
	if err != nil || mark.Before(now) || mark.After(time.Now()) {
		t.Fatalf("seen holds the end of the run: %v %v", mark, err)
	}
	out, _, _ = digestRun(t, "--side", "personal")
	if want := "no new signals for personal since " + mark.Format(time.RFC3339) + "\n"; out != want {
		t.Errorf("second run %q, want %q", out, want)
	}
	e.transcript(t, "personal", "s1.jsonl", refusal(time.Now().Format(time.RFC3339Nano), "new", cdText))
	if out, _, _ = digestRun(t, "--side", "personal"); !strings.Contains(out, "refusals 1,") {
		t.Errorf("a new refusal shows up: %s", out)
	}

	before := testkit.Read(t, seen)
	for _, args := range [][]string{{"--since", winSince}, {"--until", at(time.Hour)}, {"--all"}, {"--since", winSince, "--until", winUntil}} {
		if _, errs, code := digestRun(t, append([]string{"--side", "personal"}, args...)...); code != 0 {
			t.Errorf("%v: %d %s", args, code, errs)
		}
		if testkit.Read(t, seen) != before {
			t.Errorf("%v moved the seen mark", args)
		}
	}
	if out, _, _ = digestRun(t, "--side", "personal", "--all"); !strings.Contains(out, "refusals 3,") {
		t.Errorf("--all covers everything: %s", out)
	}
	if _, err := os.Stat(filepath.Join(e.data, "digest-work.seen")); err == nil {
		t.Error("the other side has its own mark")
	}

	testkit.Write(t, seen, "garbage\n")
	if out, errs, code := digestRun(t, "--side", "personal"); code != 1 || out != "" || !strings.Contains(errs, seen) {
		t.Errorf("a broken mark is an error: %d %q %q", code, out, errs)
	}
	future := time.Now().Add(time.Hour).Format(time.RFC3339) + "\n"
	testkit.Write(t, seen, future)
	for _, args := range [][]string{nil, {"--until", time.Now().Add(2 * time.Hour).Format(time.RFC3339)}} {
		out, errs, code := digestRun(t, append([]string{"--side", "personal"}, args...)...)
		if code != 1 || out != "" || !strings.Contains(errs, seen) || !strings.Contains(errs, "future") || !strings.Contains(errs, "remove the file") {
			t.Errorf("%v: a mark in the future is an error that says what to do: %d %q %q", args, code, out, errs)
		}
	}
	if testkit.Read(t, seen) != future {
		t.Error("the mark was overwritten")
	}
}

// The first run creates the data directory.
func TestDigestSeenCreatesDataDir(t *testing.T) {
	e := newDigestEnv(t)
	dir := filepath.Join(e.data, "not", "yet")
	t.Setenv("HORDE_HOME", dir)
	if _, errs, code := digestRun(t, "--side", "work"); code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "digest-work.seen")); err != nil {
		t.Error(err)
	}
}

// A source that cannot be read must not be marked as shown.
func TestDigestUnreadableSourceKeepsTheMark(t *testing.T) {
	e := newDigestEnv(t)
	e.register(t, "personal")
	ts := time.Now().Add(-time.Hour).Format(time.RFC3339)
	e.transcript(t, "personal", "ok.jsonl", refusal(ts, "A", cdText))
	e.transcript(t, "personal", "locked.jsonl", refusal(ts, "B", cdText))
	e.ledger(t, "personal", "S1", ts, false, "1", "x")
	for _, p := range []string{filepath.Join(e.projectDir("personal"), "locked.jsonl"), filepath.Join(e.repo("personal"), ".horde", "ledger", "S1.jsonl")} {
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
	}
	out, errs, code := digestRun(t, "--side", "personal")
	if code != 1 || !strings.Contains(out, "refusals 1,") || !strings.Contains(errs, "locked.jsonl") || !strings.Contains(errs, "S1.jsonl") {
		t.Errorf("exit %d, stderr %q\n%s", code, errs, out)
	}
	if _, err := os.Stat(filepath.Join(e.data, "digest-personal.seen")); err == nil {
		t.Error("the mark moved although a source was not read")
	}
}

func TestDigestIsReadOnly(t *testing.T) {
	e := newDigestEnv(t)
	e.both(t)
	snapshot := func() map[string]string {
		m := map[string]string{}
		for _, root := range []string{e.home, e.data} {
			err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					m[p] = report.FileSum(p)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		return m
	}
	before := snapshot()
	if _, errs, code := digestRun(t, "--side", "personal"); code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	after := snapshot()
	delete(after, filepath.Join(e.data, "digest-personal.seen"))
	if !reflect.DeepEqual(before, after) {
		t.Errorf("files changed:\n%v\n%v", before, after)
	}
}
