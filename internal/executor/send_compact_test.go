package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

const (
	compactCall = "-p personal session command sess-1 /compact keep the brief path"
	sendCall    = "session send --queue"
)

func usageLine(tokens int) string {
	return fmt.Sprintf(`{"type":"assistant","isSidechain":false,"message":{"model":"claude-opus-5-6","usage":{"input_tokens":1,"cache_creation_input_tokens":999,"cache_read_input_tokens":%d}}}`, tokens-1000) + "\n"
}

func boundaryLine(meta string) string {
	return `{"type":"system","subtype":"compact_boundary","isSidechain":false,"content":"Conversation compacted","compactMetadata":` + meta + "}\n"
}

// compactRig is a menuRig whose session has a transcript; the fake /compact runs on-compact when there is one, then
// answers compact.json with the exit code in compact.exit. By default it succeeds and writes its boundary row.
type compactRig struct {
	*menuRig
	transcript string
}

func newCompactRig(t *testing.T, tool, model, transcript string) *compactRig {
	t.Helper()
	r := &compactRig{menuRig: newMenuRigFor(t, tool, model, "", "")}
	r.transcript = filepath.Join(r.fake, "transcript.jsonl")
	testkit.Write(t, r.transcript, transcript)
	bin := filepath.Join(filepath.Dir(r.fake), "bin", "agent-deck")
	text := testkit.Read(t, bin)
	const model1 = `"session command") `
	if strings.Count(text, model1) != 1 {
		t.Fatal("fixture: no session command case to extend")
	}
	testkit.Executable(t, bin, strings.Replace(text, model1, `"session command") case "$4" in /compact*) [ ! -x "$FAKE/on-compact" ] || "$FAKE/on-compact"; cat "$FAKE/compact.json"; exit "$(cat "$FAKE/compact.exit")" ;; esac; `, 1))
	profile := filepath.Join(r.fake, "profile.json")
	var rows []map[string]string
	if err := json.Unmarshal([]byte(testkit.Read(t, profile)), &rows); err != nil {
		t.Fatal(err)
	}
	rows[0]["transcript_path"] = r.transcript
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, profile, string(b))
	r.verdict(0, `{"ok":true,"kind":"compact","after":"compacted"}`)
	r.onCompact("")
	return r
}

func (r *compactRig) verdict(exit int, reply string) {
	testkit.Write(r.t, filepath.Join(r.fake, "compact.json"), reply)
	testkit.Write(r.t, filepath.Join(r.fake, "compact.exit"), fmt.Sprint(exit))
}

// onCompact makes the fake /compact write a boundary row, then run extra.
func (r *compactRig) onCompact(extra string) {
	testkit.Write(r.t, filepath.Join(r.fake, "boundary"), boundaryLine(`{"trigger":"manual","preTokens":250000,"postTokens":23000}`))
	testkit.Executable(r.t, filepath.Join(r.fake, "on-compact"), "#!/bin/sh\nset -e\ncat \"$FAKE/boundary\" >> \"$FAKE/transcript.jsonl\"\n"+extra+"\n")
}

func (r *compactRig) round(n int, body string) string {
	r.t.Helper()
	p := filepath.Join(r.taskDir, fmt.Sprintf("fix-round-%d.md", n))
	testkit.Write(r.t, p, body)
	return p
}

