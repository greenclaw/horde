package horde

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

// wakeRow is one agent-deck list row of a dispatcher session of main, as agent-deck prints it.
func wakeRow(id, title, path, status string, extra ...string) map[string]any {
	return map[string]any{"id": id, "title": title, "path": path, "tool": "claude", "status": status, "status_source": "live", "extra_args": extra}
}

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, path, string(data))
}

// wakeSpawn is spawnRepo plus the plan (settings and role paths) and a fake whose one session, titled title, is in status.
func wakeSpawn(t *testing.T, suffix, status string) (f *beckFake, main, msg string, p beckPlan, row map[string]any) {
	t.Helper()
	f, main, msg = spawnRepo(t, beckOn)
	p, err := beckPrepare(main, false, false)
	if err != nil {
		t.Fatal(err)
	}
	row = wakeRow("d-1", filepath.Base(main)+suffix, main, status, "--settings", p.settings)
	writeJSONFile(t, filepath.Join(f.dir, "rows.json"), []any{row})
	writeJSONFile(t, filepath.Join(f.dir, "show.json"), map[string]any{"id": "d-1", "instructions_files": []any{map[string]any{"path": p.role, "state": "ok"}}})
	testkit.Write(t, filepath.Join(f.dir, "start.json"), `{"success":true,"id":"d-1"}`)
	testkit.Write(t, filepath.Join(f.dir, "state"), "landed")
	return f, main, msg, p, row
}

func wakeLogRows(t *testing.T) []map[string]string {
	t.Helper()
	var out []map[string]string
	for _, l := range strings.Split(strings.TrimSpace(testkit.Read(t, filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl"))), "\n") {
		var r map[string]string
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		if r["event"] == "wake" {
			out = append(out, r)
		}
	}
	return out
}

func TestSpawnWakesADeadDispatcher(t *testing.T) {
	for _, c := range []struct{ suffix, status string }{{"-dispatcher", "stopped"}, {"-dispatcher", "error"}, {"-beck", "stopped"}} {
		t.Run(c.suffix+" "+c.status, func(t *testing.T) {
			f, main, msg, p, _ := wakeSpawn(t, c.suffix, c.status)
			var out, errb bytes.Buffer
			if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 0 {
				t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
			}
			ch := f.changes()
			if len(ch) != 2 || !reflect.DeepEqual(ch[0], []string{"session", "start", "d-1", "--json"}) ||
				ch[1][1] != "send" || !slices.Contains(ch[1], "--idempotency-key") || ch[1][len(ch[1])-1] != "d-1" {
				t.Errorf("calls = %q", ch)
			}
			if got := testkit.Read(t, filepath.Join(f.dir, "sent")); got != "update the docs\n" {
				t.Errorf("sent %q", got)
			}
			title := filepath.Base(main) + c.suffix
			if rows := wakeLogRows(t); len(rows) != 1 || rows[0]["repo"] != main || rows[0]["session"] != "d-1" || rows[0]["title"] != title || rows[0]["time"] == "" {
				t.Errorf("wake rows = %q", rows)
			}
			if !strings.Contains(out.String(), "spawn: woke "+title) || !strings.Contains(out.String(), p.settings) {
				t.Errorf("output: %s", out.String())
			}
			assertNoProfileEnv(t, filepath.Join(f.dir, "envlog"), "-p personal session start d-1 --json", "-p personal session send ")
		})
	}
}

// two wakes with the same text are two orders: agent-deck replays a key for 7 days, so each wake has a key of its own
func TestSpawnWakeKeysDiffer(t *testing.T) {
	f, main, msg, _, _ := wakeSpawn(t, "-dispatcher", "stopped")
	for range 2 {
		var out, errb bytes.Buffer
		if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
		}
	}
	var keys []string
	for _, c := range f.changes() {
		if i := slices.Index(c, "--idempotency-key"); i > 0 {
			keys = append(keys, c[i+1])
		}
	}
	if len(keys) != 2 || keys[0] == keys[1] {
		t.Errorf("keys = %q", keys)
	}
}

// a wake whose delivery is not proven exits 1 with the command that repeats the send under the same key
func TestSpawnWakeUnproven(t *testing.T) {
	old := tellWait
	tellWait = 10 * time.Millisecond
	t.Cleanup(func() { tellWait = old })
	for _, c := range []struct {
		name, start, state, want string
		sent                     bool
	}{
		{"not landed", `{"success":true,"id":"d-1"}`, "typed", "uncertain (typed)", true},
		{"failed", `{"success":true,"id":"d-1"}`, "failed", "failed: ", true},
		{"queued at the group cap", `{"success":true,"id":"d-1","status":"queued"}`, "landed", "queued", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, main, msg, _, _ := wakeSpawn(t, "-dispatcher", "stopped")
			testkit.Write(t, filepath.Join(f.dir, "start.json"), c.start)
			testkit.Write(t, filepath.Join(f.dir, "state"), c.state)
			var out, errb bytes.Buffer
			code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb)
			if code != 1 || !strings.Contains(out.String(), c.want) || !strings.Contains(out.String(), "not proven") {
				t.Errorf("exit %d: %s", code, out.String())
			}
			const cmd = "agent-deck -p personal session send --queue --json --idempotency-key "
			i := strings.LastIndex(out.String(), cmd) // the last one: before the wait the first key is printed too
			if i < 0 {
				t.Fatalf("no repeat command: %s", out.String())
			}
			key, rest, _ := strings.Cut(out.String()[i+len(cmd):], " ")
			if !strings.HasPrefix(rest, "--message-file "+msg+" d-1") {
				t.Errorf("no repeat command: %s", out.String())
			}
			ch := f.changes()
			// a failed send's key replays the failure, so the repeat gets another one
			if sent := len(ch) == 2; sent != c.sent || sent && slices.Contains(ch[1], key) != (c.state != "failed") {
				t.Errorf("key %q, calls = %q", key, ch)
			}
			if c.sent != strings.Contains(out.String(), "agent-deck -p personal session send-status s-1 --json") {
				t.Errorf("send-status hint: %s", out.String())
			}
			if c.sent == strings.Contains(out.String(), "is queued to start") || c.sent != strings.Contains(out.String(), "started session") {
				t.Errorf("start told wrong: %s", out.String())
			}
			if rows := wakeLogRows(t); len(rows) != 1 {
				t.Errorf("wake rows = %q", rows)
			}
		})
	}
}

