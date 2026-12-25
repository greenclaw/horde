package mail

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/testkit"
)

const agyTestBorder = "────────────────────────────────────────────────────────────────────────────────"

func agyMailEnv(t *testing.T, boxLine string) (dir string, target deck.DeckSession) {
	t.Helper()
	w, we, rw, re, ae := deck.AgyWaitLimit, deck.AgyWaitEvery, deck.AgyRenderWait, deck.AgyRenderEvery, deck.AgyAfterEnterWait
	deck.AgyWaitLimit = 80 * time.Millisecond
	deck.AgyWaitEvery = 10 * time.Millisecond
	deck.AgyRenderWait = 60 * time.Millisecond
	deck.AgyRenderEvery = 10 * time.Millisecond
	deck.AgyAfterEnterWait = 0
	t.Cleanup(func() {
		deck.AgyWaitLimit, deck.AgyWaitEvery, deck.AgyRenderWait, deck.AgyRenderEvery, deck.AgyAfterEnterWait = w, we, rw, re, ae
	})

	dir = t.TempDir()
	bin := filepath.Join(dir, "bin")
	hordeDir := filepath.Join(dir, "horde")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	pane := "\x1b[90m" + agyTestBorder + "\x1b[39m\n" +
		boxLine + "\n" +
		"\x1b[90m" + agyTestBorder + "\x1b[39m\n" +
		"repo │ main │ Gemini Helium (High) │ 0%q\n"
	testkit.Write(t, filepath.Join(dir, "pane.txt"), pane)
	// Fake agent-deck fails every session send.
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), `#!/bin/sh
if [ "$1" = -p ]; then shift 2; fi
case "$1 $2" in
"profile list") echo '{"default_profile":"personal","profiles":[{"name":"personal"}]}' ;;
"list --json") echo '[{"id":"agy-1","title":"T1","tool":"antigravity","status":"waiting","status_source":"live","tmux_session":"tm-agy-1"}]' ;;
"session send") echo "session send failed" >&2; exit 1 ;;
*) exit 2 ;;
esac
`)
	testkit.Executable(t, filepath.Join(bin, "tmux"), `#!/bin/sh
if [ "$1" = -u ]; then shift; fi
printf '%s\n' "$*" >> "$FAKE_AGY/tmux.log"
case "$1" in
display-message) echo 0 ;;
capture-pane) cat "$FAKE_AGY/pane.txt" ;;
send-keys)
	shift
	is_lit=0
	if [ "$1" = -l ]; then is_lit=1; shift; fi
	if [ "$1" = -t ]; then shift 2; fi
	if [ "$1" = -- ]; then shift; fi
	if [ "$is_lit" = 1 ]; then
		printf '%s\n' "$1" >> "$FAKE_AGY/typed.log"
		printf '\033[90m%s\033[39m\n\033[94m>\033[39m %s\n\033[90m%s\033[39m\nrepo │ main │ Gemini Helium (High) │ 0%%q\n' "`+agyTestBorder+`" "$1" "`+agyTestBorder+`" > "$FAKE_AGY/pane.txt"
		exit 0
	fi
	if [ "$1" = Enter ]; then
		printf '\033[90m%s\033[39m\n\033[94m>\033[39m\n\033[90m%s\033[39m\nrepo │ main │ Gemini Helium (High) │ 0%%q\n' "`+agyTestBorder+`" "`+agyTestBorder+`" > "$FAKE_AGY/pane.txt"
		exit 0
	fi
	exit 2
	;;
*) exit 2 ;;
esac
`)
	t.Setenv("FAKE_AGY", dir)
	t.Setenv("HORDE_HOME", hordeDir)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir, deck.DeckSession{ID: "agy-1", Profile: "personal", Tool: "antigravity"}
}

func TestAgyMailTypedThroughTmuxAndLandedAfterRead(t *testing.T) {
	dir, target := agyMailEnv(t, "\x1b[94m>\x1b[39m")
	prefix := "Task T1: implement. Brief: /repo/.horde/tasks/T1/brief.md\n\nThe task goes on; a message from the lead:\n\n"
	id, err := SendWithOptions(target, "body text", "", SendOptions{Sender: "lead", Direct: true, LinePrefix: prefix})
	if err != nil {
		t.Fatalf("SendWithOptions: %v", err)
	}
	typed := testkit.Read(t, filepath.Join(dir, "typed.log"))
	lines := strings.Split(strings.TrimSuffix(typed, "\n"), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "Task T1: implement. Brief: /repo/.horde/tasks/T1/brief.md The task goes on; a message from the lead: horde mail "+id) {
		t.Fatalf("typed = %q, want one line with launch prefix", typed)
	}
	st, err := Status("personal", id)
	if err != nil || st.State != "submitted" {
		t.Fatalf("Status before read = %+v err=%v, want submitted", st, err)
	}
	t.Setenv("AGENTDECK_INSTANCE_ID", "agy-1")
	var out, errb bytes.Buffer
	if code := RunMail([]string{"read", id}, &out, &errb); code != 0 || !strings.Contains(out.String(), "body text") {
		t.Fatalf("mail read: code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	st, err = Status("personal", id)
	if err != nil || st.State != "landed" {
		t.Fatalf("Status after read = %+v err=%v, want landed", st, err)
	}
}

func TestAgyMailDraftFailsThenRingFailedAgyDeliversAfterClear(t *testing.T) {
	dir, target := agyMailEnv(t, "\x1b[94m>\x1b[39m my draft")
	id, err := SendWithOptions(target, "waiting body", "", SendOptions{Sender: "lead", Direct: true})
	if err == nil || !strings.Contains(err.Error(), "the input box holds text") {
		t.Fatalf("SendWithOptions err = %v, want input box holds text", err)
	}
	st, err := Status("personal", id)
	if err != nil || st.State != "failed" || st.Reason != "the input box holds text" {
		t.Fatalf("Status = %+v err=%v, want failed/the input box holds text", st, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "typed.log")); !os.IsNotExist(err) {
		t.Fatalf("must not type while draft is in box")
	}

	// Still holding draft: RingFailedAgy leaves it failed and types nothing.
	RingFailedAgy(func(profile, targetID string) bool { return true }, nil)
	if _, err := os.Stat(filepath.Join(dir, "typed.log")); !os.IsNotExist(err) {
		t.Fatalf("must not type while draft remains")
	}

	// Draft cleared: RingFailedAgy rings it once -> submitted.
	testkit.Write(t, filepath.Join(dir, "pane.txt"),
		"\x1b[90m"+agyTestBorder+"\x1b[39m\n\x1b[94m>\x1b[39m\n\x1b[90m"+agyTestBorder+"\x1b[39m\nrepo │ main │ Gemini Helium (High) │ 0%q\n")
	RingFailedAgy(func(profile, targetID string) bool { return true }, nil)
	st, err = Status("personal", id)
	if err != nil || st.State != "submitted" {
		t.Fatalf("Status after RingFailedAgy = %+v err=%v, want submitted", st, err)
	}
	typed := strings.Split(strings.TrimSpace(testkit.Read(t, filepath.Join(dir, "typed.log"))), "\n")
	if len(typed) != 1 {
		t.Fatalf("want 1 typed ring, got %d: %q", len(typed), typed)
	}

	// Submitted letter is NOT rung again by RingFailedAgy.
	RingFailedAgy(func(profile, targetID string) bool { return true }, nil)
	typed = strings.Split(strings.TrimSpace(testkit.Read(t, filepath.Join(dir, "typed.log"))), "\n")
	if len(typed) != 1 {
		t.Fatalf("submitted letter rung again: %q", typed)
	}
}
