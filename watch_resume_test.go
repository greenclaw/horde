package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	overloadEntry = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-07T07:39:38.927Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 529 Overloaded"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":529,"apiErrorType":"overloaded_error"}`
	quotaEntry    = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-07T07:40:00.000Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: Request rejected (429)"}]},"error":"rate_limit","isApiErrorMessage":true,"apiErrorStatus":429,"apiErrorType":"exceeded_current_quota_error","apiErrorIsTransient":false}`
	normalEntry   = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-07T07:30:00.000Z","message":{"model":"claude-opus","role":"assistant","content":[{"type":"text","text":"working"}]}}`
)

// resumeRig: a lead and its Claude executor CC1 that claimed 10 minutes ago and then got a fix-round message; the
// executor's transcript (found under HOME by its Claude session id) ends with last.
func resumeRig(t *testing.T, status, last string) (*deckRig, string) {
	t.Helper()
	r, dir, wt := claudeChildRig(t, "claude")
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-cc", title: "CC1", profile: "personal", path: wt, status: status, tool: "claude", parentID: "lead-1", claude: "cc-sess-1"},
	)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if last != "" {
		if err := os.MkdirAll(filepath.Join(home, ".claude", "projects", "p"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(home, ".claude", "projects", "p", "cc-sess-1.jsonl"), normalEntry+"\n"+last+"\n")
	}
	sendRowAt(t, dir, "message", "landed", time.Now())
	return r, dir
}

func sendRowAt(t *testing.T, dir, kind, result string, at time.Time) {
	t.Helper()
	if err := appendSendRow(dir, sendRow{At: at.UTC().Format(time.RFC3339), Kind: kind, Result: result}); err != nil {
		t.Fatal(err)
	}
}

func resumes(r *deckRig) int { return strings.Count(r.sent("exec-cc"), resumeText) }

func TestWatchResumesAnOverloadedExecutorOnTheNextTick(t *testing.T) {
	r, dir := resumeRig(t, "waiting", overloadEntry)
	r.tick()
	if resumes(r) != 0 {
		t.Fatalf("resumed on the tick that first saw it")
	}
	out := r.tick()
	if resumes(r) != 1 || !strings.Contains(out, "CC1: executor stopped on an API overload") {
		t.Fatalf("want one resume, got %d:\n%s", resumes(r), out)
	}
	if rows := read(t, filepath.Join(dir, "sends.jsonl")); !strings.Contains(rows, `"kind":"resume","file":"","head":"","status_at":"","result":"queued","send_id":"s-exec-cc-`) {
		t.Fatalf("no resume row:\n%s", rows)
	}
	if fileExists(filepath.Join(dir, "status.json")) {
		t.Fatal("the watch wrote status.json")
	}
	if strings.Contains(r.sent("lead-1"), "API overload") {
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
			if resumes(r) != 0 || strings.Contains(r.sent("lead-1"), "API overload") {
				t.Fatalf("touched: exec %q lead %q", r.sent("exec-cc"), r.sent("lead-1"))
			}
		})
	}
}

func TestWatchResumeNoticeAfterThreeResumes(t *testing.T) {
	r, dir := resumeRig(t, "waiting", overloadEntry)
	for range 5 { // first seen, three resumes, then the notice
		r.tick()
	}
	id := resumeNoticeID(canon(dir), "2026-12-07T07:39:38.927Z")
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
	id := resumeNoticeID(canon(dir), "2026-12-07T07:39:38.927Z")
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
