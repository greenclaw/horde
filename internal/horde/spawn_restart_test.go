package horde

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

// restartRepo is an allowed repository with an idle dispatcher d-1 under its settings and an idle plain session docs.
func restartRepo(t *testing.T, scope string) (f *beckFake, own, main, msg string, disp, docs map[string]any) {
	t.Helper()
	f, own = allowFake(t)
	main = repo.RealPath(beckRepo(t, beckOn))
	p, err := beckPrepare(main, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if scope != "" {
		if err := allowLog(main, "allow", scope, tellRow{}); err != nil {
			t.Fatal(err)
		}
	}
	disp = wakeRow("d-1", filepath.Base(main)+"-dispatcher", main, "waiting", "--settings", p.settings)
	docs = wakeRow("s-9", "docs", main, "idle")
	allowRows(t, f, own, disp, docs)
	writeJSONFile(t, filepath.Join(f.dir, "show.json"), map[string]any{"id": "d-1", "instructions_files": []any{map[string]any{"path": p.role}}})
	testkit.Write(t, filepath.Join(f.dir, "restart.json"), `{"success":true,"id":"d-1"}`)
	return f, own, main, msgFile(t, own), disp, docs
}

func eventRows(t *testing.T, event string) int {
	t.Helper()
	return strings.Count(beckLogText(t), `"event":"`+event+`"`)
}

func TestSpawnRestartsAnIdleDispatcher(t *testing.T) {
	f, _, main, msg, _, _ := restartRepo(t, scopeDispatcher)
	settings, role := settingsFiles(main)
	testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), "# profile\n"+beckOn+"Docker: clean-up acme-*\n")
	code, out := hordeRun("spawn", main, "--restart", "--message-file", msg)
	if code != 0 || !strings.Contains(out, "message delivered") || !strings.Contains(out, "restarted") {
		t.Fatalf("exit %d: %s", code, out)
	}
	ch := f.changes()
	if len(ch) != 2 || !slices.Equal(ch[0], []string{"session", "restart", "--if-idle", "--json", "d-1"}) || ch[1][1] != "send" || !slices.Contains(ch[1], "--idempotency-key") {
		t.Errorf("calls = %q", ch)
	}
	if got := testkit.Read(t, filepath.Join(f.dir, "sent")); got != "go on with the docs\n" {
		t.Errorf("sent %q", got)
	}
	if !strings.Contains(testkit.Read(t, role), "horde docker list") || !exists(settings) {
		t.Error("the role file was not made anew")
	}
	if eventRows(t, "restart") != 1 || eventRows(t, "wake") != 0 {
		t.Errorf("log: %s", beckLogText(t))
	}
	// the row is no consent
	hordeRun("allow", "--revoke", main)
	if err := beckLog(main, "restart", "d-1", ""); err != nil {
		t.Fatal(err)
	}
	if code, out := hordeRun("spawn", main, "--restart", "--message-file", msg); code != 1 || !strings.Contains(out, "was revoked") {
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestSpawnRestartsAPlainSession(t *testing.T) {
	for _, scope := range []string{scopeDispatcher, scopeSessions} {
		f, _, main, msg, _, _ := restartRepo(t, scope)
		code, out := hordeRun("spawn", main, "--session", "docs", "--restart", "--message-file", msg)
		if code != 0 || !strings.Contains(out, "message delivered") {
			t.Fatalf("exit %d: %s", code, out)
		}
		if ch := f.changes(); len(ch) != 2 || !slices.Equal(ch[0], []string{"session", "restart", "--if-idle", "--json", "s-9"}) || ch[1][1] != "send" {
			t.Errorf("calls = %q", ch)
		}
		if got := testkit.Read(t, filepath.Join(f.dir, "sent")); got != "[horde tell from chief]\n\ngo on with the docs" {
			t.Errorf("sent %q", got)
		}
	}
}

// on a session that is not live --restart changes nothing: it is started
func TestSpawnRestartOfAStoppedSession(t *testing.T) {
	f, own, main, msg, disp, docs := restartRepo(t, scopeDispatcher)
	disp["status"], docs["status"] = "stopped", "stopped"
	allowRows(t, f, own, disp, docs)
	for _, args := range [][]string{nil, {"--session", "docs"}} {
		code, out := hordeRun(append([]string{"spawn", main, "--restart", "--message-file", msg}, args...)...)
		if ch := f.changes(); code != 0 || len(ch) < 2 || ch[len(ch)-2][1] != "start" {
			t.Errorf("exit %d: %s, calls %q", code, out, ch)
		}
	}
	if eventRows(t, "restart") != 0 || eventRows(t, "wake") != 2 {
		t.Errorf("log: %s", beckLogText(t))
	}
}

// what refuses touches no session and sends nothing
func TestSpawnRestartRefusals(t *testing.T) {
	type env struct {
		f          *beckFake
		own, main  string
		disp, docs map[string]any
	}
	for _, c := range []struct {
		name, scope string
		session     bool
		prep        func(t *testing.T, e env)
		want        string
	}{
		{"running dispatcher", scopeDispatcher, false, func(t *testing.T, e env) { e.disp["status"] = "running" }, "is running"},
		{"running session", scopeSessions, true, func(t *testing.T, e env) { e.docs["status"] = "running" }, "is running"},
		{"dispatcher with an open menu", scopeDispatcher, false, func(t *testing.T, e env) { e.disp["substate"] = "interactive-menu" }, "open menu"},
		{"session with an open menu", scopeSessions, true, func(t *testing.T, e env) { e.docs["substate"] = "interactive-menu" }, "open menu"},
		{"no consent", "", false, nil, "never launched a dispatcher"},
		{"no consent for a session", "", true, nil, "has not allowed starting sessions"},
		{"sessions only, a dispatcher", scopeSessions, false, nil, "allowed only stopped sessions"},
		{"other settings", scopeDispatcher, false, func(t *testing.T, e env) { delete(e.disp, "extra_args") }, "cannot be restarted: its extra args"},
		{"unclassified entry", scopeDispatcher, false, func(t *testing.T, e env) {
			testkit.Write(t, filepath.Join(e.main, "new.py"), "x\n")
			testkit.Git(t, e.main, "add", "new.py")
		}, "neither Code dirs nor Open dirs"},
		{"the caller itself, a session", scopeDispatcher, true, func(t *testing.T, e env) {
			testkit.Write(t, filepath.Join(e.f.dir, "current.json"), `{"id":"s-9","profile":"personal"}`)
		}, "calling session itself"},
		{"the caller itself, a dispatcher", scopeDispatcher, false, func(t *testing.T, e env) {
			testkit.Write(t, filepath.Join(e.f.dir, "current.json"), `{"id":"d-1","profile":"personal"}`)
		}, "calling session itself"},
		{"task executor", scopeDispatcher, true, func(t *testing.T, e env) {
			if err := os.MkdirAll(filepath.Join(e.main, ".horde", "tasks", "docs"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "task executor"},
		{"another profile", scopeDispatcher, false, func(t *testing.T, e env) {
			e.disp["profile"] = "work"
			writeJSONFile(t, filepath.Join(e.f.dir, "sessions.json"), []any{e.disp})
		}, "another one than this session's"},
		{"own repository", scopeDispatcher, false, func(t *testing.T, e env) { t.Setenv("HORDE_BECK_REPO", e.main) }, "own repository"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var e env
			var msg string
			e.f, e.own, e.main, msg, e.disp, e.docs = restartRepo(t, c.scope)
			if c.prep != nil {
				c.prep(t, e)
			}
			allowRows(t, e.f, e.own, e.disp, e.docs)
			args := []string{"spawn", e.main, "--restart", "--message-file", msg}
			if c.session {
				args = append(args, "--session", "docs")
			}
			code, out := hordeRun(args...)
			if code != 1 || !strings.Contains(out, "spawn: refused ") || !strings.Contains(out, c.want) {
				t.Errorf("exit %d: %s", code, out)
			}
			if ch := e.f.changes(); len(ch) != 0 || eventRows(t, "restart") != 0 {
				t.Errorf("called %q", ch)
			}
		})
	}
}

// agent-deck exits 0 for a restart it skipped (probed 2026-12-22): that is a refusal, no message goes out
func TestSpawnRestartSkipped(t *testing.T) {
	for name, answer := range map[string]string{
		"busy":       `{"success":true,"skipped":true,"reason":"not idle: status running"}`,
		"fresh":      `{"success":true,"skipped":true,"reason":"session is waiting and was started 14s ago (within 1m0s freshness window); use --force to restart anyway"}`,
		"unreadable": "restarted",
		"failed":     "",
	} {
		for _, args := range [][]string{nil, {"--session", "docs"}} {
			f, _, main, msg, _, _ := restartRepo(t, scopeDispatcher)
			testkit.Write(t, filepath.Join(f.dir, "restart.json"), answer)
			if name == "failed" {
				t.Setenv("FAKE_RESTARTFAIL", "1")
			}
			code, out := hordeRun(append([]string{"spawn", main, "--restart", "--message-file", msg}, args...)...)
			if code != 1 || !strings.Contains(out, "spawn: refused ") || !strings.Contains(out, "no message was sent") || strings.Contains(out, "--force") {
				t.Errorf("%s: exit %d: %s", name, code, out)
			}
			if name != "unreadable" && args == nil != strings.Contains(out, "count from its next start") {
				t.Errorf("%s %q: %s", name, args, out)
			}
			if ch := f.changes(); len(ch) != 1 || ch[0][1] != "restart" || eventRows(t, "restart") != 0 {
				t.Errorf("%s: called %q", name, ch)
			}
			if left, _ := filepath.Glob(filepath.Join(os.Getenv("HORDE_HOME"), "beck", "horde-wake-*")); len(left) != 0 {
				t.Errorf("%s: left %q", name, left)
			}
		}
	}
}

func TestSpawnRestartUnproven(t *testing.T) {
	old := tellWait
	tellWait = 10 * time.Millisecond
	t.Cleanup(func() { tellWait = old })
	f, _, main, msg, _, _ := restartRepo(t, scopeDispatcher)
	testkit.Write(t, filepath.Join(f.dir, "state"), "typed")
	code, out := hordeRun("spawn", main, "--restart", "--message-file", msg)
	if code != 1 || !strings.Contains(out, "not proven delivered") || !strings.Contains(out, "agent-deck -p personal session send --queue --json --idempotency-key horde-wake-d-1-") {
		t.Errorf("exit %d: %s", code, out)
	}
	// the next refusal over the live session tells that the order may have arrived
	if _, out := hordeRun("spawn", main, "--message-file", msg); !strings.Contains(out, "may have reached it already") {
		t.Errorf("output: %s", out)
	}
}

func TestSpawnLiveNamesRestart(t *testing.T) {
	f, _, main, msg, _, _ := restartRepo(t, scopeDispatcher)
	for _, args := range [][]string{nil, {"--session", "docs"}} {
		code, out := hordeRun(append([]string{"spawn", main, "--message-file", msg}, args...)...)
		if code != 1 || !strings.Contains(out, "horde tell ") || !strings.Contains(out, "--restart") || len(f.changes()) != 0 {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
}
