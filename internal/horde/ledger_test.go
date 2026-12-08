package horde

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSplitSegments(t *testing.T) {
	cases := []struct {
		cmd  string
		want string // segments joined by " ## ", a trailing "|" marks a piped one
	}{
		{"go test ./...", "go test ./..."},
		{"  go   test\t./...  ", "go test ./..."},
		{"cd /x && go vet ./... ; go test ./...", "cd /x ## go vet ./... ## go test ./..."},
		{"a\nb", "a ## b"},
		{"FOO=1 BAR=2 go test ./...", "go test ./..."},
		{"go test ./... 2>&1", "go test ./..."},
		{"go test ./... > out.txt", "go test ./..."},
		{"go test ./... 2> err.txt >> out.txt", "go test ./..."},
		{`echo "a && go test ./..."`, `echo "a && go test ./..."`},
		{`echo 'x; y' && true`, `echo 'x; y' ## true`},
		{"go test ./... | tail -3", "go test ./... | tail -3|"},
		{"go test ./... || true", "go test ./... || true|"},
		{`echo "a|b"`, `echo "a|b"`},
		{"true && go test ./... | tail", "true ## go test ./... | tail|"},
		{"cat <<EOF\ngo test ./...\nEOF\nreal", "cat <<EOF ## real"},
		{"cat <<-'X' > f\n  a\n\tX\nb", "cat <<-'X' ## b"},
		{"go test \\\n  ./...", "go test ./..."},
		{"cat <<<x ; y", "cat <<<x ## y"},
		{"cat <<<x\ngo test ./...", "cat <<<x ## go test ./..."},
		{"echo $((1<<2))\ngo test ./...", "echo $((1<<2)) ## go test ./..."},
		{"echo $(( a << b ))\ngo test ./...", "echo $(( a << b )) ## go test ./..."},
		{"cat<<EOF\nx\nEOF\ngo test ./...", "cat<<EOF ## go test ./..."},
		{"cat << \"EOF\"\nx\nEOF\ngo test ./...", "cat << \"EOF\" ## go test ./..."},
	}
	for _, c := range cases {
		var parts []string
		for _, s := range splitSegments(c.cmd) {
			p := s.text
			if s.piped {
				p += "|"
			}
			parts = append(parts, p)
		}
		if got := strings.Join(parts, " ## "); got != c.want {
			t.Errorf("%q: got %q, want %q", c.cmd, got, c.want)
		}
	}
}

func ledgerLine(t *testing.T, ts time.Time, ok bool, cmd string) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"ts": ts.Format(time.RFC3339Nano), "agent": "", "ok": ok, "cmd": cmd})
	return string(b) + "\n"
}

func ledgerExitLine(t *testing.T, ts time.Time, exit int, cmd string, id ...string) string {
	t.Helper()
	m := map[string]any{"ts": ts.Format(time.RFC3339Nano), "agent": "", "ok": exit == 0, "exit": exit, "cmd": cmd}
	if len(id) > 0 {
		m["id"] = id[0]
	}
	b, _ := json.Marshal(m)
	return string(b) + "\n"
}

func ledgerFile(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "l.jsonl")
	write(t, p, strings.Join(lines, ""))
	return p
}

func reportWithCmdCheck(t *testing.T, taskDir string) {
	writeReport(t, taskDir, goodReport())
}

func ledgerOutcome(t *testing.T, lines ...string) (int, string) {
	_, taskDir := checkFixture(t)
	reportWithCmdCheck(t, taskDir)
	return horde(t, "report", "check", taskDir, "--ledger", ledgerFile(t, lines...))
}

