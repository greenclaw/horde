package horde

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

// beckFake puts a fake agent-deck on PATH that logs every call (one line, arguments joined by \x1f) and answers from
// files in its directory: sessions.json (list --json -all), rows.json (list --json), current.json (session current; without
// it, agent-deck's NOT_FOUND answer outside a session; FAKE_CURRENT_BROKEN=1 fails it otherwise); profile list knows
// default, personal, work, mine, moved and caller. session show answers show.json, session start start.json, session send
// keeps its stdin in sent and send-status answers the state in state. config get theme names config.toml in the fake's
// directory (config, below), or answers config.json; FAKE_CONFIGFAIL=1 fails it.
type beckFake struct {
	t         *testing.T
	dir, home string
}

func newBeckFake(t *testing.T) *beckFake {
	t.Helper()
	base := t.TempDir()
	f := &beckFake{t: t, dir: filepath.Join(base, "fake"), home: filepath.Join(base, "home")}
	for _, d := range []string{f.dir, f.home, filepath.Join(base, "bin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), "[]")
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), "[]")
	bin := filepath.Join(base, "bin", "agent-deck")
	testkit.Executable(t, bin, "#!/bin/sh\n"+
		"printf '%s\\037' \"$@\" >> \"$FAKE/log\"; printf '\\n' >> \"$FAKE/log\"\n"+
		"printf '%s %s\\n' \"${AGENTDECK_PROFILE-<unset>}\" \"$*\" >> \"$FAKE/envlog\"\n"+
		"[ \"$1\" = -p ] && shift 2\n"+
		"case \"$1 $2 $3\" in\n"+
		"\"list --json -all\") "+testkit.CatWithSelf(`"$FAKE/sessions.json"`)+" ;;\n"+
		"\"list --json \"*) cat \"$FAKE/rows.json\" ;;\n"+
		"\"session current --json\") [ -z \"$FAKE_CURRENT_BROKEN\" ] || { echo 'database is locked' >&2; exit 1; }\n"+
		"  [ -f \"$FAKE/current.json\" ] || { echo '{\"code\":\"NOT_FOUND\",\"error\":\"not in a tmux session\",\"success\":false}'; exit 1; }\n"+
		"  cat \"$FAKE/current.json\" ;;\n"+
		"\"profile list --json\") [ -z \"$FAKE_PROFILES\" ] || { echo \"{\\\"profiles\\\":$FAKE_PROFILES}\"; exit 0; }; echo '{\"profiles\":[{\"name\":\"default\"},{\"name\":\"personal\"},{\"name\":\"work\"},{\"name\":\"mine\"},{\"name\":\"moved\"},{\"name\":\"caller\"}]}' ;;\n"+
		"\"config get theme\") [ -z \"$FAKE_CONFIGFAIL\" ] || { echo 'unknown command config' >&2; exit 1; }\n"+
		"  [ ! -f \"$FAKE/config.json\" ] || { cat \"$FAKE/config.json\"; exit 0; }\n"+
		"  echo \"{\\\"key\\\":\\\"theme\\\",\\\"path\\\":\\\"$FAKE/config.toml\\\"}\" ;;\n"+
		"\"session show \"*) cat \"$FAKE/show.json\" ;;\n"+
		"\"session restart \"*) [ -z \"$FAKE_RESTARTFAIL\" ] || { echo 'no such session' >&2; exit 1; }; [ ! -f \"$FAKE/restart.json\" ] || cat \"$FAKE/restart.json\" ;;\n"+
		"\"session start \"*) [ -z \"$FAKE_STARTFAIL\" ] || { echo 'already running' >&2; exit 1; }; cat \"$FAKE/start.json\" ;;\n"+
		"\"session send \"*) "+testkit.FakeMailMark(`[ ! -f "$FAKE/state" ] || [ "$(cat "$FAKE/state")" = landed ]`)+"printf '%s' \"$_hm_in\" >> \"$FAKE/sent\"; echo '{\"send_id\":\"s-1\"}' ;;\n"+
		"\"session send-status \"*) echo \"{\\\"state\\\":\\\"$(cat \"$FAKE/state\")\\\"}\" ;;\n"+
		"launch*) [ -z \"$FAKE_HANG\" ] || { [ \"$FAKE_HANG\" != json ] || echo '{\"worktree_branch\":\"prefix/task/T1\"}'; exec sleep 30; }; echo '{\"id\":\"new-1\"}' ;;\n"+
		"esac\n")
	t.Setenv("PATH", filepath.Dir(bin)+":"+os.Getenv("PATH"))
	t.Setenv("FAKE", f.dir)
	t.Setenv("HOME", f.home)
	t.Setenv("HORDE_HOME", filepath.Join(base, "data"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AGENTDECK_PROFILE", "personal") // the profile every call names unless a test sets another
	return f
}

// config writes the config file agent-deck names as its own: at neither of its real paths, so a path horde assumes fails.
func (f *beckFake) config(body string) {
	f.t.Helper()
	testkit.Write(f.t, filepath.Join(f.dir, "config.toml"), body)
}

// calls are the logged agent-deck calls, a leading "-p <profile>" cut off.
func (f *beckFake) calls() [][]string {
	var out [][]string
	data, _ := os.ReadFile(filepath.Join(f.dir, "log"))
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		args := strings.Split(strings.TrimSuffix(line, "\x1f"), "\x1f")
		if args[0] == "-p" {
			args = args[2:]
		}
		out = append(out, args)
	}
	return out
}

// assertNoProfileEnv fails if envlog is empty, any agent-deck call saw AGENTDECK_PROFILE set,
// or any expected call substring is absent.
func assertNoProfileEnv(t *testing.T, envlogPath string, wantSubstr ...string) {
	t.Helper()
	data, err := os.ReadFile(envlogPath)
	if err != nil {
		t.Fatalf("read %s: %v", envlogPath, err)
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		t.Fatalf("%s is empty", envlogPath)
	}
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "<unset> ") {
			t.Errorf("agent-deck call saw AGENTDECK_PROFILE set: %q", line)
		}
	}
	for _, want := range wantSubstr {
		if !strings.Contains(text, want) {
			t.Errorf("envlog lacks %q:\n%s", want, text)
		}
	}
}

