package watch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

const lqLine = "Task LQ1: implement. Brief: /x/.horde/tasks/LQ1/brief.md"

// launchRig: a lead and a queued Claude executor exec-lq of task LQ1 whose worktree exists (wt "" leaves it out) and
// whose agent-deck status is status; horde launch left launch-queued.json. The transcript is empty until written.
func launchRig(t *testing.T, status string, withTree bool) (r *deckRig, dir, tr string) {
	t.Helper()
	r = newDeckRig(t)
	r.registerRepos(r.main)
	r.tick() // seed the empty repo
	wt := filepath.Join(filepath.Dir(r.main), "feature-task-LQ1")
	if withTree {
		wt = r.taskTree("feature/task/LQ1", "LQ1")
	}
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-lq", title: "LQ1", profile: "personal", path: wt, status: status, tool: "claude"},
	)
	tr = filepath.Join(t.TempDir(), "lq.jsonl")
	rows := []map[string]string{
		{"id": "lead-1", "path": r.main, "status": "waiting", "status_source": "live", "tmux_session": "ad_lead-1"},
		{"id": "exec-lq", "path": wt, "status": status, "status_source": "live", "tmux_session": "ad_exec-lq", "tool": "claude", "transcript_path": tr},
	}
	b, _ := json.Marshal(rows)
	testkit.Write(t, filepath.Join(r.fake, "profile.personal.json"), string(b))
	dir = r.writeBrief(r.main, "LQ1", "my-lead")
	testkit.Write(t, filepath.Join(dir, "launch.txt"), lqLine+"\n")
	testkit.Write(t, filepath.Join(dir, launchMarkerFile), `{"session":"exec-lq","title":"LQ1","profile":"personal","ts":"2026-12-14T08:00:00Z"}`)
	return r, dir, tr
}

func lqSends(r *deckRig) int { return strings.Count(r.sent("exec-lq"), lqLine) }

func lqMarker(t *testing.T, dir string) (launchMarker, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, launchMarkerFile))
	if err != nil {
		return launchMarker{}, false
	}
	var m launchMarker
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m, true
}

func TestWatchQueuedLaunchSendsAfterTwoIdleTicks(t *testing.T) {
	r, dir, _ := launchRig(t, "idle", true)
	r.status("exec-lq", `{"state":"queued"}`)
	r.tick()
	if lqSends(r) != 0 {
		t.Fatal("sent on the first idle tick")
	}
	r.tick()
	r.tick() // the send is pending: never sent again
	if lqSends(r) != 1 {
		t.Fatalf("sends = %d, want 1", lqSends(r))
	}
	log := testkit.Read(t, filepath.Join(r.fake, "log"))
	if !strings.Contains(log, "--idempotency-key horde-launch-LQ1-exec-lq-"+repo.Sum(lqLine)[:12]+"-0 exec-lq") {
		t.Fatalf("no idempotency key:\n%s", log)
	}
	if rows := testkit.Read(t, filepath.Join(dir, "sends.jsonl")); !strings.Contains(rows, `"kind":"message"`) || !strings.Contains(rows, `"result":"queued","send_id":"s-exec-lq-`) {
		t.Fatalf("no message row:\n%s", rows)
	}
	if repo.FileExists(filepath.Join(dir, "status.json")) {
		t.Fatal("the watch wrote status.json")
	}
	if m, ok := lqMarker(t, dir); !ok || m.SendID == "" {
		t.Fatalf("marker = %+v %v, want the send id", m, ok)
	}
	r.status("exec-lq", `{"state":"landed"}`)
	r.tick()
	if _, ok := lqMarker(t, dir); ok {
		t.Fatal("a landed send left the marker")
	}
	if lqSends(r) != 1 {
		t.Fatalf("sends = %d after landing", lqSends(r))
	}
}

func TestWatchQueuedLaunchLineAlreadyInTranscript(t *testing.T) {
	r, dir, tr := launchRig(t, "idle", true)
	testkit.Write(t, tr, `{"type":"user","isSidechain":false,"message":{"role":"user","content":[{"type":"text","text":"[agent-deck from:x] `+lqLine+`\n\nsentinel"}]}}`+"\n")
	r.tick()
	r.tick()
	if lqSends(r) != 0 {
		t.Fatal("sent although the line is in the transcript")
	}
	if _, ok := lqMarker(t, dir); ok {
		t.Fatal("marker kept")
	}
}

