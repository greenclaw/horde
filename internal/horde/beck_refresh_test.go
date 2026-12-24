package horde

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

// refreshRepo is a registered repository whose dispatcher files a start has written; settings is the path of the first.
func refreshRepo(t *testing.T) (f *beckFake, main, settings string) {
	t.Helper()
	f = newBeckFake(t)
	t.Setenv(beckRepoEnv, "")
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	t.Chdir(t.TempDir())
	main = beckRepo(t, beckOn)
	if c, out, e := runCmd("init", main); c != 0 { // its additions to the profile come before the start
		t.Fatal(c, out, e)
	}
	p, err := beckPrepare(main, false, false)
	if err != nil {
		t.Fatal(err)
	}
	return f, main, p.settings
}

func initAllOut(t *testing.T) string {
	t.Helper()
	c, out, e := runCmd("init", "--all")
	if c != 0 {
		t.Fatalf("exit %d: %s%s", c, out, e)
	}
	return out + e
}

// swapIn replaces old by next in the file, once at least.
func swapIn(t *testing.T, path, old, next string) {
	t.Helper()
	text := testkit.Read(t, path)
	if !strings.Contains(text, old) {
		t.Fatalf("%s lacks %q", path, old)
	}
	testkit.Write(t, path, strings.ReplaceAll(text, old, next))
}

func TestInitAllRefreshesAnOutdatedDispatcher(t *testing.T) {
	f, main, settings := refreshRepo(t)
	role := strings.TrimSuffix(settings, ".json") + ".md"
	row := wakeRow("d-1", filepath.Base(main)+"-dispatcher", main, "idle")
	row["profile"] = "personal"
	writeJSONFile(t, filepath.Join(f.dir, "sessions.json"), []any{row})
	writeJSONFile(t, filepath.Join(f.dir, "rows.json"), []any{row})
	want, wantRole := testkit.Read(t, settings), testkit.Read(t, role)
	for name, spoil := range map[string]func(){
		"settings":  func() { swapIn(t, settings, "horde tell *", "horde old *") },
		"role":      func() { testkit.Write(t, role, "old role\n") },
		"role gone": func() { _ = os.Remove(role) },
	} {
		spoil()
		out := initAllOut(t)
		if testkit.Read(t, settings) != want || testkit.Read(t, role) != wantRole {
			t.Errorf("%s: files are not what a start writes", name)
		}
		if !strings.Contains(out, "dispatcher session "+filepath.Base(main)+"-dispatcher (d-1)") || !strings.Contains(out, "for certain after a restart: horde spawn "+main+" --restart") {
			t.Errorf("%s: output: %s", name, out)
		}
	}
	if len(f.changes()) != 0 {
		t.Errorf("a session was changed: %q", f.changes())
	}
}

func TestInitAllLeavesACurrentDispatcherAlone(t *testing.T) {
	_, _, settings := refreshRepo(t)
	before, err := os.Stat(settings)
	if err != nil {
		t.Fatal(err)
	}
	out := initAllOut(t)
	after, err := os.Stat(settings)
	if err != nil || !os.SameFile(before, after) || strings.Contains(out, "dispatcher") { // an atomic write makes another file
		t.Errorf("%v, output: %s", err, out)
	}
}

func TestInitAllLeavesTheFilesOfAnOffDispatcher(t *testing.T) {
	_, main, settings := refreshRepo(t)
	testkit.Write(t, settings, "old\n")
	swapIn(t, filepath.Join(main, ".horde", "profile.md"), "Dispatcher: on", "Dispatcher: off")
	if out := initAllOut(t); testkit.Read(t, settings) != "old\n" || strings.Contains(out, "dispatcher settings") {
		t.Errorf("output: %s", out)
	}
}

func TestInitAllMakesNoSettingsWithoutADispatcher(t *testing.T) {
	_, _, settings := refreshRepo(t)
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	if out := initAllOut(t); repo.FileExists(settings) || strings.Contains(out, "dispatcher settings") {
		t.Errorf("output: %s", out)
	}
}

