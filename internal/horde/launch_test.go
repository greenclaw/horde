package horde

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

const launchBrief = `# Task T1: x
Base: main @ BASE

## Run config
Mode: session
Methodology: dev
Model: sonnet          Effort: medium

## Stage owners
Implement: executor
Package review:     none

## Done when
- Behaviour: it works
`

// launchRepo is a main checkout with .horde/tasks/T1/brief.md; the brief is edited by the caller's replacements.
func launchRepo(t *testing.T, replace ...string) (f *beckFake, main, task string) {
	t.Helper()
	f = newBeckFake(t)
	main = beckRepo(t, beckOn)
	task = filepath.Join(main, ".horde", "tasks", "T1")
	if err := os.MkdirAll(task, 0o755); err != nil {
		t.Fatal(err)
	}
	brief := strings.Replace(launchBrief, "BASE", testkit.Git(t, main, "rev-parse", "--short", "HEAD~1"), 1)
	for i := 0; i+1 < len(replace); i += 2 {
		if !strings.Contains(brief, replace[i]) {
			t.Fatalf("brief has no %q", replace[i])
		}
		brief = strings.Replace(brief, replace[i], replace[i+1], 1)
	}
	testkit.Write(t, filepath.Join(task, "brief.md"), brief)
	testkit.Write(t, filepath.Join(f.dir, "current.json"), `{"id":"beck-1","group":"g","profile":"personal"}`)
	oldLimit, oldEvery := launchProofLimit, launchProofEvery
	launchProofLimit, launchProofEvery = 150*time.Millisecond, 15*time.Millisecond
	t.Cleanup(func() { launchProofLimit, launchProofEvery = oldLimit, oldEvery })
	// in front of the beck fake: a launch adds the worktree on the branch, as agent-deck does, and prints its JSON;
	// FAKE_NOWT=1 creates no worktree; FAKE_LISTFAIL=1 fails agent-deck list;
	// FAKE_QUEUED=1 refuses -startup-query (full group) or adds status queued for agy; FAKE_RAW_QUEUED=1 answers status queued with exit 0 even for -startup-query; FAKE_PENDING=1 adds message_pending true;
	// FAKE_NOPATH=1 prints JSON with no worktree path; FAKE_ODD=1 prints a line before JSON with no id and a relative path; FAKE_MOVE=1 commits on the branch once the worktree is there;
	// FAKE_NOTIFYFAIL=1 fails session set-transition-notify; FAKE_BRANCH is the branch agent-deck takes (feature/task/T1 without it);
	// FAKE_TR_MODE controls the claude/kimi transcript: "" writes the startup query line, "empty" writes an empty file,
	// "missing_id" omits transcript_path and claude_session_id, "unreadable" points transcript_path at a directory,
	// "claude_id" omits transcript_path and writes the file under CLAUDE_CONFIG_DIR/projects/-x/cid-1.jsonl;
	// a "session send" keeps its stdin in sent.txt and answers send.json with exit send.exit; a launch of -c antigravity lists the session as agent-deck does
	bin := filepath.Join(f.dir, "front")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	beck, err := exec.LookPath("agent-deck")
	if err != nil {
		t.Fatal(err)
	}
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), "#!/bin/sh\n"+
		"c=$1; [ \"$1\" = -p ] && c=$3\n"+
		"[ \"$c\" = list ] && [ -n \"$FAKE_LISTFAIL\" ] && { echo 'list broke' >&2; exit 1; }\n"+
		"case \" $* \" in *\" set-transition-notify \"*) [ -z \"$FAKE_NOTIFYFAIL\" ] || { "+beck+" \"$@\"; echo 'notify broke' >&2; exit 1; } ;; esac\n"+
		"case \" $* \" in *\" session send \"*) "+beck+" \"$@\" </dev/null >/dev/null; cat > \"$FAKE/sent.txt\"; cat \"$FAKE/send.json\"; exit \"$(cat \"$FAKE/send.exit\")\" ;; esac\n"+
		"[ \"$c\" = launch ] && [ -z \"$FAKE_HANG\" ] || exec "+beck+" \"$@\"\n"+
		"if [ -n \"$FAKE_QUEUED\" ]; then\n"+
		"  if [ -n \"$FAKE_QUEUED_WT\" ]; then for a; do m=$a; done; b=${FAKE_BRANCH:-feature/task/T1}; git -C \"$m\" worktree add -q \"$m/.worktrees/$(printf %s \"$b\" | tr / -)\" \"$b\" || exit 1; fi\n"+
		"  case \" $* \" in *\" -startup-query \"*) echo 'startup query cannot be queued; retry when group capacity is available' >&2; exit 1 ;; esac\n"+
		"fi\n"+
		beck+" \"$@\" >/dev/null || exit 1\n"+
		"for a; do m=$a; done; b=${FAKE_BRANCH:-feature/task/T1}; wt=$m/.worktrees/$(printf %s \"$b\" | tr / -)\n"+
		"[ -n \"$FAKE_NOWT\" ] || git -C \"$m\" worktree add -q \"$wt\" \"$b\" || exit 1\n"+
		"sq=''\n"+
		"prev=''\n"+
		"for a; do [ \"$prev\" = -startup-query ] && sq=$a; prev=$a; done\n"+
		"case \" $* \" in\n"+
		"  *\" -c antigravity \"*) cp \"$HOME/.gemini/antigravity-cli/settings.json\" \"$FAKE/settings-at-launch.json\"; printf '[{\"id\":\"new-1\",\"title\":\"T1\",\"path\":\"%s\",\"profile\":\"personal\"}]' \"$wt\" > \"$FAKE/sessions.json\"\n"+
		"    echo '[{\"id\":\"new-1\",\"tool\":\"antigravity\",\"status\":\"waiting\",\"status_source\":\"live\",\"tmux_session\":\"tm-1\"}]' > \"$FAKE/rows.json\" ;;\n"+
		"  *) FAKE_SQ=\"$sq\" FAKE_ROW_ID=\"${FAKE_ODD:+real-1}\" python3 -c '\n"+
		"import json, os\n"+
		"fake = os.environ[\"FAKE\"]\n"+
		"sq = os.environ.get(\"FAKE_SQ\", \"\")\n"+
		"mode = os.environ.get(\"FAKE_TR_MODE\", \"\")\n"+
		"rid = os.environ.get(\"FAKE_ROW_ID\") or \"new-1\"\n"+
		"row = {\"id\": rid, \"title\": \"T1\", \"tool\": \"claude\", \"status\": \"waiting\", \"status_source\": \"live\", \"tmux_session\": \"tm-1\"}\n"+
		"msg = json.dumps({\"type\": \"user\", \"isSidechain\": False, \"message\": {\"role\": \"user\", \"content\": sq}}) + \"\\n\"\n"+
		"if mode == \"missing_id\":\n"+
		"    pass\n"+
		"elif mode == \"unreadable\":\n"+
		"    d = os.path.join(fake, \"tr-dir\")\n"+
		"    os.makedirs(d, exist_ok=True)\n"+
		"    row[\"transcript_path\"] = d\n"+
		"elif mode == \"claude_id\":\n"+
		"    cfg = os.environ.get(\"CLAUDE_CONFIG_DIR\") or os.path.join(os.environ[\"HOME\"], \".claude\")\n"+
		"    p = os.path.join(cfg, \"projects\", \"-x\", \"cid-1.jsonl\")\n"+
		"    os.makedirs(os.path.dirname(p), exist_ok=True)\n"+
		"    open(p, \"w\").write(msg)\n"+
		"    row[\"claude_session_id\"] = \"cid-1\"\n"+
		"else:\n"+
		"    p = os.path.join(fake, \"tr.jsonl\")\n"+
		"    open(p, \"w\").write(\"\" if mode == \"empty\" else msg)\n"+
		"    row[\"transcript_path\"] = p\n"+
		"rows = json.load(open(os.path.join(fake, \"rows.json\")))\n"+
		"rows.append(row)\n"+
		"json.dump(rows, open(os.path.join(fake, \"rows.json\"), \"w\"))\n"+
		"' || exit 1 ;;\n"+
		"esac\n"+
		"[ -z \"$FAKE_MOVE\" ] || git -C \"$wt\" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m moved || exit 1\n"+
		"[ -z \"$FAKE_NOPATH\" ] || { echo '{\"id\":\"new-1\"}'; exit 0; }\n"+
		"[ -z \"$FAKE_RAW_QUEUED\" ] || { printf '{\"id\":\"new-1\",\"status\":\"queued\",\"message_pending\":false,\"worktree_branch\":\"%s\",\"worktree_path\":\"%s\"}\\n' \"$b\" \"$wt\"; exit 0; }\n"+
		"[ -z \"$FAKE_QUEUED$FAKE_PENDING\" ] || { printf '{\"id\":\"new-1\",\"status\":\"%s\",\"message_pending\":%s,\"worktree_branch\":\"%s\",\"worktree_path\":\"%s\"}\\n' \"${FAKE_QUEUED:+queued}${FAKE_PENDING:+started}\" \"${FAKE_PENDING:+true}${FAKE_QUEUED:+false}\" \"$b\" \"$wt\"; exit 0; }\n"+
		"[ -z \"$FAKE_ODD\" ] || { echo 'a note first'; echo '{\"worktree_branch\":\"feature/task/T1\",\"worktree_path\":\".worktrees/feature-task-T1\"}'; exit 0; }\n"+
		"printf '{\"id\":\"new-1\",\"worktree_branch\":\"%s\",\"worktree_path\":\"%s\"}\\n' \"$b\" \"$wt\"\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return f, main, task
}

