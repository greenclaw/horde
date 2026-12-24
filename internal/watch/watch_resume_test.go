package watch

import (
	"encoding/json"
	"fmt"
	"github.com/greenclaw/horde/internal/repo"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

const (
	overloadEntry = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-07T07:39:38.927Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 529 Overloaded"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":529,"apiErrorType":"overloaded_error"}`
	quotaEntry    = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-07T07:40:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: Request rejected (429)"}]},"error":"rate_limit","isApiErrorMessage":true,"apiErrorStatus":429,"apiErrorType":"exceeded_current_quota_error","apiErrorIsTransient":false}`
	normalEntry   = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-07T07:30:00.000Z","message":{"model":"claude-opus","role":"assistant","content":[{"type":"text","text":"working"}]}}`
)

func TestWatchResumeTemporaryAPIErrorTable(t *testing.T) {
	cases := []struct {
		name   string
		entry  string
		resume bool
	}{
		{
			name:   "sleep mid-response",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:00:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: Your computer went to sleep mid-response."}]},"error":"server_error","isApiErrorMessage":true}`,
			resume: true,
		},
		{
			name:   "529 overloaded",
			entry:  overloadEntry,
			resume: true,
		},
		{
			name:   "connection lost mid-response",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:01:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: Connection lost mid-response. The response above may be incomplete."}]},"error":"server_error","isApiErrorMessage":true}`,
			resume: true,
		},
		{
			name:   "response stopped arriving",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:02:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: The response stopped arriving."}]},"error":"server_error","isApiErrorMessage":true}`,
			resume: true,
		},
		{
			name:   "cant reach api server",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:03:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: Can't reach the API server."}]},"error":"server_error","isApiErrorMessage":true}`,
			resume: true,
		},
		{
			name:   "request timed out",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:04:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: Request timed out."}]},"error":"server_error","isApiErrorMessage":true}`,
			resume: true,
		},
		{
			name:   "old overload without error",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:05:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 529 Overloaded"}]},"isApiErrorMessage":true,"apiErrorStatus":529,"apiErrorType":"overloaded_error"}`,
			resume: true,
		},
		{
			name:   "server_error status 500",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:06:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 500"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":500}`,
			resume: true,
		},
		{
			name:   "server_error status 599",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:07:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 599"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":599}`,
			resume: true,
		},
		{
			name:   "rate limit 429",
			entry:  quotaEntry,
			resume: false,
		},
		{
			name:   "server_error status 400",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:08:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 400"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":400}`,
			resume: false,
		},
		{
			name:   "server_error status 0",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:09:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 0"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":0}`,
			resume: false,
		},
		{
			name:   "old overload without status",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:10:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 529 Overloaded"}]},"isApiErrorMessage":true,"apiErrorType":"overloaded_error"}`,
			resume: false,
		},
		{
			name:   "server_error without isApiErrorMessage",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:11:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: Connection lost mid-response."}]},"error":"server_error"}`,
			resume: false,
		},
		{
			name:   "rate_limit without status",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:12:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: Connection lost mid-response."}]},"error":"rate_limit","isApiErrorMessage":true}`,
			resume: false,
		},
		{
			name:   "unknown error without apiErrorType",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:13:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: Connection lost mid-response."}]},"error":"invalid_request","isApiErrorMessage":true}`,
			resume: false,
		},
		{
			name:   "server_error status 600",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:14:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 600"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":600}`,
			resume: false,
		},
		{
			name:   "server_error string status 529",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:15:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 529"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":"529"}`,
			resume: true,
		},
		{
			name:   "server_error string status 400",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:16:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 400"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":"400"}`,
			resume: false,
		},
		{
			name:   "server_error invalid string status",
			entry:  `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:17:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":"bad"}`,
			resume: false,
		},
		{
			name:   "non-string error after temp error",
			entry:  overloadEntry + "\n" + `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:18:00.000Z","message":{"role":"assistant","content":[{"type":"text","text":"other"}]},"error":{"code":"other"}}`,
			resume: false,
		},
		{
			name:   "invalid string status after temp error",
			entry:  overloadEntry + "\n" + `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-24T10:19:00.000Z","message":{"role":"assistant","content":[{"type":"text","text":"other"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":"bad"}`,
			resume: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, dir := resumeRig(t, "idle", tc.entry)
			r.tick()
			if resumes(r) != 0 {
				t.Fatalf("resumed on the tick that first saw it")
			}
			r.tick()
			want := 0
			if tc.resume {
				want = 1
			}
			if got := resumes(r); got != want {
				t.Fatalf("resumes=%d, want %d", got, want)
			}
			rows := testkit.Read(t, filepath.Join(dir, "sends.jsonl"))
			hasRow := strings.Contains(rows, `"kind":"resume"`)
			if hasRow != tc.resume {
				t.Fatalf("has resume row=%v, want %v:\n%s", hasRow, tc.resume, rows)
			}
		})
	}
}

