package horde

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

type statusRig struct {
	t          *testing.T
	mainDir    string
	worktree   string
	taskDir    string
	fake       string
	bin        string
	transcript string
	baseSHA    string
	headSHA    string
}

func newStatusRig(t *testing.T, id, branch string) *statusRig {
	t.Helper()
	mainDir, _ := testkit.Repo(t)
	baseSHA := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	base := t.TempDir()
	wt := filepath.Join(base, "wt-"+id)
	testkit.Git(t, mainDir, "worktree", "add", "-b", branch, wt, baseSHA)
	taskDir := filepath.Join(mainDir, ".horde", "tasks", id)
	fake := filepath.Join(base, "fake")
	bin := filepath.Join(base, "bin")
	dataDir := filepath.Join(base, "data")
	for _, d := range []string{taskDir, fake, bin, dataDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HORDE_HOME", dataDir)
	brief := fmt.Sprintf("# Task %s: test\nBase: main @ %s\n\n## Run config\nMode: session\nMethodology: dev\n\n## Stage owners\nImplement: executor\n\n## Done when\n- Behaviour: it works\n", id, baseSHA)
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), brief)

	deckBin := filepath.Join(bin, "agent-deck")
	testkit.Executable(t, deckBin, `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE/deck.log"
if [ "$1" = "-p" ]; then
  shift 2
fi
case "$1 $2" in
`+testkit.DeckProfileCase+`"list --json")
  if [ "$3" = "-all" ]; then
    [ -z "$FAKE_ALL_FAIL" ] || { echo "agent-deck failed" >&2; exit 1; }
    `+testkit.CatWithSelf(`"$FAKE/all.json"`)+`
  else
    cat "$FAKE/profile.json"
  fi
  ;;
"session output")
  cat "$FAKE/output.txt"
  ;;
*)
  exit 2
  ;;
esac
`)
	tmuxBin := filepath.Join(bin, "tmux")
	testkit.Executable(t, tmuxBin, `#!/bin/sh
if [ "$1" = "-u" ]; then
  shift
fi
if [ "$1" = "has-session" ]; then
  [ "$FAKE_TMUX_ALIVE" = "1" ] && exit 0
  echo "can't find session" >&2
  exit 1
fi
exit 2
`)
	agyBin := filepath.Join(bin, "agy")
	testkit.Executable(t, agyBin, `#!/bin/sh
if [ "$1" = "conversations" ] && [ "$2" = "list" ]; then
  if [ -f "$FAKE/agy.fail" ]; then
    cat "$FAKE/agy.fail" >&2
    exit 1
  fi
  [ -f "$FAKE/agy.txt" ] && cat "$FAKE/agy.txt"
  exit 0
fi
exit 2
`)
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli", "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE", fake)
	t.Setenv("FAKE_TMUX_ALIVE", "1")
	t.Setenv("FAKE_ALL_FAIL", "")
	t.Setenv("AGENTDECK_INSTANCE_ID", "lead-session")

	return &statusRig{
		t:          t,
		mainDir:    mainDir,
		worktree:   repo.RealPath(wt),
		taskDir:    taskDir,
		fake:       fake,
		bin:        bin,
		transcript: filepath.Join(fake, "transcript.jsonl"),
		baseSHA:    baseSHA,
		headSHA:    baseSHA,
	}
}

func (r *statusRig) commitInWorktree(name, content, msg string) string {
	r.t.Helper()
	testkit.Write(r.t, filepath.Join(r.worktree, name), content)
	testkit.Git(r.t, r.worktree, "add", name)
	testkit.Git(r.t, r.worktree, "commit", "-m", msg)
	r.headSHA = testkit.Git(r.t, r.worktree, "rev-parse", "HEAD")
	return r.headSHA
}

