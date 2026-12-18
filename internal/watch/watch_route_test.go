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

// composerBlocked is agent-deck's own reason for a send a typed draft held back (watch log, 2026-12-09).
const composerBlocked = `{"state":"failed","reason":"not delivered before the retry budget ran out (30 attempts): composer_blocked"}`

// forwardRig: the task repository's lead and its other sessions are gone; another registered repository has live
// leads in the lead's profile and in another one. It returns the rig, the claim's event id and the task dir.
func forwardRig(t *testing.T, checkedAt time.Time, other ...fakeFullSession) (*deckRig, string, string) {
	t.Helper()
	r := newDeckRig(t)
	otherMain, otherWt := testkit.Repo(t)
	r.registerRepos(r.main, otherMain)
	sessions := []fakeFullSession{
		{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "stopped"},
		{id: "work-lead", title: "work-lead", profile: "work", path: otherMain, status: "waiting", activity: time.Now().Format(time.RFC3339)},
	}
	for _, s := range other {
		if s.path == "" {
			s.path = otherWt
		}
		sessions = append(sessions, s)
	}
	r.sessionsFull(sessions...)
	r.tick() // seeds both repositories
	taskDir := r.writeBrief(r.main, "T1", "my-lead")
	sc := report.StopCheck{OK: true, ReportSHA256: "abc123", Head: "deadbeef", CheckedAt: checkedAt.Format(time.RFC3339Nano)}
	r.writeStopCheck(taskDir, sc)
	return r, claimedEventID(repo.Canon(taskDir), sc), taskDir
}

func TestWatchExecForwardedToALeadOfTheSameProfile(t *testing.T) {
	old := time.Now().Add(-2 * time.Hour).Format(time.RFC3339)
	r, id, _ := forwardRig(t, time.Now(),
		fakeFullSession{id: "b-lead", title: "b-lead", profile: "personal", status: "waiting", activity: time.Now().Format(time.RFC3339)},
		fakeFullSession{id: "b-disp", title: "other-dispatcher", profile: "personal", status: "idle", activity: old},
	)
	out := r.tick()
	if r.received("b-disp", id) != 1 || r.received("b-lead", id) != 0 || r.received("work-lead", id) != 0 {
		t.Fatalf("dispatcher %d, b-lead %d, work-lead %d:\n%s", r.received("b-disp", id), r.received("b-lead", id), r.received("work-lead", id), out)
	}
	msg := r.sent("b-disp")
	first, rest, _ := strings.Cut(msg, "\n")
	mark := "[forwarded: no live lead of " + filepath.Base(r.main) + "]"
	if strings.Contains(first, "forwarded") || !strings.Contains(rest, id) || !strings.Contains(lineOf(rest, id), mark) {
		t.Fatalf("the forwarded mark must be on the event's own line:\n%s", msg)
	}
	if want := "deliver " + id + " -> other-dispatcher (personal): profile fallback"; !strings.Contains(out, want) {
		t.Fatalf("no %q:\n%s", want, out)
	}
	r.tick()
	if r.received("b-disp", id) != 1 {
		t.Fatalf("forwarded again:\n%s", r.sent("b-disp"))
	}
}

func TestWatchExecForwardedToTheNewestLeadWithoutADispatcher(t *testing.T) {
	r, id, _ := forwardRig(t, time.Now(),
		fakeFullSession{id: "b-old", title: "b-old", profile: "personal", status: "waiting", activity: time.Now().Add(-3 * time.Hour).Format(time.RFC3339)},
		fakeFullSession{id: "b-new", title: "b-new", profile: "personal", status: "waiting", activity: time.Now().Add(-time.Minute).Format(time.RFC3339)},
	)
	out := r.tick()
	if r.received("b-new", id) != 1 || r.received("b-old", id) != 0 || r.received("work-lead", id) != 0 {
		t.Fatalf("b-new %d, b-old %d, work-lead %d:\n%s", r.received("b-new", id), r.received("b-old", id), r.received("work-lead", id), out)
	}
}