func TestWatchQueuedLaunchWaits(t *testing.T) {
	cases := map[string]func(t *testing.T) *deckRig{
		"no worktree yet": func(t *testing.T) *deckRig { r, _, _ := launchRig(t, "idle", false); return r },
		"running":         func(t *testing.T) *deckRig { r, _, _ := launchRig(t, "running", true); return r },
		"stopped":         func(t *testing.T) *deckRig { r, _, _ := launchRig(t, "stopped", true); return r },
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			r := mk(t)
			r.tick()
			r.tick()
			r.tick()
			if lqSends(r) != 0 {
				t.Fatalf("sent %d", lqSends(r))
			}
		})
	}
}

func TestWatchQueuedLaunchThreeFailuresOneNotice(t *testing.T) {
	r, dir, _ := launchRig(t, "idle", true)
	r.status("exec-lq", `{"state":"failed","reason":"composer blocked"}`)
	for range 12 {
		r.tick()
	}
	m, ok := lqMarker(t, dir)
	if !ok || m.Failed != launchMaxFailed || m.Notice != "failed" {
		t.Fatalf("marker = %+v %v", m, ok)
	}
	if lqSends(r) != launchMaxFailed {
		t.Fatalf("sends = %d, want %d", lqSends(r), launchMaxFailed)
	}
	log := testkit.Read(t, filepath.Join(r.fake, "log"))
	for gen := range launchMaxFailed { // a failed send's key would replay it: each retry has its own
		if !strings.Contains(log, "-"+string(rune('0'+gen))+" exec-lq") {
			t.Fatalf("no key generation %d:\n%s", gen, log)
		}
	}
	if got := strings.Count(r.sent("lead-1"), "did not get its task line"); got != 1 {
		t.Fatalf("lead notices = %d:\n%s", got, r.sent("lead-1"))
	}
	if !strings.Contains(r.sent("lead-1"), "horde send "+dir+" launch.txt") {
		t.Fatalf("no manual command:\n%s", r.sent("lead-1"))
	}
}

func TestWatchQueuedLaunchSessionRemoved(t *testing.T) {
	r, dir, _ := launchRig(t, "idle", true)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick() // notice queued
	r.tick() // delivered: marker removed
	r.tick()
	if got := strings.Count(r.sent("lead-1"), "is gone before its task line landed"); got != 1 {
		t.Fatalf("lead notices = %d:\n%s", got, r.sent("lead-1"))
	}
	if _, ok := lqMarker(t, dir); ok {
		t.Fatal("marker kept after the notice landed")
	}
	if lqSends(r) != 0 {
		t.Fatal("sent to a removed session")
	}
}

// An unknown send status may hide a landed send: the retry reuses the key, so agent-deck replays it instead of typing.
func TestWatchQueuedLaunchUnknownStatusKeepsTheKey(t *testing.T) {
	r, dir, _ := launchRig(t, "idle", true)
	r.status("exec-lq", "unknown")
	for range 8 {
		r.tick()
	}
	log := testkit.Read(t, filepath.Join(r.fake, "log"))
	if strings.Contains(log, "-1 exec-lq") || !strings.Contains(log, "-0 exec-lq") {
		t.Fatalf("the key changed after an unknown status:\n%s", log)
	}
	if m, _ := lqMarker(t, dir); m.KeyGen != 0 {
		t.Fatalf("key_gen = %d", m.KeyGen)
	}
}

// A session still queued is in the -all listing but not in its profile's: no warning, no held offers, no send.
func TestWatchQueuedLaunchNotYetListed(t *testing.T) {
	r, dir, _ := launchRig(t, "idle", true)
	testkit.Write(t, filepath.Join(r.fake, "profile.personal.json"), `[{"id":"lead-1","path":"`+r.main+`","status":"waiting","status_source":"live","tmux_session":"ad_lead-1"}]`)
	r.tick()
	errOut := r.tick()
	if strings.Contains(errOut, "queued launch") || lqSends(r) != 0 { // the resume and stall checks warn on their own
		t.Fatalf("warned or sent: %s", errOut)
	}
	if _, ok := lqMarker(t, dir); !ok {
		t.Fatal("marker removed")
	}
}