// Rule 5.
func TestRanAndPassedRule(t *testing.T) {
	now := time.Now()
	ok := func(cmd string) string { return ledgerLine(t, now, true, cmd) }
	cases := []struct {
		name  string
		lines []string
		want  string // "" = passes
	}{
		{"plain", []string{ok("go test ./...")}, ""},
		{"after cd outside", []string{ok("cd /x && go test ./...")}, "never ran"},
		{"env and redirect", []string{ok("CGO_ENABLED=0 go test ./... 2>&1")}, ""},
		{"extra whitespace", []string{ok("go  test   ./...")}, ""},
		{"never ran", nil, `done_when[0] "go test ./...": never ran`},
		{"other command", []string{ok("go vet ./...")}, "never ran"},
		{"echo is not proof", []string{ok("echo go test ./...")}, "never ran"},
		{"quoted && is not a split", []string{ok(`echo "x && go test ./..."`)}, "never ran"},
		{"substring is not proof", []string{ok("go test ./... -v")}, "never ran"},
		{"only failed", []string{ledgerLine(t, now, false, "go test ./...")}, "ran only and failed"},
		{"failed then passed", []string{ledgerLine(t, now, false, "go test ./..."), ok("go test ./...")}, ""},
		{"pipe hides the exit code", []string{ok("go test ./... | tail -3")}, "inside a pipe"},
		{"or-list hides it too", []string{ok("go test ./... || true")}, "inside a pipe"},
		{"semicolon hides the exit code", []string{ok("go test ./...; true")}, "later command in the same call hides its exit code"},
		{"redirect then echo", []string{ok("go test ./... >out 2>&1; echo rc=$?")}, "hides its exit code"},
		{"script with exit 0", []string{ok("set +e\ngo test ./...\nexit 0")}, "hides its exit code"},
		{"heredoc body is not a command", []string{ok("cat <<EOF\ngo test ./...\nEOF")}, "never ran"},
		{"heredoc then the real command", []string{ok("cat <<'EOF' > f\ngo test ./...\nEOF\ngo test ./...")}, ""},
		{"here-string is not a heredoc", []string{ok("cat <<<x\ngo test ./...")}, ""},
		{"arithmetic shift is not a heredoc", []string{ok("echo $((1<<2))\ngo test ./...")}, ""},
		{"line continuation", []string{ok("go test \\\n ./...")}, ""},
		{"a failed entry never proves it", []string{ledgerLine(t, now, false, "x; go test ./...")}, "ran only and failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out := ledgerOutcome(t, c.lines...)
			switch {
			case c.want == "" && code != 0:
				t.Errorf("exit %d: %s", code, out)
			case c.want != "" && (code != 1 || !strings.Contains(out, c.want)):
				t.Errorf("want %q, got %d: %s", c.want, code, out)
			}
		})
	}
	a, _ := twoTrees(t)
	for _, c := range []struct{ name, cmd string }{
		{"after cd", "cd " + a + " && go test ./..."},
		{"last group may hold several && segments", "true; cd " + a + " && go test ./..."},
	} {
		t.Run(c.name, func(t *testing.T) {
			if code, out := checkIn(t, a, treeCommandLine(t, a, c.cmd)); code != 0 {
				t.Errorf("exit %d: %s", code, out)
			}
		})
	}
}

func expectedExitTask(t *testing.T, bullet string, checks []string) string {
	t.Helper()
	_, taskDir := checkFixture(t)
	brief := strings.Replace(sampleBrief, "- §go test ./...§ passes", "- "+bullet, 1)
	write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(brief, "§", "`"))
	r := goodReport()
	var items []any
	for _, check := range checks {
		items = append(items, map[string]any{"check": check, "kind": "command", "result": "pass", "evidence": ""})
	}
	r["done_when"] = append(items, r["done_when"].([]any)[1:]...)
	writeReport(t, taskDir, r)
	return taskDir
}

