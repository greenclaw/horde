package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

// menuRig: a task with an executor worktree and a fake agent-deck whose profile row carries substate and
// waiting_since; deck.log records every call, sent.txt every sent text.
type menuRig struct {
	t                  *testing.T
	taskDir, fake, msg string
}

func newMenuRig(t *testing.T, substate, since string) *menuRig {
	return newMenuRigFor(t, "claude", "opus", substate, since)
}

func newMenuRigFor(t *testing.T, tool, model, substate, since string) *menuRig {
	t.Helper()
	mainDir, _ := testkit.Repo(t)
	baseSHA := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	base := t.TempDir()
	wt := filepath.Join(base, "wt-MN-1")
	testkit.Git(t, mainDir, "worktree", "add", "-b", "feature/task/MN-1", wt, baseSHA)
	wt, _ = filepath.EvalSymlinks(wt)
	r := &menuRig{t: t, taskDir: filepath.Join(mainDir, ".horde", "tasks", "MN-1"), fake: filepath.Join(base, "fake")}
	bin := filepath.Join(base, "bin")
	for _, d := range []string{r.taskDir, r.fake, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Write(t, filepath.Join(r.taskDir, "brief.md"), fmt.Sprintf("# Task MN-1: test\nBase: main @ %s\n\n## Run config\nMode: session\nMethodology: dev\n\n## Stage owners\nImplement: executor\n\n## Done when\n- Behaviour: it works\n", baseSHA))
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE/deck.log"
if [ "$1" = "-p" ]; then shift 2; fi
case "$1 $2" in
`+testkit.DeckProfileCase+`"list --json") if [ "$3" = "-all" ]; then `+testkit.CatWithSelf(`"$FAKE/all.json"`)+`; else cat "$FAKE/profile.json"; fi ;;
"session output") echo ready ;;
"session send") `+testkit.FakeMailMark("true")+`printf '%s' "$_hm_in" >> "$FAKE/sent.txt"; echo '{"send_id":"q-1","state":"queued"}' ;;
"session send-status") echo '{"state":"landed"}' ;;
"session command") [ -f "$FAKE/after-command.json" ] && cp "$FAKE/after-command.json" "$FAKE/profile.json"; echo '{"ok":true}' ;;
"session set") exit 0 ;;
*) exit 2 ;;
esac
`)
	testkit.Executable(t, filepath.Join(bin, "tmux"), "#!/bin/sh\n[ \"$1\" = -u ] && shift\n[ \"$1\" = has-session ] && exit 0\nexit 2\n")
	put := func(name string, row map[string]string) {
		b, err := json.Marshal([]map[string]string{row})
		if err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(r.fake, name), string(b))
	}
	put("all.json", map[string]string{"id": "sess-1", "title": "MN-1", "path": wt, "profile": "personal"})
	put("profile.json", map[string]string{"id": "sess-1", "tool": tool, "status": "waiting", "status_source": "live",
		"tmux_session": "tm-1", "model": model, "substate": substate, "waiting_since": since})
	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE", r.fake)
	t.Setenv("AGENTDECK_INSTANCE_ID", "lead-session")
	every, limit := SendPollEvery, SendPollLimit
	SendPollEvery, SendPollLimit = time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { SendPollEvery, SendPollLimit = every, limit })
	r.msg = filepath.Join(base, "note.md")
	testkit.Write(t, r.msg, "hello\n")
	return r
}

func (r *menuRig) send(args ...string) (int, string) {
	var out, errOut bytes.Buffer
	code := RunSend(args, &out, &errOut)
	return code, errOut.String()
}

func (r *menuRig) sent() bool {
	b, _ := os.ReadFile(filepath.Join(r.fake, "deck.log"))
	_, typed := os.Stat(filepath.Join(r.fake, "typed.log")) // testkit.FakeAgyTmux
	return strings.Contains(string(b), "session send ") || typed == nil
}

func (r *menuRig) lastRow() SendRow {
	r.t.Helper()
	lines := strings.Split(strings.TrimSpace(testkit.Read(r.t, filepath.Join(r.taskDir, "sends.jsonl"))), "\n")
	var row SendRow
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &row); err != nil {
		r.t.Fatal(err)
	}
	return row
}

// An open prompt refuses a message and a pause at once: nothing is sent, the refusal is a row, status.json stays.
func TestSendRefusedOnInteractiveMenu(t *testing.T) {
	const since = "2026-12-10T12:00:00Z"
	for name, since := range map[string]string{"known time": since, "unknown time": ""} {
		for _, pause := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s pause=%v", name, pause), func(t *testing.T) {
				r := newMenuRig(t, "interactive-menu", since)
				args := []string{r.taskDir, r.msg}
				if pause {
					args = []string{"--pause", r.taskDir}
				}
				start := time.Now()
				code, errOut := r.send(args...)
				want := "the executor waits on a prompt since " + since + " in session MN-1: read it: horde menu "
				if since == "" {
					want = "the executor waits on a prompt since an unknown time in session MN-1: read it: horde menu "
				}
				tail := filepath.Join(".horde", "tasks", "MN-1") + "; send again after it is answered"
				if repo.ShellWord(r.taskDir) != r.taskDir {
					tail = filepath.Join(".horde", "tasks", "MN-1") + "'; send again after it is answered"
				}
				if code == 0 || !strings.Contains(errOut, want) || !strings.Contains(errOut, tail) {
					t.Fatalf("exit %d, stderr %q, want %q", code, errOut, want)
				}
				if time.Since(start) > 30*time.Second {
					t.Errorf("refusal took %s", time.Since(start))
				}
				if r.sent() {
					t.Error("agent-deck received a send")
				}
				if row := r.lastRow(); !strings.HasPrefix(row.Result, "refused: "+want) || !strings.HasSuffix(row.Result, tail) {
					t.Errorf("row %+v", row)
				}
				if _, err := os.Stat(filepath.Join(r.taskDir, "status.json")); !os.IsNotExist(err) {
					t.Errorf("status.json written: %v", err)
				}
			})
		}
	}
}

// Any other substate, or none, sends as before.
func TestSendOtherSubstateSends(t *testing.T) {
	for _, sub := range []string{"", "thinking"} {
		t.Run(sub, func(t *testing.T) {
			r := newMenuRig(t, sub, "2026-12-10T12:00:00Z")
			if code, errOut := r.send(r.taskDir, r.msg); code != 0 || !r.sent() {
				t.Fatalf("exit %d, sent %v: %q", code, r.sent(), errOut)
			}
			if code, errOut := r.send("--pause", r.taskDir); code != 0 {
				t.Fatalf("pause: exit %d: %q", code, errOut)
			}
		})
	}
}

// The check reads agent-deck's row, not the harness: an Antigravity session (horde types to it through tmux) and a Kimi one (tool
// claude under a wrapper) are refused alike.
func TestSendMenuEveryTool(t *testing.T) {
	for _, tool := range []string{"antigravity", "codex"} {
		t.Run(tool, func(t *testing.T) {
			r := newMenuRigFor(t, tool, "", "interactive-menu", "2026-12-10T12:00:00Z")
			for _, args := range [][]string{{r.taskDir, r.msg}, {"--pause", r.taskDir}} {
				if code, errOut := r.send(args...); code == 0 || !strings.Contains(errOut, "waits on a prompt since 2026-12-10T12:00:00Z") ||
					!strings.Contains(errOut, "the owner must answer it") || strings.Contains(errOut, "read it: horde menu") {
					t.Fatalf("%v: exit %d: %q", args, code, errOut) // horde menu answers Claude sessions only
				}
			}
			if r.sent() {
				t.Error("agent-deck received a send")
			}
		})
	}
}

// /model can leave a picker open: the recheck after the switch to opus refuses too, and types nothing.
func TestSendMenuAfterModelSwitch(t *testing.T) {
	r := newMenuRigFor(t, "claude", "sonnet", "", "")
	after := strings.Replace(testkit.Read(t, filepath.Join(r.fake, "profile.json")), `"substate":""`, `"substate":"interactive-menu"`, 1)
	if !strings.Contains(after, "interactive-menu") {
		t.Fatal("fixture: no substate field")
	}
	testkit.Write(t, filepath.Join(r.fake, "after-command.json"), after)
	round := filepath.Join(r.taskDir, "fix-round-2.md")
	testkit.Write(t, round, "- [execution] redo it\n")
	code, errOut := r.send(r.taskDir, round)
	if code == 0 || !strings.Contains(errOut, "waits on a prompt since an unknown time") {
		t.Fatalf("exit %d: %q", code, errOut)
	}
	if !strings.Contains(testkit.Read(t, filepath.Join(r.fake, "deck.log")), "session command") {
		t.Error("no model switch ran")
	}
	if r.sent() {
		t.Error("agent-deck received a send")
	}
	if row := r.lastRow(); row.Kind != "message" || !strings.HasPrefix(row.Result, "refused: the executor waits on a prompt") {
		t.Errorf("row %+v", row)
	}
}