// resumeRig: a lead and its Claude executor CC1 that claimed 10 minutes ago and then got a fix-round message (result
// msgResult); agent-deck names the executor's transcript, which ends with last ("" names a missing file).
func resumeRig(t *testing.T, status, last string) (*deckRig, string) {
	return resumeRigMsg(t, status, last, "landed")
}

func resumeRigMsg(t *testing.T, status, last, msgResult string) (*deckRig, string) {
	r, dir, _, _ := resumeRigFull(t, status, last, msgResult)
	return r, dir
}

// resumeRigFull also returns the executor's tree and transcript.
func resumeRigFull(t *testing.T, status, last, msgResult string) (*deckRig, string, string, string) {
	t.Helper()
	r, dir, wt := claudeChildRig(t, "claude")
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-cc", title: "CC1", profile: "personal", path: wt, status: status, tool: "claude", parentID: "lead-1", claude: "cc-sess-1"},
	)
	tr := filepath.Join(t.TempDir(), "cc-sess-1.jsonl")
	if last != "" {
		testkit.Write(t, tr, normalEntry+"\n"+last+"\n")
	}
	r.transcript(wt, status, tr)
	sendRowAt(t, dir, "message", msgResult, time.Now())
	return r, dir, wt, tr
}

// transcript rewrites the profile listing with the executor's transcript_path (path "" leaves it out).
func (r *deckRig) transcript(wt, status, path string) {
	r.t.Helper()
	rows := []map[string]string{
		{"id": "lead-1", "path": r.main, "status": "waiting", "status_source": "live", "tmux_session": "ad_lead-1"},
		{"id": "exec-cc", "path": wt, "status": status, "status_source": "live", "tmux_session": "ad_exec-cc", "tool": "claude", "transcript_path": path},
	}
	b, err := json.Marshal(rows)
	if err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(r.fake, "profile.personal.json"), string(b))
}

func sendRowAt(t *testing.T, dir, kind, result string, at time.Time) {
	t.Helper()
	if err := executor.AppendSendRow(dir, executor.SendRow{At: at.UTC().Format(time.RFC3339), Kind: kind, Result: result}); err != nil {
		t.Fatal(err)
	}
}

func resumes(r *deckRig) int { return strings.Count(r.sent("exec-cc"), resumeText) }

func TestWatchResumesAnOverloadedExecutorOnTheNextTick(t *testing.T) {
	for _, result := range []string{"landed", "delivered: ok", "uncertain: still typed after 5m0s, it may yet arrive"} {
		t.Run(result, func(t *testing.T) { resumedOnTheNextTick(t, result) })
	}
}