func TestExpectedNonZeroExit(t *testing.T) {
	const (
		cmd    = "sh -c 'exit 1'"
		bullet = "`" + cmd + "` exits 1"
	)
	now := time.Now()
	line := func(exit int) string { return ledgerExitLine(t, now, exit, cmd) }
	cases := []struct {
		name   string
		bullet string
		lines  []string
		code   int
		want   string
	}{
		{"declared exit one passes", bullet, []string{line(1)}, 0, ""},
		{"another declared code passes", "`" + cmd + "` exits 42", []string{line(42)}, 0, ""},
		{"a label does not hide the declaration", "Audit: `" + cmd + "` exits 1", []string{line(1)}, 0, ""},
		{"both events of one call pass", bullet, []string{
			ledgerExitLine(t, now, 1, cmd, "toolu_A"), ledgerExitLine(t, now, 1, cmd, "toolu_A")}, 0, ""},
		{"without a declaration exit one fails", "`" + cmd + "`", []string{line(1)}, 1, "ran only and failed"},
		{"exit zero is not expected one", bullet, []string{line(0)}, 1, "ran only and exited 0, expected 1"},
		{"another non-zero exit is not expected one", bullet, []string{line(2)}, 1, "ran only and exited 2, expected 1"},
		{"a missing exit code is not expected one", bullet, []string{ledgerLine(t, now, false, cmd)}, 1, "ran only without a recorded exit code, expected 1"},
		{"a successful legacy row exited zero", bullet, []string{ledgerLine(t, now, true, cmd)}, 1, "ran only and exited 0, expected 1"},
		{"a newer wrong exit cancels the pass", bullet, []string{
			ledgerExitLine(t, now.Add(-time.Minute), 1, cmd), line(0)}, 1, "its last run exited 0, expected 1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			taskDir := expectedExitTask(t, c.bullet, []string{cmd})
			code, out := horde(t, "report", "check", taskDir, "--ledger", ledgerFile(t, c.lines...))
			if code != c.code || c.want != "" && !strings.Contains(out, c.want) {
				t.Errorf("want exit %d and %q, got %d:\n%s", c.code, c.want, code, out)
			}
		})
	}
}

// A report written before lead-owned Smoke bullets were dropped may carry their row: its declared exit still holds.
func TestExtraLeadSmokeRowKeepsItsExpectedExit(t *testing.T) {
	const cmd = "sh -c 'exit 1'"
	taskDir := expectedExitTask(t, "`go test ./...` passes\n- Smoke: `"+cmd+"` exits 1", []string{"go test ./...", cmd})
	now := time.Now()
	ledger := ledgerFile(t, ledgerExitLine(t, now, 0, "go test ./..."), ledgerExitLine(t, now, 1, cmd))
	if code, out := horde(t, "report", "check", taskDir, "--ledger", ledger); code != 0 {
		t.Errorf("got %d:\n%s", code, out)
	}
}

func TestExpectedNonZeroExitNeedsWholeLine(t *testing.T) {
	const (
		cmd    = "sh -c 'exit 1'"
		bullet = "`" + cmd + "` exits 1"
		want   = "ran only inside a chain, which hides which command set the exit code; run it as its own command"
	)
	for _, c := range []struct{ name, command string }{
		{"check after and", "make build && " + cmd},
		{"check before and", cmd + " && make test"},
		{"check after or", "make build || " + cmd},
		{"check before or", cmd + " || make test"},
		{"check in an earlier group", cmd + "; true"},
	} {
		t.Run(c.name, func(t *testing.T) {
			taskDir := expectedExitTask(t, bullet, []string{cmd})
			line := ledgerExitLine(t, time.Now(), 1, c.command)
			code, out := horde(t, "report", "check", taskDir, "--ledger", ledgerFile(t, line))
			if code != 1 || !strings.Contains(out, want) {
				t.Errorf("want exit 1 and %q, got %d:\n%s", want, code, out)
			}
		})
	}
}

func TestExpectedNonZeroExitPipeKeepsPipeProblem(t *testing.T) {
	const cmd = "sh -c 'exit 1'"
	taskDir := expectedExitTask(t, "`"+cmd+"` exits 1", []string{cmd})
	line := ledgerExitLine(t, time.Now(), 1, cmd+" | cat")
	code, out := horde(t, "report", "check", taskDir, "--ledger", ledgerFile(t, line))
	want := "ran only inside a pipe, which hides the exit code"
	if code != 1 || !strings.Contains(out, want) {
		t.Errorf("want exit 1 and %q, got %d:\n%s", want, code, out)
	}
}

