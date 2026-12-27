package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/ship"
	"github.com/greenclaw/horde/internal/testkit"
)

// no test of this package opens a real window: one that wants the fake osascript sets borderOS itself (allowFake)
func init() { borderOS = "none" }

const beckOnKeys = beckOn + "Docker: none <!-- kept -->\nShip command (the lead; `{pr}`): none\nPost-accept paths: none\nRegenerable: none\n"

// windowRepo is allowFake and another repository with the given profile.
func windowRepo(t *testing.T, profile string) (f *beckFake, own, main, path string) {
	t.Helper()
	f, own = allowFake(t)
	main = repo.RealPath(beckRepo(t, profile))
	return f, own, main, filepath.Join(main, ".horde", "profile.md")
}

func settingsFiles(main string) (settings, role string) {
	dir := filepath.Join(os.Getenv("HORDE_HOME"), "beck")
	return filepath.Join(dir, beckID(main)+".json"), filepath.Join(dir, beckID(main)+".md")
}

func beckLogText(t *testing.T) string {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl"))
	return string(data)
}

// each guarded key goes through the window, with the dispatcher on and off; a value its reader refuses opens none
func TestProfileSetAsksTheOwner(t *testing.T) {
	for _, c := range []struct {
		key, old, good, opens string
		bad                   map[string]string // value: the reason told
		badOn                 map[string]string // refused only while the dispatcher is on
	}{
		{"Docker", "none", "clean-up acm-feature-task-*", "takes its unnamed volumes with it, for good",
			map[string]string{"clean-up *": "bad pattern", "acm-*": "neither none nor", "clean-up task-*": "other projects"}, nil},
		{"Post-accept paths", "none", "docs/**, *.md", "after acceptance",
			map[string]string{"docs/[": "docs/[", "docs[/**": "docs[", "None": "None", "TODO": "TODO", "`docs/**`": "quotes"}, nil},
		{"Regenerable", "none", "backend/gen.txt -> make gen", "horde gate runs",
			map[string]string{"backend/gen.txt": "has no", "/a -> make": "absolute path", "None": "None"}, map[string]string{"backend/g -> sh docs/gen.sh": "could write"}},
		{"Ship command", "none", "make ship {pr}", "horde ship runs",
			map[string]string{"make ship\tx": "character", "make ship <!-- x": "<!--", "TODO": "TODO", "'a b c'": "quotes"}, map[string]string{"docs/ship.sh {pr}": "could write"}},
		{"Ship command", "none", "pr-merge", "merges the accepted pull request on GitHub", nil, nil},
		{"Code dirs", "backend, *.go", "backend, *.go, extra", "may not write",
			map[string]string{"../x": "clean path", "backend/*.py": "one path", ",": "no entry"}, map[string]string{"backend": "main.go", "none": "nothing closed"}},
		{"Open dirs", "docs, .horde", "docs, .horde, notes", "may write",
			map[string]string{"/abs": "clean path", "docs/../x": "clean path"}, map[string]string{".horde": "docs"}},
	} {
		for _, state := range []string{"on", "off"} {
			t.Run(c.key+" "+state, func(t *testing.T) {
				f, _, main, p := windowRepo(t, strings.Replace(beckOnKeys, "Beck: on", "Beck: "+state, 1))
				before := tree(t, main, os.Getenv("HORDE_HOME"))
				bad := map[string]string{}
				for v, why := range c.bad {
					bad[v] = why
				}
				if state == "on" {
					for v, why := range c.badOn {
						bad[v] = why
					}
				}
				for v, why := range bad {
					code, out := profileSet(main, c.key, v)
					if code != 1 || !strings.Contains(out, "profile: refused") || !strings.Contains(out, why) || f.asked() != "" {
						t.Errorf("%q: exit %d: %s, asked %q", v, code, out, f.asked())
					}
				}
				if tree(t, main, os.Getenv("HORDE_HOME")) != before {
					t.Error("a bad value wrote something")
				}
				code, out := profileSet(main, strings.ToLower(c.key), c.good)
				if code != 0 || !strings.Contains(out, "profile: "+c.key+": "+c.old+" -> "+c.good) {
					t.Fatalf("exit %d: %s", code, out)
				}
				a := strings.Split(f.asked(), "\x1f")
				if len(a) < 9 || !strings.Contains(a[6], "session chief (agent-deck profile personal)") {
					t.Fatalf("asked = %q", a)
				}
				for _, w := range []string{main, c.key, c.old, c.good, c.opens} {
					if !strings.Contains(a[7], w) {
						t.Errorf("the window lacks %q: %q", w, a[7])
					}
				}
				got := testkit.Read(t, p)
				if !strings.Contains(got, ": "+c.good) || strings.Count(got, c.key) != 1 || c.key == "Docker" && !strings.Contains(got, "<!-- kept -->") {
					t.Errorf("profile:\n%s", got)
				}
				settings, role := settingsFiles(main)
				if on := state == "on"; exists(settings) != on || exists(role) != on {
					t.Errorf("settings %v, role %v", exists(settings), exists(role))
				}
				log := beckLogText(t)
				if state == "on" != (strings.Contains(log, `"event":"profile-set"`) && strings.Contains(log, `"session":"c-1"`) && strings.Contains(log, `"title":"chief"`)) {
					t.Errorf("log: %s", log)
				}
				if state == "on" && c.key == "Docker" && !strings.Contains(testkit.Read(t, role), "horde docker list") {
					t.Error("the role file does not know the new value")
				}
			})
		}
	}
}