func TestWatchQueuedLaunchFinishedTaskDropsMarker(t *testing.T) {
	r, dir, _ := launchRig(t, "idle", true)
	testkit.Write(t, filepath.Join(dir, "closed.json"), `{}`)
	r.tick()
	if _, ok := lqMarker(t, dir); ok || lqSends(r) != 0 {
		t.Fatal("a finished task kept its marker or got a send")
	}
}

// lqProfileRow rewrites the profile listing with the executor's row (extra keys merged in).
func lqProfileRow(r *deckRig, path, status string, extra map[string]string) {
	r.t.Helper()
	row := map[string]string{"id": "exec-lq", "path": path, "status": status, "status_source": "live", "tmux_session": "ad_exec-lq", "tool": "claude"}
	for k, v := range extra {
		row[k] = v
	}
	b, _ := json.Marshal([]map[string]string{{"id": "lead-1", "path": r.main, "status": "waiting", "status_source": "live", "tmux_session": "ad_lead-1"}, row})
	testkit.Write(r.t, filepath.Join(r.fake, "profile.personal.json"), string(b))
}

func lqTree(r *deckRig) string { return filepath.Join(filepath.Dir(r.main), "feature-task-LQ1") }

// Neither a transcript path nor a Claude session id: a line agent-deck delivered cannot be seen, so no send and one notice.
func TestWatchQueuedLaunchNoTranscriptNeverSends(t *testing.T) {
	r, dir, _ := launchRig(t, "idle", true)
	lqProfileRow(r, lqTree(r), "idle", nil)
	for range launchStuckTicks + 3 {
		r.tick()
	}
	if lqSends(r) != 0 {
		t.Fatal("sent without a transcript")
	}
	if got := strings.Count(r.sent("lead-1"), "names neither its transcript nor its Claude session id"); got != 1 {
		t.Fatalf("lead notices = %d:\n%s", got, r.sent("lead-1"))
	}
	if !strings.Contains(r.sent("lead-1"), "if it has none: horde send "+dir+" launch.txt") || strings.Contains(r.sent("lead-1"), "send it raw") {
		t.Fatalf("want the horde send route:\n%s", r.sent("lead-1"))
	}
	if _, ok := lqMarker(t, dir); !ok {
		t.Fatal("marker removed")
	}
}

// lqClaudeRig: agent-deck names no transcript_path (a session that never got a message) but a Claude session id.
func lqClaudeRig(t *testing.T) (*deckRig, string, string) {
	r, dir, _ := launchRig(t, "idle", true)
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-lq", title: "LQ1", profile: "personal", path: lqTree(r), status: "idle", tool: "claude", claude: "c1d2-e3"},
	)
	lqProfileRow(r, lqTree(r), "idle", nil)
	return r, dir, filepath.Join(cfg, "projects", "-x-feature-task-LQ1", "c1d2-e3.jsonl")
}

func TestWatchQueuedLaunchNoTranscriptFileYetSends(t *testing.T) {
	r, _, _ := lqClaudeRig(t)
	r.tick()
	r.tick()
	if lqSends(r) != 1 {
		t.Fatalf("sends = %d, want 1 (no transcript file: no message yet)", lqSends(r))
	}
}

func TestWatchQueuedLaunchFindsTheTranscriptByClaudeID(t *testing.T) {
	r, dir, tr := lqClaudeRig(t)
	if err := os.MkdirAll(filepath.Dir(tr), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, tr, `{"type":"user","isSidechain":false,"message":{"role":"user","content":"`+lqLine+`"}}`+"\n")
	r.tick()
	r.tick()
	if lqSends(r) != 0 {
		t.Fatal("sent although the line is in the transcript")
	}
	if _, ok := lqMarker(t, dir); ok {
		t.Fatal("marker kept")
	}
}

