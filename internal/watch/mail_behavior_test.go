package watch

import (
	"os"
	"path/filepath"
	"strings"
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
		if strings.Contains(raw, evB) && !strings.Contains(raw, evA) {
			sawOnlyB = true
		}
	}
	if !sawOnlyB {
		t.Fatalf("expected a letter holding only %s (not %s)", evB, evA)
	}
}

func TestWatchDefiniteFailureReadBeforeNextTickMarksLanded(t *testing.T) {
	for name, offered := range map[string]time.Time{
		"zero offered":    {},
		"old offered >2h": time.Now().Add(-3 * time.Hour),
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeckRig(t)
			r.sessions(fakeSession{id: "lead-1", profile: "personal", path: r.main, status: "waiting"})
			ev := r.note("retry-me")
			l, err := mail.Store(deck.DeckSession{ID: "lead-1", Profile: "personal", Tool: "claude"}, "retry-me", "", mail.SendOptions{Sender: "horde watch"})
			if err != nil {
				t.Fatal(err)
			}
			s := watchState{
				SeededRepos: []string{r.main},
				Offers: map[string]map[string]*watchOffer{
					ev: {"lead-1": {Offered: offered, Failed: 1, Retry: true, MailID: l.ID}},
				},
			}
			saveTestState(t, r, s)
			p := filepath.Join(r.home, "mail", "lead-1", l.ID+".json")
			raw := testkit.Read(t, p)
			testkit.Write(t, p, `{"taken":"`+time.Now().UTC().Format(time.RFC3339)+`",`+raw[1:])
			r.tick()
			if got := r.sends(); got != 0 {
				t.Fatalf("expected 0 sends after read letter, got %d", got)
			}
			o := r.to(ev, "lead-1")
			if !o.Proven || o.Retry || o.MailID != "" || time.Since(o.Offered) > time.Minute {
				t.Fatalf("expected offer marked landed with fresh Offered and cleared MailID, got %+v", o)
			}
			// A second tick 5 minutes later must NOT re-send the already-landed event.
			r.tick()
			if got := r.sends(); got != 0 {
				t.Fatalf("tick 2 re-sent landed event: %d sends", got)
			}
		})
	}
}

func TestWatchMissingAndCorruptMailID(t *testing.T) {
	t.Run("missing letter treated as landed", func(t *testing.T) {
		r := newDeckRig(t)
		r.sessions(fakeSession{id: "lead-1", profile: "personal", path: r.main, status: "waiting"})
		ev := r.note("pruned")
		if err := os.MkdirAll(filepath.Join(r.home, "mail"), 0o700); err != nil {
			t.Fatal(err)
		}
		saveTestState(t, r, watchState{
			SeededRepos: []string{r.main},
			Offers: map[string]map[string]*watchOffer{
				ev: {"lead-1": {Failed: 1, Retry: true, MailID: "hm-deadbeef0001"}},
			},
		})
		r.tick()
		if got := r.sends(); got != 0 {
			t.Fatalf("expected 0 sends for missing (pruned) letter, got %d", got)
		}
		if o := r.to(ev, "lead-1"); !o.Proven || o.MailID != "" || o.Retry {
			t.Fatalf("expected landed with cleared MailID, got %+v", o)
		}
	})

	t.Run("corrupt letter sends fresh notice", func(t *testing.T) {
		r := newDeckRig(t)
		r.sessions(fakeSession{id: "lead-1", profile: "personal", path: r.main, status: "waiting"})
		ev := r.note("corrupt")
		corrupt := filepath.Join(r.home, "mail", "lead-1", "hm-deadbeef0002.json")
		if err := os.MkdirAll(filepath.Dir(corrupt), 0o700); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, corrupt, "{broken")
		saveTestState(t, r, watchState{
			SeededRepos: []string{r.main},
			Offers: map[string]map[string]*watchOffer{
				ev: {"lead-1": {Failed: 1, Retry: true, MailID: "hm-deadbeef0002"}},
			},
		})
		out := r.tick()
		if !strings.Contains(out, "status unreadable") || r.sends() != 1 {
			t.Fatalf("expected warn + 1 fresh send for corrupt letter, sends=%d:\n%s", r.sends(), out)
		}
	})
}

