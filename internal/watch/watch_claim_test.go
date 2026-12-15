package watch

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"horde/internal/repo"
	"horde/internal/report"
	"horde/internal/testkit"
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

func TestWatchStaleClaimOlderOrRefusedSendStillOffers(t *testing.T) {
	claimAt := time.Now().Add(-10 * time.Minute)
	before := claimAt.Add(-2 * time.Minute).UTC().Format(time.RFC3339)
	after := claimAt.Add(2 * time.Minute).UTC().Format(time.RFC3339)
	sends := `{"at":"` + before + `","kind":"message","file":"/x/fix-round-1.md","result":"landed"}` + "\n" +
		`{"at":"` + after + `","kind":"message","file":"/x/fix-round-2.md","result":"refused: executor committed"}` + "\n" +
		`{"at":"` + after + `","kind":"resume","result":"landed"}` + "\n" +
		`{"at":"` + after + `","kind":"model","result":"switched"}` + "\n" +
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
