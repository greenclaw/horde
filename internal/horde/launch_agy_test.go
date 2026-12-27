package horde

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/testkit"
)

// agyRepo is launchRepo for an Antigravity brief, with a fake agy that lists models, an Antigravity settings.json
// holding settings (empty: none), an agent-deck that fails session send, and a pane whose Enter makes agy record the typed line
// (enter.sh).
func agyRepo(t *testing.T, settings string) (f *beckFake, main, task, settingsPath string) {
	t.Helper()
	f, main, task = launchRepo(t, "Model: sonnet          Effort: medium", "Model: gemini-4-neon-high")
	testkit.Executable(t, filepath.Join(f.dir, "front", "agy"), "#!/bin/sh\n"+
		"[ \"$1\" = models ] || exit 2\n"+
		"echo 'Fetching available models...'\n"+
		"printf 'gemini-4-neon-high\\tGemini 4 Neon (High)\\nclaude-opus-5-5-high\\tClaude Opus 5.5 (High)\\n'\n")
	settingsPath = filepath.Join(f.home, ".gemini", "antigravity-cli", "settings.json")
	if settings != "" {
		if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, settingsPath, settings)
	}
	cli := filepath.Join(f.home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(cli, "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(main, ".worktrees", "feature-task-T1")
	testkit.AgySummariesDB(t, cli, nil)
	testkit.FakeAgyTmux(t, filepath.Join(f.dir, "front"), f.dir, testkit.AgyPane("", "repo │ main │ Gemini 4 Neon (High) │ 0%q"))
	testkit.Write(t, filepath.Join(f.dir, "enter.sh"), testkit.AgyRecord(cli, wt, "conv-launch"))
	// Fail any agent-deck session send in agy tests to prove launch never calls it.
	testkit.Write(t, filepath.Join(f.dir, "send.json"), `{"error":"session send must not be called"}`)
	testkit.Write(t, filepath.Join(f.dir, "send.exit"), "1")
	return f, main, task, settingsPath
}

func agySettings(t *testing.T, path string) (keys map[string]json.RawMessage, trusted []string) {
	t.Helper()
	readJSON(t, path, &keys)
	if err := json.Unmarshal(keys["trustedWorkspaces"], &trusted); err != nil {
		t.Fatalf("trustedWorkspaces: %v", err)
	}
	return keys, trusted
}

func TestLaunchAgy(t *testing.T) {
	const old = `{"model": "Gemini 4 Neon (High)", "statusLine": {"type": "command"}, "trustedWorkspaces": ["/somewhere", "/else"]}`
	f, main, task, settingsPath := agyRepo(t, old)
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "agy"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	wt := filepath.Join(main, ".worktrees", "feature-task-T1")
	want := []string{"launch", "-c", "antigravity", "-t", "T1", "-w", "task/T1", "-location", "subdirectory",
		"-wrapper", "{command} --dangerously-skip-permissions",
		"-model", "gemini-4-neon-high", "-no-wait", "-no-transition-notify", "-json", main}
	if calls := f.changes(); len(calls) == 0 || !reflect.DeepEqual(calls[0], want) {
		t.Errorf("calls = %q\nwant %q first", calls, want)
	}
	if got := f.notifyCalls(); got != 0 {
		t.Errorf("set-transition-notify called for antigravity: %d calls, want 0: %q", got, f.calls())
	}
	keys, trusted := agySettings(t, settingsPath)
	if string(keys["model"]) != `"Gemini 4 Neon (High)"` || !strings.Contains(string(keys["statusLine"]), `"command"`) {
		t.Errorf("other keys changed: %s", testkit.Read(t, settingsPath))
	}
	if len(trusted) < 3 || trusted[0] != "/somewhere" || trusted[1] != "/else" || trusted[2] != wt {
		t.Errorf("trustedWorkspaces = %q, want the old entries then %s", trusted, wt)
	}
	line := "Task T1: implement. Brief: " + filepath.Join(task, "brief.md")
	if got := testkit.Read(t, filepath.Join(f.dir, "typed.log")); got != line+"\n" {
		t.Errorf("sent %q, want %q", got, line)
	}
	var row executor.SendRow
	readJSON(t, filepath.Join(task, "sends.jsonl"), &row)
	if row.Kind != "message" || row.File != filepath.Join(task, "launch.txt") || !strings.HasPrefix(row.Result, "delivered") {
		t.Errorf("sends.jsonl row %+v", row)
	}
	if !strings.Contains(out.String(), "launch: ok (agy on gemini-4-neon-high") {
		t.Errorf("stdout %q", out.String())
	}
	var rec map[string]string
	readJSON(t, filepath.Join(task, "launch.json"), &rec)
	if rec["harness"] != "agy" || rec["model"] != "gemini-4-neon-high" || rec["session"] != "new-1" || rec["title"] != "T1" || rec["profile"] != "personal" {
		t.Errorf("launch.json = %v", rec)
	}
	if _, err := time.Parse(time.RFC3339, rec["ts"]); err != nil {
		t.Errorf("launch.json ts %q: %v", rec["ts"], err)
	}
	// the fake copied settings.json when agent-deck launch ran: the worktree was trusted before it
	if _, atLaunch := agySettings(t, filepath.Join(f.dir, "settings-at-launch.json")); !slices.Contains(atLaunch, wt) {
		t.Errorf("trustedWorkspaces at the launch = %q, want %s in it", atLaunch, wt)
	}
}

// A branch prefix horde send cannot find, or a status.json of an earlier executor at another head, would start an agy
// session whose task line is then refused: both refuse before anything is created.
func TestLaunchAgyRefusesWhatTheSendWouldRefuse(t *testing.T) {
	want := map[string]string{"branch prefix": "agent-deck branch_prefix \"me/\"", "stale status.json": "status.json is an earlier executor's look at 0123456"}
	for name, setup := range map[string]func(f *beckFake, task string){
		"branch prefix": func(f *beckFake, task string) {
			f.config("[worktree]\nbranch_prefix = \"me/\"\n")
		},
		"stale status.json": func(f *beckFake, task string) {
			testkit.Write(t, filepath.Join(task, "status.json"), `{"at":"2026-12-01T00:00:00Z","head":"0123456789abcdef0123456789abcdef01234567"}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, main, task, _ := agyRepo(t, "")
			setup(f, task)
			var out, errb bytes.Buffer
			code := run([]string{"launch", task, "--harness", "agy"}, &out, &errb)
			if code != 1 || !strings.Contains(errb.String(), "launch: refused "+want[name]) {
				t.Fatalf("exit %d, want %q: %s%s", code, want[name], out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
			if _, err := os.Stat(filepath.Join(f.home, ".gemini", "antigravity-cli", "settings.json")); err == nil {
				t.Error("the worktree was trusted")
			}
			for _, b := range []string{"me/task/T1", "feature/task/T1"} {
				if exec.Command("git", "-C", main, "rev-parse", "--verify", "--quiet", "refs/heads/"+b).Run() == nil {
					t.Errorf("branch %s created", b)
				}
			}
		})
	}
}

// A HEAD mismatch of an agy launch says the session has no task line yet: horde sends it only after the check.
func TestLaunchAgyMismatchSaysWithoutItsMessage(t *testing.T) {
	_, _, task, _ := agyRepo(t, "")
	t.Setenv("FAKE_MOVE", "1")
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "agy"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "MISMATCH") ||
		!strings.Contains(errb.String(), "the session is live without its message") {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

// A worktree already trusted is not added twice; a missing settings file is created with the entry.
func TestLaunchAgyTrustOnce(t *testing.T) {
	for name, settings := range map[string]string{"present": "TRUSTED", "no file": ""} {
		t.Run(name, func(t *testing.T) {
			_, main, task, settingsPath := agyRepo(t, "")
			wt := filepath.Join(main, ".worktrees", "feature-task-T1")
			if settings != "" {
				if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
					t.Fatal(err)
				}
				testkit.Write(t, settingsPath, `{"trustedWorkspaces": ["/a", "`+wt+`"]}`)
			}
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "agy"}, &out, &errb); code != 0 {
				t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
			}
			_, trusted := agySettings(t, settingsPath)
			n := 0
			for _, w := range trusted {
				if w == wt {
					n++
				}
			}
			if n != 1 {
				t.Errorf("trustedWorkspaces = %q: %s %d times", trusted, wt, n)
			}
		})
	}
}

func TestLaunchAgyRefusals(t *testing.T) {
	cases := map[string]struct {
		args     []string
		settings string
		want     string
	}{
		"effort":          {[]string{"--effort", "high"}, "", "--effort is not passed to agy"},
		"unknown model":   {[]string{"--model", "opus"}, "", "agy has no model \"opus\""},
		"bad settings":    {nil, "{not json", "settings.json"},
		"bad trusted key": {nil, `{"trustedWorkspaces": "x"}`, "trustedWorkspaces"},
		"models unparsed": {[]string{"--model", "spaces"}, "", "agy models printed no model ids"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f, main, task, settingsPath := agyRepo(t, c.settings)
			if name == "models unparsed" { // a format without tabs
				testkit.Executable(t, filepath.Join(f.dir, "front", "agy"), "#!/bin/sh\necho 'spaces  Gemini 4 Neon (High)'\n")
			}
			var out, errb bytes.Buffer
			code := run(append([]string{"launch", task, "--harness", "agy"}, c.args...), &out, &errb)
			if code != 1 || !strings.Contains(errb.String(), "launch: refused") || !strings.Contains(errb.String(), c.want) {
				t.Fatalf("exit %d, want 1 and %q: %s%s", code, c.want, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
			if c.settings != "" && testkit.Read(t, settingsPath) != c.settings {
				t.Errorf("settings.json rewritten: %s", testkit.Read(t, settingsPath))
			}
			if _, err := os.Stat(filepath.Join(main, ".worktrees")); err == nil {
				t.Error("a worktree was created")
			}
			if err := exec.Command("git", "-C", main, "rev-parse", "--verify", "--quiet", "refs/heads/feature/task/T1").Run(); err == nil {
				t.Error("branch feature/task/T1 created")
			}
			if _, err := os.Stat(filepath.Join(task, "launch.json")); err == nil {
				t.Error("launch.json written after a refused launch")
			}
		})
	}
}

// A task line whose delivery is not proven fails the launch and names the resend and the cleanup.
func TestLaunchAgyUndelivered(t *testing.T) {
	f, main, task, _ := agyRepo(t, "")
	testkit.Write(t, filepath.Join(f.dir, "enter.sh"), "")
	limit := executor.AgyLaunchProofLimit
	executor.AgyLaunchProofLimit = 50 * time.Millisecond
	t.Cleanup(func() { executor.AgyLaunchProofLimit = limit })
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "agy"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	for _, want := range []string{"horde send --anyway " + task + " launch.txt", "agent-deck -p personal session stop new-1", "agent-deck -p personal remove new-1",
		"git -C " + main + " worktree remove " + filepath.Join(main, ".worktrees", "feature-task-T1"), "branch -D feature/task/T1"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr lacks %q: %s", want, errb.String())
		}
	}
	if n := f.notifyCalls(); n != 0 {
		t.Errorf("set-transition-notify on after an unproven send: %q", f.calls())
	}
}

// When the agy launch line WAS delivered but sends.jsonl could not be written, launch exits 1 without saying "not proven delivered".
func TestLaunchAgyUnrecordedDelivery(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	_, _, task, _ := agyRepo(t, "")
	sendsPath := filepath.Join(task, "sends.jsonl")
	if err := os.WriteFile(sendsPath, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sendsPath, 0o600) })
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "agy"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if strings.Contains(errb.String(), "not proven delivered") {
		t.Errorf("stderr falsely said not proven delivered:\n%s", errb.String())
	}
	for _, want := range []string{"WAS delivered", "row is missing", "do not run horde send again"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, errb.String())
		}
	}
}

func TestLaunchAgyStripsAgentDeckProfileEnv(t *testing.T) {
	f, _, task, _ := agyRepo(t, "")
	t.Setenv("AGENTDECK_PROFILE", "ghost")
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "agy"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	assertNoProfileEnv(t, filepath.Join(f.dir, "envlog"),
		"-p personal list --json",
		"-p personal session current --json",
		"-p personal launch -c antigravity ",
	)
}

// A queued agy launch is unchanged: prints the lead's resend line and leaves transition records off.
func TestLaunchAgyQueued(t *testing.T) {
	f, _, task, _ := agyRepo(t, "")
	t.Setenv("FAKE_QUEUED", "1")
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "agy"}, &out, &errb); code != 0 ||
		!strings.Contains(out.String(), "launch: queued; agent-deck starts it without its message: when it starts, run horde send "+task+" launch.txt") {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	var rec map[string]string
	readJSON(t, filepath.Join(task, "launch.json"), &rec)
	if rec["harness"] != "agy" || rec["model"] != "gemini-4-neon-high" || rec["session"] != "new-1" || rec["title"] != "T1" {
		t.Errorf("launch.json = %v", rec)
	}
	if n := f.notifyCalls(); n != 0 {
		t.Errorf("set-transition-notify on for a queued agy launch: %q", f.calls())
	}
}
