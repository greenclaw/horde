package watch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/feedback"
	"github.com/greenclaw/horde/internal/testkit"
)

func (r *deckRig) claim(id string) takeClaim {
	r.t.Helper()
	var c takeClaim
	if err := json.Unmarshal([]byte(testkit.Read(r.t, filepath.Join(r.home, "claims", id+".json"))), &c); err != nil {
		r.t.Fatal(err)
	}
	return c
}

// take runs `horde take` and checks the exit code and a part of the output.
func (r *deckRig) take(code int, substr string, args ...string) {
	r.t.Helper()
	got, out := horde(r.t, append([]string{"take"}, args...)...)
	if got != code || !strings.Contains(out, substr) {
		r.t.Fatalf("take %v: want %d with %q, got %d: %s", args, code, substr, got, out)
	}
}

func TestTakeCreatesAndRenews(t *testing.T) {
	r := newDeckRig(t)
	id := r.note("a")
	r.take(0, "took "+id, id)
	c := r.claim(id)
	if c.ID != id || c.Session != "me" || c.Profile != "personal" || c.At.IsZero() || c.DoneAt != nil {
		t.Fatalf("%+v", c)
	}
	if d := c.LeaseUntil.Sub(c.At); d != 2*time.Hour {
		t.Fatalf("lease %v", d)
	}
	raw := testkit.Read(t, filepath.Join(r.home, "claims", id+".json"))
	for _, key := range []string{`"id"`, `"session"`, `"profile"`, `"at"`, `"lease_until"`} {
		if !strings.Contains(raw, key) {
			t.Errorf("missing %s in %s", key, raw)
		}
	}
	r.claimed(id, "me", time.Minute, false)
	r.take(0, "renewed "+id, id)
	if left := time.Until(r.claim(id).LeaseUntil); left < time.Hour {
		t.Errorf("not renewed: %v", left)
	}
}

func TestTakeHold(t *testing.T) {
	r := newDeckRig(t)
	id := r.note("a")
	r.take(0, "held "+id+", lease until ", "--hold", id)
	if c := r.claim(id); c.LeaseUntil.Sub(c.At) != 7*24*time.Hour {
		t.Fatalf("lease %v", c.LeaseUntil.Sub(c.At))
	}
	r.take(0, "held "+id, "--hold", id) // renews the caller's own claim for another 7 days
	r.take(0, "renewed "+id, id)        // a plain take never shortens the caller's own lease
	if left := time.Until(r.claim(id).LeaseUntil); left < 6*24*time.Hour {
		t.Errorf("a plain take shortened the held lease: %v", left)
	}
	r.take(0, "held "+id, "--hold", id)
	r.take(0, "done "+id, "--done", id) // --done works on a held claim
	rel := r.note("b")
	r.take(0, "held "+rel, "--hold", rel)
	r.take(0, "released "+rel, "--release", rel) // --release works on a held claim
	// another live session's valid claim still refuses --hold
	r.sessions(fakeSession{"other", "default", r.main, "waiting"})
	other := r.note("c")
	r.claimed(other, "other", 7*24*time.Hour, false)
	r.take(1, "held by session other", "--hold", other)
	if r.claim(other).Session != "other" {
		t.Error("the claim changed")
	}
	// every --hold success path prints held: taking over an expired claim, a dead holder, an unreadable file
	exp := r.note("d")
	r.claimed(exp, "gone", -time.Minute, false)
	r.take(0, "held "+exp+", lease until ", "--hold", exp)
	if c := r.claim(exp); c.LeaseUntil.Sub(c.At) != 7*24*time.Hour {
		t.Errorf("take-over lease %v", c.LeaseUntil.Sub(c.At))
	}
	r.sessions(fakeSession{"dead", "default", r.main, "stopped"})
	dead := r.note("e")
	r.claimed(dead, "dead", time.Hour, false)
	r.take(0, "held "+dead+", lease until ", "--hold", dead)
	cut := r.note("f")
	testkit.Write(t, filepath.Join(r.home, "claims", cut+".json"), "")
	r.take(0, "held "+cut+", lease until ", "--hold", cut)
}