func TestStatusClaudeExecutor(t *testing.T) {
	r := newStatusRig(t, "CL-1", "feature/task/CL-1")
	r.commitInWorktree("a.txt", "one\n", "first commit")
	r.commitInWorktree("b.txt", "two\n", "second commit")
	testkit.Write(t, filepath.Join(r.worktree, "dirty.txt"), "uncommitted\n")

	for _, name := range []string{"fix-round-10.md", "fix-round-2.md", "fix-round-1.md"} {
		testkit.Write(t, filepath.Join(r.taskDir, name), "fix\n")
	}
	// Passing report.json (use --no-ledger-like minimal valid report? No, RunReport checks ledger, so test failing report check or valid report)
	rep := map[string]any{
		"task_id":              "CL-1",
		"status":               "partial_success",
		"summary":              "in progress",
		"stages":               []any{map[string]any{"name": "implement", "status": "done", "evidence": "ok"}},
		"done_when":            []any{map[string]any{"check": "it works", "kind": "behaviour", "result": "pass", "evidence": "ok"}},
		"changed_files":        []string{"a.txt"},
		"decisions_made":       []string{},
		"deviations":           []string{},
		"shared_file_requests": []string{},
		"residual_risk":        []string{},
		"reading_list":         []string{},
		"lessons":              []string{},
	}
	repData, _ := json.Marshal(rep)
	testkit.Write(t, filepath.Join(r.taskDir, "report.json"), string(repData))

	var outLines []string
	for i := 1; i <= 25; i++ {
		outLines = append(outLines, fmt.Sprintf("line %02d", i))
	}
	testkit.Write(t, filepath.Join(r.fake, "output.txt"), strings.Join(outLines, "\n")+"\n")
	testkit.Write(t, r.transcript, strings.Join([]string{
		`{"type":"assistant","message":{"model":"claude-sonnet-4-6","usage":{"input_tokens":10,"cache_read_input_tokens":100,"cache_creation_input_tokens":5}}}`,
		`{"type":"assistant","message":{"model":"claude-sonnet-4-6","usage":{"input_tokens":1200,"cache_read_input_tokens":50000,"cache_creation_input_tokens":300}}}`,
		`{"type":"assistant","isSidechain":true,"message":{"model":"claude-sonnet-4-6","usage":{"input_tokens":999,"cache_read_input_tokens":999,"cache_creation_input_tokens":999}}}`,
		`{"type":"assistant","message":{"model":"<synthetic>","usage":{"input_tokens":1,"cache_read_input_tokens":1,"cache_creation_input_tokens":1}}}`,
	}, "\n")+"\n")

	allJSON := fmt.Sprintf(`[{"id":"sess-cl1","title":"CL-1","path":%q,"claude_session_id":"claude-cl1","profile":"personal","tool":"claude","transcript_path":%q}]`, r.worktree, r.transcript)
	profJSON := fmt.Sprintf(`[{"id":"sess-cl1","status":"running","status_source":"cached","tmux_session":"tmux-cl1","tool":"claude","transcript_path":%q}]`, r.transcript)
	testkit.Write(t, filepath.Join(r.fake, "all.json"), allJSON)
	testkit.Write(t, filepath.Join(r.fake, "profile.json"), profJSON)

	var out, errBuf bytes.Buffer
	code := executor.RunStatus([]string{r.taskDir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("got exit %d, want 0 (stderr: %s)", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{
		"session: sess-cl1 (title=CL-1, profile=personal)",
		"state: alive (cached: running, tmux alive)",
		"line 06",
		"line 25",
		"first commit",
		"second commit",
		"dirty:\n  dirty (1)\n  ?? dirty.txt",
		"report: status=partial_success, check=pass",
		"fix-rounds: fix-round-1.md, fix-round-2.md, fix-round-10.md",
		"context: 51500 (input=1200 cache_read=50000 cache_write=300)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q\nfull output:\n%s", want, got)
		}
	}
	if strings.Contains(got, "threshold=") {
		t.Errorf("output should not contain threshold:\n%s", got)
	}
	if strings.Contains(got, "line 05") {
		t.Errorf("output should cap at 20 lines, found line 05:\n%s", got)
	}

	deckLog, _ := os.ReadFile(filepath.Join(r.fake, "deck.log"))
	if count := strings.Count(string(deckLog), "list --json -all"); count != 1 {
		t.Errorf("expected 1 call to agent-deck list --json -all, got %d:\n%s", count, deckLog)
	}

	var rec executor.TaskStatusRecord
	stData, err := os.ReadFile(filepath.Join(r.taskDir, "status.json"))
	if err != nil {
		t.Fatalf("read status.json: %v", err)
	}
	if err := json.Unmarshal(stData, &rec); err != nil {
		t.Fatalf("unmarshal status.json: %v", err)
	}
	if rec.Head != r.headSHA || rec.ExecutorState != "alive" || rec.Branch != "feature/task/CL-1" || rec.At == "" {
		t.Errorf("unexpected status.json: %+v (want head=%s, executor_state=alive)", rec, r.headSHA)
	}
}

func TestStatusAntigravityExecutor(t *testing.T) {
	r := newStatusRig(t, "AG-1", "task/AG-1")
	testkit.Write(t, filepath.Join(r.fake, "output.txt"), "ready\n")
	allJSON := fmt.Sprintf(`[{"id":"sess-ag1","title":"AG-1","path":%q,"profile":"personal","tool":"antigravity"}]`, r.worktree)
	profJSON := `[{"id":"sess-ag1","status":"idle","status_source":"live","tmux_session":"tmux-ag1","tool":"antigravity"}]`
	testkit.Write(t, filepath.Join(r.fake, "all.json"), allJSON)
	testkit.Write(t, filepath.Join(r.fake, "profile.json"), profJSON)
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), "ID SIZE MODIFIED STATUS TITLE\nconv-ag1-uuid 1.0 MB 2026-12-01 15:46 active Implement Task AG-1\n")

	convDir := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "conversations")
	dbPath := filepath.Join(convDir, "conv-ag1-uuid.db")
	walPath := filepath.Join(convDir, "conv-ag1-uuid.db-wal")
	testkit.Write(t, dbPath, "sqlite")
	testkit.Write(t, walPath, "wal")
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(dbPath, old, old); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := executor.RunStatus([]string{r.taskDir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("got exit %d, want 0 (stderr: %s)", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{
		"session: sess-ag1 (title=AG-1, profile=personal)",
		"state: working (activity ",
		"output: ready",
		"commits: (none)",
		"dirty: clean",
		"report: missing",
		"fix-rounds: none",
		"context: n/a",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q\nfull output:\n%s", want, got)
		}
	}
	var rec executor.TaskStatusRecord
	stData, err := os.ReadFile(filepath.Join(r.taskDir, "status.json"))
	if err != nil {
		t.Fatalf("read status.json: %v", err)
	}
	if err := json.Unmarshal(stData, &rec); err != nil {
		t.Fatalf("unmarshal status.json: %v", err)
	}
	if rec.ExecutorState != "working" {
		t.Errorf("got executor_state %q, want working", rec.ExecutorState)
	}
}

func TestStatusAntigravityIdleNoWalAndNotFound(t *testing.T) {
	r := newStatusRig(t, "AG-2", "task/AG-2")
	testkit.Write(t, filepath.Join(r.fake, "output.txt"), "done\n")
	allJSON := fmt.Sprintf(`[{"id":"sess-ag2","title":"AG-2","path":%q,"profile":"personal","tool":"antigravity"}]`, r.worktree)
	profJSON := `[{"id":"sess-ag2","status":"idle","status_source":"live","tmux_session":"tmux-ag2","tool":"antigravity","command":"agy --conversation conv-ag2-uuid"}]`
	testkit.Write(t, filepath.Join(r.fake, "all.json"), allJSON)
	testkit.Write(t, filepath.Join(r.fake, "profile.json"), profJSON)

	convDir := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "conversations")
	dbPath := filepath.Join(convDir, "conv-ag2-uuid.db")
	testkit.Write(t, dbPath, "sqlite")
	old := time.Now().Add(-5 * time.Minute)
	if err := os.Chtimes(dbPath, old, old); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := executor.RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("got exit %d, want 0", code)
	}
	if !strings.Contains(out.String(), "state: idle (activity ") {
		t.Errorf("expected idle state with activity, got:\n%s", out.String())
	}
	var rec executor.TaskStatusRecord
	stData, _ := os.ReadFile(filepath.Join(r.taskDir, "status.json"))
	_ = json.Unmarshal(stData, &rec)
	if rec.ExecutorState != "idle" {
		t.Errorf("got executor_state %q, want idle", rec.ExecutorState)
	}

	// Conversation not found -> unknown
	testkit.Write(t, filepath.Join(r.fake, "profile.json"), `[{"id":"sess-ag2","status":"idle","status_source":"live","tmux_session":"tmux-ag2","tool":"antigravity","command":"agy"}]`)
	out.Reset()
	if code := executor.RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("got exit %d, want 0", code)
	}
	if !strings.Contains(out.String(), "state: unknown: no antigravity conversation titled for task AG-2") {
		t.Errorf("expected unknown conversation state, got:\n%s", out.String())
	}
	stData, _ = os.ReadFile(filepath.Join(r.taskDir, "status.json"))
	_ = json.Unmarshal(stData, &rec)
	if rec.ExecutorState != "unknown" {
		t.Errorf("got executor_state %q, want unknown", rec.ExecutorState)
	}
}

