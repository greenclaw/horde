package watch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

const stallText = "waits on a prompt"

// stallRig: a lead and its Claude executor CC1, whose transcript is the fixture with every {{AT}} set to age ago.
func stallRig(t *testing.T, fixture string, age time.Duration) (*deckRig, string) {
	t.Helper()
	r, _, wt := claudeChildRig(t, "claude")
	tr := filepath.Join(t.TempDir(), "cc-sess-1.jsonl")
	at := time.Now().Add(-age).UTC().Format(time.RFC3339Nano)
	testkit.Write(t, tr, strings.ReplaceAll(testkit.Read(t, filepath.Join("testdata", fixture)), "{{AT}}", at))
	r.transcript(wt, "waiting", tr)
	return r, tr
}

func TestWatchStallNoticeOncePerToolUse(t *testing.T) {
	r, tr := stallRig(t, "stall-bash.jsonl", 6*time.Minute)
	r.tick()
	lead := r.sent("lead-1")
	if strings.Count(lead, stallText) != 1 || !strings.Contains(lead, "executor CC1 waits on a prompt for 6 min: Bash git stash drop stash@{0}; open its session and answer") {
		t.Fatalf("want one stall notice, lead got:\n%s", lead)
	}
	r.tick()
	if n := strings.Count(r.sent("lead-1"), stallText); n != 1 {
		t.Fatalf("the same tool_use was noticed %d times:\n%s", n, r.sent("lead-1"))
	}
	// answered, then a new tool_use stalls: a new notice
	at := time.Now().Add(-7 * time.Minute).UTC().Format(time.RFC3339Nano)
	testkit.Write(t, tr, testkit.Read(t, tr)+
		`{"type":"user","isSidechain":false,"timestamp":"`+at+`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_stash","content":"ok"}]}}`+"\n"+
		`{"type":"assistant","isSidechain":false,"timestamp":"`+at+`","message":{"id":"msg_03","role":"assistant","content":[{"type":"tool_use","id":"toolu_restore","name":"Edit","input":{"file_path":"/tree/x.go","old_string":"a","new_string":"b"}}]}}`+"\n")
	r.tick()
	if lead := r.sent("lead-1"); strings.Count(lead, stallText) != 2 || !strings.Contains(lead, "for 7 min: Edit /tree/x.go;") {
		t.Fatalf("no notice for the new tool_use:\n%s", lead)
	}
}

func TestWatchStallLeavesOthersAlone(t *testing.T) {
	cases := map[string]struct {
		fixture string
		age     time.Duration
	}{
		"answered":          {"stall-answered.jsonl", 6 * time.Minute},
		"poll pending":      {"stall-poll.jsonl", 30 * time.Minute},
		"task pending":      {"stall-task.jsonl", 30 * time.Minute},
		"long bash timeout": {"stall-long-bash.jsonl", 6 * time.Minute},
		"three minutes old": {"stall-bash.jsonl", 3 * time.Minute},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r, _ := stallRig(t, c.fixture, c.age)
			r.tick()
			r.tick()
			if strings.Contains(r.sent("lead-1"), stallText) {
				t.Fatalf("false stall notice:\n%s", r.sent("lead-1"))
			}
		})
	}
}

// A stopped session waits on nothing: no notice, although its transcript ends on an unanswered tool_use.
func TestWatchStallStoppedSessionIsNoStall(t *testing.T) {
	r, tr := stallRig(t, "stall-bash.jsonl", 6*time.Minute)
	r.transcript(filepath.Join(filepath.Dir(r.main), "feature-task-CC1"), "stopped", tr)
	r.tick()
	if strings.Contains(r.sent("lead-1"), stallText) {
		t.Fatalf("notice for a stopped session:\n%s", r.sent("lead-1"))
	}
}

// A status flap after the notice (starting for one tick) does not drop the delivered offer: no second notice.
func TestWatchStallStatusFlapSendsNoSecondNotice(t *testing.T) {
	r, tr := stallRig(t, "stall-bash.jsonl", 6*time.Minute)
	wt := filepath.Join(filepath.Dir(r.main), "feature-task-CC1")
	r.tick()
	r.transcript(wt, "starting", tr)
	r.tick()
	r.transcript(wt, "waiting", tr)
	r.tick()
	if n := strings.Count(r.sent("lead-1"), stallText); n != 1 {
		t.Fatalf("want one notice, got %d:\n%s", n, r.sent("lead-1"))
	}
}

