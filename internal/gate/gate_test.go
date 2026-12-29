package gate

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// minorRig sets up a minimal accepted task with fake claude and agent-deck binaries on PATH.
type minorRig struct {
	mainDir, worktree, taskDir, baseSHA, headSHA, fake, bin string
}

func newMinorRig(t *testing.T, review string) *minorRig {
	t.Helper()
	mainDir, wt := testkit.Repo(t)
	base := testkit.Git(t, wt, "rev-parse", "HEAD")
	testkit.Write(t, filepath.Join(wt, "b.txt"), "b\n")
	testkit.Git(t, wt, "add", "b.txt")
	testkit.Git(t, wt, "commit", "-q", "-m", "feat: b")
	head := testkit.Git(t, wt, "rev-parse", "HEAD")
	taskDir := filepath.Join(mainDir, ".horde", "tasks", "GM-1")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"),
		"## Checks\nTests: go test ./...\nLint: `go vet ./...`\nDocs: none\n## Review\nReviewer standard: smallest change\n")
	testkit.Write(t, filepath.Join(taskDir, "brief.md"),
		"# Task GM-1: test\nBase: main @ "+base+"\n\n## Run config\nMode: session\nMethodology: dev\n\n"+
			"## Stage owners\nImplement: executor\nPackage review: "+review+"\n\n## Done when\n- Behaviour: it works\n")
	writeMinorReport(t, taskDir, []string{"chose the narrow guard"})
	writeMinorStopCheck(t, taskDir, wt, head, 0)
	fake, bin := t.TempDir(), t.TempDir()
	r := &minorRig{mainDir: mainDir, worktree: wt, taskDir: taskDir, baseSHA: base, headSHA: head, fake: fake, bin: bin}
	return r
}

func writeMinorReport(t *testing.T, taskDir string, decisions []string) {
	t.Helper()
	testkit.Write(t, filepath.Join(taskDir, "report.json"), testkit.JsonLine(t, map[string]any{
		"task_id": "GM-1", "status": "success", "summary": "done",
		"decisions_made": decisions, "deviations": []any{}, "shared_file_requests": []any{},
		"residual_risk": []any{}, "lessons": []any{},
	}))
}

func writeMinorStopCheck(t *testing.T, taskDir, wt, head string, offset time.Duration) {
	t.Helper()
	testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), testkit.JsonLine(t, report.StopCheck{
		OK: true, CheckedAt: time.Now().Add(offset).UTC().Format(time.RFC3339Nano),
		ReportSHA256: report.FileSum(filepath.Join(taskDir, "report.json")),
		Tree:         wt, Head: head,
	}))
}

func (r *minorRig) markRiskDelivered(t *testing.T) {
	t.Helper()
	riskPath := filepath.Join(r.taskDir, riskName)
	testkit.Write(t, riskPath, RiskHeader+"a.go: check input\n")
	testkit.Write(t, filepath.Join(r.taskDir, "sends.jsonl"), testkit.JsonLine(t, executor.SendRow{
		At:     time.Now().Add(-10 * time.Second).UTC().Format(time.RFC3339),
		Kind:   "message",
		File:   riskPath,
		Head:   r.headSHA,
		Result: "landed",
	}))
}

func (r *minorRig) fakeDeckInterruptOnSend(t *testing.T) {
	t.Helper()
	r.fakeDeck(t, `"session send")
	touch "$FAKE/sending"
	i=0
	while [ ! -f "$FAKE/sent-sig" ] && [ $i -lt 100 ]; do sleep 0.05; i=$((i+1)); done
	echo "interrupted" >&2
	exit 1
	;;`)
}