// The repeat command carries the caller's session id: agent-deck then puts the same sender row on it in any terminal, so
// the text matches the key, and the empty line in front of the text stays under that row.
func TestSpawnWakeRepeatNamesItsSender(t *testing.T) {
	f, main, msg, _, _ := wakeSpawn(t, "-dispatcher", "stopped")
	testkit.Write(t, filepath.Join(f.dir, "start.json"), `{"success":true,"id":"d-1","status":"queued"}`)
	t.Setenv("AGENTDECK_INSTANCE_ID", "me-1")
	code, out := hordeRun("spawn", main, "--message-file", msg)
	if code != 1 || !strings.Contains(out, ": AGENTDECK_INSTANCE_ID=me-1 agent-deck -p personal session send --queue ") {
		t.Errorf("exit %d: %s", code, out)
	}
}

// The text is decided once: a listing that fails after the repeat file was written must not change what is sent, or
// agent-deck refuses the repeat as another text under the same key.
func TestSpawnWakeSendsWhatItsRepeatFileHolds(t *testing.T) {
	old := tellWait
	tellWait = 10 * time.Millisecond
	t.Cleanup(func() { tellWait = old })
	f, main, msg, _, row := wakeSpawn(t, "-dispatcher", "stopped")
	writeJSONFile(t, filepath.Join(f.dir, "rows.json"), []any{row, map[string]any{"id": "me-1", "tool": "claude"}})
	testkit.Write(t, filepath.Join(f.dir, "state"), "typed")
	t.Setenv("AGENTDECK_INSTANCE_ID", "me-1")
	bin, start := filepath.Join(filepath.Dir(f.dir), "bin", "agent-deck"), `cat "$FAKE/start.json"`
	script := testkit.Read(t, bin)
	if strings.Count(script, start) != 1 {
		t.Fatalf("fake agent-deck has no single %s", start)
	}
	testkit.Executable(t, bin, strings.Replace(script, start, start+`; rm "$FAKE/rows.json"`, 1))
	code, out := hordeRun("spawn", main, "--message-file", msg)
	_, rest, _ := strings.Cut(out, "--message-file ")
	repeat, _, _ := strings.Cut(rest, " ")
	if code != 1 || repeat == "" || repeat == msg {
		t.Fatalf("exit %d, repeat file %q: %s", code, repeat, out)
	}
	if sent, kept := testkit.Read(t, filepath.Join(f.dir, "sent")), testkit.Read(t, repeat); sent != kept || kept != "\nupdate the docs\n" {
		t.Errorf("sent %q, the repeat file holds %q", sent, kept)
	}
}