// A malformed timestamp on an answered tool_use does not hide a later stall.
func TestWatchStallBadTimestampOfAnAnsweredCall(t *testing.T) {
	r, tr := stallRig(t, "stall-bash.jsonl", 6*time.Minute)
	answered := `{"type":"assistant","isSidechain":false,"timestamp":"not a time","message":{"id":"msg_00","role":"assistant","content":[{"type":"tool_use","id":"toolu_old","name":"Bash","input":{"command":"ls"}}]}}` + "\n" +
		`{"type":"user","isSidechain":false,"timestamp":"not a time","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_old","content":"ok"}]}}` + "\n"
	testkit.Write(t, tr, answered+testkit.Read(t, tr))
	out := r.tick()
	if strings.Count(r.sent("lead-1"), stallText) != 1 || strings.Contains(out, "stall check") {
		t.Fatalf("tick:\n%s\nlead:\n%s", out, r.sent("lead-1"))
	}
}

func TestWatchStallUnreadableTranscriptWarns(t *testing.T) {
	r, tr := stallRig(t, "stall-bash.jsonl", 6*time.Minute)
	if err := os.Remove(tr); err != nil {
		t.Fatal(err)
	}
	out := r.tick()
	if !strings.Contains(out, "CC1: stall check:") || strings.Contains(r.sent("lead-1"), stallText) {
		t.Fatalf("tick:\n%s\nlead:\n%s", out, r.sent("lead-1"))
	}
}

const menuText = "(agent-deck shows an interactive menu)"

// menu: the executor row of stallRig with agent-deck's substate and waiting_since.
func (r *deckRig) menu(tr, substate, since string) {
	r.t.Helper()
	rows := []map[string]string{
		{"id": "lead-1", "path": r.main, "status": "waiting", "status_source": "live", "tmux_session": "ad_lead-1"},
		{"id": "exec-cc", "path": filepath.Join(filepath.Dir(r.main), "feature-task-CC1"), "status": "waiting", "status_source": "live",
			"tmux_session": "ad_exec-cc", "tool": "claude", "transcript_path": tr, "substate": substate, "waiting_since": since},
	}
	b, err := json.Marshal(rows)
	if err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(r.fake, "profile.personal.json"), string(b))
}

func ago(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339Nano) }

// The REPL answered "(dispatched #24)" at once while its Bash waits on a prompt: only agent-deck's menu shows it.
func TestWatchStallMenuNoticeOncePerEpisode(t *testing.T) {
	r, tr := stallRig(t, "stall-repl-dispatched.jsonl", 6*time.Minute)
	since := ago(6 * time.Minute)
	r.menu(tr, "interactive-menu", since)
	r.tick()
	lead := r.sent("lead-1")
	if strings.Count(lead, stallText) != 1 || !strings.Contains(lead, "executor CC1 waits on a prompt for 6 min "+menuText+"; read it: horde menu ") || !strings.Contains(lead, filepath.Join(".horde", "tasks", "CC1")) {
		t.Fatalf("want one menu notice, lead got:\n%s", lead)
	}
	r.tick()
	if n := strings.Count(r.sent("lead-1"), stallText); n != 1 {
		t.Fatalf("the same menu was noticed %d times:\n%s", n, r.sent("lead-1"))
	}
	r.menu(tr, "interactive-menu", ago(7*time.Minute+30*time.Second))
	r.tick()
	if lead := r.sent("lead-1"); strings.Count(lead, menuText) != 2 || !strings.Contains(lead, "for 7 min "+menuText) {
		t.Fatalf("no notice for the new menu episode:\n%s", lead)
	}
}

func TestWatchStallMenuLeavesOthersAlone(t *testing.T) {
	cases := map[string]struct{ substate, since string }{
		"three minutes old": {"interactive-menu", ago(3 * time.Minute)},
		"other substate":    {"thinking", ago(30 * time.Minute)},
		"no waiting_since":  {"interactive-menu", ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r, tr := stallRig(t, "stall-repl-dispatched.jsonl", 30*time.Minute)
			r.menu(tr, c.substate, c.since)
			r.tick()
			r.tick()
			if strings.Contains(r.sent("lead-1"), stallText) {
				t.Fatalf("false menu notice:\n%s", r.sent("lead-1"))
			}
		})
	}
}

