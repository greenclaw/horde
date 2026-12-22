package watch

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// staleRig seeds an empty repo, then writes task T1 with a claim checked at claimAt and the given sends.jsonl text.
func staleRig(t *testing.T, claimAt time.Time, sends string) (*deckRig, string) {
	t.Helper()
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick()
	taskDir := r.writeBrief(r.main, "T1", "my-lead")
	sc := report.StopCheck{OK: true, ReportSHA256: "abc123", Head: "deadbeef", CheckedAt: claimAt.Format(time.RFC3339Nano)}
	r.writeStopCheck(taskDir, sc)
	if sends != "" {
		testkit.Write(t, filepath.Join(taskDir, "sends.jsonl"), sends)
	}
	return r, claimedEventID(repo.Canon(taskDir), sc)
}

func TestWatchStaleClaimAnsweredByAFixRoundIsNotSent(t *testing.T) {
	claimAt := time.Now().Add(-10 * time.Minute)
	at := claimAt.Add(2 * time.Minute).UTC().Format(time.RFC3339)
	r, id := staleRig(t, claimAt, `{"at":"`+at+`","kind":"fix-round","file":"/x/fix-round-1.md","result":"written","by":"gate"}`+"\n")
	out := r.tick()
	if r.sends() != 0 {
		t.Fatalf("a claim answered by a fix round was sent:\n%s", out)
	}
	if !strings.Contains(out, "T1: claim already answered") || !strings.Contains(out, "fix-round-1.md") {
		t.Fatalf("no say line naming the task and the send:\n%s", out)
	}
	if st := r.state(); !st.delivered(id) {
		t.Fatalf("stale claim %s not recorded as delivered: %+v", id, r.offered()[id])
	}
	out = r.tick()
	if r.sends() != 0 || strings.Contains(out, "claim already answered") {
		t.Fatalf("second tick sent or repeated the line:\n%s", out)
	}
}

// A note sent over a moved head (t:#310) is a message row like any other: after the claim it answers it.
func TestWatchStaleClaimAnsweredByANoteOverAMovedHead(t *testing.T) {
	claimAt := time.Now().Add(-10 * time.Minute)
	at := claimAt.Add(2 * time.Minute).UTC().Format(time.RFC3339)
	r, _ := staleRig(t, claimAt, `{"at":"`+at+`","kind":"message","file":"/x/note.md","head":"0123456789","result":"landed"}`+"\n")
	if out := r.tick(); r.sends() != 0 || !strings.Contains(out, "note.md") {
		t.Fatalf("a claim answered by a note was sent:\n%s", out)
	}
}

func TestWatchStaleClaimOlderOrRefusedSendStillOffers(t *testing.T) {
	claimAt := time.Now().Add(-10 * time.Minute)
	before := claimAt.Add(-2 * time.Minute).UTC().Format(time.RFC3339)
	after := claimAt.Add(2 * time.Minute).UTC().Format(time.RFC3339)
	sends := `{"at":"` + before + `","kind":"message","file":"/x/fix-round-1.md","result":"landed"}` + "\n" +
		`{"at":"` + after + `","kind":"message","file":"/x/fix-round-2.md","result":"refused: executor committed"}` + "\n" +
		`{"at":"` + after + `","kind":"resume","result":"landed"}` + "\n" +
		`{"at":"` + after + `","kind":"model","result":"switched"}` + "\n" +
		`{"at":"` + after + `","kind":"compact","file":"/x/fix-round-2.md","result":"compacted","context_tokens":250000}` + "\n" +
		`{"at":"` + after + `","kind":"pause","result":"landed"}` + "\n"
	r, id := staleRig(t, claimAt, sends)
	out := r.tick()
	if r.sends() != 1 || r.received("lead-1", id) != 1 {
		t.Fatalf("claim not offered as today: sends=%d\n%s", r.sends(), out)
	}
}

