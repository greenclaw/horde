package horde

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

const decisions = "\n## Decisions already made\n- uses `ExistingThing_x` and `pkg.NoSuchThingAnywhere`, not `none`, `opus`, `a b`, `x/y`, `ab.C`, `brief_ids.go`, `CLAUDE.md` or `Foo(x, y)`; calls `reportAll()`, `repo.Lookup(dir)`, not `reportThing(a, b)` or `pkg.CallIt(a/b)`; fields `brief.nosuchfield`, `x.go`; again `NoSuchThingAnywhere`\n```\n## Not a heading\n```\n- `AfterTheFence`\n\n## Scope\n- `OutsideTheSection`\n"

func TestBriefIDs(t *testing.T) {
	got, err := briefIDs("# T\n- ```go test``` inline, not a fence\n- `BeforeTheSection`\n" + decisions)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ExistingThing_x", "NoSuchThingAnywhere", "reportAll", "Lookup", "nosuchfield", "AfterTheFence"}; !reflect.DeepEqual(got, want) {
		t.Errorf("briefIDs = %q, want %q", got, want)
	}
}

func TestBriefIDsUnclosedFence(t *testing.T) {
	if ids, err := briefIDs("# T\n```\n## Decisions already made\n- `SomeName`\n"); err == nil {
		t.Errorf("an unclosed fence gave %q and no error", ids)
	}
}

func TestLaunchNamesDecisionsMissingAtBase(t *testing.T) {
	f, main, task := launchRepo(t)
	testkit.Write(t, filepath.Join(main, "main.go"), "func ExistingThing_x() {}\nfunc reportAll() {}\nfunc Lookup() {}\n// AfterTheFence\n")
	testkit.Git(t, main, "commit", "-q", "-am", "names")
	short := testkit.Git(t, main, "rev-parse", "--short", "HEAD")
	brief := testkit.Read(t, filepath.Join(task, "brief.md"))
	brief = strings.Replace(brief, "Base: main @ "+testkit.Git(t, main, "rev-parse", "--short", "HEAD~2"), "Base: main @ "+short, 1)
	testkit.Write(t, filepath.Join(task, "brief.md"), brief+decisions)
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	want := "launch: not found at Base " + short + ": NoSuchThingAnywhere, nosuchfield (names the task creates are expected; check the rest)\n"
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
	if !strings.Contains(out, "adopt: warning: Decisions names not checked: Base deadbeef: exit status 128: fatal:") || strings.Contains(out, "not found at Base") {
		t.Errorf("out:\n%s", out)
	}
}

// failingGrep puts a git in front of the real one that fails every "git grep" as a broken repository would (exit 128).
func failingGrep(t *testing.T) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	testkit.Executable(t, filepath.Join(bin, "git"), "#!/bin/sh\ncase \" $* \" in *\" grep -q -F \"*) echo 'fatal: grep broke' >&2; exit 128 ;; esac\nexec "+real+" \"$@\"\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

func TestLaunchWarnsWhenGitGrepFails(t *testing.T) {
	f, _, task := launchRepo(t)
	testkit.Write(t, filepath.Join(task, "brief.md"), testkit.Read(t, filepath.Join(task, "brief.md"))+decisions)
	failingGrep(t)
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "launch: warning: Decisions names not checked: git grep ExistingThing_x: exit status 128: fatal: grep broke") || strings.Contains(out.String(), "not found at Base") {
		t.Errorf("stdout %q\nstderr %q", out.String(), errb.String())
	}
	if len(f.changes()) != 1 {
		t.Errorf("not launched: calls = %q", f.changes())
	}
}

func TestLaunchRefusalPrintsNoList(t *testing.T) {
	_, _, task := launchRepo(t)
	testkit.Write(t, filepath.Join(task, "brief.md"), testkit.Read(t, filepath.Join(task, "brief.md"))+decisions)
	testkit.Write(t, filepath.Join(task, "launch.txt"), "not the launch form\n") // refused after the Base check
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "launch.txt is not in the launch form") || strings.Contains(out.String()+errb.String(), "not found at Base") {
		t.Errorf("a refused launch printed the list: %s%s", out.String(), errb.String())
	}
}

func TestAdoptWarnsWhenGitGrepFails(t *testing.T) {
	r := newAdoptRig(t)
	base := testkit.Git(t, filepath.Dir(filepath.Dir(filepath.Dir(r.task))), "rev-parse", "--short", "HEAD")
	testkit.Write(t, filepath.Join(r.task, "brief.md"), "# Task T1: x\nBase: main @ "+base+"\n"+strings.TrimPrefix(adoptBrief, "# Task T1: x\n")+decisions)
	failingGrep(t)
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 0 || !strings.Contains(out, "adopt: ok") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "adopt: warning: Decisions names not checked: git grep ExistingThing_x: exit status 128: fatal: grep broke") {
		t.Errorf("out:\n%s", out)
	}
}
