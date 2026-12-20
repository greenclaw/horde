package watch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// peekFake puts a wrapper over the rig's fake agent-deck that answers `inbox peek --json <id>` from
// $FAKE/peek.<id> (`[]` when absent; the file peek.fail makes it exit 1) and counts the calls in $FAKE/peeks.
func (r *deckRig) peekFake() {
	r.t.Helper()
	real := filepath.Join(r.bin, "agent-deck")
	if err := os.Rename(real, real+".real"); err != nil {
		r.t.Fatal(err)
	}
	testkit.Executable(r.t, real, `#!/bin/sh
if [ "$1" = -p ]; then n=3; else n=1; fi
eval "sub=\${$n} verb=\${$((n+1))} who=\${$((n+3))}"
if [ "$sub $verb" = "inbox peek" ]; then
  echo "$*" >> "$FAKE/peeks"
  [ ! -e "$FAKE/peek.fail" ] || { echo "database is locked" >&2; exit 1; }
  cat "$FAKE/peek.$who" 2>/dev/null || echo '[]'
  exit 0
fi
if [ "$sub $verb" = "inbox dead-letter" ]; then
  echo "$*" >> "$FAKE/deadletters"
  [ ! -e "$FAKE/dead.fail" ] || { echo "no such table" >&2; exit 1; }
  case "$*" in *"--store dead-letter"*) ;; *) echo "not limited to the dead-letter store" >&2; exit 1 ;; esac
  grep -q '"store":"unowned"' "$FAKE/dead" 2>/dev/null && { echo '[]'; exit 0; }
  cat "$FAKE/dead" 2>/dev/null || echo '[]'
  exit 0
fi
exec "$0.real" "$@"
`)
}

// pending makes the inbox of lead hold a record from child.
func (r *deckRig) pending(lead, child string) {
	r.t.Helper()
	testkit.Write(r.t, filepath.Join(r.fake, "peek."+lead), `[{"child_session_id":"`+child+`","target_session_id":"`+lead+`"}]`)
}

func (r *deckRig) peeks() int {
	b, _ := os.ReadFile(filepath.Join(r.fake, "peeks"))
	return strings.Count(string(b), "\n")
}

// claudeChildRig: a lead and a Claude executor CC1 of it with a claimed completion.
func claudeChildRig(t *testing.T, childTool string) (*deckRig, string, string) {
	r := newDeckRig(t)
	r.peekFake()
	r.registerRepos(r.main)
	r.tick() // seed the empty repo
	wt := r.taskTree("feature/task/CC1", "CC1")
	child := fakeFullSession{id: "exec-cc", title: "CC1", profile: "personal", path: wt, status: "waiting", tool: childTool, parentID: "lead-1", claude: "cc-sess-1"}
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"}, child)
	dir := r.writeBrief(r.main, "CC1", "my-lead")
	r.writeStopCheck(dir, report.StopCheck{OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1", CheckedAt: time.Now().Add(-10 * time.Minute).Format(time.RFC3339Nano)})
	return r, dir, wt
}

func TestWatchLeadPendingRecordOffers(t *testing.T) {
	r, _, _ := claudeChildRig(t, "claude")
	r.pending("lead-1", "exec-cc")
	r.tick()
	if got := r.sent("lead-1"); !strings.Contains(got, "CC1: executor claimed completion") {
		t.Fatalf("a busy lead with a pending record was not told:\n%s", got)
	}
	if r.peeks() != 1 {
		t.Fatalf("peeks = %d, want 1", r.peeks())
	}
}

func TestWatchLeadSeenRecordSkippedForGood(t *testing.T) {
	r, _, _ := claudeChildRig(t, "claude")
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("no pending record, yet sent:\n%s", r.sent("lead-1"))
	}
	var id string
	for k, m := range r.offered() {
		if o := m["lead-1"]; o != nil && o.LeftToDeck {
			id = k
		}
	}
	if id == "" || r.state().ExecTasks[id] == "" {
		t.Fatalf("the skip was not marked with its task: %+v", r.state())
	}
	// The executor session is removed (horde done): the claim must not come back.
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick()
	r.age(2 * reofferAfter)
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("an accepted executor's claim came back:\n%s", r.sent("lead-1"))
	}
}