func resumedOnTheNextTick(t *testing.T, msgResult string) {
	r, dir := resumeRigMsg(t, "waiting", overloadEntry, msgResult)
	r.tick()
	if resumes(r) != 0 {
		t.Fatalf("resumed on the tick that first saw it")
	}
	out := r.tick()
	if resumes(r) != 1 || !strings.Contains(out, "CC1: executor stopped on a temporary API error") {
		t.Fatalf("want one resume, got %d:\n%s", resumes(r), out)
	}
	if rows := testkit.Read(t, filepath.Join(dir, "sends.jsonl")); !strings.Contains(rows, `"kind":"resume","file":"","head":"","status_at":"","result":"queued","send_id":"s-exec-cc-`) {
		t.Fatalf("no resume row:\n%s", rows)
	}
	if repo.FileExists(filepath.Join(dir, "status.json")) {
		t.Fatal("the watch wrote status.json")
	}
	if strings.Contains(r.sent("lead-1"), "temporary API error") {
		t.Fatalf("the lead was told although the resume was queued:\n%s", r.sent("lead-1"))
	}
}

func TestWatchResumeLeavesOthersAlone(t *testing.T) {
	cases := map[string]func(t *testing.T) *deckRig{
		"rate limit": func(t *testing.T) *deckRig { r, _ := resumeRig(t, "waiting", quotaEntry); return r },
		"running":    func(t *testing.T) *deckRig { r, _ := resumeRig(t, "running", overloadEntry); return r },
		"paused": func(t *testing.T) *deckRig {
			r, dir := resumeRig(t, "waiting", overloadEntry)
			sendRowAt(t, dir, "pause", "landed", time.Now().Add(time.Second))
			return r
		},
		"failed message": func(t *testing.T) *deckRig {
			r, _ := resumeRigMsg(t, "waiting", overloadEntry, "failed: target not running")
			return r
		},
		"resume landed": func(t *testing.T) *deckRig { // a user entry after the error
			r, _ := resumeRig(t, "waiting", overloadEntry+"\n"+`{"type":"user","isSidechain":false,"timestamp":"2026-12-07T07:45:00.000Z","message":{"role":"user","content":"continue"}}`)
			return r
		},
		"transcript path unknown": func(t *testing.T) *deckRig {
			r, _ := resumeRig(t, "waiting", overloadEntry)
			r.transcript(filepath.Join(filepath.Dir(r.main), "feature-task-CC1"), "waiting", "")
			return r
		},
		"subagent mode": func(t *testing.T) *deckRig {
			r, dir := resumeRig(t, "waiting", overloadEntry)
			brief := filepath.Join(dir, "brief.md")
			testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Mode: session", "Mode: subagent", 1))
			return r
		},
		"lead's own session": func(t *testing.T) *deckRig {
			r, dir := resumeRig(t, "waiting", overloadEntry)
			brief := filepath.Join(dir, "brief.md")
			testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Lead session: my-lead", "Lead session: CC1", 1))
			return r
		},
		"no open work": func(t *testing.T) *deckRig {
			r, dir := resumeRig(t, "waiting", overloadEntry)
			if err := os.Remove(filepath.Join(dir, "sends.jsonl")); err != nil {
				t.Fatal(err)
			}
			return r
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			r := setup(t)
			r.tick()
			r.tick()
			if resumes(r) != 0 || strings.Contains(r.sent("lead-1"), "temporary API error") {
				t.Fatalf("touched: exec %q lead %q", r.sent("exec-cc"), r.sent("lead-1"))
			}
		})
	}
}

func TestWatchResumeNoticeAfterThreeResumes(t *testing.T) {
	r, dir := resumeRig(t, "waiting", overloadEntry)
	for range 7 { // first seen, then resume, wait a tick, resume, wait, resume, wait
		r.tick()
	}
	if resumes(r) != 3 || strings.Contains(r.sent("lead-1"), "temporary API error") {
		t.Fatalf("after 7 ticks: resumes=%d lead:\n%s", resumes(r), r.sent("lead-1"))
	}
	s := r.state() // the repo looks first-seen on the notice tick: the notice is still offered, not seeded
	s.SeededRepos = nil
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(r.home, "watch.json"), string(b))
	r.tick()
	id := resumeNoticeID(repo.Canon(dir), "2026-12-07T07:39:38.927Z")
	if resumes(r) != 3 || r.received("lead-1", id) != 1 || !strings.Contains(r.sent("lead-1"), "3 resumes within 1h0m0s did not help") {
		t.Fatalf("resumes=%d lead:\n%s", resumes(r), r.sent("lead-1"))
	}
	r.tick()
	if resumes(r) != 3 || r.received("lead-1", id) != 1 {
		t.Fatalf("repeated: resumes=%d notices=%d", resumes(r), r.received("lead-1", id))
	}
}

