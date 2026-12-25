package deck

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

const agyTestBar = "repo │ main │ Gemini Helium (High) │ 0%q"

type agyRig struct {
	t    *testing.T
	dir  string
	sess DeckSession
}

// newAgyRig: an agent-deck that fails every session send, and a pane. A test that waits for nothing keeps the real
// waits; short() is for one that must see them run out.
func newAgyRig(t *testing.T, pane string) *agyRig {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), `#!/bin/sh
[ "$1" = -p ] && shift 2
case "$1" in
profile) echo '{"default_profile":"personal","profiles":[{"name":"personal"}]}' ;;
list) echo '[{"id":"agy-1","title":"T1","tool":"antigravity","status":"waiting","status_source":"live","tmux_session":"tm-1"}]' ;;
*) echo "agent-deck $1 $2 must not be called" >&2; exit 99 ;;
esac
`)
	testkit.FakeAgyTmux(t, bin, dir, pane)
	t.Setenv("HORDE_HOME", filepath.Join(dir, "horde"))
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return &agyRig{t, dir, DeckSession{ID: "agy-1", Profile: "personal", Tool: "antigravity"}}
}

func (r *agyRig) short() {
	old := AgyTiming
	AgyTiming.Wait, AgyTiming.Render, AgyTiming.Every = 100*time.Millisecond, 100*time.Millisecond, 10*time.Millisecond
	r.t.Cleanup(func() { AgyTiming = old })
}

func (r *agyRig) write(name, text string) { testkit.Write(r.t, filepath.Join(r.dir, name), text) }

func (r *agyRig) log(name string) string {
	data, _ := os.ReadFile(filepath.Join(r.dir, name))
	return string(data)
}

// want sends msg and checks the state, a part of the reason, and what was typed and entered.
func (r *agyRig) want(msg, state, reason, typed, enters string) {
	r.t.Helper()
	got, why := SendAgy(r.sess, msg)
	if strings.Contains(why, "DRAFT") {
		r.t.Errorf("somebody's text in the reason %q", why)
	}
	if got != state || !strings.Contains(why, reason) || (reason == "") != (why == "") {
		r.t.Errorf("SendAgy = %q, %q; want %q, %q", got, why, state, reason)
	}
	if got := r.log("typed.log"); got != typed {
		r.t.Errorf("typed %q, want %q", got, typed)
	}
	if got := r.log("enter.log"); got != enters {
		r.t.Errorf("keys %q, want %q", got, enters)
	}
}

const agyPlaceholder = "\x1b[90mAuto mode: edits & safe commands auto-approved (shift+tab to cycle)\x1b[39m"

const agyKeysHint = "  \x1b[1m\x1b[94m↑/↓\x1b[0m\x1b[90m Navigate · \x1b[1m\x1b[94menter\x1b[0m\x1b[90m Select"

// agyUnder is pane with more lines between the box and the status bar.
func agyUnder(pane, below string) string {
	return strings.Replace(pane, "\x1b[39m"+agyTestBar, "\x1b[39m"+below+"\n"+agyTestBar, 1)
}

func TestSendAgyTypesIntoAnEmptyBox(t *testing.T) {
	for name, pane := range map[string]string{
		"empty":               testkit.AgyPane("", agyTestBar),
		"placeholder":         testkit.AgyPane(agyPlaceholder, agyTestBar),
		"wrapped placeholder": testkit.AgyPane("\x1b[90mAuto mode: edits & safe\ncommands auto-approved\x1b[39m", agyTestBar),
		"queued line above":   "⣽ Working...\n\x1b[90m▸ earlier (alt+m to send immediately)\x1b[39m\n" + testkit.AgyPane("", agyTestBar),
		// what agy 1.6.2 draws while a background task runs
		"background task": agyUnder(testkit.AgyPane("", agyTestBar), "  ● [16:48:15] python3 waiter.py running\n\x1b[90m"+strings.Repeat("─", 80)+"\n\x1b[39m  press esc again to rewind"),
	} {
		t.Run(name, func(t *testing.T) {
			newAgyRig(t, pane).want("one\n\ntwo  three\n", "submitted", "", "one two three\n", "Enter\n")
		})
	}
}

func TestSendAgyLeavesADraft(t *testing.T) {
	for name, pane := range map[string]string{
		"plain":            testkit.AgyPane("my draft", agyTestBar),
		"second line":      testkit.AgyPane("\nsecond", agyTestBar),
		"command":          testkit.AgyPane("\x1b[94m/model\x1b[39m", agyTestBar),
		"with completions": agyUnder(testkit.AgyPane("/mo", agyTestBar), agyKeysHint+" · tab Complete"),
	} {
		t.Run(name, func(t *testing.T) {
			r := newAgyRig(t, pane)
			r.want("hello", "failed", AgyDraft, "", "")
			if r.log("pane.txt") != pane {
				t.Error("the draft changed")
			}
		})
	}
}

