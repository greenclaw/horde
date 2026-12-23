package watch

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

const spentNote = "next release: waiting (offered to every lead at v1.2.4 without a proven delivery)"

// remind records an on-release reminder, which must succeed, and returns its id and what stood on stderr.
func remind(t *testing.T, args ...string) (id, stderr string) {
	t.Helper()
	var out, errb strings.Builder
	if code := RunRemind(append([]string{"--on-release"}, args...), &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	return strings.TrimSpace(out.String()), errb.String()
}

// release tags commit on origin.
func (r *deckRig) release(tag, commit string) {
	r.t.Helper()
	testkit.Git(r.t, r.main, "tag", tag, commit)
	testkit.Git(r.t, r.main, "push", "-q", "origin", "refs/tags/"+tag)
}

// squashed makes a commit on a branch of its own and a squash of it on origin's main, and returns both.
func (r *deckRig) squashed() (head, squash string) {
	r.t.Helper()
	testkit.Git(r.t, r.main, "checkout", "-q", "-b", "task")
	testkit.Write(r.t, filepath.Join(r.main, "work.txt"), "x\n")
	testkit.Git(r.t, r.main, "add", "work.txt")
	testkit.Git(r.t, r.main, "commit", "-qm", "work")
	head = testkit.Git(r.t, r.main, "rev-parse", "HEAD")
	testkit.Git(r.t, r.main, "checkout", "-q", "main")
	testkit.Git(r.t, r.main, "merge", "-q", "--squash", "task")
	testkit.Git(r.t, r.main, "commit", "-qm", "work (squashed)")
	testkit.Git(r.t, r.main, "push", "-q", "origin", "HEAD:refs/heads/main")
	return head, testkit.Git(r.t, r.main, "rev-parse", "HEAD")
}

func shipJSON(t *testing.T, task, ok, head string) {
	t.Helper()
	testkit.Write(t, filepath.Join(task, "ship.json"), `{"pr":1,"ok":`+ok+`,"pr_head":"`+head+`","head":"`+head+`"}`)
}

// failGit puts a git first on PATH that fails every call holding the word and passes the others on.
func (r *deckRig) failGit(word string) {
	r.t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		r.t.Fatal(err)
	}
	testkit.Executable(r.t, filepath.Join(r.bin, "git"), "#!/bin/sh\nfor a; do [ \"$a\" != "+word+" ] || { echo '"+word+" broke' >&2; exit 128; }; done\nexec "+real+" \"$@\"\n")
}

func TestRemindOnReleaseUnprovenResendIsNotFired(t *testing.T) {
	r, task, shipped := releaseRig(t)
	id, _ := remind(t, r.main, "--task", task, "check X")
	r.release("v1.2.4", shipped)
	r.status("lead", `{"state":"uncertain"}`)
	r.tick()
	r.age(31 * time.Minute)
	r.tick() // still uncertain after the window: sent again
	if r.sends() != 2 {
		t.Fatalf("%d sends", r.sends())
	}
	r.status("lead", `{"state":"queued"}`)
	r.tick() // the second send is still queued
	if rows := rmRows(t, r.home); len(rows) != 1 || r.sends() != 2 {
		t.Fatalf("fired without a proven delivery (%d sends): %+v", r.sends(), rows)
	}
	r.status("lead", `{"state":"failed"}`)
	r.tick()
	if rows := rmRows(t, r.home); len(rows) != 1 || r.sends() != 3 {
		t.Fatalf("after the failure: %d sends, %+v", r.sends(), rows)
	}
	r.status("lead", "")
	r.tick()
	r.tick()
	rows := rmRows(t, r.home)
	if len(rows) != 2 || rows[1].Ref != id || rows[1].Tag != "v1.2.4" || r.sends() != 3 {
		t.Fatalf("landed: want it fired once, %d sends, %+v", r.sends(), rows)
	}
}