func TestWatchResumeNoticeAfterAFailedResume(t *testing.T) {
	r, dir := resumeRig(t, "waiting", overloadEntry)
	r.status("exec-cc", `{"state":"failed","reason":"target not running"}`)
	r.tick()
	r.tick() // resume queued
	r.tick() // settled as failed: notice
	r.tick()
	id := resumeNoticeID(repo.Canon(dir), "2026-12-07T07:39:38.927Z")
	if resumes(r) != 1 || r.received("lead-1", id) != 1 || !strings.Contains(r.sent("lead-1"), "the resume message failed or is uncertain") {
		t.Fatalf("resumes=%d lead:\n%s", resumes(r), r.sent("lead-1"))
	}
}

func TestWatchResumeUnreadableTranscriptLoggedOnce(t *testing.T) {
	r, _ := resumeRig(t, "waiting", "")
	first, second := r.tick(), r.tick()
	if !strings.Contains(first, "CC1: executor transcript unreadable") || strings.Contains(second, "transcript unreadable") || resumes(r) != 0 {
		t.Fatalf("first:\n%s\nsecond:\n%s", first, second)
	}
}

func overloadAt(ts string) string {
	return strings.Replace(overloadEntry, "2026-12-07T07:39:38.927Z", ts, 1)
}

// Each real resume ends in a new overload entry: the cap still counts every resume within the hour.
func TestWatchResumeCapAcrossNewOverloads(t *testing.T) {
	r, dir, _, tr := resumeRigFull(t, "waiting", overloadAt("2026-12-07T08:00:00.000Z"), "landed")
	last := "2026-12-07T08:00:00.000Z"
	for i := 1; i <= 3; i++ {
		r.tick() // first seen
		r.tick() // resumed
		if resumes(r) != i {
			t.Fatalf("resume %d: got %d", i, resumes(r))
		}
		last = fmt.Sprintf("2026-12-07T08:0%d:00.000Z", i)
		user := `{"type":"user","isSidechain":false,"timestamp":"` + last + `","message":{"role":"user","content":"x"}}`
		testkit.Write(t, tr, testkit.Read(t, tr)+user+"\n"+overloadAt(last)+"\n")
	}
	r.tick() // first seen
	r.tick() // the fourth within the hour: the notice
	id := resumeNoticeID(repo.Canon(dir), last)
	if resumes(r) != 3 || r.received("lead-1", id) != 1 {
		t.Fatalf("resumes=%d lead:\n%s", resumes(r), r.sent("lead-1"))
	}
}

// A session that stops after the overload is not resumed; the lead is told, before or after a failed resume.
func TestWatchResumeStoppedSessionRaisesTheNotice(t *testing.T) {
	for _, afterResume := range []bool{false, true} {
		t.Run(fmt.Sprint("after resume ", afterResume), func(t *testing.T) {
			r, dir, wt, tr := resumeRigFull(t, "waiting", overloadEntry, "landed")
			r.tick() // first seen
			reason := "the executor session is stopped"
			if afterResume {
				r.status("exec-cc", `{"state":"failed","reason":"target not running"}`)
				r.tick() // resume queued
				reason = "the resume message failed or is uncertain"
			}
			r.transcript(wt, "stopped", tr)
			r.tick()
			r.tick()
			id := resumeNoticeID(repo.Canon(dir), "2026-12-07T07:39:38.927Z")
			if r.received("lead-1", id) != 1 || !strings.Contains(r.sent("lead-1"), reason) {
				t.Fatalf("resumes=%d lead:\n%s", resumes(r), r.sent("lead-1"))
			}
		})
	}
}

