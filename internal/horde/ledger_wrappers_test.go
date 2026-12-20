package horde

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// checkCmdIn runs report check for a single command check in tree against the given ledger rows.
func checkCmdIn(t *testing.T, cmdCheck, tree string, rows ...string) (int, string) {
	t.Helper()
	_, taskDir := testkit.TaskFixture(t)
	brief := strings.Replace(testkit.SampleBrief, "- §go test ./...§ passes", "- §"+cmdCheck+"§ passes", 1)
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(brief, "§", "`"))
	r := goodReport()
	r["done_when"].([]any)[0].(map[string]any)["check"] = cmdCheck
	writeReport(t, taskDir, r)
	return horde(t, "report", "check", taskDir, "--ledger", ledgerFile(t, rows...), "--fresh", tree)
}

func treeRowAt(t *testing.T, ts time.Time, ok bool, tree, cmd string) string {
	t.Helper()
	m := map[string]any{
		"ts":    ts.Format(time.RFC3339Nano),
		"agent": "",
		"ok":    ok,
		"cmd":   cmd,
	}
	if tree != "" {
		m["tree"] = tree
	}
	b, _ := json.Marshal(m)
	return string(b) + "\n"
}

func TestLedger12DirectoryWrappers(t *testing.T) {
	a, b := twoTrees(t)
	sub := filepath.Join(a, "sub")
	spaced := filepath.Join(a, "dir with space")
	bSub := filepath.Join(b, "sub")
	for _, dir := range []string{sub, spaced, bSub} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name  string
		check string
		cmd   string
		want  string // "" = pass
	}{
		// Real refused rows from DIGEST-3 (f7821767-*.jsonl rows 20-22)
		{"DIGEST-3 go vet", "go vet ./...", "( cd " + a + "/ && go vet ./... ) 2>&1", ""},
		{"DIGEST-3 go test", "go test ./...", "( cd " + a + "/ && go test ./... ) 2>&1", ""},
		{"DIGEST-3 make build", "make build", "( cd " + a + "/ && make build ) 2>&1", ""},

		// Real refused rows from RISK-SELF (42d28f66-*.jsonl rows 17-18)
		{"RISK-SELF go vet", "go vet ./...", "(cd '" + a + "/' && go vet ./...)", ""},
		{"RISK-SELF go test", "go test ./...", "(cd '" + a + "/' && go test ./...)", ""},

		// Real refused rows from DIGEST-LABEL (32dbea43-*.jsonl rows 25-27)
		{"DIGEST-LABEL go -C single-quoted vet", "go vet ./...", "go -C '" + a + "' vet ./...", ""},
		{"DIGEST-LABEL go -C single-quoted test", "go test ./...", "go -C '" + a + "' test ./...", ""},
		{"DIGEST-LABEL make -C single-quoted build", "make build", "make -C '" + a + "' build", ""},

		// Double-quoted dirs, dirs with spaces, attached redirects, unquoted make -C
		{"double-quoted subshell cd", "go test ./...", `(cd "` + a + `" && go test ./...)`, ""},
		{"double-quoted go -C", "go test ./...", `go -C "` + a + `" test ./...`, ""},
		{"double-quoted make -C", "make build", `make -C "` + a + `" build`, ""},
		{"single-quoted space in subshell cd", "go test ./...", `(cd '` + spaced + `' && go test ./...)`, ""},
		{"single-quoted space in go -C", "go test ./...", `go -C '` + spaced + `' test ./...`, ""},
		{"single-quoted space in make -C", "make build", `make -C '` + spaced + `' build`, ""},
		{"attached redirect 2>&1", "go test ./...", "(cd " + a + " && go test ./...)2>&1", ""},
		{"attached redirect >out.log", "go test ./...", "(cd " + a + " && go test ./...)>out.log", ""},
		{"spaced paren with multiple redirects", "go test ./...", "( cd " + a + " && go test ./... ) > out.log 2>&1", ""},
		{"unquoted make -C abs", "make build", "make -C " + a + " build", ""},
		{"unquoted make -C rel", "make build", "make -C sub build", ""},

		// Negative cases: DIGEST-3, RISK-SELF, DIGEST-LABEL forms pointing outside tree a (into b)
		{"outside DIGEST-3 form", "go vet ./...", "( cd " + b + "/ && go vet ./... ) 2>&1", "never ran"},
		{"outside RISK-SELF form", "go test ./...", "(cd '" + b + "/' && go test ./...)", "never ran"},
		{"outside DIGEST-LABEL go -C form", "go test ./...", "go -C '" + b + "' test ./...", "never ran"},
		{"outside DIGEST-LABEL make -C form", "make build", "make -C '" + b + "' build", "never ran"},

		// Negative cases: shell expansions, globs, escapes, flags, multi-arg cd
		{"single-quoted $D", "go test ./...", "(cd '$D' && go test ./...)", "never ran"},
		{"double-quoted $D", "go test ./...", `(cd "$D" && go test ./...)`, "never ran"},
		{"single-quoted ~/sub", "go test ./...", "(cd '~/sub' && go test ./...)", "never ran"},
		{"double-quoted ~/sub", "go test ./...", `(cd "~/sub" && go test ./...)`, "never ran"},
		{"single-quoted backtick", "go test ./...", "(cd '`pwd`' && go test ./...)", "never ran"},
		{"single-quoted glob *", "go test ./...", "(cd 'sub*' && go test ./...)", "never ran"},
		{"single-quoted glob ?", "go test ./...", "(cd 'sub?' && go test ./...)", "never ran"},
		{"single-quoted glob []", "go test ./...", "(cd 'sub[0]' && go test ./...)", "never ran"},
		{"single-quoted brace {}", "go test ./...", "(cd '{sub,..}' && go test ./...)", "never ran"},
		{"go -C single-quoted $D", "go test ./...", "go -C '$D' test ./...", "never ran"},
		{"make -C single-quoted ~/sub", "make build", "make -C '~/sub' build", "never ran"},
		{"single-quoted parent escape", "go test ./...", "(cd '../other' && go test ./...)", "never ran"},
		{"single-quoted cd -", "go test ./...", "(cd '-' && go test ./...)", "never ran"},
		{"single-quoted cd +1", "go test ./...", "(cd '+1' && go test ./...)", "never ran"},
		{"cd two args", "go test ./...", "(cd 'sub' 'extra' && go test ./...)", "never ran"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out := checkCmdIn(t, c.check, a, treeCommandLine(t, a, c.cmd))
			if c.want == "" {
				if code != 0 {
					t.Errorf("want pass for %q, got exit %d:\n%s", c.cmd, code, out)
				}
			} else if code != 1 || !strings.Contains(out, c.want) {
				t.Errorf("want %q for %q, got exit %d:\n%s", c.want, c.cmd, code, out)
			}
		})
	}
}