// One lead's resend in flight after a doubtful one proves nothing, so the other lead's failed send is repeated.
func TestRemindOnReleaseUnprovenLeadDoesNotStopTheOther(t *testing.T) {
	r, _, shipped := releaseRig(t)
	r.sessions(fakeSession{"a", "personal", r.main, "waiting"}, fakeSession{"b", "personal", r.wt, "waiting"})
	remind(t, r.main, "--commit", shipped, "check X")
	r.release("v1.2.4", shipped)
	r.status("a", `{"state":"uncertain"}`)
	r.status("b", `{"state":"failed"}`)
	r.tick()
	r.age(31 * time.Minute)
	r.tick()
	r.status("a", `{"state":"queued"}`)
	r.tick()
	if a, b := strings.Count(r.sent("a"), "v1.2.4 released"), strings.Count(r.sent("b"), "v1.2.4 released"); a != 2 || b != 3 {
		t.Fatalf("a %d, b %d", a, b)
	}
}

func TestRemindOnReleaseSpentNoticeComesBackWithTheNextRelease(t *testing.T) {
	for _, answer := range []string{`{"state":"submitted","settled":true}`, "unknown", "broken"} {
		t.Run(answer, func(t *testing.T) {
			r, task, shipped := releaseRig(t)
			id, _ := remind(t, r.main, "--task", task, "check X")
			r.release("v1.2.4", shipped)
			r.status("lead", answer)
			for range 5 {
				r.tick()
				r.age(3 * time.Hour) // an unreadable status is given up after two hours
			}
			if rows := rmRows(t, r.home); len(rows) != 1 || r.sends() != 3 {
				t.Fatalf("%d sends, %+v", r.sends(), rows)
			}
			if _, list := horde(t, "remind", "list"); !strings.Contains(list, id+"  "+spentNote) {
				t.Errorf("list:\n%s", list)
			}
			if out, err := handoverReminders(r.home, nil); err != nil || !strings.Contains(out, spentNote) {
				t.Errorf("handover %v:\n%s", err, out)
			}
			r.ageRelease()
			if out := r.tick(); r.sends() != 3 || !strings.Contains(out, "without a proven delivery; its checks stay waiting") {
				t.Fatalf("same release: %d sends\n%s", r.sends(), out)
			}
			r.release("v1.2.5", shipped)
			r.status("lead", "")
			r.ageRelease()
			r.tick()
			if r.sends() != 4 || !strings.Contains(r.sent("lead"), "v1.2.5 released") {
				t.Fatalf("next release: %d sends\n%s", r.sends(), r.sent("lead"))
			}
			r.tick()
			if rows := rmRows(t, r.home); len(rows) != 2 || rows[1].Ref != id {
				t.Fatalf("want it fired: %+v", rows)
			}
		})
	}
}

func TestRemindOnReleaseListNamesAnUnreadableWatchState(t *testing.T) {
	r, task, _ := releaseRig(t)
	remind(t, r.main, "--task", task, "check X")
	testkit.Write(t, filepath.Join(r.home, "watch.json"), "{")
	if code, list := horde(t, "remind", "list"); code != 0 || !strings.Contains(list, "next release: waiting (watch state unreadable)") {
		t.Fatalf("%d:\n%s", code, list)
	}
}

func TestRemindOnReleaseTaskHeadMustReachTheBase(t *testing.T) {
	r, task, _ := releaseRig(t)
	head, squash := r.squashed()
	brief := "# Task T1: x\nTicket: none - test     Lead session: lead     Base: main @ " + squash[:12] + "\n\n## Run config\nMode: session\n"
	testkit.Write(t, filepath.Join(task, "brief.md"), brief)
	shipJSON(t, task, "true", head)
	code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "x")
	if code != 1 || len(rmRows(t, r.home)) != 0 {
		t.Fatalf("a squashed head was recorded: %d %s", code, out)
	}
	for _, want := range []string{head[:12], "main", "squash or rebase", "merged elsewhere", "--commit <merge commit>"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in: %s", want, out)
		}
	}
	id, stderr := remind(t, r.main, "--task", task, "--commit", squash, "x")
	if stderr != "" {
		t.Errorf("the squash commit is in main: %s", stderr)
	}
	r.release("v1.2.4", squash)
	r.tick()
	if !strings.Contains(r.sent("lead"), id) {
		t.Errorf("not offered:\n%s", r.sent("lead"))
	}

	// a Base other than the default branch holds the head
	testkit.Git(t, r.main, "push", "-q", "origin", head+":refs/heads/dev")
	testkit.Write(t, filepath.Join(task, "brief.md"), strings.Replace(brief, "Base: main", "Base: dev", 1))
	if _, stderr := remind(t, r.main, "--task", task, "on dev"); stderr != "" {
		t.Errorf("the head is in dev: %s", stderr)
	}
}

