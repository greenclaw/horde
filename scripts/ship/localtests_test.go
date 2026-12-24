package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// at is the index of the first call that holds s, -1 for none.
func (r *rig) at(s string) int {
	return slices.IndexFunc(r.calls(), func(l string) bool { return strings.Contains(l, s) })
}

// The tests run on the head merged into origin/main, before the first look at GitHub's checks, and the merge names that
// head also without HORDE_PR_HEAD. An equal tree on main is installed without a second run.
func TestFullTestsRunBeforeTheWaitAndTheMergeNamesTheHead(t *testing.T) {
	r := newRig(t)
	out := r.do(0, "DONE")
	r.made("test-full", "install-only")
	order := []int{r.at(" fetch origin +refs/heads/main:refs/remotes/origin/main " + prHead), r.at(" worktree add -q --detach "), r.at(" merge --no-ff --no-edit --no-gpg-sign -q " + prHead),
		r.at(" test-full"), r.at("gh pr checks"), r.at("gh pr merge 7 -R o/r --merge --delete-branch --match-head-commit " + prHead)}
	if order[0] < 0 || !slices.IsSorted(order) {
		t.Errorf("order %v:\n%s", order, strings.Join(r.calls(), "\n"))
	}
	if !strings.Contains(out, "ship: running the full tests here on "+prHead) || strings.Contains(out, "before the install") {
		t.Errorf("%s", out)
	}
	if strings.Count(out, "wait for other heavy runs") != 1 {
		t.Errorf("the ship does not say that the tests may wait:\n%s", out)
	}
}

func TestRedLocalTestsMergeNothing(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_TEST_RC", "2")
	out := r.do(2, "LOCAL TESTS FAILED")
	r.made("test-full")
	if !strings.Contains(out, "--- FAIL: TestX") || r.count("gh pr merge") != 0 || r.count("gh pr checks") != 0 {
		t.Errorf("%s\n%s", out, strings.Join(r.calls(), "\n"))
	}
}