// anything but this repository's own settings and role text refuses: a session started without them is unrestricted
func TestSpawnWakeRefusals(t *testing.T) {
	show := func(paths ...string) map[string]any {
		var files []any
		for _, p := range paths {
			files = append(files, map[string]any{"path": p})
		}
		return map[string]any{"id": "d-1", "instructions_files": files}
	}
	for _, c := range []struct {
		name string
		prep func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) (rows []any, show any)
		want string
	}{
		{"no settings", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			delete(row, "extra_args")
			return []any{row}, nil
		}, "extra args"},
		{"other settings", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			row["extra_args"] = []string{"--settings", p.settings + "x"}
			return []any{row}, nil
		}, "extra args"},
		{"more arguments", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			row["extra_args"] = []string{"--settings", p.settings, "--settings", "/tmp/open.json"}
			return []any{row}, nil
		}, "extra args"},
		{"no instructions file", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			return []any{row}, map[string]any{"id": "d-1"}
		}, "instructions file"},
		{"another instructions file", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			return []any{row}, show(p.role, "/tmp/other.md")
		}, "instructions file"},
		{"unreadable session show", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			return []any{row}, "not an object"
		}, "session show"},
		{"show of another session", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			s := show(p.role)
			s["id"] = "d-2"
			return []any{row}, s
		}, "session show"},
		{"another directory", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			row["path"] = filepath.Join(main, "docs")
			return []any{row}, nil
		}, "not in the main checkout"},
		{"another tool", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			row["tool"] = "codex"
			return []any{row}, nil
		}, "tool codex"},
		{"two sessions", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			return []any{row, wakeRow("d-2", filepath.Base(main)+"-beck", main, "stopped", "--settings", p.settings)}, nil
		}, "-beck (d-2"},
		{"start fails", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			t.Setenv("FAKE_STARTFAIL", "1")
			return []any{row}, nil
		}, "session restart d-1"},
		{"never launched by the owner", func(t *testing.T, f *beckFake, main string, p beckPlan, row map[string]any) ([]any, any) {
			if err := os.Remove(filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl")); err != nil {
				t.Fatal(err)
			}
			if err := beckLog(main, "wake", "d-1", "x"); err != nil { // a wake is not the owner's word
				t.Fatal(err)
			}
			return []any{row}, nil
		}, "the owner never launched"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, main, msg, p, row := wakeSpawn(t, "-dispatcher", "stopped")
			rows, sh := c.prep(t, f, main, p, row)
			writeJSONFile(t, filepath.Join(f.dir, "rows.json"), rows)
			if sh != nil {
				writeJSONFile(t, filepath.Join(f.dir, "show.json"), sh)
			}
			before := testkit.Read(t, filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl"))
			var out, errb bytes.Buffer
			code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb)
			if code != 1 || !strings.Contains(out.String(), "spawn: refused") || !strings.Contains(out.String(), c.want) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			for _, ch := range f.changes() {
				if c.name != "start fails" || ch[1] != "start" {
					t.Errorf("called %q", ch)
				}
			}
			if after := testkit.Read(t, filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl")); after != before {
				t.Errorf("log grew: %s", after)
			}
		})
	}
}