// a No, no answer, every error and no time for the window write nothing
func TestProfileSetWithoutAYesWritesNothing(t *testing.T) {
	for _, c := range []struct{ name, answer, exit, os string }{
		{"no", "no", "0", "darwin"}, {"time limit", "timeout", "0", "darwin"}, {"early yes", "early", "0", "darwin"},
		{"error after a yes", "yes", "1", "darwin"}, {"no macOS", "yes", "0", "linux"}, {"no time", "yes", "0", "darwin"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, main, _ := windowRepo(t, beckOnKeys)
			t.Setenv("FAKE_ANSWER", c.answer)
			t.Setenv("FAKE_ASKEXIT", c.exit)
			borderOS = c.os
			if c.name == "no time" {
				old := allowLimit
				allowLimit = time.Second
				t.Cleanup(func() { allowLimit = old })
			}
			before := tree(t, main, os.Getenv("HORDE_HOME"))
			if code, out := profileSet(main, "Docker", "clean-up acme-*"); code != 1 || !strings.Contains(out, "refused") || !strings.Contains(out, "nothing was") {
				t.Errorf("exit %d: %s", code, out)
			}
			profileChecks.Wait() // "no time" leaves its check running, which writes into the fake's directory
			if tree(t, main, os.Getenv("HORDE_HOME")) != before {
				t.Error("something was written")
			}
		})
	}
}

// what the window was made from must still hold after the Yes
func TestProfileSetChangedDuringTheWindow(t *testing.T) {
	for name, during := range map[string]string{
		"the key itself": "echo 'Docker: clean-up other-*' > \"$CHANGED/.horde/profile.md\"",
		"another line":   "echo 'Docs: x' >> \"$CHANGED/.horde/profile.md\"",
		"gone":           "rm \"$CHANGED/.horde/profile.md\"",
		"new code dir":   "mkdir \"$CHANGED/new\"; echo x > \"$CHANGED/new/a\"; git -C \"$CHANGED\" add new",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, main, p := windowRepo(t, beckOnKeys)
			t.Setenv("CHANGED", main)
			t.Setenv("FAKE_DURING", during)
			code, out := profileSet(main, "Docker", "clean-up acme-*")
			if code != 1 || !strings.Contains(out, "nothing was written") {
				t.Errorf("exit %d: %s", code, out)
			}
			if data, _ := os.ReadFile(p); strings.Contains(string(data), "acme") {
				t.Errorf("written: %s", data)
			}
			if settings, _ := settingsFiles(main); exists(settings) || beckLogText(t) != "" {
				t.Error("settings or a log row were written")
			}
		})
	}
}

