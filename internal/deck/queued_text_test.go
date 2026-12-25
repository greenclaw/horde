package deck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// A Claude session's screen must not show agent-deck's sender row, or horde's first line, with a short row right under
// it: agent-deck 1.16.47 reads that as a menu and withholds the Enter (2026-12-25).
func TestSendQueuedKeepsAnEmptyLineUnderTheFirstRow(t *testing.T) {
	const tell = "[horde tell from lead]"
	dir := fakeSendDeck(t)
	const mine, other = `[{"id":"sess-1"},{"id":"me","tool":"claude"}]`, `[{"id":"sess-1"},{"id":"x","tool":"claude"}]`
	for _, c := range []struct{ name, id, list, tool, in, want string }{
		{"no sender: under the first line", "", "", "claude", tell + "\nshort\nmore", tell + "\n\nshort\nmore"},
		{"no sender: one line", "", "", "claude", "one line", "one line"},
		{"no sender: one line and its newline", "", "", "claude", "one line\n", "one line\n"},
		{"no sender: there already", "", "", "claude", tell + "\n\nshort", tell + "\n\nshort"},
		{"no sender: a line of blanks", "", "", "claude", tell + "\n \nshort", tell + "\n \nshort"},
		{"no sender: CRLF there already", "", "", "claude", tell + "\r\n\r\nshort", tell + "\r\n\r\nshort"},
		{"no sender: starts with one", "", "", "claude", "\nfirst\nshort", "\nfirst\nshort"},
		{"sender: under agent-deck's row", "me", mine, "claude", tell + "\nshort", "\n" + tell + "\nshort"},
		{"sender: one line", "me", mine, "claude", "one line", "\none line"},
		{"sender: there already", "me", mine, "claude", "\none line", "\none line"},
		{"sender of another profile gets no row", "me", other, "claude", tell + "\nshort", tell + "\n\nshort"},
		{"sender is the target: no row", "sess-1", `[{"id":"sess-1","tool":"claude"}]`, "claude", tell + "\nshort", tell + "\n\nshort"},
		{"sender of another tool gets no row", "me", `[{"id":"sess-1"},{"id":"me","tool":"codex"}]`, "claude", tell + "\nshort", tell + "\n\nshort"},
		{"a pi sender gets the row too", "me", `[{"id":"sess-1"},{"id":"me","tool":"pi"}]`, "claude", tell + "\nshort", "\n" + tell + "\nshort"},
		{"sender and no listing", "me", "", "claude", tell + "\nshort", tell + "\n\nshort"},
		{"a path is no slash command", "me", mine, "claude", "/tmp/x/file.md\nshort", "\n/tmp/x/file.md\nshort"},
		{"no sender: a path is no slash command", "", "", "claude", "/tmp/x/file.md\nshort", "/tmp/x/file.md\n\nshort"},
		{"slash command of a plugin", "me", mine, "claude", "/a-b:c_d", "/a-b:c_d"},
		{"slash command", "me", mine, "claude", "/compact keep\nthis", "/compact keep\nthis"},
		{"another tool", "me", mine, "codex", tell + "\nshort", tell + "\nshort"},
		{"no tool", "", "", "", tell + "\nshort", tell + "\nshort"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("AGENTDECK_INSTANCE_ID", c.id)
			t.Setenv("AGENTDECK_PROFILE", "stale") // a moved group's session keeps the old one: never read
			os.Remove(filepath.Join(dir, "list.json"))
			if c.list != "" {
				testkit.Write(t, filepath.Join(dir, "list.json"), c.list)
			}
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

// A listing that cannot tell whether the sender row comes is named on stderr: the text is sent all the same, and a
// message left in the input box would otherwise have no trace of its cause.
func TestQueuedTextNamesAnUnreadableListing(t *testing.T) {
	dir := fakeSendDeck(t)
	t.Setenv("AGENTDECK_INSTANCE_ID", "me")
	for _, c := range []struct{ name, list, want string }{
		{"the call fails", "", "the call failed"},
		{"no JSON", "database is locked", "not readable"},
		{"the sandbox's empty listing", "[]", "does not hold the target"},
		{"readable, sender not in it", `[{"id":"sess-1"}]`, ""},
		{"readable", `[{"id":"sess-1"},{"id":"me","tool":"claude"}]`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			os.Remove(filepath.Join(dir, "list.json"))
			if c.list != "" {
				testkit.Write(t, filepath.Join(dir, "list.json"), c.list)
			}
			log, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			old := os.Stderr
			os.Stderr = log
			defer func() { os.Stderr = old }()
			if _, err := SendQueued(DeckSession{ID: "sess-1", Profile: "personal", Tool: "claude"}, "first\nshort"); err != nil {
				t.Fatal(err)
			}
			got := testkit.Read(t, log.Name())
			if c.want == "" && got != "" || c.want != "" && (strings.Count(got, "\n") != 1 || !strings.Contains(got, c.want) || !strings.Contains(got, "agent-deck -p personal list --json")) {
				t.Errorf("stderr = %q, want %q", got, c.want)
			}
		})
	}
}
