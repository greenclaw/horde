package horde

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

const adoptBrief = `# Task T1: x

## Run config
Methodology: dev

## Stage owners
Implement: executor
Package review:     none

## Done when
- Behaviour: it works
`

type adoptRig struct {
	t                      *testing.T
	task, fake, home       string
	transcript, targetPath string
	launch                 *string
}

func newAdoptRig(t *testing.T) *adoptRig {
	t.Helper()
	mainDir, _ := testkit.Repo(t)
	base := t.TempDir()
	r := &adoptRig{t: t, task: filepath.Join(mainDir, ".horde", "tasks", "T1"), fake: filepath.Join(base, "fake"),
		home: filepath.Join(base, "home"), targetPath: filepath.Join(base, "work.tree")}
	for _, dir := range []string{r.task, r.fake, r.home, filepath.Join(base, "bin")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Write(t, filepath.Join(r.task, "brief.md"), adoptBrief)
	r.transcript = filepath.Join(r.fake, "transcript.jsonl")
	testkit.Write(t, filepath.Join(r.fake, "current.json"), `{"id":"lead-1","profile":"default"}`)
	testkit.Write(t, filepath.Join(r.fake, "show.json"), fmt.Sprintf(`{"id":"ad-1","transcript_path":%q}`, r.transcript))
	r.session("ad-1", "claude", "default")
	fake := filepath.Join(base, "bin", "agent-deck")
	testkit.Executable(t, fake, `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE/log"
printf '%s %s\n' "${AGENTDECK_PROFILE-<unset>}" "$*" >> "$FAKE/envlog"
[ "$1" = -p ] && shift 2
case "$1 $2" in
"session current")
  [ -z "$FAKE_CURRENT_FAIL" ] || { echo '{"code":"NOT_FOUND","error":"not in a tmux session","success":false}'; exit 1; }
  printf '%s\n' "$FAKE_CURRENT" ;;
"list --json") [ "$3" = -all ] || exit 2; cat "$FAKE/sessions.json" ;;
"session show") cat "$FAKE/show.json" ;;
"profile list") echo '{"profiles":[{"name":"default"},{"name":"personal"},{"name":"work"}]}' ;;
"session set-parent")
  [ -z "$FAKE_PARENT_FAIL" ] || { echo "set-parent failed" >&2; exit 1; } ;;
"session send")
  [ -z "$FAKE_SEND_BLOCK" ] || exec sleep 30
  [ -z "$FAKE_SEND_FAIL" ] || { echo "composer occupied: holds unsent text" >&2; exit 1; } ;;
*) exit 2 ;;
esac
`)
	t.Setenv("PATH", filepath.Dir(fake)+":"+os.Getenv("PATH"))
	t.Setenv("HOME", r.home)
	t.Setenv("FAKE", r.fake)
	t.Setenv("FAKE_CURRENT", `{"id":"lead-1","profile":"default"}`)
	t.Setenv("AGENTDECK_PROFILE", "default")
	for _, key := range []string{"FAKE_CURRENT_FAIL", "FAKE_PARENT_FAIL", "FAKE_SEND_FAIL", "FAKE_SEND_BLOCK"} {
		t.Setenv(key, "")
	}
	return r
}

func (r *adoptRig) session(id, tool, profile string) {
	testkit.Write(r.t, filepath.Join(r.fake, "sessions.json"), fmt.Sprintf(
		`[{"id":%q,"title":"worker","path":%q,"claude_session_id":"claude-1","profile":%q,"tool":%q}]`,
		id, r.targetPath, profile, tool))
}

func (r *adoptRig) log() string {
	data, _ := os.ReadFile(filepath.Join(r.fake, "log"))
	return string(data)
}

func (r *adoptRig) writeLaunch(content string) {
	r.t.Helper()
	testkit.Write(r.t, filepath.Join(r.task, "launch.txt"), content)
	r.launch = &content
}

func (r *adoptRig) untouched() {
	r.t.Helper()
	if log := r.log(); strings.Contains(log, "session set-parent") || strings.Contains(log, "session send") {
		r.t.Errorf("refusal changed the session:\n%s", log)
	}
	data, err := os.ReadFile(filepath.Join(r.task, "launch.txt"))
	if r.launch != nil {
		if err != nil || string(data) != *r.launch {
			r.t.Errorf("refusal changed launch.txt: %q, %v", data, err)
		}
	} else if !os.IsNotExist(err) {
		r.t.Errorf("refusal wrote launch.txt: %v", err)
	}
}

func TestAdoptFreshSessionSetsParentThenSends(t *testing.T) {
	r := newAdoptRig(t)
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 0 || lastOf(out) != "adopt: ok" {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	log := r.log()
	parent := strings.Index(log, "session set-parent ad-1 lead-1")
	send := strings.Index(log, "session send ad-1 Task T1: implement. Brief: "+filepath.Join(r.task, "brief.md"))
	if parent < 0 || send < 0 || parent > send {
		t.Errorf("parent must be set before one send:\n%s", log)
	}
	if got := testkit.Read(t, filepath.Join(r.task, "launch.txt")); got != "Task T1: implement. Brief: "+filepath.Join(r.task, "brief.md")+"\n" {
		t.Errorf("launch.txt = %q", got)
	}
}

func TestAdoptNotEndedStaysAllowed(t *testing.T) {
	for name, body := range map[string]string{"failed ship": `{"ok":false}`, "unreadable ship": "not json"} {
		t.Run(name, func(t *testing.T) {
			r := newAdoptRig(t)
			testkit.Write(t, filepath.Join(r.task, "ship.json"), body)
			if code, out := horde(t, "adopt", r.task, "worker"); code != 0 {
				t.Errorf("exit %d:\n%s", code, out)
			}
		})
	}
}

func TestAdoptSendsExistingLaunchFile(t *testing.T) {
	r := newAdoptRig(t)
	launch := "Task T1: fix. Brief: " + filepath.Join(r.task, "brief.md")
	testkit.Write(t, filepath.Join(r.task, "launch.txt"), launch+"\n")
	code, out := horde(t, "adopt", r.task, "ad-1")
	if code != 0 || !strings.Contains(r.log(), "session send ad-1 "+launch) {
		t.Errorf("exit %d:\n%s\n%s", code, out, r.log())
	}
}

func TestAdoptSubSessionUsesItsParent(t *testing.T) {
	r := newAdoptRig(t)
	t.Setenv("FAKE_CURRENT", `{"id":"lead-1","parent_session_id":"root-1","profile":"default"}`)
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 0 || !strings.Contains(r.log(), "session set-parent ad-1 root-1") || strings.Contains(r.log(), "set-parent ad-1 lead-1") {
		t.Errorf("exit %d:\n%s\n%s", code, out, r.log())
	}
	if !strings.Contains(out, "parent set to root-1") {
		t.Errorf("output does not name the parent used:\n%s", out)
	}
}

func TestAdoptRefusalsChangeNothing(t *testing.T) {
	cases := map[string]struct {
		set  func(*adoptRig)
		want string
	}{
		"methodology alternatives": {func(r *adoptRig) {
			testkit.Write(r.t, filepath.Join(r.task, "brief.md"), strings.Replace(adoptBrief, "Methodology: dev", "Methodology: dev | ultra-dev", 1))
		}, "Methodology"},
		"no stage owners": {func(r *adoptRig) {
			testkit.Write(r.t, filepath.Join(r.task, "brief.md"), strings.Replace(adoptBrief, "## Stage owners", "## Owners", 1))
		}, "Stage owners"},
		"no done when": {func(r *adoptRig) {
			testkit.Write(r.t, filepath.Join(r.task, "brief.md"), strings.Replace(adoptBrief, "## Done when", "## Checks", 1))
		}, "Done when"},
		"existing report": {func(r *adoptRig) {
			testkit.Write(r.t, filepath.Join(r.task, "report.json"), `{}`)
		}, "report.json"},
		"existing stop check": {func(r *adoptRig) {
			testkit.Write(r.t, filepath.Join(r.task, "stop-check.json"), `{}`)
		}, "stop-check.json"},
		"closed task": {func(r *adoptRig) {
			testkit.Write(r.t, filepath.Join(r.task, "closed.json"), `{"Reason":"superseded"}`)
		}, "task T1 already ended (closed superseded, closed.json); write the new brief under a new task id"},
		"shipped task": {func(r *adoptRig) {
			testkit.Write(r.t, filepath.Join(r.task, "ship.json"), `{"ok":true,"pr":7}`)
		}, "task T1 already ended (shipped pr:#7, ship.json)"},
		"launch names another task": {func(r *adoptRig) {
			r.writeLaunch("Task T2: implement. Brief: " + filepath.Join(r.task, "brief.md") + "\n")
		}, "launch.txt is not in the launch form"},
		"launch has two lines": {func(r *adoptRig) {
			r.writeLaunch("Task T1: implement. Brief: " + filepath.Join(r.task, "brief.md") + "\nextra\n")
		}, "launch.txt is not in the launch form"},
		"launch names another brief": {func(r *adoptRig) {
			r.writeLaunch("Task T1: implement. Brief: /tmp/T1/brief.md\n")
		}, "launch.txt is not in the launch form"},
		"task outside horde tasks": {func(r *adoptRig) {
			mainDir := filepath.Dir(filepath.Dir(filepath.Dir(r.task)))
			r.task = filepath.Join(mainDir, "elsewhere", "T1")
			if err := os.MkdirAll(r.task, 0o755); err != nil {
				r.t.Fatal(err)
			}
			testkit.Write(r.t, filepath.Join(r.task, "brief.md"), adoptBrief)
		}, "task dir is not under .horde/tasks"},
		"not claude":      {func(r *adoptRig) { r.session("ad-1", "codex", "default") }, "not claude"},
		"another profile": {func(r *adoptRig) { r.session("ad-1", "claude", "work") }, "profile"},
		"calling session": {func(r *adoptRig) { r.session("lead-1", "claude", "default") }, "calling session"},
		"existing user message": {func(r *adoptRig) {
			testkit.Write(r.t, r.transcript, "{\"type\":\"user\",\"message\":{\"content\":\"hello\"}}\n")
		}, "/clear"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newAdoptRig(t)
			tc.set(r)
			code, out := horde(t, "adopt", r.task, "worker")
			if code != 1 || !strings.Contains(out, tc.want) || !strings.HasPrefix(lastOf(out), "adopt: refused ") {
				t.Errorf("exit %d, want %q:\n%s", code, tc.want, out)
			}
			r.untouched()
		})
	}
}

func TestAdoptTranscriptFallbackDetectsUserMessage(t *testing.T) {
	for _, tc := range []struct{ name, dir string }{
		{"dot", "work.tree"},
		{"underscore", "work_tree"},
		{"space", "work tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAdoptRig(t)
			r.targetPath = filepath.Join(filepath.Dir(r.targetPath), tc.dir)
			r.session("ad-1", "claude", "default")
			testkit.Write(t, filepath.Join(r.fake, "show.json"), `{"id":"ad-1"}`)
			project := strings.NewReplacer("/", "-", ".", "-", "_", "-", " ", "-").Replace(r.targetPath)
			transcript := filepath.Join(r.home, ".claude", "projects", project, "claude-1.jsonl")
			if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, transcript, "{\"type\":\"user\",\"message\":{\"content\":\"hello\"}}\n")
			code, out := horde(t, "adopt", r.task, "worker")
			if code != 1 || !strings.Contains(out, "/clear") {
				t.Errorf("exit %d:\n%s", code, out)
			}
			r.untouched()
		})
	}
}