// a dispatcher proposes a guarded key of another repository, whatever the value, only through the window and only where
// that repository's sessions are in its own agent-deck profile
func TestProfileSetOfAnotherRepository(t *testing.T) {
	f, own, main, p := windowRepo(t, strings.Replace(beckOnKeys, "Post-accept paths: none", "Post-accept paths: docs/**", 1))
	t.Setenv(beckRepoEnv, own)
	before := testkit.Read(t, p)
	for _, args := range [][]string{{"Lint", "x"}, {"Ship by gate", "on"}, {"Dispatcher", "off"}} {
		if code, out := profileSet(main, args...); code != 1 || !strings.Contains(out, "refused") || f.asked() != "" {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), `[{"id":"w-1","title":"secret-title","path":"`+main+`","profile":"work"}]`)
	code, out := profileSet(main, "Docker", "clean-up acme-*")
	if code != 1 || !strings.Contains(out, "another agent-deck profile") || strings.Contains(out, "secret-title") || f.asked() != "" || testkit.Read(t, p) != before {
		t.Errorf("exit %d: %s", code, out)
	}
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), `[{"id":"d-1","title":"other","path":"`+main+`","profile":"personal"}]`)
	if code, out := profileSet(main, "Post-accept paths", "none"); code != 0 || f.asked() == "" { // narrowing, but not its own repository
		t.Errorf("exit %d: %s, asked %q", code, out, f.asked())
	}
	// a value file is the caller's: read from its own repository, never from the other one
	mine, theirs := filepath.Join(own, "v.txt"), filepath.Join(main, "v.txt")
	testkit.Write(t, mine, "clean-up acme-*\n")
	testkit.Write(t, theirs, "clean-up acme-*\n")
	if code, out := profileSet(main, "Docker", "--value-file", theirs); code != 1 || !strings.Contains(out, "outside the main checkout") {
		t.Errorf("exit %d: %s", code, out)
	}
	if code, out := profileSet(main, "Docker", "--value-file", mine); code != 0 || profileField(testkit.Read(t, p), "Docker") != "clean-up acme-*" {
		t.Errorf("exit %d: %s", code, out)
	}
}

// who asks stands in the window; a running dispatcher that needs the new settings is named with the way to restart it
func TestProfileSetCallersAndRestarts(t *testing.T) {
	for _, who := range []string{"coordinator", "dispatcher", "own terminal", "terminal", "other profile"} {
		t.Run(who, func(t *testing.T) {
			f, own, main, _ := windowRepo(t, beckOnKeys)
			name, profile := filepath.Base(main), "personal"
			if who == "other profile" {
				profile = "work"
			}
			rows := []map[string]any{wakeRow("d-1", name+"-dispatcher", main, "idle"), wakeRow("d-2", name+"-docs-dispatcher", main, "waiting"),
				wakeRow("d-3", name+"-old-dispatcher", main, "stopped")}
			allowRows(t, f, own, rows...)
			if who == "other profile" { // the caller sits in main, whose dispatchers are of the other profile
				allowRows(t, f, main, rows...)
			}
			for _, r := range rows {
				r["profile"] = profile
			}
			writeJSONFile(t, filepath.Join(f.dir, "sessions.json"), rows)
			caller := "session chief (agent-deck profile personal)"
			switch who {
			case "dispatcher":
				t.Setenv(beckRepoEnv, main)
				t.Chdir(main)
			case "terminal", "own terminal":
				if err := os.Remove(filepath.Join(f.dir, "current.json")); err != nil {
					t.Fatal(err)
				}
				t.Setenv("AGENTDECK_INSTANCE_ID", "")
				caller = "a terminal"
				if who == "own terminal" {
					t.Chdir(main)
				}
			}
			code, out := profileSet(main, "Docker", "clean-up acme-*")
			if code != 0 || !strings.Contains(f.asked(), "Asked by "+caller) {
				t.Fatalf("exit %d: %s, asked %q", code, out, f.asked())
			}
			on := "horde dispatcher --on " + main
			switch who {
			case "coordinator", "terminal":
				if !strings.Contains(out, "horde spawn "+main+" --restart --message-file") || !strings.Contains(out, "horde spawn "+main+" --name docs --restart --message-file") || strings.Contains(out, "d-3") {
					t.Errorf("output: %s", out)
				}
			case "dispatcher", "own terminal":
				if !strings.Contains(out, "coordinator of another repository") || !strings.Contains(out, on) {
					t.Errorf("output: %s", out)
				}
			case "other profile":
				if strings.Contains(out, "d-1") || strings.Contains(out, "horde spawn") || !strings.Contains(out, on) {
					t.Errorf("output: %s", out)
				}
			}
			if len(f.changes()) != 0 {
				t.Errorf("called %q", f.changes())
			}
			// a key that is in neither the settings nor the role text needs no restart
			if code, out := profileSet(main, "Post-accept paths", "docs/**"); code != 0 || strings.Contains(out, "restart") {
				t.Errorf("exit %d: %s", code, out)
			}
		})
	}
}

// what the window shows is what horde ship runs, also when the value holds a parenthesis and a colon
func TestProfileSetShipCommandAsItRuns(t *testing.T) {
	const value = "make (x): sh docs/y"
	f, _, main, p := windowRepo(t, "Dispatcher: off\n")
	if code, out := profileSet(main, "Ship command", value); code != 0 || !strings.Contains(f.asked(), value) {
		t.Errorf("exit %d: %s", code, out)
	}
	if got := ship.ShipCommand(p); got != value {
		t.Errorf("horde ship reads %q", got)
	}
}