func TestInitAllSaysWhyADispatcherIsNotRefreshed(t *testing.T) {
	_, main, settings := refreshRepo(t)
	profile := filepath.Join(main, ".horde", "profile.md")
	swapIn(t, settings, "horde tell *", "horde old *")
	old := testkit.Read(t, settings)
	testkit.Write(t, filepath.Join(main, "newfile"), "x\n")
	testkit.Git(t, main, "add", "newfile")
	before := testkit.Read(t, profile)
	out := initAllOut(t)
	if !strings.Contains(out, "dispatcher settings not refreshed: top-level entries in neither") || !strings.Contains(out, "newfile") || !strings.Contains(out, "horde dispatcher --on "+main) {
		t.Errorf("unsorted entry: %s", out)
	}
	if testkit.Read(t, settings) != old || testkit.Read(t, profile) != before {
		t.Error("unsorted entry: a file was written")
	}
	testkit.Git(t, main, "rm", "-q", "--cached", "newfile")
	if err := os.MkdirAll(filepath.Join(main, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, ".claude", "settings.json"), `{"permissions":{"allow":["Edit"]}}`)
	if out := initAllOut(t); !strings.Contains(out, "dispatcher settings not refreshed: ") || strings.Contains(out, "horde dispatcher --on") || testkit.Read(t, settings) != old {
		t.Errorf("project settings: %s", out)
	}
}

func TestInitAllNamesABrokenSettingsFile(t *testing.T) {
	_, _, settings := refreshRepo(t)
	whole := testkit.Read(t, settings)
	for _, text := range []string{whole[:len(whole)/2], "", "null\n"} {
		testkit.Write(t, settings, text)
		if out := initAllOut(t); strings.Count(out, "dispatcher settings not refreshed: ") != 1 || !strings.Contains(out, settings) || testkit.Read(t, settings) != text {
			t.Errorf("%.20q: output: %s", text, out)
		}
	}
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(settings, 0o755); err != nil { // unreadable, for root too
		t.Fatal(err)
	}
	if out := initAllOut(t); strings.Count(out, "dispatcher settings not refreshed: ") != 1 {
		t.Errorf("unreadable: output: %s", out)
	}
}