func TestLaunchArgv(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		model string
		wrap  string
		eff   string
	}{
		{"claude takes model and effort from the brief", []string{"--harness", "claude"}, "sonnet", "", "medium"},
		{"claude flags win", []string{"--harness=claude", "--model", "haiku", "--effort", "low"}, "haiku", "", "low"},
		{"kimi", []string{"--harness", "kimi"}, "k3-256k", "kimi-k3-env", "medium"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, main, task := launchRepo(t)
			var out, errb bytes.Buffer
			if code := run(append([]string{"launch", task}, c.args...), &out, &errb); code != 0 {
				t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
			}
			wantLine := "Task T1: implement. Brief: " + filepath.Join(task, "brief.md")
			want := []string{"launch", "-c", "claude", "-t", "T1", "-w", "task/T1", "-location", "subdirectory",
				"-startup-query", wantLine}
			if c.wrap != "" {
				want = append(want, "-wrapper", filepath.Join(f.home, ".local", "bin", c.wrap)+" {command}")
			}
			want = append(want, "-model", c.model, "-effort", c.eff, "-no-transition-notify", "-json", main)
			calls := f.changes()
			if len(calls) != 1 || !reflect.DeepEqual(calls[0], want) {
				t.Errorf("calls = %q\nwant %q", calls, want)
			}
			wantHarness := "claude"
			if c.wrap == "kimi-k3-env" {
				wantHarness = "kimi"
			}
			if wantOK := "launch: ok (" + wantHarness + " on " + c.model + ", effort " + c.eff + ", task line delivered)"; !strings.Contains(out.String(), wantOK) {
				t.Errorf("stdout lacks %q:\n%s", wantOK, out.String())
			}
			if got := f.notifyAfter(t, "launch"); got != 1 {
				t.Errorf("set-transition-notify on after the launch: %d calls, want 1: %q", got, f.calls())
			}
			if got, want := testkit.Read(t, filepath.Join(task, "launch.txt")), wantLine+"\n"; got != want {
				t.Errorf("launch.txt = %q, want %q", got, want)
			}
			var rec map[string]string
			readJSON(t, filepath.Join(task, "launch.json"), &rec)
			if rec["harness"] != wantHarness || rec["model"] != c.model || rec["session"] != "new-1" || rec["title"] != "T1" || rec["profile"] != "personal" {
				t.Errorf("launch.json = %v", rec)
			}
			if _, err := time.Parse(time.RFC3339, rec["ts"]); err != nil {
				t.Errorf("launch.json ts %q: %v", rec["ts"], err)
			}
		})
	}
}

// Outside an agent-deck session, with no session in the repository: agent-deck's only profile is taken and named.
func TestLaunchTakesTheOnlyProfile(t *testing.T) {
	for _, c := range []struct {
		name, profiles, want string
	}{
		{"one", `[{"name":"default"}]`, "default"},
		{"two", `[{"name":"default"},{"name":"work"}]`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _, task := launchRepo(t)
			if err := os.Remove(filepath.Join(f.dir, "current.json")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENTDECK_PROFILE", "")
			t.Setenv("FAKE_PROFILES", c.profiles)
			var out, errb bytes.Buffer
			code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
			if c.want == "" {
				if code != 1 || len(f.changes()) != 0 || !strings.Contains(errb.String(), "pass --profile <name>") {
					t.Errorf("exit %d, launches %q: %s%s", code, f.changes(), out.String(), errb.String())
				}
				return
			}
			if code != 0 {
				t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
			}
			everyCallNames(t, f, c.want)
			if !strings.Contains(errb.String(), "agent-deck has one profile, "+c.want) {
				t.Errorf("the profile is not named: %s", errb.String())
			}
		})
	}
}

func TestLaunchTimeoutNamesWhatMayRemain(t *testing.T) {
	for _, c := range []struct{ hang, branch string }{
		{"1", "feature/task/T1"},   // nothing printed before the kill: the name horde created
		{"json", "prefix/task/T1"}, // agent-deck printed worktree_branch before it hung
	} {
		t.Run(c.hang, func(t *testing.T) {
			_, main, task := launchRepo(t)
			t.Setenv("FAKE_HANG", c.hang)
			old := launchTimeout
			launchTimeout = 3 * time.Second // a busy machine must reach the hang, after which agent-deck says nothing more
			defer func() { launchTimeout = old }()
			var out, errb bytes.Buffer
			code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
			// the refusal path: stderr and exit 1, like every other launch error
			for _, want := range []string{"launch: refused", "timed out", "session T1", "branch " + c.branch, "agent-deck -p personal remove T1", "git -C " + main + " worktree remove", "git -C " + main + " branch -D feature/task/T1"} {
				if !strings.Contains(errb.String(), want) {
					t.Errorf("stderr lacks %q:\n%s", want, errb.String())
				}
			}
			if code != 1 || strings.Contains(out.String(), "refused") {
				t.Errorf("exit %d, stdout %q", code, out.String())
			}
			var rec map[string]string
			readJSON(t, filepath.Join(task, "launch.json"), &rec)
			if rec["harness"] != "claude" || rec["session"] != "T1" {
				t.Errorf("launch.json on timeout = %v", rec)
			}
		})
	}
}

