package testkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests run the real go test on testdata/split: real child processes, no fake runner.

var splitNames = []string{"Test01Passes", "Test02Skips", "Test03Fails", "Test04RealEnv", "Test05Crashes", "Test06Binary",
	"Test07LeavesAProgram", "Test08", "Test09", "Test10", "Test11", "Test12",
	"Test13", "Test14", "Test15", "Test16", "Test17", "Test18", "Test19", "Test20", "Test21", "FuzzSeeds", "Example"}

// splitRun is one run of go test on the fixture.
type splitRun struct {
	cmd      *exec.Cmd
	out      bytes.Buffer
	log, tmp string
}

func newSplitRun(t *testing.T, mode, procs string, args ...string) *splitRun {
	t.Helper()
	r := &splitRun{log: filepath.Join(t.TempDir(), "log"), tmp: t.TempDir()}
	r.cmd = exec.Command("go", append(append([]string{"test"}, args...), "./testdata/split")...)
	home := os.Getenv("HOME")
	r.cmd.Env = append(os.Environ(), "SPLIT_MODE="+mode, "SPLIT_LOG="+r.log, "TMPDIR="+r.tmp, "HORDE_TEST_PROCS="+procs,
		"SPLIT_HOME="+home, "SPLIT_TMPDIR="+r.tmp, "SPLIT_HORDE_HOME="+os.Getenv("HORDE_HOME"))
	r.cmd.Stdout, r.cmd.Stderr = &r.out, &r.out
	return r
}

func (r *splitRun) run() (string, error) {
	err := r.cmd.Run()
	return r.out.String(), err
}

// ran returns the tests that ran, sorted, and in how many processes.
func (r *splitRun) ran(t *testing.T) (names []string, procs int) {
	t.Helper()
	b, err := os.ReadFile(r.log)
	if err != nil {
		t.Fatalf("no test ran: %v\n%s", err, r.out.String())
	}
	pids := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Fields(l)
		names, pids[f[1]] = append(names, f[0]), true
	}
	slices.Sort(names)
	return names, len(pids)
}

// clean fails when the run left one of testkit's directories behind.
func (r *splitRun) clean(t *testing.T) {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(r.tmp, "horde-test-*"))
	if len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func sorted(names []string) []string {
	s := slices.Clone(names)
	slices.Sort(s)
	return s
}

func TestSplitRunsEveryTestOnceInSeveralProcesses(t *testing.T) {
	for _, procs := range []string{"", "3", "100"} {
		r := newSplitRun(t, "", procs, "-count=1")
		out, err := r.run()
		names, n := r.ran(t)
		if err != nil || !slices.Equal(names, sorted(splitNames)) || n < 2 && procs != "" {
			t.Errorf("procs %q: %v, %d processes ran %v\n%s", procs, err, n, names, out)
		}
		if !strings.HasPrefix(out, "ok  \t") {
			t.Errorf("procs %q: a pass says more than go test does:\n%s", procs, out)
		}
		r.clean(t)
	}
}

// Any flag that filters, repeats or measures, and HORDE_TEST_PROCS=1, keep the one process.
func TestSplitOnlyAPlainFullRun(t *testing.T) {
	prof := filepath.Join(t.TempDir(), "prof")
	for _, c := range []struct {
		procs string
		args  []string
	}{
		{"1", nil}, {"3", []string{"-run=Test0"}}, {"3", []string{"-skip=Test08"}}, {"3", []string{"-count=2"}},
		{"3", []string{"-bench=."}}, {"3", []string{"-cover"}}, {"3", []string{"-cpu=2"}}, {"3", []string{"-shuffle=on"}},
		{"3", []string{"-cpuprofile=" + prof, "-o=" + prof + ".test"}}, {"3", []string{"-trace=" + prof, "-o=" + prof + ".test"}},
		{"3", []string{"-failfast"}}, {"3", []string{"-parallel=2"}},
	} {
		r := newSplitRun(t, "", c.procs, append([]string{"-count=1"}, c.args...)...)
		out, err := r.run()
		if names, n := r.ran(t); err != nil || n != 1 {
			t.Errorf("procs %s %v: %v, %d processes ran %v\n%s", c.procs, c.args, err, n, names, out)
		}
	}
	r := newSplitRun(t, "", "3", "-list=.")
	if out, err := r.run(); err != nil || strings.Count(out, "\n") != len(splitNames)+2 {
		t.Errorf("-list: %v\n%s", err, out)
	}
	for _, bad := range []string{"0", "-1", "many"} {
		if out, err := newSplitRun(t, "", bad, "-count=1").run(); err == nil || !strings.Contains(out, "HORDE_TEST_PROCS="+bad) {
			t.Errorf("HORDE_TEST_PROCS=%s: %v\n%s", bad, err, out)
		}
	}
}