func TestWatchLeadPeekFailureOffersAndWarnsOnce(t *testing.T) {
	r, _, _ := claudeChildRig(t, "claude")
	// a second Claude child of the same lead: one peek, one warning
	wt2 := r.taskTree("feature/task/CC2", "CC2")
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-cc", title: "CC1", profile: "personal", path: filepath.Join(filepath.Dir(r.main), "feature-task-CC1"), status: "waiting", tool: "claude", parentID: "lead-1", claude: "cc-sess-1"},
		fakeFullSession{id: "exec-cc2", title: "CC2", profile: "personal", path: wt2, status: "waiting", tool: "claude", parentID: "lead-1", claude: "cc-sess-2"},
	)
	dir2 := r.writeBrief(r.main, "CC2", "my-lead")
	r.writeStopCheck(dir2, report.StopCheck{OK: true, Tree: wt2, Session: "cc-sess-2", ReportSHA256: "s2", Head: "h2"})
	testkit.Write(t, filepath.Join(r.fake, "peek.fail"), "")
	out := r.tick()
	if got := r.sent("lead-1"); !strings.Contains(got, "CC1:") || !strings.Contains(got, "CC2:") {
		t.Fatalf("a failed peek must offer both:\n%s", got)
	}
	if n := strings.Count(out, "inbox peek of lead-1"); n != 1 || r.peeks() != 1 {
		t.Fatalf("warnings = %d, peeks = %d, want 1 and 1:\n%s", n, r.peeks(), out)
	}
}

func TestWatchLeadNonClaudeChildNoPeek(t *testing.T) {
	r, _, _ := claudeChildRig(t, "antigravity")
	r.tick()
	if got := r.sent("lead-1"); !strings.Contains(got, "CC1: executor claimed completion") {
		t.Fatalf("a non-Claude child must be offered as before:\n%s", got)
	}
	if r.peeks() != 0 {
		t.Fatalf("peeked for a non-Claude child: %d", r.peeks())
	}
}

