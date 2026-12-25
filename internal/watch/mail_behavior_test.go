package watch

import (
	"testing"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/testkit"
)

// TestWatchTypedComposerBlockedRetriesAndEmptyKeyGivesTwoLetters verifies that:
// 1. A letter rung the typed way whose send agent-deck later calls failed (composer_blocked) is retried by horde watch.
// 2. Two sends of the same text without a key give two distinct letters.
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

	// Tick 2: mail.Status withdraws the first letter as failed (composer_blocked), and watch retries with a new letter.
	out2 := r.tick()
	if r.sends() != 2 {
		t.Fatalf("tick 2 sends = %d, want 2 (retry after composer_blocked)\n%s", r.sends(), out2)
	}
	if got := testkit.ReadMailCount(t, r.home, "lead-1"); got != 2 {
		t.Fatalf("tick 2 mail count = %d, want 2 (two sends without key give two letters)", got)
	}

	// Direct check: two mail.Send calls with the same text and empty key yield two distinct letters.
	target := deck.DeckSession{ID: "lead-1", Profile: "personal", Tool: "kimi"}
	id1, err := mail.Send(target, "same pause words", "")
	if err != nil {
		t.Fatal(err)
	}
	id2, err := mail.Send(target, "same pause words", "")
	if err != nil {
		t.Fatal(err)
	}
	if id1 == id2 {
		t.Fatalf("expected two distinct letter ids for empty key, both %q", id1)
	}
}