// A failure reads as go test shows it, without the output of the tests that passed; -v shows all, each test in one piece.
func TestSplitOutputOfAFailure(t *testing.T) {
	r := newSplitRun(t, "fail", "3", "-count=1")
	out, err := r.run()
	want := "--- FAIL: Test03Fails (0.00s)\n    --- FAIL: Test03Fails/bad (0.00s)\n        split_test.go:"
	if err == nil || !strings.HasPrefix(out, want) || !strings.Contains(out, ": what went wrong\n            second line\n") {
		t.Errorf("%v, want the start %q:\n%s", err, want, out)
	}
	for _, not := range []string{"passing test", "good", "Test02", "\x16", "\x0f", "\x0e", "no result", "PASS"} {
		if strings.Contains(out, not) {
			t.Errorf("%q in:\n%s", not, out)
		}
	}
	if strings.Count(out, "\nFAIL\n") != 2 || !strings.Contains(out, "\nFAIL\nFAIL\t") { // of the test binary and of go test
		t.Errorf("FAIL lines:\n%s", out)
	}

	r = newSplitRun(t, "fail", "3", "-count=1", "-v")
	out, err = r.run()
	if err == nil || strings.ContainsAny(out, "\x16\x0f\x0e") || strings.Contains(out, "\nPASS\n") {
		t.Errorf("-v: %v\n%s", err, out)
	}
	for _, n := range splitNames {
		if strings.Count(out, "=== RUN   "+n+"\n") != 1 || strings.Count(out, ": "+n+" (") != 1 {
			t.Errorf("-v: not one start and one result of %s:\n%s", n, out)
		}
	}
	if !strings.Contains(out, "=== RUN   Test01Passes\nstdout of a passing test\n    split_test.go:") {
		t.Errorf("-v:\n%s", out)
	}
	// the result lines are those of one process: a subtest is indented below its test
	one, _ := newSplitRun(t, "fail", "1", "-count=1", "-v").run()
	if got, want := resultBlocks(out), resultBlocks(one); !slices.Equal(got, want) || !strings.Contains(one, "\n    --- FAIL: Test03Fails/bad (") {
		t.Errorf("-v: results\n%q\nin one process\n%q", got, want)
	}
}

// resultBlocks are the result lines of a -v run without their times, those of subtests joined to their test's, sorted.
func resultBlocks(out string) (blocks []string) {
	for l := range strings.Lines(out) {
		result, _, _ := strings.Cut(l, " (")
		if sub := strings.HasPrefix(l, "    --- "); sub && len(blocks) > 0 {
			blocks[len(blocks)-1] += "\n" + result
		} else if sub || strings.HasPrefix(l, "--- ") {
			blocks = append(blocks, result)
		}
	}
	slices.Sort(blocks)
	return blocks
}

