package watch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// releaseRig is a deckRig whose repository has a bare origin with tag v1.2.3 at the first commit, one live lead
// titled "lead", and a shipped task T1 (brief naming that lead, ship.json naming a second commit, pushed to main).
func releaseRig(t *testing.T) (r *deckRig, task, shipped string) {
	t.Helper()
	r = newDeckRig(t)
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, r.main, "init", "-q", "--bare", bare)
	testkit.Git(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	testkit.Git(t, r.main, "remote", "add", "origin", bare)
	testkit.Git(t, r.main, "tag", "v1.2.3")
	testkit.Git(t, r.main, "push", "-q", "origin", "HEAD:refs/heads/main", "v1.2.3")
	testkit.Git(t, r.main, "commit", "-q", "--allow-empty", "-m", "the change")
	shipped = strings.TrimSpace(testkit.Git(t, r.main, "rev-parse", "HEAD"))
	testkit.Git(t, r.main, "push", "-q", "origin", "HEAD:refs/heads/main")
	task = filepath.Join(r.main, ".horde", "tasks", "T1")
	mkdir(t, task)
	testkit.Write(t, filepath.Join(task, "brief.md"), "# Task T1: x\nTicket: none - test     Lead session: lead     Base: main @ abc\n\n## Run config\nMode: session\n")
	testkit.Write(t, filepath.Join(task, "ship.json"), `{"pr":1,"ok":true,"pr_head":"`+shipped+`","head":"`+shipped+`"}`)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	return r, task, shipped
}

// ageRelease moves every repository's last tag check an hour and a minute back.
func (r *deckRig) ageRelease() {
	r.t.Helper()
	s := r.state()
	for main, at := range s.ReleaseChecked {
		s.ReleaseChecked[main] = at.Add(-61 * time.Minute)
	}
	b, err := json.Marshal(s)
	if err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(r.home, "watch.json"), string(b))
}

func TestRemindOnReleaseFiresOnceAtTheRelease(t *testing.T) {
	r, task, shipped := releaseRig(t)
	code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "check X in prod")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	id := strings.TrimSpace(out)
	rows := rmRows(t, r.home)
	if len(rows) != 1 || rows[0].Kind != "on-release" || rows[0].Commit != shipped || rows[0].Baseline != "v1.2.3" ||
		rows[0].Repo != r.main || rows[0].Task != task || reminderID(rows[0]) != id {
		t.Fatalf("row %+v, id %s", rows, id)
	}
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("no release yet, sent:\n%s", r.sent("lead"))
	}
	testkit.Git(t, r.main, "tag", "v1.2.4", shipped)
	testkit.Git(t, r.main, "push", "-q", "origin", "v1.2.4")
	r.tick() // within the hour: tags are not read again
	if r.sends() != 0 {
		t.Fatal("read tags again within the hour")
	}
	r.ageRelease()
	tick := r.tick()
	msg := r.sent("lead")
	if r.sends() != 1 || !strings.Contains(msg, "v1.2.4") || !strings.Contains(msg, "T1") || !strings.Contains(msg, "check X in prod") || !strings.Contains(msg, id) {
		t.Fatalf("sends %d, message:\n%s\ntick:\n%s", r.sends(), msg, tick)
	}
	t.Logf("notice:\n%s", msg)
	if _, out := horde(t, "remind", "list"); !strings.Contains(out, "waiting") {
		t.Errorf("before the delivery is proven: %s", out)
	}
	r.tick() // the delivery is proven: fired
	r.ageRelease()
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("sent again:\n%s", r.sent("lead"))
	}
	code, out = horde(t, "remind", "list")
	if code != 0 || !strings.Contains(out, id) || !strings.Contains(out, "fired at v1.2.4") || !strings.Contains(out, "check X in prod") {
		t.Fatalf("list %d:\n%s", code, out)
	}
	if rows := rmRows(t, r.home); len(rows) != 2 {
		t.Errorf("want the reminder and one fired row: %+v", rows)
	}
	r.take(0, "done "+id, "--done", id)
	if _, out := horde(t, "remind", "list"); strings.Contains(out, id) {
		t.Errorf("closed one still listed: %s", out)
	}
}

