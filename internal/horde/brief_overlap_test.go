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

func TestWriteScopePaths(t *testing.T) {
	brief := "# T\nWrite: ~/before/scope\n\n## Scope\nPlacement: ~/not/write\n" +
		"Write: internal/a.go and lab/ (new), ~/lab/x/**, BT/abs/dir/*BT and BT~/Application Support/xBT; only if and/or needed <!-- ~/in/comment -->\n" +
		"  (/abs/one,/abs/two), https://example.com/x, the /handover word, a / b, <task dir>/lab\n" +
		"wrapped .env, lab/x.\n" +
		"Read-only: ~/read/only\n  ~/read/more\n\n## Done when\nWrite: ~/after/scope\n"
	got := writeScopePaths([]byte(strings.ReplaceAll(brief, "BT", "`")))
	want := []string{"internal/a.go", "lab/", "~/lab/x/", "/abs/dir/", "~/Application Support/x", "and/or", "/abs/one", "/abs/two", ".env", "lab/x"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("writeScopePaths = %q, want %q", got, want)
	}
}

func scopeOf(write string) string {
	return "\n## Scope\nWrite: " + write + "\nRead-only: everything else\n"
}

// overlapRepo is a main checkout that ignores lab/, *.db and .horde/, with one task directory per brief.
func overlapRepo(t *testing.T, write map[string]string) string {
	t.Helper()
	main, _ := testkit.Repo(t)
	testkit.Write(t, filepath.Join(main, ".gitignore"), "lab/\nlab-2/\n*.db\n.horde/\n.worktrees/\nlink\n")
	for id, w := range write {
		overlapTask(t, main, id, w)
	}
	return main
}

func overlapTask(t *testing.T, main, id, write string) string {
	t.Helper()
	dir := filepath.Join(main, ".horde", "tasks", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "brief.md"), "# Task "+id+": x\n"+scopeOf(write))
	return dir
}

func overlapWarning(prefix, path, id string) string {
	return prefix + ": warning: " + path + " is also in the Write scope of running task " + id + ": both write it outside their worktrees\n"
}

