package horde

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// Each of the three refusals to a dispatcher (HORDE_BECK_REPO set) holds for every caller but horde allow, and a plan made
// for the window writes nothing before the yes, whoever asks.
func TestDispatcherNeverClassifiesOrWritesOutsideAllow(t *testing.T) {
	newBeckFake(t)
	unlisted, listed := beckRepo(t, beckOffNew), beckRepo(t, "Dispatcher: TODO\nCode dirs: backend, main.go\nOpen dirs: docs, .horde\n")
	unlistedOn := beckRepo(t, strings.Replace(beckOffNew, "off", "on", 1))
	plain, err := beckPlanFirst(unlisted, beckMode{forceOn: true, classify: true}) // planned by the owner, written by a dispatcher
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HORDE_BECK_REPO", t.TempDir())
	before := tree(t, unlisted, unlistedOn, listed)
	if _, err := beckPlanFirst(unlisted, beckMode{forceOn: true, classify: true}); err == nil || !strings.Contains(err.Error(), "never classifies entries") {
		t.Errorf("beckClassify: %v", err)
	}
	if _, err := beckPrepareFirst(listed, beckMode{classify: true, todoOn: true}); err == nil || !strings.Contains(err.Error(), "never writes") {
		t.Errorf("beckPrepareFirst: %v", err)
	}
	if err := beckWriteClassified(plain, io.Discard); err == nil || !strings.Contains(err.Error(), "never writes") {
		t.Errorf("beckWriteClassified: %v", err)
	}
	for _, args := range [][]string{{"dispatcher", unlistedOn}, {"dispatcher", "--on", unlisted}, {"dispatcher", "--settings-only", unlistedOn}, {"dispatcher", listed}} {
		if code, out := hordeRun(args...); code != 1 || !strings.Contains(out, "HORDE_BECK_REPO is set") {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
	for _, env := range []string{os.Getenv("HORDE_BECK_REPO"), ""} {
		t.Setenv("HORDE_BECK_REPO", env)
		shown, err := beckPlanFirst(unlisted, beckMode{forceOn: true, classify: true, window: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := beckWriteClassified(shown, io.Discard); err == nil || !strings.Contains(err.Error(), "has not said yes") {
			t.Errorf("env %q, profile without a yes: %v", env, err)
		}
		if err := shown.writeSettings(); err == nil || !strings.Contains(err.Error(), "has not said yes") {
			t.Errorf("env %q, settings without a yes: %v", env, err)
		}
	}
	if tree(t, unlisted, unlistedOn, listed) != before || exists(filepath.Join(os.Getenv("HORDE_HOME"), "beck")) {
		t.Error("something was written")
	}
}

func TestAllowRunsOutsideTheSandbox(t *testing.T) {
	if !slices.Contains(beckExcluded, "horde allow *") {
		t.Error("horde allow stays sandboxed")
	}
	// every window waits as long; checks before and work after it end within the 7 minutes the usage lines ask for
	for _, l := range [][3]time.Duration{{allowLimit, allowDialog, allowReserve}, {crossLimit, dialogLimit, crossReserve}} {
		if l[1] != 5*time.Minute || l[2] < 10*time.Second || l[0] < l[1]+l[2]+20*time.Second || l[0] >= 7*time.Minute {
			t.Errorf("limits: %s", l)
		}
	}
	for _, args := range [][]string{{"allow"}, {"profile"}, {"tell"}, {"allow", "--help"}} {
		if _, out := hordeRun(args...); !strings.Contains(out, "timeout of 7 minutes") {
			t.Errorf("%q: %s", args, out)
		}
	}
}

// hung checks end in a refusal, a hung step after the yes in a line that says so
func TestAllowIsBounded(t *testing.T) {
	oldLimit, oldDialog, oldReserve := allowLimit, allowDialog, allowReserve
	t.Cleanup(func() { allowLimit, allowDialog, allowReserve = oldLimit, oldDialog, oldReserve })
	for _, late := range []bool{false, true} {
		f, _ := allowFake(t)
		allowLimit, allowDialog, allowReserve = 3*time.Second, time.Second, time.Second
		if late {
			allowLimit = 14 * time.Second // the checks before the yes must end in time on a busy machine too
		}
		main := beckRepo(t, beckOffNew)
		deck := filepath.Join(filepath.Dir(f.dir), "bin", "agent-deck")
		if late {
			t.Setenv("FAKE_DURING", "rm -f '"+deck+"'; printf '#!/bin/sh\\nexec sleep 30\\n' > '"+deck+"'; chmod +x '"+deck+"'")
		} else {
			testkit.Executable(t, deck, "#!/bin/sh\nexec sleep 30\n")
		}
		start := time.Now()
		code, out := hordeRun("allow", main)
		want := map[bool]string{false: "too little time", true: "not finished in time"}[late]
		if took := time.Since(start); code != 1 || !strings.Contains(out, want) || took > 28*time.Second { // not the whole hang
			t.Errorf("late %v: exit %d after %s: %s", late, code, took, out)
		}
		if consentRows(t) != "" {
			t.Errorf("late %v: rows %s", late, consentRows(t))
		}
	}
}
