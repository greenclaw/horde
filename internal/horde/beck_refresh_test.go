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
	wantSet := `horde profile set "Code dirs" 'backend, *.go, newfile' --dir ` + beckQuote(main) + ";"
	wantOn := "horde dispatcher --on " + beckQuote(main)
	setIdx, onIdx := strings.Index(out, wantSet), strings.Index(out, wantOn)
	if !strings.Contains(out, "dispatcher settings not refreshed: top-level entries in neither") || !strings.Contains(out, "newfile") ||
		setIdx < 0 || onIdx < 0 || setIdx >= onIdx || !strings.Contains(out, "owner's window") || !strings.Contains(out, `'docs, .horde, newfile'`) {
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

// shellParseHorde runs cmd through sh -c with a fake horde on PATH that records its argv NUL-separated.
func shellParseHorde(t *testing.T, cmd string) []string {
	t.Helper()
	bin := t.TempDir()
	out := filepath.Join(bin, "argv")
	testkit.Executable(t, filepath.Join(bin, "horde"), "#!/bin/sh\nprintf '%s\\0' \"$@\" > '"+out+"'\n")
	c := exec.Command("sh", "-c", cmd)
	c.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	if res, err := c.CombinedOutput(); err != nil {
		t.Fatalf("sh -c %q failed: %v: %s", cmd, err, res)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("sh -c %q did not invoke horde: %v", cmd, err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
}

func TestBeckRefreshUnsortedLineCases(t *testing.T) {
	main := "/repo/app"
	on := "horde dispatcher --on " + beckQuote(main)
	for _, c := range []struct {
		name, main, code, open string
		names                  []string
		want                   []string
		notWant                []string
	}{
		{"one dir", main, "backend", "docs, .horde", []string{"newdir"},
			[]string{`horde profile set "Code dirs" 'backend, newdir' --dir /repo/app;`, `'docs, .horde, newdir'`}, nil},
		{"two dirs", main, "backend, src", "docs, .horde, notes", []string{"alpha", "beta"},
			[]string{`horde profile set "Code dirs" 'backend, src, alpha, beta' --dir /repo/app;`, `'docs, .horde, notes, alpha, beta'`}, nil},
		{"space in name", main, "backend", "", []string{"my dir"},
			[]string{`horde profile set "Code dirs" 'backend, my dir' --dir /repo/app;`, `'docs, .horde, my dir'`}, nil},
		{"space in main path", "/repo/my app", "backend", "docs, .horde", []string{"newdir"},
			[]string{`horde profile set "Code dirs" 'backend, newdir' --dir '/repo/my app';`}, nil},
		{"empty code dirs", main, "", "", []string{"newdir"},
			[]string{`horde profile set "Code dirs" newdir --dir /repo/app;`, `'docs, .horde, newdir'`}, []string{`', newdir`, `", newdir`}},
		{"none code and open dirs", main, "none", "none", []string{"newdir"},
			[]string{`horde profile set "Code dirs" newdir --dir /repo/app;`, "e.g. newdir,"}, []string{`', newdir`, `", newdir`, "none,"}},
		{"backtick in name", main, "backend", "docs, .horde", []string{"a`id`b"},
			[]string{`horde profile set "Code dirs" --value-file FILE --dir /repo/app;`, "put the current list plus the new names in FILE", "full list (current + new)"}, []string{"a`id`b", "<file>"}},
		{"single quote in name", main, "backend", "docs, .horde", []string{"a'b"},
			[]string{`horde profile set "Code dirs" --value-file FILE --dir /repo/app;`, "put the current list plus the new names in FILE"}, []string{"a'b", "<file>"}},
		{"double quote in name", main, "backend", "docs, .horde", []string{`a"b`},
			[]string{`horde profile set "Code dirs" --value-file FILE --dir /repo/app;`, "put the current list plus the new names in FILE"}, []string{`a"b`, "<file>"}},
		{"cmd sub in name", main, "backend", "docs, .horde", []string{"$(id)"},
			[]string{`horde profile set "Code dirs" --value-file FILE --dir /repo/app;`, "put the current list plus the new names in FILE"}, []string{"$(id)", "<file>"}},
		{"leading backtick in name", main, "backend", "docs, .horde", []string{"`newdir`"},
			[]string{"the owner's " + on + " sorts them"}, []string{"horde profile set"}},
		{"newline in name", main, "backend", "docs, .horde", []string{"a\nb"},
			[]string{"the owner's " + on + " sorts them"}, []string{"horde profile set"}},
		{"comma in name", main, "backend", "docs, .horde", []string{"a,b"},
			[]string{"the owner's " + on + " sorts them"}, []string{"horde profile set"}},
		{"glob in new name", main, "backend", "docs, .horde", []string{"a*"},
			[]string{"the owner's " + on + " sorts them"}, []string{"horde profile set"}},
		{"todo-only empty code dirs", main, "", "docs, .horde", []string{"TODOdir"},
			[]string{`horde profile set "Code dirs" --value-file FILE --dir /repo/app;`, "put the current list plus the new names in FILE"}, []string{"`TODOdir`", "<file>"}},
		{"none as only new name", main, "", "docs, .horde", []string{"none"},
			[]string{"the owner's " + on + " sorts them"}, []string{"horde profile set"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			caseOn := "horde dispatcher --on " + beckQuote(c.main)
			got := beckUnsortedHint(c.main, c.code, c.open, c.names, caseOn)
			if strings.ContainsAny(got, "\n\r") {
				t.Errorf("multi-line hint: %q", got)
			}
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("got %q, want substring %q", got, w)
				}
			}
			for _, bad := range c.notWant {
				if strings.Contains(got, bad) {
					t.Errorf("got %q, must not contain %q", got, bad)
				}
			}
			if strings.Contains(got, "horde profile set") {
				if setIdx, onIdx := strings.Index(got, "horde profile set"), strings.Index(got, caseOn); setIdx >= onIdx {
					t.Errorf("profile set must come before dispatcher --on: %q", got)
				}
				if !strings.Contains(got, "owner's window") || !strings.Contains(got, `"Open dirs"`) {
					t.Errorf("missing window or Open dirs note: %q", got)
				}
			}
			if strings.Contains(got, "--value-file FILE") {
				cmd, _, _ := strings.Cut(got, ";")
				argv := shellParseHorde(t, cmd+";")
				wantArgv := []string{"profile", "set", "Code dirs", "--value-file", "FILE", "--dir", c.main}
				if !slices.Equal(argv, wantArgv) {
					t.Errorf("shell-parsed %q = %q, want %q", cmd, argv, wantArgv)
				}
			}
		})
	}
}

func TestInitAllUnsortedLineEscapesNewlineInEntry(t *testing.T) {
	_, main, settings := refreshRepo(t)
	swapIn(t, settings, "horde tell *", "horde old *")
	testkit.Write(t, filepath.Join(main, "a\nb"), "x\n")
	testkit.Git(t, main, "add", "a\nb")
	out := initAllOut(t)
	var line string
	var matches int
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "dispatcher settings not refreshed:") {
			line = l
			matches++
		}
	}
	if matches != 1 || !strings.Contains(line, `a\nb`) || strings.Contains(line, "horde profile set") || !strings.Contains(line, "horde dispatcher --on "+beckQuote(main)) {
		t.Errorf("newline entry output (%d lines): %q", matches, out)
	}
	// Ensure no extra line was emitted for the part after the newline.
	if strings.Contains(out, "\nb: ") {
		t.Errorf("output split across lines: %q", out)
	}
}