// changes are the calls that change a session or start one.
func (f *beckFake) changes() [][]string {
	var out [][]string
	for _, c := range f.calls() {
		if c[0] == "launch" || len(c) > 1 && c[0] == "session" && (c[1] == "set" || c[1] == "restart" || c[1] == "start" || c[1] == "send") {
			out = append(out, c)
		}
	}
	return out
}

// beckRepo is a main checkout with tracked backend/, docs/, main.go and a profile holding the given lines.
func beckRepo(t *testing.T, profile string) string {
	t.Helper()
	mainDir, _ := testkit.Repo(t)
	for _, f := range []string{"backend/a.py", "docs/d.md", "main.go"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(mainDir, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(mainDir, f), "x\n")
	}
	testkit.Git(t, mainDir, "rm", "-q", "a.txt")
	testkit.Git(t, mainDir, "add", "-A")
	testkit.Git(t, mainDir, "commit", "-q", "-m", "files")
	if err := os.MkdirAll(filepath.Join(mainDir, ".horde"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), "# profile\n"+profile)
	return mainDir
}

const beckOn = "Beck: on\nCode dirs: backend, *.go\nOpen dirs: docs, .horde\n"

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(testkit.Read(t, path)), v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func TestBeckSettingsContent(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	p, err := beckPrepare(main, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Sandbox struct {
			Enabled, FailIfUnavailable, AllowUnsandboxedCommands bool
			Filesystem                                           struct{ DenyWrite []string }
			ExcludedCommands                                     []string
			Network                                              struct{ AllowLocalBinding bool }
		}
		Permissions struct{ Deny []string }
		Env         map[string]string
	}
	readJSON(t, p.settings, &s)
	if s.Env["HORDE_BECK_REPO"] != main || len(s.Env) != 3 { // horde spawn refuses the beck's own repository by it
		t.Errorf("env = %q", s.Env)
	}
	if !slices.Contains(s.Sandbox.ExcludedCommands, "horde spawn *") {
		t.Errorf("excludedCommands lacks horde spawn *: %q", s.Sandbox.ExcludedCommands)
	}
	beck := filepath.Dir(p.settings)
	home := os.Getenv("HOME")
	wantDeny := []string{
		main + "/backend", main + "/*.go", main + "/.claude/settings*.json",
		main + "/.worktrees/*/backend", main + "/.worktrees/*/*.go", main + "/.worktrees/*/.claude/settings*.json",
		home + "/.claude/settings*.json", main + "/.git/hooks", main + "/.git/config", main + "/.git/config.worktree", main + "/.git/worktrees/*/config.worktree", main + "/.horde/profile.md", beck,
	}
	if !reflect.DeepEqual(s.Sandbox.Filesystem.DenyWrite, wantDeny) {
		t.Errorf("denyWrite = %q, want %q", s.Sandbox.Filesystem.DenyWrite, wantDeny)
	}
	wantEdit := []string{ // both the entry and entry/** for every entry, in the main tree and in every worktree
		"Edit(/" + main + "/backend)", "Edit(/" + main + "/backend/**)", "Edit(/" + main + "/*.go)", "Edit(/" + main + "/*.go/**)",
		"Edit(/" + main + "/.claude/settings*.json)",
		"Edit(/" + main + "/.worktrees/*/backend)", "Edit(/" + main + "/.worktrees/*/backend/**)",
		"Edit(/" + main + "/.worktrees/*/*.go)", "Edit(/" + main + "/.worktrees/*/*.go/**)",
		"Edit(/" + main + "/.worktrees/*/.claude/settings*.json)", "Edit(/" + home + "/.claude/settings*.json)",
		"Edit(/" + main + "/.git/hooks)", "Edit(/" + main + "/.git/hooks/**)", "Edit(/" + main + "/.git/config)", "Edit(/" + main + "/.git/config/**)",
		"Edit(/" + main + "/.git/config.worktree)", "Edit(/" + main + "/.git/config.worktree/**)",
		"Edit(/" + main + "/.git/worktrees/*/config.worktree)", "Edit(/" + main + "/.git/worktrees/*/config.worktree/**)",
		"Edit(/" + main + "/.horde/profile.md)", "Edit(/" + beck + "/**)",
		"Edit(/" + filepath.Dir(main) + "/wt/**)", // the directory beside main
	}
	var editDeny []string // the Bash rules are TestBeckGitDenyRules'
	for _, d := range s.Permissions.Deny {
		if !strings.HasPrefix(d, "Bash(") {
			editDeny = append(editDeny, d)
		}
	}
	if !reflect.DeepEqual(editDeny, wantEdit) {
		t.Errorf("permissions.deny = %q, want %q", s.Permissions.Deny, wantEdit)
	}
	if !s.Sandbox.Enabled || !s.Sandbox.FailIfUnavailable || s.Sandbox.AllowUnsandboxedCommands || !s.Sandbox.Network.AllowLocalBinding {
		t.Errorf("sandbox flags wrong: %+v", s.Sandbox)
	}
	if !reflect.DeepEqual(s.Sandbox.ExcludedCommands, beckExcluded) {
		t.Errorf("excludedCommands = %q", s.Sandbox.ExcludedCommands)
	}
	// horde menu is the beck's only way into tmux (an executor's open menu); tmux itself stays sandboxed
	for _, c := range []string{"horde ask *", "horde answer *", "horde reject *", "horde withdraw *", "horde questions *", "horde questions"} {
		if !slices.Contains(beckExcluded, c) {
			t.Errorf("beckExcluded lacks %q", c)
		}
	}
	if !slices.Contains(beckExcluded, "horde menu *") || !slices.Contains(beckExcluded, "horde tell *") || slices.ContainsFunc(beckExcluded, func(c string) bool { return strings.HasPrefix(c, "tmux") }) {
		t.Errorf("beckExcluded = %q", beckExcluded)
	}
	// exact subcommand prefixes only: a generic entry, or one that changes sessions or lifts the restriction, is a way out
	for _, c := range s.Sandbox.ExcludedCommands {
		for _, bad := range []string{"horde *", "horde beck", "agent-deck *", "gh *", "git *", "agent-deck launch", "agent-deck session set",
			"agent-deck session restart", "agent-deck remove", "gh pr checkout", "gh api"} {
			if strings.HasPrefix(c, bad) && (c == bad || strings.HasPrefix(c, bad+" ")) {
				t.Errorf("excludedCommands has %q", c)
			}
		}
	}
	if role := testkit.Read(t, p.role); !strings.Contains(role, "horde launch") || !strings.Contains(role, "horde spawn") || !strings.Contains(role, "backend, *.go") || !strings.Contains(role, "horde ask") || !strings.Contains(role, "horde answer") || !strings.Contains(role, "for a backtick, $( or #") {
		t.Errorf("role text: %s", role)
	}
}