// fakeDeck puts an agent-deck on PATH that knows the executor's live session; send is its case branches for a send.
func (r *minorRig) fakeDeck(t *testing.T, send string) {
	t.Helper()
	put := func(name string, row map[string]string) {
		b, err := json.Marshal([]map[string]string{row})
		if err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(r.fake, name), string(b))
	}
	put("all.json", map[string]string{"id": "sess-1", "title": "GM-1", "path": r.worktree, "profile": "personal"})
	put("profile.json", map[string]string{"id": "sess-1", "tool": "claude", "status": "waiting", "status_source": "live", "tmux_session": "tm-1", "model": "sonnet"})
	testkit.Executable(t, filepath.Join(r.bin, "agent-deck"), `#!/bin/sh
if [ "$1" = "-p" ]; then shift 2; fi
case "$1 $2" in
`+testkit.DeckProfileCase+`"list --json") if [ "$3" = "-all" ]; then cat "$FAKE/all.json"; else cat "$FAKE/profile.json"; fi ;;
"session output") echo ready ;;
`+send+`
*) exit 2 ;;
esac
`)
	t.Setenv("FAKE", r.fake)
	t.Setenv("PATH", r.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

// Issue #36: Ctrl-C during the risk-list send exits 130 (interrupted), not 2 ("not delivered").
func TestGateRiskSendInterrupted(t *testing.T) {
	r := newMinorRig(t, "lead (fresh reviewer)")
	r.fakeDeckInterruptOnSend(t)
	// risk-check.md already exists so riskPhase goes straight to executor.RunSend.
	testkit.Write(t, filepath.Join(r.taskDir, riskName), RiskHeader+"check edge case\n")

	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(r.fake, "sending")); err == nil {
				_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
				time.Sleep(50 * time.Millisecond)
				_ = os.WriteFile(filepath.Join(r.fake, "sent-sig"), nil, 0o600)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()

	var out, errOut bytes.Buffer
	code := RunGate([]string{r.taskDir}, strings.NewReader(""), &out, &errOut)
	<-done
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if code != 130 || lines[len(lines)-1] != "interrupted" {
		t.Fatalf("code=%d last=%q\nout:\n%s\nerr:\n%s", code, lines[len(lines)-1], out.String(), errOut.String())
	}
}

// Ctrl-C during a fix-round send also exits 130 (interrupted), not 2 ("not delivered").
func TestGateFixRoundSendInterrupted(t *testing.T) {
	r := newMinorRig(t, "lead (fresh reviewer)")
	r.fakeDeckInterruptOnSend(t)
	r.markRiskDelivered(t)
	revFile := testkit.ReviewFile(t, "- F1 | minor | b.txt:1 | fix it\nVerdict: fix first\nVerified: diff\n")
	if _, err := RecordReview(r.taskDir, "reviewer", revFile, r.headSHA, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(r.fake, "sending")); err == nil {
				_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
				time.Sleep(50 * time.Millisecond)
				_ = os.WriteFile(filepath.Join(r.fake, "sent-sig"), nil, 0o600)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()

	var out, errOut bytes.Buffer
	code := RunGate([]string{r.taskDir}, strings.NewReader(""), &out, &errOut)
	<-done
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if code != 130 || lines[len(lines)-1] != "interrupted" {
		t.Fatalf("code=%d last=%q\nout:\n%s\nerr:\n%s", code, lines[len(lines)-1], out.String(), errOut.String())
	}
}

// Issue #36: a closed stdout pipe must not kill horde by SIGPIPE while its agents keep running in their process groups.
func TestGateClosedPipeStopsAgents(t *testing.T) {
	bin := testkit.Binary(t)
	r := newMinorRig(t, testkit.PkgSpecS)
	r.markRiskDelivered(t)
	testkit.Executable(t, filepath.Join(r.bin, "claude"), `#!/bin/sh
p=$(cat)
case "$p" in
*"as the reviewer reviewer"*)
	(sleep 2; touch "$FAKE/late-reviewer") &
	touch "$FAKE/started-reviewer"
	exec sleep 30
	;;
*)
	i=0
	while [ ! -f "$FAKE/pipe-closed" ] && [ $i -lt 100 ]; do sleep 0.05; i=$((i+1)); done
	echo boom >&2
	exit 1
	;;
esac
`)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd := exec.Command(bin, "gate", r.taskDir)
	cmd.Stdout = pw
	cmd.Stderr = &stderr
	cmd.Env = append(os.Environ(),
		"FAKE="+r.fake,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"PATH="+r.bin+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		t.Fatal(err)
	}
	pw.Close()

	// Wait until reviewer's claude is running, then close stdout as `| head` does.
	waitForFile(t, filepath.Join(r.fake, "started-reviewer"), 5*time.Second)
	pr.Close()
	testkit.Write(t, filepath.Join(r.fake, "pipe-closed"), "")

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("horde gate did not exit after stdout pipe closed; stderr: %s", stderr.String())
	}
	var ee *exec.ExitError
	if !errors.As(waitErr, &ee) || ee.ExitCode() != 130 {
		t.Errorf("exit err=%v (code=%d), want exit 130 (not SIGPIPE); stderr: %s", waitErr, cmd.ProcessState.ExitCode(), stderr.String())
	}
	const wantNotice = "horde: gate: output pipe closed, stopping"
	if n := strings.Count(stderr.String(), wantNotice); n != 1 {
		t.Errorf("stderr has %d %q line(s), want 1; stderr: %q", n, wantNotice, stderr.String())
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(r.fake, "late-reviewer")); err == nil {
		t.Fatal("a child of the agent kept running after stdout pipe closed")
	}
}

// Catching SIGPIPE for stdout/stderr must not let a child's broken stdin pipe cancel the gate or kill sibling reviewers.
func TestGateChildBrokenStdinDoesNotCancel(t *testing.T) {
	r := newMinorRig(t, testkit.PkgSpecS)
	r.markRiskDelivered(t)
	// Exceed the OS pipe buffer (>128 KiB) so a fast-exiting child forces EPIPE/SIGPIPE on its stdin pipe.
	writeMinorReport(t, r.taskDir, []string{strings.Repeat("x", 160*1024)})
	writeMinorStopCheck(t, r.taskDir, r.worktree, r.headSHA, 0)

	claudeCfg := t.TempDir()
	testkit.Executable(t, filepath.Join(r.bin, "claude"), `#!/bin/sh
# Inspect only the first 256 bytes so silent-failure exits immediately without draining the large prompt on stdin.
head=$(dd bs=256 count=1 2>/dev/null)
case "$head" in
*"as the silent-failure reviewer"*)
	echo fast-fail >&2
	exit 1
	;;
*)
	cat >/dev/null
	sleep 0.3
	d="$CLAUDE_CONFIG_DIR/projects/$(pwd -P | tr -c 'A-Za-z0-9\n' -)"
	mkdir -p "$d"
	printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"git diff %s"}}]}}\n{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":false,"content":"diff --git a/b.txt b/b.txt"}]}}\n' "$RANGE" > "$d/rev-1.jsonl"
	printf '{"result":"","structured_output":{"files_read":[],"findings":[],"verdict":"ship","verified":"diff"},"subtype":"success","session_id":"rev-1"}\n'
	;;
esac
`)
	t.Setenv("RANGE", r.baseSHA+".."+r.headSHA)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeCfg)
	t.Setenv("PATH", r.bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	var out, errOut bytes.Buffer
	code := RunGate([]string{r.taskDir}, strings.NewReader(""), &out, &errOut)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if code != 2 || lines[len(lines)-1] != "gate: incomplete (review silent-failure)" {
		t.Fatalf("code=%d last=%q\nout:\n%s\nerr:\n%s", code, lines[len(lines)-1], out.String(), errOut.String())
	}
	rows, err := ReadReviewRows(r.taskDir)
	if err != nil || len(rows) != 1 || rows[0].Kind != "reviewer" {
		t.Fatalf("sibling review not recorded: rows=%+v err=%v", rows, err)
	}
}

func TestGatePrintedCommandsQuoteSpacedPath(t *testing.T) {
	split := func(s string) []string {
		out, err := exec.Command("sh", "-c", `printf '%s\0' `+s).Output()
		if err != nil {
			t.Fatalf("sh split %q failed: %v", s, err)
		}
		return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	}
	dir := filepath.Join(t.TempDir(), "my repo", ".horde", "tasks", "T1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "brief.md"), "# Task T1\n## Stage owners\nPlan critique: lead-done\nPackage review: lead (fresh reviewer)\n")
	cases := []struct {
		name, msg, prefix, suffix string
	}{
		{"review", ReviewGate(dir, "abc1234", true), "record it with horde review ", " <kind> <file>"},
		{"critique", CritiqueRefusal(dir), "record it with horde critique ", " <run>"},
		{"allowedText", (&gateRun{tree: dir}).allowedText(), "also as git -C ", " <command>"},
	}
	for _, tc := range cases {
		_, rest, ok := strings.Cut(tc.msg, tc.prefix)
		if !ok {
			t.Fatalf("%s: missing %q in %q", tc.name, tc.prefix, tc.msg)
		}
		arg, _, _ := strings.Cut(rest, tc.suffix)
		if got := split(arg); len(got) != 1 || got[0] != dir {
			t.Errorf("%s: %s%s split to %q, want [%q]", tc.name, tc.prefix, arg, got, dir)
		}
		if tc.name == "allowedText" {
			allow, _ := toolRules(dir)
			wantRule := "Bash(git -C " + arg + " diff:*)"
			found := false
			for _, r := range allow {
				if r == wantRule {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("allowedText rule %q missing from toolRules(dir): %q", wantRule, allow)
			}
			const from, head = "aaaaaaa1111111", "bbbbbbb2222222"
			if exact, wide := readsRange("git -C "+arg+" diff "+from+".."+head, []string{dir}, from, head); !exact || wide {
				t.Errorf("readsRange rejected allowedText command for %q: exact=%v wide=%v", dir, exact, wide)
			}
		}
	}
	for _, extra := range []string{"it's repo", "R&D;a|b<c>d`e$f"} {
		ed := filepath.Join(t.TempDir(), extra)
		em := (&gateRun{tree: ed}).allowedText()
		_, rest, ok := strings.Cut(em, "also as git -C ")
		if !ok {
			t.Fatalf("missing git -C in %q", em)
		}
		ea, _, _ := strings.Cut(rest, " <command>")
		const from, head = "aaaaaaa1111111", "bbbbbbb2222222"
		if exact, wide := readsRange("git -C "+ea+" diff "+from+".."+head, []string{ed}, from, head); !exact || wide {
			t.Errorf("readsRange rejected allowedText command for %q (%s): exact=%v wide=%v", ed, ea, exact, wide)
		}
	}
}
