package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The real make test-full in a throwaway module: silent and 0 on a pass; else non-zero with what failed or skipped and
// its output, without the output of tests that passed.
func TestMakeTestFull(t *testing.T) {
	makefile, err := filepath.Abs("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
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
			dir := t.TempDir()
			write := func(name, s string) {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write("go.mod", "module x\n\ngo 1.22\n")
			write("a.go", "package x\n")
			if c.body != "" {
				write("a_test.go", "package x\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nvar _ = os.Args\n\n"+c.body)
			}
			t.Setenv("MAKEFLAGS", "") // of the make this test may run under
			o, err := exec.Command("make", "-s", "--no-print-directory", "-f", makefile, "-C", dir, "test-full").CombinedOutput()
			out := string(o)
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