// what make says on stderr, such as heavy in its queue, is seen while the tests still wait
func TestTheWaitForTheQueueIsSeen(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MAKE_QUEUE", "1")
	var out strings.Builder
	code := ship([]string{"7"}, writerFunc(func(b []byte) (int, error) {
		if strings.Contains(string(b), "heavy: waiting, busy with: other tests") {
			os.WriteFile(filepath.Join(r.dir, "free"), nil, 0o644) // the queue moves on only now
		}
		return out.Write(b)
	}))
	if code != 0 {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// A make that did not start, or that passed but left a program behind on its output, is named as the cause of the red run.
func TestAMakeThatFailsWithoutATestIsNamed(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MAKE_LEAVES", "1")
	out := r.do(2, "LOCAL TESTS FAILED")
	if b, err := os.ReadFile(filepath.Join(r.dir, "child")); err != nil {
		t.Error(err)
	} else if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 0 {
		syscall.Kill(pid, syscall.SIGKILL)
	}
	if !strings.Contains(out, "\nmake: exec: WaitDelay expired before I/O complete\n") {
		t.Errorf("no cause:\n%s", out)
	}
	var live strings.Builder
	if _, e, code := execLive(ctx, &live, "horde-no-such-program"); code != 127 || live.String() != e || !strings.Contains(e, "not found") {
		t.Errorf("exit %d, returned %q, shown %q", code, e, live.String())
	}
}

// Tests that never end, such as a queue that never moves, end the ship by name: before the merge nothing is merged.
func TestLocalTestsTimeOut(t *testing.T) {
	if testLimit != 2*time.Hour {
		t.Errorf("limit %v", testLimit)
	}
	old := testLimit
	t.Cleanup(func() { testLimit = old })
	testLimit = 2 * time.Second
	for state, code := range map[string]int{"OPEN": 3, "MERGED": 2} {
		r := newRig(t)
		t.Setenv("FAKE_STATE", state)
		t.Setenv("FAKE_MAKE_HANG", "1")
		out := r.do(code, "LOCAL TESTS TIMED OUT")
		r.made("test-full")
		if r.count("gh pr merge") != 0 || strings.Contains(out, "is merged but not installed") != (state == "MERGED") {
			t.Errorf("%s:\n%s", state, out)
		}
	}
}

// A closed pull request is refused at once: no tests, no wait, no merge.
func TestClosedPullRequestIsRefusedAtOnce(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_STATE", "CLOSED")
	out := r.do(2, "MERGE FAILED")
	if !strings.Contains(out, "pr:#7 is closed") || r.count("make") != 0 || r.count("gh pr checks") != 0 || r.count("gh pr merge") != 0 {
		t.Errorf("%s\n%s", out, strings.Join(r.calls(), "\n"))
	}
}

func TestLocalMergeThatFails(t *testing.T) {
	for _, c := range []struct {
		rc, last string
		code     int
	}{{"1", "PR CONFLICTS WITH BASE", 3}, {"128", "LOCAL MERGE FAILED", 2}} {
		r := newRig(t)
		t.Setenv("FAKE_LOCAL_MERGE_RC", c.rc)
		if out := r.do(c.code, c.last); !strings.Contains(out, "Merge conflict in a.go") || r.count("make") != 0 || r.count("gh pr merge") != 0 {
			t.Errorf("%s\n%s", out, strings.Join(r.calls(), "\n"))
		}
	}
}

// Nothing is tested or merged when the head is unknown, not the expected one, or cannot be fetched.
func TestOpenPullRequestHeadIsCheckedFirst(t *testing.T) {
	other := strings.Repeat("2", 40)
	for name, c := range map[string]struct {
		env, val, last, says string
		code                 int
	}{
		"unreadable":     {"FAKE_HEAD", "FAIL", "GH UNREACHABLE", "", 3},
		"another head":   {"HORDE_PR_HEAD", other, "MERGE FAILED", "is at head " + prHead + ", not HORDE_PR_HEAD " + other, 2},
		"fetch fails":    {"FAKE_FETCH_RC", "1", "FETCH FAILED", "", 3},
		"no worktree":    {"FAKE_WT_FAIL", "1", "WORKTREE FAILED", "", 2},
		"tree not known": {"FAKE_TESTED_TREE", "", "LOCAL MERGE FAILED", "", 2},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			t.Setenv(c.env, c.val)
			if out := r.do(c.code, c.last); !strings.Contains(out, c.says) || r.count("make") != 0 || r.count("gh pr merge") != 0 {
				t.Errorf("%s\n%s", out, strings.Join(r.calls(), "\n"))
			}
		})
	}
}

// Files on main other than the tested ones, or an already merged pull request: the tests run in the install worktree.
func TestUntestedFilesAreTestedBeforeTheInstall(t *testing.T) {
	for name, c := range map[string]struct {
		env, val, why string
		before        []string // the make targets before the merge
	}{
		"main moved":     {"FAKE_INSTALL_TREE", "t2", "main moved after the tests", []string{"test-full"}},
		"tree unknown":   {"FAKE_INSTALL_TREE", "", "cannot be read", []string{"test-full"}},
		"already merged": {"FAKE_STATE", "MERGED", "was merged before this command", nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			t.Setenv(c.env, c.val)
			out := r.do(0, "DONE")
			r.made(append(slices.Clone(c.before), "test-full", "install-only")...)
			if strings.Count(out, "here before the install") != 1 || !strings.Contains(out, c.why) {
				t.Errorf("%s", out)
			}
			os.Remove(r.log)
			os.Remove(filepath.Join(r.dir, "tn"))
			t.Setenv("FAKE_TEST_RC", strings.Repeat("0 ", len(c.before))+"2")
			out = r.do(2, "LOCAL TESTS FAILED")
			r.made(append(slices.Clone(c.before), "test-full")...)
			if !strings.Contains(out, "pr:#7 is merged but not installed; rerunning the same command is safe") || r.count("horde ") != 0 {
				t.Errorf("%s", out)
			}
		})
	}
}