func TestReportWriteOverlap(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, own, other, path string }{
		{"directory above", "lab/x", "lab/", "lab/x"},
		{"directory below", "lab/", "lab/x", "lab/"},
		{"equal after cleaning", "./lab//x", "lab/x/", "./lab//x"},
		{"trailing globs", "lab/**", "lab/x/*", "lab/"},
		{"whole components", "lab/x", "lab-2/, lab/x-2", ""},
		{"absent directory without a slash", "work/lab", "work/lab/x", "work/lab"},
		{"tracked paths", "internal/a.go", "internal/a.go", ""},
		{"ignored file", "state.db", "state.db", "state.db"},
		{"absolute", "/nowhere/a/b", "/nowhere/a", "/nowhere/a/b"},
		{"home, spelled two ways", "~/nowhere/a", home + "/nowhere/a/b", "~/nowhere/a"},
		{"absolute and relative", "MAIN/lab/x", "lab/", "MAIN/lab/x"},
		{"own worktree", "MAIN/.worktrees/feature-task-T1/a", "MAIN/.worktrees/feature-task-T1", ""},
		{"own task directory", ".horde/tasks/T1/", ".horde/", ""},
		{"the other's task directory", ".horde/", ".horde/tasks/T2/", ""},
		{"words", "the lab, state/of/things or and/or", "the lab, state/of/things or and/or", ""},
		{"no path", "none", "lab/", ""},
		{"one line for a path named twice", "lab/x and lab/x/", "lab/, lab/x", "lab/x"},
		{"tracked as relative and shared as absolute", "internal/a.go, MAIN/internal/a.go", "MAIN/internal/", "MAIN/internal/a.go"},
		{"outside the repository", "../x/y, lab/x", "../x/y, lab/", "lab/x"},
	}
	cases = append(cases, []struct{ name, own, other, path string }{
		{"tracked file in an ignored directory", "out/x", "out/", "out/x"},
		{"directory holding a tracked file, both whole", "keep/**", "keep/**", "keep/"},
		{"tracked file itself", "keep/.gitkeep", "keep/", ""},
		{"ignored path under a tracked directory", "internal/", "internal/lab/x", "internal/"},
		{"submodule beside an ignored path", "sub/x, sub/, lab/x", "sub/x, lab/", "lab/x"},
		{"braces", "lab/{a,b}", "lab/a", "lab/"},
		{"braces under home", "~/nowhere/{a,b}/c, internal/a.go", "~/nowhere/b", "~/nowhere/"},
		{"glob inside a path", "~/nowhere/*.json", "~/nowhere/a.json", "~/nowhere/"},
		{"glob over components", "lab/**/*", "lab/a", "lab/"},
		{"first component a glob", "*.db", "lab/x, state.db", ""},
		{"command words", "the /dev and `/dev` words", "the /dev and `/dev` words", ""},
		{"one-part directory", "/nowhere/", "/nowhere/**", "/nowhere/"},
		{"paths between spans", "`internal/horde`/launch.go, lab/x, `adopt.go`", "lab/", "lab/x"},
		{"text after a span", "`lab/x`(new)", "lab/x", "lab/x"},
		{"path going on after a span", "`~/nowhere/a`/b", "~/nowhere/a/c", ""},
		{"absolute glob in the checkout", "MAIN/*.db", "MAIN/other/x", ""},
		{"glob in the home directory, absolute", home + "/*.json", "~/nowhere/a", ""},
		{"glob above the checkout", "MAIN/../*/x", "MAIN/other/x", ""},
		{"the same glob in the checkout", "MAIN/*.db", "MAIN/*.db", "MAIN/*.db"},
		{"ignored by the glob's own pattern", "logs/*.db", "logs/*.db", "logs/"},
		{"ignored file against its glob", "logs/a.db", "logs/*.db", "logs/a.db"},
		{"ignored glob against the whole directory", "logs/", "logs/{a,b}.db", "logs/"},
		{"tracked glob against an ignored one", "logs/*.txt", "logs/*.db", ""},
		{"tracked file against an ignored glob", "logs/a.txt", "logs/*.db", ""},
		{"list in one span", "`/nowhere/a, /nowhere/b`", "/nowhere/b", "/nowhere/b"},
	}...)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			main := overlapRepo(t, nil)
			testkit.Write(t, filepath.Join(main, ".gitignore"), testkit.Read(t, filepath.Join(main, ".gitignore"))+"out/\nkeep/*\n!keep/.gitkeep\n")
			for _, f := range []string{"out/tracked", "keep/.gitkeep", "sub/file"} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(main, f)), 0o755); err != nil {
					t.Fatal(err)
				}
				testkit.Write(t, filepath.Join(main, f), "x")
			}
			testkit.Git(t, main, "add", "-f", "out/tracked", "keep/.gitkeep")
			testkit.Git(t, filepath.Join(main, "sub"), "init", "-q")
			testkit.Git(t, main, "update-index", "--add", "--cacheinfo", "160000,"+testkit.Git(t, main, "rev-parse", "HEAD")+",sub")
			fill := func(s string) string { return strings.ReplaceAll(s, "MAIN", main) }
			task := overlapTask(t, main, "T1", fill(c.own))
			overlapTask(t, main, "T2", fill(c.other))
			want := ""
			if c.path != "" {
				want = overlapWarning("launch", fill(c.path), "T2")
			}
			var out bytes.Buffer
			reportWriteOverlap("launch", main, task, "", []byte(scopeOf(fill(c.own))), &out)
			if out.String() != want {
				t.Errorf("got %q, want %q", out.String(), want)
			}
		})
	}
}