// the readers find a key by its exact spelling: a yes for a line they do not see would set nothing
func TestProfileSetLineTheReadersMiss(t *testing.T) {
	for key, value := range map[string]string{"Regenerable": "backend/gen.txt -> make gen", "Post-accept paths": "docs/**", "Ship command": "make ship", "Docker": "clean-up acme-*"} {
		text := "Dispatcher: off\n" + strings.ToLower(key) + ": none\n"
		f, _, main, p := windowRepo(t, text)
		if code, out := profileSet(main, key, value); code != 1 || !strings.Contains(out, "by hand") || f.asked() != "" {
			t.Errorf("%s: exit %d: %s", key, code, out)
		}
		if got := testkit.Read(t, p); got != "# profile\n"+text {
			t.Errorf("%s: profile %s", key, got)
		}
	}
}

// the settings on disk may be newer than the running dispatcher (a refused restart makes them anew): the same set again
// still names the restart
func TestProfileSetNamesTheRestartAgain(t *testing.T) {
	f, own, main, _ := windowRepo(t, beckOnKeys)
	row := wakeRow("d-1", filepath.Base(main)+"-dispatcher", main, "idle")
	allowRows(t, f, own, row)
	row["profile"] = "personal"
	writeJSONFile(t, filepath.Join(f.dir, "sessions.json"), []any{row})
	for range 2 {
		if code, out := profileSet(main, "Docker", "clean-up acme-*"); code != 0 || !strings.Contains(out, "--restart") {
			t.Errorf("exit %d: %s", code, out)
		}
	}
}

func TestProfileRestartsStripsSingleDispatcherSuffix(t *testing.T) {
	f, own, main, _ := windowRepo(t, beckOnKeys)
	rows := []map[string]any{
		wakeRow("d-new", beckTitle(main, "beck"), main, "idle"),
		wakeRow("d-old", beckOldTitle(main, "beck"), main, "waiting"),
	}
	allowRows(t, f, own, rows...)
	for _, r := range rows {
		r["profile"] = "personal"
	}
	writeJSONFile(t, filepath.Join(f.dir, "sessions.json"), rows)

	code, out := profileSet(main, "Docker", "clean-up acme-*")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, id := range []string{"d-new", "d-old"} {
		want := "(" + id + ") takes the new settings for certain after a restart: horde spawn " + main + " --name beck --restart --message-file <file>"
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	// Repos named app-beck or app-dispatcher with default (new and old) or --name beck titles must keep their repo suffix.
	for _, repoName := range []string{"app-beck", "app-dispatcher"} {
		named := filepath.Join(t.TempDir(), repoName)
		if err := os.MkdirAll(named, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Git(t, named, "init", "-q", "-b", "main")
		named = repo.RealPath(named)
		rRows := []map[string]any{
			wakeRow("d-new", beckTitle(named, ""), named, "idle"),
			wakeRow("d-old", beckOldTitle(named, ""), named, "waiting"),
			wakeRow("d-part-new", beckTitle(named, "beck"), named, "idle"),
			wakeRow("d-part-old", beckOldTitle(named, "beck"), named, "waiting"),
		}
		allowRows(t, f, own, rRows...)
		for _, r := range rRows {
			r["profile"] = "personal"
		}
		writeJSONFile(t, filepath.Join(f.dir, "sessions.json"), rRows)
		got := profileRestarts("profile", named, "personal", tellRow{})
		for _, tc := range []struct{ id, want string }{
			{"d-new", "horde spawn " + named + " --restart --message-file <file>"},
			{"d-old", "horde spawn " + named + " --restart --message-file <file>"},
			{"d-part-new", "horde spawn " + named + " --name beck --restart --message-file <file>"},
			{"d-part-old", "horde spawn " + named + " --name beck --restart --message-file <file>"},
		} {
			line := "(" + tc.id + ") takes the new settings for certain after a restart: " + tc.want
			if !strings.Contains(got, line) {
				t.Errorf("%s %s restart hint missing %q:\n%s", repoName, tc.id, line, got)
			}
		}
	}
}

// a session of another agent-deck profile gets no window for a repository of this one, dispatcher or not; its own
// repository stays open to it even with sessions of both profiles there
func TestProfileSetPlainSessionOfAnotherProfile(t *testing.T) {
	f, own, main, p := windowRepo(t, beckOnKeys)
	before := testkit.Read(t, p)
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), `[{"id":"w-1","title":"secret-title","path":"`+main+`","profile":"work"}]`)
	if code, out := profileSet(main, "Docker", "clean-up acme-*"); code != 1 || !strings.Contains(out, "another agent-deck profile") || strings.Contains(out, "secret-title") || f.asked() != "" || testkit.Read(t, p) != before {
		t.Errorf("exit %d: %s", code, out)
	}
	// the current directory makes no repository the session's own, with HORDE_BECK_REPO or without
	t.Run("cd", func(t *testing.T) {
		t.Chdir(main)
		for _, dispatcher := range []string{"", own} {
			t.Setenv(beckRepoEnv, dispatcher)
			var out, errb bytes.Buffer
			code := run([]string{"profile", "set", "Docker", "clean-up acme-*"}, &out, &errb)
			if code != 1 || !strings.Contains(out.String(), "another agent-deck profile") || f.asked() != "" || testkit.Read(t, p) != before {
				t.Errorf("%s=%q: exit %d: %s%s", beckRepoEnv, dispatcher, code, out.String(), errb.String())
			}
		}
	})
	if err := os.MkdirAll(filepath.Join(own, ".horde"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(own, ".horde", "profile.md"), "Dispatcher: off\nDocker: none\n")
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), `[{"id":"w-1","title":"x","path":"`+own+`","profile":"work"}]`)
	if code, out := profileSet(own, "Docker", "clean-up acme-*"); code != 0 || f.asked() == "" {
		t.Errorf("own: exit %d: %s", code, out)
	}
}

