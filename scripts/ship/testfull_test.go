package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// fakeHeavy makes script the only heavy on PATH ("" for none), else make test-full would wait in this machine's queue.
func fakeHeavy(t *testing.T, script string) {
	t.Helper()
	path := slices.DeleteFunc(filepath.SplitList(os.Getenv("PATH")), func(dir string) bool {
		_, err := os.Stat(filepath.Join(dir, "heavy"))
		return err == nil
	})
	if script != "" {
		dir := t.TempDir()
		testkit.Executable(t, filepath.Join(dir, "heavy"), script)
		path = slices.Insert(path, 0, dir)
	}
	t.Setenv("PATH", strings.Join(path, string(os.PathListSeparator)))
}

// queue is a heavy that starts the command at once.
const queue = "#!/bin/sh\n[ \"$1 $2\" = \"tests --\" ] || exit 64\necho \"$1\" >> \"$HEAVY_LOG\"\nshift 2\nexec \"$@\"\n"

// The tests go through heavy when it is there and run without it when not; their failure keeps go's exit code, and a
// heavy that starts nothing is named as what failed.
func TestMakeTestFullUsesTheQueue(t *testing.T) {
	const good, bad = "func TestGood(t *testing.T) {}\n", "func TestBad(t *testing.T) { t.Error(\"one is not two\") }\n"
	for name, c := range map[string]struct {
		heavy, body string
		want        []string
		queued      bool
	}{
		"queue":                 {queue, good, nil, true},
		"queue, failed test":    {queue, bad, []string{"--- FAIL: TestBad", "go test failed (exit 1)"}, true},
		"no heavy":              {"", good, nil, false},
		"no heavy, failed test": {"", bad, []string{"--- FAIL: TestBad", "go test failed (exit 1)"}, false},
		"heavy refuses":         {"#!/bin/sh\necho 'heavy: no lock' >&2\nexit 71\n", good, []string{"heavy: no lock", "test-full: heavy did not start the tests (exit 71)"}, false},
		"heavy cannot run":      {"#!/no/such/shell\n", good, []string{"test-full: heavy did not start the tests (exit 12"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			fakeHeavy(t, c.heavy)
			log := filepath.Join(t.TempDir(), "log")
			t.Setenv("HEAVY_LOG", log)
			out, err := makeTestFull(t, c.body)
			if (err == nil) != (c.want == nil) || c.want == nil && out != "" {
				t.Errorf("%v\n%s", err, out)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("no %q in:\n%s", w, out)
				}
			}
			if strings.Contains(out, "did not start") && (strings.Contains(out, "go test failed") || strings.Contains(out, "no test ran")) {
				t.Errorf("a failure of heavy reads as one of the tests:\n%s", out)
			}
			if b, _ := os.ReadFile(log); (string(b) == "tests\n") != c.queued {
				t.Errorf("heavy started the tests: %q, want %v", b, c.queued)
			}
		})
	}
}

// test-full hands out at most 12 processes, or the number the caller chose.
func TestMakeTestFullSetsTheProcesses(t *testing.T) {
	fakeHeavy(t, "")
	const show = "func TestShow(t *testing.T) { t.Error(\"procs=\" + os.Getenv(\"HORDE_TEST_PROCS\") + \".\") }\n"
	for set, want := range map[string]string{"": fmt.Sprintf("procs=%d.", min(12, runtime.NumCPU())), "1": "procs=1."} {
		t.Setenv("HORDE_TEST_PROCS", set)
		if out, _ := makeTestFull(t, show); !strings.Contains(out, want) {
			t.Errorf("HORDE_TEST_PROCS=%q: no %q in:\n%s", set, want, out)
		}
	}
}

// makeTestFull runs the real make test-full in a throwaway module with body in its a_test.go; "" for no test.
func makeTestFull(t *testing.T, body string) (string, error) {
	t.Helper()
	makefile, err := filepath.Abs("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	testkit.Write(t, filepath.Join(dir, "go.mod"), "module x\n\ngo 1.22\n")
	testkit.Write(t, filepath.Join(dir, "a.go"), "package x\n")
	if body != "" {
		testkit.Write(t, filepath.Join(dir, "a_test.go"), "package x\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nvar _ = os.Args\n\n"+body)
	}
	t.Setenv("MAKEFLAGS", "") // of the make this test may run under
	o, err := exec.Command("make", "-s", "--no-print-directory", "-f", makefile, "-C", dir, "test-full").CombinedOutput()
	return string(o), err
}

// The real make test-full in a throwaway module: silent and 0 on a pass; else non-zero with what failed or skipped and
// its output, without the output of tests that passed.
func TestMakeTestFull(t *testing.T) {
	fakeHeavy(t, "")
	const pass = "func TestGood(t *testing.T) { t.Log(\"quiet words\") }\n"
	for name, c := range map[string]struct {
		body string // of a_test.go; "" for a module without a test
		want []string
	}{
		"pass":            {pass, nil},
		"live test skips": {pass + "func TestLiveEscalation(t *testing.T) { t.Skip(\"opt-in\") }\nfunc TestLiveReviewerSchema(t *testing.T) { t.Skip(\"opt-in\") }\n", nil},
		"skip":            {pass + "func TestAway(t *testing.T) { t.Skip(\"no such program\") }\n", []string{"no such program", "--- SKIP: TestAway", "a test was skipped"}},
		"skip by a name that only starts like a live test": {pass + "func TestLiveEscalationMore(t *testing.T) { t.Skip(\"why\") }\n", []string{"--- SKIP: TestLiveEscalationMore"}},
		"skipped subtest": {pass + "func TestTop(t *testing.T) { t.Run(\"sub\", func(t *testing.T) { t.Skip(\"why\") }) }\n", []string{"--- SKIP: TestTop/sub"}},
		// the skip line is glued to output without a line end
		"skip after a print": {pass + "func TestAway(t *testing.T) { print(\"abc\"); t.Skip(\"why\") }\n", []string{"--- SKIP: TestAway"}},
		"fail":               {pass + "func TestBad(t *testing.T) { t.Error(\"one is not two\") }\n", []string{"one is not two", "--- FAIL: TestBad", "FAIL\tx", "go test failed (exit 1)"}},
		"parallel fail": {pass + "func TestP(t *testing.T) {\n\tfor _, n := range []string{\"a\", \"b\"} {\n\t\tt.Run(n, func(t *testing.T) { t.Parallel(); if n == \"a\" { t.Error(\"a is wrong\") } else { t.Log(\"quiet words\") } })\n\t}\n}\n",
			[]string{"a is wrong", "--- FAIL: TestP/a"}},
		"panic":         {pass + "func TestBoom(t *testing.T) { panic(\"boom\") }\n", []string{"panic: boom", "go test failed"}},
		"exit":          {"func TestExit(t *testing.T) { println(\"last words\"); os.Exit(3) }\n", []string{"last words", "FAIL\tx"}},
		"compile error": {"func TestX(t *testing.T) { nosuch() }\n", []string{"undefined: nosuch", "go test failed"}},
		"no test":       {"", []string{"no test ran"}},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := makeTestFull(t, c.body)
			if (err == nil) != (c.want == nil) || c.want == nil && out != "" || strings.Contains(out, "quiet words") {
				t.Errorf("%v\n%s", err, out)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("no %q in:\n%s", w, out)
				}
			}
		})
	}
}