// note sets the completed runs on main of workflow; each is "<run id> <conclusion> <job conclusion>..." ("?": the jobs
// call fails).
func (r *rig) note(workflow string, runs ...string) {
	var list []string
	for _, s := range runs {
		f := strings.Fields(s)
		list = append(list, fmt.Sprintf(`{"databaseId":%s,"conclusion":%q,"url":"https://github.com/o/r/actions/runs/%s"}`, f[0], f[1], f[0]))
		var jobs []string
		for _, c := range f[2:] {
			jobs = append(jobs, fmt.Sprintf(`{"conclusion":%q}`, c))
		}
		if !slices.Contains(f, "?") {
			os.WriteFile(filepath.Join(r.dir, "jobs."+f[0]), []byte(fmt.Sprintf(`{"total_count":%d,"jobs":[%s]}`, len(jobs), strings.Join(jobs, ","))), 0o644)
		}
	}
	os.WriteFile(filepath.Join(r.dir, "notes."+workflow), []byte("["+strings.Join(list, ",")+"]"), 0o644)
}

func TestNoteOfAFailedRunOnMain(t *testing.T) {
	const url = "https://github.com/o/r/actions/runs/"
	for name, c := range map[string]struct {
		runs []string
		want string // the NOTE, "" for none
	}{
		"failed job":                       {[]string{"31 failure success failure"}, "ci-macos.yml failed on main: " + url + "31"},
		"timed out job":                    {[]string{"31 failure timed_out"}, "ci-macos.yml failed on main: " + url + "31"},
		"failed run without a job":         {[]string{"31 failure"}, "ci-macos.yml failed on main: " + url + "31"},
		"workflow that did not start":      {[]string{"31 startup_failure"}, "ci-macos.yml failed on main: " + url + "31"},
		"no run":                           {nil, ""},
		"no runner":                        {[]string{"31 failure cancelled"}, ""},
		"cancelled run without a job":      {[]string{"31 cancelled"}, ""},
		"newer green run":                  {[]string{"32 success", "31 failure failure"}, ""},
		"newer run of green and skipped":   {[]string{"32 neutral success skipped", "31 failure failure"}, ""},
		"failure behind a lost run":        {[]string{"33 failure cancelled", "32 cancelled", "31 failure failure"}, "ci-macos.yml failed on main: " + url + "31"},
		"jobs cannot be read":              {[]string{"32 failure ?", "31 failure failure"}, "HTTP 403: rate limit"},
		"green run needs no look at a job": {[]string{"32 success ?"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.note("ci-macos.yml", c.runs...)
			out := r.do(0, "DONE")
			if n := strings.Count(out, "ship: NOTE: "); c.want == "" && n != 0 || c.want != "" && (n != 1 || !strings.Contains(out, c.want)) {
				t.Errorf("%d notes, want %q:\n%s", n, c.want, out)
			}
			if len(r.sleeps) != 0 || strings.Contains(out, "waiting") && !strings.Contains(out, "waiting for CI on main") {
				t.Errorf("the ship waited (%v):\n%s", r.sleeps, out)
			}
		})
	}
}