func (r *compactRig) run(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := RunSend(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func (r *compactRig) log() string {
	b, _ := os.ReadFile(filepath.Join(r.fake, "deck.log"))
	return string(b)
}

func (r *compactRig) rows() []map[string]any {
	r.t.Helper()
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(testkit.Read(r.t, filepath.Join(r.taskDir, "sends.jsonl"))), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			r.t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestSendCompactsALargeContextFirst(t *testing.T) {
	r := newCompactRig(t, "claude", "opus", usageLine(250000))
	file := r.round(1, "- [review] F1 | minor | a.go | x\n")
	code, out, errOut := r.run(r.taskDir, "fix-round-1.md")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	log := r.log()
	iCompact, iSend := strings.Index(log, compactCall), strings.Index(log, sendCall)
	if iCompact < 0 || iSend < iCompact || !strings.Contains(log, "file listings --json --wait-idle 2m --timeout 5m\n") {
		t.Fatalf("want /compact, then the send:\n%s", log)
	}
	if !strings.Contains(out, "\nsend: session sess-1 compacted (context 250000 -> 23000 tokens)\n") {
		t.Errorf("stdout %q", out)
	}
	rows := r.rows()
	if len(rows) != 2 || rows[0]["kind"] != "compact" || rows[0]["result"] != "compacted" || rows[0]["context_tokens"] != 250000.0 ||
		rows[0]["file"] != file || rows[0]["head"] == "" || rows[0]["head"] != rows[1]["head"] || rows[1]["kind"] != "message" || rows[1]["result"] != "landed" {
		t.Errorf("rows %v", rows)
	}
	if _, ok := rows[1]["context_tokens"]; ok {
		t.Errorf("the message row names a context: %v", rows[1])
	}
}

// Without the boundary row of this attempt the line names no size after it, an older row's least of all.
func TestSendCompactedWithoutItsBoundaryRow(t *testing.T) {
	r := newCompactRig(t, "claude", "opus", boundaryLine(`{"postTokens":11111}`)+usageLine(250000))
	if err := os.Remove(filepath.Join(r.fake, "on-compact")); err != nil {
		t.Fatal(err)
	}
	r.round(1, "- [review] x\n")
	code, out, errOut := r.run(r.taskDir, "fix-round-1.md")
	if code != 0 || !strings.Contains(out, "\nsend: session sess-1 compacted (context 250000 tokens before)\n") {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
}

func TestSendDoesNotCompact(t *testing.T) {
	big := usageLine(250000)
	auto := boundaryLine(`{"trigger":"auto","preTokens":250000,"postTokens":23000}`)
	side := func(line string) string { return strings.Replace(line, `"isSidechain":false`, `"isSidechain":true`, 1) }
	for name, c := range map[string]struct {
		tool, transcript, file string
		pause                  bool
	}{
		"at the limit":                    {"claude", usageLine(200000), "fix-round-1.md", false},
		"only a subagent is over":         {"claude", usageLine(100000) + side(big), "fix-round-1.md", false},
		"another tool":                    {"codex", big, "fix-round-1.md", false},
		"no fix round":                    {"claude", big, "risk-check.md", false},
		"a pause":                         {"claude", big, "", true},
		"no usage":                        {"claude", "{}\n", "fix-round-1.md", false},
		"compacted while idle":            {"claude", big + auto, "fix-round-1.md", false},
		"compacted while idle, size gone": {"claude", big + boundaryLine(`{"trigger":"auto"}`), "fix-round-1.md", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCompactRig(t, c.tool, "opus", c.transcript)
			args := []string{r.taskDir, c.file}
			if c.pause {
				args = []string{"--pause", r.taskDir}
			} else {
				testkit.Write(t, filepath.Join(r.taskDir, c.file), "- [review] x\n")
			}
			code, out, errOut := r.run(args...)
			if code != 0 || strings.Contains(out+errOut, "compacted (") {
				t.Fatalf("exit %d: %s%s", code, out, errOut)
			}
			if log := r.log(); strings.Contains(log, "/compact") || !strings.Contains(log, sendCall) {
				t.Errorf("want a send and no /compact:\n%s", log)
			}
			if rows := r.rows(); len(rows) != 1 {
				t.Errorf("rows %v", rows)
			}
		})
	}
}

// A compaction since the last call counts only until the next one: a context that grew again, or a subagent's boundary
// row, compacts.
func TestSendCompactsAgainAfterGrowth(t *testing.T) {
	auto := boundaryLine(`{"trigger":"auto","postTokens":23000}`)
	for name, transcript := range map[string]string{
		"grew again":            usageLine(250000) + auto + usageLine(200001),
		"a subagent's boundary": usageLine(250000) + strings.Replace(auto, `"isSidechain":false`, `"isSidechain":true`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			r := newCompactRig(t, "claude", "opus", transcript)
			r.round(1, "- [review] x\n")
			if code, out, errOut := r.run(r.taskDir, "fix-round-1.md"); code != 0 || strings.Count(r.log(), compactCall) != 1 {
				t.Fatalf("exit %d: %s%s\n%s", code, out, errOut, r.log())
			}
		})
	}
}

func TestSendFailedCompactionStillDelivers(t *testing.T) {
	for name, c := range map[string]struct {
		exit       int
		reply, why string
	}{
		"refused":            {1, `{"ok":false,"code":"busy","error":"a turn is\n running"}`, "a turn is running"},
		"no verdict in time": {1, `{"ok":false,"code":"verify_timeout","error":"submitted, but the expected outcome did not appear within 5m0s"}`, "submitted, but the expected outcome did not appear within 5m0s"},
		"unreadable verdict": {0, "boom", "no readable verdict: boom"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCompactRig(t, "claude", "opus", usageLine(250000))
			if err := os.Remove(filepath.Join(r.fake, "on-compact")); err != nil {
				t.Fatal(err)
			}
			r.verdict(c.exit, c.reply)
			r.round(1, "- [review] x\n")
			code, out, errOut := r.run(r.taskDir, "fix-round-1.md")
			if code != 0 || errOut != "send: warning: not compacted ("+c.why+")\n" || strings.Contains(out, "compacted (") {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			rows := r.rows()
			if len(rows) != 2 || rows[0]["kind"] != "compact" || rows[0]["result"] != "failed: "+c.why || rows[1]["result"] != "landed" {
				t.Errorf("rows %v", rows)
			}
		})
	}
}

// A commit that lands during the compaction refuses the round, after a failed one too; the retry finds the context small.
func TestSendHeadMovesDuringCompaction(t *testing.T) {
	r := newCompactRig(t, "claude", "opus", usageLine(250000))
	wt := testkit.Git(t, filepath.Dir(r.taskDir), "worktree", "list", "--porcelain")
	i := strings.LastIndex(wt, "worktree ")
	tree, _, _ := strings.Cut(wt[i+len("worktree "):], "\n")
	commit := fmt.Sprintf("git -C '%s' -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m during-compaction", tree)
	r.onCompact(commit)
	r.round(1, "- [review] x\n")
	code, _, errOut := r.run(r.taskDir, "fix-round-1.md")
	want := "horde: send refused: a commit landed during the compaction; the status above is fresh, read it and send again, or --anyway\n"
	if code != 1 || errOut != want || r.sent() {
		t.Fatalf("exit %d, sent %v, stderr %q", code, r.sent(), errOut)
	}
	if rows := r.rows(); len(rows) != 2 || rows[0]["result"] != "compacted" || rows[1]["kind"] != "message" ||
		rows[1]["result"] != "refused: a commit landed during the compaction" || rows[1]["head"] != testkit.Git(t, tree, "rev-parse", "HEAD") {
		t.Fatalf("rows %v", rows)
	}
	if code, out, errOut := r.run(r.taskDir, "fix-round-1.md"); code != 0 || !r.sent() {
		t.Fatalf("retry: exit %d: %s%s", code, out, errOut)
	}
	if n := strings.Count(r.log(), compactCall); n != 1 {
		t.Errorf("%d compactions, want 1", n)
	}

	r = newCompactRig(t, "claude", "opus", usageLine(250000))
	after := strings.Replace(testkit.Read(t, filepath.Join(r.fake, "profile.json")), `"substate":""`, `"substate":"interactive-menu"`, 1)
	testkit.Write(t, filepath.Join(r.fake, "menu.json"), after)
	r.onCompact(`cp "$FAKE/menu.json" "$FAKE/profile.json"`)
	r.verdict(1, `{"ok":false,"error":"a dialog is open"}`)
	r.round(1, "- [review] x\n")
	code, _, errOut = r.run(r.taskDir, "fix-round-1.md")
	if code != 1 || r.sent() || !strings.Contains(errOut, "not compacted (a dialog is open)") || !strings.Contains(errOut, "horde: send refused: the executor waits on a prompt") {
		t.Fatalf("a menu after a failed compaction: exit %d, sent %v, stderr %q", code, r.sent(), errOut)
	}
}

// With --anyway a commit that lands during the compaction is a note, not a refusal.
func TestSendAnywayHeadMovesDuringCompaction(t *testing.T) {
	r := newCompactRig(t, "claude", "opus", usageLine(250000))
	wt := testkit.Git(t, filepath.Dir(r.taskDir), "worktree", "list", "--porcelain")
	tree, _, _ := strings.Cut(wt[strings.LastIndex(wt, "worktree ")+len("worktree "):], "\n")
	r.onCompact(fmt.Sprintf("git -C '%s' -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m during-compaction", tree))
	r.round(1, "- [review] x\n")
	code, out, errOut := r.run("--anyway", r.taskDir, "fix-round-1.md")
	if code != 0 || errOut != "" || !r.sent() || !strings.Contains(out, "send: note: the executor committed since your last look (") {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
	if rows := r.rows(); len(rows) != 2 || rows[1]["head"] != testkit.Git(t, tree, "rev-parse", "HEAD") {
		t.Fatalf("rows %v", rows)
	}
}

// A model switch rewrites the whole context at the new model's price, so it runs on the compacted one.
func TestSendCompactsBeforeTheModelSwitch(t *testing.T) {
	r := newCompactRig(t, "claude", "sonnet", usageLine(250000))
	r.round(2, "- [execution] redo it\n")
	if code, out, errOut := r.run(r.taskDir, "fix-round-2.md"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	log := r.log()
	iCompact, iModel, iSend := strings.Index(log, compactCall), strings.Index(log, "session command sess-1 /model opus"), strings.Index(log, sendCall)
	if iCompact < 0 || iModel < iCompact || iSend < iModel {
		t.Fatalf("want /compact, /model, send:\n%s", log)
	}
}

// horde gate traps the signals a Ctrl-C sends: a send stopped during its compaction must not go on to deliver the round.
func TestSendInterruptedDuringCompaction(t *testing.T) {
	trapped := make(chan os.Signal, 1)
	signal.Notify(trapped, syscall.SIGTERM) // as the gate does, so the signal does not end the process
	defer signal.Stop(trapped)
	r := newCompactRig(t, "claude", "opus", usageLine(250000))
	testkit.Executable(t, filepath.Join(r.fake, "on-compact"), fmt.Sprintf("#!/bin/sh\nkill -TERM %d\nexec sleep 3\n", os.Getpid()))
	r.round(1, "- [review] x\n")
	code, _, errOut := r.run(r.taskDir, "fix-round-1.md")
	if code != 1 || r.sent() || !strings.Contains(errOut, "horde: send refused: interrupted during the compaction; /compact may still be running in the session, send again after it ends\n") {
		t.Fatalf("exit %d, sent %v, stderr %q", code, r.sent(), errOut)
	}
	rows := r.rows()
	if len(rows) != 2 || rows[0]["kind"] != "compact" || rows[0]["result"] != "failed: interrupted" ||
		rows[1]["kind"] != "message" || rows[1]["result"] != "refused: interrupted during the compaction" {
		t.Errorf("rows %v", rows)
	}
}

// An automatic compaction that ran meanwhile is not this attempt's: its size is not reported as the result.
func TestSendDoesNotReportAnAutoCompactionAsItsOwn(t *testing.T) {
	r := newCompactRig(t, "claude", "opus", usageLine(250000))
	testkit.Write(t, filepath.Join(r.fake, "boundary"), boundaryLine(`{"trigger":"auto","postTokens":23000}`))
	r.round(1, "- [review] x\n")
	if code, out, errOut := r.run(r.taskDir, "fix-round-1.md"); code != 0 || !strings.Contains(out, "compacted (context 250000 tokens before)\n") {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
}

// Claude Code writes the messages a compaction kept again after its boundary row, with their old times.
func TestContextIgnoresMessagesKeptByACompaction(t *testing.T) {
	at := func(line, ts string) string { return strings.Replace(line, "{", `{"timestamp":"`+ts+`",`, 1) }
	boundary := at(boundaryLine(`{"trigger":"auto","postTokens":23000}`), "2026-12-21T10:00:00.000Z")
	kept := at(usageLine(250000), "2026-12-21T09:59:00.000Z")
	zero := at(`{"type":"assistant","message":{"model":"claude-opus-5-6","usage":{"input_tokens":0}}}`+"\n", "2026-12-21T09:59:30.000Z")
	r := newCompactRig(t, "claude", "opus", kept+boundary+kept+zero)
	r.round(1, "- [review] x\n")
	code, out, errOut := r.run(r.taskDir, "fix-round-1.md")
	if code != 0 || !strings.Contains(out, "context: 23000 (after a compaction)\n") || strings.Contains(r.log(), "/compact") {
		t.Fatalf("exit %d: %s%s\n%s", code, out, errOut, r.log())
	}
}

// horde status reads the same context: the usage before a compaction is not the size after it.
func TestStatusContextAfterCompaction(t *testing.T) {
	big := usageLine(250000)
	for transcript, want := range map[string]string{
		big: "context: 250000 (input=1 cache_read=249000 cache_write=999)\n",
		big + boundaryLine(`{"postTokens":23000}`):                    "context: 23000 (after a compaction)\n",
		big + boundaryLine(`{}`):                                      "context: unknown: compacted since the last call, size not recorded\n",
		big + boundaryLine(`{"postTokens":23000}`) + usageLine(70000): "context: 70000 (input=1 cache_read=69000 cache_write=999)\n",
	} {
		r := newCompactRig(t, "claude", "opus", transcript)
		var out, errOut bytes.Buffer
		if code := RunStatus([]string{r.taskDir}, &out, &errOut); code != 0 || !strings.Contains(out.String(), want) {
			t.Errorf("exit %d, want %q in:\n%s%s", code, want, out.String(), errOut.String())
		}
	}
}

func TestLookAgainRefusesStoppedSession(t *testing.T) {
	for _, tc := range []struct {
		name   string
		commit bool
		args   []string
	}{
		{name: "same head"},
		{name: "moved head with anyway", commit: true, args: []string{anywayFlag}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCompactRig(t, "claude", "opus", usageLine(250000))
			stopped, err := json.Marshal([]map[string]string{{
				"id":              "sess-1",
				"tool":            "claude",
				"status":          "stopped",
				"status_source":   "live",
				"tmux_session":    "tm-1",
				"model":           "opus",
				"transcript_path": r.transcript,
			}})
			if err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(r.fake, "stopped.json"), string(stopped))
			extra := `cp "$FAKE/stopped.json" "$FAKE/profile.json"`
			var newHead string
			var tree string
			if tc.commit {
				wt := testkit.Git(t, filepath.Dir(r.taskDir), "worktree", "list", "--porcelain")
				i := strings.LastIndex(wt, "worktree ")
				tree, _, _ = strings.Cut(wt[i+len("worktree "):], "\n")
				extra += "\n" + fmt.Sprintf("git -C '%s' -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m during-compaction", tree)
			}
			r.onCompact(extra)

			round := r.round(1, "- [review] fix it\n")
			args := append([]string{r.taskDir, round}, tc.args...)
			code, errOut := r.send(args...)
			if r.sent() || code == 0 {
				t.Fatalf("lookAgain let send proceed to stopped session after /compact (exit=%d, sent=%v, stderr=%q)", code, r.sent(), errOut)
			}
			if !strings.Contains(errOut, "not live") {
				t.Fatalf("expected not live refusal, got stderr=%q", errOut)
			}
			if tc.commit {
				newHead = testkit.Git(t, tree, "rev-parse", "HEAD")
				if after := testkit.Read(t, filepath.Join(r.taskDir, "status.json")); strings.Contains(after, newHead) {
					t.Fatalf("status.json updated to new head %s on stopped-session refusal:\n%s", newHead, after)
				}
			}
		})
	}
}

func TestLookAgainRefusesChangedSession(t *testing.T) {
	r := newCompactRig(t, "claude", "opus", usageLine(250000))
	var all []map[string]string
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(r.fake, "all.json"))), &all); err != nil {
		t.Fatal(err)
	}
	all[0]["id"] = "sess-2"
	newAll, _ := json.Marshal(all)
	newProf, _ := json.Marshal([]map[string]string{{
		"id":              "sess-2",
		"tool":            "claude",
		"status":          "waiting",
		"status_source":   "live",
		"tmux_session":    "tm-2",
		"model":           "opus",
		"transcript_path": r.transcript,
	}})
	testkit.Write(t, filepath.Join(r.fake, "all2.json"), string(newAll))
	testkit.Write(t, filepath.Join(r.fake, "profile2.json"), string(newProf))
	r.onCompact(`cp "$FAKE/all2.json" "$FAKE/all.json" && cp "$FAKE/profile2.json" "$FAKE/profile.json"`)

	round := r.round(1, "- [review] fix it\n")
	code, errOut := r.send(r.taskDir, round)
	if r.sent() || code == 0 {
		t.Fatalf("lookAgain sent to old session after another session took the tree (exit=%d, sent=%v, stderr=%q)", code, r.sent(), errOut)
	}
	if !strings.Contains(errOut, "session changed") || !strings.Contains(errOut, "sess-1") || !strings.Contains(errOut, "sess-2") {
		t.Fatalf("expected session changed refusal naming sess-1 and sess-2, got stderr=%q", errOut)
	}
}