func TestExpectedNonZeroExitWholeLineWinsOverChainHistory(t *testing.T) {
	const cmd = "sh -c 'exit 1'"
	now := time.Now()
	whole := ledgerExitLine(t, now, 1, cmd)
	chain := ledgerExitLine(t, now, 1, "make build && "+cmd)
	for _, c := range []struct {
		name  string
		lines []string
	}{
		{"whole line before chain", []string{whole, chain}},
		{"whole line after chain", []string{chain, whole}},
	} {
		t.Run(c.name, func(t *testing.T) {
			taskDir := expectedExitTask(t, "`"+cmd+"` exits 1", []string{cmd})
			code, out := horde(t, "report", "check", taskDir, "--ledger", ledgerFile(t, c.lines...))
			if code != 0 {
				t.Errorf("exit %d:\n%s", code, out)
			}
		})
	}
}

func TestBriefRejectsConflictingExpectedExits(t *testing.T) {
	const cmd = "sh -c 'exit 1'"
	taskDir := expectedExitTask(t, "`"+cmd+"` exits 1\n- `"+cmd+"` exits 2", []string{cmd})
	code, out := checkNoLedger(t, taskDir)
	want := `brief.md: command "` + cmd + `" has conflicting expected exit codes 1 and 2`
	if code != 1 || !strings.Contains(out, want) {
		t.Errorf("want exit 1 and %q, got %d:\n%s", want, code, out)
	}
}

func TestExpectedExitNeedsExactlyOneSimpleCommand(t *testing.T) {
	const cmd = "sh -c 'exit 1'"
	for _, c := range []struct {
		name   string
		bullet string
		checks []string
	}{
		{"several spans", "`" + cmd + "` and `true` exits 1", []string{cmd, "true"}},
		{"and segments", "`" + cmd + " && true` exits 1", []string{cmd, "true"}},
		{"a later span", "`" + cmd + "` exits 1 and `true`", []string{cmd}},
		{"an alternative span", "`" + cmd + "` or `true` exits 1", []string{cmd}},
	} {
		t.Run(c.name, func(t *testing.T) {
			taskDir := expectedExitTask(t, c.bullet, c.checks)
			lines := []string{ledgerExitLine(t, time.Now(), 1, cmd)}
			if len(c.checks) > 1 {
				lines = append(lines, ledgerLine(t, time.Now(), true, "true"))
			}
			code, out := horde(t, "report", "check", taskDir, "--ledger", ledgerFile(t, lines...))
			want := `done_when[0] "` + cmd + `": ran only and failed`
			if code != 1 || !strings.Contains(out, want) {
				t.Errorf("the bullet keeps expected exit 0; want %q, got %d:\n%s", want, code, out)
			}
		})
	}
}

func TestPipeProblemTellsWhatToDo(t *testing.T) {
	_, out := ledgerOutcome(t, ledgerLine(t, time.Now(), true, "go test ./... | tail"))
	if !strings.Contains(out, "as its own command without a pipe") {
		t.Error(out)
	}
}