func TestAdoptTranscriptFallbackMissingProjectRefuses(t *testing.T) {
	r := newAdoptRig(t)
	testkit.Write(t, filepath.Join(r.fake, "show.json"), `{"id":"ad-1"}`)
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 1 || !strings.Contains(out, "cannot find the session transcript") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	r.untouched()
}

func TestAdoptOutsideAgentDeckRefuses(t *testing.T) {
	r := newAdoptRig(t)
	t.Setenv("FAKE_CURRENT_FAIL", "1")
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 1 || !strings.Contains(out, "not inside") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	r.untouched()
}

func TestAdoptSetParentFailureSendsNothing(t *testing.T) {
	r := newAdoptRig(t)
	t.Setenv("FAKE_PARENT_FAIL", "1")
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 1 || strings.Contains(r.log(), "session send") {
		t.Errorf("exit %d:\n%s\n%s", code, out, r.log())
	}
	if _, err := os.Stat(filepath.Join(r.task, "launch.txt")); !os.IsNotExist(err) {
		t.Errorf("set-parent failure left launch.txt: %v", err)
	}
}

func TestAdoptComposerFailureKeepsParentAndDoesNotRetry(t *testing.T) {
	r := newAdoptRig(t)
	t.Setenv("FAKE_SEND_FAIL", "1")
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 1 || !strings.Contains(out, "composer occupied") || !strings.Contains(out, "parent is already set") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	log := r.log()
	if !strings.Contains(log, "session set-parent ad-1 lead-1") || strings.Count(log, "session send") != 1 {
		t.Errorf("wrong side effects:\n%s", log)
	}
}