// bashRuleMatches is Claude Code's documented Bash rule match (code.claude.com/docs/en/permissions, read 2026-12-17): a *
// anywhere stands for any text; ":*" at the end is " *"; a trailing " *" that is the rule's only wildcard also matches the
// bare command.
func bashRuleMatches(rule, cmd string) bool {
	p, ok := strings.CutPrefix(rule, "Bash(")
	if !ok || !strings.HasSuffix(p, ")") {
		return false
	}
	p = strings.TrimSuffix(p, ")")
	if s, ok := strings.CutSuffix(p, ":*"); ok {
		p = s + " *"
	}
	if strings.Count(p, "*") == 1 && strings.HasSuffix(p, " *") && cmd == strings.TrimSuffix(p, " *") {
		return true
	}
	var glob func(p, s string) bool
	glob = func(p, s string) bool {
		if p == "" {
			return s == ""
		}
		if p[0] == '*' {
			for i := 0; i <= len(s); i++ {
				if glob(p[1:], s[i:]) {
					return true
				}
			}
			return false
		}
		return s != "" && p[0] == s[0] && glob(p[1:], s[1:])
	}
	return glob(p, cmd)
}

func TestBeckGitDenyRules(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	p, err := beckPrepare(main, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var s struct{ Permissions struct{ Deny []string } }
	readJSON(t, p.settings, &s)
	denied := func(cmd string) bool {
		return slices.ContainsFunc(s.Permissions.Deny, func(r string) bool { return bashRuleMatches(r, cmd) })
	}
	for _, sub := range []string{"merge", "pull", "checkout", "switch", "reset", "rebase", "restore", "stash", "cherry-pick", "revert",
		"am", "clean", "apply", "rm", "mv", "read-tree", "checkout-index", "worktree", "sparse-checkout", "bisect", "submodule"} {
		for _, cmd := range []string{"git " + sub, "git " + sub + " x y", "git -C /r " + sub, "git -C /r " + sub + " x"} {
			if !denied(cmd) {
				t.Errorf("%q is not denied", cmd)
			}
		}
	}
	for _, cmd := range []string{"git merge-base --is-ancestor a b", "git -C /r merge-base a b", "git merge-tree --write-tree a b",
		"git -C /r merge-tree --write-tree a b", "git fetch origin main", "git push -u origin feature/task/X", "git status --porcelain",
		"git log --oneline -5", "git diff --name-only HEAD origin/main", "git -C /r rev-parse HEAD", "git rev-list --count a..b",
		"horde sync /r", "git show-ref", "git stash-like"} {
		if denied(cmd) {
			t.Errorf("%q is denied", cmd)
		}
	}
	// git runs the program these options name, and git fetch and git push run outside the sandbox (t:#284). The shortest
	// spellings git 2.54.0 accepts are --upl (fetch), --rece and --e (push).
	for sub, opts := range map[string][]string{"fetch": {"--upl", "--upload-pack"}, "push": {"--rece", "--receive-pack", "--e", "--exec"}} {
		for _, o := range opts {
			for _, cmd := range []string{"git " + sub + " " + o + "=true .", "git " + sub + " " + o + " true .",
				"git " + sub + " --prune " + o + "=true origin", "git " + sub + " origin " + o + " true"} {
				if !denied(cmd) {
					t.Errorf("%q is not denied", cmd)
				}
			}
		}
	}
	for _, cmd := range []string{"git fetch", "git fetch .", "git fetch origin", "git fetch origin main", "git fetch --prune origin",
		"git fetch --update-head-ok origin main", "git fetch origin fix--upload-pack", "git push", "git push -u origin feature/task/X",
		"git push --force-with-lease origin feature/task/X", "git push --recurse-submodules=check origin main",
		"git push origin fix--exec", "git push origin fix--receive-pack", "git push origin --delete old"} {
		if denied(cmd) {
			t.Errorf("%q is denied", cmd)
		}
	}
	role := testkit.Read(t, p.role)
	for _, want := range []string{"Never run git merge, pull, checkout, reset or rebase in any tree", "horde sync updates the main checkout",
		"claude-policy session with horde tell", "never to another peer session"} {
		if !strings.Contains(role, want) {
			t.Errorf("role text lacks %q: %s", want, role)
		}
	}
	if !slices.Contains(beckExcluded, "horde sync *") || !slices.Contains(beckExcluded, "horde sync") {
		t.Errorf("excludedCommands lacks horde sync *")
	}
}

func TestBashRuleMatches(t *testing.T) { // the documented examples
	for _, c := range []struct {
		rule, cmd string
		want      bool
	}{
		{"Bash(ls *)", "ls", true}, {"Bash(ls *)", "ls -la", true}, {"Bash(ls *)", "lsof", false}, {"Bash(ls*)", "lsof", true},
		{"Bash(ls:*)", "ls -la", true}, {"Bash(git * main)", "git merge main", true}, {"Bash(git * main)", "git log", false},
		{"Bash(* --help *)", "npm --help", false}, {"Bash(* --help *)", "npm --help x", true},
	} {
		if got := bashRuleMatches(c.rule, c.cmd); got != c.want {
			t.Errorf("%s vs %q: %v", c.rule, c.cmd, got)
		}
	}
}

func TestBeckExcludesReviewCommands(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	var out, errb bytes.Buffer
	if code := run([]string{"beck", "--settings-only", main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	var s struct {
		Sandbox struct{ ExcludedCommands []string }
	}
	if err := json.Unmarshal([]byte(testkit.Read(t, strings.TrimSpace(out.String()))), &s); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"horde gate *", "horde critique *", "horde review *", "horde model *"} {
		if !slices.Contains(s.Sandbox.ExcludedCommands, want) {
			t.Errorf("excludedCommands lacks %q", want)
		}
	}
	role := testkit.Read(t, strings.TrimSuffix(strings.TrimSpace(out.String()), ".json")+".md")
	if !strings.Contains(role, "run horde gate, critique, review, model and ship bare") {
		t.Errorf("role text lacks the bare-command sentence: %s", role)
	}
	if !strings.Contains(role, "horde ship <task dir>") || !strings.Contains(role, "started any other way runs sandboxed and fails") {
		t.Errorf("role text lacks horde ship: %s", role)
	}
}

func TestBeckRefusals(t *testing.T) {
	cases := []struct{ name, profile, extra, want string }{
		{"beck off", "Beck: off\nCode dirs: backend, *.go\n", "", "horde dispatcher --on"},
		{"beck default", "Beck: TODO (default: off)\nCode dirs: backend, *.go\n", "", "horde dispatcher --on"},
		{"code dirs TODO", "Beck: on\nCode dirs: TODO\n", "", "Code dirs is TODO"},
		{"code dirs missing", "Beck: on\n", "", "Code dirs is TODO"},
		{"unclassified entry", beckOn, "newdir/x.py", "newdir"},
		{"sub-path does not classify a tracked entry", "Beck: on\nCode dirs: backend/app, *.go\n", "", "neither Code dirs nor Open dirs"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			newBeckFake(t)
			main := beckRepo(t, c.profile)
			if c.extra != "" {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(main, c.extra)), 0o755); err != nil {
					t.Fatal(err)
				}
				testkit.Write(t, filepath.Join(main, c.extra), "x\n")
				testkit.Git(t, main, "add", "-A")
			}
			if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to contain %q", err, c.want)
			}
		})
	}
}