// One check-ignore call serves every task, and a path behind a symlink (fatal to git) does not stop the others.
func TestReportWriteOverlapAsksGitOnce(t *testing.T) {
	main := overlapRepo(t, map[string]string{"T1": "lab/x, link/x", "T2": "lab/", "T3": "link/"})
	if err := os.Symlink(t.TempDir(), filepath.Join(main, "link")); err != nil {
		t.Fatal(err)
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	testkit.Executable(t, filepath.Join(bin, "git"), "#!/bin/sh\necho \"$*\" >> "+log+"\nexec "+real+" \"$@\"\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	var out bytes.Buffer
	reportWriteOverlap("launch", main, filepath.Join(main, ".horde", "tasks", "T1"), "", []byte(scopeOf("lab/x, link/x")), &out)
	if want := overlapWarning("launch", "lab/x", "T2") + overlapWarning("launch", "link/x", "T3"); out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
	if n := strings.Count(testkit.Read(t, log), "check-ignore"); n != 1 {
		t.Errorf("%d check-ignore calls, want 1", n)
	}
}

func TestReportWriteOverlapWhenGitFails(t *testing.T) {
	main := overlapRepo(t, map[string]string{"T1": "lab/x, /nowhere/a", "T2": "lab/, /nowhere/a"})
	bin := t.TempDir()
	testkit.Executable(t, filepath.Join(bin, "git"), "#!/bin/sh\necho 'fatal: broke' >&2; exit 128\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	var out bytes.Buffer
	reportWriteOverlap("launch", main, filepath.Join(main, ".horde", "tasks", "T1"), "", []byte(scopeOf("lab/x, /nowhere/a")), &out)
	if lines := strings.SplitAfter(out.String(), "\n"); len(lines) != 3 || !strings.HasPrefix(lines[0], "launch: warning: relative Write paths not compared with other tasks: ") ||
		!strings.Contains(lines[0], "fatal: broke") || lines[1] != overlapWarning("launch", "/nowhere/a", "T2") {
		t.Errorf("got %q", out.String())
	}
}

func TestReportWriteOverlapGoesOnAfterAnUnreadableBrief(t *testing.T) {
	main := overlapRepo(t, map[string]string{"T1": "lab/x", "T3": "lab/"})
	tasks := filepath.Join(main, ".horde", "tasks")
	if err := os.MkdirAll(filepath.Join(tasks, "T2", "brief.md"), 0o755); err != nil { // a directory cannot be read
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tasks, "EMPTY"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(tasks, ".DS_Store"), "x")
	var out bytes.Buffer
	reportWriteOverlap("adopt", main, filepath.Join(tasks, "T1"), "", []byte(scopeOf("lab/x")), &out)
	lines := strings.SplitAfter(out.String(), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "adopt: warning: Write scope of task T2 not compared: ") || lines[1] != overlapWarning("adopt", "lab/x", "T3") {
		t.Errorf("got %q", out.String())
	}
}

func TestLaunchWarnsOfASharedWritePath(t *testing.T) {
	cases := []struct {
		name, other, finished string
		want                  string
	}{
		{"unfinished task", "lab/", "", overlapWarning("launch", "lab/x", "T2")},
		{"closed task", "lab/", "closed.json", ""},
		{"another directory", "lab-2/", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, main, task := launchRepo(t)
			testkit.Write(t, filepath.Join(main, ".git", "info", "exclude"), "lab/\nlab-2/\n.horde/\n.worktrees/\n")
			testkit.Write(t, filepath.Join(task, "brief.md"), testkit.Read(t, filepath.Join(task, "brief.md"))+scopeOf("lab/x"))
			other := overlapTask(t, main, "T2", c.other)
			if c.finished != "" {
				testkit.Write(t, filepath.Join(other, c.finished), "{\"reason\":\"done\"}")
			}
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || len(f.changes()) != 1 {
				t.Fatalf("exit %d, calls %q: %s%s", code, f.changes(), out.String(), errb.String())
			}
			if c.want == "" && strings.Contains(errb.String(), "Write scope") || strings.Count(errb.String(), "Write scope") > 1 ||
				!strings.Contains(errb.String(), c.want) || strings.Contains(out.String(), "Write scope") {
				t.Errorf("stdout %q\nstderr %q\nwant on stderr %q", out.String(), errb.String(), c.want)
			}
		})
	}
}

func TestAdoptWarnsOfASharedWritePath(t *testing.T) {
	r := newAdoptRig(t)
	main := filepath.Dir(filepath.Dir(filepath.Dir(r.task)))
	testkit.Write(t, filepath.Join(r.task, "brief.md"), adoptBrief+scopeOf("/nowhere/a/x"))
	overlapTask(t, main, "T2", "/nowhere/a/")
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 0 || lastOf(out) != "adopt: ok" || strings.Count(out, overlapWarning("adopt", "/nowhere/a/x", "T2")) != 1 {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

// The adopted session's worktree is the task's own whatever its name; the main checkout never is.
func TestAdoptKnowsTheSessionsWorktree(t *testing.T) {
	for _, c := range []struct {
		name, write string
		warn        bool
	}{{"worktree", "TREE/a", false}, {"main checkout", "MAIN/a", true}} {
		t.Run(c.name, func(t *testing.T) {
			r := newAdoptRig(t)
			main := filepath.Dir(filepath.Dir(filepath.Dir(r.task)))
			if c.warn {
				r.targetPath = main
			} else {
				testkit.Git(t, main, "worktree", "add", "-q", "--detach", r.targetPath)
			}
			r.session("ad-1", "claude", "default")
			write := strings.NewReplacer("TREE", r.targetPath, "MAIN", main).Replace(c.write)
			testkit.Write(t, filepath.Join(r.task, "brief.md"), adoptBrief+scopeOf(write))
			overlapTask(t, main, "T2", write)
			code, out := horde(t, "adopt", r.task, "worker")
			if code != 0 || strings.Contains(out, "Write scope") != c.warn {
				t.Errorf("exit %d, want a warning: %v:\n%s", code, c.warn, out)
			}
		})
	}
}

// An allowlist .gitignore ignores every name without a dot: the made-up child must not make its tracked directories ignored.
func TestReportWriteOverlapUnderAnAllowlist(t *testing.T) {
	main := overlapRepo(t, map[string]string{"T1": "internal/", "T2": "internal/"})
	testkit.Write(t, filepath.Join(main, ".gitignore"), "*\n!*/\n!*.*\n")
	if err := os.MkdirAll(filepath.Join(main, "internal"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, "internal", "a.go"), "x")
	testkit.Git(t, main, "add", "internal/a.go")
	var out bytes.Buffer
	reportWriteOverlap("launch", main, filepath.Join(main, ".horde", "tasks", "T1"), "", []byte(scopeOf("internal/")), &out)
	if out.Len() != 0 {
		t.Errorf("got %q, want none", out.String())
	}
}