func TestSpawnRefusesALiveDispatcher(t *testing.T) {
	for _, status := range []string{"running", "waiting", "idle"} {
		f, main, msg, _, _ := wakeSpawn(t, "-dispatcher", status)
		title := filepath.Base(main) + "-dispatcher"
		var out, errb bytes.Buffer
		code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb)
		if code != 1 || !strings.Contains(out.String(), "horde tell "+title+" --message-file ") {
			t.Errorf("%s: exit %d: %s", status, code, out.String())
		}
		testkit.Write(t, filepath.Join(f.dir, "current.json"), `{"id":"me","profile":"work"}`) // the caller is in another profile
		out.Reset()
		code = run([]string{"spawn", main, "--message-file", msg, "--profile", "personal"}, &out, &errb)
		if code != 1 || !strings.Contains(out.String(), "horde tell "+title+" --profile personal --message-file ") {
			t.Errorf("%s, other profile: exit %d: %s", status, code, out.String())
		}
		if ch := f.changes(); len(ch) != 0 {
			t.Errorf("called %q", ch)
		}
	}
}

// the repeat command is out before the wait, so a spawn killed while waiting leaves it; and a live session a wake reached
// just now is not handed to horde tell without a warning, whose own key would send the order twice
func TestSpawnWakeKilledWhileWaiting(t *testing.T) {
	f, main, msg, _, row := wakeSpawn(t, "-dispatcher", "stopped")
	var out, errb bytes.Buffer
	if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	key, send := strings.Index(out.String(), "--idempotency-key horde-wake-d-1-"), strings.Index(out.String(), "spawn: woke")
	if key < 0 || key > send {
		t.Errorf("no repeat command before the result: %s", out.String())
	}
	row["status"] = "waiting"
	writeJSONFile(t, filepath.Join(f.dir, "rows.json"), []any{row})
	out.Reset()
	if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 1 || !strings.Contains(out.String(), "woke it at ") || !strings.Contains(out.String(), "session output d-1") {
		t.Errorf("exit %d: %s", code, out.String())
	}
	log := filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl")
	testkit.Write(t, log, strings.ReplaceAll(testkit.Read(t, log), time.Now().Format("2006-"), "2001-"))
	out.Reset()
	if run([]string{"spawn", main, "--message-file", msg}, &out, &errb); strings.Contains(out.String(), "woke it at ") {
		t.Errorf("old wake named: %s", out.String())
	}
}

// the owner's own start still refuses a stopped session, and names the restart
func TestDispatcherStartNamesTheRestart(t *testing.T) {
	for status, want := range map[string]bool{"stopped": true, "running": false} {
		f, main, _, _, _ := wakeSpawn(t, "-dispatcher", status)
		var out, errb bytes.Buffer
		code := run([]string{"dispatcher", main}, &out, &errb)
		has := strings.Contains(out.String(), "agent-deck -p personal session restart "+filepath.Base(main)+"-dispatcher")
		if code != 1 || has != want || len(f.changes()) != 0 {
			t.Errorf("%s: exit %d: %s", status, code, out.String())
		}
	}
}

// othersDeny are the Edit deny rules of main's settings that name a path outside main.
func othersDeny(t *testing.T, main string) ([]string, error) {
	t.Helper()
	p, err := beckPrepare(main, false, false)
	if err != nil {
		return nil, err
	}
	var s struct{ Permissions struct{ Deny []string } }
	readJSON(t, p.settings, &s)
	return s.Permissions.Deny, nil
}