func TestSplitOutputAsJSON(t *testing.T) {
	r := newSplitRun(t, "fail", "3", "-count=1", "-json")
	out, _ := r.run()
	got := map[string][]string{}
	for l := range strings.Lines(out) {
		var e struct{ Action, Test, Output string }
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("%v in %q", err, l)
		}
		if slices.Contains([]string{"run", "pass", "fail", "skip"}, e.Action) {
			got[e.Test] = append(got[e.Test], e.Action)
		}
	}
	want := map[string]string{"": "fail", "Test02Skips": "run skip", "Test03Fails": "run fail", "Test03Fails/bad": "run fail",
		"Test03Fails/good": "run pass", "FuzzSeeds/seed#0": "run pass"}
	for _, n := range splitNames {
		if want[n] == "" {
			want[n] = "run pass"
		}
	}
	for n, w := range want {
		if g := strings.Join(got[n], " "); g != w {
			t.Errorf("%q: %q, want %q", n, g, w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d tests with events, want %d: %v", len(got), len(want), got)
	}
}

// No test is lost unseen: a process that dies in any way fails the run, which names the test that ran in it and the ones
// it never came to.
func TestSplitNamesTestsWithoutAResult(t *testing.T) {
	for mode, c := range map[string]struct {
		args []string
		want []string
	}{
		"exit":   {nil, []string{"last words", "exit status 3", "no result: Test05Crashes", "never started: Test21"}},
		"exit0":  {nil, []string{"unexpected call to os.Exit(0)", "never started: Test21"}},
		"panic":  {nil, []string{"--- FAIL: Test05Crashes", "panic: boom", "exit status 2", "never started: Test21"}},
		"killed": {nil, []string{"signal: killed", "no result: Test05Crashes", "never started: Test21"}},
		"twice":  {nil, []string{"reported 2 times: Test05Crashes"}},
		"hang":   {[]string{"-timeout=3s"}, []string{"panic: test timed out", "no result: Test05Crashes", "never started: Test21"}},
		"stopped": {[]string{"-timeout=3s"}, []string{"signal: killed", "time limit", "no result: Test05Crashes",
			"never started: Test21"}},
	} {
		vs := []string{"-v=false", "-v=true"}
		if len(c.args) > 0 {
			vs = vs[:1] // seconds each
		}
		for _, v := range vs {
			t.Run(mode+v, func(t *testing.T) {
				t.Parallel()
				r := newSplitRun(t, mode, "2", append([]string{"-count=1", v}, c.args...)...)
				start := time.Now()
				out, err := r.run()
				if err == nil || !strings.Contains(out, "\nFAIL\t") {
					t.Errorf("the run passed: %v\n%s", err, out)
				}
				for _, w := range c.want {
					if !strings.Contains(out, w) {
						t.Errorf("no %q in:\n%s", w, out)
					}
				}
				if d := time.Since(start); d > 50*time.Second {
					t.Errorf("it took %v", d)
				}
				r.clean(t)
			})
		}
	}
}

// go caches no split run: a change of what the tests only build or start would be answered "ok (cached)". A run in one
// process keeps the cache, but its entry never answers for a split run.
func TestSplitIsNeverAnsweredFromTheCache(t *testing.T) {
	src := t.TempDir()
	entries, err := os.ReadDir("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries { // whatever the binary is built from or embeds
		if !e.IsDir() || e.Name() == "bin" || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if err := os.CopyFS(filepath.Join(src, e.Name()), os.DirFS(filepath.Join("..", "..", e.Name()))); err != nil {
			t.Fatal(err)
		}
	}
	Write(t, filepath.Join(src, "go.mod"), Read(t, "../../go.mod"))
	tmp := t.TempDir()
	run := func(procs string) (string, error) {
		r := newSplitRun(t, "binary", procs, "-trimpath")
		r.cmd.Dir = filepath.Join(src, "internal", "testkit")
		// the same environment each time, or go sees a changed variable
		r.cmd.Env = append(r.cmd.Env, "SPLIT_LOG=", "TMPDIR="+tmp, "SPLIT_TMPDIR="+tmp, "GOFLAGS=-trimpath")
		return r.run()
	}
	for _, procs := range []string{"1", "3", "3"} {
		if out, err := run(procs); err != nil || strings.Contains(out, "(cached)") {
			t.Fatalf("procs %s: %v\n%s", procs, err, out)
		}
	}
	if out, err := run("1"); err != nil || !strings.Contains(out, "(cached)") {
		t.Errorf("one process no longer keeps the cache: %v\n%s", err, out)
	}
	for _, f := range []struct{ path, add string }{
		{"cmd/horde/main.go", "\nfunc init() { println(\"SPLIT_MARKER\") }\n"},
		{"internal/horde/templates/HORDE.md", "\nSPLIT_MARKER\n"},
	} {
		p := filepath.Join(src, f.path)
		old := Read(t, p)
		Write(t, p, old+f.add)
		if out, err := run("3"); err == nil || !strings.Contains(out, "the binary holds the marker") {
			t.Errorf("a change of %s was not seen: %v\n%s", f.path, err, out)
		}
		Write(t, p, old)
	}
}

// A signal to the parent alone ends the children too, with the programs their tests started, and nothing of them stays in the temporary directory.
// Where ps fails, the programs are not found and the run says so.
func TestSplitEndsItsProcessesOnASignal(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "split.test")
	if out, err := exec.Command("go", "test", "-c", "-o", bin, "./testdata/split").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	noPS := t.TempDir()
	Executable(t, filepath.Join(noPS, "ps"), "#!/bin/sh\nexit 1\n")
	for i, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGTERM} {
		r, psFails := newSplitRun(t, "hang", "3"), i == 2
		if psFails {
			r.cmd.Env = append(r.cmd.Env, "PATH="+noPS+":"+os.Getenv("PATH"))
		}
		cmd := exec.Command(bin)
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = "testdata/split", r.cmd.Env, &r.out, &r.out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pid, program := "", ""
		for i := 0; program == ""; i++ {
			if i > 600 {
				cmd.Process.Kill()
				t.Fatalf("Test05Crashes did not start:\n%s", r.out.String())
			}
			time.Sleep(50 * time.Millisecond)
			b, _ := os.ReadFile(r.log)
			for l := range strings.Lines(string(b)) {
				if f := strings.Fields(l); len(f) == 3 && f[0] == "Test05Crashes" {
					pid = f[1]
				} else if len(f) == 3 && f[0] == "program" {
					program = f[1]
				}
			}
		}
		if pid == fmt.Sprint(cmd.Process.Pid) {
			t.Fatal("the test ran in the parent")
		}
		start := time.Now()
		cmd.Process.Signal(sig)
		if psFails { // nobody else ends it, and it holds the output open
			exec.Command("kill", "-9", program).Run()
		}
		err := cmd.Wait()
		if says := strings.Contains(r.out.String(), "; the programs its tests started may still run: ps: exit status 1"); says != psFails {
			t.Errorf("ps fails: %v, the run says so: %v\n%s", psFails, says, r.out.String())
		}
		if err == nil || time.Since(start) > 20*time.Second || !strings.Contains(r.out.String(), "no result: Test05Crashes") {
			t.Errorf("%v: %v after %v\n%s", sig, err, time.Since(start), r.out.String())
		}
		time.Sleep(100 * time.Millisecond) // a killed orphan is reaped a moment later
		for _, p := range []string{pid, program} {
			if exec.Command("kill", "-0", p).Run() == nil {
				t.Errorf("%v: %s still runs (child %s, its program %s)", sig, p, pid, program)
			}
		}
		r.clean(t)
	}
}