// One listing that misses the session does not end it: once it is back the gone notice is dropped and the line sent.
func TestWatchQueuedLaunchSessionBackAfterAMissedListing(t *testing.T) {
	r, dir, tr := launchRig(t, "idle", true)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick()
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-lq", title: "LQ1", profile: "personal", path: lqTree(r), status: "idle", tool: "claude"},
	)
	lqProfileRow(r, lqTree(r), "idle", map[string]string{"transcript_path": tr})
	r.tick()
	if m, ok := lqMarker(t, dir); !ok || m.Notice != "" {
		t.Fatalf("marker = %+v %v, want kept without a notice", m, ok)
	}
	r.tick()
	if lqSends(r) != 1 {
		t.Fatalf("sends = %d, want 1", lqSends(r))
	}
}

// A worktree on another branch prefix is never the task's: the lead is told once instead of a silent wait.
func TestWatchQueuedLaunchOtherBranchPrefixTellsTheLead(t *testing.T) {
	r, dir, tr := launchRig(t, "idle", false)
	other := r.taskTree("rv/task/LQ1", "LQ1")
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-lq", title: "LQ1", profile: "personal", path: other, status: "idle", tool: "claude"},
	)
	lqProfileRow(r, other, "idle", map[string]string{"transcript_path": tr})
	for range launchStuckTicks + 2 {
		r.tick()
	}
	if lqSends(r) != 0 {
		t.Fatal("sent outside the task worktree")
	}
	if got := strings.Count(r.sent("lead-1"), "cannot be sent its task line: the executor's tree is unknown"); got != 1 {
		t.Fatalf("lead notices = %d:\n%s", got, r.sent("lead-1"))
	}
	// horde send would refuse for the same reason: the notice names a route that works
	if want := "send it raw: agent-deck -p personal session send exec-lq --queue --json --message-file " + filepath.Join(dir, "launch.txt") + ", then prove it landed: agent-deck -p personal session send-status <its send_id> --json must say state landed"; !strings.Contains(r.sent("lead-1"), want) {
		t.Fatalf("no working route %q:\n%s", want, r.sent("lead-1"))
	}
}

// lqNotifies counts the switch-on calls of exec-lq's transition records.
func lqNotifies(r *deckRig) int {
	return strings.Count(testkit.Read(r.t, filepath.Join(r.fake, "log")), "personal session set-transition-notify exec-lq on\n")
}

// horde launch starts the executor with -no-transition-notify: the tick that settles the marker on a landed line
// switches its transition records on, an earlier tick does not.
func TestWatchQueuedLaunchSwitchesTransitionRecordsOn(t *testing.T) {
	t.Run("landed", func(t *testing.T) {
		r, _, _ := launchRig(t, "idle", true)
		r.status("exec-lq", `{"state":"queued"}`)
		r.tick()
		r.tick()
		if n := lqNotifies(r); n != 0 {
			t.Fatalf("switched on before the line landed: %d", n)
		}
		r.status("exec-lq", `{"state":"landed"}`)
		r.tick()
		if n := lqNotifies(r); n != 1 {
			t.Fatalf("switch-on calls = %d, want 1", n)
		}
	})
	t.Run("in the transcript", func(t *testing.T) {
		r, _, tr := launchRig(t, "idle", true)
		testkit.Write(t, tr, `{"type":"user","isSidechain":false,"message":{"role":"user","content":"`+lqLine+`"}}`+"\n")
		r.tick()
		if n := lqNotifies(r); n != 1 {
			t.Fatalf("switch-on calls = %d, want 1", n)
		}
	})
	t.Run("fails", func(t *testing.T) {
		r, dir, tr := launchRig(t, "idle", true)
		testkit.Write(t, filepath.Join(r.fake, "notify.fail"), "")
		testkit.Write(t, tr, `{"type":"user","isSidechain":false,"message":{"role":"user","content":"`+lqLine+`"}}`+"\n")
		out := r.tick()
		if !strings.Contains(out, "transition records stay off for LQ1: ") || !strings.Contains(out, "run agent-deck -p personal session set-transition-notify exec-lq on") {
			t.Fatalf("no warning:\n%s", out)
		}
		if _, ok := lqMarker(t, dir); ok {
			t.Fatal("marker kept")
		}
	})
}
