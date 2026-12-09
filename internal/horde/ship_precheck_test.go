package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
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
				i := strings.Index(out, w)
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
	if code != 0 || out != "ready: 5 check(s) passed\n" {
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