func TestRemindOnReleaseIgnoresAHotfixWithoutTheChange(t *testing.T) {
	r, task, _ := releaseRig(t)
	if code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "check Y"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	testkit.Git(t, r.main, "tag", "v1.2.10", "v1.2.3") // semver-greater than the baseline v1.2.3, without the change
	testkit.Git(t, r.main, "push", "-q", "origin", "v1.2.10")
	r.tick()
	r.ageRelease()
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("a release without the commit fired it:\n%s", r.sent("lead"))
	}
}

func TestRemindOnReleaseGitFailureWarns(t *testing.T) {
	r, task, shipped := releaseRig(t)
	if code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "check Z"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	testkit.Git(t, r.main, "tag", "v1.2.4", shipped)
	testkit.Git(t, r.main, "push", "-q", "origin", "v1.2.4")
	testkit.Git(t, r.main, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	code, out := horde(t, "watch", "--repo", r.main)
	if code != 0 || !strings.Contains(out, "release tags of") || r.sends() != 0 {
		t.Fatalf("exit %d, sends %d:\n%s", code, r.sends(), out)
	}
}

func TestRemindOnReleaseRefusals(t *testing.T) {
	r, task, _ := releaseRig(t)
	noTag, _ := testkit.Repo(t)
	bare := filepath.Join(t.TempDir(), "o.git")
	testkit.Git(t, noTag, "init", "-q", "--bare", bare)
	testkit.Git(t, noTag, "remote", "add", "origin", bare)
	testkit.Git(t, noTag, "push", "-q", "origin", "HEAD:refs/heads/main")
	noOrigin, _ := testkit.Repo(t)
	bare2 := filepath.Join(r.main, ".horde", "tasks", "T2")
	mkdir(t, bare2)
	testkit.Write(t, filepath.Join(bare2, "brief.md"), "# Task T2\n")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{noOrigin, "--commit", "HEAD", "x"}, "origin"},
		{[]string{noTag, "--commit", "HEAD", "x"}, "no v"},
		{[]string{r.main, "--task", bare2, "x"}, "commit"},          // neither ship.json nor a stop-check head
		{[]string{r.main, "--commit", "deadbeef", "x"}, "deadbeef"}, // unknown commit
		{[]string{r.main, "--task", task}, "usage"},
	} {
		code, out := horde(t, append([]string{"remind", "--on-release"}, c.args...)...)
		if code == 0 || !strings.Contains(out, c.want) {
			t.Errorf("%v: exit %d, want %q in:\n%s", c.args, code, c.want, out)
		}
	}
	if rows := rmRows(t, r.home); len(rows) != 0 {
		t.Errorf("refusals wrote rows: %+v", rows)
	}
	if code, out := horde(t, "remind", "--on-release", r.main, "--commit", "HEAD", "no task"); code != 0 {
		t.Errorf("--commit: %d %s", code, out)
	}
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestRemindOnReleaseUntestableCommitDoesNotBlockOthers(t *testing.T) {
	r, task, shipped := releaseRig(t)
	if _, err := recordReminder(reminderRow{Kind: kindOnRelease, Repo: r.main, Commit: strings.Repeat("ab", 20), Baseline: "v1.2.3", Text: "lost commit"}); err != nil {
		t.Fatal(err)
	}
	code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "check X in prod")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	testkit.Git(t, r.main, "tag", "v1.2.4", shipped)
	testkit.Git(t, r.main, "push", "-q", "origin", "v1.2.4")
	_, tick := horde(t, "watch", "--repo", r.main)
	if !strings.Contains(tick, "cannot tell whether v1.2.4 contains") || r.sends() != 1 || !strings.Contains(r.sent("lead"), "check X in prod") || strings.Contains(r.sent("lead"), "lost commit") {
		t.Fatalf("sends %d:\n%s\ntick:\n%s", r.sends(), r.sent("lead"), tick)
	}
}