func TestOnlyPassedCommandChecksNeedTheLedger(t *testing.T) {
	_, taskDir := checkFixture(t)
	r := goodReport()
	r["status"] = "partial_success"
	r["done_when"] = []any{
		map[string]any{"check": "go test ./...", "kind": "command", "result": "skipped", "evidence": ""},
		map[string]any{"check": "x", "kind": "behaviour", "result": "pass", "evidence": "e"}}
	writeReport(t, taskDir, r)
	if code, out := horde(t, "report", "check", taskDir, "--ledger", ledgerFile(t)); code != 0 {
		t.Errorf("exit %d: %s", code, out)
	}
	if code, out := horde(t, "report", "check", taskDir); code != 0 { // and no ledger exists at all
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestNoLedgerIsOneProblemNotACrash(t *testing.T) {
	_, taskDir := checkFixture(t)
	writeReport(t, taskDir, goodReport())
	for _, args := range [][]string{
		{"report", "check", taskDir},
		{"report", "check", taskDir, "--session", "nosuch"},
		{"report", "check", taskDir, "--ledger", "/nonexistent/l.jsonl"},
	} {
		code, out := horde(t, args...)
		if code != 1 || len(strings.Split(strings.TrimSpace(out), "\n")) != 1 || !strings.Contains(out, "ledger") {
			t.Errorf("%v: %d %q", args, code, out)
		}
	}
}

func TestSessionLedgerIsReadFromMainCheckout(t *testing.T) {
	mainDir, taskDir := checkFixture(t)
	writeReport(t, taskDir, goodReport())
	dir := filepath.Join(mainDir, ".horde", "ledger")
	os.MkdirAll(dir, 0o755)
	write(t, filepath.Join(dir, "S1.jsonl"), ledgerLine(t, time.Now(), true, "go test ./..."))
	if code, out := horde(t, "report", "check", taskDir, "--session", "S1"); code != 0 {
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestSeveralLedgersAreMerged(t *testing.T) {
	_, taskDir := checkFixture(t)
	writeReport(t, taskDir, goodReport())
	a := ledgerFile(t, ledgerLine(t, time.Now(), true, "other"))
	b := ledgerFile(t, ledgerLine(t, time.Now(), true, "go test ./..."))
	if code, out := horde(t, "report", "check", taskDir, "--ledger", a, "--ledger", b); code != 0 {
		t.Errorf("exit %d: %s", code, out)
	}
}

// Rule 6: the reference time is the newest of the tracked files that differ from HEAD and the files in changed_files.
func TestFreshnessRule(t *testing.T) {
	mainDir, taskDir := checkFixture(t)
	r := goodReport()
	writeReport(t, taskDir, r)
	base := time.Now().Add(-time.Hour)
	edit := func(rel, content string, at time.Time) {
		p := filepath.Join(mainDir, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		write(t, p, content)
		os.Chtimes(p, at, at)
	}
	run := func(passAt time.Time, fresh string) (int, string) {
		l := ledgerFile(t, ledgerLine(t, passAt, true, "go test ./..."))
		return horde(t, "report", "check", taskDir, "--ledger", l, "--fresh", fresh)
	}
	if code, out := run(base, mainDir); code != 0 {
		t.Errorf("clean tree: %d %s", code, out)
	}
	edit("a.txt", "changed\n", base.Add(10*time.Minute))
	if code, out := run(base.Add(time.Minute), mainDir); code != 1 || !strings.Contains(out, "a.txt") || !strings.Contains(out, "go test ./...") {
		t.Errorf("tracked file differs from HEAD, changed after the pass: %d %s", code, out)
	}
	if code, out := run(base.Add(20*time.Minute), mainDir); code != 0 {
		t.Errorf("passed after the change: %d %s", code, out)
	}
	os.MkdirAll(filepath.Join(mainDir, "sub"), 0o755)
	if code, out := run(base.Add(time.Minute), filepath.Join(mainDir, "sub")); code != 1 || !strings.Contains(out, "a.txt") {
		t.Errorf("--fresh in a subdirectory must look at the whole tree: %d %s", code, out)
	}
	edit("a.txt", "a\n", base) // back to HEAD: no longer a change
	edit("server.log", "x", base.Add(30*time.Minute))
	if code, out := run(base.Add(time.Minute), mainDir); code != 0 {
		t.Errorf("an unlisted untracked file must be ignored: %d %s", code, out)
	}
	r["changed_files"] = []any{"server.log (log)"}
	writeReport(t, taskDir, r)
	if code, out := run(base.Add(time.Minute), mainDir); code != 1 || !strings.Contains(out, "server.log") {
		t.Errorf("a file named in changed_files counts: %d %s", code, out)
	}
	r["changed_files"] = []any{filepath.Join(mainDir, "server.log"), "missing.go"}
	writeReport(t, taskDir, r)
	if code, out := run(base.Add(time.Minute), mainDir); code != 1 || !strings.Contains(out, "server.log") {
		t.Errorf("absolute paths work and missing files are ignored: %d %s", code, out)
	}
}

func TestFreshnessUsesNewestPassingEntryNotTheLastInTheFile(t *testing.T) {
	mainDir, taskDir := checkFixture(t)
	writeReport(t, taskDir, goodReport())
	base := time.Now().Add(-time.Hour)
	write(t, filepath.Join(mainDir, "a.txt"), "changed\n")
	os.Chtimes(filepath.Join(mainDir, "a.txt"), base, base)
	l := ledgerFile(t,
		ledgerLine(t, base.Add(time.Minute), true, "go test ./..."),
		ledgerLine(t, base.Add(-time.Minute), true, "go test ./..."),
		ledgerLine(t, base.Add(-2*time.Minute), false, "go test ./..."))
	if code, out := horde(t, "report", "check", taskDir, "--ledger", l, "--fresh", mainDir); code != 0 {
		t.Errorf("%d %s", code, out)
	}
}

// Both sides of the comparison go through the same normalisation.
func TestChecksWithEnvRedirectsAndQuotesMatchThemselves(t *testing.T) {
	mainDir, taskDir := checkFixture(t)
	brief := strings.ReplaceAll(sampleBrief, "- §go test ./...§ passes", "- §CGO_ENABLED=0 go build ./... 2>&1§ passes\n- §go test -run 'A  B'§ passes")
	write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(brief, "§", "`"))
	r := goodReport()
	item := func(c string) any {
		return map[string]any{"check": c, "kind": "command", "result": "pass", "evidence": ""}
	}
	r["done_when"] = []any{item("CGO_ENABLED=0 go build ./... 2>&1"), item("go test -run 'A  B'")}
	writeReport(t, taskDir, r)
	l := ledgerFile(t,
		ledgerLine(t, time.Now(), true, "CGO_ENABLED=0 go build ./... 2>&1"),
		treeCommandLine(t, mainDir, "cd "+mainDir+" && go test -run 'A  B'"))
	if code, out := horde(t, "report", "check", taskDir, "--ledger", l, "--fresh", mainDir); code != 0 {
		t.Errorf("%d %s", code, out)
	}
}

// post-tool hook ------------------------------------------------------------

func hookRun(t *testing.T, name, input string) (int, string) {
	t.Helper()
	old := stdin
	stdin = strings.NewReader(input)
	defer func() { stdin = old }()
	return horde(t, "hook", name)
}

func event(m map[string]any) string {
	b, _ := json.Marshal(m)
	return string(b)
}

func readLedger(t *testing.T, path string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(read(t, path)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("bad ledger line %q: %v", l, err)
		}
		out = append(out, m)
	}
	return out
}

func bashEvent(mainDir, name string, extra map[string]any) string {
	m := map[string]any{"session_id": "S1", "cwd": mainDir, "hook_event_name": name, "tool_name": "Bash",
		"tool_input": map[string]any{"command": "go test ./..."}}
	for k, v := range extra {
		m[k] = v
	}
	return event(m)
}

func TestPostToolLineShapes(t *testing.T) {
	mainDir, _ := checkFixture(t)
	path := filepath.Join(mainDir, ".horde", "ledger", "S1.jsonl")
	cases := []struct {
		name  string
		extra map[string]any
		hook  string
		ok    bool
		exit  any
	}{
		{"success", map[string]any{"tool_response": map[string]any{"stdout": "ok", "stderr": "", "interrupted": false}}, "PostToolUse", true, nil},
		{"exit code string", map[string]any{"tool_response": "Exit code 2\nboom"}, "PostToolUse", false, float64(2)},
		{"string without exit line", map[string]any{"tool_response": "fine"}, "PostToolUse", false, nil},
		{"failure event", map[string]any{"error": "Exit code 1\nboom"}, "PostToolUseFailure", false, float64(1)},
		{"failure without exit line", map[string]any{"error": "interrupted"}, "PostToolUseFailure", false, nil},
	}
	for i, c := range cases {
		os.Remove(path)
		code, out := hookRun(t, "post-tool", bashEvent(mainDir, c.hook, c.extra))
		if code != 0 || out != "" {
			t.Fatalf("%s: exit %d output %q", c.name, code, out)
		}
		l := readLedger(t, path)
		if len(l) != 1 || l[0]["ok"] != c.ok || l[0]["exit"] != c.exit || l[0]["cmd"] != "go test ./..." || l[0]["agent"] != "" {
			t.Errorf("case %d %s: %v", i, c.name, l)
		}
		if _, err := time.Parse(time.RFC3339Nano, l[0]["ts"].(string)); err != nil {
			t.Errorf("%s: ts: %v", c.name, err)
		}
	}
}

func TestPostToolRecordsAgentAndAppends(t *testing.T) {
	mainDir, _ := checkFixture(t)
	hookRun(t, "post-tool", bashEvent(mainDir, "PostToolUse", nil))
	hookRun(t, "post-tool", bashEvent(mainDir, "PostToolUse", map[string]any{"agent_id": "A9", "agent_type": "x"}))
	l := readLedger(t, filepath.Join(mainDir, ".horde", "ledger", "S1.jsonl"))
	if len(l) != 2 || l[0]["agent"] != "" || l[1]["agent"] != "A9" {
		t.Errorf("%v", l)
	}
}

func TestPostToolIgnoresOtherToolsAndSanitisesSessionId(t *testing.T) {
	mainDir, _ := checkFixture(t)
	hookRun(t, "post-tool", bashEvent(mainDir, "PostToolUse", map[string]any{"tool_name": "Edit"}))
	hookRun(t, "post-tool", bashEvent(mainDir, "PostToolUse", map[string]any{"session_id": "../../x y"}))
	entries, _ := os.ReadDir(filepath.Join(mainDir, ".horde", "ledger"))
	if len(entries) != 1 || entries[0].Name() != "______x_y.jsonl" {
		t.Errorf("%v", entries)
	}
}

func TestPostToolTruncatesCommand(t *testing.T) {
	mainDir, _ := checkFixture(t)
	hookRun(t, "post-tool", bashEvent(mainDir, "PostToolUse", map[string]any{"tool_input": map[string]any{"command": strings.Repeat("x", 9000)}}))
	l := readLedger(t, filepath.Join(mainDir, ".horde", "ledger", "S1.jsonl"))
	if n := len(l[0]["cmd"].(string)); n != 4000 {
		t.Errorf("cmd is %d bytes", n)
	}
}

func TestConcurrentAppendsDoNotInterleave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.jsonl")
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			appendLedger(path, entry{TS: time.Now(), OK: true, Cmd: strings.Repeat(fmt.Sprint(i%10), 3900)})
		}()
	}
	wg.Wait()
	if l := readLedger(t, path); len(l) != 40 {
		t.Errorf("%d lines", len(l))
	}
}

