package watch

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/testkit"
)

const agyWatchBorder = "────────────────────────────────────────────────────────────────────────────────"

func TestWatchRingsFailedAgyLetterOnly(t *testing.T) {
	w, we, rw, re, ae := deck.AgyWaitLimit, deck.AgyWaitEvery, deck.AgyRenderWait, deck.AgyRenderEvery, deck.AgyAfterEnterWait
	deck.AgyWaitLimit = 80 * time.Millisecond
	deck.AgyWaitEvery = 10 * time.Millisecond
	deck.AgyRenderWait = 60 * time.Millisecond
	deck.AgyRenderEvery = 10 * time.Millisecond
	deck.AgyAfterEnterWait = 0
	t.Cleanup(func() {
		deck.AgyWaitLimit, deck.AgyWaitEvery, deck.AgyRenderWait, deck.AgyRenderEvery, deck.AgyAfterEnterWait = w, we, rw, re, ae
	})

	r := newDeckRig(t)
	r.sessions(fakeSession{id: "agy-1", profile: "personal", path: r.main, status: "waiting"})
	testkit.Write(t, filepath.Join(r.fake, "pane.txt"),
		"\x1b[90m"+agyWatchBorder+"\x1b[39m\n\x1b[94m>\x1b[39m draft\n\x1b[90m"+agyWatchBorder+"\x1b[39m\nrepo │ main │ Gemini Helium (High) │ 0%q\n")
	// Add tmux_session to rows.json in fake agent-deck by wrapping agent-deck.
	testkit.Executable(t, filepath.Join(r.bin, "tmux"), `#!/bin/sh
if [ "$1" = -u ]; then shift; fi
printf '%s\n' "$*" >> "$FAKE/tmux.log"
case "$1" in
display-message) echo 0 ;;
capture-pane) cat "$FAKE/pane.txt" ;;
send-keys)
	shift
	is_lit=0
	if [ "$1" = -l ]; then is_lit=1; shift; fi
	if [ "$1" = -t ]; then shift 2; fi
	if [ "$1" = -- ]; then shift; fi
	if [ "$is_lit" = 1 ]; then
		printf '%s\n' "$1" >> "$FAKE/typed.log"
		printf '\033[90m%s\033[39m\n\033[94m>\033[39m %s\n\033[90m%s\033[39m\nrepo │ main │ Gemini Helium (High) │ 0%%q\n' "`+agyWatchBorder+`" "$1" "`+agyWatchBorder+`" > "$FAKE/pane.txt"
		exit 0
	fi
	if [ "$1" = Enter ]; then
		printf '\033[90m%s\033[39m\n\033[94m>\033[39m\n\033[90m%s\033[39m\nrepo │ main │ Gemini Helium (High) │ 0%%q\n' "`+agyWatchBorder+`" "`+agyWatchBorder+`" > "$FAKE/pane.txt"
		exit 0
	fi
	exit 2
	;;
*) exit 2 ;;
esac
`)
	// Ensure fake agent-deck profile rows include tmux_session for agy-1.
	binDeck := filepath.Join(r.bin, "agent-deck")
	orig := testkit.Read(t, binDeck)
	testkit.Executable(t, binDeck, strings.Replace(orig, `"list --json") `, `"list --json") if [ "$3" != "-all" ]; then cat "$FAKE/rows.json"; exit 0; fi; printf '[{"id":"agy-1","title":"agy-1","tool":"antigravity","profile":"personal","path":"%s"}]\n' "`+r.main+`"; exit 0; `, 1))
	testkit.Write(t, filepath.Join(r.fake, "rows.json"), `[{"id":"agy-1","title":"agy-1","tool":"antigravity","status":"waiting","status_source":"live","tmux_session":"tm-agy-1"}]`)

	// Create a failed untaken agy letter directly.
	target := deck.DeckSession{ID: "agy-1", Profile: "personal", Tool: "antigravity"}
	id, err := mail.SendWithOptions(target, "hello agy", "", mail.SendOptions{Sender: "lead", Direct: true})
	if err == nil {
		t.Fatalf("expected failure on draft")
	}
	// Clear the draft; watch tick should ring the failed untaken agy letter once.
	testkit.Write(t, filepath.Join(r.fake, "pane.txt"),
		"\x1b[90m"+agyWatchBorder+"\x1b[39m\n\x1b[94m>\x1b[39m\n\x1b[90m"+agyWatchBorder+"\x1b[39m\nrepo │ main │ Gemini Helium (High) │ 0%q\n")
	out := r.tick()
	if !strings.Contains(out, "mail "+id+": rung again") {
		t.Fatalf("expected watch to re-ring failed agy letter %s:\n%s", id, out)
	}
	st, err := mail.Status("personal", id)
	if err != nil || st.State != "submitted" {
		t.Fatalf("Status = %+v err=%v, want submitted", st, err)
	}
	// Next tick: letter is submitted, NOT rung again.
	_ = r.tick()
	lines := strings.Split(strings.TrimSpace(testkit.Read(t, filepath.Join(r.fake, "typed.log"))), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected submitted agy letter not rung again, typed=%q", lines)
	}
}