func TestRemindOnReleaseClosedOneIsNotFired(t *testing.T) {
	r, task, shipped := releaseRig(t)
	_, out := horde(t, "remind", "--on-release", r.main, "--task", task, "check X in prod")
	id := strings.TrimSpace(out)
	testkit.Git(t, r.main, "tag", "v1.2.4", shipped)
	testkit.Git(t, r.main, "push", "-q", "origin", "v1.2.4")
	r.tick() // the notice is queued
	r.take(0, "done "+id, "--done", id)
	r.tick() // its delivery is proven, but the check was closed meanwhile
	if rows := rmRows(t, r.home); len(rows) != 1 {
		t.Fatalf("a closed check was recorded fired: %+v", rows)
	}
	if len(r.state().ReleasePending) != 0 {
		t.Errorf("pending kept: %+v", r.state().ReleasePending)
	}
}

func TestRemindOnReleaseOfferLimitWarns(t *testing.T) {
	r, task, shipped := releaseRig(t)
	horde(t, "remind", "--on-release", r.main, "--task", task, "check")
	testkit.Git(t, r.main, "tag", "v1.2.4", shipped)
	testkit.Git(t, r.main, "push", "-q", "origin", "v1.2.4")
	testkit.Write(t, filepath.Join(r.fake, "fail.lead"), "")
	var outBuf, errBuf strings.Builder
	for range 4 {
		if code := RunWatch([]string{"--repo", r.main}, &outBuf, &errBuf); code != 0 {
			t.Fatalf("watch exit %d", code)
		}
	}
	if !strings.Contains(errBuf.String(), ": giving up on session lead after 3 failed attempts") {
		t.Fatalf("stdout=%q stderr=%q", outBuf.String(), errBuf.String())
	}
}

func TestRemindOnReleasePendingDoesNotBlockNewerReminders(t *testing.T) {
	r, task, shipped := releaseRig(t)
	r.sessions() // no lead: the notice stays pending
	_, out := horde(t, "remind", "--on-release", r.main, "--task", task, "first check")
	first := strings.TrimSpace(out)
	testkit.Git(t, r.main, "tag", "v1.2.4", shipped)
	testkit.Git(t, r.main, "push", "-q", "origin", "v1.2.4")
	r.tick()
	if p := r.state().ReleasePending[r.main]; p == nil || len(p.IDs) != 1 {
		t.Fatalf("pending: %+v", r.state().ReleasePending)
	}
	testkit.Git(t, r.main, "commit", "-q", "--allow-empty", "-m", "second change")
	testkit.Git(t, r.main, "push", "-q", "origin", "HEAD:refs/heads/main")
	_, out = horde(t, "remind", "--on-release", r.main, "--commit", "HEAD", "second check")
	second := strings.TrimSpace(out)
	testkit.Git(t, r.main, "tag", "v1.2.5")
	testkit.Git(t, r.main, "push", "-q", "origin", "v1.2.5")
	r.ageRelease()
	r.tick()
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	r.tick()
	msg := r.sent("lead")
	if r.sends() != 1 || !strings.Contains(msg, first) || !strings.Contains(msg, second) {
		t.Fatalf("sends %d:\n%s", r.sends(), msg)
	}
	if out, err := handoverReminders(r.home, nil); err != nil || !strings.Contains(out, "next release: waiting") {
		t.Errorf("handover %v:\n%s", err, out)
	}
	// each check names the release that holds its commit: the second one's baseline is v1.2.4
	if !strings.Contains(msg, "v1.2.5 released") || !strings.Contains(msg, first+" (v1.2.4)") {
		t.Errorf("tags in the notice:\n%s", msg)
	}
	r.tick()
	_, list := horde(t, "remind", "list")
	for id, tag := range map[string]string{first: "v1.2.4", second: "v1.2.5"} {
		if !slices.ContainsFunc(strings.Split(list, "\n"), func(l string) bool { return strings.Contains(l, id) && strings.Contains(l, "fired at "+tag) }) {
			t.Errorf("%s not fired at %s:\n%s", id, tag, list)
		}
	}
}