func TestTakeHoldChecksKnownEvent(t *testing.T) {
	r := newDeckRig(t)
	// Unknown ids refuse with the exact text of plain take and write no claim file.
	for _, unknown := range []string{"fb-0000000000", "banana", "ex-unknown000"} {
		takeCode, takeOut := horde(t, "take", unknown)
		holdCode, holdOut := horde(t, "take", "--hold", unknown)
		if takeCode != 1 || holdCode != 1 || holdOut != takeOut {
			t.Fatalf("%s: take=(%d, %q) hold=(%d, %q), want both exit 1 with same text", unknown, takeCode, takeOut, holdCode, holdOut)
		}
		if !strings.Contains(holdOut, "not a current event") {
			t.Fatalf("%s: unexpected refusal %q", unknown, holdOut)
		}
		if entries, err := os.ReadDir(filepath.Join(r.home, "claims")); !errors.Is(err, os.ErrNotExist) && (err != nil || len(entries) != 0) {
			t.Fatalf("%s: claims dir not empty: %v (err %v)", unknown, entries, err)
		}
	}

	// Corrupt claim file for an unknown id is refused and left unchanged.
	badClaim := filepath.Join(r.home, "claims", "fb-0000000000.json")
	if err := os.MkdirAll(filepath.Dir(badClaim), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, badClaim, "{bad")
	takeCode, takeOut := horde(t, "take", "fb-0000000000")
	holdCode, holdOut := horde(t, "take", "--hold", "fb-0000000000")
	if takeCode != 1 || holdCode != 1 || holdOut != takeOut {
		t.Fatalf("corrupt unknown: take=(%d, %q) hold=(%d, %q)", takeCode, takeOut, holdCode, holdOut)
	}
	if raw := testkit.Read(t, badClaim); raw != "{bad" {
		t.Fatalf("corrupt unknown claim changed: %q", raw)
	}

	// Known, unclaimed id works with a 7-day lease.
	id := r.note("known")
	r.take(0, "held "+id+", lease until ", "--hold", id)
	if c := r.claim(id); c.Session != "me" || c.LeaseUntil.Sub(c.At) != 7*24*time.Hour {
		t.Fatalf("known claim: %+v", c)
	}

	// Renews an own claim even when its event is no longer listed.
	pruned := "ex-pruned0000"
	r.claimed(pruned, "me", time.Minute, false)
	r.take(0, "held "+pruned+", lease until ", "--hold", pruned)
	if left := time.Until(r.claim(pruned).LeaseUntil); left < 6*24*time.Hour {
		t.Fatalf("own pruned claim not renewed: %v", left)
	}
}

func TestTakeRefusesLiveHolder(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"other", "default", r.main, "waiting"})
	id := r.note("a")
	r.claimed(id, "other", time.Hour, false)
	r.take(1, "held by session other", id)
	if r.claim(id).Session != "other" {
		t.Error("the claim changed")
	}
}

func TestTakeOverDeadOrExpired(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(
		fakeSession{"stopped", "default", r.main, "stopped"},
		fakeSession{"errored", "default", r.main, "error"},
		fakeSession{"live", "default", r.main, "running"},
	)
	for holder, why := range map[string]string{"stopped": "not live", "errored": "not live", "removed": "not live", "live": "lease expired"} {
		lease := time.Hour
		if holder == "live" {
			lease = -time.Second
		}
		id := r.note(holder)
		r.claimed(id, holder, lease, false)
		r.take(0, "took over "+id+" from session "+holder+" (profile personal): "+why, id)
		if r.claim(id).Session != "me" {
			t.Errorf("%s: claim not rewritten", holder)
		}
	}
	// A claim file cut short by a crash holds nobody.
	cut := r.note("cut")
	testkit.Write(t, filepath.Join(r.home, "claims", cut+".json"), "")
	r.take(0, "took over "+cut, cut)
}

func TestTakeRefusesWhenTheHolderCannotBeChecked(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"other", "default", r.main, "waiting"})
	id := r.note("a")
	r.claimed(id, "other", time.Hour, false)
	if err := os.Remove(filepath.Join(r.fake, "profile.default.json")); err != nil {
		t.Fatal(err)
	}
	r.take(1, "cannot check", id)
	if err := os.Remove(filepath.Join(r.fake, "all.json")); err != nil {
		t.Fatal(err)
	}
	r.take(1, "cannot check", id)
	if r.claim(id).Session != "other" {
		t.Error("the claim changed")
	}
}