func TestLedger12BareCD(t *testing.T) {
	a, b := twoTrees(t)
	if err := os.MkdirAll(filepath.Join(a, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		cmd  string
		want string // "" = pass
	}{
		// Negative cases
		{"bare cd /elsewhere &&", "cd /elsewhere && go test ./...", "never ran"},
		{"bare cd /elsewhere;", "cd /elsewhere; go test ./...", "never ran"},
		{"bare cd other tree &&", "cd " + b + " && go test ./...", "never ran"},
		{"bare cd other tree;", "cd " + b + "; go test ./...", "never ran"},
		{"bare cd no arg", "cd && go test ./...", "never ran"},
		{"bare cd -", "cd - && go test ./...", "never ran"},
		{"bare cd ../other", "cd ../other && go test ./...", "never ran"},
		{"bare cd /elsewhere && echo ok &&", "cd /elsewhere && echo ok && go test ./...", "never ran"},
		{"bare cd /elsewhere && cd sub &&", "cd /elsewhere && cd sub && go test ./...", "never ran"},
		{"subshell cd /elsewhere && check && true", "(cd /elsewhere && go test ./... && true)", "never ran"},
		{"false || cd /elsewhere; check", "false || cd /elsewhere; go test ./...", "never ran"},
		{"bare cd /elsewhere && go -C sub", "cd /elsewhere && go -C sub test ./...", "never ran"},
		{"pushd /elsewhere &&", "pushd /elsewhere && go test ./...", "never ran"},
		{"popd &&", "popd && go test ./...", "never ran"},
		{"builtin cd /x;", "builtin cd /x; go test ./...", "never ran"},
		{"command cd /x &&", "command cd /x && go test ./...", "never ran"},
		{"command -p cd /x &&", "command -p cd /x && go test ./...", "never ran"},
		{"brace cd /x;", "{ cd /x; } && go test ./...", "never ran"},
		{"brace cd /x &&", "{ cd /x && go test ./...; }", "never ran"},
		{"subshell builtin cd /elsewhere", "(builtin cd /elsewhere && go test ./...)", "never ran"},
		{"subshell pushd /elsewhere", "(pushd /elsewhere && go test ./...)", "never ran"},
		{"bad cd then false && good cd;", "cd /tmp; false && cd " + a + "; go test ./...", "never ran"},
		{"bad cd then good cd;", "cd /tmp && rm f; cd " + a + "; go test ./...", "never ran"},
		{"bad cd then good cd && bad cd &&", "cd /tmp && rm f; cd " + a + " && cd /elsewhere && go test ./...", "never ran"},
		{"subshell semicolon after true", "(true; cd " + a + "; go test ./...)", "never ran"},

		// Positive cases
		{"bare cd tree &&", "cd " + a + " && go test ./...", ""},
		{"bare cd single-quoted tree &&", "cd '" + a + "' && go test ./...", ""},
		{"bare cd tree;", "cd " + a + "; go test ./...", ""},
		{"bare cd rel sub &&", "cd sub && go test ./...", ""},
		{"true; bare cd tree &&", "true; cd " + a + " && go test ./...", ""},
		{"closed subshell cd /elsewhere; check", "(cd /elsewhere && echo ok); go test ./...", ""},
		{"pushd tree &&", "pushd " + a + " && go test ./...", ""},
		{"builtin cd tree &&", "builtin cd " + a + " && go test ./...", ""},
		{"brace cd tree;", "{ cd " + a + "; } && go test ./...", ""},
		{"bad cd then good abs cd &&", "cd /tmp && rm f; cd " + a + " && go test ./...", ""},
		{"bad cd then quoted abs cd && rel cd &&", "cd /tmp && rm f; cd '" + a + "' && cd sub && go test ./...", ""},
		{"subshell true; cd tree &&", "(true; cd " + a + " && go test ./...)", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out := checkIn(t, a, treeCommandLine(t, a, c.cmd))
			if c.want == "" {
				if code != 0 {
					t.Errorf("want pass for %q, got exit %d:\n%s", c.cmd, code, out)
				}
			} else if code != 1 || !strings.Contains(out, c.want) {
				t.Errorf("want %q for %q, got exit %d:\n%s", c.want, c.cmd, code, out)
			}
		})
	}
}