func TestRemindOnReleasePrefixedTags(t *testing.T) {
	r, task, shipped := releaseRig(t)
	testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), "# p\n## Ship\nRelease tags: backend-v <!-- comment -->\n")

	// Before any backend-vX.Y.Z tag exists (bare v1.2.3 and other parts do not count), refusal names backend-vX.Y.Z.
	testkit.Git(t, r.main, "tag", "frontend-v9.9.9", "HEAD~1")
	testkit.Git(t, r.main, "tag", "backend-v6.9.0-beta.1", "HEAD~1")
	testkit.Git(t, r.main, "push", "-q", "origin", "frontend-v9.9.9", "backend-v6.9.0-beta.1")
	if code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "check X"); code == 0 || !strings.Contains(out, "backend-vX.Y.Z") {
		t.Fatalf("no matching prefixed tag: exit %d:\n%s", code, out)
	}

	// Baseline picks backend-v6.9.0, ignoring bare v1.2.3, frontend-v9.9.9 and prerelease tags.
	testkit.Git(t, r.main, "tag", "backend-v6.9.0", "HEAD~1")
	testkit.Git(t, r.main, "tag", "backend-v6.10.0-rc.1", "HEAD~1")
	testkit.Git(t, r.main, "push", "-q", "origin", "backend-v6.9.0", "backend-v6.10.0-rc.1")
	code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "check prefixed")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	id := strings.TrimSpace(out)
	rows := rmRows(t, r.home)
	if len(rows) != 1 || rows[0].Baseline != "backend-v6.9.0" {
		t.Fatalf("want baseline backend-v6.9.0, got %+v", rows)
	}

	// Prereleases, other parts' tags, and bare v tags pointing at shipped must not fire.
	for _, tag := range []string{"backend-v6.10.0-beta.4", "frontend-v10.0.0", "v10.0.0"} {
		testkit.Git(t, r.main, "tag", tag, shipped)
		testkit.Git(t, r.main, "push", "-q", "origin", tag)
	}
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("non-matching tags fired:\n%s", r.sent("lead"))
	}

	// backend-v6.10.0 > backend-v6.9.0 numerically (not by bytes) and contains shipped: fires.
	testkit.Git(t, r.main, "tag", "backend-v6.10.0", shipped)
	testkit.Git(t, r.main, "push", "-q", "origin", "backend-v6.10.0")
	r.ageRelease()
	r.tick()
	msg := r.sent("lead")
	if r.sends() != 1 || !strings.Contains(msg, "backend-v6.10.0") || !strings.Contains(msg, id) {
		t.Fatalf("sends %d:\n%s", r.sends(), msg)
	}
}

func TestRemindOnReleasePrefixDefaults(t *testing.T) {
	for name, profile := range map[string]string{
		"no key":       "# p\n## Ship\nShip command: none\n",
		"none":         "# p\nRelease tags: none <!-- comment -->\n",
		"None":         "# p\nRelease tags: None\n",
		"TODO":         "# p\nRelease tags: TODO\n",
		"synced TODO":  "# p\nRelease tags: TODO (default: v <!-- comment -->)\n",
		"list marker":  "# p\n- Release tags: none\n",
		"spaced colon": "# p\nRelease tags : none\n",
	} {
		t.Run(name, func(t *testing.T) {
			r, task, shipped := releaseRig(t)
			testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), profile)
			code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "check default")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, out)
			}
			if rows := rmRows(t, r.home); len(rows) != 1 || rows[0].Baseline != "v1.2.3" {
				t.Fatalf("rows: %+v", rows)
			}
			testkit.Git(t, r.main, "tag", "v1.2.4", shipped)
			testkit.Git(t, r.main, "push", "-q", "origin", "v1.2.4")
			r.tick()
			if r.sends() != 1 || !strings.Contains(r.sent("lead"), "v1.2.4") {
				t.Fatalf("sends %d:\n%s", r.sends(), r.sent("lead"))
			}
		})
	}
}