func TestStatusAntigravityTitleNewestWins(t *testing.T) {
	r := newStatusRig(t, "AGT-1", "task/AGT-1")
	testkit.Write(t, filepath.Join(r.fake, "output.txt"), "ok\n")
	allJSON := fmt.Sprintf(`[{"id":"sess-agt1","title":"AGT-1","path":%q,"profile":"personal","tool":"antigravity"}]`, r.worktree)
	profJSON := `[{"id":"sess-agt1","status":"idle","status_source":"live","tmux_session":"tmux-agt1","tool":"antigravity"}]`
	testkit.Write(t, filepath.Join(r.fake, "all.json"), allJSON)
	testkit.Write(t, filepath.Join(r.fake, "profile.json"), profJSON)
	// Older conversation listed first, newer "Task AGT-1: ..." listed second.
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), strings.Join([]string{
		"ID SIZE MODIFIED STATUS TITLE",
		"conv-old-uuid 1.0 MB 2026-12-01 15:40 idle Implement Task AGT-1",
		"conv-new-uuid 1.0 MB 2026-12-01 15:46 active Task AGT-1: implement",
	}, "\n")+"\n")

	convDir := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "conversations")
	oldDB := filepath.Join(convDir, "conv-old-uuid.db")
	newDB := filepath.Join(convDir, "conv-new-uuid.db")
	testkit.Write(t, oldDB, "old")
	testkit.Write(t, newDB, "new")
	oldT := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(oldDB, oldT, oldT); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := executor.RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("got exit %d, want 0", code)
	}
	if !strings.Contains(out.String(), "state: working (activity ") {
		t.Errorf("expected newest matching conversation (working), got:\n%s", out.String())
	}
}