// never fails, never prints.
func TestHooksNeverFailAndNeverPrint(t *testing.T) {
	mainDir, _ := checkFixture(t)
	bare := t.TempDir()
	for _, name := range []string{"post-tool", "stop"} {
		for label, in := range map[string]string{
			"empty": "", "garbage": "{{{", "array": "[1]", "no cwd": `{"session_id":"s"}`,
			"no repository": event(map[string]any{"session_id": "s", "cwd": bare, "tool_name": "Bash", "hook_event_name": "Stop"}),
			"missing cwd":   event(map[string]any{"session_id": "s", "cwd": "/nonexistent/x", "tool_name": "Bash"}),
			"wrong types":   `{"session_id":5,"cwd":[],"tool_input":"x","tool_response":3,"last_assistant_message":{}}`,
			"unwritable": event(map[string]any{"session_id": "s", "cwd": mainDir, "tool_name": "Bash", "hook_event_name": "PostToolUse",
				"tool_input": map[string]any{"command": "x"}, "last_assistant_message": "report.json"}),
		} {
			if code, out := hookRun(t, name, in); code != 0 || out != "" {
				t.Errorf("%s/%s: exit %d output %q", name, label, code, out)
			}
		}
	}
}

type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("boom") }

func TestHooksRecoverFromPanics(t *testing.T) {
	old := stdin
	stdin = panicReader{}
	defer func() { stdin = old }()
	for _, name := range []string{"post-tool", "stop"} {
		if code, out := horde(t, "hook", name); code != 0 || out != "" {
			t.Errorf("%s: %d %q", name, code, out)
		}
	}
}