func TestRemindOnReleaseLabelledKey(t *testing.T) {
	for name, line := range map[string]string{
		"simple":              "Release tags (backend): backend-v <!-- comment -->",
		"nested":              "Release tags (backend (py)): backend-v <!-- comment -->",
		"spaced colon":        "Release tags (backend) : backend-v <!-- comment -->",
		"nested spaced colon": "Release tags (backend (py)) : backend-v <!-- comment -->",
		"unclosed":            "Release tags (backend: backend-v",
		"other suffix":        "Release tags note: something",
	} {
		t.Run(name, func(t *testing.T) {
			r, task, shipped := releaseRig(t)
			testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), "# p\n"+line+"\n")
			var out, errb strings.Builder
			code := RunRemind([]string{"--on-release", r.main, "--task", task, "labelled"}, &out, &errb)
			errLines := strings.Split(strings.TrimSpace(errb.String()), "\n")
			if code == 0 || len(errLines) != 1 || !strings.Contains(errLines[0], line) || !strings.Contains(errLines[0], "Release tags: <prefix>") {
				t.Fatalf("command: exit %d, stdout=%q, stderr=%q", code, out.String(), errb.String())
			}
			if rows := rmRows(t, r.home); len(rows) != 0 {
				t.Errorf("refusal wrote rows: %+v", rows)
			}

			// Valid profile to record a reminder, then switch to the invalid line and verify watch warns in one line.
			testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), "# p\nRelease tags: none\n")
			if code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "waiting"); code != 0 {
				t.Fatalf("record exit %d: %s", code, out)
			}
			testkit.Git(t, r.main, "tag", "v1.2.4", shipped)
			testkit.Git(t, r.main, "push", "-q", "origin", "v1.2.4")
			testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), "# p\n"+line+"\n")

			var wOut, wErr strings.Builder
			if code := RunWatch([]string{"--repo", r.main}, &wOut, &wErr); code != 0 {
				t.Fatalf("watch exit %d: %s", code, wErr.String())
			}
			warnLines := strings.Split(strings.TrimSpace(wErr.String()), "\n")
			if r.sends() != 0 || len(warnLines) != 1 || !strings.Contains(warnLines[0], line) || !strings.Contains(warnLines[0], "Release tags: <prefix>") {
				t.Fatalf("watch: sends %d, stdout=%q, stderr=%q", r.sends(), wOut.String(), wErr.String())
			}
		})
	}
}

func TestRemindOnReleaseNoMatchingTagWarnsInWatch(t *testing.T) {
	r, task, _ := releaseRig(t)
	if code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "check missing prefix"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	// Switch profile to a valid prefix that matches no tag on origin.
	testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), "# p\nRelease tags: backend-v\n")
	var outBuf, errBuf strings.Builder
	if code := RunWatch([]string{"--repo", r.main}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("watch exit %d: %s", code, errBuf.String())
	}
	if r.sends() != 0 || !strings.Contains(errBuf.String(), "no backend-vX.Y.Z tag on origin") {
		t.Fatalf("sends %d, stdout=%q, stderr=%q", r.sends(), outBuf.String(), errBuf.String())
	}
}