func TestSendAgyNoBoxNoKey(t *testing.T) {
	empty := testkit.AgyPane("", agyTestBar)
	for name, c := range map[string]struct{ pane, mode, reason string }{
		"trust question": {"Do you trust the contents of this project?\n\n\x1b[94m> Yes, I trust this folder\x1b[39m\n  No, exit\n\n" + agyKeysHint + "\n" + agyTestBar + "\n", "0", "no input box"},
		// agy keeps the empty box above an open picker (seen live 2026-12-25)
		"model picker":   {agyUnder(empty, "Switch Model\n\n  Search:\n          \x1b[90m"+strings.Repeat("─", 20)+"\x1b[39m\n> Gemini Helium\n\nKeyboard: ↑/↓ Navigate  enter Select"), "0", "a menu is open"},
		"long dialog":    {agyUnder(empty, "Title\n\nYes\nNo\n"), "0", "something is open"},
		"tmux mode":      {empty, "1", "tmux mode"},
		"unknown escape": {testkit.AgyPane("\x1b]8;;https://x\x07link\x1b]8;;\x07", agyTestBar), "0", "cannot be read"},
		"starting":       {"", "0", "no input box"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAgyRig(t, c.pane)
			r.short()
			r.write("mode.txt", c.mode)
			r.want("hello", "failed", c.reason, "", "")
		})
	}
}

// A session still starting gets its line once the box is there; SendAgyNow does not wait.
func TestSendAgyWaitsForTheBox(t *testing.T) {
	r := newAgyRig(t, "")
	if state, why := SendAgyNow(r.sess, "hello"); state != "failed" || !strings.Contains(why, "no input box") {
		t.Errorf("SendAgyNow = %q, %q", state, why)
	}
	time.AfterFunc(300*time.Millisecond, func() {
		_ = os.WriteFile(filepath.Join(r.dir, "pane.txt"), []byte(testkit.AgyPane("", agyTestBar)), 0o644)
	})
	r.want("hello", "submitted", "", "hello\n", "Enter\n")
}

func TestSendAgyNoEnterWhenTheScreenChanged(t *testing.T) {
	for name, c := range map[string]struct{ typed, reason string }{
		"draft before it": {`box "DRAFT $text"`, "holds other text"},
		"draft after it":  {`box "$text DRAFT"`, "holds other text"},
		"swallowed":       {`box ""`, "did not appear"},
		"dialog":          {`echo "Allow? Yes No" > "$d/pane.txt"`, "no input box"},
		"menu under it":   {`printf '↑/↓ Navigate\nbar\n' >> "$d/pane.txt"`, "a menu is open"},
		"tmux mode":       {`echo 1 > "$d/mode.txt"`, "tmux mode"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAgyRig(t, testkit.AgyPane("", agyTestBar))
			r.short()
			r.write("typed.sh", c.typed)
			r.want("hello", "uncertain", c.reason, "hello\n", "")
		})
	}
}

func TestSendAgyStillInTheBox(t *testing.T) {
	r := newAgyRig(t, testkit.AgyPane("", agyTestBar))
	r.short()
	r.write("keep", "")
	r.want("hello", "uncertain", "still stands", "hello\n", "Enter\n")
}

// Somebody typed on behind (or before) a line that did not take its Enter: it is still not sent.
func TestSendAgyStillInTheBoxWithMoreText(t *testing.T) {
	for name, box := range map[string]string{"after": "hello there DRAFT", "before": "DRAFT hello there", "wrapped": "hello\nthere DRAFT"} {
		t.Run(name, func(t *testing.T) {
			r := newAgyRig(t, testkit.AgyPane("", agyTestBar))
			r.short()
			r.write("after.txt", testkit.AgyPane(box, agyTestBar))
			r.write("enter.sh", `cp "$d/after.txt" "$d/pane.txt"`)
			r.want("hello there", "uncertain", "still stands", "hello there\n", "Enter\n")
		})
	}
	t.Run("only a new draft", func(t *testing.T) {
		r := newAgyRig(t, testkit.AgyPane("", agyTestBar))
		r.write("after.txt", testkit.AgyPane("DRAFT", agyTestBar))
		r.write("enter.sh", `cp "$d/after.txt" "$d/pane.txt"`)
		r.want("hello there", "submitted", "", "hello there\n", "Enter\n")
	})
}