// Without the menu signal the transcript check runs as before; an unparseable waiting_since is warned.
func TestWatchStallMenuFallsBackToTranscript(t *testing.T) {
	for name, since := range map[string]string{"empty substate": "", "unparseable waiting_since": "yesterday"} {
		t.Run(name, func(t *testing.T) {
			r, tr := stallRig(t, "stall-bash.jsonl", 6*time.Minute)
			substate := ""
			if since != "" {
				substate = "interactive-menu"
			}
			r.menu(tr, substate, since)
			out := r.tick()
			lead := r.sent("lead-1")
			if strings.Count(lead, stallText) != 1 || !strings.Contains(lead, "for 6 min: Bash git stash drop") || strings.Contains(lead, menuText) {
				t.Fatalf("want the transcript notice, lead got:\n%s", lead)
			}
			if warned := strings.Contains(out, "CC1: stall check: waiting_since"); warned != (since != "") {
				t.Fatalf("warn line %v, tick:\n%s", warned, out)
			}
		})
	}
}

// Both signals: one notice, the menu one.
func TestWatchStallMenuAndTranscriptSendOneNotice(t *testing.T) {
	r, tr := stallRig(t, "stall-bash.jsonl", 6*time.Minute)
	r.menu(tr, "interactive-menu", ago(6*time.Minute))
	r.tick()
	r.tick()
	if lead := r.sent("lead-1"); strings.Count(lead, stallText) != 1 || !strings.Contains(lead, menuText) {
		t.Fatalf("want exactly the menu notice, lead got:\n%s", lead)
	}
}

// A transcript stall noticed before the menu turns 5 min old, the menu, then the menu gone with the call still
// pending: one notice for the one prompt.
func TestWatchStallMenuAfterTranscriptNoticeIsNoSecondNotice(t *testing.T) {
	r, tr := stallRig(t, "stall-bash.jsonl", 6*time.Minute)
	since := ago(2 * time.Minute)
	r.menu(tr, "interactive-menu", since)
	r.tick()
	if n := strings.Count(r.sent("lead-1"), stallText); n != 1 {
		t.Fatalf("want the transcript notice first, got %d:\n%s", n, r.sent("lead-1"))
	}
	r.menu(tr, "interactive-menu", ago(6*time.Minute))
	r.tick()
	r.menu(tr, "", "")
	r.tick()
	if n := strings.Count(r.sent("lead-1"), stallText); n != 1 {
		t.Fatalf("one prompt noticed %d times:\n%s", n, r.sent("lead-1"))
	}
}

// The menu notice first, then the substate drops (status running, no waiting_since) and returns with a new
// waiting_since while the same call is pending: one notice.
func TestWatchStallMenuFlapWithPendingCallSendsNoSecondNotice(t *testing.T) {
	r, tr := stallRig(t, "stall-bash.jsonl", 6*time.Minute)
	r.menu(tr, "interactive-menu", ago(6*time.Minute))
	r.tick()
	r.menu(tr, "running", "")
	r.tick()
	r.menu(tr, "interactive-menu", ago(6*time.Minute+10*time.Second))
	r.tick()
	if lead := r.sent("lead-1"); strings.Count(lead, stallText) != 1 || !strings.Contains(lead, menuText) {
		t.Fatalf("want one menu notice, lead got:\n%s", lead)
	}
}

// An unparseable waiting_since for one tick keeps the delivered menu notice: no second notice when it parses again.
func TestWatchStallMenuUnparseableTickKeepsTheNotice(t *testing.T) {
	r, tr := stallRig(t, "stall-repl-dispatched.jsonl", 6*time.Minute)
	since := ago(6 * time.Minute)
	r.menu(tr, "interactive-menu", since)
	r.tick()
	r.menu(tr, "interactive-menu", "yesterday")
	if out := r.tick(); !strings.Contains(out, "CC1: stall check: waiting_since") {
		t.Fatalf("no warn line:\n%s", out)
	}
	r.menu(tr, "interactive-menu", since)
	r.tick()
	if n := strings.Count(r.sent("lead-1"), stallText); n != 1 {
		t.Fatalf("want one notice, got %d:\n%s", n, r.sent("lead-1"))
	}
}