func TestRemindOnReleaseStopCheckHead(t *testing.T) {
	r, task, shipped := releaseRig(t)
	head, _ := r.squashed()
	shipJSON(t, task, "false", shipped) // a failed ship names no head
	if code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "x"); code != 1 || !strings.Contains(out, "no commit to wait for") {
		t.Fatalf("%d %s", code, out)
	}
	r.writeStopCheck(task, report.StopCheck{OK: true, Head: head, Dirty: true})
	if code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "x"); code != 1 || !strings.Contains(out, "uncommitted") || !strings.Contains(out, "--commit") {
		t.Fatalf("dirty: %d %s", code, out)
	}
	if rows := rmRows(t, r.home); len(rows) != 0 {
		t.Fatalf("refusals wrote %+v", rows)
	}
	r.writeStopCheck(task, report.StopCheck{OK: true, Head: head})
	_, stderr := remind(t, r.main, "--task", task, "x")
	if strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, "squash or rebase") || !strings.Contains(stderr, "--commit <merge commit>") {
		t.Errorf("clean head not merged yet: %q", stderr)
	}
	if rows := rmRows(t, r.home); len(rows) != 1 || rows[0].Commit != head {
		t.Errorf("rows %+v", rows)
	}
	r.writeStopCheck(task, report.StopCheck{OK: true, Head: shipped})
	if _, stderr := remind(t, r.main, "--task", task, "y"); stderr != "" {
		t.Errorf("merged head: %q", stderr)
	}
}

func TestRemindOnReleaseExplicitCommit(t *testing.T) {
	r, _, _ := releaseRig(t)
	head, _ := r.squashed()
	_, stderr := remind(t, r.main, "--commit", head, "x")
	if strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, "squash or rebase") {
		t.Errorf("on no branch of origin: %q", stderr)
	}
	// a remote-tracking branch origin has deleted since proves nothing
	testkit.Git(t, r.main, "push", "-q", "origin", head+":refs/heads/gone")
	testkit.Git(t, r.main, "fetch", "-q", "origin", "+refs/heads/gone:refs/remotes/origin/gone")
	if _, stderr := remind(t, r.main, "--commit", head, "y"); stderr != "" {
		t.Errorf("on origin/gone: %q", stderr)
	}
	testkit.Git(t, strings.TrimSpace(testkit.Git(t, r.main, "remote", "get-url", "origin")), "update-ref", "-d", "refs/heads/gone")
	if _, stderr := remind(t, r.main, "--commit", head, "z"); !strings.Contains(stderr, "squash or rebase") {
		t.Errorf("a stale origin/gone counted: %q", stderr)
	}

	// a merge commit made on the server is not in the clone until it is fetched
	other := filepath.Join(t.TempDir(), "other")
	testkit.Git(t, r.main, "clone", "-q", "-b", "main", testkit.Git(t, r.main, "remote", "get-url", "origin"), other)
	testkit.Git(t, other, "commit", "-q", "--allow-empty", "-m", "on the server")
	testkit.Git(t, other, "push", "-q", "origin", "HEAD:refs/heads/main")
	if _, stderr := remind(t, r.main, "--commit", testkit.Git(t, other, "rev-parse", "HEAD"), "server"); stderr != "" {
		t.Errorf("server commit: %q", stderr)
	}
}