func TestBeckOpenDirsDefaultHolds(t *testing.T) {
	newBeckFake(t) // no Open dirs line: docs and .horde are open, so main.go, backend and docs all classify
	main := beckRepo(t, "Beck: on\nCode dirs: backend, *.go\n")
	if _, err := beckPrepare(main, false, false); err != nil {
		t.Fatal(err)
	}
}

func TestProfileField(t *testing.T) {
	text := "A: x <!-- c -->\nB: TODO (default: docs, .horde)\nC: TODO <!-- note -->\nD:\n"
	for key, want := range map[string]string{"A": "x", "B": "docs, .horde", "C": "TODO", "D": "", "E": ""} {
		if got := profileField(text, key); got != want {
			t.Errorf("profileField(%s) = %q, want %q", key, got, want)
		}
	}
	if got := setProfileKey("Beck: TODO (default: off) <!-- n -->\nz\n", "Beck", "on"); got != "Beck: on <!-- n -->\nz\n" {
		t.Errorf("setProfileKey = %q", got)
	}
	if got := setProfileKey("Beck: on <!-- derived: new --> <!-- n -->\n", "Beck", "off"); got != "Beck: off <!-- n -->\n" {
		t.Errorf("setProfileKey on a derived line = %q", got)
	}
	if got := setProfileKey("z", "Beck", "on"); got != "z\nBeck: on\n" {
		t.Errorf("setProfileKey append = %q", got)
	}
}

