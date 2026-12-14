package horde

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"horde/internal/testkit"
)

const decisions = "\n## Decisions already made\n- uses `ExistingThing_x` and `pkg.NoSuchThingAnywhere`, not `none`, `opus`, `a b`, `x/y` or `ab.C`; again `NoSuchThingAnywhere`\n\n## Scope\n- `OutsideTheSection`\n"

func TestBriefIDs(t *testing.T) {
	got := briefIDs("# T\n- `BeforeTheSection`\n" + decisions)
	if want := []string{"ExistingThing_x", "NoSuchThingAnywhere", "C"}; !reflect.DeepEqual(got, want) {
		t.Errorf("briefIDs = %q, want %q", got, want)
	}
}

func TestLaunchNamesDecisionsMissingAtBase(t *testing.T) {
	f, main, task := launchRepo(t)
	testkit.Write(t, filepath.Join(main, "main.go"), "func ExistingThing_x() {}\nvar C int\n")
	testkit.Git(t, main, "commit", "-q", "-am", "names")
	short := testkit.Git(t, main, "rev-parse", "--short", "HEAD")
	brief := testkit.Read(t, filepath.Join(task, "brief.md"))
	brief = strings.Replace(brief, "Base: main @ "+testkit.Git(t, main, "rev-parse", "--short", "HEAD~2"), "Base: main @ "+short, 1)
	testkit.Write(t, filepath.Join(task, "brief.md"), brief+decisions)
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	want := "launch: not found at Base " + short + ": NoSuchThingAnywhere (names the task creates are expected; check the rest)\n"
	if !strings.Contains(out.String(), want) || strings.Count(out.String(), "not found at Base") != 1 {
		t.Errorf("stdout = %q, want the line %q", out.String(), want)
	}
	if len(f.changes()) != 1 {
		t.Errorf("not launched: calls = %q", f.changes())
	}
}

func TestAdoptWarnsWhenTheDecisionsCannotBeChecked(t *testing.T) {
	r := newAdoptRig(t)
	testkit.Write(t, filepath.Join(r.task, "brief.md"), "# Task T1: x\nBase: main @ deadbeef\n"+strings.TrimPrefix(adoptBrief, "# Task T1: x\n")+decisions)
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 0 || !strings.Contains(r.log(), "session send ad-1 Task T1: ") {
		t.Fatalf("exit %d:\n%s\n%s", code, out, r.log())
	}
	if !strings.Contains(out, "adopt: warning: Decisions names not checked: Base deadbeef is not a commit here") || strings.Contains(out, "not found at Base") {
		t.Errorf("out:\n%s", out)
	}
}