func TestHordeWorkerDisablesHooks(t *testing.T) {
	mainDir, _ := checkFixture(t)
	t.Setenv("HORDE_WORKER", "1")
	hookRun(t, "post-tool", bashEvent(mainDir, "PostToolUse", nil))
	if _, err := os.Stat(filepath.Join(mainDir, ".horde", "ledger")); err == nil {
		t.Error("HORDE_WORKER must make the hook do nothing")
	}
}

func TestNoHordeDirectoryMeansSilence(t *testing.T) {
	mainDir, _ := repo(t)
	if code, out := hookRun(t, "post-tool", bashEvent(mainDir, "PostToolUse", nil)); code != 0 || out != "" {
		t.Errorf("%d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(mainDir, ".horde")); err == nil {
		t.Error("the hook must not create .horde/")
	}
}

// The post-tool hook starts no subprocess: with an empty PATH any git call would fail.
func TestPostToolStartsNoSubprocess(t *testing.T) {
	mainDir, wt := repo(t)
	os.MkdirAll(filepath.Join(mainDir, ".horde"), 0o755)
	// a worktree whose .git file holds a relative path, as `git worktree add --relative-paths` writes
	rel, err := filepath.Rel(wt, filepath.Join(mainDir, ".git", "worktrees", "wt"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(wt, ".git"), "gitdir: "+rel+"\n")
	if !strings.HasPrefix(rel, "..") {
		t.Fatalf("gitdir not relative: %s", rel)
	}
	sub := filepath.Join(wt, "sub", "dir")
	os.MkdirAll(sub, 0o755)
	t.Setenv("PATH", "")
	for _, cwd := range []string{mainDir, filepath.Join(mainDir, "x"), wt, sub} {
		os.MkdirAll(cwd, 0o755)
		os.Remove(filepath.Join(mainDir, ".horde", "ledger", "S1.jsonl"))
		code, out := hookRun(t, "post-tool", bashEvent(cwd, "PostToolUse", nil))
		if code != 0 || out != "" {
			t.Fatalf("%s: %d %q", cwd, code, out)
		}
		if l := readLedger(t, filepath.Join(mainDir, ".horde", "ledger", "S1.jsonl")); len(l) != 1 {
			t.Errorf("%s: %v", cwd, l)
		}
	}
}

func TestSubmoduleCheckoutIsItsOwnMain(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "sub", ".horde"), 0o755)
	os.MkdirAll(filepath.Join(root, "modules", "sub"), 0o755)
	write(t, filepath.Join(root, "sub", ".git"), "gitdir: ../modules/sub\n")
	hookRun(t, "post-tool", bashEvent(filepath.Join(root, "sub"), "PostToolUse", nil))
	if _, err := os.Stat(filepath.Join(root, "sub", ".horde", "ledger", "S1.jsonl")); err != nil {
		t.Error(err)
	}
}