func TestLedger12ClosestRecorded(t *testing.T) {
	a, b := twoTrees(t)
	now := time.Now()

	t.Run("extra flags hint on one line", func(t *testing.T) {
		code, out := checkIn(t, a, treeRowAt(t, now, true, a, "go test -run X ./..."))
		want := `ran in this tree with different arguments; run it as written after your last change; closest recorded: "go test -run X ./..." (extra: -run X)`
		if code != 1 || len(strings.Split(strings.TrimSpace(out), "\n")) != 1 || !strings.Contains(out, want) {
			t.Errorf("want single line containing %q, got %d:\n%s", want, code, out)
		}
	})

	t.Run("missing token hint", func(t *testing.T) {
		code, out := checkCmdIn(t, "go test -race ./...", a, treeRowAt(t, now, true, a, "go test ./..."))
		want := `closest recorded: "go test ./..." (missing: -race)`
		if code != 1 || !strings.Contains(out, want) {
			t.Errorf("want %q, got %d:\n%s", want, code, out)
		}
	})

	t.Run("both extra and missing tokens", func(t *testing.T) {
		code, out := checkIn(t, a, treeRowAt(t, now, true, a, "go vet ./..."))
		want := `closest recorded: "go vet ./..." (extra: vet; missing: test)`
		if code != 1 || !strings.Contains(out, want) {
			t.Errorf("want %q, got %d:\n%s", want, code, out)
		}
	})

	t.Run("longest prefix wins over newer shorter prefix", func(t *testing.T) {
		code, out := checkIn(t, a,
			treeRowAt(t, now.Add(-time.Minute), true, a, "go test -run X ./..."),
			treeRowAt(t, now, true, a, "go vet ./..."),
		)
		if code != 1 || !strings.Contains(out, `closest recorded: "go test -run X ./..." (extra: -run X)`) {
			t.Errorf("got %d:\n%s", code, out)
		}
	})

	t.Run("tie picks newest", func(t *testing.T) {
		code, out := checkIn(t, a,
			treeRowAt(t, now.Add(-time.Minute), true, a, "go test -run A ./..."),
			treeRowAt(t, now, true, a, "go test -run B ./..."),
		)
		if code != 1 || !strings.Contains(out, `closest recorded: "go test -run B ./..." (extra: -run B)`) {
			t.Errorf("got %d:\n%s", code, out)
		}
	})

	t.Run("no shared first token means no hint", func(t *testing.T) {
		code, out := checkIn(t, a, treeRowAt(t, now, true, a, "make build"))
		if code != 1 || strings.Contains(out, "closest recorded:") {
			t.Errorf("expected no closest hint, got %d:\n%s", code, out)
		}
	})

	t.Run("row from another tree is not suggested", func(t *testing.T) {
		code, out := checkIn(t, a, treeRowAt(t, now, true, b, "go test -run X ./..."))
		if code != 1 || strings.Contains(out, "closest recorded:") {
			t.Errorf("must not suggest command from tree b, got %d:\n%s", code, out)
		}
	})

	t.Run("row after bad cd is not suggested", func(t *testing.T) {
		code, out := checkIn(t, a, treeRowAt(t, now, true, a, "cd /elsewhere && go test -run X ./..."))
		if code != 1 || strings.Contains(out, "closest recorded:") {
			t.Errorf("must not suggest command after bad cd, got %d:\n%s", code, out)
		}
	})

	t.Run("failed or piped exact command adds no closest hint", func(t *testing.T) {
		for _, row := range []string{
			treeRowAt(t, now, false, a, "go test ./..."),
			treeRowAt(t, now, true, a, "go test ./... | tail -3"),
		} {
			code, out := checkIn(t, a, row, treeRowAt(t, now, true, a, "go test -run X ./..."))
			if code != 1 || strings.Contains(out, "closest recorded:") {
				t.Errorf("must not add closest hint when exact check already has a reason, got %d:\n%s", code, out)
			}
		}
	})
}