// A holder with a cached status is as live as its tmux session.
func TestTakeHolderLivenessAsksTmux(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"other", "default", r.main, "error@cached"})
	id := r.note("a")
	r.claimed(id, "other", time.Hour, false)
	r.alive("other")
	r.take(1, "held by session other", id)
	testkit.Write(t, filepath.Join(r.fake, "tmux.broken"), "")
	r.take(1, "cannot check", id)
	for _, f := range []string{"tmux.broken", "alive.ad_other"} {
		if err := os.Remove(filepath.Join(r.fake, f)); err != nil {
			t.Fatal(err)
		}
	}
	r.take(0, "not live", id)
}

func TestTakeDoneAndRelease(t *testing.T) {
	r := newDeckRig(t)
	id := r.note("a")
	r.take(1, "not claimed", "--release", id)
	r.claimed(id, "other", -time.Hour, false)
	r.take(1, "held by session other", "--release", id)
	r.take(0, "took over", id)
	r.take(0, "released "+id, "--release", id)
	if _, err := os.Stat(filepath.Join(r.home, "claims", id+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the claim is still there")
	}
	r.take(0, "took "+id, id)
	r.take(0, "done "+id, "--done", id)
	first := r.claim(id).DoneAt
	if first == nil {
		t.Fatal("no done_at")
	}
	r.take(0, "already done", "--done", id)
	r.take(0, "already done", id)
	r.take(1, "already done", "--release", id)
	if got := r.claim(id).DoneAt; got == nil || !got.Equal(*first) {
		t.Error("done_at moved")
	}
	t.Setenv("AGENTDECK_INSTANCE_ID", "second")
	r.take(1, "already done", id)
	r.take(1, "already done", "--done", id)
	if c := r.claim(id); c.Session != "me" || c.DoneAt == nil || !c.DoneAt.Equal(*first) {
		t.Errorf("second session changed done claim: %+v", c)
	}
}

func TestTakeDoneClaimsUnclaimed(t *testing.T) {
	r := newDeckRig(t)
	// Feedback note: unclaimed -> claimed and finished in one command.
	fbID := r.note("already handled")
	r.take(0, "done "+fbID, "--done", fbID)
	c := r.claim(fbID)
	if c.ID != fbID || c.Session != "me" || c.Profile != "personal" || c.At.IsZero() || c.DoneAt == nil {
		t.Fatalf("unexpected claim: %+v", c)
	}
	if d := c.LeaseUntil.Sub(c.At); d != 2*time.Hour {
		t.Fatalf("lease %v", d)
	}
	r.take(0, "already done", "--done", fbID)

	// Reminder: unclaimed -> claimed and finished in one command.
	today := time.Now().Format("2006-01-02")
	rmID, err := recordReminder(reminderRow{Due: today, Repo: r.main, Text: "check"})
	if err != nil {
		t.Fatal(err)
	}
	r.take(0, "done "+rmID, "--done", rmID)
	if c := r.claim(rmID); c.Session != "me" || c.DoneAt == nil {
		t.Fatalf("reminder claim: %+v", c)
	}

	// Unclaimed ex- and ow- watch notices in watch.json -> claimed and finished.
	exID, owID := "ex-bbbbbbbbbb", "ow-bbbbbbbbbb"
	st := watchState{Offers: map[string]map[string]*watchOffer{
		exID: {"lead": {}},
		owID: {"lead": {}},
	}}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(r.home, "watch.json"), string(b))
	r.take(0, "done "+exID, "--done", exID)
	r.take(0, "done "+owID, "--done", owID)
	if r.claim(exID).DoneAt == nil || r.claim(owID).DoneAt == nil {
		t.Fatal("expected done_at on watch notices")
	}

	// Corrupt/truncated claim file for a known event -> overwritten and finished.
	cut := r.note("cut")
	testkit.Write(t, filepath.Join(r.home, "claims", cut+".json"), "")
	r.take(0, "done "+cut+" (claim file was unreadable)", "--done", cut)
	if c := r.claim(cut); c.Session != "me" || c.DoneAt == nil {
		t.Fatalf("corrupt claim not finished: %+v", c)
	}

	// Already-claimed ex- notice later pruned from watch.json still finishes cleanly.
	pruned := "ex-pruned0000"
	r.claimed(pruned, "me", time.Hour, false)
	r.take(0, "done "+pruned, "--done", pruned)
	if r.claim(pruned).DoneAt == nil {
		t.Fatal("expected done_at on already-claimed pruned notice")
	}
	r.take(0, "already done", "--done", pruned)

	// Unknown / non-current events are refused without writing a claim.
	r.take(1, "not a current event", "--done", "fb-0000000000")
	r.take(1, "not a current event", "--done", "rm-0000000000")
	r.take(1, "no longer in the watch state", "--done", "ex-unknown000")
	r.take(1, "not a current event", "--done", "ow-unknown000")
	for _, unknown := range []string{"fb-0000000000", "rm-0000000000", "ex-unknown000", "ow-unknown000"} {
		if _, err := os.Stat(filepath.Join(r.home, "claims", unknown+".json")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unknown %s wrote a claim file", unknown)
		}
	}
	// Corrupt claim file for an unknown event is refused and not overwritten.
	testkit.Write(t, filepath.Join(r.home, "claims", "fb-0000000000.json"), "{bad")
	r.take(1, "not a current event", "--done", "fb-0000000000")
	if raw := testkit.Read(t, filepath.Join(r.home, "claims", "fb-0000000000.json")); raw != "{bad" {
		t.Errorf("corrupt unknown claim changed: %q", raw)
	}

	// Non-note feedback row is refused.
	if err := feedback.RecordFeedback(feedback.FeedbackRow{Kind: "stop-refused", Text: "refusal"}); err != nil {
		t.Fatal(err)
	}
	var refusalID string
	for _, row := range testkit.FbRows[feedback.FeedbackRow](t, r.home) {
		if row.Kind == "stop-refused" {
			refusalID = feedback.FeedbackID(row)
		}
	}
	r.take(1, "not a current event", "--done", refusalID)

	// Unreadable watch.json refuses an unclaimed ex- notice.
	testkit.Write(t, filepath.Join(r.home, "watch.json"), "{not json")
	r.take(1, "watch state", "--done", "ex-unreadable")
}

