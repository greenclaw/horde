package deck

import (
	"path/filepath"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// A Claude session's screen must not show agent-deck's sender row, or horde's first line, with a short row right under
// it: agent-deck 1.16.47 reads that as a menu and withholds the Enter (2026-12-25).
func TestSendQueuedKeepsAnEmptyLineUnderTheFirstRow(t *testing.T) {
	const tell = "[horde tell from lead]"
	dir := fakeSendDeck(t)
	for _, c := range []struct{ name, id, profile, tool, in, want string }{
		{"no sender: under the first line", "", "", "claude", tell + "\nshort\nmore", tell + "\n\nshort\nmore"},
		{"no sender: one line", "", "", "claude", "one line", "one line"},
		{"no sender: one line and its newline", "", "", "claude", "one line\n", "one line\n"},
		{"no sender: there already", "", "", "claude", tell + "\n\nshort", tell + "\n\nshort"},
		{"no sender: a line of blanks", "", "", "claude", tell + "\n \nshort", tell + "\n \nshort"},
		{"no sender: CRLF there already", "", "", "claude", tell + "\r\n\r\nshort", tell + "\r\n\r\nshort"},
		{"no sender: starts with one", "", "", "claude", "\nfirst\nshort", "\nfirst\nshort"},
		{"sender: under agent-deck's row", "me", "personal", "claude", tell + "\nshort", "\n" + tell + "\nshort"},
		{"sender: one line", "me", "personal", "claude", "one line", "\none line"},
		{"sender: there already", "me", "personal", "claude", "\none line", "\none line"},
		{"sender of another profile gets no row", "me", "work", "claude", tell + "\nshort", tell + "\n\nshort"},
		{"sender is the target: no row", "sess-1", "personal", "claude", tell + "\nshort", tell + "\n\nshort"},
		{"slash command", "me", "personal", "claude", "/compact keep\nthis", "/compact keep\nthis"},
		{"another tool", "me", "personal", "codex", tell + "\nshort", tell + "\nshort"},
		{"no tool", "", "", "", tell + "\nshort", tell + "\nshort"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("AGENTDECK_INSTANCE_ID", c.id)
			t.Setenv("AGENTDECK_PROFILE", c.profile)
			if _, err := SendQueued(DeckSession{ID: "sess-1", Profile: "personal", Tool: c.tool}, c.in); err != nil {
				t.Fatal(err)
			}
			if got := testkit.Read(t, filepath.Join(dir, "stdin.txt")); got != c.want {
				t.Errorf("stdin = %q, want %q", got, c.want)
			}
			// spawn's repeat file holds the queued text: sent again, it must stay the same for agent-deck's key check
			if again := QueuedText(DeckSession{ID: "sess-1", Profile: "personal", Tool: c.tool}, c.want); again != c.want {
				t.Errorf("applied twice = %q, want %q", again, c.want)
			}
		})
	}
}
