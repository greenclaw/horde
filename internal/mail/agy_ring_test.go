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

const agyBar = "repo │ main │ Gemini Helium (High) │ 0%q"

// agyMailEnv: an Antigravity session with text in its input box, under an agent-deck that fails every session send.
func agyMailEnv(t *testing.T, text string) (testEnv, deck.DeckSession) {
	t.Helper()
	e := setupEnv(t)
	t.Setenv("FAKE_SEND_FAIL", "1")
	e.writeRows(t, `[{"id":"agy-1","title":"exec","tool":"antigravity","status":"idle","status_source":"live","tmux_session":"tm-1"}]`)
	testkit.FakeAgyTmux(t, filepath.Join(filepath.Dir(e.fakeDir), "bin"), e.fakeDir, testkit.AgyPane(text, agyBar))
	return e, deck.DeckSession{ID: "agy-1", Profile: "personal", Tool: "antigravity"}
}

func shortAgyWaits(t *testing.T) {
	old := deck.AgyTiming
	deck.AgyTiming.Wait, deck.AgyTiming.Render, deck.AgyTiming.Every = 50*time.Millisecond, 50*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { deck.AgyTiming = old })
}

func (e testEnv) typed(t *testing.T) []string {
	data, _ := os.ReadFile(filepath.Join(e.fakeDir, "typed.log"))
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (e testEnv) setBox(t *testing.T, text string) {
	testkit.Write(t, filepath.Join(e.fakeDir, "pane.txt"), testkit.AgyPane(text, agyBar))
}

func wantState(t *testing.T, id, state, reason string) {
	t.Helper()
	if st, err := Status("personal", id); err != nil || st.State != state || !strings.Contains(st.Reason, reason) {
		t.Fatalf("Status = %+v, %v; want %s %q", st, err, state, reason)
	}
}

func TestAgyLetterTypedThenLandedWhenRead(t *testing.T) {
	e, target := agyMailEnv(t, "")
	id, err := SendWithOptions(target, "body text", "", SendOptions{Sender: "lead", Direct: true, LinePrefix: "Task T1: implement. Brief: /b.md\n\nGoes on:\n\n"})
	if err != nil {
		t.Fatal(err)
	}
	want := "Task T1: implement. Brief: /b.md Goes on: horde mail " + id + " from lead: run \"horde mail read " + id + "\" and do what it says"
	if got := e.typed(t); len(got) != 1 || got[0] != want {
		t.Fatalf("typed %q, want %q", got, want)
	}
	wantState(t, id, "submitted", "")
	t.Setenv("AGENTDECK_INSTANCE_ID", "agy-1")
	var out, errb bytes.Buffer
	if code := RunMail([]string{"read", id}, &out, &errb); code != 0 || !strings.Contains(out.String(), "body text") {
		t.Fatalf("read: %d %q %q", code, out.String(), errb.String())
	}
	wantState(t, id, "landed", "")
}

func live(string, string) bool { return true }

func noSay(string, ...any) {}

func TestRingFailedAgyAfterADraft(t *testing.T) {
	e, target := agyMailEnv(t, "my draft")
	send := func(text string) string {
		id, err := SendWithOptions(target, text, "", SendOptions{Sender: "lead", Direct: true})
		if err == nil || err.Error() != "failed: "+deck.AgyDraft {
			t.Fatalf("err = %v", err)
		}
		return id
	}
	one, two := send("one"), send("two")
	for range 3 {
		RingFailedAgy(live, noSay)
	}
	wantState(t, one, "failed", deck.AgyDraft)
	if l, _, _ := findLetter(one); len(l.Rung) != 1 {
		t.Errorf("a standing draft grows the letter: %+v", l.Rung)
	}
	if got := e.typed(t); got[0] != "" {
		t.Fatalf("typed %q over the draft", got)
	}

	e.setBox(t, "")
	RingFailedAgy(func(string, string) bool { return false }, noSay)
	wantState(t, one, "failed", "") // the session is not live
	RingFailedAgy(live, noSay)
	RingFailedAgy(live, noSay) // submitted ones are left alone
	wantState(t, one, "submitted", "")
	wantState(t, two, "submitted", "")
	if got := e.typed(t); len(got) != 2 {
		t.Errorf("typed %q, want each letter once", got)
	}
}

// A line that got no Enter waits in the box; the next ring only enters it.
func TestRingFailedAgyEntersItsOwnLine(t *testing.T) {
	e, target := agyMailEnv(t, "")
	shortAgyWaits(t)
	testkit.Write(t, filepath.Join(e.fakeDir, "typed.sh"), `echo 1 > "$d/mode.txt"`)
	id, err := SendWithOptions(target, "one", "", SendOptions{Sender: "lead", Direct: true})
	if err == nil {
		t.Fatal("no error")
	}
	wantState(t, id, "uncertain", "tmux mode")
	testkit.Write(t, filepath.Join(e.fakeDir, "mode.txt"), "0")
	deck.AgyTiming.Render = 5 * time.Second // shortAgyWaits puts it back
	RingFailedAgy(live, noSay)
	wantState(t, id, "submitted", "")
	if got := e.typed(t); len(got) != 1 {
		t.Errorf("typed %q, want once", got)
	}
}

// A watch tick during a ring by hand of the same failed letter leaves it alone.
func TestRingFailedAgyDuringAnotherRing(t *testing.T) {
	e, target := agyMailEnv(t, "my draft")
	id, err := SendWithOptions(target, "one", "", SendOptions{Sender: "lead", Direct: true})
	if err == nil {
		t.Fatal("no error for a draft")
	}
	e.setBox(t, "")
	testkit.Write(t, filepath.Join(e.fakeDir, "enter.sh"), `while [ ! -f "$d/go" ]; do sleep 0.02; done`)
	done := make(chan error, 1)
	go func() { _, err := Ring(id); done <- err }()
	for deadline := time.Now().Add(20 * time.Second); e.typed(t)[0] == ""; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the ring by hand typed nothing")
		}
	}
	time.AfterFunc(500*time.Millisecond, func() { _ = os.WriteFile(filepath.Join(e.fakeDir, "go"), nil, 0o644) })
	RingFailedAgy(live, noSay)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantState(t, id, "submitted", "")
	if got := e.typed(t); len(got) != 1 {
		t.Errorf("typed %q, want once", got)
	}
}

// A send that was cut off before its ring was recorded leaves a letter nobody rang.
func TestRingFailedAgyNeverRung(t *testing.T) {
	_, target := agyMailEnv(t, "")
	l, err := Store(target, "one", "", SendOptions{Sender: "lead", Direct: true})
	if err != nil {
		t.Fatal(err)
	}
	RingFailedAgy(live, noSay) // its send may be waiting for the box
	wantState(t, l.ID, "queued", "")
	Now = func() time.Time { return time.Now().Add(3 * time.Minute) }
	t.Cleanup(func() { Now = time.Now })
	RingFailedAgy(live, noSay)
	wantState(t, l.ID, "submitted", "")
}

func TestUncertainAgyRingKeepsTheLetter(t *testing.T) {
	e, target := agyMailEnv(t, "")
	shortAgyWaits(t)
	testkit.Write(t, filepath.Join(e.fakeDir, "keep"), "")
	id, err := SendWithOptions(target, "agy order", "", SendOptions{Sender: "lead", Direct: true})
	if err == nil {
		t.Fatal("no error for a line that still stands in the box")
	}
	wantState(t, id, "uncertain", "still stands")
	if l, _, err := findLetter(id); err != nil || l.Text != "agy order" {
		t.Fatalf("letter %+v, %v", l, err)
	}
}