func TestInitAllUnsortedCommandRunsProfileSet(t *testing.T) {
	f, _, main, profile := windowRepo(t, beckOnKeys)
	if c, out, e := runCmd("init", main); c != 0 {
		t.Fatal(c, out, e)
	}
	if _, err := beckPrepare(main, false, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(main, "newdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, "newdir", "a.go"), "package newdir\n")
	testkit.Git(t, main, "add", "newdir")
	if err := os.Mkdir(filepath.Join(main, "my dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, "my dir", "b.go"), "package mydir\n")
	testkit.Git(t, main, "add", "my dir")
	out := initAllOut(t)
	start := strings.Index(out, "horde profile set ")
	if start < 0 {
		t.Fatalf("output lacks horde profile set:\n%s", out)
	}
	cmd, _, ok := strings.Cut(out[start:], ";")
	if !ok {
		t.Fatalf("printed command lacks ';' delimiter:\n%s", out[start:])
	}
	// Shell-parse the exact printed command (both without and with its trailing ';').
	wantVal := "backend, *.go, my dir, newdir"
	wantArgv := []string{"profile", "set", "Code dirs", wantVal, "--dir", main}
	for _, variant := range []string{cmd, cmd + ";"} {
		argv := shellParseHorde(t, variant)
		if !slices.Equal(argv, wantArgv) {
			t.Fatalf("shell-parsed %q = %q, want %q", variant, argv, wantArgv)
		}
	}
	// Run the exact shell-parsed arguments from an unrelated working directory with HORDE_BECK_REPO=main.
	argv := shellParseHorde(t, cmd+";")
	t.Chdir(t.TempDir())
	t.Setenv(beckRepoEnv, main)
	var outb, errb bytes.Buffer
	code := run(argv, &outb, &errb)
	if code != 0 || f.asked() == "" {
		t.Fatalf("profile set failed: exit %d: %s%s (asked %q)", code, outb.String(), errb.String(), f.asked())
	}
	if got := profileField(testkit.Read(t, profile), "Code dirs"); got != wantVal {
		t.Errorf("Code dirs = %q, want %q", got, wantVal)
	}
	// After accepting the suggested command, init --all is silent on the dispatcher.
	if after := initAllOut(t); strings.Contains(after, "dispatcher settings not refreshed") {
		t.Errorf("still not refreshed after profile set: %s", after)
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