func TestTakeDoneLeaseAndLiveness(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(
		fakeSession{"live", "default", r.main, "waiting"},
		fakeSession{"stopped", "default", r.main, "stopped"},
		fakeSession{"errored", "default", r.main, "error"},
		fakeSession{"cached", "default", r.main, "error@cached"},
	)

	// Another live session holding a valid lease refuses --done with today's refusal text.
	liveID := r.note("live holder")
	r.claimed(liveID, "live", time.Hour, false)
	r.take(1, "held by session live (profile personal), only the holder may do this", "--done", liveID)
	if c := r.claim(liveID); c.Session != "live" || c.DoneAt != nil {
		t.Fatalf("live holder's claim changed: %+v", c)
	}

	// Expired lease (even on a live holder) and dead/missing holders are claimed and finished, naming holder and reason.
	for _, tc := range []struct {
		holder string
		lease  time.Duration
		why    string
	}{
		{"live", -time.Second, "lease expired"},
		{"stopped", time.Hour, "not live in agent-deck"},
		{"errored", time.Hour, "not live in agent-deck"},
		{"removed", time.Hour, "not live in agent-deck"},
	} {
		id := r.note(tc.holder + fmt.Sprint(tc.lease))
		r.claimed(id, tc.holder, tc.lease, false)
		r.take(0, fmt.Sprintf("done %s (took over from session %s (profile personal): %s)", id, tc.holder, tc.why), "--done", id)
		if c := r.claim(id); c.Session != "me" || c.DoneAt == nil {
			t.Errorf("%s (%v): claim not finished: %+v", tc.holder, tc.lease, c)
		}
	}

	// Already done by another (even dead/expired) session stays done and refuses --done.
	doneOther := r.note("done by other")
	r.claimed(doneOther, "removed", -time.Hour, true)
	origDone := r.claim(doneOther).DoneAt
	r.take(1, "already done by session removed", "--done", doneOther)
	if c := r.claim(doneOther); c.Session != "removed" || c.DoneAt == nil || !c.DoneAt.Equal(*origDone) {
		t.Fatalf("done claim changed: %+v", c)
	}

	// Cached status asks tmux: live refuses, broken tmux refuses, dead tmux finishes.
	cachedID := r.note("cached")
	r.claimed(cachedID, "cached", time.Hour, false)
	r.alive("cached")
	r.take(1, "held by session cached (profile personal), only the holder may do this", "--done", cachedID)
	testkit.Write(t, filepath.Join(r.fake, "tmux.broken"), "")
	r.take(1, "cannot check", "--done", cachedID)
	for _, f := range []string{"tmux.broken", "alive.ad_cached"} {
		if err := os.Remove(filepath.Join(r.fake, f)); err != nil {
			t.Fatal(err)
		}
	}
	r.take(0, fmt.Sprintf("done %s (took over from session cached (profile personal): not live in agent-deck)", cachedID), "--done", cachedID)
	if c := r.claim(cachedID); c.Session != "me" || c.DoneAt == nil {
		t.Fatalf("dead cached claim not finished: %+v", c)
	}

	// Unreadable agent-deck state refuses --done on another session's active lease.
	uncheckable := r.note("uncheckable")
	r.claimed(uncheckable, "live", time.Hour, false)
	if err := os.Remove(filepath.Join(r.fake, "profile.default.json")); err != nil {
		t.Fatal(err)
	}
	r.take(1, "cannot check", "--done", uncheckable)
	if err := os.Remove(filepath.Join(r.fake, "all.json")); err != nil {
		t.Fatal(err)
	}
	r.take(1, "cannot check", "--done", uncheckable)
	if c := r.claim(uncheckable); c.Session != "live" || c.DoneAt != nil {
		t.Fatalf("uncheckable claim changed: %+v", c)
	}
}