func TestBeckLaunchArgvAndLog(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	var out, errb bytes.Buffer
	if code := run([]string{"beck", main, "--", "-model", "sonnet"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	data := filepath.Join(os.Getenv("HORDE_HOME"), "beck")
	want := []string{"launch", "-c", "claude", "-t", filepath.Base(main) + "-dispatcher", "-g", filepath.Base(main),
		"-model", "opus", "-effort", "high", "-no-parent", "-json",
		"-extra-arg", "--settings", "-extra-arg", filepath.Join(repo.RealPath(data), beckID(main)+".json"),
		"-instructions-file", filepath.Join(repo.RealPath(data), beckID(main)+".md"), "-model", "sonnet", main}
	if got := f.launches(); len(got) != 1 || !reflect.DeepEqual(got[0], want) { // launches: the start lists sessions first
		t.Errorf("launches = %q\nwant %q", got, want)
	}
	rows := strings.Split(strings.TrimSpace(testkit.Read(t, filepath.Join(data, "log.jsonl"))), "\n")
	var row map[string]string
	if len(rows) != 1 || json.Unmarshal([]byte(rows[0]), &row) != nil ||
		row["event"] != "launch" || row["session"] != "new-1" || row["repo"] != main || row["time"] == "" {
		t.Errorf("log rows = %q", rows)
	}
}

func TestBeckWarnsOfOtherLiveCoordinators(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	task := filepath.Join(main, ".worktrees", "t1")
	testkit.Git(t, main, "worktree", "add", "-q", "-b", "feature/task/T1", task)
	if err := os.MkdirAll(filepath.Join(main, ".horde", "tasks", "T1"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), fmt.Sprintf(`[
{"id":"lead1","title":"the-lead","path":%q,"profile":"personal"},
{"id":"exec1","title":"T1","path":%q,"profile":"personal"},
{"id":"old1","title":"stopped-lead","path":%q,"profile":"personal"},
{"id":"other1","title":"elsewhere","path":"/nowhere","profile":"personal"}]`, main, task, main))
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[
{"id":"lead1","status":"idle","status_source":"live"},
{"id":"exec1","status":"running","status_source":"live"},
{"id":"old1","status":"stopped","status_source":"live"},
{"id":"other1","status":"running","status_source":"live"}]`)
	t.Setenv("AGENTDECK_INSTANCE_ID", "lead1")
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	want := "dispatcher: warning: another coordinator session is live in this repository: the-lead (this session) (lead1, profile personal); retire it (agent-deck -p personal session stop the-lead) or hand its work over to the dispatcher"
	if n := strings.Count(out.String(), "another coordinator session"); n != 1 || !strings.Contains(out.String(), want) {
		t.Errorf("want one line %q in:\n%s", want, out.String())
	}
	if len(f.launches()) != 1 {
		t.Errorf("launches = %q", f.launches())
	}
}

// a foreign lead gets no "(this session)", a second dispatcher is no warning, spawn warns too, a failed deck read is one line
func TestBeckWarningCases(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), fmt.Sprintf(`[
{"id":"lead2","title":"other-lead","path":%q,"profile":"personal"},
{"id":"disp1","title":%q,"path":%q,"profile":"personal"}]`, main, filepath.Base(main)+"-dispatcher", main))
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[
{"id":"lead2","status":"idle","status_source":"live"},
{"id":"disp1","status":"idle","status_source":"live"},
{"id":"someone-else","status":"idle","status_source":"live"}]`)
	t.Setenv("AGENTDECK_INSTANCE_ID", "someone-else")
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", "--name", "docs", main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	s := out.String()
	if strings.Count(s, "another coordinator session") != 1 || !strings.Contains(s, "live in this repository: other-lead (lead2, profile personal)") || strings.Contains(s, "this session") {
		t.Errorf("output:\n%s", s)
	}
	// a failed deck read: one line, the start goes on
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), "not json")
	out.Reset()
	if code := run([]string{"dispatcher", "--name", "other", main}, &out, &errb); code != 0 || strings.Count(out.String(), "warning: could not list the repository's sessions:") != 1 {
		t.Errorf("exit %d:\n%s%s", code, out.String(), errb.String())
	}
}

func TestSpawnWarnsOfLiveLead(t *testing.T) {
	f, main, msg := spawnRepo(t, beckOn)
	repoSessions(t, f, main, "personal")
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"s0","status":"idle","status_source":"live"}]`)
	t.Setenv("HORDE_BECK_REPO", t.TempDir())
	var out, errb bytes.Buffer
	if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 0 || strings.Count(out.String(), "another coordinator session is live in this repository: t0 (s0, profile personal)") != 1 {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

func TestBeckNoWarningWithoutLiveLead(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), fmt.Sprintf(`[{"id":"old1","title":"x","path":%q,"profile":"personal"}]`, main))
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"old1","status":"stopped","status_source":"live"}]`)
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", main}, &out, &errb); code != 0 || strings.Contains(out.String(), "warning") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

func TestBeckRefusedLaunchStartsNothing(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, "Beck: off\nCode dirs: backend, *.go\n")
	var out, errb bytes.Buffer
	if code := run([]string{"beck", main}, &out, &errb); code != 1 || !strings.Contains(out.String(), "horde dispatcher --on") {
		t.Errorf("exit %d: %s", code, out.String())
	}
	_, wt := testkit.Repo(t)
	if code := run([]string{"beck", wt}, &out, &errb); code != 1 { // a tree outside <main>/.worktrees is not closed by the anchors
		t.Errorf("a foreign tree: exit %d", code)
	}
	if c := f.calls(); len(c) != 0 {
		t.Errorf("agent-deck was called: %q", c)
	}
}