func TestLedger12FreshnessOutsideTree(t *testing.T) {
	// Reproduces DIGEST-2 (fb-ab2793156e): a changed file outside the checked tree (e.g. ~/.claude/workflows/dev-review-gate.js)
	// must not make a passing check stale.
	mainDir, taskDir := testkit.TaskFixture(t)
	wt := filepath.Join(filepath.Dir(mainDir), "wt")
	base := time.Now().Add(-time.Hour)
	passAt := base.Add(time.Minute)

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "dev-review-gate.js")
	testkit.Write(t, outsideFile, "export const meta = {};\n")
	if err := os.Chtimes(outsideFile, base.Add(10*time.Minute), base.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Tracked file unchanged since pass
	inTree := filepath.Join(mainDir, "a.txt")
	if err := os.Chtimes(inTree, base, base); err != nil {
		t.Fatal(err)
	}

	// Symlink inside mainDir pointing outside
	symInside := filepath.Join(mainDir, "outside-link.js")
	if err := os.Symlink(outsideFile, symInside); err != nil {
		t.Fatal(err)
	}

	// File inside another worktree wt, newer than pass
	wtFile := filepath.Join(wt, "wt-only.go")
	testkit.Write(t, wtFile, "package main\n")
	if err := os.Chtimes(wtFile, base.Add(10*time.Minute), base.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}

	l := ledgerFile(t, treeRowAt(t, passAt, true, mainDir, "go test ./..."))

	for _, changed := range [][]any{
		{"a.txt", outsideFile},
		{"outside-link.js"},
		{wtFile},
	} {
		r := goodReport()
		r["changed_files"] = changed
		writeReport(t, taskDir, r)
		if code, out := horde(t, "report", "check", taskDir, "--ledger", l, "--fresh", mainDir); code != 0 {
			t.Errorf("changed_files=%v must not make pass stale, got %d:\n%s", changed, code, out)
		}
	}

	// File inside mainDir modified after pass still makes it stale
	testkit.Write(t, inTree, "changed\n")
	if err := os.Chtimes(inTree, base.Add(10*time.Minute), base.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	r := goodReport()
	r["changed_files"] = []any{"a.txt", outsideFile}
	writeReport(t, taskDir, r)
	if code, out := horde(t, "report", "check", taskDir, "--ledger", l, "--fresh", mainDir); code != 1 || !strings.Contains(out, "a.txt") {
		t.Errorf("in-tree change must still be stale, got %d:\n%s", code, out)
	}
}

func TestLedger12TreeRuleWaiver(t *testing.T) {
	// Reproduces BENCH-1 (fb-2b8b9b06b1, 837bee71-*.jsonl): files only under main/.horde/tasks/BENCH, clean checked tree,
	// command ran in worktree wt.
	baseTime := time.Now().Add(-time.Hour)
	passAt := baseTime.Add(time.Minute)
	setup := func(t *testing.T) (mainDir, wt, taskDir, benchDir, checkCmd, ledger string) {
		t.Helper()
		mainDir, wt = testkit.Repo(t)
		baseSHA := testkit.Git(t, mainDir, "rev-parse", "HEAD")
		taskDir = filepath.Join(mainDir, ".horde", "tasks", "BENCH-1")
		benchDir = filepath.Join(mainDir, ".horde", "tasks", "BENCH")
		for _, d := range []string{taskDir, benchDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		benchPy := filepath.Join(benchDir, "bench.py")
		testBenchPy := filepath.Join(benchDir, "test_bench.py")
		testkit.Write(t, benchPy, "print('bench')\n")
		testkit.Write(t, testBenchPy, "print('test')\n")
		for _, p := range []string{benchPy, testBenchPy} {
			if err := os.Chtimes(p, baseTime, baseTime); err != nil {
				t.Fatal(err)
			}
		}

		checkCmd = "python3 -m unittest discover -s " + benchDir
		brief := "Ticket: none     Base: main @ " + baseSHA + "\n" +
			strings.Replace(testkit.SampleBrief, "- §go test ./...§ passes", "- §"+checkCmd+"§ passes", 1)
		testkit.Write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(brief, "§", "`"))

		ledger = ledgerFile(t, treeRowAt(t, passAt, true, wt, checkCmd))
		return mainDir, wt, taskDir, benchDir, checkCmd, ledger
	}

	t.Run("horde changed_files and clean main tree passes from wt", func(t *testing.T) {
		mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{filepath.Join(benchDir, "bench.py"), filepath.Join(benchDir, "test_bench.py")}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 0 {
			t.Errorf("want pass when all changed_files under .horde/ and checked tree clean, got %d:\n%s", code, out)
		}
	})

	t.Run("horde changed_files passes even when fresh is outside any git checkout", func(t *testing.T) {
		_, _, taskDir, _, checkCmd, ledger := setup(t)
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{".horde/tasks/BENCH/bench.py"}
		writeReport(t, taskDir, r)

		outsideFresh := t.TempDir()
		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", outsideFresh); code != 0 {
			t.Errorf("want pass with --fresh outside git when changed_files are under .horde/, got %d:\n%s", code, out)
		}
	})

	t.Run("outside-git changed_files passes when fresh is outside any git checkout", func(t *testing.T) {
		_, _, taskDir, _, checkCmd, ledger := setup(t)
		outsideFile := filepath.Join(t.TempDir(), "workflow.js")
		testkit.Write(t, outsideFile, "export const meta = {};\n")
		if err := os.Chtimes(outsideFile, baseTime, baseTime); err != nil {
			t.Fatal(err)
		}
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{outsideFile}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", filepath.Dir(outsideFile)); code != 0 {
			t.Errorf("want pass when all changed_files outside git and fresh outside git, got %d:\n%s", code, out)
		}
	})

	t.Run("untracked non-ignored file blocks waiver", func(t *testing.T) {
		mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
		testkit.Write(t, filepath.Join(mainDir, "new.go"), "package main\n")
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{filepath.Join(benchDir, "bench.py")}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, "another tree") || !strings.Contains(out, "tree rule not waived: checked tree has untracked file new.go") {
			t.Errorf("untracked non-ignored file must block waiver with reason, got %d:\n%s", code, out)
		}
	})

	t.Run("gitignored file does not block waiver", func(t *testing.T) {
		mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
		testkit.Write(t, filepath.Join(mainDir, ".gitignore"), "*.tmp\n")
		testkit.Git(t, mainDir, "add", ".gitignore")
		testkit.Git(t, mainDir, "commit", "-q", "-m", "ignore tmp")
		testkit.Write(t, filepath.Join(mainDir, "scratch.tmp"), "tmp\n")
		baseSHA := testkit.Git(t, mainDir, "rev-parse", "HEAD")
		brief := "Ticket: none     Base: main @ " + baseSHA + "\n" +
			strings.Replace(testkit.SampleBrief, "- §go test ./...§ passes", "- §"+checkCmd+"§ passes", 1)
		testkit.Write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(brief, "§", "`"))

		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{filepath.Join(benchDir, "bench.py")}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 0 {
			t.Errorf("gitignored file must not block waiver, got %d:\n%s", code, out)
		}
	})

	t.Run("waived horde changed_files edited after pass is stale", func(t *testing.T) {
		mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
		benchPy := filepath.Join(benchDir, "bench.py")
		afterPass := passAt.Add(10 * time.Minute)
		if err := os.Chtimes(benchPy, afterPass, afterPass); err != nil {
			t.Fatal(err)
		}
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{benchPy}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, "bench.py") || !strings.Contains(out, "changed at") {
			t.Errorf("waived .horde file edited after pass must be stale, got %d:\n%s", code, out)
		}
	})

	t.Run("waived outside-git changed_files edited after pass is stale", func(t *testing.T) {
		_, _, taskDir, _, checkCmd, ledger := setup(t)
		outsideFile := filepath.Join(t.TempDir(), "workflow.js")
		testkit.Write(t, outsideFile, "export const meta = {};\n")
		afterPass := passAt.Add(10 * time.Minute)
		if err := os.Chtimes(outsideFile, afterPass, afterPass); err != nil {
			t.Fatal(err)
		}
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{outsideFile}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", filepath.Dir(outsideFile)); code != 1 || !strings.Contains(out, "workflow.js") || !strings.Contains(out, "changed at") {
			t.Errorf("waived outside-git file edited after pass must be stale, got %d:\n%s", code, out)
		}
	})

	t.Run("empty changed_files does not waive tree rule", func(t *testing.T) {
		mainDir, _, taskDir, _, checkCmd, ledger := setup(t)
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, "another tree") || strings.Contains(out, "tree rule not waived:") {
			t.Errorf("empty changed_files must refuse without waiver line, got %d:\n%s", code, out)
		}
		outsideFresh := t.TempDir()
		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", outsideFresh); code != 1 || !strings.Contains(out, "not inside a git checkout") || strings.Contains(out, "tree rule not waived:") {
			t.Errorf("empty changed_files outside git must refuse without waiver line, got %d:\n%s", code, out)
		}
	})

	t.Run("dirty tracked file blocks waiver", func(t *testing.T) {
		mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
		testkit.Write(t, filepath.Join(mainDir, "a.txt"), "dirty\n")
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{filepath.Join(benchDir, "bench.py")}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, "another tree") || !strings.Contains(out, "tree rule not waived: checked tree has uncommitted change a.txt") {
			t.Errorf("dirty tracked file must block waiver with reason, got %d:\n%s", code, out)
		}
	})

	t.Run("committed tracked file since base blocks waiver", func(t *testing.T) {
		mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
		testkit.Write(t, filepath.Join(mainDir, "a.txt"), "committed\n")
		testkit.Git(t, mainDir, "commit", "-q", "-am", "after base")
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{filepath.Join(benchDir, "bench.py")}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, "another tree") || !strings.Contains(out, "tree rule not waived: checked tree has commit since Base touching a.txt") {
			t.Errorf("commit since base must block waiver with reason, got %d:\n%s", code, out)
		}
	})

	t.Run("mixed changed_files blocks waiver", func(t *testing.T) {
		mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{filepath.Join(benchDir, "bench.py"), "a.txt"}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, "another tree") || strings.Contains(out, "tree rule not waived:") {
			t.Errorf("in-tree changed_files entry must block waiver without waiver line, got %d:\n%s", code, out)
		}
	})

	t.Run("symlink under .horde pointing into tracked tree blocks waiver", func(t *testing.T) {
		mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
		link := filepath.Join(benchDir, "escape.txt")
		if err := os.Symlink(filepath.Join(mainDir, "a.txt"), link); err != nil {
			t.Fatal(err)
		}
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{link}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, "another tree") || strings.Contains(out, "tree rule not waived:") {
			t.Errorf("symlink under .horde pointing to tracked tree must block waiver without waiver line, got %d:\n%s", code, out)
		}
	})

	t.Run("non-existent outside-git entry blocks waiver with reason", func(t *testing.T) {
		mainDir, _, taskDir, _, checkCmd, ledger := setup(t)
		missing := filepath.Join(t.TempDir(), "never-written.js")
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{missing}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, "another tree") || !strings.Contains(out, "tree rule not waived:") || !strings.Contains(out, "does not exist") {
			t.Errorf("non-existent outside-git changed_files must refuse with reason, got %d:\n%s", code, out)
		}
	})

	t.Run("non-existent or dir-only horde entry blocks waiver for freshness", func(t *testing.T) {
		mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
		for _, entry := range []string{filepath.Join(benchDir, "missing.py"), benchDir} {
			r := goodReport()
			r["task_id"] = "BENCH-1"
			r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
			r["changed_files"] = []any{entry}
			writeReport(t, taskDir, r)

			want := "tree rule not waived: no changed_files entry resolved to a file for freshness"
			if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, want) {
				t.Errorf("%q: want %q, got %d:\n%s", entry, want, code, out)
			}
		}
	})

	t.Run("empty or unknown Base blocks waiver with reason", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			header string
			want   string
		}{
			{"empty base", "", "tree rule not waived: brief has no Base commit"},
			{"unknown base", "Ticket: none     Base: main @ deadbeefdeadbeef\n", "tree rule not waived: unknown Base commit deadbeefdeadbeef"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
				brief := tc.header + strings.Replace(testkit.SampleBrief, "- §go test ./...§ passes", "- §"+checkCmd+"§ passes", 1)
				testkit.Write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(brief, "§", "`"))

				r := goodReport()
				r["task_id"] = "BENCH-1"
				r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
				r["changed_files"] = []any{filepath.Join(benchDir, "bench.py")}
				writeReport(t, taskDir, r)

				if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, tc.want) {
					t.Errorf("want %q, got %d:\n%s", tc.want, code, out)
				}

				// If the check actually ran in mainDir, report check passes with no waiver refusal line.
				passInMain := ledgerFile(t, treeRowAt(t, passAt, true, mainDir, checkCmd))
				if code, out := horde(t, "report", "check", taskDir, "--ledger", passInMain, "--fresh", mainDir); code != 0 || strings.Contains(out, "tree rule not waived:") {
					t.Errorf("check in mainDir must pass without waiver refusal line, got %d:\n%s", code, out)
				}
			})
		}
	})

	t.Run("git error inside treeRuleWaived is reported", func(t *testing.T) {
		mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
		testkit.Write(t, filepath.Join(mainDir, ".git", "HEAD"), "ref: refs/heads/missing\n")

		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{filepath.Join(benchDir, "bench.py")}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, "tree rule not waived:") || !strings.Contains(out, "HEAD") {
			t.Errorf("git error inside waiver must be reported, got %d:\n%s", code, out)
		}
	})

	t.Run("non-ASCII untracked file blocks waiver with unquoted name", func(t *testing.T) {
		mainDir, _, taskDir, benchDir, checkCmd, ledger := setup(t)
		testkit.Write(t, filepath.Join(mainDir, "café.go"), "package main\n")
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{filepath.Join(benchDir, "bench.py")}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, "tree rule not waived: checked tree has untracked file café.go") {
			t.Errorf("non-ASCII untracked file must block waiver with unquoted name, got %d:\n%s", code, out)
		}
	})

	t.Run("symlink loop outside git fails evalPath instead of climbing to parent", func(t *testing.T) {
		mainDir, _, taskDir, _, checkCmd, ledger := setup(t)
		tmp := t.TempDir()
		loopA := filepath.Join(tmp, "loopA")
		loopB := filepath.Join(tmp, "loopB")
		if err := os.Symlink(loopB, loopA); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(loopA, loopB); err != nil {
			t.Fatal(err)
		}
		r := goodReport()
		r["task_id"] = "BENCH-1"
		r["done_when"].([]any)[0].(map[string]any)["check"] = checkCmd
		r["changed_files"] = []any{loopA}
		writeReport(t, taskDir, r)

		if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger, "--fresh", mainDir); code != 1 || !strings.Contains(out, "tree rule not waived: cannot resolve") {
			t.Errorf("symlink loop must fail evalPath with waiver reason, got %d:\n%s", code, out)
		}
	})
}