func TestTakeDoneConcurrentExactlyOneWinner(t *testing.T) {
	const n = 8
	r := newDeckRig(t)
	bin := testkit.Binary(t)
	var s []fakeSession
	for i := range n {
		s = append(s, fakeSession{fmt.Sprintf("racer-%d", i), "default", r.main, "running"})
	}
	r.sessions(s...)
	for round := range 5 {
		for _, kind := range []string{"fresh", "expired", "gone", "mixed"} {
			id := r.note(fmt.Sprintf("done-%s %d", kind, round))
			switch kind {
			case "expired":
				r.claimed(id, "old", -time.Minute, false)
			case "gone":
				r.claimed(id, "old", time.Hour, false)
			}
			var wg sync.WaitGroup
			codes, outs := make([]int, n), make([]string, n)
			for i := range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					args := []string{"take", "--done", id}
					if kind == "mixed" && i%2 == 0 {
						args = []string{"take", id}
					}
					cmd := exec.Command(bin, args...)
					cmd.Env = append(os.Environ(), fmt.Sprintf("AGENTDECK_INSTANCE_ID=racer-%d", i))
					out, err := cmd.CombinedOutput()
					var ee *exec.ExitError
					if errors.As(err, &ee) {
						codes[i] = ee.ExitCode()
					} else if err != nil {
						codes[i] = -1
					}
					outs[i] = string(out)
				}()
			}
			wg.Wait()
			winners := []int{}
			for i, c := range codes {
				switch c {
				case 0:
					winners = append(winners, i)
				case 1:
				default:
					t.Fatalf("%s: exit %d: %s", id, c, outs[i])
				}
			}
			c := r.claim(id)
			if len(winners) != 1 || c.Session != fmt.Sprintf("racer-%d", winners[0]) {
				t.Fatalf("%s %s: winners %v, claim %+v\n%s", kind, id, winners, c, strings.Join(outs, ""))
			}
			if kind != "mixed" && c.DoneAt == nil {
				t.Fatalf("%s %s: winner left done_at nil: %+v", kind, id, c)
			}
		}
	}
}

func TestTakeRefusals(t *testing.T) {
	r := newDeckRig(t)
	for _, args := range [][]string{{}, {"--done"}, {"--hold"}, {"--bogus"}, {"--done", "--release"}, {"--bogus", "fb-1"}, {"fb-1", "fb-2"}} {
		r.take(64, "usage: horde take", args...)
	}
	for _, id := range []string{"../escape", "a/b", ".lock", ""} {
		r.take(1, "not an event id", id)
	}
	r.take(1, "not a current event", "fb-0000000000")
	r.take(1, "not a current event", "--done", "fb-0000000000")
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	for _, args := range [][]string{{"fb-1"}, {"--done", "fb-1"}, {"--release", "fb-1"}} {
		r.take(1, "AGENTDECK_INSTANCE_ID", args...)
	}
	if entries, _ := os.ReadDir(r.home); len(entries) != 0 {
		t.Errorf("a refusal wrote %v", entries)
	}
	// Only a note is an event.
	t.Setenv("AGENTDECK_INSTANCE_ID", "me")
	if err := feedback.RecordFeedback(feedback.FeedbackRow{Kind: "stop-refused", Text: "refusal"}); err != nil {
		t.Fatal(err)
	}
	r.take(1, "not a current event", feedback.FeedbackID(testkit.FbRows[feedback.FeedbackRow](t, r.home)[0]))
}