func TestBeckSettingsOnly(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	var out, errb bytes.Buffer
	want := filepath.Join(repo.RealPath(filepath.Join(os.Getenv("HORDE_HOME"), "beck")), beckID(main)+".json")
	if code := run([]string{"beck", "--settings-only", main}, &out, &errb); code != 0 || strings.TrimSpace(out.String()) != want {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if c := f.calls(); len(c) != 0 {
		t.Errorf("agent-deck was called: %q", c)
	}
}

func TestBeckOffAndOn(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	name := filepath.Base(main) + "-beck"
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), fmt.Sprintf(`[
{"id":"b-live","title":%q,"path":%q,"profile":"personal"},
{"id":"b-stopped","title":%q,"path":%q,"profile":"personal"},
{"id":"other","title":"horde-lead","path":%q,"profile":"personal"},
{"id":"elsewhere","title":%q,"path":"/nowhere","profile":"personal"}]`, name, main, name, filepath.Join(main, ".worktrees", "x"), main, name))
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"b-live","status":"waiting","status_source":"live"},{"id":"b-stopped","status":"stopped","status_source":"live"}]`)
	profile := filepath.Join(main, ".horde", "profile.md")
	log := filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl")
	var out, errb bytes.Buffer

	if code := run([]string{"beck", "--off", main}, &out, &errb); code != 0 {
		t.Fatalf("--off exit %d: %s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(testkit.Read(t, profile), "Beck: off\n") || strings.Contains(testkit.Read(t, profile), "Beck: on") {
		t.Errorf("profile after --off:\n%s", testkit.Read(t, profile))
	}
	wantOff := [][]string{
		{"session", "set", "b-live", "extra-args", ""}, {"session", "set", "b-live", "instructions-file", ""}, {"session", "restart", "--force", "b-live"},
		{"session", "set", "b-stopped", "extra-args", ""}, {"session", "set", "b-stopped", "instructions-file", ""},
	}
	if got := f.changes(); !reflect.DeepEqual(got, wantOff) {
		t.Errorf("--off calls = %q\nwant %q", got, wantOff)
	}
	if code := run([]string{"beck", main}, &out, &errb); code != 1 { // off: a launch is refused
		t.Errorf("launch while off: exit %d", code)
	}

	dir := repo.RealPath(filepath.Dir(log))
	settings, role := filepath.Join(dir, beckID(main)+".json"), filepath.Join(dir, beckID(main)+".md")
	if code := run([]string{"beck", "--on", main}, &out, &errb); code != 0 {
		t.Fatalf("--on exit %d: %s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(testkit.Read(t, profile), "Beck: on\n") {
		t.Errorf("profile after --on:\n%s", testkit.Read(t, profile))
	}
	wantOn := append(append([][]string{}, wantOff...), [][]string{
		{"session", "set", "b-live", "extra-args", "--", "--settings", settings}, {"session", "set", "b-live", "instructions-file", role}, {"session", "restart", "--force", "b-live"},
		{"session", "set", "b-stopped", "extra-args", "--", "--settings", settings}, {"session", "set", "b-stopped", "instructions-file", role},
	}...)
	if got := f.changes(); !reflect.DeepEqual(got, wantOn) {
		t.Errorf("--on calls = %q\nwant %q", got, wantOn)
	}
	var events []string
	for _, line := range strings.Split(strings.TrimSpace(testkit.Read(t, log)), "\n") {
		var row map[string]string
		if err := json.Unmarshal([]byte(line), &row); err != nil || row["repo"] != main || row["time"] == "" {
			t.Fatalf("log row %q: %v", line, err)
		}
		events = append(events, row["event"]+":"+row["session"])
	}
	if want := []string{"off:b-live", "off:b-stopped", "on:b-live", "on:b-stopped"}; !reflect.DeepEqual(events, want) {
		t.Errorf("log events = %q, want %q", events, want)
	}
}

// A last line without its newline (a write cut short) must not swallow the row that follows it.
func TestBeckLogKeepsRowAfterUnfinishedLine(t *testing.T) {
	newBeckFake(t)
	log := filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl")
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, log, `{"repo":"/r","event":"on"}`)
	if err := beckLog("/r", "revoke", "o-1", ""); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(testkit.Read(t, log), "\n"), "\n")
	var row map[string]string
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &row); err != nil || len(lines) != 2 || row["event"] != "revoke" {
		t.Errorf("the revoke row is lost (%v): %q", err, lines)
	}
}

// --on on a TODO Code dirs classifies every tracked entry (a classification that closes nothing refuses:
// TestBeckFirstStartRefusals)
func TestBeckOnClassifiesTODOCodeDirs(t *testing.T) {
	newBeckFake(t)
	t.Setenv("HORDE_BECK_REPO", "")
	main := beckRepo(t, "Beck: off\nCode dirs: TODO\n")
	var out, errb bytes.Buffer
	if code := run([]string{"beck", "--on", main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	text := testkit.Read(t, filepath.Join(main, ".horde", "profile.md"))
	if profileField(text, "Beck") != "on" || profileField(text, "Code dirs") != "backend, main.go" {
		t.Errorf("profile:\n%s", text)
	}
}

// --on with no beck session is the first beck's way in (TestBeckOnFirstBeck); --off and a --name that matches nothing still refuse
func TestBeckSwitchWithoutSessionRefuses(t *testing.T) {
	for _, args := range [][]string{{"--off"}, {"--on", "--name", "cli"}, {"--on", "--session", "nope"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			f := newBeckFake(t)
			main := beckRepo(t, beckOn)
			profile := filepath.Join(main, ".horde", "profile.md")
			before := testkit.Read(t, profile)
			title := filepath.Base(main) + "-dispatcher"
			if len(args) > 1 && args[1] == "--name" {
				title = filepath.Base(main) + "-cli-dispatcher"
			}
			var out, errb bytes.Buffer
			if code := run(append(append([]string{"beck"}, args...), main), &out, &errb); code != 1 ||
				!strings.Contains(out.String(), "no dispatcher session matched "+title+" in "+main+"; pass a session id") {
				t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if testkit.Read(t, profile) != before || len(f.changes()) != 0 {
				t.Errorf("the profile or a session changed: calls %q", f.changes())
			}
			if _, err := os.Stat(filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl")); err == nil {
				t.Errorf("a log row was written for a switch that reached no session")
			}
		})
	}
}

func TestBeckOnEmptySessionIsUsage(t *testing.T) {
	for _, args := range [][]string{{"--on", "--session="}, {"--on", "--session", ""}} {
		f := newBeckFake(t)
		main := beckRepo(t, strings.Replace(beckOn, "Beck: on", "Beck: off", 1))
		var out, errb bytes.Buffer
		if code := run(append(append([]string{"beck"}, args...), main), &out, &errb); code != 64 {
			t.Errorf("%q: exit %d: %s%s", args, code, out.String(), errb.String())
		}
		if !strings.Contains(testkit.Read(t, filepath.Join(main, ".horde", "profile.md")), "Beck: off\n") || len(f.calls()) != 0 {
			t.Errorf("%q changed something: calls %q", args, f.calls())
		}
	}
}

func TestBeckQuote(t *testing.T) {
	for in, want := range map[string]string{"/a/b-c.d": "/a/b-c.d", "/a b": "'/a b'", "/it's": `'/it'\''s'`} {
		if got := beckQuote(in); got != want {
			t.Errorf("beckQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestBeckOnFirstBeck(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, strings.Replace(beckOn, "Beck: on", "Beck: off", 1))
	profile := filepath.Join(main, ".horde", "profile.md")
	var out, errb bytes.Buffer
	if code := run([]string{"beck", "--on", main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(testkit.Read(t, profile), "Beck: on\n") {
		t.Errorf("profile not flipped:\n%s", testkit.Read(t, profile))
	}
	if s := out.String(); !strings.Contains(s, "no dispatcher session was restricted") || !strings.Contains(s, "horde dispatcher "+main) {
		t.Errorf("output does not name the start command: %s", s)
	}
	if len(f.changes()) != 0 {
		t.Errorf("a session changed: %q", f.changes())
	}
	var row map[string]string
	readJSON(t, filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl"), &row)
	if row["event"] != "on" || row["session"] != "" || row["repo"] != main {
		t.Errorf("log row = %v", row)
	}
}

func TestBeckSwitchBySessionID(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), fmt.Sprintf(`[
{"id":"exec","title":"T1","path":%q,"profile":"personal"},
{"id":"foreign","title":"x-beck","path":"/nowhere","profile":"personal"},
{"id":"named","title":%q,"path":%q,"profile":"personal"}]`, filepath.Join(main, ".worktrees", "t1"), filepath.Base(main)+"-beck", main))
	run1 := func(args ...string) (int, string) {
		var out, errb bytes.Buffer
		code := run(append([]string{"beck"}, args...), &out, &errb)
		return code, out.String() + errb.String()
	}
	if code, out := run1("--off", "--session", "foreign", main); code != 1 { // not in this repository
		t.Errorf("a session of another repository: exit %d: %s", code, out)
	}
	// an executor's id is refused unless --force, and nothing changes
	if code, out := run1("--off", "--session", "exec", main); code != 1 || !strings.Contains(out, "is titled \"T1\"") || !strings.Contains(out, "--force") || len(f.changes()) != 0 {
		t.Errorf("executor id without --force: exit %d: %s calls %q", code, out, f.changes())
	}
	if code, out := run1("--off", "--session=exec", "--force", main); code != 0 {
		t.Fatalf("--force: exit %d: %s", code, out)
	}
	if got := f.changes(); len(got) != 2 || got[0][2] != "exec" || got[1][2] != "exec" {
		t.Errorf("calls = %q", got)
	}
	if code, out := run1("--off", "--session", "named", main); code != 0 { // a <repo>-beck title needs no --force
		t.Errorf("named beck session: exit %d: %s", code, out)
	}
	if code, _ := run1("--session", "named", main); code != 64 { // only with --on or --off
		t.Errorf("--session without a switch: exit %d", code)
	}
	if code, _ := run1("--off", "--force", main); code != 64 { // --force only goes with --session
		t.Errorf("--force without --session: exit %d", code)
	}
}

func TestBeckSettingsHonourConfigDir(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	cfg := filepath.Join(t.TempDir(), "cfg")
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	p, err := beckPrepare(main, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Sandbox     struct{ Filesystem struct{ DenyWrite []string } }
		Permissions struct{ Deny []string }
	}
	readJSON(t, p.settings, &s)
	has := func(list []string, want string) bool {
		for _, x := range list {
			if x == want {
				return true
			}
		}
		return false
	}
	for _, dir := range []string{cfg, filepath.Join(os.Getenv("HOME"), ".claude")} {
		if !has(s.Sandbox.Filesystem.DenyWrite, dir+"/settings*.json") || !has(s.Permissions.Deny, "Edit(/"+dir+"/settings*.json)") {
			t.Errorf("%s/settings*.json is not denied:\n%q\n%q", dir, s.Sandbox.Filesystem.DenyWrite, s.Permissions.Deny)
		}
	}
}

func TestBeckUserSettingsRefused(t *testing.T) {
	bad := `{"sandbox":{"excludedCommands":["make *"]}}`
	for _, c := range []struct{ name, env, rel, want string }{
		{"home", "", ".claude/settings.json", "sandbox.excludedCommands"},
		{"config dir", "cfg", "cfg/settings.json", "sandbox.excludedCommands"},
	} {
		t.Run(c.name, func(t *testing.T) {
			newBeckFake(t)
			main := beckRepo(t, beckOn)
			root := os.Getenv("HOME")
			if c.env != "" { // CLAUDE_CONFIG_DIR wins over ~/.claude, which Claude Code then does not read
				root = t.TempDir()
				t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, c.env))
			}
			path := filepath.Join(root, c.rel)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, path, bad)
			if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want the file %s and %q", err, path, c.want)
			}
			testkit.Write(t, path, `{"permissions":{"allow":["Write(//x)"]}}`)
			if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), "Write(//x)") {
				t.Errorf("user Write allow: err = %v", err)
			}
		})
	}
}