func TestWatchStaleClaimCorruptSendsWarnsAndOffers(t *testing.T) {
	claimAt := time.Now().Add(-10 * time.Minute)
	r, id := staleRig(t, claimAt, "{not json\n")
	out := r.tick()
	if r.sends() != 1 || r.received("lead-1", id) != 1 {
		t.Fatalf("claim not offered on a corrupt sends.jsonl: sends=%d\n%s", r.sends(), out)
	}
	if !strings.Contains(out, "T1: sends.jsonl") {
		t.Fatalf("no warn line for the corrupt sends.jsonl:\n%s", out)
	}
}

// horde watch's own queued-launch row (launch.txt) is not the lead answering the claim.
func TestWatchStaleClaimLaunchRowDoesNotCount(t *testing.T) {
	claimAt := time.Now().Add(-10 * time.Minute)
	after := claimAt.Add(2 * time.Minute).UTC().Format(time.RFC3339)
	r, id := staleRig(t, claimAt, `{"at":"`+after+`","kind":"message","file":"/x/launch.txt","result":"queued"}`+"\n")
	out := r.tick()
	if r.sends() != 1 || r.received("lead-1", id) != 1 {
		t.Fatalf("a launch row dropped the claim notice: sends=%d\n%s", r.sends(), out)
	}
}

// An unparseable checked_at: the claim time (watch.go) and the resume check (watch_resume.go) warn; the stale check adds none.
func TestWatchStaleClaimBadCheckedAtWarnsOnce(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.tick()
	wtCC := r.taskTree("feature/task/CC1", "CC1")
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-cc", title: "CC1", profile: "personal", path: wtCC, status: "waiting", tool: "claude", claude: "cc-sess-1"},
	)
	taskDir := r.writeBrief(r.main, "CC1", "my-lead")
	r.writeStopCheck(taskDir, report.StopCheck{OK: true, Tree: wtCC, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1", CheckedAt: "yesterday"})
	out := r.tick()
	if n := strings.Count(out, "unparseable stop-check.json checked_at"); n != 2 {
		t.Fatalf("warned %d times:\n%s", n, out)
	}
}

// A Claude executor's claim takes the time collectExecutorEvents read (ee.claimAt) and is dropped like any other.
func TestWatchStaleClaimClaudeExecutorDropped(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.tick()
	wtCC := r.taskTree("feature/task/CC1", "CC1")
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-cc", title: "CC1", profile: "personal", path: wtCC, status: "waiting", tool: "claude", claude: "cc-sess-1"},
	)
	taskDir := r.writeBrief(r.main, "CC1", "my-lead")
	claimAt := time.Now().Add(-10 * time.Minute)
	sc := report.StopCheck{OK: true, Tree: wtCC, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1", CheckedAt: claimAt.Format(time.RFC3339Nano)}
	r.writeStopCheck(taskDir, sc)
	at := claimAt.Add(2 * time.Minute).UTC().Format(time.RFC3339)
	testkit.Write(t, filepath.Join(taskDir, "sends.jsonl"), `{"at":"`+at+`","kind":"fix-round","file":"/x/fix-round-1.md","result":"written","by":"gate"}`+"\n")
	out := r.tick()
	id := claimedEventID(repo.Canon(taskDir), sc)
	if st := r.state(); r.sends() != 0 || !st.delivered(id) || !strings.Contains(out, "CC1: claim already answered") {
		t.Fatalf("Claude executor's answered claim not dropped: sends=%d\n%s", r.sends(), out)
	}
}

// The filter is "neither refused nor failed" (as openWork and maySent): an unproven send the lead ran still answers.
func TestWatchStaleClaimUnprovenSendCounts(t *testing.T) {
	for _, result := range []string{"uncertain: still queued after 5m0s, it may yet arrive", "submitted"} {
		t.Run(result, func(t *testing.T) {
			claimAt := time.Now().Add(-10 * time.Minute)
			at := claimAt.Add(2 * time.Minute).UTC().Format(time.RFC3339)
			r, id := staleRig(t, claimAt, `{"at":"`+at+`","kind":"message","file":"/x/fix-round-1.md","result":"`+result+`"}`+"\n")
			out := r.tick()
			if st := r.state(); r.sends() != 0 || !st.delivered(id) {
				t.Fatalf("an unproven send did not answer the claim: sends=%d\n%s", r.sends(), out)
			}
		})
	}
}