func TestWatchLeadYoungClaimNotMarked(t *testing.T) {
	r, dir, wt := claudeChildRig(t, "claude")
	r.writeStopCheck(dir, report.StopCheck{OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1", CheckedAt: time.Now().Format(time.RFC3339Nano)})
	r.tick()
	if r.sends() != 0 || len(r.offered()) != 0 {
		t.Fatalf("a young claim without a record was sent or marked: %+v", r.state().Offers)
	}
	r.pending("lead-1", "exec-cc") // the record shows up on the next tick
	r.tick()
	if got := r.sent("lead-1"); !strings.Contains(got, "CC1: executor claimed completion") {
		t.Fatalf("the record arrived but the lead was not told:\n%s", got)
	}
}

func TestWatchLeadPeekAnswers(t *testing.T) {
	for _, c := range []struct {
		name, answer string
		offered      bool
	}{
		{"null", "null", false},
		{"empty", "", false},
		{"parent record without child key", `[{"target_kind":"parent"}]`, true},
		{"other kinds only", `[{"target_kind":"conductor"},{"from_status":"running"}]`, false},
		{"other child only", `[{"child_session_id":"other"}]`, false},
		{"garbage", "{", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _, _ := claudeChildRig(t, "claude")
			testkit.Write(t, filepath.Join(r.fake, "peek.lead-1"), c.answer)
			out := r.tick()
			if got := strings.Contains(r.sent("lead-1"), "CC1:"); got != c.offered {
				t.Fatalf("offered = %v, want %v:\n%s", got, c.offered, out)
			}
			if warned := strings.Contains(out, "inbox peek of lead-1"); warned != c.offered {
				t.Fatalf("warned = %v, want %v:\n%s", warned, c.offered, out)
			}
		})
	}
}

func TestWatchLeadDeadLetterCountsAsPending(t *testing.T) {
	r, _, _ := claudeChildRig(t, "claude")
	testkit.Write(t, filepath.Join(r.fake, "dead"), `[{"store":"dead-letter","child_session_id":"exec-cc"}]`)
	r.tick()
	if got := r.sent("lead-1"); !strings.Contains(got, "CC1: executor claimed completion") {
		t.Fatalf("a dead-lettered completion must be offered:\n%s", got)
	}
}

func TestWatchLeadDeadLetterListFailsOffers(t *testing.T) {
	r, _, _ := claudeChildRig(t, "claude")
	testkit.Write(t, filepath.Join(r.fake, "dead.fail"), "")
	out := r.tick()
	if !strings.Contains(r.sent("lead-1"), "CC1:") || !strings.Contains(out, "inbox dead-letter list of lead-1") {
		t.Fatalf("a failed dead-letter list must offer and warn:\n%s", out)
	}
}

func TestWatchLeadClaimCrossesGrace(t *testing.T) {
	r, dir, wt := claudeChildRig(t, "claude")
	sc := report.StopCheck{OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1"}
	// checked 30 s short of a full grace ago: still young
	sc.CheckedAt = time.Now().Add(-recordGrace + 30*time.Second).Format(time.RFC3339Nano)
	r.writeStopCheck(dir, sc)
	r.tick()
	if len(r.offered()) != 0 {
		t.Fatalf("marked while young: %+v", r.state().Offers)
	}
	sc.CheckedAt = time.Now().Add(-recordGrace - 30*time.Second).Format(time.RFC3339Nano) // the same claim, now past the line
	r.writeStopCheck(dir, sc)
	r.tick()
	marked := false
	for _, m := range r.offered() {
		marked = marked || m["lead-1"] != nil && m["lead-1"].LeftToDeck
	}
	if !marked || r.sends() != 0 {
		t.Fatalf("not marked after the grace: marked=%v sends=%d", marked, r.sends())
	}
}

func TestWatchLeadUnownedRecordNotPending(t *testing.T) {
	r, _, _ := claudeChildRig(t, "claude")
	// the fake honours --store like agent-deck: only dead-letter records are answered
	testkit.Write(t, filepath.Join(r.fake, "dead"), `[{"store":"unowned","child_session_id":"exec-cc"}]`)
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("a stale unowned record counted as pending:\n%s", r.sent("lead-1"))
	}
}

func TestWatchLeadLeftToDeckCountsAsDeliveredAcrossLeadsAndNewClaimOffers(t *testing.T) {
	r, dir, wt := claudeChildRig(t, "claude")
	sc1 := report.StopCheck{OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1"}
	id1 := claimedEventID(repo.Canon(dir), sc1)

	// Tick 1: claim seen while Claude child is live and inbox is drained -> skipped via LeftToDeck.
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("expected skip while child is live, sent:\n%s", r.sent("lead-1"))
	}
	if o := r.offered()[id1]["lead-1"]; o == nil || !o.LeftToDeck {
		t.Fatalf("expected LeftToDeck on %s for lead-1, got %+v", id1, r.offered())
	}

	// Remove executor session: same lead gets nothing.
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("removed session re-offered to same lead:\n%s", r.sent("lead-1"))
	}

	// Replace lead session (e.g. restarted lead with new session ID) and add another live lead:
	// LeftToDeck counts as delivered in watch state, so the same claim is still not offered.
	r.sessionsFull(
		fakeFullSession{id: "lead-2", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "lead-3", title: "other-lead", profile: "personal", path: r.wt, status: "waiting"},
	)
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("removed session re-offered after lead replacement: lead-2=%q lead-3=%q", r.sent("lead-2"), r.sent("lead-3"))
	}

	// A new claim (new stop-check) on the same task is offered, and the old LeftToDeck entry is pruned.
	sc2 := report.StopCheck{
		OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s2", Head: "h2",
		CheckedAt: time.Now().Format(time.RFC3339Nano),
	}
	r.writeStopCheck(dir, sc2)
	id2 := claimedEventID(repo.Canon(dir), sc2)
	r.tick()
	if r.sends() != 1 || r.received("lead-2", id2) != 1 || r.sent("lead-3") != "" {
		t.Fatalf("new claim not offered to lead-2: sends=%d lead-2=%q lead-3=%q", r.sends(), r.sent("lead-2"), r.sent("lead-3"))
	}
	if r.offered()[id1] != nil {
		t.Fatalf("old LeftToDeck offer %s was not pruned after new claim: %+v", id1, r.offered())
	}
}