func TestLaunchNamesTheParentOfASubSession(t *testing.T) {
	f, main, task := launchRepo(t)
	testkit.Write(t, filepath.Join(f.dir, "current.json"), `{"id":"beck-1","parent_session_id":"top-1","profile":"personal"}`)
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	calls := f.changes()
	if len(calls) != 1 || !reflect.DeepEqual(calls[0][len(calls[0])-3:], []string{"-parent", "top-1", main}) {
		t.Errorf("calls = %q", calls)
	}
}

func TestLaunchRefusals(t *testing.T) {
	cases := []struct {
		name    string
		replace []string
		args    []string
		want    string
		code    int
	}{
		{"subagent mode", []string{"Mode: session", "Mode: subagent"}, nil, "Mode must be session", 1},
		{"methodology unchosen", []string{"Methodology: dev", "Methodology: dev | ultra-dev"}, nil, "Methodology", 1},
		{"no stage owners", []string{"## Stage owners", "## Owners"}, nil, "Stage owners", 1},
		{"no done when", []string{"## Done when", "## Checks"}, nil, "Done when", 1},
		{"alternative left in Run config", []string{"Mode: session", "Mode: session\nCommit: own branch | none"}, nil, "alternatives for Commit", 1},
		{"alternative left in Stage owners", []string{"## Stage owners", "## Stage owners\nFact-check: lead | executor"}, nil, "alternatives for Fact-check", 1},
		{"model alternatives", []string{"Model: sonnet          Effort: medium", "Model: sonnet | opus     Effort: low | high"}, nil, "no model", 1},
		{"kimi other model", nil, []string{"--model", "opus", "--harness", "kimi"}, "k3-256k", 1},
		{"unknown harness", nil, []string{"--harness", "codex"}, "launch: refused harness \"codex\": only claude, kimi and agy", 1},
		{"no harness", nil, []string{"--model", "opus"}, "usage", 64},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, _, task := launchRepo(t, c.replace...)
			args := c.args
			if args == nil {
				args = []string{"--harness", "claude"}
			}
			var out, errb bytes.Buffer
			if code := run(append([]string{"launch", task}, args...), &out, &errb); code != c.code || !strings.Contains(out.String()+errb.String(), c.want) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
			if _, err := os.Stat(filepath.Join(task, "launch.json")); err == nil {
				t.Error("launch.json written after a refused launch")
			}
		})
	}
}

func TestLaunchRefusesAnEndedTask(t *testing.T) {
	for name, c := range map[string]struct{ file, body, want string }{
		"closed":  {"closed.json", `{"Reason":"superseded"}`, "task T1 already ended (closed superseded, closed.json); write the new brief under a new task id"},
		"shipped": {"ship.json", `{"ok":true,"pr":7}`, "task T1 already ended (shipped pr:#7, ship.json)"},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, task := launchRepo(t)
			testkit.Write(t, filepath.Join(task, c.file), c.body)
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), c.want) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
		})
	}
}

func TestLaunchNotEndedStaysAllowed(t *testing.T) {
	for name, body := range map[string]string{"failed ship": `{"ok":false}`, "unreadable ship": "not json"} {
		t.Run(name, func(t *testing.T) {
			f, _, task := launchRepo(t)
			testkit.Write(t, filepath.Join(task, "ship.json"), body)
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if len(f.changes()) == 0 {
				t.Error("agent-deck was not launched")
			}
		})
	}
}

func TestLaunchClosedWithoutReason(t *testing.T) {
	_, _, task := launchRepo(t)
	testkit.Write(t, filepath.Join(task, "closed.json"), "{}")
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "already ended (closed, closed.json)") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

func TestLaunchRefusesWithoutAValidBrief(t *testing.T) {
	f, main, task := launchRepo(t)
	var out, errb bytes.Buffer
	brief := testkit.Read(t, filepath.Join(task, "brief.md"))
	if err := os.Remove(filepath.Join(task, "brief.md")); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "refused") {
		t.Errorf("no brief: exit %d: %s", code, out.String())
	}
	if code := run([]string{"launch", "NOPE", "--harness", "claude"}, &out, &errb); code != 1 { // an id with no task directory
		t.Errorf("unknown task: exit %d", code)
	}
	testkit.Write(t, filepath.Join(task, "brief.md"), brief)
	for _, name := range []string{"report.json", "stop-check.json"} {
		testkit.Write(t, filepath.Join(task, name), "{}")
		if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), name) {
			t.Errorf("%s present: exit %d: %s", name, code, out.String())
		}
		os.Remove(filepath.Join(task, name))
	}
	testkit.Write(t, filepath.Join(task, "launch.txt"), "Task T2: implement. Brief: elsewhere\n")
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "launch form") {
		t.Errorf("bad launch.txt: exit %d: %s", code, out.String())
	}
	other := filepath.Join(t.TempDir(), "T9")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(other, "brief.md"), brief)
	if code := run([]string{"launch", other, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), ".horde/tasks") {
		t.Errorf("task dir outside .horde/tasks: exit %d: %s", code, out.String())
	}
	_ = main
	if ch := f.changes(); len(ch) != 0 {
		t.Errorf("agent-deck launched: %q", ch)
	}
}

// setBase rewrites the brief's Base line.
func setBase(t *testing.T, task, line string) {
	t.Helper()
	p := filepath.Join(task, "brief.md")
	b := testkit.Read(t, p)
	i := strings.Index(b, "Base: ")
	j := i + strings.Index(b[i:], "\n")
	testkit.Write(t, p, b[:i]+line+b[j:])
}

func TestLaunchStartsTheBranchAtBase(t *testing.T) {
	f, main, task := launchRepo(t) // Base is HEAD~1, not the default branch head
	base := testkit.Git(t, main, "rev-parse", "HEAD~1")
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if len(f.changes()) != 1 {
		t.Errorf("calls = %q", f.changes())
	}
	if got := testkit.Git(t, filepath.Join(main, ".worktrees", "feature-task-T1"), "rev-parse", "HEAD"); got != base {
		t.Errorf("worktree HEAD %s, want Base %s", got, base)
	}
	// a branch already on Base, one commit ahead, is used as it is
	f, main, task = launchRepo(t)
	testkit.Git(t, main, "branch", "feature/task/T1", "HEAD")
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if got, want := testkit.Git(t, filepath.Join(main, ".worktrees", "feature-task-T1"), "rev-parse", "HEAD"), testkit.Git(t, main, "rev-parse", "HEAD"); got != want {
		t.Errorf("worktree HEAD %s, want the branch tip %s", got, want)
	}
}