// One tick whose lookups fail after the notice went out keeps its offer: the notice is not sent again.
func TestWatchResumeNoticeNotRepeatedAfterAFailedLookup(t *testing.T) {
	r, dir, _, tr := resumeRigFull(t, "waiting", overloadEntry, "landed")
	for range 8 {
		r.tick()
	}
	id := resumeNoticeID(repo.Canon(dir), "2026-12-07T07:39:38.927Z")
	if r.received("lead-1", id) != 1 {
		t.Fatalf("no notice:\n%s", r.sent("lead-1"))
	}
	text := testkit.Read(t, tr)
	if err := os.Remove(tr); err != nil {
		t.Fatal(err)
	}
	r.tick()
	testkit.Write(t, tr, text)
	r.tick()
	if r.received("lead-1", id) != 1 {
		t.Fatalf("notice sent %d times", r.received("lead-1", id))
	}
}

// No claim yet, but a launch: open work.
func TestWatchResumeAfterALaunchWithoutAClaim(t *testing.T) {
	r, dir := resumeRig(t, "waiting", overloadEntry)
	for _, f := range []string{"stop-check.json", "sends.jsonl"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	r.tick()
	r.tick()
	if resumes(r) != 0 {
		t.Fatal("resumed without a launch")
	}
	testkit.Write(t, filepath.Join(dir, "launch.txt"), "Task CC1: implement. Brief: "+filepath.Join(dir, "brief.md")+"\n")
	r.tick()
	r.tick()
	if resumes(r) != 1 {
		t.Fatalf("after a launch: resumes=%d", resumes(r))
	}
}

// A failed resume check on a repo's first tick does not defer the task's seeding: its later claim is offered.
func TestWatchResumeFailedCheckDoesNotSeedALaterClaim(t *testing.T) {
	r, dir, wt, _ := resumeRigFull(t, "waiting", overloadEntry, "landed")
	r.transcript(wt, "waiting", filepath.Join(t.TempDir(), "missing.jsonl"))
	r.pending("lead-1", "exec-cc") // the lead has not seen the child's record: the claim is offered
	if err := os.Remove(filepath.Join(r.home, "watch.json")); err != nil {
		t.Fatal(err)
	}
	if out := r.tick(); !strings.Contains(out, "transcript unreadable") {
		t.Fatalf("the resume check did not fail:\n%s", out)
	}
	sc := report.StopCheck{OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s2", Head: "h2", CheckedAt: time.Now().Format(time.RFC3339Nano)}
	r.writeStopCheck(dir, sc)
	r.tick()
	if r.received("lead-1", claimedEventID(repo.Canon(dir), sc)) != 1 {
		t.Fatalf("claim not offered:\n%s", r.sent("lead-1"))
	}
}

// A pending candidate whose executor recovered and then stopped is not reported as not resumed.
func TestWatchResumeRecoveredThenStoppedIsNoNotice(t *testing.T) {
	r, _, wt, tr := resumeRigFull(t, "waiting", overloadEntry, "landed")
	r.tick() // first seen
	testkit.Write(t, tr, testkit.Read(t, tr)+`{"type":"user","isSidechain":false,"timestamp":"2026-12-07T07:45:00.000Z","message":{"role":"user","content":"continue"}}`+"\n"+normalEntry+"\n")
	r.transcript(wt, "stopped", tr)
	r.tick()
	r.tick()
	if strings.Contains(r.sent("lead-1"), "temporary API error") {
		t.Fatalf("false notice:\n%s", r.sent("lead-1"))
	}
}

// A pending candidate for overload A followed by a newer overload B on a stopped or errored session reports B, not A.
func TestWatchResumeNewerOverloadOnStoppedSessionReportsNewer(t *testing.T) {
	const tsA, tsB = "2026-12-07T08:00:00.000Z", "2026-12-07T08:05:00.000Z"
	const userAfterA = `{"type":"user","isSidechain":false,"timestamp":"2026-12-07T08:04:00.000Z","message":{"role":"user","content":"continue"}}`
	for _, status := range []string{"stopped", "error"} {
		t.Run(status, func(t *testing.T) {
			r, dir, wt, tr := resumeRigFull(t, "waiting", overloadAt(tsA), "landed")
			r.tick() // first seen: pending candidate for A
			testkit.Write(t, tr, testkit.Read(t, tr)+userAfterA+"\n"+overloadAt(tsB)+"\n")
			r.transcript(wt, status, tr)
			r.tick()
			r.tick()
			idA := resumeNoticeID(repo.Canon(dir), tsA)
			idB := resumeNoticeID(repo.Canon(dir), tsB)
			if resumes(r) != 0 || r.received("lead-1", idB) != 1 || r.received("lead-1", idA) != 0 || !strings.Contains(r.sent("lead-1"), "the executor session is "+status) {
				t.Fatalf("resumes=%d idA=%s(%d) idB=%s(%d) lead:\n%s", resumes(r), idA, r.received("lead-1", idA), idB, r.received("lead-1", idB), r.sent("lead-1"))
			}
		})
	}
	t.Run("after notice for A", func(t *testing.T) {
		r, dir, wt, tr := resumeRigFull(t, "waiting", overloadAt(tsA), "landed")
		r.tick() // first seen: pending candidate for A
		r.transcript(wt, "stopped", tr)
		r.tick() // notice raised for A
		idA := resumeNoticeID(repo.Canon(dir), tsA)
		if r.received("lead-1", idA) != 1 {
			t.Fatalf("no notice for A (%s):\n%s", idA, r.sent("lead-1"))
		}
		testkit.Write(t, tr, testkit.Read(t, tr)+userAfterA+"\n"+overloadAt(tsB)+"\n")
		r.transcript(wt, "error", tr)
		r.tick()
		r.tick()
		idB := resumeNoticeID(repo.Canon(dir), tsB)
		if r.received("lead-1", idB) != 1 || !strings.Contains(r.sent("lead-1"), "the executor session is error") {
			t.Fatalf("idB=%s(%d) lead:\n%s", idB, r.received("lead-1", idB), r.sent("lead-1"))
		}
	})
}

func TestWatchResumeStoppedUnreadableSaysSo(t *testing.T) {
	cases := []struct {
		name, status string
		path         func(t *testing.T) (string, string)
	}{
		{
			name:   "stopped missing file",
			status: "stopped",
			path: func(t *testing.T) (string, string) {
				p := filepath.Join(t.TempDir(), "missing.jsonl")
				err := repo.EachLine(p, make([]byte, 16), func([]byte) bool { return true })
				if err == nil {
					t.Fatalf("%s unexpectedly readable", p)
				}
				return p, executor.FoldLines(err.Error())
			},
		},
		{
			name:   "error unknown path",
			status: "error",
			path:   func(t *testing.T) (string, string) { return "", "transcript path is unknown" },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, dir, wt, _ := resumeRigFull(t, "waiting", overloadEntry, "landed")
			r.tick() // first seen
			p, cause := tc.path(t)
			r.transcript(wt, tc.status, p)
			first := r.tick()
			second := r.tick()
			want := fmt.Sprintf("the executor session is %s and its transcript is unreadable: %s", tc.status, cause)
			id := resumeNoticeID(repo.Canon(dir), "2026-12-07T07:39:38.927Z")
			if !strings.Contains(first, want) || strings.Contains(second, "transcript is unreadable") {
				t.Fatalf("want log %q once\nfirst:\n%s\nsecond:\n%s", want, first, second)
			}
			if r.received("lead-1", id) != 1 || !strings.Contains(r.sent("lead-1"), want) {
				t.Fatalf("want notice %s with %q\nlead:\n%s", id, want, r.sent("lead-1"))
			}
		})
	}
}