func TestLedger12EmptyRowTreeUsesCheckedTree(t *testing.T) {
	a, b := twoTrees(t)
	if err := os.MkdirAll(filepath.Join(a, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		check string
		cmd   string
		want  string // "" = pass
	}{
		{"bare cd checked tree", "go test ./...", "cd " + a + " && go test ./...", ""},
		{"subshell single-quoted checked tree", "go test ./...", "(cd '" + a + "' && go test ./...)", ""},
		{"go -C checked tree", "go test ./...", "go -C '" + a + "' test ./...", ""},
		{"make -C checked tree", "make build", "make -C '" + a + "' build", ""},
		{"bare cd other tree refused", "go test ./...", "cd " + b + " && go test ./...", "never ran"},
		{"bare cd /elsewhere refused", "go test ./...", "cd /elsewhere && go test ./...", "never ran"},
		{"bare cd relative sub refused without row tree", "go test ./...", "cd sub && go test ./...", "never ran"},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out := checkCmdIn(t, c.check, a, treeCommandLine(t, "", c.cmd))
			if c.want == "" {
				if code != 0 {
					t.Errorf("want pass for %q with empty row tree, got %d:\n%s", c.cmd, code, out)
				}
			} else if code != 1 || !strings.Contains(out, c.want) {
				t.Errorf("want %q for %q with empty row tree, got %d:\n%s", c.want, c.cmd, code, out)
			}
		})
	}
}

