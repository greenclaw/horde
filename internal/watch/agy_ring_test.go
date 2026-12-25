package watch

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/testkit"
)

// A letter a draft held back is rung by the tick after the draft is gone, and only once.
func TestWatchRingsFailedAgyLetterAgain(t *testing.T) {
	r := newDeckRig(t)
	const bar = "repo │ main │ Gemini Helium (High) │ 0%q"
	testkit.Write(t, filepath.Join(r.fake, "all.json"), `[{"id":"agy-1","title":"agy-1","tool":"antigravity","profile":"personal","path":"`+r.wt+`"}]`)
	testkit.Write(t, filepath.Join(r.fake, "profile.personal.json"), `[{"id":"agy-1","tool":"antigravity","status":"waiting","status_source":"live","tmux_session":"ad_agy-1"}]`)
	testkit.FakeAgyTmux(t, r.bin, r.fake, testkit.AgyPane("my draft", bar))
	id, err := mail.SendWithOptions(deck.DeckSession{ID: "agy-1", Profile: "personal", Tool: "antigravity"}, "hello", "", mail.SendOptions{Sender: "lead", Direct: true})
	if err == nil {
		t.Fatal("sent over a draft")
	}
	if out := r.tick(); strings.Contains(out, "rung again") {
		t.Fatalf("rung with the draft there:\n%s", out)
	}
	testkit.Write(t, filepath.Join(r.fake, "pane.txt"), testkit.AgyPane("", bar))
	if out := r.tick(); !strings.Contains(out, "mail "+id+": rung again for agy-1") {
		t.Fatalf("not rung again:\n%s", out)
	}
	r.tick()
	if got := testkit.Read(t, filepath.Join(r.fake, "typed.log")); strings.Count(got, "\n") != 1 {
		t.Errorf("typed %q, want once", got)
	}
}
