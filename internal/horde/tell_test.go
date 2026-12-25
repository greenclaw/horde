package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

// tellFake is a fake agent-deck: rows-<profile>.json answers list --json, current.json session current, a send appends
// its argv and stdin to sent, and send-status answers $FAKE/state.
func tellFake(t *testing.T) (fake, main, msg string) {
	t.Helper()
	main, _ = testkit.Repo(t)
	base := t.TempDir()
	fake = filepath.Join(base, "fake")
	if err := os.MkdirAll(filepath.Join(main, ".horde", "tasks", "T7"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{fake, filepath.Join(base, "bin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Write(t, filepath.Join(fake, "current.json"), `{"id":"me-1","title":"lead","profile":"personal"}`)
	testkit.Write(t, filepath.Join(fake, "rows-personal.json"), `[{"id":"me-1","title":"lead","tool":"claude","status":"running","status_source":"live"},
{"id":"peer-1","title":"peer","tool":"claude","status":"idle","status_source":"live"},
{"id":"off-1","title":"sleeper","tool":"claude","status":"stopped"},
{"id":"ex-1","title":"T7","tool":"claude","status":"waiting","status_source":"live"},
{"id":"st-1","title":"ghost","tool":"claude","status":"idle","status_source":"cached","tmux_session":"horde-tell-test-no-such-session"},
{"id":"agy-1","title":"gem","tool":"antigravity","status":"idle","status_source":"live"}]`)
	testkit.Write(t, filepath.Join(fake, "rows-work.json"), `[{"id":"w-1","title":"elsewhere","tool":"claude","status":"idle","status_source":"live"}]`)
	testkit.Write(t, filepath.Join(fake, "state"), "landed")
	testkit.Executable(t, filepath.Join(base, "bin", "agent-deck"), "#!/bin/sh\n"+
		"[ \"$1\" = -p ] && { p=$2; shift 2; }\n"+
		"case \"$1 $2\" in\n"+
		"\"profile list\") echo '{\"profiles\":[{\"name\":\"personal\"},{\"name\":\"work\"}]}' ;;\n"+
		"\"session current\") cat \"$FAKE/current.json\" || exit 1 ;;\n"+
		"\"list --json\") if [ \"$3\" = -all ]; then echo '[]'; else cat \"$FAKE/rows-$p.json\"; fi ;;\n"+
		"\"session send\") [ -z \"$FAKE_SENDFAIL\" ] || { echo 'statedb: attempt to write a readonly database' >&2; exit 1; }; [ -z \"$FAKE_NOID\" ] || { echo '{}'; exit 0; }; { printf '%s ' \"$@\"; echo; cat; echo; echo ---; } >> \"$FAKE/sent\"; echo '{\"send_id\":\"s-1\"}' ;;\n"+
		"\"session send-status\") [ -z \"$FAKE_HANG\" ] || exec sleep 30; echo \"{\\\"state\\\":\\\"$(cat \"$FAKE/state\")\\\"}\" ;;\n"+
		"esac\n")
	t.Setenv("PATH", filepath.Join(base, "bin")+":"+os.Getenv("PATH"))
	t.Setenv("FAKE", fake)
	t.Setenv("HORDE_HOME", filepath.Join(base, "data"))
	t.Setenv("AGENTDECK_PROFILE", "")
	if err := os.MkdirAll(filepath.Join(base, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(base, "data", "repos"), main+"\n")
	msg = filepath.Join(main, ".horde", "m.md")
	testkit.Write(t, msg, "please look at the docs\n")
	t.Chdir(main)
	old := tellWait
	tellWait = 0
	t.Cleanup(func() { tellWait = old })
	return fake, main, msg
}

func TestTellDelivers(t *testing.T) {
	fake, main, msg := tellFake(t)
	var out, errb bytes.Buffer
	if code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "tell: delivered to peer") {
		t.Errorf("out = %q", out.String())
	}
	sent := testkit.Read(t, filepath.Join(fake, "sent"))
	if !strings.Contains(sent, "--idempotency-key") || !strings.Contains(sent, "peer-1") ||
		!strings.Contains(sent, "[horde tell from lead]\n\nplease look at the docs") {
		t.Errorf("sent = %q", sent)
	}
	log := testkit.Read(t, filepath.Join(os.Getenv("HORDE_HOME"), "tell.jsonl"))
	if !strings.Contains(log, `"target":"peer"`) || !strings.Contains(log, `"result":"delivered"`) {
		t.Errorf("tell.jsonl = %q", log)
	}
	// the same command again uses the same key, so agent-deck types nothing twice
	if code := run([]string{"tell", "peer", "--message-file", filepath.Join(main, ".horde", "m.md")}, &out, &errb); code != 0 {
		t.Fatalf("rerun: exit %d", code)
	}
	parts := strings.Split(testkit.Read(t, filepath.Join(fake, "sent")), "---\n")
	if len(parts) < 2 || strings.SplitN(parts[0], "\n", 2)[0] != strings.SplitN(parts[1], "\n", 2)[0] {
		t.Errorf("rerun argv differs: %q", parts)
	}
}

func TestTellUncertain(t *testing.T) {
	fake, _, msg := tellFake(t)
	testkit.Write(t, filepath.Join(fake, "state"), "queued")
	var out, errb bytes.Buffer
	code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "tell: uncertain (queued); rerun the same command to check, it will not send twice") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

// no send_id: nothing to poll, so tell answers at once instead of waiting out its window
func TestTellNoSendIDIsUncertainAtOnce(t *testing.T) {
	_, _, msg := tellFake(t)
	t.Setenv("FAKE_NOID", "1")
	tellWait = time.Hour
	var out, errb bytes.Buffer
	code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "tell: uncertain (agent-deck gave no send_id)") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

func TestTellFailedNamesTheKey(t *testing.T) {
	fake, _, msg := tellFake(t)
	testkit.Write(t, filepath.Join(fake, "state"), "failed")
	var out, errb bytes.Buffer
	code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "tell: failed") || !strings.Contains(out.String(), "change the text to retry") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

// a hung send-status cannot keep tell past its window: it answers uncertain and still writes its row
func TestTellBoundsAHungAgentDeck(t *testing.T) {
	_, _, msg := tellFake(t)
	t.Setenv("FAKE_HANG", "1")
	var out, errb bytes.Buffer
	start := time.Now()
	code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "tell: uncertain (agent-deck did not answer in time)") || time.Since(start) > 28*time.Second { // the hang is 30
		t.Errorf("exit %d after %s: %s%s", code, time.Since(start), out.String(), errb.String())
	}
	if log := testkit.Read(t, filepath.Join(os.Getenv("HORDE_HOME"), "tell.jsonl")); !strings.Contains(log, "did not answer in time") {
		t.Errorf("tell.jsonl = %q", log)
	}
}

// a failed send command may never have stored the key: tell says rerun, not change the text
func TestTellSendCommandFailureIsUncertain(t *testing.T) {
	_, _, msg := tellFake(t)
	t.Setenv("FAKE_SENDFAIL", "1")
	var out, errb bytes.Buffer
	code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "tell: uncertain (agent-deck session send:") ||
		!strings.Contains(out.String(), "rerun the same command") || strings.Contains(out.String(), "replays") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

// a registered repository that cannot be read refuses without naming its path: its unreadable task list gives an
// os.ReadDir error that names the path
func TestTellUnreadableRepositoryNamesNoPath(t *testing.T) {
	fake, main, msg := tellFake(t)
	broken, _ := testkit.Repo(t)
	tasks := filepath.Join(broken, ".horde", "tasks")
	if err := os.MkdirAll(tasks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tasks, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(tasks, 0o755) })
	if _, err := os.ReadDir(tasks); err == nil || !strings.Contains(err.Error(), broken) {
		t.Skipf("the task list stays readable here (root?): %v", err)
	}
	testkit.Write(t, filepath.Join(os.Getenv("HORDE_HOME"), "repos"), broken+"\n"+main+"\n")
	var out, errb bytes.Buffer
	code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "cannot rule out a task executor") || strings.Contains(out.String()+errb.String(), broken) {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if _, err := os.Stat(filepath.Join(fake, "sent")); err == nil {
		t.Error("something was sent")
	}
}

func TestTellRefusals(t *testing.T) {
	for _, c := range []struct{ title, want string }{
		{"elsewhere", "not in profile personal"},
		{"lead", "is the calling session"},
		{"T7", "task executor"},
		{"sleeper", "is not live (status stopped)"},
		{"gem", "not claude (tool antigravity)"},
		{"nobody", "not in profile personal"},
		{"ghost", "is not live (status idle from a \"cached\" reading"},
	} {
		t.Run(c.title, func(t *testing.T) {
			fake, main, msg := tellFake(t)
			var out, errb bytes.Buffer
			code := run([]string{"tell", c.title, "--message-file", msg}, &out, &errb)
			if strings.Contains(out.String(), main) {
				t.Errorf("names a repository path: %s", out.String())
			}
			if code != 1 || !strings.Contains(out.String(), "tell: refused") || !strings.Contains(out.String(), c.want) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if strings.Contains(out.String(), "w-1") || strings.Contains(out.String(), "work") {
				t.Errorf("names another profile's session: %s", out.String())
			}
			if _, err := os.Stat(filepath.Join(fake, "sent")); err == nil {
				t.Error("something was sent")
			}
		})
	}
}

func TestTellRefusesOutsideASessionAndAFileOutsideMain(t *testing.T) {
	fake, _, msg := tellFake(t)
	var out, errb bytes.Buffer
	outside := filepath.Join(t.TempDir(), "m.md")
	testkit.Write(t, outside, "x\n")
	if code := run([]string{"tell", "peer", "--message-file", outside}, &out, &errb); code != 1 || !strings.Contains(out.String(), "outside the main checkout") {
		t.Errorf("outside file: exit %d: %s", code, out.String())
	}
	if err := os.Remove(filepath.Join(fake, "current.json")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb); code != 1 || !strings.Contains(out.String(), "tell: refused") {
		t.Errorf("no session: exit %d: %s", code, out.String())
	}
	if _, err := os.Stat(filepath.Join(fake, "sent")); err == nil {
		t.Error("something was sent")
	}
	if code := run([]string{"tell", "peer"}, &out, &errb); code != 64 {
		t.Errorf("usage: exit %d", code)
	}
}

// an executor that has not claimed yet, under another title, is known by its tree on the task branch
func TestTellRefusesAnUnclaimedExecutorByItsTree(t *testing.T) {
	fake, main, msg := tellFake(t)
	testkit.Write(t, filepath.Join(os.Getenv("HORDE_HOME"), "repos"), "") // the caller's own repository, never registered
	wt := filepath.Join(main, ".worktrees", "feature-task-T7")
	testkit.Git(t, main, "worktree", "add", "-q", "-b", "feature/task/T7", wt)
	testkit.Write(t, filepath.Join(fake, "rows-personal.json"), `[{"id":"me-1","title":"lead","tool":"claude","status":"running","status_source":"live"},
{"id":"ad-1","title":"helper","tool":"claude","status":"idle","status_source":"live","path":"`+wt+`"}]`)
	var out, errb bytes.Buffer
	code := run([]string{"tell", "helper", "--message-file", msg}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "is a task executor (task T7") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if _, err := os.Stat(filepath.Join(fake, "sent")); err == nil {
		t.Error("something was sent")
	}
}

// a lead in the main checkout is no executor: a closed subagent task's stop check names that tree (feedback fb-7abd864521)
func TestTellDeliversToALeadInTheMainCheckout(t *testing.T) {
	fake, main, msg := tellFake(t)
	dir := filepath.Join(main, ".horde", "tasks", "CI-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "stop-check.json"), `{"session":"old-sub","tree":"`+main+`"}`)
	testkit.Write(t, filepath.Join(dir, "closed.json"), `{}`)
	testkit.Write(t, filepath.Join(fake, "rows-personal.json"), `[{"id":"me-1","title":"lead","tool":"claude","status":"running","status_source":"live"},
{"id":"dp-1","title":"dispatcher","tool":"claude","status":"idle","status_source":"live","path":"`+main+`"}]`)
	var out, errb bytes.Buffer
	if code := run([]string{"tell", "dispatcher", "--message-file", msg}, &out, &errb); code != 0 || !strings.Contains(out.String(), "tell: delivered to dispatcher") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

// each guard alone: a finished task's stop check naming another tree, and an unfinished task's naming the main checkout
func TestTellEachStopCheckGuardAlone(t *testing.T) {
	for _, c := range []struct{ name, finished, body string }{{"finished task", "closed.json", `{}`}, {"finished by ship", "ship.json", `{"ok":true}`}, {"main tree only", "", ""}} {
		t.Run(c.name, func(t *testing.T) {
			fake, main, msg := tellFake(t)
			tree := main
			if c.finished != "" {
				tree = filepath.Join(main, ".worktrees", "gone")
				testkit.Write(t, filepath.Join(main, ".horde", "tasks", "T7", c.finished), c.body)
			}
			testkit.Write(t, filepath.Join(main, ".horde", "tasks", "T7", "stop-check.json"), `{"tree":"`+tree+`"}`)
			testkit.Write(t, filepath.Join(fake, "rows-personal.json"), `[{"id":"me-1","title":"lead","tool":"claude","status":"running","status_source":"live"},
{"id":"dp-1","title":"dispatcher","tool":"claude","status":"idle","status_source":"live","path":"`+tree+`"}]`)
			var out, errb bytes.Buffer
			if code := run([]string{"tell", "dispatcher", "--message-file", msg}, &out, &errb); code != 0 || !strings.Contains(out.String(), "tell: delivered") {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
		})
	}
}

// an unfinished task whose stop check names its worktree is still an executor, found by tree
func TestTellRefusesAnExecutorByItsStopCheckTree(t *testing.T) {
	fake, main, msg := tellFake(t)
	wt := filepath.Join(main, ".worktrees", "other")
	testkit.Write(t, filepath.Join(main, ".horde", "tasks", "T7", "stop-check.json"), `{"tree":"`+wt+`"}`)
	testkit.Write(t, filepath.Join(fake, "rows-personal.json"), `[{"id":"me-1","title":"lead","tool":"claude","status":"running","status_source":"live"},
{"id":"ad-1","title":"helper","tool":"claude","status":"idle","status_source":"live","path":"`+wt+`"}]`)
	var out, errb bytes.Buffer
	if code := run([]string{"tell", "helper", "--message-file", msg}, &out, &errb); code != 1 || !strings.Contains(out.String(), "is a task executor (task T7") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

// a task reopened by a send after a failed ship still refuses messages to its executor
func TestTellRefusesAnExecutorReopenedAfterFailedShip(t *testing.T) {
	fake, main, msg := tellFake(t)
	wt := filepath.Join(main, ".worktrees", "other")
	taskDir := filepath.Join(main, ".horde", "tasks", "T7")
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	scPath := filepath.Join(taskDir, "stop-check.json")
	shipPath := filepath.Join(taskDir, "ship.json")
	sendsPath := filepath.Join(taskDir, "sends.jsonl")
	testkit.Write(t, scPath, `{"tree":"`+wt+`"}`)
	testkit.Write(t, shipPath, `{"ok":false,"last_line":"CI red"}`)
	testkit.Write(t, sendsPath, `{"kind":"fix-round"}`+"\n")
	for p, ts := range map[string]time.Time{scPath: base.Add(-time.Minute), shipPath: base, sendsPath: base.Add(time.Minute)} {
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Write(t, filepath.Join(fake, "rows-personal.json"), `[{"id":"me-1","title":"lead","tool":"claude","status":"running","status_source":"live"},
{"id":"ad-1","title":"helper","tool":"claude","status":"idle","status_source":"live","path":"`+wt+`"}]`)
	var out, errb bytes.Buffer
	if code := run([]string{"tell", "helper", "--message-file", msg}, &out, &errb); code != 1 || !strings.Contains(out.String(), "is a task executor (task T7") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if _, err := os.Stat(filepath.Join(fake, "sent")); err == nil {
		t.Error("something was sent")
	}
}

func TestTellCallerInAnotherProfile(t *testing.T) {
	fake, _, msg := tellFake(t)
	testkit.Write(t, filepath.Join(fake, "current.json"), `{"id":"me-1","title":"lead","profile":"work"}`)
	t.Setenv("AGENTDECK_PROFILE", "personal")
	var out, errb bytes.Buffer
	// CallerProfile takes session current's own profile (work), so tell can only reach that one; lead is not listed there
	code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "tell: refused") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if _, err := os.Stat(filepath.Join(fake, "sent")); err == nil {
		t.Error("something was sent")
	}
}

// a Mode: subagent task runs in the lead's own session and tree: its stop check names the lead, who is no executor
func TestTellStopCheckRuleReadsTheBriefMode(t *testing.T) {
	for _, c := range []struct {
		name, brief string
		deliver     bool
	}{{"subagent", "Mode: subagent\n", true}, {"Subagent capitalised", "Mode: Subagent\n", false}, {"session", "Mode: session\n", false}, {"no brief", "", false}, {"no mode line", "# Task\n", false}} {
		for _, by := range []string{"tree", "session"} {
			t.Run(c.name+" by "+by, func(t *testing.T) {
				fake, main, msg := tellFake(t)
				wt := filepath.Join(main, ".worktrees", "lead")
				dir := filepath.Join(main, ".horde", "tasks", "T7")
				sc := `{"tree":"` + wt + `"}`
				if by == "session" {
					sc = `{"session":"cl-1"}`
				}
				testkit.Write(t, filepath.Join(dir, "stop-check.json"), sc)
				if c.brief != "" {
					testkit.Write(t, filepath.Join(dir, "brief.md"), "# Task T7\n\n## Run config\n"+c.brief)
				}
				testkit.Write(t, filepath.Join(fake, "rows-personal.json"), `[{"id":"me-1","title":"lead","tool":"claude","status":"running","status_source":"live"},
{"id":"ad-1","title":"peer","tool":"claude","claude_session_id":"cl-1","status":"idle","status_source":"live","path":"`+wt+`"}]`)
				var out, errb bytes.Buffer
				code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb)
				if c.deliver && (code != 0 || !strings.Contains(out.String(), "tell: delivered")) || !c.deliver && (code != 1 || !strings.Contains(out.String(), "is a task executor (task T7")) {
					t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
				}
			})
		}
	}
}

// a lead on the task branch of its own open subagent task, in a real worktree, is no executor; a session task's executor there is
func TestTellSubagentTaskBranchWorktree(t *testing.T) {
	for _, c := range []struct {
		mode    string
		deliver bool
	}{{"subagent", true}, {"session", false}} {
		t.Run(c.mode, func(t *testing.T) {
			fake, main, msg := tellFake(t)
			testkit.Write(t, filepath.Join(os.Getenv("HORDE_HOME"), "repos"), "")
			wt := filepath.Join(main, ".worktrees", "feature-task-T7")
			testkit.Git(t, main, "worktree", "add", "-q", "-b", "feature/task/T7", wt)
			testkit.Write(t, filepath.Join(main, ".horde", "tasks", "T7", "brief.md"), "# Task T7\n\n## Run config\nMode: "+c.mode+"\n")
			testkit.Write(t, filepath.Join(fake, "rows-personal.json"), `[{"id":"me-1","title":"lead","tool":"claude","status":"running","status_source":"live"},
{"id":"ad-1","title":"peer","tool":"claude","status":"idle","status_source":"live","path":"`+wt+`"}]`)
			var out, errb bytes.Buffer
			code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb)
			if c.deliver && (code != 0 || !strings.Contains(out.String(), "tell: delivered")) || !c.deliver && (code != 1 || !strings.Contains(out.String(), "is a task executor (task T7")) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
		})
	}
}

func TestTellEscapesPastedContentAndKeepsKey(t *testing.T) {
	fake, _, msg := tellFake(t)
	raw := "line 1\nquote <pasted_content> and </pasted_content>\n"
	testkit.Write(t, msg, raw)
	var out, errb bytes.Buffer
	if code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	sent := testkit.Read(t, filepath.Join(fake, "sent"))
	if !strings.Contains(sent, `quote <\pasted_content> and <\/pasted_content>`) {
		t.Errorf("sent text should be escaped, got:\n%s", sent)
	}
	if strings.Contains(sent, "<pasted_content>") || strings.Contains(sent, "</pasted_content>") {
		t.Errorf("sent text still holds raw tag:\n%s", sent)
	}
	// ReadCheckedFile trims one trailing newline; the key hashes that unescaped text (not the escaped text).
	trimmed := strings.TrimSuffix(raw, "\n")
	wantKey := "horde-tell-" + repo.Sum("me-1\x00peer-1\x00" + repo.Sum(trimmed))[:24]
	if !strings.Contains(sent, "--idempotency-key "+wantKey+" ") {
		t.Errorf("idempotency key changed: want %s in:\n%s", wantKey, sent)
	}
}

func TestTellMessageFlag(t *testing.T) {
	t.Run("delivers signed text", func(t *testing.T) {
		fake, _, _ := tellFake(t)
		var out, errb bytes.Buffer
		if code := run([]string{"tell", "peer", "-m", "please look at the docs"}, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
		}
		if !strings.Contains(out.String(), "tell: delivered to peer") {
			t.Errorf("out = %q", out.String())
		}
		sent := testkit.Read(t, filepath.Join(fake, "sent"))
		if !strings.Contains(sent, "--idempotency-key") || !strings.Contains(sent, "peer-1") ||
			!strings.Contains(sent, "[horde tell from lead]\n\nplease look at the docs") {
			t.Errorf("sent = %q", sent)
		}
		log := testkit.Read(t, filepath.Join(os.Getenv("HORDE_HOME"), "tell.jsonl"))
		if !strings.Contains(log, `"target":"peer"`) || !strings.Contains(log, `"result":"delivered"`) {
			t.Errorf("tell.jsonl = %q", log)
		}
	})

	t.Run("same text by -m and by file has the same key", func(t *testing.T) {
		fake, _, msg := tellFake(t)
		var out, errb bytes.Buffer
		if code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb); code != 0 {
			t.Fatalf("file exit %d: %s%s", code, out.String(), errb.String())
		}
		if code := run([]string{"tell", "peer", "-m", "please look at the docs"}, &out, &errb); code != 0 {
			t.Fatalf("-m exit %d: %s%s", code, out.String(), errb.String())
		}
		parts := strings.Split(testkit.Read(t, filepath.Join(fake, "sent")), "---\n")
		if len(parts) < 2 || parts[0] != parts[1] {
			t.Errorf("file and -m sends differ: %q", parts)
		}
		wantKey := "horde-tell-" + repo.Sum("me-1\x00peer-1\x00" + repo.Sum("please look at the docs"))[:24]
		if !strings.Contains(parts[1], "--idempotency-key "+wantKey+" ") {
			t.Errorf("key mismatch: want %s in %q", wantKey, parts[1])
		}
	})

	t.Run("text starting with dash is delivered", func(t *testing.T) {
		fake, _, _ := tellFake(t)
		var out, errb bytes.Buffer
		if code := run([]string{"tell", "peer", "-m", "-leading dash message"}, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
		}
		sent := testkit.Read(t, filepath.Join(fake, "sent"))
		if !strings.Contains(sent, "[horde tell from lead]\n\n-leading dash message") {
			t.Errorf("sent = %q", sent)
		}
	})

	t.Run("both, neither, and missing arg are usage errors", func(t *testing.T) {
		for _, c := range []struct {
			name string
			args []string
		}{
			{"both -m and --message-file", []string{"tell", "peer", "-m", "hi", "--message-file", "x.md"}},
			{"both --message-file and -m", []string{"tell", "peer", "--message-file", "x.md", "-m", "hi"}},
			{"neither", []string{"tell", "peer"}},
			{"trailing -m", []string{"tell", "peer", "-m"}},
			{"two -m flags", []string{"tell", "peer", "-m", "a", "-m", "b"}},
		} {
			t.Run(c.name, func(t *testing.T) {
				fake, _, _ := tellFake(t)
				var out, errb bytes.Buffer
				if code := run(c.args, &out, &errb); code != 64 {
					t.Errorf("exit %d, want 64: %s%s", code, out.String(), errb.String())
				}
				if _, err := os.Stat(filepath.Join(fake, "sent")); err == nil {
					t.Error("something was sent")
				}
			})
		}
	})

	t.Run("empty and blank refuse like an empty file", func(t *testing.T) {
		for _, text := range []string{"", "   ", "\t\n"} {
			fake, _, _ := tellFake(t)
			var out, errb bytes.Buffer
			code := run([]string{"tell", "peer", "-m", text}, &out, &errb)
			if code != 1 || !strings.Contains(out.String(), "tell: refused") || !strings.Contains(out.String(), "empty") {
				t.Errorf("%q: exit %d, out=%q err=%q", text, code, out.String(), errb.String())
			}
			if _, err := os.Stat(filepath.Join(fake, "sent")); err == nil {
				t.Errorf("%q: something was sent", text)
			}
		}
	})

	t.Run("-m with --profile refused before anything else", func(t *testing.T) {
		for _, args := range [][]string{
			{"tell", "elsewhere", "--profile", "work", "-m", "hi"},
			{"tell", "peer", "-m", "hi", "--profile", "personal"},
			{"tell", "elsewhere", "--profile=work", "-m", "hi"},
			{"tell", "--profile", "work", "-m", "hi"},
		} {
			fake, _, _ := tellFake(t)
			var out, errb bytes.Buffer
			code := run(args, &out, &errb)
			line := strings.TrimSuffix(errb.String(), "\n")
			if code != 64 || strings.Contains(line, "\n") || !strings.Contains(line, "file") {
				t.Errorf("%v: exit %d, out=%q err=%q", args, code, out.String(), errb.String())
			}
			if _, err := os.Stat(filepath.Join(fake, "sent")); err == nil {
				t.Errorf("%v: something was sent", args)
			}
		}
	})

	t.Run("over 64 KiB refuses like ReadCheckedFile", func(t *testing.T) {
		fake, _, _ := tellFake(t)
		var out, errb bytes.Buffer
		big := strings.Repeat("a", repo.CheckedFileMax+1)
		code := run([]string{"tell", "peer", "-m", big}, &out, &errb)
		if code != 1 || !strings.Contains(out.String(), "tell: refused") || !strings.Contains(out.String(), "64 KiB") {
			t.Errorf("over 64 KiB: exit %d, out=%q err=%q", code, out.String(), errb.String())
		}
		if _, err := os.Stat(filepath.Join(fake, "sent")); err == nil {
			t.Error("over 64 KiB: something was sent")
		}
		out.Reset()
		errb.Reset()
		exact := strings.Repeat("a", repo.CheckedFileMax)
		if code := run([]string{"tell", "peer", "-m", exact}, &out, &errb); code != 0 {
			t.Errorf("exact 64 KiB: exit %d, out=%q err=%q", code, out.String(), errb.String())
		}
	})
}