func TestLedger12NonASCIIFreshness(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	base := time.Now().Add(-time.Hour)
	passAt := base.Add(time.Minute)
	cafe := filepath.Join(mainDir, "café.go")
	testkit.Write(t, cafe, "package main\n")
	testkit.Git(t, mainDir, "add", "café.go")
	testkit.Git(t, mainDir, "commit", "-q", "-m", "add non-ascii file")
	if err := os.Chtimes(cafe, base, base); err != nil {
		t.Fatal(err)
	}

	writeReport(t, taskDir, goodReport())
	l := ledgerFile(t, treeRowAt(t, passAt, true, mainDir, "go test ./..."))

	if code, out := horde(t, "report", "check", taskDir, "--ledger", l, "--fresh", mainDir); code != 0 {
		t.Fatalf("clean non-ASCII tracked file must pass, got %d:\n%s", code, out)
	}

	testkit.Write(t, cafe, "package main\n// edited\n")
	afterPass := passAt.Add(10 * time.Minute)
	if err := os.Chtimes(cafe, afterPass, afterPass); err != nil {
		t.Fatal(err)
	}
	if code, out := horde(t, "report", "check", taskDir, "--ledger", l, "--fresh", mainDir); code != 1 || !strings.Contains(out, "café.go") {
		t.Errorf("edited non-ASCII tracked file must trigger staleness naming café.go, got %d:\n%s", code, out)
	}
}

