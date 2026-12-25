package deck

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

const testBorder = "────────────────────────────────────────────────────────────────────────────────"

func agyBoxPane(boxLines ...string) string {
	var b strings.Builder
	b.WriteString("\x1b[90m" + testBorder + "\x1b[39m\n")
	for _, l := range boxLines {
		b.WriteString(l + "\n")
	}
	b.WriteString("\x1b[90m" + testBorder + "\x1b[39m\n")
	b.WriteString("\x1b[1m\x1b[34mrepo\x1b[0m │ \x1b[36mmain\x1b[32m✓\x1b[39m │ \x1b[32m0%\x1b[39m │ \x1b[35mGemini Helium (High)\x1b[39m │ \x1b[2m0%q\x1b[0m\n")
	return b.String()
}

func fastAgyTimers(t *testing.T) {
	t.Helper()
	w, we, rw, re, ae, lt := AgyWaitLimit, AgyWaitEvery, AgyRenderWait, AgyRenderEvery, AgyAfterEnterWait, AgyLockTimeout
	AgyWaitLimit = 120 * time.Millisecond
	AgyWaitEvery = 10 * time.Millisecond
	AgyRenderWait = 80 * time.Millisecond
	AgyRenderEvery = 10 * time.Millisecond
	AgyAfterEnterWait = 0
	AgyLockTimeout = 5 * time.Second
	t.Cleanup(func() {
		AgyWaitLimit, AgyWaitEvery, AgyRenderWait, AgyRenderEvery, AgyAfterEnterWait, AgyLockTimeout = w, we, rw, re, ae, lt
	})
}

type agyTmuxRig struct {
	dir  string
	bin  string
	sess DeckSession
}