// the update may run without the CLAUDE_CONFIG_DIR the dispatcher was started with, or with another one
func TestInitAllKeepsTheConfigDirDenies(t *testing.T) {
	_, main, settings := refreshRepo(t)
	first, second := filepath.Join(t.TempDir(), "one"), filepath.Join(t.TempDir(), "two")
	t.Setenv("CLAUDE_CONFIG_DIR", first)
	if _, err := beckPrepare(main, false, false); err != nil {
		t.Fatal(err)
	}
	want := testkit.Read(t, settings)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if out := initAllOut(t); testkit.Read(t, settings) != want || strings.Contains(out, "dispatcher settings") {
		t.Errorf("a current file was changed: %s", out)
	}
	swapIn(t, settings, "horde tell *", "horde old *")
	initAllOut(t)
	if got := testkit.Read(t, settings); got != want {
		t.Errorf("settings = %s\nwant %s", got, want)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", second)
	initAllOut(t)
	var s struct {
		Sandbox     struct{ Filesystem struct{ DenyWrite []string } }
		Permissions struct{ Deny []string }
	}
	readJSON(t, settings, &s)
	for _, d := range []string{first, second, filepath.Join(os.Getenv("HOME"), ".claude")} {
		p := filepath.Join(d, "settings*.json")
		if !slices.Contains(s.Sandbox.Filesystem.DenyWrite, p) || !slices.Contains(s.Permissions.Deny, "Edit(/"+p+")") {
			t.Errorf("%s is not denied: %q", p, s.Sandbox.Filesystem.DenyWrite)
		}
	}
	both := testkit.Read(t, settings)
	t.Setenv("CLAUDE_CONFIG_DIR", first) // back and forth changes nothing more
	if out := initAllOut(t); testkit.Read(t, settings) != both || strings.Contains(out, "dispatcher settings") {
		t.Errorf("output: %s", out)
	}
}

// the dispatcher's own config directory beside the main checkout holds its memory: an update without the variable must not
// close it, nor pass over a settings file there that reopens the sandbox
func TestInitAllConfigDirBesideMain(t *testing.T) {
	_, main, settings := refreshRepo(t)
	dir := filepath.Join(filepath.Dir(main), "claude-config")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if _, err := beckPrepare(main, false, false); err != nil {
		t.Fatal(err)
	}
	want := testkit.Read(t, settings)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	swapIn(t, settings, "horde tell *", "horde old *")
	initAllOut(t)
	if got := testkit.Read(t, settings); got != want {
		t.Errorf("the config directory is closed: %v", strings.Contains(got, "Edit(/"+dir+"/**)"))
	}
	swapIn(t, settings, "horde tell *", "horde old *")
	old := testkit.Read(t, settings)
	for _, s := range []string{`{"permissions":{"allow":["Edit"]}}`, `{"sandbox":{"excludedCommands":["x"]}}`} {
		testkit.Write(t, filepath.Join(dir, "settings.json"), s)
		if out := initAllOut(t); !strings.Contains(out, "dispatcher settings not refreshed: "+filepath.Join(dir, "settings.json")) || testkit.Read(t, settings) != old {
			t.Errorf("%s: output: %s", s, out)
		}
	}
}

// a config directory only the updater uses stays as closed as the dispatcher's own start left it, at later updates too
func TestInitAllUpdatersConfigDirStaysClosed(t *testing.T) {
	for _, sub := range []string{"claude-config", "other/claude-config"} {
		t.Run(sub, func(t *testing.T) {
			_, main, settings := refreshRepo(t)
			dir := filepath.Join(filepath.Dir(main), sub)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			closed := filepath.Join(filepath.Dir(main), strings.Split(sub, "/")[0])
			if _, err := beckPrepare(main, false, false); err != nil {
				t.Fatal(err)
			}
			for _, env := range []string{dir, "", dir} {
				t.Setenv("CLAUDE_CONFIG_DIR", env)
				swapIn(t, settings, "horde tell *", "horde old *")
				initAllOut(t)
				got := testkit.Read(t, settings)
				if !strings.Contains(got, "Edit(/"+closed+"/**)") || !strings.Contains(got, "Edit(/"+dir+"/settings*.json)") || strings.Contains(got, "horde old *") {
					t.Errorf("updater with %q: %s", env, got)
				}
			}
		})
	}
}

// a horde profile set or --on that lands while the refresh plans must not be overwritten by the older plan: the refresh
// starts over, and gives up when it happens each time
func TestBeckRefreshYieldsToAConcurrentWriter(t *testing.T) {
	for _, c := range []struct{ name, write string }{
		{"profile once", `[ ! -f "$D/next" ] || mv "$D/next" "$PROFILE"`},
		{"settings once", `[ -f "$D/did" ] || { : > "$D/did"; sed 's|"denyWrite": \[|&"/x/settings*.json",|' "$SETTINGS" > "$D/s"; cat "$D/s" > "$SETTINGS"; }`},
		{"profile each time", `echo >> "$PROFILE"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, main, settings := refreshRepo(t)
			profile := filepath.Join(main, ".horde", "profile.md")
			swapIn(t, settings, "horde tell *", "horde old *")
			old := testkit.Read(t, settings)
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			testkit.Write(t, filepath.Join(bin, "next"), strings.Replace(testkit.Read(t, profile), "Code dirs: backend", "Code dirs: docs, backend", 1))
			testkit.Executable(t, filepath.Join(bin, "git"), fmt.Sprintf("#!/bin/sh\nD='%s' PROFILE='%s' SETTINGS='%s'\ncase \"$*\" in *ls-files*) %s ;; esac\nexec '%s' \"$@\"\n", bin, profile, settings, c.write, git))
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			var out, errb bytes.Buffer
			beckRefresh(main, &out, &errb)
			got := testkit.Read(t, settings)
			if c.name == "profile each time" {
				if got != old || out.String() != "dispatcher settings not refreshed: changed meanwhile: run horde init --all again\n" {
					t.Errorf("output: %s", out.String())
				}
				return
			}
			var mode beckMode
			if c.name == "settings once" { // the other writer's deny survives
				mode.configDirs = append([]string{"/x"}, beckConfigDirs()...)
				if !strings.Contains(got, `"/x/settings*.json"`) {
					t.Error("the concurrent write to the settings file is lost")
				}
			}
			p, err := beckPlanFirst(main, mode)
			if err != nil || got != string(p.settingsText) || strings.Contains(got, main+"/docs") != (c.name == "profile once") || !strings.HasPrefix(out.String(), "dispatcher settings refreshed") {
				t.Errorf("%v, output: %s", err, out.String())
			}
		})
	}
}

// a new folder beside the main checkout changes every dispatcher's file: no restart is asked for that
func TestInitAllNeighbourChangeNamesNoRestart(t *testing.T) {
	f, main, settings := refreshRepo(t)
	row := wakeRow("d-1", filepath.Base(main)+"-dispatcher", main, "idle")
	row["profile"] = "personal"
	writeJSONFile(t, filepath.Join(f.dir, "sessions.json"), []any{row})
	writeJSONFile(t, filepath.Join(f.dir, "rows.json"), []any{row})
	beside := filepath.Join(filepath.Dir(main), "neighbour")
	if err := os.Mkdir(beside, 0o755); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		out := initAllOut(t)
		if strings.Contains(testkit.Read(t, settings), "Edit(/"+beside+"/**)") != want || !strings.Contains(out, "dispatcher settings refreshed") || strings.Contains(out, "restart") {
			t.Errorf("output: %s", out)
		}
	}
	check(true)
	if err := os.Remove(beside); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestInitAllNamesSettingsOfUnregisteredRepositories(t *testing.T) {
	_, main, settings := refreshRepo(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(main, link); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(settings)
	put := func(name, main string) {
		text, _ := json.Marshal(map[string]any{"env": map[string]string{beckRepoEnv: main}})
		testkit.Write(t, filepath.Join(dir, name), string(text))
	}
	put("gone-1.json", "/nowhere/gone")
	put("linked-1.json", link)
	testkit.Write(t, filepath.Join(dir, "half-1.json"), "{")
	check := func() {
		t.Helper()
		out := initAllOut(t)
		if strings.Count(out, "dispatcher settings not refreshed: /nowhere/gone ") != 1 || strings.Count(out, "dispatcher settings not refreshed: "+link+" is an older path") != 1 || strings.Count(out, "half-1.json") != 1 {
			t.Errorf("output: %s", out)
		}
	}
	check()
	// an empty registry still names them
	if err := os.Remove(filepath.Join(os.Getenv("HORDE_HOME"), "repos")); err != nil {
		t.Fatal(err)
	}
	if out := initAllOut(t); !strings.Contains(out, "dispatcher settings not refreshed: "+main+" ") || !strings.Contains(out, "/nowhere/gone") {
		t.Errorf("empty registry: %s", out)
	}
}

// the dispatcher starts in the group its repository's sessions share
func TestBeckStartGroup(t *testing.T) {
	type row struct{ path, group string } // "@" in path is the main checkout, "^" in a group its parent folder's name, "~" its own in capitals
	for _, c := range []struct {
		name string
		rows []row
		pass []string
		want string // "" for the directory name
	}{
		{"one shared group", []row{{"@", "team"}, {"@/.worktrees/x", "team"}}, nil, "team"},
		{"a group shared with another repository", []row{{"@", "team/sub"}, {"/elsewhere/repo", "team/sub"}, {"/elsewhere/repo", "other"}}, nil, "team/sub"},
		{"two groups", []row{{"@", "team"}, {"@/.worktrees/x", "other"}}, nil, ""},
		{"one without a group", []row{{"@", "team"}, {"@", ""}}, nil, ""},
		{"only another repository's", []row{{"/elsewhere/repo", "team"}, {"@-2", "team"}}, nil, ""},
		{"a repository inside", []row{{"@/inner", "team"}}, nil, ""},
		{"agent-deck's default", []row{{"@", "^"}}, nil, ""},
		{"the default an executor inherited", []row{{"@/.worktrees/x", "^"}}, nil, ""},
		{"the default of a tree", []row{{"@/.worktrees/x", "x"}}, nil, ""},
		{"the default, as agent-deck spells a group", []row{{"@/.worktrees/My Tree.x", "my-tree-x"}}, nil, ""},
		{"the repository's name, spelled another way", []row{{"@", "~"}}, nil, "~"},
		{"a group in another script", []row{{"@/.worktrees/задача", "команда"}}, nil, "команда"},
		{"the default in another script", []row{{"@/.worktrees/Моя задача", "моя-задача"}}, nil, ""},
		{"agent-deck's group for none", []row{{"@", "my-sessions"}}, nil, ""},
		{"none", nil, nil, ""},
		{"a group after --", []row{{"@", "team"}}, []string{"--", "-g", "mine"}, "mine"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newBeckFake(t)
			main := beckRepo(t, beckOn)
			if err := os.MkdirAll(filepath.Join(main, "inner", ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			rows := []map[string]any{}
			for i, r := range c.rows {
				rows = append(rows, map[string]any{"id": fmt.Sprint("s", i), "title": fmt.Sprint("t", i), "status": "stopped",
					"path": strings.Replace(r.path, "@", main, 1), "group": strings.NewReplacer("^", filepath.Base(filepath.Dir(main)), "~", strings.ToUpper(filepath.Base(main))).Replace(r.group)})
			}
			writeJSONFile(t, filepath.Join(f.dir, "rows.json"), rows)
			if c, out, e := runCmd(append([]string{"dispatcher", main}, c.pass...)...); c != 0 {
				t.Fatalf("exit %d: %s%s", c, out, e)
			}
			want := strings.Replace(c.want, "~", strings.ToUpper(filepath.Base(main)), 1)
			if want == "" {
				want = filepath.Base(main)
			}
			l := f.launches()
			if len(l) != 1 {
				t.Fatalf("launches = %q", l)
			}
			got := ""
			for i, a := range l[0] { // agent-deck takes the last one
				if a == "-g" {
					got = l[0][i+1]
				}
			}
			if got != want {
				t.Errorf("group = %q, want %q", got, want)
			}
		})
	}
}