func TestWatchResumeFailedRingSaysLetterWaits(t *testing.T) {
	r, _ := resumeRig(t, "waiting", overloadEntry)
	testkit.Write(t, filepath.Join(r.fake, "fail.exec-cc"), "")
	r.tick() // first seen
	out := r.tick()
	if !strings.Contains(out, "last ring failed") || !strings.Contains(out, "waits in the mailbox") {
		t.Fatalf("expected resume failure to say letter waits with last ring failed:\n%s", out)
	}
}

func TestWatchResumeUncertainIsNotRecordedAsFailed(t *testing.T) {
	r, dir := resumeRig(t, "waiting", overloadEntry)
	// Make agent-deck session send time out (deadline exceeded -> uncertain ring state on letter).
	bin := filepath.Join(r.bin, "agent-deck.real")
	script := testkit.Read(t, bin)
	old := `"session send") `
	if !strings.Contains(script, old) {
		t.Fatalf("fake agent-deck.real missing %q:\n%s", old, script)
	}
	testkit.Executable(t, bin, strings.Replace(script, old, old+`cat >/dev/null; echo "context deadline exceeded" >&2; exit 1; `, 1))
	r.tick() // first seen
	out := r.tick()
	if strings.Contains(out, "was not resumed") || !strings.Contains(out, "waits in the mailbox (uncertain ring") {
		t.Fatalf("expected uncertain resume warning (not failed notice):\n%s", out)
	}
	raw := testkit.Read(t, filepath.Join(dir, "sends.jsonl"))
	if !strings.Contains(raw, `"result":"uncertain:`) {
		t.Fatalf("sends.jsonl = %s, want uncertain result", raw)
	}
}

func TestWatchOfferAllKeepsMailIDOnFailedSendStatus(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{id: "lead-1", profile: "personal", path: r.main, status: "waiting"})
	// Fake agent-deck send-status fails with unknown error.
	bin := filepath.Join(r.bin, "agent-deck")
	script := testkit.Read(t, bin)
	old := `"session send-status") `
	if !strings.Contains(script, old) {
		t.Fatalf("fake agent-deck missing %q:\n%s", old, script)
	}
	testkit.Executable(t, bin, strings.Replace(script, old, old+`echo "unknown send_id" >&2; exit 1; `, 1))

	evA := r.note("event A aged")
	evB := r.note("event B aged")
	oldTime := time.Now().Add(-3 * time.Hour)
	target := deck.DeckSession{ID: "lead-1", Profile: "personal", Tool: "kimi"}
	lA, err := mail.Store(target, evA, "", mail.SendOptions{Sender: "horde watch"})
	if err != nil {
		t.Fatal(err)
	}
	pA := filepath.Join(r.home, "mail", "lead-1", lA.ID+".json")
	rawA := testkit.Read(t, pA)
	rungJSON := `"rung":[{"at":"` + oldTime.UTC().Format(time.RFC3339) + `","by":"typed","send_id":"send-unknown-a","state":"submitted"}],`
	testkit.Write(t, pA, "{"+rungJSON+rawA[1:])

	saveTestState(t, r, watchState{
		SeededRepos: []string{r.main},
		Offers: map[string]map[string]*watchOffer{
			evA: {"lead-1": {Offered: oldTime, Count: 1, MailID: lA.ID}},
			evB: {"lead-1": {Offered: oldTime, Count: 0}},
		},
	})
	out := r.tick()
	if strings.Contains(out, "status unreadable") {
		t.Fatalf("unexpected status unreadable line:\n%s", out)
	}
	if got := testkit.ReadMailCount(t, r.home, "lead-1"); got != 2 {
		t.Fatalf("mail count = %d, want 2 (A keeps its own letter, B alone in second)\n%s", got, out)
	}
	entries, err := os.ReadDir(filepath.Join(r.home, "mail", "lead-1"))
	if err != nil {
		t.Fatal(err)
	}
	var sawOnlyA, sawOnlyB bool
	for _, e := range entries {
		raw := testkit.Read(t, filepath.Join(r.home, "mail", "lead-1", e.Name()))
		if e.Name() == lA.ID+".json" && strings.Contains(raw, evA) && !strings.Contains(raw, evB) {
			sawOnlyA = true
		}
		if e.Name() != lA.ID+".json" && strings.Contains(raw, evB) && !strings.Contains(raw, evA) {
			sawOnlyB = true
		}
	}
	if !sawOnlyA || !sawOnlyB {
		t.Fatalf("want A alone in %s and B alone in second letter; sawOnlyA=%v sawOnlyB=%v\n%s", lA.ID, sawOnlyA, sawOnlyB, out)
	}
}