// Before this change the backlog was never forwarded: a claim a day old keeps today's warn line.
func TestWatchExecOldClaimIsNotForwarded(t *testing.T) {
	r, id, _ := forwardRig(t, time.Now().Add(-25*time.Hour),
		fakeFullSession{id: "b-lead", title: "b-lead", profile: "personal", status: "waiting"},
	)
	out := r.tick()
	if r.received("b-lead", id) != 0 || !strings.Contains(out, "and no live non-executor session in") {
		t.Fatalf("b-lead %d:\n%s", r.received("b-lead", id), out)
	}
}

// Only another profile has a live lead: nothing is sent, one warn line per 30 minutes names the event.
func TestWatchExecNobodyToForwardToWarnsEveryHalfHour(t *testing.T) {
	r, id, _ := forwardRig(t, time.Now())
	var out strings.Builder
	for range 3 {
		out.WriteString(r.tick())
	}
	if r.sends() != 0 {
		t.Fatalf("%d sends:\n%s", r.sends(), out.String())
	}
	if n := strings.Count(out.String(), id+": nobody to forward to"); n != 1 {
		t.Fatalf("%d warn lines:\n%s", n, out.String())
	}
	s := r.state()
	s.NoRoute[id] = s.NoRoute[id].Add(-31 * time.Minute)
	saveTestState(t, r, s)
	if got := r.tick(); !strings.Contains(got, id+": nobody to forward to") {
		t.Fatalf("not warned again after 30 minutes:\n%s", got)
	}
}

func TestWatchExecDeliverLineNamesTheLeadSession(t *testing.T) {
	r, id := execRig(t)
	out := r.tick()
	if want := "deliver " + id + " -> my-lead (personal): lead session"; !strings.Contains(out, want) {
		t.Fatalf("no %q:\n%s", want, out)
	}
}

func TestWatchComposerBlockedIsRetriedUntilItLands(t *testing.T) {
	r, id := twoLeads(t, composerBlocked)
	var out strings.Builder
	out.WriteString(r.tick())
	if !strings.Contains(out.String(), "deliver "+id+" -> a (default): repo lead") {
		t.Fatalf("no deliver line:\n%s", out.String())
	}
	for range 5 {
		out.WriteString(r.tick())
	}
	r.status("a", "")
	out.WriteString(r.tick())
	out.WriteString(r.tick())
	if strings.Contains(out.String(), "giving up") || r.received("a", id) != 6 || r.to(id, "a").Failed != 0 || r.to(id, "a").Count != 1 {
		t.Fatalf("a %d, %+v:\n%s", r.received("a", id), r.to(id, "a"), out.String())
	}
	if !strings.Contains(out.String(), "deliver "+id+" -> a (default): retry after composer_blocked") {
		t.Fatalf("no retry deliver line:\n%s", out.String())
	}
}

// A draft that blocks the lead for a day: then each blocked send is a failed attempt as before.
func TestWatchComposerBlockedCountsAfterADay(t *testing.T) {
	r, id := twoLeads(t, composerBlocked)
	r.tick()
	r.tick()
	if r.to(id, "a").Failed != 0 || r.to(id, "a").BlockedSince.IsZero() {
		t.Fatalf("%+v", r.to(id, "a"))
	}
	r.age(25 * time.Hour)
	var out strings.Builder
	for range 4 {
		out.WriteString(r.tick())
	}
	if r.to(id, "a").Failed != 3 || strings.Count(out.String(), id+": giving up on session a after 3 failed attempts") != 1 {
		t.Fatalf("%+v:\n%s", r.to(id, "a"), out.String())
	}
}

// lineOf is the line of text that holds sub.
func lineOf(text, sub string) string {
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, sub) {
			return l
		}
	}
	return ""
}

func saveTestState(t *testing.T, r *deckRig, s watchState) {
	t.Helper()
	if err := saveWatchState(filepath.Join(r.home, "watch.json"), s); err != nil {
		t.Fatal(err)
	}
}