func TestLaunchRefusesABadBase(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, main, task string)
		want  string
	}{
		{"no Base line", func(t *testing.T, main, task string) { setBase(t, task, "Ticket: none") }, "brief has no Base commit"},
		{"unknown Base", func(t *testing.T, main, task string) { setBase(t, task, "Base: main @ deadbee") }, "brief Base deadbee is not a commit here"},
		{"branch not on Base", func(t *testing.T, main, task string) {
			setBase(t, task, "Base: main @ "+testkit.Git(t, main, "rev-parse", "HEAD"))
			testkit.Git(t, main, "branch", "feature/task/T1", "HEAD~1")
		}, "branch feature/task/T1 exists at "},
		{"stale worktree entry", func(t *testing.T, main, task string) {
			gone := filepath.Join(t.TempDir(), "gone")
			testkit.Git(t, main, "worktree", "add", "-q", gone, "-b", "feature/task/T1", "HEAD~1")
			if err := os.RemoveAll(gone); err != nil {
				t.Fatal(err)
			}
		}, "worktree prune"},
		{"branch checked out", func(t *testing.T, main, task string) {
			testkit.Git(t, main, "worktree", "add", "-q", filepath.Join(t.TempDir(), "other"), "-b", "feature/task/T1", "HEAD~1")
		}, "branch feature/task/T1 is checked out in worktree "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, main, task := launchRepo(t)
			c.setup(t, main, task)
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), c.want) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
			if _, err := os.Stat(filepath.Join(task, "launch.txt")); err == nil {
				t.Error("launch.txt written before the refusal")
			}
		})
	}
}

func TestLaunchRecordReplacesAndWarnsOnFailure(t *testing.T) {
	t.Run("replaces existing file", func(t *testing.T) {
		_, _, task := launchRepo(t)
		testkit.Write(t, filepath.Join(task, "launch.json"), `{"harness":"agy","model":"old","session":"old-1","title":"T1","profile":"personal","ts":"2026-01-01T00:00:00Z"}`)
		var out, errb bytes.Buffer
		if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
		}
		var rec map[string]string
		readJSON(t, filepath.Join(task, "launch.json"), &rec)
		if rec["harness"] != "claude" || rec["model"] != "sonnet" || rec["session"] != "new-1" {
			t.Errorf("launch.json = %v", rec)
		}
	})
	t.Run("write failure warns and keeps exit code", func(t *testing.T) {
		_, _, task := launchRepo(t)
		if err := os.Mkdir(filepath.Join(task, "launch.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		var out, errb bytes.Buffer
		if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "launch: ok") {
			t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
		}
		if !strings.Contains(errb.String(), "launch: warning: launch.json not written:") {
			t.Errorf("stderr %q", errb.String())
		}
	})
	t.Run("write failure with stale file warns about stale launch.json", func(t *testing.T) {
		_, _, task := launchRepo(t)
		testkit.Write(t, filepath.Join(task, "launch.txt"), "Task T1: implement. Brief: "+filepath.Join(task, "brief.md")+"\n")
		testkit.Write(t, filepath.Join(task, "launch.json"), `{"harness":"agy","model":"old","session":"old-1","title":"T1","profile":"personal","ts":"2026-01-01T00:00:00Z"}`)
		if err := os.Chmod(task, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(task, 0o755) })
		var out, errb bytes.Buffer
		if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "launch: ok") {
			t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
		}
		if !strings.Contains(errb.String(), "launch: warning: launch.json not written:") || !strings.Contains(errb.String(), "stale launch.json not removed:") {
			t.Errorf("stderr %q", errb.String())
		}
	})
}

func TestLaunchHeadMismatchIsLoud(t *testing.T) {
	_, main, task := launchRepo(t)
	t.Setenv("FAKE_MOVE", "1")
	var out, errb bytes.Buffer
	code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
	for _, want := range []string{"MISMATCH", "session new-1", "agent-deck -p personal remove new-1", "worktree remove " + filepath.Join(main, ".worktrees", "feature-task-T1"), "branch -D feature/task/T1"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, errb.String())
		}
	}
	if code != 1 || strings.Contains(out.String(), "launch: ok") {
		t.Errorf("exit %d, stdout %q", code, out.String())
	}
	var rec map[string]string
	readJSON(t, filepath.Join(task, "launch.json"), &rec)
	if rec["harness"] != "claude" || rec["session"] != "new-1" {
		t.Errorf("launch.json not written before HEAD check: %v", rec)
	}
}

func TestLaunchReadsOddLaunchOutput(t *testing.T) {
	_, _, task := launchRepo(t)
	t.Setenv("FAKE_ODD", "1")
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	t.Setenv("FAKE_ODD", "")
	_, _, task = launchRepo(t)
	t.Setenv("FAKE_MOVE", "1")
	errb.Reset()
	t.Setenv("FAKE_ODD", "1")
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "agent-deck -p personal remove T1;") {
		t.Errorf("no id in the JSON: the cleanup must name the title; exit %d: %s", code, errb.String())
	}
}

func TestWorktreeBranchPrefix(t *testing.T) {
	f := newBeckFake(t)
	if got, err := worktreeBranchPrefix("personal"); got != "feature/" || err != nil {
		t.Errorf("no config: %q %v", got, err)
	}
	for body, want := range map[string]string{
		"[worktree]\n# branch_prefix = \"off/\"\n":                                              "feature/",
		"[fork]\nbranch_prefix = \"f/\"\n[worktree]\n  auto_cleanup = false\n":                  "feature/",
		"[worktree]\n  branch_prefix = \"me/\"\n":                                               "me/",
		"[worktree]\nbranch_prefix = \"\"\n":                                                    "",
		"[worktree] # agent-deck worktrees\nbranch_prefix = 'me/' # mine\n":                     "me/",
		"[\"worktree\"]\nbranch_prefix = \"me/\"\n":                                             "me/",
		"[Worktree]\nbranch_prefix = \"me/\"\n":                                                 "me/",
		"[worktree]\nauto_cleanup = false # branch_prefix = \"no/\"\nbranch_prefix = \"me/\"\n": "me/",
		"[worktree]\nold_branch_prefix = \"no/\"\npath_template = \"branch_prefix = x\"\n":      "feature/",
		"fork = { branch_prefix = \"f/\" }\n[other]\nbranch_prefix = \"no/\"\n":                 "feature/",
		"bad = [worktree]\n[worktree]\nbranch_prefix = 'lit/'\n":                                "lit/",
	} {
		f.config(body)
		if got, err := worktreeBranchPrefix("personal"); got != want || err != nil {
			t.Errorf("%q: got %q %v, want %q", body, got, err, want)
		}
	}
	testkit.Write(t, filepath.Join(f.dir, "config.json"), "a note first\n{\"path\":\""+filepath.Join(f.dir, "config.toml")+"\"}\n")
	f.config("[worktree]\nbranch_prefix = 'me/'\n")
	if got, err := worktreeBranchPrefix("personal"); got != "me/" || err != nil {
		t.Errorf("a note before the JSON: %q %v", got, err)
	}
	for _, line := range []string{"branch_prefix = \"a\\\\b/\"", "branch_prefix = me/", "branch_prefix = '''x/'''"} {
		f.config("[worktree]\n" + line + "\n")
		if _, err := worktreeBranchPrefix("personal"); err == nil || !strings.Contains(err.Error(), line) {
			t.Errorf("%q: err %v", line, err)
		}
	}
}