// a session that cannot be told is not passed off as a terminal
func TestProfileSetUnknownCaller(t *testing.T) {
	f, _, main, _ := windowRepo(t, beckOnKeys)
	t.Setenv("FAKE_CURRENT_BROKEN", "1")
	t.Setenv("AGENTDECK_INSTANCE_ID", "c-1")
	if code, out := profileSet(main, "Docker", "clean-up acme-*"); code != 1 || !strings.Contains(out, "refused") || f.asked() != "" {
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestProfileSetSettingsFailAfterTheKey(t *testing.T) {
	_, _, main, p := windowRepo(t, beckOnKeys)
	settings, _ := settingsFiles(main)
	if err := os.MkdirAll(filepath.Join(settings, "x"), 0o755); err != nil { // no file can take its place
		t.Fatal(err)
	}
	code, out := profileSet(main, "Docker", "clean-up acme-*")
	if code != 1 || !strings.Contains(out, "Docker was written") || !strings.Contains(out, "settings and role files were not") {
		t.Errorf("exit %d: %s", code, out)
	}
	if profileField(testkit.Read(t, p), "Docker") != "clean-up acme-*" {
		t.Error("the key was not written")
	}
}

func TestProfileSetHiddenCharacters(t *testing.T) {
	f, _, main, p := windowRepo(t, beckOnKeys)
	before := testkit.Read(t, p)
	for _, v := range []string{"docs/**\u200b", "docs/\u202e**", "do\u200dcs/**", "docs/**\r", "docs/\x07**"} {
		if code, out := profileSet(main, "Post-accept paths", v); code != 1 || !strings.Contains(out, "character") || f.asked() != "" {
			t.Errorf("%q: exit %d: %s", v, code, out)
		}
	}
	if testkit.Read(t, p) != before {
		t.Error("written")
	}
}

// what needed no window needs none now, and the dispatcher's own switch is refused with the commands that set it
func TestProfileSetWithoutAWindow(t *testing.T) {
	f, _, main, _ := windowRepo(t, beckOnKeys)
	for _, args := range [][]string{{"Docker", "none"}, {"Regenerable", "none"}, {"Post-accept paths", "none"}, {"Ship command", "none"}, {"Ship command", "merge"}, {"Lint", "x"}} {
		if code, out := profileSet(main, args...); code != 0 || f.asked() != "" {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
	for _, key := range []string{"Dispatcher", "Beck", "- dispatcher (x)"} {
		code, out := profileSet(main, key, "off")
		if code != 1 || !strings.Contains(out, "horde dispatcher --on|--off") || !strings.Contains(out, "horde allow") || f.asked() != "" {
			t.Errorf("%s: exit %d: %s", key, code, out)
		}
	}
	if code, out := profileSet(main, "Ship commandX", "merge"); code != 1 || f.asked() != "" {
		t.Errorf("exit %d: %s", code, out)
	}
}
