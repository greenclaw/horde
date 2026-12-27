package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// precheckGaps leaves the rig's brief without a Package review line and with a lead-done plan critique that has no
// record, so a ship refuses for three preconditions at once together with a profile that names no ship command.
func (r *doneRig) precheckGaps() {
	r.t.Helper()
	p := filepath.Join(r.task, "brief.md")
	b := testkit.Read(r.t, p)
	if !strings.Contains(b, "Package review:     none\n") {
		r.t.Fatal("the rig's brief changed")
	}
	testkit.Write(r.t, p, strings.Replace(b, "Package review:     none\n", "Plan critique:      lead-done (plan-review-gate run conv-1)\n", 1))
}

// nothingShipped: no push, no GitHub call, no ship.json, the executor's branch and tree kept.
func (r *doneRig) nothingShipped(name, out string) {
	r.t.Helper()
	if log := r.log(); strings.Contains(log, "gh ") || strings.Contains(log, "git push") {
		r.t.Errorf("%s: %s\n%s", name, log, out)
	}
	if _, err := os.Stat(filepath.Join(r.task, "ship.json")); err == nil {
		r.t.Errorf("%s: ship.json written", name)
	}
	if !r.hasTree() || !r.hasBranch() {
		r.t.Errorf("%s: cleaned up: tree %v branch %v", name, r.hasTree(), r.hasBranch())
	}
}

// One run names every missing precondition, in the order the checks run, under one header; today's run named the first.
func TestShipListsEveryMissingPrecondition(t *testing.T) {
	want := []string{
		"brief.md has no Package review line",
		"the brief says the plan critique is lead-done but",
		"this project has no ship command: set the Ship command line in",
	}
	for name, args := range map[string]func(r *doneRig) []string{
		"one argument": func(r *doneRig) []string { return []string{r.task} },
		"pull request": func(r *doneRig) []string { return []string{r.task, "7"} },
		"check":        func(r *doneRig) []string { return []string{"--check", r.task} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newDoneRig(t)
			r.precheckGaps()
			code, out := r.shipLocal("none", args(r)...)
			if code != 1 || strings.Count(out, "not accepted, nothing was run:") != 1 {
				t.Fatalf("%d %s", code, out)
			}
			at := 0
			for _, w := range want {
				i := strings.Index(out, "\n"+w) // one reason per line, below the header
				if i < at || strings.Count(out, w) != 1 {
					t.Errorf("%q missing, repeated or out of order:\n%s", w, out)
				}
				at = max(i, at)
			}
			r.nothingShipped(name, out)
		})
	}
}

func TestShipCheckOnAReadyTask(t *testing.T) {
	r := newDoneRig(t)
	code, out := r.shipLocal("echo DONE", "--check", r.task)
	if code != 0 || out != "ready: 8 check(s) passed\n" { // the seven of preShip and the PR text
		t.Errorf("%d %q", code, out)
	}
	r.nothingShipped("ready", out)
}

func TestShipCheckUsage(t *testing.T) {
	r := newDoneRig(t)
	for _, args := range [][]string{{"--check"}, {"--check", r.task, "7"}, {"--keep", "--check", r.task}, {"--check", "7"}, {"--no-task", "--check", r.task}} {
		if code, _ := horde(t, append([]string{"ship"}, args...)...); code != 64 {
			t.Errorf("%v: %d", args, code)
		}
	}
	r.nothingShipped("usage", "")
}

// --check also runs the rules the one-argument form applies before its push or merge, one at a time as it does.
func TestShipCheckRunsTheLaterRules(t *testing.T) {
	for name, c := range map[string]struct {
		command string
		setup   func(r *doneRig)
		want    string
	}{
		"tip moved": {"echo DONE", func(r *doneRig) { commitFiles(t, r.tree, map[string]string{"c.txt": "c\n"}, "late") }, "claim completion again"},
		"tip moved, dirty claim": {"echo DONE", func(r *doneRig) {
			commitFiles(t, r.tree, map[string]string{"c.txt": "c\n"}, "late")
			r.dirtyClaim = true
		}, "claim completion again"},
		"no recorded head":     {"echo DONE", func(r *doneRig) { r.head = "" }, "stop-check.json has no head"},
		"merge with origin":    {"merge", func(r *doneRig) { testkit.Git(t, r.main, "remote", "add", "origin", t.TempDir()) }, "without an origin remote"},
		"merge, main off Base": {"merge", func(r *doneRig) { testkit.Git(t, r.main, "switch", "-q", "-c", "other") }, "not the brief's Base main"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDoneRig(t)
			c.setup(r)
			before := testkit.Git(t, r.main, "rev-parse", "HEAD")
			code, out := r.shipLocal(c.command, "--check", r.task)
			if code != 1 || !strings.Contains(out, "not accepted, nothing was run: task T1: ") || !strings.Contains(out, c.want) || strings.Contains(out, "ready") {
				t.Errorf("%d %s", code, out)
			}
			r.unchanged(name, before, out)
			r.nothingShipped(name, out)
		})
	}
	r := newDoneRig(t)
	before := testkit.Git(t, r.main, "rev-parse", "HEAD")
	if code, out := r.shipLocal("merge", "--check", r.task); code != 0 || !strings.HasSuffix(out, "ready: 7 check(s) passed\n") {
		t.Errorf("merge ready: %d %s", code, out)
	}
	r.unchanged("merge ready", before, "")
	r.nothingShipped("merge ready", "")
}

// A stop check that no longer accepts the work names no accepted head, so the review check lists only missing kinds.
func TestShipFailedStopCheckSkipsTheHeadRule(t *testing.T) {
	r := newDoneRig(t)
	testkit.SetPackageReview(t, r.task, "lead (fresh reviewer)")
	writeReport(t, r.task, goodReport())
	testkit.Write(t, filepath.Join(r.task, "stop-check.json"), `{"ok":true,"report_sha256":"0","session":"claude-1","tree":"`+r.tree+`","head":"`+r.head+`","dirty":false}`)
	testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), shipLabel+"echo DONE\n")
	code, out := horde(t, "ship", "--check", r.task)
	if code != 1 || !strings.Contains(out, "report.json changed after the stop check") || !strings.Contains(out, "no reviewer review recorded") || strings.Contains(out, "accepted head") {
		t.Errorf("%d %s", code, out)
	}
}
