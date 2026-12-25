package watch

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// TestWatchTypedComposerBlockedRetriesAndEmptyKeyGivesTwoLetters verifies that:
// 1. A letter rung the typed way whose send agent-deck later calls failed (composer_blocked) is retried by horde watch on the same letter.
// 2. Once taken, two sends of the same text without a key give two distinct letters.
func TestWatchTypedComposerBlockedRetriesAndEmptyKeyGivesTwoLetters(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{id: "lead-1", profile: "personal", path: r.main, status: "waiting"})
	r.note("fix bug")

	// Tick 1: watch sends a letter rung the typed way.
	out1 := r.tick()
	if r.sends() != 1 {
		t.Fatalf("tick 1 sends = %d, want 1\n%s", r.sends(), out1)
	}
	if got := testkit.ReadMailCount(t, r.home, "lead-1"); got != 1 {
		t.Fatalf("tick 1 mail count = %d, want 1", got)
	}

	// Agent-deck later reports composer_blocked for the typed ring.
	r.status("lead-1", `{"state":"failed","reason":"composer_blocked: user draft"}`)

	// Tick 2: mail.Status records failed on the last rung, and watch retries by ringing the SAME letter again.
	out2 := r.tick()
	if r.sends() != 2 {
		t.Fatalf("tick 2 sends = %d, want 2 (retry after composer_blocked)\n%s", r.sends(), out2)
	}
	if got := testkit.ReadMailCount(t, r.home, "lead-1"); got != 1 {
		t.Fatalf("tick 2 mail count = %d, want 1 (retry reuses the untaken letter)", got)
	}

	// Direct check: while untaken, same text with empty key reuses the letter; once taken, it creates a new letter.
	target := deck.DeckSession{ID: "lead-1", Profile: "personal", Tool: "kimi"}
	id1, err := mail.Send(target, "same pause words", "")
	if err != nil {
		t.Fatal(err)
	}
	idSame, err := mail.Send(target, "same pause words", "")
	if err != nil {
		t.Fatal(err)
	}
	if id1 != idSame {
		t.Fatalf("expected untaken same-text send to reuse letter, got %q and %q", id1, idSame)
	}
	p := filepath.Join(r.home, "mail", "lead-1", id1+".json")
	raw := testkit.Read(t, p)
	testkit.Write(t, p, `{"taken":"`+time.Now().UTC().Format(time.RFC3339)+`",`+raw[1:])
	id2, err := mail.Send(target, "same pause words", "")
	if err != nil {
		t.Fatal(err)
	}
	if id1 == id2 {
		t.Fatalf("expected two distinct letter ids after first was taken, both %q", id1)
	}
}

func TestOpenWorkResolvesMailboxTakenTime(t *testing.T) {
	t.Setenv("HORDE_HOME", testkit.FbHome(t))
	taskDir := t.TempDir()
	base := time.Now().UTC().Truncate(time.Second)
	sentAt := base.Add(-10 * time.Minute)
	claimAt := base.Add(-5 * time.Minute)
	takenAt := base.Add(-2 * time.Minute)

	target := deck.DeckSession{ID: "exec-1", Profile: "personal", Tool: "claude"}
	l, err := mail.Store(target, "fix round 1", "", mail.SendOptions{Sender: "gate"})
	if err != nil {
		t.Fatal(err)
	}
	// Mark the letter taken AFTER the claim time while sends.jsonl still holds the earlier send time.
	l.Taken = takenAt.Format(time.RFC3339)
	p := filepath.Join(os.Getenv("HORDE_HOME"), "mail", "exec-1", l.ID+".json")
	raw := testkit.Read(t, p)
	raw = `{"taken":"` + l.Taken + `",` + raw[1:]
	testkit.Write(t, p, raw)

	if err := executor.AppendSendRow(taskDir, executor.SendRow{
		At:     sentAt.Format(time.RFC3339),
		Kind:   "message",
		SendID: l.ID,
		Result: "submitted",
	}); err != nil {
		t.Fatal(err)
	}
	sc := report.StopCheck{OK: true, CheckedAt: claimAt.Format(time.RFC3339Nano)}
	open, err := openWork(taskDir, sc, true, filepath.Join(taskDir, "stop-check.json"), func(string, ...any) {}, "T1")
	if err != nil || !open {
		t.Fatalf("openWork = (%v, %v), want (true, nil) because mailbox letter was taken after claim", open, err)
	}
}

func TestOpenWorkUntakenMailboxMessage(t *testing.T) {
	t.Setenv("HORDE_HOME", testkit.FbHome(t))
	taskDir := t.TempDir()
	base := time.Now().UTC().Truncate(time.Second)
	sentAt := base.Add(-10 * time.Minute)
	claimAt := base.Add(-2 * time.Minute)

	target := deck.DeckSession{ID: "exec-1", Profile: "personal", Tool: "claude"}
	l, err := mail.Store(target, "unread fix round", "", mail.SendOptions{Sender: "gate"})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.AppendSendRow(taskDir, executor.SendRow{
		At:     sentAt.Format(time.RFC3339),
		Kind:   "message",
		SendID: l.ID,
		Result: "submitted",
	}); err != nil {
		t.Fatal(err)
	}
	sc := report.StopCheck{OK: true, CheckedAt: claimAt.Format(time.RFC3339Nano)}
	open, err := openWork(taskDir, sc, true, filepath.Join(taskDir, "stop-check.json"), func(string, ...any) {}, "T1")
	if err != nil || !open {
		t.Fatalf("openWork = (%v, %v), want (true, nil) for untaken mailbox letter sent before claim", open, err)
	}
}