func TestBeckUnreadableSettingsRefuse(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	for _, rel := range []string{".claude/settings.json", ".worktrees/t/.claude/settings.local.json"} {
		path := filepath.Join(main, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, path, "{}")
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), "cannot read "+path) {
			t.Errorf("%s: err = %v, want a refusal naming the file", rel, err)
		}
		os.Remove(path)
	}
	// depth: the deny globs and this check cover .worktrees/<name>/.claude, not .worktrees/a/b/.claude
	deep := filepath.Join(main, ".worktrees", "a", "b", ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(deep), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, deep, `{"sandbox":{"excludedCommands":["x"]}}`)
	if _, err := beckPrepare(main, false, false); err != nil {
		t.Errorf("a settings file two levels under .worktrees is outside the covered depth: %v", err)
	}
}

func TestBeckProjectSettingsRefused(t *testing.T) {
	cases := []struct{ name, path, content, want string }{
		{"excludedCommands", ".claude/settings.local.json", `{"sandbox":{"excludedCommands":["make *"]}}`, "sandbox.excludedCommands"},
		{"edit allow", ".claude/settings.json", `{"permissions":{"allow":["Bash(ls)","Edit(//x/**)"]}}`, "Edit(//x/**)"},
		{"write allow in a worktree", ".worktrees/t/.claude/settings.json", `{"permissions":{"allow":["Write(//x)"]}}`, "Write(//x)"},
		{"invalid json", ".claude/settings.json", "{", "not valid JSON"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			newBeckFake(t)
			main := beckRepo(t, beckOn)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(main, c.path)), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(main, c.path), c.content)
			_, err := beckPrepare(main, false, false)
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), c.path) {
				t.Fatalf("err = %v, want the file %s and %q", err, c.path, c.want)
			}
		})
	}
	newBeckFake(t) // settings that reopen nothing do not block a beck
	main := beckRepo(t, beckOn)
	if err := os.MkdirAll(filepath.Join(main, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, ".claude", "settings.json"), `{"permissions":{"allow":["Bash(ls)"]},"sandbox":{"excludedCommands":[]}}`)
	if _, err := beckPrepare(main, false, false); err != nil {
		t.Errorf("harmless project settings refused: %v", err)
	}
}