func TestStatusAntigravityIgnoresPathMentionWithoutTitle(t *testing.T) {
	r := newStatusRig(t, "STATUS-1", "feature/task/STATUS-1")
	testkit.Write(t, filepath.Join(r.fake, "output.txt"), "ok\n")
	allJSON := fmt.Sprintf(`[{"id":"sess-st1","title":"STATUS-1","path":%q,"profile":"personal","tool":"antigravity"}]`, r.worktree)
	profJSON := `[{"id":"sess-st1","status":"idle","status_source":"live","tmux_session":"tmux-st1","tool":"antigravity"}]`
	testkit.Write(t, filepath.Join(r.fake, "all.json"), allJSON)
	testkit.Write(t, filepath.Join(r.fake, "profile.json"), profJSON)

	convDir := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "conversations")
	leadDB := filepath.Join(convDir, "conv-lead-uuid.db")
	testkit.Write(t, leadDB, "path="+r.worktree+" ")

	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), strings.Join([]string{
		"ID SIZE MODIFIED STATUS TITLE",
		"conv-lead-uuid 1.0 MB 2026-12-01 15:43 active Lead session",
	}, "\n")+"\n")

	var out, errBuf bytes.Buffer
	if code := executor.RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("got exit %d, want 0", code)
	}
	if !strings.Contains(out.String(), "state: unknown: no antigravity conversation titled for task STATUS-1") {
		t.Errorf("expected unknown state when only non-matching title mentions worktree path, got:\n%s", out.String())
	}
	var rec executor.TaskStatusRecord
	stData, err := os.ReadFile(filepath.Join(r.taskDir, "status.json"))
	if err != nil {
		t.Fatalf("read status.json: %v", err)
	}
	if err := json.Unmarshal(stData, &rec); err != nil {
		t.Fatalf("unmarshal status.json: %v", err)
	}
	if rec.ExecutorState != "unknown" {
		t.Errorf("got executor_state %q, want unknown", rec.ExecutorState)
	}

	// Title match still resolves to working/idle for the executor's conversation.
	execDB := filepath.Join(convDir, "conv-exec-uuid.db")
	testkit.Write(t, execDB, "sqlite")
	execT := time.Now().Add(-30 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(execDB, execT, execT); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), strings.Join([]string{
		"ID SIZE MODIFIED STATUS TITLE",
		"conv-lead-uuid 1.0 MB 2026-12-01 15:43 active Lead session",
		"conv-exec-uuid 1.0 MB 2026-12-01 15:46 active Task STATUS-1: implement",
	}, "\n")+"\n")
	out.Reset()
	if code := executor.RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("got exit %d, want 0", code)
	}
	wantState := "state: working (activity " + execT.Format(time.RFC3339)
	if !strings.Contains(out.String(), wantState) {
		t.Errorf("expected %q on title match, got:\n%s", wantState, out.String())
	}
}