func TestRemindOnReleaseFailedFetchStillRecords(t *testing.T) {
	for name, args := range map[string][]string{"task": {"--task"}, "commit": {"--commit"}} {
		t.Run(name, func(t *testing.T) {
			r, task, shipped := releaseRig(t)
			r.failGit("fetch")
			value := task
			if name == "commit" {
				value = shipped
			}
			_, stderr := remind(t, append([]string{r.main}, append(args, value, "x")...)...)
			lines := strings.Split(strings.TrimSpace(stderr), "\n")
			if len(lines) != 2 || !strings.Contains(stderr, "branches of origin not checked") || !strings.Contains(stderr, "v1.2.3 not checked") || strings.Count(stderr, "fetch broke") != 2 {
				t.Errorf("want one line per failed check: %q", stderr)
			}
			if rows := rmRows(t, r.home); len(rows) != 1 || rows[0].Commit != shipped {
				t.Errorf("rows %+v", rows)
			}
		})
	}
}

func TestRemindOnReleaseAlreadyReleased(t *testing.T) {
	r, task, shipped := releaseRig(t)
	r.release("v1.2.4", shipped)
	for _, args := range [][]string{{"--task", task}, {"--commit", shipped}} {
		code, out := horde(t, append(append([]string{"remind", "--on-release", r.main}, args...), "x")...)
		if code != 1 || !strings.Contains(out, "already out in v1.2.4") || !strings.Contains(out, "run the check now") {
			t.Errorf("%v: %d %s", args, code, out)
		}
	}
	if rows := rmRows(t, r.home); len(rows) != 0 {
		t.Errorf("rows %+v", rows)
	}
}

func TestRemindOnReleaseReadsOriginsTagNotTheLocalOne(t *testing.T) {
	for _, kind := range []string{"lightweight", "annotated"} {
		t.Run(kind, func(t *testing.T) {
			r, task, shipped := releaseRig(t)
			remind(t, r.main, "--task", task, "check X")
			args := []string{"tag", "v1.2.4", shipped}
			if kind == "annotated" {
				args = []string{"tag", "-a", "-m", "release", "v1.2.4", shipped}
			}
			testkit.Git(t, r.main, args...)
			testkit.Git(t, r.main, "push", "-q", "origin", "refs/tags/v1.2.4")
			testkit.Git(t, r.main, "tag", "-f", "v1.2.4", "v1.2.3") // the local one moves away
			testkit.Git(t, r.main, "config", "--add", "remote.origin.fetch", "+refs/tags/*:refs/tags/*")
			before := testkit.Git(t, r.main, "show-ref", "--tags")
			out := r.tick()
			if r.sends() != 1 || !strings.Contains(r.sent("lead"), "v1.2.4 released") {
				t.Fatalf("%d sends\n%s", r.sends(), out)
			}
			if after := testkit.Git(t, r.main, "show-ref", "--tags"); after != before {
				t.Errorf("local tags written:\n%s\nwere\n%s", after, before)
			}
		})
	}
	t.Run("origin's lacks the commit", func(t *testing.T) {
		r, task, shipped := releaseRig(t)
		remind(t, r.main, "--task", task, "check X")
		r.release("v1.2.4", "v1.2.3")
		testkit.Git(t, r.main, "tag", "-f", "v1.2.4", shipped)
		if out := r.tick(); r.sends() != 0 || strings.Contains(out, "release tags of") {
			t.Fatalf("%d sends\n%s", r.sends(), out)
		}
	})
}