func TestWatchLeadLeftToDeckClearsRetryAfterPriorFailure(t *testing.T) {
	r, dir, wt := claudeChildRig(t, "claude")
	id := claimedEventID(repo.Canon(dir), report.StopCheck{OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1"})
	r.pending("lead-1", "exec-cc")
	testkit.Write(t, filepath.Join(r.fake, "fail.lead-1"), "")

	// Tick 1: pending record + failed send leaves Retry=true on lead-1.
	r.tick()
	if r.sent("lead-1") != "" || !r.to(id, "lead-1").Retry {
		t.Fatalf("expected failed send with Retry=true, sent=%q offer=%+v", r.sent("lead-1"), r.to(id, "lead-1"))
	}

	// Tick 2: lead drains inbox and sends work again -> watch marks LeftToDeck and clears Retry.
	testkit.Write(t, filepath.Join(r.fake, "peek.lead-1"), "[]")
	if err := os.Remove(filepath.Join(r.fake, "fail.lead-1")); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if r.sent("lead-1") != "" {
		t.Fatalf("expected LeftToDeck skip after inbox drained, got:\n%s", r.sent("lead-1"))
	}

	// Tick 3: executor session removed -> must not re-offer even though an earlier attempt had failed.
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick()
	if r.sent("lead-1") != "" {
		t.Fatalf("stale Retry caused re-offer after LeftToDeck and session removal:\n%s", r.sent("lead-1"))
	}
}

func TestWatchLeadClaimFirstSeenAfterSessionRemovedStillOffers(t *testing.T) {
	r := newDeckRig(t)
	r.peekFake()
	r.registerRepos(r.main)
	r.tick() // seed empty repo

	wt := r.taskTree("feature/task/CC1", "CC1")
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	dir := r.writeBrief(r.main, "CC1", "my-lead")
	sc := report.StopCheck{
		OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1",
		CheckedAt: time.Now().Add(-10 * time.Minute).Format(time.RFC3339Nano),
	}
	r.writeStopCheck(dir, sc)

	r.tick()
	if r.sends() != 1 || r.received("lead-1", claimedEventID(repo.Canon(dir), sc)) != 1 {
		t.Fatalf("claim first seen after session removal was not offered: sends=%d msg=%q", r.sends(), r.sent("lead-1"))
	}
}

func TestWatchLeadLeftToDeckSkipsOtherFallbackLeadsInSameTick(t *testing.T) {
	r, dir, wt := claudeChildRig(t, "claude")
	// Brief names a missing lead so resolveExecRecipients falls back to all live repo leads;
	// put the non-parent lead first so it would be offered if LeftToDeck only skipped the parent inside the loop.
	brief := filepath.Join(dir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Lead session: my-lead", "Lead session: ghost", 1))
	r.sessionsFull(
		fakeFullSession{id: "lead-other", title: "other-lead", profile: "personal", path: r.wt, status: "waiting"},
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-cc", title: "CC1", profile: "personal", path: wt, status: "waiting", tool: "claude", parentID: "lead-1", claude: "cc-sess-1"},
	)

	r.tick()
	if r.sends() != 0 {
		t.Fatalf("fallback lead got claim already seen by parent: other=%q lead-1=%q", r.sent("lead-other"), r.sent("lead-1"))
	}
}

func TestWatchLeadGraceSkipLeavesClaimUnmarkedIfParentDisappears(t *testing.T) {
	r, dir, wt := claudeChildRig(t, "claude")
	brief := filepath.Join(dir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Lead session: my-lead", "Lead session: ghost", 1))
	sc := report.StopCheck{
		OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1",
		CheckedAt: time.Now().Format(time.RFC3339Nano), // younger than recordGrace
	}
	r.writeStopCheck(dir, sc)
	r.sessionsFull(
		fakeFullSession{id: "lead-other", title: "other-lead", profile: "personal", path: r.wt, status: "waiting"},
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-cc", title: "CC1", profile: "personal", path: wt, status: "waiting", tool: "claude", parentID: "lead-1", claude: "cc-sess-1"},
	)

	// Tick 1: inside recordGrace, neither lead gets the claim and LeftToDeck is NOT marked.
	r.tick()
	if r.sends() != 0 || len(r.offered()) != 0 {
		t.Fatalf("grace tick sent or marked: sends=%d offers=%+v", r.sends(), r.offered())
	}

	// Parent disappears before grace finishes: Tick 2 offers the claim to the remaining fallback lead.
	r.sessionsFull(
		fakeFullSession{id: "lead-other", title: "other-lead", profile: "personal", path: r.wt, status: "waiting"},
		fakeFullSession{id: "exec-cc", title: "CC1", profile: "personal", path: wt, status: "waiting", tool: "claude", parentID: "lead-1", claude: "cc-sess-1"},
	)
	r.tick()
	if r.received("lead-other", claimedEventID(repo.Canon(dir), sc)) != 1 {
		t.Fatalf("fallback lead did not receive claim after parent disappeared: %q", r.sent("lead-other"))
	}
}

func TestWatchLeadGraceSkipThenChildRemovedOffersNothing(t *testing.T) {
	r, dir, wt := claudeChildRig(t, "claude")
	sc1 := report.StopCheck{
		OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1",
		CheckedAt: time.Now().Format(time.RFC3339Nano), // younger than recordGrace
	}
	r.writeStopCheck(dir, sc1)
	id1 := claimedEventID(repo.Canon(dir), sc1)

	// Tick 1: young claim, live Claude child, clean inbox -> skipped in grace (not in Offers yet).
	r.tick()
	if r.sends() != 0 || len(r.offered()) != 0 {
		t.Fatalf("grace tick sent or marked Offers: sends=%d offers=%+v", r.sends(), r.offered())
	}

	// Lead accepts and removes the executor before the next tick: parent must not be re-offered.
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("child removed after grace skip re-offered to parent:\n%s", r.sent("lead-1"))
	}
	if o := r.offered()[id1]["lead-1"]; o == nil || !o.LeftToDeck {
		t.Fatalf("expected promotion to LeftToDeck after child removal, offers=%+v", r.offered())
	}
	if r.state().GraceSkipped[id1] != "" {
		t.Fatalf("GraceSkipped not cleared after promotion: %+v", r.state().GraceSkipped)
	}

	// Lead replaced later: still delivered, nothing offered; a new stop-check IS offered.
	r.sessionsFull(fakeFullSession{id: "lead-2", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("re-offered after lead replacement: %q", r.sent("lead-2"))
	}
	sc2 := report.StopCheck{
		OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s2", Head: "h2",
		CheckedAt: time.Now().Format(time.RFC3339Nano),
	}
	r.writeStopCheck(dir, sc2)
	r.tick()
	if r.sends() != 1 || r.received("lead-2", claimedEventID(repo.Canon(dir), sc2)) != 1 {
		t.Fatalf("new stop-check not offered: sends=%d msg=%q", r.sends(), r.sent("lead-2"))
	}
}

func TestWatchLeadGraceSkipThenBothParentAndChildRemovedOffersFallback(t *testing.T) {
	r, dir, wt := claudeChildRig(t, "claude")
	brief := filepath.Join(dir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Lead session: my-lead", "Lead session: ghost", 1))
	sc := report.StopCheck{
		OK: true, Tree: wt, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1",
		CheckedAt: time.Now().Format(time.RFC3339Nano),
	}
	r.writeStopCheck(dir, sc)
	r.sessionsFull(
		fakeFullSession{id: "lead-other", title: "other-lead", profile: "personal", path: r.wt, status: "waiting"},
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-cc", title: "CC1", profile: "personal", path: wt, status: "waiting", tool: "claude", parentID: "lead-1", claude: "cc-sess-1"},
	)

	// Tick 1: skipped in grace for lead-1.
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("grace tick sent: %d", r.sends())
	}

	// Both parent and child vanish before Tick 2: fallback lead must still get the claim.
	r.sessionsFull(fakeFullSession{id: "lead-other", title: "other-lead", profile: "personal", path: r.wt, status: "waiting"})
	r.tick()
	if r.received("lead-other", claimedEventID(repo.Canon(dir), sc)) != 1 {
		t.Fatalf("fallback lead did not get claim after parent and child vanished: %q", r.sent("lead-other"))
	}
}