func TestSyncedProfileKeepsBeckOff(t *testing.T) { // a profile made before the keys existed gets "TODO (default: ...)" lines
	updated, added := syncProfile("# p\n## Executors\nDelegation policy: x\n", profileMD)
	if !strings.Contains(strings.Join(added, ","), "Dispatcher") || profileField(updated, "Dispatcher") != "off" ||
		strings.Join(profileList(profileField(updated, "Open dirs")), ",") != "docs,.horde" || len(profileList(profileField(updated, "Code dirs"))) != 0 {
		t.Errorf("added %q, updated:\n%s", added, updated)
	}
}

func TestBeckStripsAgentDeckProfileEnv(t *testing.T) {
	t.Run("start", func(t *testing.T) {
		f := newBeckFake(t)
		main := beckRepo(t, beckOn)
		testkit.Write(t, filepath.Join(f.dir, "current.json"), `{"id":"me-1","profile":"personal"}`)
		t.Setenv("AGENTDECK_PROFILE", "ghost")
		var out, errb bytes.Buffer
		if code := run([]string{"beck", main}, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
		}
		assertNoProfileEnv(t, filepath.Join(f.dir, "envlog"),
			"-p personal list --json",
			"-p personal launch ",
		)
	})
	t.Run("switch", func(t *testing.T) {
		f := newBeckFake(t)
		main := beckRepo(t, beckOn)
		name := filepath.Base(main) + "-beck"
		testkit.Write(t, filepath.Join(f.dir, "sessions.json"), fmt.Sprintf(`[{"id":"b-live","title":%q,"path":%q,"profile":"personal"}]`, name, main))
		testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"b-live","status":"waiting","status_source":"live"}]`)
		t.Setenv("AGENTDECK_PROFILE", "ghost")
		for _, mode := range []string{"--off", "--on"} {
			var out, errb bytes.Buffer
			if code := run([]string{"beck", mode, main}, &out, &errb); code != 0 {
				t.Fatalf("%s exit %d: %s%s", mode, code, out.String(), errb.String())
			}
		}
		assertNoProfileEnv(t, filepath.Join(f.dir, "envlog"),
			"list --json -all",
			"-p personal list --json",
			"-p personal session set b-live extra-args",
			"-p personal session set b-live instructions-file",
			"-p personal session restart --force b-live",
		)
	})
}