func TestWatchRetryChangedEventSetReusesOriginalLetter(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{id: "lead-1", profile: "personal", path: r.main, status: "waiting"})
	evA := r.note("event A")
	r.status("lead-1", `{"state":"failed","reason":"composer_blocked: draft"}`)
	r.tick()
	if got := testkit.ReadMailCount(t, r.home, "lead-1"); got != 1 {
		t.Fatalf("tick 1 mail count = %d, want 1", got)
	}
	// Event B becomes due before tick 2 retries event A.
	evB := r.note("event B")
	_ = evA
	_ = evB
	r.tick()
	// Event A must reuse letter 1 (via mail.Ring) and event B gets letter 2 (no duplicate A+B letter).
	if got := testkit.ReadMailCount(t, r.home, "lead-1"); got != 2 {
		t.Fatalf("tick 2 mail count = %d, want 2 (A reused letter 1, B got letter 2)", got)
	}
	if r.sends() != 3 {
		t.Fatalf("total sends = %d, want 3 (1 on tick 1 + 2 on tick 2: retry A by id, send B alone)", r.sends())
	}
	// Confirm letter 2 holds event B and NOT event A.
	entries, err := os.ReadDir(filepath.Join(r.home, "mail", "lead-1"))
	if err != nil {
		t.Fatal(err)
	}
	var sawOnlyB bool
	for _, e := range entries {
		raw := testkit.Read(t, filepath.Join(r.home, "mail", "lead-1", e.Name()))
		if containsAll(raw, evB) && !containsAll(raw, evA) {
			sawOnlyB = true
		}
	}
	if !sawOnlyB {
		t.Fatalf("expected a letter holding only %s (not %s)", evB, evA)
	}
}

func containsAll(s, sub string) bool {
	return len(sub) > 0 && (len(s) >= len(sub) && indexString(s, sub) >= 0)
}

func indexString(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestWatchDefiniteFailureReadBeforeNextTickMarksLanded(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{id: "lead-1", profile: "personal", path: r.main, status: "waiting"})
	ev := r.note("retry-me")
	// Store an untaken letter and simulate a definite failure whose Sends entry was already dropped,
	// leaving only offer.MailID + Retry=true on the next tick.
	l, err := mail.Store(deck.DeckSession{ID: "lead-1", Profile: "personal", Tool: "claude"}, "retry-me", "", mail.SendOptions{Sender: "horde watch"})
	if err != nil {
		t.Fatal(err)
	}
	s := watchState{
		SeededRepos: []string{r.main},
		Offers: map[string]map[string]*watchOffer{
			ev: {"lead-1": {Failed: 1, Retry: true, MailID: l.ID}},
		},
	}
	saveTestState(t, r, s)
	// Lead reads the letter via the stop hook before the next tick runs.
	p := filepath.Join(r.home, "mail", "lead-1", l.ID+".json")
	raw := testkit.Read(t, p)
	testkit.Write(t, p, `{"taken":"`+time.Now().UTC().Format(time.RFC3339)+`",`+raw[1:])
	r.tick()
	if got := r.sends(); got != 0 {
		t.Fatalf("expected 0 sends after read letter, got %d", got)
	}
	if o := r.to(ev, "lead-1"); !o.Proven || o.Retry || o.MailID != "" {
		t.Fatalf("expected offer marked landed with cleared MailID, got %+v", o)
	}
}

func TestWatchResumeUncertainIsNotRecordedAsFailed(t *testing.T) {
	r, dir := resumeRig(t, "waiting", overloadEntry)
	// Make agent-deck session send time out (deadline exceeded -> uncertain ring state on letter).
	bin := filepath.Join(r.bin, "agent-deck.real")
	script := testkit.Read(t, bin)
	old := `"session send") `
	if !containsAll(script, old) {
		t.Fatalf("fake agent-deck.real missing %q:\n%s", old, script)
	}
	testkit.Executable(t, bin, replaceFirst(script, old, old+`cat >/dev/null; echo "context deadline exceeded" >&2; exit 1; `))
	r.tick() // first seen
	out := r.tick()
	if containsAll(out, "was not resumed") || !containsAll(out, "waits in the mailbox (uncertain ring") {
		t.Fatalf("expected uncertain resume warning (not failed notice):\n%s", out)
	}
	raw := testkit.Read(t, filepath.Join(dir, "sends.jsonl"))
	if !containsAll(raw, `"result":"uncertain:`) {
		t.Fatalf("sends.jsonl = %s, want uncertain result", raw)
	}
}

func replaceFirst(s, old, new string) string {
	idx := indexString(s, old)
	if idx < 0 {
		return s
	}
	return s[:idx] + new + s[idx+len(old):]
}