// Separate processes race for one id: a fresh one, one whose lease expired and one whose holder is gone.
func TestTakeConcurrentExactlyOneWinner(t *testing.T) {
	const n = 8
	r := newDeckRig(t)
	bin := testkit.Binary(t)
	var s []fakeSession
	for i := range n {
		s = append(s, fakeSession{fmt.Sprintf("racer-%d", i), "default", r.main, "running"})
	}
	r.sessions(s...)
	for round := range 5 {
		for _, kind := range []string{"fresh", "expired", "gone"} {
			id := r.note(fmt.Sprintf("%s %d", kind, round))
			switch kind {
			case "expired":
				r.claimed(id, "old", -time.Minute, false)
			case "gone":
				r.claimed(id, "old", time.Hour, false)
			}
			var wg sync.WaitGroup
			codes, outs := make([]int, n), make([]string, n)
			for i := range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					cmd := exec.Command(bin, "take", id)
					cmd.Env = append(os.Environ(), fmt.Sprintf("AGENTDECK_INSTANCE_ID=racer-%d", i))
					out, err := cmd.CombinedOutput()
					var ee *exec.ExitError
					if errors.As(err, &ee) {
						codes[i] = ee.ExitCode()
					} else if err != nil {
						codes[i] = -1
					}
					outs[i] = string(out)
				}()
			}
			wg.Wait()
			winners := []int{}
			for i, c := range codes {
				switch c {
				case 0:
					winners = append(winners, i)
				case 1:
				default:
					t.Fatalf("%s: exit %d: %s", id, c, outs[i])
				}
			}
			if len(winners) != 1 || r.claim(id).Session != fmt.Sprintf("racer-%d", winners[0]) {
				t.Fatalf("%s %s: winners %v, claim %+v\n%s", kind, id, winners, r.claim(id), strings.Join(outs, ""))
			}
		}
	}
}

func TestTakeAcceptsReminderAndRefusesUnknown(t *testing.T) {
	r := newDeckRig(t)
	today := time.Now().Format("2006-01-02")
	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	id, err := recordReminder(reminderRow{Due: today, Repo: r.main, Text: "check"})
	if err != nil {
		t.Fatal(err)
	}
	notDue, err := recordReminder(reminderRow{Due: tomorrow, Repo: r.main, Text: "future"})
	if err != nil {
		t.Fatal(err)
	}
	otherRepo, err := recordReminder(reminderRow{Due: today, Repo: t.TempDir(), Text: "other"})
	if err != nil {
		t.Fatal(err)
	}
	r.take(0, "took "+id, id)
	r.take(0, "done "+id, "--done", id)
	if r.claim(id).DoneAt == nil {
		t.Fatal("expected done_at to be set")
	}
	r.take(0, "took "+notDue, notDue)
	r.take(0, "took "+otherRepo, otherRepo)
	r.take(1, "not a current event", "rm-0000000000")
}

func TestTakeAcceptsWatchNoticeIDsAndDoneStopsTheOffer(t *testing.T) {
	r := ownerRig(t, twoIssues)
	y, m, d := time.Now().Date()
	clock(t, noon(y, m, d))
	r.registerRepos(r.main)
	r.tick() // not delivered yet: the owner id is in the state, undelivered
	owID := ownerEventID("acme/widget", r.main, noon(y, m, d).Format("2006-01-02"))
	exID := "ex-aaaaaaaaaa"
	st := r.state()
	st.Offers[exID] = map[string]*watchOffer{"lead": {}}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(r.home, "watch.json"), string(b))
	r.take(0, "took "+exID, exID)
	r.take(0, "held "+owID, "--hold", owID)
	r.take(1, "no longer in the watch state", "ex-unknown000")
	r.take(1, "has that id\n", "fb-0000000000") // a feedback or reminder id keeps today's text exactly
	r.take(1, "has that id\n", "rm-0000000000")
	r.take(1, "not a current event", "ow-unknown000")
	r.take(0, "done "+exID, "--done", exID)
	r.take(0, "done "+owID, "--done", owID)
	if r.claim(exID).DoneAt == nil || r.claim(owID).DoneAt == nil {
		t.Fatal("expected done_at")
	}
}

func TestTakeWatchIDRefusedWhenStateUnreadable(t *testing.T) {
	r := newDeckRig(t)
	testkit.Write(t, filepath.Join(r.home, "watch.json"), "{not json")
	r.take(1, "watch state", "ex-aaaaaaaaaa")
}
