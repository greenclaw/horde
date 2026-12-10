package watch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"horde/internal/testkit"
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