// newAgyTmuxRig installs fake agent-deck (which fails every session send) and fake tmux whose state files live in dir:
// mode.txt (default "0"), before.txt, mid.txt (after send-keys -l), after.txt (after Enter).
// If mid.txt is absent, send-keys -l writes the typed line into the box automatically; if after.txt is absent, Enter clears it.
func newAgyTmuxRig(t *testing.T, initialPane string) *agyTmuxRig {
	t.Helper()
	fastAgyTimers(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "pane.txt"), initialPane)
	testkit.Write(t, filepath.Join(dir, "mode.txt"), "0")
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), `#!/bin/sh
if [ "$1" = -p ]; then shift 2; fi
case "$1 $2" in
"profile list") echo '{"default_profile":"personal","profiles":[{"name":"personal"}]}' ;;
"list --json") echo '[{"id":"agy-1","title":"T1","tool":"antigravity","status":"waiting","status_source":"live","tmux_session":"tm-agy-1"}]' ;;
"session send") echo "session send must not be called" >&2; exit 99 ;;
*) exit 2 ;;
esac
`)
	// Fake tmux logs every call to tmux.log and updates pane.txt across send-keys -l and Enter.
	testkit.Executable(t, filepath.Join(bin, "tmux"), `#!/bin/sh
if [ "$1" = -u ]; then shift; fi
printf '%s\n' "$*" >> "$FAKE_TMUX/tmux.log"
case "$1" in
display-message)
	[ -f "$FAKE_TMUX/mode-mid.txt" ] && [ -f "$FAKE_TMUX/typed.flag" ] && exec cat "$FAKE_TMUX/mode-mid.txt"
	cat "$FAKE_TMUX/mode.txt"
	;;
capture-pane)
	if [ -f "$FAKE_TMUX/after.flag" ] && [ -f "$FAKE_TMUX/after.txt" ]; then
		exec cat "$FAKE_TMUX/after.txt"
	fi
	if [ -f "$FAKE_TMUX/typed.flag" ] && [ -f "$FAKE_TMUX/mid.txt" ]; then
		exec cat "$FAKE_TMUX/mid.txt"
	fi
	cat "$FAKE_TMUX/pane.txt"
	;;
send-keys)
	shift
	is_lit=0
	if [ "$1" = -l ]; then is_lit=1; shift; fi
	if [ "$1" = -t ]; then shift 2; fi
	if [ "$1" = -- ]; then shift; fi
	if [ "$is_lit" = 1 ]; then
		: > "$FAKE_TMUX/typed.flag"
		printf '%s' "$1" > "$FAKE_TMUX/typed.txt"
		if [ ! -f "$FAKE_TMUX/mid.txt" ]; then
			printf '\033[90m────────────────────────────────────────────────────────────────────────────────\033[39m\n' > "$FAKE_TMUX/pane.txt"
			printf '\033[94m>\033[39m %s\n' "$1" >> "$FAKE_TMUX/pane.txt"
			printf '\033[90m────────────────────────────────────────────────────────────────────────────────\033[39m\n' >> "$FAKE_TMUX/pane.txt"
			printf 'repo │ main │ Gemini Helium (High) │ 0%%q\n' >> "$FAKE_TMUX/pane.txt"
		fi
		exit 0
	fi
	if [ "$1" = Enter ]; then
		: > "$FAKE_TMUX/after.flag"
		printf 'Enter\n' >> "$FAKE_TMUX/enter.log"
		if [ ! -f "$FAKE_TMUX/after.txt" ]; then
			printf '\033[90m────────────────────────────────────────────────────────────────────────────────\033[39m\n' > "$FAKE_TMUX/pane.txt"
			printf '\033[94m>\033[39m\n' >> "$FAKE_TMUX/pane.txt"
			printf '\033[90m────────────────────────────────────────────────────────────────────────────────\033[39m\n' >> "$FAKE_TMUX/pane.txt"
			printf 'repo │ main │ Gemini Helium (High) │ 0%%q\n' >> "$FAKE_TMUX/pane.txt"
		fi
		exit 0
	fi
	exit 2
	;;
*) exit 2 ;;
esac
`)
	t.Setenv("FAKE_TMUX", dir)
	t.Setenv("HORDE_HOME", filepath.Join(dir, "horde"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return &agyTmuxRig{
		dir:  dir,
		bin:  bin,
		sess: DeckSession{ID: "agy-1", Profile: "personal", Tool: "antigravity"},
	}
}

func (r *agyTmuxRig) tmuxLog() string {
	data, _ := os.ReadFile(filepath.Join(r.dir, "tmux.log"))
	return string(data)
}

func TestSendAgyEmptyAndPlaceholder(t *testing.T) {
	cases := map[string]string{
		"empty":        agyBoxPane("\x1b[94m>\x1b[39m"),
		"auto mode":    agyBoxPane("\x1b[94m>\x1b[39m \x1b[90mAuto mode: edits & safe commands auto-approved (shift+tab to cycle)\x1b[39m"),
		"plan mode":    agyBoxPane("\x1b[94m>\x1b[39m \x1b[90mPlan mode: research & plan only (shift+tab to cycle)\x1b[39m"),
		"accept edits": agyBoxPane("\x1b[94m>\x1b[39m \x1b[90mAccept-edits mode: file edits auto-approved (shift+tab to cycle)\x1b[39m"),
		"queued above": "\x1b[90m▸ earlier queued line (alt+m to send immediately)\x1b[39m\n" + agyBoxPane("\x1b[94m>\x1b[39m"),
	}
	for name, pane := range cases {
		t.Run(name, func(t *testing.T) {
			r := newAgyTmuxRig(t, pane)
			state, reason := SendAgy(r.sess, "horde mail hm-111111111111 from lead: run \"horde mail read hm-111111111111\"")
			if state != "submitted" || reason != "" {
				t.Fatalf("SendAgy = (%q, %q), want (submitted, \"\")\nlog:\n%s", state, reason, r.tmuxLog())
			}
			if !strings.Contains(r.tmuxLog(), "send-keys -l") || !strings.Contains(r.tmuxLog(), "Enter") {
				t.Fatalf("expected literal send-keys and separate Enter:\n%s", r.tmuxLog())
			}
		})
	}
}

func TestSendAgyDraftRefusedNothingTyped(t *testing.T) {
	cases := map[string]string{
		"plain draft":   agyBoxPane("\x1b[94m>\x1b[39m my unsent draft"),
		"wrapped draft": agyBoxPane("\x1b[94m>\x1b[39m line one", "  line two"),
		"slash draft":   agyBoxPane("\x1b[94m>\x1b[39m \x1b[94m/model\x1b[39m"),
	}
	for name, pane := range cases {
		t.Run(name, func(t *testing.T) {
			r := newAgyTmuxRig(t, pane)
			state, reason := SendAgy(r.sess, "hello")
			if state != "failed" || reason != "the input box holds text" {
				t.Fatalf("SendAgy = (%q, %q), want (failed, \"the input box holds text\")", state, reason)
			}
			if strings.Contains(r.tmuxLog(), "send-keys") {
				t.Fatalf("must not send any key when box holds text:\n%s", r.tmuxLog())
			}
		})
	}
}

func TestSendAgyNoBoxAndCopyModeWaitsThenFails(t *testing.T) {
	t.Run("trust menu", func(t *testing.T) {
		r := newAgyTmuxRig(t, "Do you trust this folder?\n> Yes, I trust this folder\n  No, exit\n")
		state, reason := SendAgy(r.sess, "hello")
		if state != "failed" || !strings.Contains(reason, "no input box") {
			t.Fatalf("SendAgy = (%q, %q), want failed with no input box", state, reason)
		}
		if strings.Contains(r.tmuxLog(), "send-keys") {
			t.Fatalf("must not send any key:\n%s", r.tmuxLog())
		}
	})

	t.Run("copy mode", func(t *testing.T) {
		r := newAgyTmuxRig(t, agyBoxPane("\x1b[94m>\x1b[39m"))
		testkit.Write(t, filepath.Join(r.dir, "mode.txt"), "1")
		state, reason := SendAgy(r.sess, "hello")
		if state != "failed" || !strings.Contains(reason, "tmux mode") {
			t.Fatalf("SendAgy = (%q, %q), want failed with tmux mode", state, reason)
		}
		if strings.Contains(r.tmuxLog(), "send-keys") {
			t.Fatalf("must not send any key or leave copy mode:\n%s", r.tmuxLog())
		}
	})
}

func TestSendAgyMutationBeforeEnterGetsNoEnter(t *testing.T) {
	t.Run("draft merged before Enter", func(t *testing.T) {
		r := newAgyTmuxRig(t, agyBoxPane("\x1b[94m>\x1b[39m"))
		testkit.Write(t, filepath.Join(r.dir, "mid.txt"), agyBoxPane("\x1b[94m>\x1b[39m DRAFT hello"))
		state, reason := SendAgy(r.sess, "hello")
		if state != "uncertain" || !strings.Contains(reason, "different text") {
			t.Fatalf("SendAgy = (%q, %q), want uncertain with different text", state, reason)
		}
		if strings.Contains(r.tmuxLog(), "Enter") {
			t.Fatalf("must not press Enter:\n%s", r.tmuxLog())
		}
	})

	t.Run("picker opened before Enter", func(t *testing.T) {
		r := newAgyTmuxRig(t, agyBoxPane("\x1b[94m>\x1b[39m"))
		testkit.Write(t, filepath.Join(r.dir, "mid.txt"), "Select model:\n> Gemini Helium\n")
		state, reason := SendAgy(r.sess, "hello")
		if state != "uncertain" || !strings.Contains(reason, "input box") {
			t.Fatalf("SendAgy = (%q, %q), want uncertain", state, reason)
		}
		if strings.Contains(r.tmuxLog(), "Enter") {
			t.Fatalf("must not press Enter:\n%s", r.tmuxLog())
		}
	})

	t.Run("copy mode entered before Enter", func(t *testing.T) {
		r := newAgyTmuxRig(t, agyBoxPane("\x1b[94m>\x1b[39m"))
		testkit.Write(t, filepath.Join(r.dir, "mode-mid.txt"), "1")
		state, reason := SendAgy(r.sess, "hello")
		if state != "uncertain" || !strings.Contains(reason, "tmux mode") {
			t.Fatalf("SendAgy = (%q, %q), want uncertain with tmux mode", state, reason)
		}
		if strings.Contains(r.tmuxLog(), "Enter") {
			t.Fatalf("must not press Enter:\n%s", r.tmuxLog())
		}
	})

	t.Run("menu below box for non-slash line", func(t *testing.T) {
		r := newAgyTmuxRig(t, agyBoxPane("\x1b[94m>\x1b[39m"))
		menuBelow := "\x1b[90m" + testBorder + "\x1b[39m\n" +
			"\x1b[94m>\x1b[39m hello\n" +
			"\x1b[90m" + testBorder + "\x1b[39m\n" +
			"  \x1b[1m\x1b[94m↑/↓\x1b[0m\x1b[90m Navigate · \x1b[1m\x1b[94menter\x1b[0m\x1b[90m Select\x1b[39m\n" +
			"repo │ main │ Gemini Helium (High) │ 0%q\n"
		testkit.Write(t, filepath.Join(r.dir, "mid.txt"), menuBelow)
		state, reason := SendAgy(r.sess, "hello")
		if state != "uncertain" || !strings.Contains(reason, "menu") {
			t.Fatalf("SendAgy = (%q, %q), want uncertain with menu", state, reason)
		}
		if strings.Contains(r.tmuxLog(), "Enter") {
			t.Fatalf("must not press Enter:\n%s", r.tmuxLog())
		}
	})
}

func TestSendAgyOneLineAndSlashAutocomplete(t *testing.T) {
	r := newAgyTmuxRig(t, agyBoxPane("\x1b[94m>\x1b[39m"))
	slashBelow := "\x1b[90m" + testBorder + "\x1b[39m\n" +
		"\x1b[94m>\x1b[39m \x1b[94m/model\x1b[39m gemini-helium-low\n" +
		"\x1b[90m" + testBorder + "\x1b[39m\n" +
		"\x1b[94m> Gemini Helium (Low)\x1b[39m  \x1b[2mgemini-helium-low\x1b[0m\n" +
		"  \x1b[1m\x1b[94m↑/↓\x1b[0m\x1b[90m Navigate · \x1b[1m\x1b[94menter\x1b[0m\x1b[90m Select · \x1b[1m\x1b[94mtab\x1b[0m\x1b[90m Complete\x1b[39m\n" +
		"repo │ main │ Gemini Helium (High) │ 0%q\n"
	testkit.Write(t, filepath.Join(r.dir, "mid.txt"), slashBelow)
	testkit.Write(t, filepath.Join(r.dir, "after.txt"), agyBoxPane("\x1b[94m>\x1b[39m"))
	state, reason := SendAgy(r.sess, "/model\ngemini-helium-low")
	if state != "submitted" || reason != "" {
		t.Fatalf("SendAgy = (%q, %q), want submitted", state, reason)
	}
	if got := testkit.Read(t, filepath.Join(r.dir, "typed.txt")); got != "/model gemini-helium-low" {
		t.Fatalf("typed %q, want single line", got)
	}
}

func TestSendAgyLineStillInBoxAfterEnterIsUncertain(t *testing.T) {
	r := newAgyTmuxRig(t, agyBoxPane("\x1b[94m>\x1b[39m"))
	testkit.Write(t, filepath.Join(r.dir, "after.txt"), agyBoxPane("\x1b[94m>\x1b[39m hello"))
	state, reason := SendAgy(r.sess, "hello")
	if state != "uncertain" || !strings.Contains(reason, "still in") {
		t.Fatalf("SendAgy = (%q, %q), want uncertain still in box", state, reason)
	}
}

func TestSendAgyUnknownEscRefused(t *testing.T) {
	r := newAgyTmuxRig(t, agyBoxPane("\x1b[94m>\x1b[39m \x1b]8;;https://x\x07weird\x1b]8;;\x07"))
	state, _ := SendAgy(r.sess, "hello")
	if state != "failed" || strings.Contains(r.tmuxLog(), "send-keys") {
		t.Fatalf("SendAgy = %q, log:\n%s", state, r.tmuxLog())
	}
}

func TestSendAgyBoxWrapMatching(t *testing.T) {
	want := `Task AGY-RING: implement. Brief: /Users/example/repo/.horde/tasks/AGY-RING/brief.md The task goes on; a message from the lead: horde mail hm-0123456789ab from lead: run "horde mail read hm-0123456789ab" and do what it says`
	wrapped := []string{
		"Task AGY-RING: implement. Brief:",
		"/Users/example/repo/.horde/tasks/AGY-RING/brief.md The task goes",
		"on; a message from the lead: horde mail hm-0123456789ab from lead: run",
		`"horde mail read hm-0123456789ab" and do what it says`,
	}
	if !boxMatchesTyped(wrapped, want) {
		t.Fatalf("wrapped lines should match want")
	}
	if boxMatchesTyped(append([]string{"DRAFT " + wrapped[0]}, wrapped[1:]...), want) {
		t.Fatalf("merged draft must not match want")
	}
}

func TestSendAgyConcurrentLock(t *testing.T) {
	r := newAgyTmuxRig(t, agyBoxPane("\x1b[94m>\x1b[39m"))
	// Serialize two sends and verify log pairs send-keys -l immediately followed by Enter (with capture/mode between).
	var wg sync.WaitGroup
	errs := make(chan string, 2)
	for i := 1; i <= 2; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			msg := fmt.Sprintf("msg-%d", n)
			if st, why := SendAgy(r.sess, msg); st != "submitted" {
				errs <- fmt.Sprintf("%s: %s (%s)", msg, st, why)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	var ops []string
	for _, line := range strings.Split(r.tmuxLog(), "\n") {
		if strings.Contains(line, "send-keys -l") {
			ops = append(ops, "L")
		} else if strings.Contains(line, "send-keys") && strings.Contains(line, "Enter") {
			ops = append(ops, "E")
		}
	}
	if strings.Join(ops, "") != "LELE" {
		t.Fatalf("interleaved send-keys sequence %q, want LELE\nlog:\n%s", strings.Join(ops, ""), r.tmuxLog())
	}
}