// The prefix comes from the file agent-deck names, not from ~/.agent-deck/config.toml, and a branch that already starts
// with it stays as it is, as in agent-deck (probed 2026-12-21, v1.16.46: branch_prefix "task/", "t" and "task/T" give
// task/T1). The fake takes the branch want names: another one of horde's fails the launch.
func TestLaunchBranchTakesAgentDecksPrefix(t *testing.T) {
	for prefix, want := range map[string]string{"me/": "me/task/T1", "": "task/T1", "task/": "task/T1", "t": "task/T1", "task/T": "task/T1", "feature/": "feature/task/T1"} {
		t.Run(prefix, func(t *testing.T) {
			f, main, task := launchRepo(t)
			if err := os.MkdirAll(filepath.Join(f.home, ".agent-deck"), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(f.home, ".agent-deck", "config.toml"), "[worktree]\nbranch_prefix = \"legacy/\"\n")
			f.config("[worktree]\nbranch_prefix = \"" + prefix + "\"\n")
			t.Setenv("FAKE_BRANCH", want)
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if b := testkit.Git(t, main, "branch", "--list", "--format=%(refname:short)", "*task/T1"); b != want {
				t.Errorf("branch %q, want %q: %s", b, want, errb.String())
			}
			if ch := f.changes(); len(ch) != 1 || !strings.Contains(strings.Join(ch[0], " "), "-w task/T1 ") {
				t.Errorf("calls %q", ch)
			}
		})
	}
}

// Each of these forms but the last sets branch_prefix "me/" (the first four probed 2026-12-21 with agent-deck v1.16.46); horde reads
// only the plain one, so it must refuse them, not take the default.
func TestWorktreeBranchPrefixRefusesOtherTOMLForms(t *testing.T) {
	f := newBeckFake(t)
	for _, body := range []string{
		"worktree.branch_prefix = \"me/\"\n",
		"worktree = { branch_prefix = \"me/\" }\n",
		"[worktree]\n\"branch_prefix\" = \"me/\"\n",
		"[worktree]\nBranch_Prefix = \"me/\"\n",
		"worktree = { auto_cleanup = false, \"branch_prefix\" = \"me/\" }\n",
		"worktree = { path_template = \"a#b\", branch_prefix = \"me/\" }\n",
		"worktree = { auto_cleanup = false } # branch_prefix = \"no/\"\n", // unset, but refused: the accepted false refusal
	} {
		f.config(body)
		if got, err := worktreeBranchPrefix("personal"); err == nil || !strings.Contains(err.Error(), "cannot read agent-deck's branch prefix") {
			t.Errorf("%q: got %q %v", body, got, err)
		}
	}
}

func TestLaunchRefusesAnUnreadableBranchPrefix(t *testing.T) {
	const call = "agent-deck -p personal config get theme --json"
	for name, c := range map[string]struct {
		setup func(f *beckFake)
		want  string
	}{
		"line":       {func(f *beckFake) { f.config("[worktree]\nbranch_prefix = me/\n") }, "branch_prefix = me/"},
		"call fails": {func(f *beckFake) { f.t.Setenv("FAKE_CONFIGFAIL", "1") }, call},
		"not JSON":   {func(f *beckFake) { testkit.Write(f.t, filepath.Join(f.dir, "config.json"), "theme = dark\n") }, call},
		"no path":    {func(f *beckFake) { testkit.Write(f.t, filepath.Join(f.dir, "config.json"), "{\"key\":\"theme\"}\n") }, call},
		"relative path": {func(f *beckFake) {
			testkit.Write(f.t, filepath.Join(f.dir, "config.json"), "{\"path\":\"config.toml\"}\n")
		}, call},
		"unreadable file": {func(f *beckFake) { // a directory: unreadable for root too
			if err := os.Mkdir(filepath.Join(f.dir, "config.toml"), 0o755); err != nil {
				f.t.Fatal(err)
			}
		}, "config.toml"},
	} {
		t.Run(name, func(t *testing.T) {
			f, main, task := launchRepo(t)
			c.setup(f)
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), c.want) {
				t.Errorf("exit %d, want %q: %s%s", code, c.want, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
			if b := testkit.Git(t, main, "branch", "--list", "*task/T1"); b != "" {
				t.Errorf("branch created: %q", b)
			}
		})
	}
}

func TestLaunchWithoutWorktreePathNamesTheList(t *testing.T) {
	_, main, task := launchRepo(t)
	t.Setenv("FAKE_NOPATH", "1")
	var out, errb bytes.Buffer
	code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
	for _, want := range []string{"MISMATCH", "agent-deck -p personal remove new-1", "git -C " + main + " worktree list; git -C " + main + " worktree remove <that worktree>", "branch -D feature/task/T1"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, errb.String())
		}
	}
	if code != 1 || strings.Contains(errb.String(), "worktree remove ;") {
		t.Errorf("exit %d: %s", code, errb.String())
	}
}