func TestAdoptSendTimeoutDoesNotRetry(t *testing.T) {
	r := newAdoptRig(t)
	if adoptSendTimeout <= 10*time.Minute {
		t.Fatalf("send timeout %v must exceed agent-deck's readiness wait", adoptSendTimeout)
	}
	old := adoptSendTimeout
	adoptSendTimeout = 2 * time.Second // enough for a busy machine to start the fake, which then blocks
	t.Cleanup(func() { adoptSendTimeout = old })
	t.Setenv("FAKE_SEND_BLOCK", "1")
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 1 || !strings.Contains(out, "parent is already set") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	if strings.Count(r.log(), "session send") != 1 {
		t.Errorf("send was retried:\n%s", r.log())
	}
}

func TestAdoptChecksThePlanCritiqueRecord(t *testing.T) {
	for _, record := range []string{"", critiqueRecord} {
		r := newAdoptRig(t)
		testkit.Write(t, filepath.Join(r.task, "brief.md"), strings.Replace(adoptBrief, "Implement: executor", "Implement: executor\n"+critiqueLine, 1))
		if record != "" {
			testkit.Write(t, filepath.Join(r.task, "plan-critique.json"), record)
		}
		code, out := horde(t, "adopt", r.task, "worker")
		if record != "" {
			if code != 0 || !strings.Contains(r.log(), "session send ad-1 Task T1: ") {
				t.Errorf("with the record: exit %d:\n%s\n%s", code, out, r.log())
			}
			continue
		}
		if code != 1 || !strings.Contains(out, "adopt: refused") || !strings.Contains(out, "plan-critique.json is missing") || !strings.Contains(out, "horde critique "+r.task) {
			t.Errorf("exit %d:\n%s", code, out)
		}
		r.untouched()
	}
}