// Point 5: files committed since the brief's Base sha are part of the freshness set.
func TestFreshnessCoversCommitsSinceTheBriefBase(t *testing.T) {
	mainDir, taskDir := checkFixture(t)
	base := git(t, mainDir, "rev-parse", "HEAD")
	write(t, filepath.Join(mainDir, "a.txt"), "committed\n")
	git(t, mainDir, "commit", "-q", "-am", "work")
	at := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(mainDir, "a.txt"), at, at)
	writeReport(t, taskDir, goodReport())
	withBase := func(sha string) {
		write(t, filepath.Join(taskDir, "brief.md"), "Ticket: none     Base: main @ "+sha+"\n"+strings.ReplaceAll(sampleBrief, "§", "`"))
	}
	run := func() (int, string) {
		l := ledgerFile(t, ledgerLine(t, at.Add(-time.Minute), true, "go test ./..."))
		return horde(t, "report", "check", taskDir, "--ledger", l, "--fresh", mainDir)
	}
	withBase(base)
	if code, out := run(); code != 1 || !strings.Contains(out, "a.txt") {
		t.Errorf("committed file after the check: %d %s", code, out)
	}
	for _, sha := range []string{"deadbeefdeadbeef", "<short sha>", ""} {
		withBase(sha)
		if code, out := run(); code != 0 {
			t.Errorf("base %q must add nothing and be no problem: %d %s", sha, code, out)
		}
	}
}