// horde's own line that got no Enter is no draft: the same send only enters it, another one submits it first.
func TestSendAgyOwnLineLeftInTheBox(t *testing.T) {
	left := func(t *testing.T) *agyRig {
		r := newAgyRig(t, testkit.AgyPane("", agyTestBar))
		r.short()
		r.write("typed.sh", `echo 1 > "$d/mode.txt"`)
		r.want("first", "uncertain", "tmux mode", "first\n", "")
		r.write("typed.sh", "")
		r.write("mode.txt", "0")
		AgyTiming.Render = 5 * time.Second // short() puts it back
		return r
	}
	t.Run("same line", func(t *testing.T) { left(t).want("first", "submitted", "", "first\n", "Enter\n") })
	t.Run("another line", func(t *testing.T) {
		left(t).want("second", "submitted", "", "first\nsecond\n", "Enter\nEnter\n")
	})
	t.Run("edited since", func(t *testing.T) {
		r := left(t)
		r.write("pane.txt", testkit.AgyPane("first and more", agyTestBar))
		r.want("first", "failed", AgyDraft, "first\n", "")
	})
	t.Run("a command is entered only by its repeat", func(t *testing.T) {
		r := newAgyRig(t, testkit.AgyPane("", agyTestBar))
		r.short()
		r.write("typed.sh", `echo 1 > "$d/mode.txt"`)
		r.want("/model x", "uncertain", "tmux mode", "/model x\n", "")
		r.write("typed.sh", "")
		r.write("mode.txt", "0")
		AgyTiming.Render = 5 * time.Second
		r.want("a letter", "failed", "horde's own /model x", "/model x\n", "")
		r.want("/model x", "submitted", "", "/model x\n", "Enter\n")
	})
	t.Run("queued, then put back by an Esc", func(t *testing.T) {
		r := left(t)
		r.want("first", "submitted", "", "first\n", "Enter\n")
		r.write("pane.txt", testkit.AgyPane("first", agyTestBar))
		r.want("second", "submitted", "", "first\nsecond\n", "Enter\nEnter\nEnter\n")
	})
}

// A dialog that comes with the Enter may have eaten it and hides the box: not submitted.
func TestSendAgyDialogAfterEnter(t *testing.T) {
	r := newAgyRig(t, testkit.AgyPane("", agyTestBar))
	r.short()
	r.write("enter.sh", `echo "Allow? Yes No" > "$d/pane.txt"`)
	r.want("hello", "uncertain", "after Enter: no input box", "hello\n", "Enter\n")
}

func TestSendAgyCommandPassesItsCompletions(t *testing.T) {
	r := newAgyRig(t, testkit.AgyPane("", agyTestBar))
	r.write("typed.sh", `printf '\033[94m> Gemini Helium (Low)\n\n  ↑/↓ Navigate · enter Select · tab Complete\nbar\n' >> "$d/pane.txt"`)
	r.want("/model gemini-helium-low", "submitted", "", "/model gemini-helium-low\n", "Enter\n")
}

func TestSendAgyTmuxFails(t *testing.T) {
	r := newAgyRig(t, testkit.AgyPane("", agyTestBar))
	r.write("type.fail", "can't find pane")
	r.want("hello", "failed", "can't find pane", "", "")
	none := r.sess
	none.ID = "gone"
	if state, why := SendAgy(none, "x"); state != "failed" || !strings.Contains(why, "no tmux session") {
		t.Errorf("%q %q", state, why)
	}
}

// How agy wraps in a pane of 70 columns: at spaces, and a long word at any place (seen live 2026-12-25).
func TestAgyBoxHoldsWrappedLine(t *testing.T) {
	line := `Task R1: implement. Brief: /home/me/projects/horde/.horde/tasks/R1/scratch/repo/.horde/tasks/R1/brief.md The task goes on; a message from the lead: horde mail hm-0123456789ab from lead: run "horde mail read hm-0123456789ab" and do what it says`
	wrapped := "Task R1: implement. Brief:\n/home/me/projects/horde/.horde/tasks/R1/scratch/repo/\n.horde/tasks/R1/brief.md The task goes on; a message from the\nlead: horde mail hm-0123456789ab from lead: run \"horde mail read\nhm-0123456789ab\" and do what it says"
	for text, want := range map[string]bool{
		wrapped: true, "x " + wrapped: false, wrapped + "\nmore": false, strings.Replace(wrapped, "The task", "The tasks", 1): false,
	} {
		if box := parseAgyBox(testkit.AgyPane(text, agyTestBar), false); box.why != "" || box.holds(line) != want {
			t.Errorf("holds = %v (%s), want %v: %q", !want, box.why, want, text)
		}
	}
}

func TestSendAgyOneAtATime(t *testing.T) {
	r := newAgyRig(t, testkit.AgyPane("", agyTestBar))
	var wg sync.WaitGroup
	for _, msg := range []string{"one", "two", "three"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if state, why := SendAgy(r.sess, msg); state != "submitted" {
				t.Errorf("%s: %s (%s)", msg, state, why)
			}
		}()
	}
	wg.Wait()
	var keys string
	for _, l := range strings.Split(r.log("tmux.log"), "\n") {
		if strings.HasPrefix(l, "send-keys -l") {
			keys += "t"
		} else if strings.HasPrefix(l, "send-keys") {
			keys += "E"
		}
	}
	if keys != "tEtEtE" {
		t.Errorf("keys %q", keys)
	}

	old := AgyTiming
	AgyTiming.Lock = 50 * time.Millisecond
	defer func() { AgyTiming = old }()
	held, err := lockAgy("tm-1")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if state, why := SendAgy(r.sess, "four"); state != "failed" || !strings.Contains(why, "another send") {
		t.Errorf("%q %q", state, why)
	}
}