func TestAdoptStripsAgentDeckProfileEnv(t *testing.T) {
	r := newAdoptRig(t)
	t.Setenv("AGENTDECK_PROFILE", "ghost")
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 0 || lastOf(out) != "adopt: ok" {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	assertNoProfileEnv(t, filepath.Join(r.fake, "envlog"),
		"-p default session current --json",
		"-p default list --json -all",
		"-p default session show ad-1 --json",
		"-p default session set-parent ad-1 lead-1",
		"-p default session send ad-1 ",
	)
}

func TestAdoptAfterLaunchArrivedDoesNotSuggestClear(t *testing.T) {
	r := newAdoptRig(t)
	bin := filepath.Join(filepath.Dir(r.fake), "bin")
	fakeDeck := filepath.Join(bin, "agent-deck")
	script := testkit.Read(t, fakeDeck)
	oldLine := `[ -z "$FAKE_SEND_BLOCK" ] || exec sleep 30`
	newLine := `if [ -n "$FAKE_SEND_BLOCK" ]; then printf '{"type":"user","isMeta":false,"message":{"role":"user","content":"%s"}}\n' "$4" >> "` + r.transcript + `"; exec sleep 30; fi`
	if !strings.Contains(script, oldLine) {
		t.Fatalf("adopt rig fake script changed")
	}
	testkit.Executable(t, fakeDeck, strings.Replace(script, oldLine, newLine, 1))

	old := adoptSendTimeout
	adoptSendTimeout = 2 * time.Second
	t.Cleanup(func() { adoptSendTimeout = old })
	t.Setenv("FAKE_SEND_BLOCK", "1")

	code, out := horde(t, "adopt", r.task, "worker")
	if code != 1 {
		t.Fatalf("first run: expected exit 1, got %d:\n%s", code, out)
	}
	if _, err := os.Stat(r.transcript); err != nil {
		t.Fatalf("transcript not written by fake send: %v", err)
	}
	if !strings.Contains(out, "agent-deck -p default session output ad-1") {
		t.Errorf("first run for non-task-branch session did not warn with session output:\n%s", out)
	}

	t.Setenv("FAKE_SEND_BLOCK", "")
	code2, out2 := horde(t, "adopt", r.task, "worker")
	if code2 != 1 {
		t.Fatalf("second run: expected exit 1, got %d:\n%s", code2, out2)
	}
	if strings.Contains(out2, "/clear") {
		t.Fatalf("second run mentioned /clear despite launch message already standing in transcript:\n%s", out2)
	}
	for _, want := range []string{"horde status " + r.task, "horde send " + r.task} {
		if !strings.Contains(out2, want) {
			t.Errorf("second run missing %q:\n%s", want, out2)
		}
	}
}

func TestAdoptSendTimeoutUsesHordeStatusForTaskWorktree(t *testing.T) {
	r := newAdoptRig(t)
	mainDir := filepath.Dir(filepath.Dir(filepath.Dir(r.task)))
	wt := filepath.Join(t.TempDir(), "wt-T1")
	testkit.Git(t, mainDir, "worktree", "add", "-q", wt, "-b", "feature/task/T1")
	r.targetPath = wt
	r.session("ad-1", "claude", "default")
	bin := filepath.Join(filepath.Dir(r.fake), "bin")
	fakeDeck := filepath.Join(bin, "agent-deck")
	script := testkit.Read(t, fakeDeck)
	oldLine := `[ -z "$FAKE_SEND_BLOCK" ] || exec sleep 30`
	newLine := `if [ -n "$FAKE_SEND_BLOCK" ]; then exec sleep 30; fi`
	testkit.Executable(t, fakeDeck, strings.Replace(script, oldLine, newLine, 1))

	old := adoptSendTimeout
	adoptSendTimeout = 2 * time.Second
	t.Cleanup(func() { adoptSendTimeout = old })
	t.Setenv("FAKE_SEND_BLOCK", "1")

	code, out := horde(t, "adopt", r.task, "worker")
	if code != 1 || !strings.Contains(out, "horde status "+r.task) || strings.Contains(out, "session output") {
		t.Fatalf("expected horde status for task-branch worktree (exit %d):\n%s", code, out)
	}
}