func TestBeckDeniesOtherRepositories(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	far, _ := testkit.Repo(t)
	parent := filepath.Dir(main)
	beside, paren := filepath.Join(parent, "beside"), filepath.Join(parent, "copy (2)")
	for _, d := range []string{beside, paren} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Write(t, filepath.Join(parent, "file.txt"), "x")
	target := t.TempDir()
	for link, to := range map[string]string{"self": main, "up": parent, "indocs": filepath.Join(main, "docs"), "dangling": parent + "/gone", "away": target, "again": beside} {
		if err := os.Symlink(to, filepath.Join(parent, link)); err != nil {
			t.Fatal(err)
		}
	}
	farLink := filepath.Join(t.TempDir(), "far")
	if err := os.Symlink(far, farLink); err != nil {
		t.Fatal(err)
	}
	reg := filepath.Join(os.Getenv("HORDE_HOME"), "repos")
	if err := os.MkdirAll(filepath.Dir(reg), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, reg, strings.Join([]string{main, far, farLink, beside}, "\n")+"\n")
	deny, err := othersDeny(t, main)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{far, beside, paren, repo.RealPath(target), filepath.Join(parent, "wt")} {
		n := 0
		for _, r := range deny {
			if r == "Edit(/"+d+"/**)" {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d rules for %s in %q", n, d, deny)
		}
	}
	for _, r := range deny { // nothing closes the dispatcher's own open entries
		dir, ok := strings.CutSuffix(strings.TrimPrefix(r, "Edit(/"), "/**)")
		if own := filepath.Join(main, "docs"); ok && (own == dir || strings.HasPrefix(own, dir+"/")) {
			t.Errorf("%q closes %s", r, own)
		}
		if strings.Contains(r, "dangling") {
			t.Errorf("rule %q", r)
		}
	}
}

// a registered repository inside main is another repository: closed; main's own worktree inside it is not
func TestBeckDeniesANestedRepository(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	nested, own := filepath.Join(main, "docs", "nested"), filepath.Join(main, ".worktrees", "x")
	testkit.Git(t, main, "init", "-q", nested)
	testkit.Git(t, main, "worktree", "add", "-q", "--detach", own)
	if err := os.MkdirAll(os.Getenv("HORDE_HOME"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(os.Getenv("HORDE_HOME"), "repos"), nested+"\n"+own+"\n")
	deny, err := othersDeny(t, main)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(deny, "Edit(/"+nested+"/**)") || slices.Contains(deny, "Edit(/"+own+"/**)") {
		t.Errorf("deny = %q", deny)
	}
}

// a checkout beside the Claude config directory keeps it open: the dispatcher's memory and session files live there
func TestBeckKeepsItsOwnDirsOpen(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	parent := filepath.Dir(main)
	t.Setenv("HOME", parent)
	for _, d := range []string{".claude/projects", ".local/share/claude-managed-settings", ".local/share/app", ".local/bin", "other"} {
		if err := os.MkdirAll(filepath.Join(parent, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Write(t, filepath.Join(parent, ".local/env"), "x")
	deny, err := othersDeny(t, main)
	if err != nil {
		t.Fatal(err)
	}
	// a directory that holds one of them is closed entry by entry around it
	for d, want := range map[string]bool{".claude/**": false, ".local/**": false, ".local/share/**": false, ".local/share/claude-managed-settings/**": false,
		".local/share/app/**": true, ".local/bin/**": true, ".local/env": true, "other/**": true} {
		if got := slices.Contains(deny, "Edit(/"+filepath.Join(parent, d)+")"); got != want {
			t.Errorf("%s denied = %v", d, got)
		}
	}
}

// a kept path may hold another one: a checkout inside a registered Claude config directory leaves that directory open
func TestBeckKeepsADirHoldingMainOpen(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	if err := os.MkdirAll(os.Getenv("HORDE_HOME"), 0o755); err != nil {
		t.Fatal(err)
	}
	// <config>/<dir>/main, then <config>/main, whose neighbours are the config directory's own entries
	for _, config := range []string{filepath.Dir(filepath.Dir(main)), filepath.Dir(main)} {
		t.Setenv("CLAUDE_CONFIG_DIR", config)
		other := filepath.Join(config, "other")
		if err := os.MkdirAll(filepath.Join(config, "projects"), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Git(t, main, "init", "-q", other)
		testkit.Write(t, filepath.Join(os.Getenv("HORDE_HOME"), "repos"), config+"\n"+other+"\n")
		deny, err := othersDeny(t, main)
		if err != nil {
			t.Fatal(err)
		}
		if r := "Edit(/" + filepath.Join(config, "projects") + "/**)"; slices.Contains(deny, r) {
			t.Errorf("%s closes the config directory's memory", r)
		}
		if r := "Edit(/" + other + "/**)"; !slices.Contains(deny, r) { // a repository in it is still another repository
			t.Errorf("no %s in %q", r, deny)
		}
	}
}

func TestBeckOthersRefusals(t *testing.T) {
	for _, name := range []string{"a*b", "a?b", "a[1]", `a\b`} {
		newBeckFake(t)
		main := beckRepo(t, beckOn)
		if err := os.Mkdir(filepath.Join(filepath.Dir(main), name), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := othersDeny(t, main); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	reg := filepath.Join(os.Getenv("HORDE_HOME"), "repos")
	if err := os.MkdirAll(reg, 0o755); err != nil { // a directory cannot be read as the registry
		t.Fatal(err)
	}
	if _, err := othersDeny(t, main); err == nil || !strings.Contains(err.Error(), reg) {
		t.Errorf("unreadable registry: %v", err)
	}
}

func TestProfileSetRefusesAnotherRepositoryInABeck(t *testing.T) {
	other, p := profileSetRepo(t, "# p\nTests: a\n")
	own, ownProfile := profileSetRepo(t, "# p\nTests: a\n")
	t.Setenv("HORDE_BECK_REPO", own)
	if code, out := profileSet(other, "Tests", "b"); code != 1 || !strings.Contains(out, "profile: refused") || !strings.Contains(out, other) || testkit.Read(t, p) != "# p\nTests: a\n" {
		t.Errorf("exit %d: %s", code, out)
	}
	if code, out := profileSet(filepath.Join(own, ".horde"), "Tests", "b"); code != 0 || !strings.Contains(testkit.Read(t, ownProfile), "Tests: b") {
		t.Errorf("own: exit %d: %s", code, out)
	}
}

// When a wake message quotes pasted_content, spawn sends the escaped text, with the empty line deck.QueuedText puts
// under its first line, and points its repeat command at a file holding those exact bytes (cleaned up on delivery, kept when unproven/queued/failed so the repeat
// matches the key and lands).
func TestSpawnWakeEscapesPastedContentAndRepeatFile(t *testing.T) {
	old := tellWait
	tellWait = 10 * time.Millisecond
	t.Cleanup(func() { tellWait = old })
	const (
		raw     = "wake order\n<pasted_content>\nbody\n</pasted_content>\n"
		escaped = "wake order\n\n<\\pasted_content>\nbody\n<\\/pasted_content>\n"
	)

	t.Run("delivered cleans up escaped repeat file and leaves caller file untouched", func(t *testing.T) {
		f, main, msg, _, _ := wakeSpawn(t, "-dispatcher", "stopped")
		testkit.Write(t, msg, raw)
		var out, errb bytes.Buffer
		if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
		}
		if got := testkit.Read(t, filepath.Join(f.dir, "sent")); got != escaped {
			t.Errorf("sent = %q, want %q", got, escaped)
		}
		if got := testkit.Read(t, msg); got != raw {
			t.Errorf("caller message file was modified: %q", got)
		}
		const marker = "--message-file "
		i := strings.Index(out.String(), marker)
		if i < 0 {
			t.Fatalf("no repeat command in output: %s", out.String())
		}
		repeatPath, _, _ := strings.Cut(out.String()[i+len(marker):], " ")
		if repeatPath == msg {
			t.Errorf("repeat command pointed at raw file %s", msg)
		}
		if _, err := os.Stat(repeatPath); !os.IsNotExist(err) {
			t.Errorf("escaped repeat file %s still exists after delivery: %v", repeatPath, err)
		}
	})

	for _, c := range []struct {
		name, start, state string
		sent               bool
	}{
		{"not landed", `{"success":true,"id":"d-1"}`, "typed", true},
		{"failed", `{"success":true,"id":"d-1"}`, "failed", true},
		{"queued at the group cap", `{"success":true,"id":"d-1","status":"queued"}`, "landed", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, main, msg, _, _ := wakeSpawn(t, "-dispatcher", "stopped")
			testkit.Write(t, msg, raw)
			testkit.Write(t, filepath.Join(f.dir, "start.json"), c.start)
			testkit.Write(t, filepath.Join(f.dir, "state"), c.state)
			var out, errb bytes.Buffer
			if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 1 {
				t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
			}
			const marker = "--message-file "
			i := strings.LastIndex(out.String(), marker)
			if i < 0 {
				t.Fatalf("no repeat command: %s", out.String())
			}
			repeatPath, _, _ := strings.Cut(out.String()[i+len(marker):], " ")
			if repeatPath == msg {
				t.Fatalf("repeat command pointed at raw file %s instead of escaped copy", msg)
			}
			if got := testkit.Read(t, repeatPath); got != escaped {
				t.Errorf("repeat file %s = %q, want %q", repeatPath, got, escaped)
			}
			if c.sent {
				if sent := testkit.Read(t, filepath.Join(f.dir, "sent")); sent != escaped {
					t.Errorf("sent = %q, want %q", sent, escaped)
				}
			}
		})
	}
}