func TestRemindOnReleaseBadProfilePrefix(t *testing.T) {
	t.Run("command refuses", func(t *testing.T) {
		for name, line := range map[string]string{
			"empty":              "Release tags:",
			"only comment":       "Release tags:   <!-- comment -->",
			"empty quotes":       `Release tags: ""`,
			"space":              "Release tags: backend v",
			"wildcard":           "Release tags: backend-*",
			"two prefixes":       "Release tags: backend-v, frontend-v",
			"question mark":      "Release tags: backend-?",
			"leading dash":       "Release tags: -v",
			"trailing digit":     "Release tags: v1",
			"trailing digit dot": "Release tags: v1.",
			"unclosed label":     "Release tags (backend: backend-v",
		} {
			t.Run(name, func(t *testing.T) {
				r, task, _ := releaseRig(t)
				testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), "# p\n"+line+"\n")
				var out, errb strings.Builder
				code := RunRemind([]string{"--on-release", r.main, "--task", task, "check"}, &out, &errb)
				errLines := strings.Split(strings.TrimSpace(errb.String()), "\n")
				if code == 0 || len(errLines) != 1 || !strings.Contains(errLines[0], "Release tags") {
					t.Fatalf("exit %d, stdout=%q, stderr=%q", code, out.String(), errb.String())
				}
				if rows := rmRows(t, r.home); len(rows) != 0 {
					t.Errorf("refusal wrote rows: %+v", rows)
				}
			})
		}
	})

	t.Run("watch tick warns and keeps waiting", func(t *testing.T) {
		r, task, shipped := releaseRig(t)
		if code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "check bad in watch"); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		testkit.Git(t, r.main, "tag", "v1.2.4", shipped)
		testkit.Git(t, r.main, "push", "-q", "origin", "v1.2.4")
		testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), "# p\nRelease tags: bad *\n")

		var outBuf, errBuf strings.Builder
		if code := RunWatch([]string{"--repo", r.main}, &outBuf, &errBuf); code != 0 {
			t.Fatalf("watch exit %d: %s", code, errBuf.String())
		}
		if r.sends() != 0 || !strings.Contains(errBuf.String(), "Release tags") {
			t.Fatalf("sends %d, stdout=%q, stderr=%q", r.sends(), outBuf.String(), errBuf.String())
		}
		if _, list := horde(t, "remind", "list"); !strings.Contains(list, "next release: waiting") {
			t.Errorf("reminder did not stay waiting:\n%s", list)
		}

		// Fixing the profile lets the next hourly read fire it.
		testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), "# p\nRelease tags: none\n")
		r.ageRelease()
		r.tick()
		if r.sends() != 1 || !strings.Contains(r.sent("lead"), "v1.2.4") {
			t.Fatalf("after fix, sends %d:\n%s", r.sends(), r.sent("lead"))
		}
	})
}

func TestRemindOnReleaseOldBaselineWithoutPrefix(t *testing.T) {
	r, task, shipped := releaseRig(t)
	// Record a reminder while no prefix was set (baseline is bare v1.2.3).
	if code, out := horde(t, "remind", "--on-release", r.main, "--task", task, "recorded before prefix"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	// Now switch the repo to a prefixed tag scheme.
	testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), "# p\nRelease tags: backend-v\n")

	// A prefixed release that does NOT contain the commit must not fire, even though the old baseline does not parse.
	testkit.Git(t, r.main, "tag", "backend-v0.1.0", "HEAD~1")
	testkit.Git(t, r.main, "push", "-q", "origin", "backend-v0.1.0")
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("release without commit fired:\n%s", r.sent("lead"))
	}

	// A prefixed release containing the commit fires even though 0.2.0 < 1.2.3 (old baseline cannot be compared).
	testkit.Git(t, r.main, "tag", "backend-v0.2.0", shipped)
	testkit.Git(t, r.main, "push", "-q", "origin", "backend-v0.2.0")
	r.ageRelease()
	r.tick()
	if r.sends() != 1 || !strings.Contains(r.sent("lead"), "backend-v0.2.0") {
		t.Fatalf("sends %d:\n%s", r.sends(), r.sent("lead"))
	}
}