func TestNoteAsksOnceAndLooksAtBothWorkflows(t *testing.T) {
	const list = "gh run list -R o/r --workflow %s --branch main --event push --status completed --limit 10 --json databaseId,conclusion,url"
	for name, c := range map[string][3]string{"failed call": {"FAIL", "HTTP 502"}, "not json": {"not json", "gave no usable answer"},
		"partial jobs": {`[{"databaseId":41,"conclusion":"failure","url":"u41"}]`, "the jobs of u41 cannot be read in full"}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			os.WriteFile(filepath.Join(r.dir, "jobs.41"), []byte(`{"total_count":3,"jobs":[{"conclusion":"success"}]}`), 0o644)
			os.WriteFile(filepath.Join(r.dir, "notes.ci.yml"), []byte(c[0]), 0o644)
			r.note("ci-macos.yml", "31 failure failure")
			out := r.do(0, "DONE")
			if strings.Count(out, "ship: NOTE: ") != 2 || !strings.Contains(out, c[1]) || !strings.Contains(out, "ci-macos.yml failed on main") {
				t.Errorf("%s", out)
			}
			for _, wf := range []string{"ci.yml", "ci-macos.yml", "ci-serial.yml"} {
				if n := r.count(fmt.Sprintf(list, wf)); n != 1 {
					t.Errorf("%d list calls for %s:\n%s", n, wf, strings.Join(r.calls(), "\n"))
				}
			}
		})
	}
}

// Real git and real make: main and the pull request each add a file. The tests see both, the main checkout is not
// touched, and the tested tree is that of the merge commit made on origin.
func TestTestedTreeIsTheTreeOfTheMergeOnOrigin(t *testing.T) {
	t.Setenv("MAKEFLAGS", "") // of the make this test may run under
	dir := t.TempDir()
	origin, root := filepath.Join(dir, "origin.git"), filepath.Join(dir, "main")
	testkit.Git(t, dir, "init", "-q", "--bare", "-b", "main", origin)
	testkit.Git(t, dir, "clone", "-q", origin, root)
	git := func(args ...string) string { return testkit.Git(t, root, args...) }
	commit := func(name, text string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", name)
		git("commit", "-q", "-m", name)
	}
	git("checkout", "-q", "-B", "main")
	commit("Makefile", "test-full:\n\t@cat from-main from-pr >> "+filepath.Join(dir, "seen")+"\n")
	git("push", "-q", "origin", "main")
	git("checkout", "-q", "-b", "pr")
	commit("from-pr", "pr\n")
	head := git("rev-parse", "HEAD")
	git("push", "-q", "origin", "pr")
	git("checkout", "-q", "main")
	commit("from-main", "main\n")
	git("push", "-q", "origin", "main")
	before := git("rev-parse", "HEAD")
	// a hook of the owner's must not run on the scratch merge
	hook := filepath.Join(root, ".git", "hooks", "commit-msg")
	os.MkdirAll(filepath.Dir(hook), 0o755)
	testkit.Executable(t, hook, "#!/bin/sh\nexit 1\n")

	var out strings.Builder
	tree, code := testMerged(root, head, &out)
	seen, _ := os.ReadFile(filepath.Join(dir, "seen"))
	if code != 0 || string(seen) != "main\npr\n" {
		t.Fatalf("code %d, the tests saw %q:\n%s", code, seen, out.String())
	}
	if git("rev-parse", "HEAD") != before || git("status", "--porcelain") != "" || strings.Count(git("worktree", "list"), "\n") != 0 {
		t.Errorf("the main checkout changed or a worktree is left: %s", git("worktree", "list"))
	}
	os.Remove(hook)
	git("merge", "-q", "--no-ff", "--no-edit", head)
	git("push", "-q", "origin", "main")
	if got := testkit.Git(t, origin, "rev-parse", "main^{tree}"); got != tree {
		t.Errorf("tested %s, origin's merge has %s", tree, got)
	}

	// and a real conflict
	git("checkout", "-q", "-b", "clash", before+"~1")
	commit("from-main", "other\n")
	clash := git("rev-parse", "HEAD")
	git("push", "-q", "origin", "clash")
	out.Reset()
	if _, code := testMerged(root, clash, &out); code != 3 || !strings.HasSuffix(out.String(), "PR CONFLICTS WITH BASE\n") || !strings.Contains(out.String(), "from-main") {
		t.Errorf("conflict: %d\n%s", code, out.String())
	}
}