func TestStatusAntigravityListFailed(t *testing.T) {
	r := newStatusRig(t, "AG-ERR", "feature/task/AG-ERR")
	testkit.Write(t, filepath.Join(r.fake, "output.txt"), "ok\n")
	allJSON := fmt.Sprintf(`[{"id":"sess-agerr","title":"AG-ERR","path":%q,"profile":"personal","tool":"antigravity"}]`, r.worktree)
	profJSON := `[{"id":"sess-agerr","status":"idle","status_source":"live","tmux_session":"tmux-agerr","tool":"antigravity"}]`
	testkit.Write(t, filepath.Join(r.fake, "all.json"), allJSON)
	testkit.Write(t, filepath.Join(r.fake, "profile.json"), profJSON)
	testkit.Write(t, filepath.Join(r.fake, "agy.fail"), "daemon down\n")

	var out, errBuf bytes.Buffer
	if code := executor.RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("got exit %d, want 0", code)
	}
	if !strings.Contains(out.String(), "state: unknown: agy conversations list: ") || !strings.Contains(out.String(), "daemon down") {
		t.Errorf("expected agy conversations list error in state, got:\n%s", out.String())
	}
	var rec executor.TaskStatusRecord
	stData, err := os.ReadFile(filepath.Join(r.taskDir, "status.json"))
	if err != nil {
		t.Fatalf("read status.json: %v", err)
	}
	if err := json.Unmarshal(stData, &rec); err != nil {
		t.Fatalf("unmarshal status.json: %v", err)
	}
	if rec.ExecutorState != "unknown" {
		t.Errorf("got executor_state %q, want unknown", rec.ExecutorState)
	}
}

func TestStatusSessionGone(t *testing.T) {
	r := newStatusRig(t, "GONE-1", "feature/task/GONE-1")
	testkit.Write(t, filepath.Join(r.fake, "all.json"), `[]`)
	testkit.Write(t, filepath.Join(r.fake, "profile.json"), `[]`)

	var out, errBuf bytes.Buffer
	code := executor.RunStatus([]string{r.taskDir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("got exit %d, want 0 (stderr: %s)", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{
		"session: unknown:",
		"state: unknown:",
		"output: unknown:",
		"context: unknown:",
		"report: missing",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q\nfull output:\n%s", want, got)
		}
	}

	var rec executor.TaskStatusRecord
	stData, err := os.ReadFile(filepath.Join(r.taskDir, "status.json"))
	if err != nil {
		t.Fatalf("read status.json: %v", err)
	}
	if err := json.Unmarshal(stData, &rec); err != nil {
		t.Fatalf("unmarshal status.json: %v", err)
	}
	if rec.ExecutorState != "gone" {
		t.Errorf("got executor_state %q, want gone", rec.ExecutorState)
	}
}

func TestStatusLookupErrorAndUnknownHead(t *testing.T) {
	r := newStatusRig(t, "ERR-1", "feature/task/ERR-1")
	missingTree := filepath.Join(t.TempDir(), "missing-tree")
	sc := fmt.Sprintf(`{"tree":%q,"head":"deadbeef1234567","session":"claude-err1"}`, missingTree)
	testkit.Write(t, filepath.Join(r.taskDir, "stop-check.json"), sc)
	t.Setenv("FAKE_ALL_FAIL", "1")

	var out, errBuf bytes.Buffer
	code := executor.RunStatus([]string{r.taskDir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("got exit %d, want 0 (stderr: %s)", code, errBuf.String())
	}
	got := out.String()
	if !strings.Contains(got, "session: unknown:") {
		t.Errorf("expected unknown session, got:\n%s", got)
	}

	var rec executor.TaskStatusRecord
	stData, err := os.ReadFile(filepath.Join(r.taskDir, "status.json"))
	if err != nil {
		t.Fatalf("read status.json: %v", err)
	}
	if err := json.Unmarshal(stData, &rec); err != nil {
		t.Fatalf("unmarshal status.json: %v", err)
	}
	if rec.ExecutorState != "unknown" {
		t.Errorf("got executor_state %q, want unknown (not gone)", rec.ExecutorState)
	}
	if rec.Head != "unknown" {
		t.Errorf("got head %q, want unknown (not stop-check head)", rec.Head)
	}
}
