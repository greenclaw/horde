package executor

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/testkit"
)

// statusRig is a menuRig whose fake agent-deck answers send-status with first.json of the fake
// dir, once, then with status.json.
func statusRig(t *testing.T, first string) *menuRig {
	t.Helper()
	r := newMenuRig(t, "", "")
	SendPollLimit = time.Minute // newMenuRig restores it
	bin := filepath.Join(filepath.Dir(r.fake), "bin", "agent-deck")
	const fixed = `"session send-status") echo '{"state":"landed"}' ;;`
	text := testkit.Read(t, bin)
	if !strings.Contains(text, fixed) {
		t.Fatal("fixture: no send-status answer to replace")
	}
	text = strings.Replace(text, testkit.FakeMailMark("true"), "", 1)
	testkit.Executable(t, bin, strings.Replace(text, fixed, `"session send-status") if [ -f "$FAKE/first.json" ]; then cat "$FAKE/first.json"; rm "$FAKE/first.json"; else cat "$FAKE/status.json"; fi ;;`, 1))
	// These tests cover the direct agent-deck polling loop (launch.txt, which bypasses the mailbox).
	testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), testkit.Read(t, r.msg))
	tr := filepath.Join(r.fake, "transcript.jsonl")
	testkit.Write(t, tr, "")
	r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "waiting", "status_source": "live", "tmux_session": "tm-1", "model": "opus", "transcript_path": tr})
	r.answer(first)
	return r
}

func (r *menuRig) answer(status string) {
	testkit.Write(r.t, filepath.Join(r.fake, "status.json"), status)
}

func rowTime(t *testing.T, row SendRow) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, row.At)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// A row is dated by the moment the message was in front of the executor, not by the end of the proof wait (2026-12-20: an
// executor answered within the wait and its claim read as older than the round). The typing is held back first, so a
// date at the start of the attempt (agent-deck's sent_at) is told apart too.
func TestSendRowDatedByArrival(t *testing.T) {
	for name, c := range map[string]struct {
		code                  int
		arrived, done, result string // the answers from the arrival on (A) and at the verdict; S is the start
	}{
		"submitted, not proven": {1, `{"state":"submitted","sent_at":"S"}`, `{"state":"submitted","settled":true,"reason":"not seen","sent_at":"S"}`, "submitted: not seen"},
		"landed":                {0, `{"state":"typed","sent_at":"S"}`, `{"state":"landed","sent_at":"S","landed_at":"A"}`, "landed"},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			fill := func(s string, at time.Time) string {
				return strings.NewReplacer(`"S"`, `"`+start.UTC().Format(time.RFC3339Nano)+`"`, `"A"`, `"`+at.UTC().Format(time.RFC3339Nano)+`"`).Replace(s)
			}
			r := statusRig(t, fill(`{"state":"typing","sent_at":"S"}`, start))
			var arrived, verdict time.Time
			done := make(chan struct{})
			go func() {
				defer close(done)
				time.Sleep(1500 * time.Millisecond)
				arrived = time.Now()
				r.answer(fill(c.arrived, arrived))
				time.Sleep(3 * time.Second)
				verdict = time.Now()
				r.answer(fill(c.done, arrived))
			}()
			code, errOut := r.send(r.taskDir, r.msg)
			<-done
			row := r.lastRow()
			if code != c.code || row.Result != c.result {
				t.Fatalf("exit %d, row %+v: %q", code, row, errOut)
			}
			if at := rowTime(t, row); at.Before(arrived.Truncate(time.Second)) || at.After(verdict.Add(-time.Second)) {
				t.Errorf("row dated %s; start %s, arrived %s, verdict %s", at, start, arrived, verdict)
			}
		})
	}
}

// Every other answer gives no arrival time, so the row keeps the date of the verdict: a message that may still wait must
// never get an early date.
func TestSendWithoutAnArrivalTime(t *testing.T) {
	const old = `"sent_at":"2026-12-01T00:00:00Z"`
	for name, c := range map[string]struct{ first, last, result string }{
		"landed without a time":            {`{"state":"submitted"}`, `{"state":"landed",` + old + `}`, "landed"},
		"landed, unreadable time":          {`{"state":"typed"}`, `{"state":"landed","landed_at":"yesterday"}`, "landed"},
		"landed before the send was asked": {`{"state":"typed"}`, `{"state":"landed","landed_at":"2026-12-01T00:00:00Z"}`, "landed"},
		"typed, settled":                   {`{"state":"typed"}`, `{"state":"typed","settled":true,` + old + `}`, "typed"},
		"uncertain":                        {`{"state":"typing"}`, `{"state":"uncertain","reason":"no result",` + old + `}`, "uncertain: no result"},
		"submitted, then uncertain":        {`{"state":"submitted"}`, `{"state":"uncertain","reason":"no result"}`, "uncertain: no result"},
		"failed":                           {`{"state":"queued"}`, `{"state":"failed","reason":"gone",` + old + `}`, "failed: gone"},
		"settled when first seen":          {`{"state":"typing"}`, `{"state":"submitted","settled":true,` + old + `}`, "submitted"},
	} {
		t.Run(name, func(t *testing.T) {
			r := statusRig(t, c.last)
			testkit.Write(t, filepath.Join(r.fake, "first.json"), c.first)
			result, _, at, _ := sendDirectQueuedAndProve(deck.DeckSession{ID: "sess-1", Profile: "personal"}, "x")
			if result != c.result || !at.IsZero() {
				t.Errorf("result %q at %s", result, at)
			}
		})
	}
}

// A submission once seen is a fact, however the asking ends: the result is uncertain, the date is the submission's.
func TestSendSubmittedThenNoAnswer(t *testing.T) {
	for name, last := range map[string]string{
		"still submitted at the limit": `{"state":"submitted"}`,
		"unreadable until the limit":   "{}",
		"unknown id":                   "", // the fake exits 2
	} {
		t.Run(name, func(t *testing.T) {
			r := statusRig(t, last)
			testkit.Write(t, filepath.Join(r.fake, "first.json"), `{"state":"submitted"}`)
			if last == "" {
				bin := filepath.Join(filepath.Dir(r.fake), "bin", "agent-deck")
				testkit.Executable(t, bin, strings.Replace(testkit.Read(t, bin), `cat "$FAKE/status.json"; fi`, "exit 2; fi", 1))
			}
			SendPollLimit = 2500 * time.Millisecond
			start := time.Now()
			result, _, at, proven := sendDirectQueuedAndProve(deck.DeckSession{ID: "sess-1", Profile: "personal"}, "x")
			if proven || !strings.HasPrefix(result, "uncertain: ") || at.Before(start) || at.After(start.Add(2*time.Second)) {
				t.Errorf("result %q at %s, start %s", result, at, start)
			}
		})
	}
}

// A harness whose transcript keeps whole seconds can land a message "before" the sub-second moment it was asked for.
func TestSendLandedInWholeSeconds(t *testing.T) {
	landed := time.Now().UTC().Truncate(time.Second)
	if time.Since(landed) > 500*time.Millisecond { // the send must be asked for within the same second
		landed = landed.Add(time.Second)
		time.Sleep(time.Until(landed.Add(50 * time.Millisecond)))
	}
	statusRig(t, `{"state":"landed","landed_at":"`+landed.Format(time.RFC3339)+`"}`)
	asked := time.Now()
	if _, _, at, _ := sendDirectQueuedAndProve(deck.DeckSession{ID: "sess-1", Profile: "personal"}, "x"); !at.Equal(landed) && asked.Truncate(time.Second).Equal(landed) {
		t.Errorf("dated %s, want %s", at, landed)
	}
}
