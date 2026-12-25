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
}