func TestLedger12OtherTreeWrappers(t *testing.T) {
	a, b := twoTrees(t)
	c := filepath.Join(filepath.Dir(a), "wt-c")
	testkit.Git(t, a, "worktree", "add", "-q", c, "-b", "wt-c")
	for _, dir := range []string{filepath.Join(a, "sub"), filepath.Join(b, "sub")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkToB := filepath.Join(a, "link-to-b")
	if err := os.Symlink(b, linkToB); err != nil {
		t.Fatal(err)
	}
	linkToC := filepath.Join(a, "link-to-c")
	if err := os.Symlink(c, linkToC); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	t.Run("proving and non-proving forms from another worktree", func(t *testing.T) {
		cases := []struct {
			name  string
			check string
			cmd   string
			want  string // "" = pass
		}{
			// Proving forms from row tree b checking a
			{"reproduced subshell cd", "go test ./...", "(cd " + a + " && go test ./...)", ""},
			{"spaced subshell cd with redirect", "go vet ./...", "( cd " + a + "/ && go vet ./... ) 2>&1", ""},
			{"single-quoted subshell cd", "go test ./...", "(cd '" + a + "' && go test ./...)", ""},
			{"double-quoted subshell cd subdir", "go test ./...", `(cd "` + filepath.Join(a, "sub") + `" && go test ./...)`, ""},
			{"bare cd checked tree", "go test ./...", "cd " + a + " && go test ./...", ""},
			{"bare single-quoted cd checked tree", "go test ./...", "cd '" + a + "' && go test ./...", ""},
			{"true semicolon bare cd", "go test ./...", "true; cd " + a + " && go test ./...", ""},
			{"bare cd checked tree then rel cd sub", "go test ./...", "cd " + a + " && cd sub && go test ./...", ""},
			{"go -C checked tree", "go test ./...", "go -C " + a + " test ./...", ""},
			{"go -C single-quoted checked tree", "go test ./...", "go -C '" + a + "' test ./...", ""},
			{"make -C checked tree", "make build", "make -C " + a + " build", ""},
			{"make -C single-quoted checked tree subdir", "make build", "make -C '" + filepath.Join(a, "sub") + "' build", ""},

			// Relative dirs on other-tree rows must not prove
			{"relative subshell cd from other tree", "go test ./...", "(cd sub && go test ./...)", "another tree"},
			{"relative bare cd from other tree", "go test ./...", "cd sub && go test ./...", "another tree"},
			{"relative go -C from other tree", "go test ./...", "go -C sub test ./...", "another tree"},
			{"relative make -C from other tree", "make build", "make -C sub build", "another tree"},

			// Third tree c and row's own tree b must not prove
			{"third tree subshell cd", "go test ./...", "(cd " + c + " && go test ./...)", "never ran"},
			{"third tree bare cd", "go test ./...", "cd " + c + " && go test ./...", "never ran"},
			{"third tree go -C", "go test ./...", "go -C " + c + " test ./...", "never ran"},
			{"third tree make -C", "make build", "make -C " + c + " build", "never ran"},
			{"row own tree subshell cd", "go test ./...", "(cd " + b + " && go test ./...)", "another tree"},

			// Plain check from another tree
			{"plain check from other tree", "go test ./...", "go test ./...", b},

			// Existing rules on other-tree rows
			{"shell expansion subshell cd", "go test ./...", `(cd "$D" && go test ./...)`, "never ran"},
			{"shell expansion go -C", "go test ./...", `go -C "$D" test ./...`, "never ran"},
			{"tilde subshell cd", "go test ./...", "(cd '~/sub' && go test ./...)", "never ran"},
			{"semicolon before check in subshell", "go test ./...", "(cd " + a + "; go test ./...)", "never ran"},
			{"semicolon before check in bare cd", "go test ./...", "cd " + a + "; go test ./...", "never ran"},
			{"closed subshell before check", "go test ./...", "(cd " + a + " && echo ok) && go test ./...", "another tree"},
			{"pipe inside subshell cd", "go test ./...", "(cd " + a + " && go test ./... | tail -3)", "inside a pipe"},
			{"pipe after bare cd", "go test ./...", "cd " + a + " && go test ./... | tail -3", "inside a pipe"},
			{"later command hides exit code", "go test ./...", "(cd " + a + " && go test ./...); true", "hides its exit code"},
			{"or-chain does not recover bare cd", "go test ./...", "true || cd " + a + " && go test ./...", "never ran"},
			{"or-chain inside subshell cd", "go test ./...", "(cd " + a + " || true && go test ./...)", "never ran"},
			{"parent escape out of checked tree", "go test ./...", "(cd " + a + "/../wt && go test ./...)", "never ran"},
			{"symlink escape to other tree", "go test ./...", "(cd " + linkToB + " && go test ./...)", "another tree"},
			{"symlink escape to third tree", "go test ./...", "(cd " + linkToC + " && go test ./...)", "never ran"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				code, out := checkCmdIn(t, tc.check, a, treeRowAt(t, now, true, b, tc.cmd))
				if tc.want == "" {
					if code != 0 {
						t.Errorf("want pass for %q, got %d:\n%s", tc.cmd, code, out)
					}
				} else if code != 1 || !strings.Contains(out, tc.want) {
					t.Errorf("want %q for %q, got %d:\n%s", tc.want, tc.cmd, code, out)
				}
			})
		}
	})

	t.Run("failed-call cancel on other-tree wrapped call", func(t *testing.T) {
		rowOK, _ := json.Marshal(map[string]any{
			"ts": now.Format(time.RFC3339Nano), "agent": "", "ok": true, "id": "toolu_other",
			"tree": b, "cmd": "(cd " + a + " && go test ./...)",
		})
		rowFail, _ := json.Marshal(map[string]any{
			"ts": now.Format(time.RFC3339Nano), "agent": "", "ok": false, "exit": 1, "id": "toolu_other",
			"tree": b, "cmd": "(cd " + a + " && go test ./...)",
		})
		code, out := checkIn(t, a, string(rowOK)+"\n", string(rowFail)+"\n")
		if code != 1 || !strings.Contains(out, "ran only and failed") {
			t.Errorf("want ran only and failed, got %d:\n%s", code, out)
		}
	})

	t.Run("newest run decides across trees", func(t *testing.T) {
		t1 := now
		t2 := now.Add(time.Minute)

		code, out := checkIn(t, a,
			treeRowAt(t, t1, true, a, "go test ./..."),
			treeRowAt(t, t2, false, b, "(cd "+a+" && go test ./...)"),
		)
		if code != 1 || !strings.Contains(out, "last run failed") {
			t.Errorf("newer failure in checked tree from b must fail, got %d:\n%s", code, out)
		}

		code, out = checkIn(t, a,
			treeRowAt(t, t1, false, b, "(cd "+a+" && go test ./...)"),
			treeRowAt(t, t2, true, b, "(cd "+a+" && go test ./...)"),
		)
		if code != 0 {
			t.Errorf("newer pass in checked tree from b must pass, got %d:\n%s", code, out)
		}

		code, out = checkIn(t, a,
			treeRowAt(t, t1, true, a, "go test ./..."),
			treeRowAt(t, t2, false, b, "go test ./..."),
		)
		if code != 0 {
			t.Errorf("plain failure in b must not spoil pass in a, got %d:\n%s", code, out)
		}

		code, out = checkIn(t, a,
			treeRowAt(t, t1, true, a, "go test ./..."),
			treeRowAt(t, t2, false, b, "(cd "+c+" && go test ./...)"),
		)
		if code != 0 {
			t.Errorf("failure in third tree c from b must not spoil pass in a, got %d:\n%s", code, out)
		}
	})

	t.Run("non-zero expected exit wrapped from another tree", func(t *testing.T) {
		const cmd = "sh -c 'exit 1'"
		taskDir := expectedExitTask(t, "`"+cmd+"` exits 1", []string{cmd})
		row, _ := json.Marshal(map[string]any{
			"ts": now.Format(time.RFC3339Nano), "agent": "", "ok": false, "exit": 1,
			"tree": b, "cmd": "(cd " + a + " && " + cmd + ")",
		})
		code, out := horde(t, "report", "check", taskDir, "--ledger", ledgerFile(t, string(row)+"\n"), "--fresh", a)
		if code != 1 || !strings.Contains(out, "inside a chain") {
			t.Errorf("want inside a chain, got %d:\n%s", code, out)
		}
	})
}