func TestRemindOnReleaseWithoutARecipientWarnsHourly(t *testing.T) {
	r, task, shipped := releaseRig(t)
	r.sessions()
	remind(t, r.main, "--task", task, "check X")
	r.release("v1.2.4", shipped)
	const want = "no live lead to offer it to"
	first := r.tick()
	event := r.state().ReleasePending[r.main].Event
	if strings.Count(first, want) != 1 || !strings.Contains(first, event+": "+want) {
		t.Fatalf("first tick:\n%s", first)
	}
	if out := r.tick(); strings.Contains(out, want) {
		t.Errorf("warned on a tick that read no tags:\n%s", out)
	}
	r.ageRelease()
	if out := r.tick(); strings.Count(out, want) != 1 {
		t.Errorf("an hour later:\n%s", out)
	}
	if _, list := horde(t, "remind", "list"); !strings.Contains(list, "next release: waiting  ") {
		t.Errorf("list:\n%s", list)
	}
}

func TestRemindOnReleaseCutTextSaysSo(t *testing.T) {
	r, task, shipped := releaseRig(t)
	long := strings.Repeat("a", 121)
	remind(t, r.main, "--task", task, long)
	remind(t, r.main, "--task", task, "first line\nsecond line")
	remind(t, r.main, "--task", task, "whole text")
	r.release("v1.2.4", shipped)
	r.tick()
	msg := r.sent("lead")
	for _, want := range []string{" " + long[:120] + "...", "first line...", "horde feedback show <rm id>"} {
		if !strings.Contains(msg, want) {
			t.Errorf("no %q in:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "whole text...") || strings.Contains(msg, "second line") {
		t.Errorf("message:\n%s", msg)
	}
}

// A lead that is gone with an offer still to repeat does not hide that every live lead has had its offers.
func TestRemindOnReleaseSpentDespiteAGoneLead(t *testing.T) {
	r, _, shipped := releaseRig(t)
	r.sessions(fakeSession{"a", "personal", r.main, "waiting"}, fakeSession{"b", "personal", r.wt, "waiting"})
	id, _ := remind(t, r.main, "--commit", shipped, "check X")
	r.release("v1.2.4", shipped)
	r.status("a", `{"state":"failed"}`)
	r.status("b", `{"state":"failed"}`)
	r.tick()
	r.sessions(fakeSession{"b", "personal", r.wt, "waiting"})
	for range 5 {
		r.tick()
	}
	if _, list := horde(t, "remind", "list"); !strings.Contains(list, id+"  "+spentNote) {
		t.Errorf("list:\n%s", list)
	}
	r.ageRelease()
	if out := r.tick(); !strings.Contains(out, "without a proven delivery; its checks stay waiting") {
		t.Errorf("no hourly warning:\n%s", out)
	}
	r.sessions(fakeSession{"late", "personal", r.wt, "waiting"}) // a new lead is offered it: not spent
	r.tick()
	if _, list := horde(t, "remind", "list"); strings.Contains(list, spentNote) {
		t.Errorf("a new lead has it queued:\n%s", list)
	}
}

// Without a readable Base line only the default branch is known, which is no ground to refuse.
func TestRemindOnReleaseUnreadableBaseIsNotRefused(t *testing.T) {
	r, task, _ := releaseRig(t)
	head, _ := r.squashed()
	shipJSON(t, task, "true", head)
	testkit.Git(t, r.main, "push", "-q", "origin", head+":refs/heads/dev")
	testkit.Write(t, filepath.Join(task, "brief.md"), "# Task T1: x\nLead session: lead     Base: dev\n\n## Run config\nMode: session\n")
	_, stderr := remind(t, r.main, "--task", task, "x")
	if strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, "Base line") || !strings.Contains(stderr, "--commit <merge commit>") {
		t.Errorf("stderr %q", stderr)
	}
}

// A stale origin/foo in the clone does not stop the look into origin's new foo/bar, and stays as it is.
func TestRemindOnReleaseStaleBranchRefDoesNotBlock(t *testing.T) {
	r, _, shipped := releaseRig(t)
	testkit.Git(t, r.main, "update-ref", "refs/remotes/origin/foo", shipped)
	origin := testkit.Git(t, r.main, "remote", "get-url", "origin")
	other := filepath.Join(t.TempDir(), "other")
	testkit.Git(t, r.main, "clone", "-q", "-b", "main", origin, other)
	testkit.Git(t, other, "commit", "-q", "--allow-empty", "-m", "on the server")
	testkit.Git(t, other, "push", "-q", "origin", "HEAD:refs/heads/foo/bar")
	before := testkit.Git(t, r.main, "show-ref")
	if _, stderr := remind(t, r.main, "--commit", testkit.Git(t, other, "rev-parse", "HEAD"), "x"); stderr != "" {
		t.Errorf("stderr %q", stderr)
	}
	if after := testkit.Git(t, r.main, "show-ref"); after != before {
		t.Errorf("refs written:\n%s\nwere\n%s", after, before)
	}
}

func TestRemindOnReleaseReadsTagsAsSoonAsASendSettles(t *testing.T) {
	r, task, shipped := releaseRig(t)
	remind(t, r.main, "--task", task, "check X")
	r.release("v1.2.4", shipped)
	r.status("lead", `{"state":"queued"}`)
	r.tick()
	r.release("v1.2.5", shipped)
	r.ageRelease()
	r.tick() // the hour is over with the send still queued
	r.status("lead", `{"state":"failed"}`)
	r.tick()
	if !strings.Contains(r.sent("lead"), "v1.2.5 released") {
		t.Fatalf("the newer release waits another hour:\n%s", r.sent("lead"))
	}
}

func TestRemindOnReleaseLookupWarningIsHourly(t *testing.T) {
	r, task, shipped := releaseRig(t)
	broken := filepath.Join(r.main, ".horde", "tasks", "T2")
	mkdir(t, broken)
	remind(t, r.main, "--task", task, "check X")
	remind(t, r.main, "--task", broken, "--commit", shipped, "check Y")
	r.release("v1.2.4", shipped)
	r.status("lead", `{"state":"queued"}`)
	const want = "T2: unreadable brief"
	if out := r.tick(); strings.Count(out, want) != 1 || r.sends() != 1 {
		t.Fatalf("%d sends, first tick:\n%s", r.sends(), out)
	}
	if out := r.tick(); strings.Contains(out, want) {
		t.Errorf("again on the next tick:\n%s", out)
	}
}

func TestRemindOnReleaseNoLeadAndNoReasonEndsTheLine(t *testing.T) {
	r, _, shipped := releaseRig(t)
	r.sessions()
	remind(t, r.main, "--commit", shipped, "check X")
	r.release("v1.2.4", shipped)
	if out := r.tick(); !strings.Contains(out, "no live lead to offer it to, its checks stay waiting\n") {
		t.Errorf("tick:\n%s", out)
	}
}

// A commit that is not here may only be missing because origin's branches, or the brief's base, could not be read.
func TestRemindOnReleaseUnknownCommitNamesTheFailedLookup(t *testing.T) {
	const gone = "1111111111111111111111111111111111111111"
	refused := func(t *testing.T, want string, args ...string) {
		t.Helper()
		code, out := horde(t, append([]string{"remind", "--on-release"}, args...)...)
		if code != 1 || !strings.Contains(out, "commit "+gone+" is not in ") || !strings.Contains(out, want) || strings.Count(strings.TrimSpace(out), "\n") != 0 {
			t.Errorf("want one line with %q: %d %s", want, code, out)
		}
	}
	t.Run("base", func(t *testing.T) {
		r, task, _ := releaseRig(t)
		shipJSON(t, task, "true", gone)
		testkit.Write(t, filepath.Join(task, "brief.md"), "# Task T1: x\nLead session: lead     Base: dev\n\n## Run config\nMode: session\n")
		refused(t, "Base line", r.main, "--task", task, "x")
	})
	for _, word := range []string{"fetch", "ls-remote"} {
		t.Run(word, func(t *testing.T) {
			r, task, _ := releaseRig(t)
			shipJSON(t, task, "true", gone)
			r.failGit(word)
			refused(t, word+" broke", r.main, "--commit", gone, "x")
			refused(t, word+" broke", r.main, "--task", task, "x")
		})
	}
}