func TestLaunchDuplicateSessionMarksOwnerNoteForDispatcher(t *testing.T) {
	f, main, task := launchRepo(t)
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"x-2","title":"T1","status":"waiting"}]`)
	t.Setenv(beckRepoEnv, main)
	var out, errb bytes.Buffer
	code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
	want := "launch: refused session T1 exists (state waiting): agent-deck -p personal session stop x-2; agent-deck -p personal remove x-2 (a dispatcher cannot run this: ask the owner to run it)"
	if code != 1 || !strings.Contains(errb.String(), want) {
		t.Fatalf("exit %d: want %q\ngot: %s%s", code, want, out.String(), errb.String())
	}
}

func TestLaunchCleanupNoteAtEndAndCustomBranchPrefix(t *testing.T) {
	f, main, task := launchRepo(t)
	f.config("[worktree]\nbranch_prefix = \"me/\"\n")
	t.Setenv("FAKE_BRANCH", "me/task/T1")
	t.Setenv("FAKE_TR_MODE", "empty")
	t.Setenv(beckRepoEnv, main)
	var out, errb bytes.Buffer
	code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
	got := errb.String()
	const note = " (a dispatcher cannot run this: ask the owner to run it)"
	if code != 1 {
		t.Fatalf("exit %d: %s%s", code, out.String(), got)
	}
	// F3: non-standard branch_prefix falls back to session output with ownerNote.
	wantLook := "look at it (agent-deck -p personal session output new-1" + note + ")"
	if !strings.Contains(got, wantLook) {
		t.Errorf("want %q in stderr:\n%s", wantLook, got)
	}
	// F1: cleanup chain puts one ownerNote after branch -D, never before it.
	branchIdx := strings.Index(got, "branch -D me/task/T1")
	chainEnd := strings.Index(got, ") and launch again")
	if branchIdx < 0 || chainEnd < branchIdx {
		t.Fatalf("missing cleanup chain in stderr:\n%s", got)
	}
	chain := got[strings.Index(got, "(agent-deck -p personal session stop new-1"):chainEnd]
	if strings.Count(chain, note) != 1 || !strings.HasSuffix(chain, note) {
		t.Errorf("cleanup chain must end with exactly one ownerNote:\n%s", chain)
	}
}

func TestLaunchRefusesAnExistingSessionTitle(t *testing.T) {
	for _, state := range []string{"running", "waiting", "idle", "stopped", "error", "archived"} {
		t.Run(state, func(t *testing.T) {
			f, main, task := launchRepo(t)
			testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"x-1","title":"T10","status":"idle"},{"id":"x-2","title":"T1","status":"`+state+`"}]`)
			var out, errb bytes.Buffer
			want := "launch: refused session T1 exists (state " + state + "): agent-deck -p personal session stop x-2; agent-deck -p personal remove x-2"
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), want) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
			if b := testkit.Git(t, main, "branch", "--list", "*task/T1"); b != "" {
				t.Errorf("branch created: %q", b)
			}
		})
	}
	// a title that only contains the id is another session
	f, _, task := launchRepo(t)
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"x-1","title":"T10","status":"idle"},{"id":"x-3","title":"T1 old","status":"error"}]`)
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || len(f.changes()) != 1 {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

func TestLaunchRefusesExistingSessionInAnotherRepo(t *testing.T) {
	for _, c := range []struct {
		name     string
		rows     func(main, other string) (path, json string)
		other    bool
		wantText func(path string) string
	}{
		{
			name: "other repo",
			rows: func(main, other string) (string, string) {
				return other, `[{"id":"x-2","title":"T1","status":"running","path":"` + other + `"}]`
			},
			other: true,
			wantText: func(path string) string {
				return "launch: refused session T1 exists (state running) in " + path + ", not in this repository: leave it alone and give this task another id (rename the task directory and the id in the brief)"
			},
		},
		{
			name: "gone worktree under other repo",
			rows: func(main, other string) (string, string) {
				gone := filepath.Join(other, ".worktrees", "feature-task-T1")
				return gone, `[{"id":"x-2","title":"T1","status":"stopped","path":"` + gone + `"}]`
			},
			other: true,
			wantText: func(path string) string {
				return "launch: refused session T1 exists (state stopped) in " + path + ", not in this repository: leave it alone and give this task another id (rename the task directory and the id in the brief)"
			},
		},
		{
			name: "gone worktree under this repo",
			rows: func(main, other string) (string, string) {
				gone := filepath.Join(main, ".worktrees", "feature-task-T1")
				return gone, `[{"id":"x-2","title":"T1","status":"stopped","path":"` + gone + `"}]`
			},
			wantText: func(string) string {
				return "launch: refused session T1 exists (state stopped): agent-deck -p personal session stop x-2; agent-deck -p personal remove x-2"
			},
		},
		{
			name: "this repo after other repo",
			rows: func(main, other string) (string, string) {
				return main, `[{"id":"x-1","title":"T1","status":"running","path":"` + other + `"},{"id":"x-2","title":"T1","status":"waiting","path":"` + main + `"}]`
			},
			wantText: func(string) string {
				return "launch: refused session T1 exists (state waiting): agent-deck -p personal session stop x-2; agent-deck -p personal remove x-2"
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, main, task := launchRepo(t)
			other, _ := testkit.Repo(t)
			path, rows := c.rows(main, other)
			testkit.Write(t, filepath.Join(f.dir, "rows.json"), rows)
			var out, errb bytes.Buffer
			code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
			got := errb.String()
			want := c.wantText(path)
			if code != 1 || strings.TrimSpace(got) != want {
				t.Errorf("exit %d:\ngot:  %q\nwant: %q", code, got, want)
			}
			if c.other {
				if !strings.Contains(got, path) {
					t.Errorf("stderr lacks path %q:\n%s", path, got)
				}
				for _, bad := range []string{"session stop", "remove T1"} {
					if strings.Contains(got, bad) {
						t.Errorf("stderr holds %q:\n%s", bad, got)
					}
				}
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
			if b := testkit.Git(t, main, "branch", "--list", "*task/T1"); b != "" {
				t.Errorf("branch created: %q", b)
			}
		})
	}
}

func TestLaunchRefusesWhenSessionsCannotBeListed(t *testing.T) {
	for name, env := range map[string][2]string{"failed list": {"FAKE_LISTFAIL", "1"}, "unreadable list": {"", ""}} {
		t.Run(name, func(t *testing.T) {
			f, _, task := launchRepo(t)
			if env[0] != "" {
				t.Setenv(env[0], env[1])
			} else {
				testkit.Write(t, filepath.Join(f.dir, "rows.json"), "not json")
			}
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "cannot list agent-deck sessions: ") {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
		})
	}
}

func TestLaunchRefusesAnExistingWorktree(t *testing.T) {
	cases := map[string]func(t *testing.T, main, wt string) string{
		"worktree on another branch": func(t *testing.T, main, wt string) string {
			testkit.Git(t, main, "worktree", "add", "-q", wt, "-b", "other", "HEAD~1")
			return "worktree " + wt + " exists: git -C " + main + " worktree remove " + wt
		},
		"plain directory": func(t *testing.T, main, wt string) string {
			if err := os.MkdirAll(wt, 0o755); err != nil {
				t.Fatal(err)
			}
			return "worktree path " + wt + " exists"
		},
		"task branch checked out elsewhere": func(t *testing.T, main, _ string) string {
			other := filepath.Join(t.TempDir(), "other")
			testkit.Git(t, main, "worktree", "add", "-q", other, "-b", "feature/task/T1", "HEAD~1")
			other, _ = filepath.EvalSymlinks(other) // git lists the resolved path
			return "branch feature/task/T1 is checked out in worktree " + other + ": git -C " + main + " worktree remove " + other
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f, main, task := launchRepo(t)
			main, _ = filepath.EvalSymlinks(main)
			want := setup(t, main, filepath.Join(main, ".worktrees", "feature-task-T1"))
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), want) {
				t.Errorf("exit %d, want %q: %s%s", code, want, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
		})
	}
}

func TestLaunchIgnoresQueuedAndPendingForClaudeAndKimi(t *testing.T) {
	t.Run("queued without worktree is MISMATCH", func(t *testing.T) {
		_, _, task := launchRepo(t)
		t.Setenv("FAKE_RAW_QUEUED", "1")
		t.Setenv("FAKE_NOWT", "1")
		var out, errb bytes.Buffer
		code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), "MISMATCH") || !strings.Contains(errb.String(), "live with its message") || strings.Contains(out.String(), "launch: queued") {
			t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
		}
	})
	t.Run("queued without transcript line exits 1", func(t *testing.T) {
		f, _, task := launchRepo(t)
		t.Setenv("FAKE_RAW_QUEUED", "1")
		t.Setenv("FAKE_TR_MODE", "empty")
		var out, errb bytes.Buffer
		code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), "its task line is not proven delivered") || strings.Contains(out.String(), "launch: ok") || strings.Contains(out.String(), "launch: queued") {
			t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
		}
		if n := f.notifyCalls(); n != 0 {
			t.Errorf("set-transition-notify called %d times", n)
		}
	})
	t.Run("message_pending without transcript line exits 1", func(t *testing.T) {
		f, _, task := launchRepo(t)
		t.Setenv("FAKE_PENDING", "1")
		t.Setenv("FAKE_TR_MODE", "empty")
		var out, errb bytes.Buffer
		code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), "its task line is not proven delivered") || strings.Contains(out.String(), "launch: ok") || strings.Contains(out.String(), "launch: queued") {
			t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
		}
		if n := f.notifyCalls(); n != 0 {
			t.Errorf("set-transition-notify called %d times", n)
		}
	})
	t.Run("message_pending with moved branch says live with its message", func(t *testing.T) {
		_, _, task := launchRepo(t)
		t.Setenv("FAKE_PENDING", "1")
		t.Setenv("FAKE_MOVE", "1")
		var out, errb bytes.Buffer
		code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), "MISMATCH") || !strings.Contains(errb.String(), "the session is live with its message") ||
			strings.Contains(errb.String(), "queued without its message") {
			t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
		}
	})
	t.Run("queued with transcript line succeeds", func(t *testing.T) {
		f, _, task := launchRepo(t)
		t.Setenv("FAKE_RAW_QUEUED", "1")
		var out, errb bytes.Buffer
		code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
		if code != 0 || !strings.Contains(out.String(), "launch: ok (claude on sonnet, effort medium, task line delivered)") {
			t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
		}
		if n := f.notifyCalls(); n != 1 {
			t.Errorf("set-transition-notify called %d times, want 1", n)
		}
	})
	t.Run("kimi queued without transcript line exits 1", func(t *testing.T) {
		_, _, task := launchRepo(t)
		t.Setenv("FAKE_RAW_QUEUED", "1")
		t.Setenv("FAKE_TR_MODE", "empty")
		var out, errb bytes.Buffer
		code := run([]string{"launch", task, "--harness", "kimi"}, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), "its task line is not proven delivered") || strings.Contains(out.String(), "launch: ok") {
			t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
		}
	})
}

func TestLaunchExistingWorktreeThroughASymlink(t *testing.T) {
	f, main, _ := launchRepo(t)
	main, _ = filepath.EvalSymlinks(main)
	wt := filepath.Join(main, ".worktrees", "feature-task-T1")
	testkit.Git(t, main, "worktree", "add", "-q", wt, "-b", "other", "HEAD~1")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(main, link); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := run([]string{"launch", filepath.Join(link, ".horde", "tasks", "T1"), "--harness", "claude"}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "worktree remove "+wt) || strings.Contains(errb.String(), "not a git worktree") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if ch := f.changes(); len(ch) != 0 {
		t.Errorf("agent-deck launched: %q", ch)
	}
}

func TestLaunchRefusesWhenWorktreesCannotBeListed(t *testing.T) {
	f, main, task := launchRepo(t)
	if err := os.MkdirAll(filepath.Join(main, ".worktrees", "feature-task-T1"), 0o755); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir() // git that fails only on worktree list
	testkit.Executable(t, filepath.Join(bin, "git"), "#!/bin/sh\n"+
		"case \" $* \" in *\" worktree list \"*) echo 'worktree list broke' >&2; exit 1 ;; esac\n"+
		"exec "+git+" \"$@\"\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	var out, errb bytes.Buffer
	code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "cannot list git worktrees: ") || strings.Contains(errb.String(), "trash") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if ch := f.changes(); len(ch) != 0 {
		t.Errorf("agent-deck launched: %q", ch)
	}
}

const (
	critiqueLine   = "Plan critique: lead-done (plan-review-gate run wf_x)"
	critiqueRecord = `{"kind": "workflow", "task": "T1", "run": "wf_x", "verdict": "proceed", "proven": true}`
)

func TestLaunchChecksThePlanCritiqueRecord(t *testing.T) {
	for _, record := range []string{"", critiqueRecord} {
		f, _, task := launchRepo(t, "Implement: executor", "Implement: executor\n"+critiqueLine)
		if record != "" {
			testkit.Write(t, filepath.Join(task, "plan-critique.json"), record)
		}
		var out, errb bytes.Buffer
		code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
		if record != "" {
			if code != 0 || len(f.changes()) != 1 {
				t.Errorf("with the record: exit %d: %s%s", code, out.String(), errb.String())
			}
			continue
		}
		for _, want := range []string{"launch: refused", "plan-critique.json is missing", "horde critique " + task} {
			if !strings.Contains(errb.String(), want) {
				t.Errorf("stderr lacks %q:\n%s", want, errb.String())
			}
		}
		if _, err := os.Lstat(filepath.Join(task, "launch.txt")); code != 1 || len(f.changes()) != 0 || !os.IsNotExist(err) {
			t.Errorf("exit %d, calls %q, launch.txt %v", code, f.changes(), err)
		}
	}
}

func TestLaunchStripsAgentDeckProfileEnv(t *testing.T) {
	f, _, task := launchRepo(t)
	t.Setenv("AGENTDECK_PROFILE", "ghost")
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	assertNoProfileEnv(t, filepath.Join(f.dir, "envlog"),
		"-p personal list --json",
		"-p personal session current --json",
		"-p personal launch ",
	)
}

func TestLaunchWorktreeLineNamesOwnerForDispatcher(t *testing.T) {
	main, wt := testkit.Repo(t)
	const note = "(a dispatcher cannot run this: ask the owner to run it)"
	if got := existingWorktree(main, wt); !strings.Contains(got, "worktree remove "+wt) || strings.Contains(got, note) {
		t.Errorf("without HORDE_BECK_REPO: %s", got)
	}
	t.Setenv(beckRepoEnv, main)
	if got := existingWorktree(main, wt); !strings.Contains(got, "worktree remove "+wt+" "+note) {
		t.Errorf("with HORDE_BECK_REPO: %s", got)
	}
}

// notifyCalls counts the "session set-transition-notify new-1 on" calls; notifyAfter fails unless every one comes
// after the first call whose first word is first.
func (f *beckFake) notifyCalls() int {
	n := 0
	for _, c := range f.calls() {
		if reflect.DeepEqual(c, []string{"session", "set-transition-notify", "new-1", "on"}) {
			n++
		}
	}
	return n
}

func (f *beckFake) notifyAfter(t *testing.T, first ...string) int {
	t.Helper()
	seen := false
	for _, c := range f.calls() {
		if len(c) >= len(first) && reflect.DeepEqual(c[:len(first)], first) {
			seen = true
		}
		if len(c) > 1 && c[1] == "set-transition-notify" && !seen {
			t.Errorf("set-transition-notify before %q: %q", first, f.calls())
		}
	}
	return f.notifyCalls()
}

// The start stays silent: a full-group refusal and a HEAD mismatch never switch transition records on.
func TestLaunchKeepsTransitionRecordsOffUnproven(t *testing.T) {
	for _, env := range []string{"FAKE_QUEUED", "FAKE_MOVE"} {
		t.Run(env, func(t *testing.T) {
			f, _, task := launchRepo(t)
			t.Setenv(env, "1")
			var out, errb bytes.Buffer
			run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
			if n := f.notifyCalls(); n != 0 {
				t.Errorf("set-transition-notify called %d times: %q", n, f.calls())
			}
		})
	}
}

// A failed switch-on is a warning naming the command; the launch still succeeds.
func TestLaunchTransitionNotifyFailureWarns(t *testing.T) {
	f, _, task := launchRepo(t)
	t.Setenv("FAKE_NOTIFYFAIL", "1")
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "launch: ok") {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	want := "launch: warning: transition records stay off for T1: "
	cmd := "; run agent-deck -p personal session set-transition-notify new-1 on\n"
	if !strings.Contains(errb.String(), want) || !strings.Contains(errb.String(), cmd) || f.notifyCalls() != 1 {
		t.Errorf("stderr %q, calls %q", errb.String(), f.calls())
	}
}

func TestLaunchStartupQueryRefusesFullGroupAndDeletesBranch(t *testing.T) {
	f, main, task := launchRepo(t)
	t.Setenv("FAKE_QUEUED", "1")
	var out, errb bytes.Buffer
	code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "the group is full: launch again when a session has ended") {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if b := testkit.Git(t, main, "branch", "--list", "feature/task/T1"); b != "" {
		t.Errorf("branch left behind: %q", b)
	}
	if n := f.notifyCalls(); n != 0 {
		t.Errorf("set-transition-notify called %d times", n)
	}
	t.Run("names worktree when branch deletion fails", func(t *testing.T) {
		f, main, task := launchRepo(t)
		t.Setenv("FAKE_QUEUED", "1")
		t.Setenv("FAKE_QUEUED_WT", "1")
		wt := filepath.Join(main, ".worktrees", "feature-task-T1")
		var out, errb bytes.Buffer
		code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
		for _, want := range []string{
			"the group is full: launch again when a session has ended",
			"could not be removed",
			"worktree " + wt + " remains: git -C " + main + " worktree remove " + wt,
			"branch -D feature/task/T1",
		} {
			if !strings.Contains(errb.String(), want) {
				t.Errorf("stderr lacks %q:\n%s", want, errb.String())
			}
		}
		if code != 1 || f.notifyCalls() != 0 {
			t.Errorf("exit %d, notifies %d", code, f.notifyCalls())
		}
	})
	t.Run("names worktree when reusing existing branch", func(t *testing.T) {
		f, main, task := launchRepo(t)
		testkit.Git(t, main, "branch", "feature/task/T1", "HEAD")
		t.Setenv("FAKE_QUEUED", "1")
		t.Setenv("FAKE_QUEUED_WT", "1")
		wt := filepath.Join(main, ".worktrees", "feature-task-T1")
		var out, errb bytes.Buffer
		code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
		for _, want := range []string{
			"the group is full: launch again when a session has ended",
			"worktree " + wt + " remains: git -C " + main + " worktree remove " + wt,
		} {
			if !strings.Contains(errb.String(), want) {
				t.Errorf("stderr lacks %q:\n%s", want, errb.String())
			}
		}
		if code != 1 || f.notifyCalls() != 0 {
			t.Errorf("exit %d, notifies %d", code, f.notifyCalls())
		}
	})
}

func TestLaunchStartupQueryNotProvenInTranscript(t *testing.T) {
	cases := map[string]string{
		"empty":      "not seen in",
		"missing_id": "neither its transcript nor its Claude session id",
		"unreadable": "cannot read transcript",
	}
	for mode, want := range cases {
		t.Run(mode, func(t *testing.T) {
			f, main, task := launchRepo(t)
			t.Setenv("FAKE_TR_MODE", mode)
			var out, errb bytes.Buffer
			code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
			if code != 1 || !strings.Contains(errb.String(), "session new-1 started, its task line is not proven delivered") || !strings.Contains(errb.String(), want) {
				t.Fatalf("exit %d, want %q:\n%s%s", code, want, out.String(), errb.String())
			}
			for _, w := range []string{"agent-deck -p personal session stop new-1", "agent-deck -p personal remove new-1", "and launch again", "otherwise run horde send " + task + " launch.txt (safe in every case: when the line stands in the transcript already it sends nothing and only switches transition records on)"} {
				if !strings.Contains(errb.String(), w) {
					t.Errorf("stderr lacks %q:\n%s", w, errb.String())
				}
			}
			if strings.Contains(out.String(), "launch: ok") {
				t.Errorf("printed ok: %s", out.String())
			}
			if n := f.notifyCalls(); n != 0 {
				t.Errorf("set-transition-notify called %d times", n)
			}
			if calls := f.changes(); len(calls) != 1 || calls[0][0] != "launch" {
				t.Errorf("expected only the launch call (no second send), got %q", calls)
			}
			if _, err := os.Stat(filepath.Join(f.dir, "sent.txt")); !os.IsNotExist(err) {
				t.Errorf("sent.txt created on unproven launch: %v", err)
			}
			if b := testkit.Git(t, main, "branch", "--list", "feature/task/T1"); b == "" {
				t.Error("branch should not be removed on unproven launch")
			}
		})
	}
}

func TestLaunchStartupQueryProvenByClaudeID(t *testing.T) {
	f, _, task := launchRepo(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("FAKE_TR_MODE", "claude_id")
	var out, errb bytes.Buffer
	code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
	if code != 0 || !strings.Contains(out.String(), "launch: ok (claude on sonnet, effort medium, task line delivered)") {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if n := f.notifyCalls(); n != 1 {
		t.Errorf("set-transition-notify called %d times, want 1", n)
	}
}

func TestLaunchPrintedCommandsQuoteSpacedPath(t *testing.T) {
	split := func(s string) []string {
		out, err := exec.Command("sh", "-c", `printf '%s\0' `+s).Output()
		if err != nil {
			t.Fatalf("sh split %q failed: %v", s, err)
		}
		return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(base, "my repo")
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, main, "init", "-q", "-b", "main")
	testkit.Git(t, main, "config", "user.email", "t@example.com")
	testkit.Git(t, main, "config", "user.name", "t")
	testkit.Write(t, filepath.Join(main, "a.txt"), "a\n")
	testkit.Git(t, main, "add", "a.txt")
	testkit.Git(t, main, "commit", "-q", "-m", "init")
	wt := filepath.Join(main, ".worktrees", "wt 1")
	testkit.Git(t, main, "worktree", "add", "-q", "-b", "feature/task/T1", wt, "HEAD")

	msg := existingWorktree(main, wt)
	_, rest, ok := strings.Cut(msg, "git -C ")
	if !ok {
		t.Fatalf("missing git -C in %q", msg)
	}
	if got := split(rest); len(got) != 4 || got[0] != main || got[1] != "worktree" || got[2] != "remove" || got[3] != wt {
		t.Errorf("existingWorktree split %q to %q, want [%q worktree remove %q]", rest, got, main, wt)
	}
	plain := filepath.Join(base, "my plain dir")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(plain, "x"), "x")
	msg = existingWorktree(main, plain)
	_, rest, ok = strings.Cut(msg, "(trash ")
	if !ok {
		t.Fatalf("missing trash in %q", msg)
	}
	arg, _, _ := strings.Cut(rest, ")")
	if got := split(arg); len(got) != 1 || got[0] != plain {
		t.Errorf("trash %s split to %q, want [%q]", arg, got, plain)
	}
	_, _, bmsg := launchBranch(main, "HEAD", "feature/task/T1", &bytes.Buffer{})
	_, rest, ok = strings.Cut(bmsg, "git -C ")
	if !ok {
		t.Fatalf("missing git -C in %q", bmsg)
	}
	if got := split(rest); len(got) != 4 || got[0] != main || got[1] != "worktree" || got[2] != "remove" || got[3] != wt {
		t.Errorf("launchBranch split %q to %q, want [%q worktree remove %q]", rest, got, main, wt)
	}
}
