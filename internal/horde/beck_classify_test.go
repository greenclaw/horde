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

	"github.com/greenclaw/horde/internal/testkit"
)

// classifyRepo is beckRepo plus the given tracked files (committed or only added: the index is what counts).
func classifyRepo(t *testing.T, profile string, files ...string) string {
	t.Helper()
	main := beckRepo(t, profile)
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(main, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(main, f), "x\n")
	}
	testkit.Git(t, main, "add", "-A")
	return main
}

func beckSettingsDeny(t *testing.T, main string) []string {
	t.Helper()
	var s struct {
		Sandbox struct{ Filesystem struct{ DenyWrite []string } }
	}
	readJSON(t, filepath.Join(os.Getenv("HORDE_HOME"), "beck", beckID(main)+".json"), &s)
	return s.Sandbox.Filesystem.DenyWrite
}

func TestBeckOnClassifiesNewEntries(t *testing.T) {
	newBeckFake(t)
	main := classifyRepo(t, strings.Replace(beckOn, "Beck: on", "Beck: off", 1), "tools/x.sh", "NOTES.md")
	profile := filepath.Join(main, ".horde", "profile.md")
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", "--on", main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	for _, want := range []string{"dispatcher: tools -> closed (Code dirs)\n", "dispatcher: NOTES.md -> open (Open dirs)\n", "dispatcher: wrote " + profile + "\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	text := testkit.Read(t, profile)
	if profileField(text, "Code dirs") != "backend, *.go, tools" || profileField(text, "Open dirs") != "docs, .horde, NOTES.md" || profileField(text, "Beck") != "on" {
		t.Errorf("profile:\n%s", text)
	}
	if deny := beckSettingsDeny(t, main); !slices.Contains(deny, main+"/tools") || slices.Contains(deny, main+"/NOTES.md") {
		t.Errorf("denyWrite = %q", deny)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(testkit.Read(t, filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl"))), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	if len(rows) != 2 || rows[0]["event"] != "classify" || rows[0]["repo"] != main ||
		!reflect.DeepEqual(rows[0]["code"], []any{"tools"}) || !reflect.DeepEqual(rows[0]["open"], []any{"NOTES.md"}) || rows[1]["event"] != "on" {
		t.Errorf("log rows = %v", rows)
	}
}

// the dispatcher's narrowed rule: only docs and regular *.md and LICENSE* files open; .claude, .planning and a symlinked
// *.md close; the type comes from the index; a profile without Open dirs gets the implicit defaults plus the new names
func TestBeckStartClassifiesNarrowly(t *testing.T) {
	f := newBeckFake(t)
	main := classifyRepo(t, "Beck: on\nCode dirs: backend, *.go\n", ".planning/p.md", ".claude/notes.md", "LICENSE-MIT", "z.txt")
	if err := os.Symlink("docs/d.md", filepath.Join(main, "LINK.md")); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, main, "add", "-A")
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	text := testkit.Read(t, filepath.Join(main, ".horde", "profile.md"))
	if got := profileField(text, "Code dirs"); got != "backend, *.go, .claude, .planning, LINK.md, z.txt" {
		t.Errorf("Code dirs = %q", got)
	}
	if got := profileField(text, "Open dirs"); got != "docs, .horde, LICENSE-MIT" {
		t.Errorf("Open dirs = %q", got)
	}
	if len(f.launches()) != 1 {
		t.Errorf("launches = %q", f.launches())
	}
}

// every refused run leaves the profile as it was and writes no classify row
func TestBeckClassifyRefusalsLeaveProfile(t *testing.T) {
	cases := []struct {
		name, profile string
		files         []string
		args          []string
		env           string
		want          string
	}{
		{"unsafe name", beckOn, []string{"a,b/x.sh", "tools/x.sh"}, nil, "", "a,b"},
		{"name the profile reader trims: space", beckOn, []string{" tools/x.sh"}, nil, "", "a name horde cannot list"},
		{"name the profile reader trims: backtick", beckOn, []string{"`tools`/x.sh"}, nil, "", "a name horde cannot list"},
		{"command check on the new lists", beckOn + "Ship command: sh NOTES.md\n", []string{"NOTES.md"}, nil, "", "NOTES.md"},
		{"switch matching no session", beckOn, []string{"tools/x.sh"}, []string{"--on", "--name", "cli"}, "", "no dispatcher session matched"},
		{"caller is a dispatcher", beckOn, []string{"tools/x.sh"}, nil, "set", "HORDE_BECK_REPO"},
		{"caller is a dispatcher, --on", beckOn, []string{"tools/x.sh"}, []string{"--on"}, "set", "HORDE_BECK_REPO"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newBeckFake(t)
			main := classifyRepo(t, c.profile, c.files...)
			if c.env != "" {
				t.Setenv("HORDE_BECK_REPO", main)
			} else {
				t.Setenv("HORDE_BECK_REPO", "")
			}
			profile := filepath.Join(main, ".horde", "profile.md")
			before := testkit.Read(t, profile)
			var out, errb bytes.Buffer
			if code := run(append(append([]string{"dispatcher"}, c.args...), main), &out, &errb); code != 1 || !strings.Contains(out.String(), c.want) {
				t.Fatalf("exit %d, want 1 naming %q: %s%s", code, c.want, out.String(), errb.String())
			}
			if testkit.Read(t, profile) != before || len(f.changes()) != 0 {
				t.Errorf("profile or sessions changed: %q\n%s", f.changes(), testkit.Read(t, profile))
			}
			if log, err := os.ReadFile(filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl")); err == nil && strings.Contains(string(log), "classify") {
				t.Errorf("classify row written: %s", log)
			}
		})
	}
}

// a tracked symlink or submodule named docs is not the docs directory: it closes
func TestBeckDocsOpensOnlyAsDirectory(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, "Beck: on\nCode dirs: backend, *.go\nOpen dirs: .horde\n")
	testkit.Git(t, main, "rm", "-rq", "docs")
	if err := os.Symlink("backend", filepath.Join(main, "docs")); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, main, "add", "-A")
	p, err := beckPrepare(main, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.addCode, []string{"docs"}) || len(p.addOpen) != 0 {
		t.Errorf("symlinked docs: code %q, open %q", p.addCode, p.addOpen)
	}
	if open, ok := topLevelOpen("docs", false, true, true); !open || !ok {
		t.Errorf("docs directory does not open")
	}
	if open, _ := topLevelOpen("docs", false, false, true); open {
		t.Errorf("docs that is no directory opens")
	}
}

// an edit made to profile.md during the run is never overwritten: the write refuses
func TestBeckClassifyRefusesChangedProfile(t *testing.T) {
	newBeckFake(t)
	main := classifyRepo(t, beckOn, "tools/x.sh")
	p, err := beckPrepare(main, false, true)
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(main, ".horde", "profile.md")
	edited := testkit.Read(t, profile) + "Ship command: none\n"
	testkit.Write(t, profile, edited)
	var out bytes.Buffer
	if err := beckWriteClassified(p, &out); err == nil || !strings.Contains(err.Error(), "changed during this run") || strings.Contains(err.Error(), "<nil>") {
		t.Errorf("err = %v", err)
	}
	if testkit.Read(t, profile) != edited {
		t.Errorf("the edit was overwritten")
	}
}

// a name git C-quotes without -z (a double quote) classifies and settles: beckDenies reads the index as beckClassify does
func TestBeckClassifiesQuotedName(t *testing.T) {
	newBeckFake(t)
	main := classifyRepo(t, beckOn, "a\"b/x.sh")
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", "--settings-only", main}, &out, &errb); code != 0 || !strings.Contains(out.String(), "dispatcher: a\"b -> closed (Code dirs)") {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	out.Reset()
	if code := run([]string{"dispatcher", "--settings-only", main}, &out, &errb); code != 0 || strings.Contains(out.String(), "->") {
		t.Errorf("second run: exit %d: %s%s", code, out.String(), errb.String())
	}
}

// a profile the run cannot write refuses, naming the profile and the lines it would have held
func TestBeckClassifyWriteFailureRefuses(t *testing.T) {
	newBeckFake(t)
	main := classifyRepo(t, beckOn, "tools/x.sh")
	dir := filepath.Join(main, ".horde")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	var out, errb bytes.Buffer
	code := run([]string{"dispatcher", "--on", main}, &out, &errb)
	if s := out.String(); code != 1 || !strings.Contains(s, filepath.Join(dir, "profile.md")) || !strings.Contains(s, "Code dirs: backend, *.go, tools") {
		t.Errorf("exit %d: %s%s", code, s, errb.String())
	}
}

// horde spawn never classifies: it keeps the refusal and never writes the profile
func TestSpawnDoesNotClassify(t *testing.T) {
	f, main, msg := spawnRepo(t, beckOn)
	testkit.Write(t, filepath.Join(main, "NOTES.md"), "x\n")
	testkit.Git(t, main, "add", "-A")
	profile := filepath.Join(main, ".horde", "profile.md")
	before := testkit.Read(t, profile)
	var out, errb bytes.Buffer
	if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 1 || !strings.Contains(out.String(), "neither Code dirs nor Open dirs") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if testkit.Read(t, profile) != before || len(f.changes()) != 0 {
		t.Errorf("spawn changed the profile or launched: %q", f.changes())
	}
}

// firstRepo is a repository holding only the given tracked files and an untracked .horde/profile.md.
func firstRepo(t *testing.T, profile string, files ...string) string {
	t.Helper()
	main, _ := testkit.Repo(t)
	testkit.Git(t, main, "rm", "-q", "a.txt")
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(main, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(main, f), "x\n")
	}
	testkit.Git(t, main, "add", "-A")
	testkit.Git(t, main, "commit", "-q", "-m", "files")
	if err := os.MkdirAll(filepath.Join(main, ".horde"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), "# profile\n"+profile)
	return main
}

const firstTODO = "Dispatcher: TODO (default: off)\nCode dirs: TODO\nOpen dirs: TODO (default: docs, .horde)\n"

var firstFiles = []string{"lib/x.go", "docs/d.md", "README.md", "conf/c.yml"}

// the owner's first start on a profile horde init synced (every key TODO) classifies every entry, switches the
// dispatcher on and starts, in one write
func TestBeckFirstStartClassifiesTODOProfile(t *testing.T) {
	f := newBeckFake(t)
	t.Setenv("HORDE_BECK_REPO", "")
	main := firstRepo(t, firstTODO, firstFiles...)
	profile := filepath.Join(main, ".horde", "profile.md")
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	want := "dispatcher: conf -> closed (Code dirs)\ndispatcher: lib -> closed (Code dirs)\ndispatcher: README.md -> open (Open dirs)\n" +
		"dispatcher: Dispatcher -> on\ndispatcher: wrote " + profile + "\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, out.String())
	}
	text := testkit.Read(t, profile)
	if profileField(text, "Dispatcher") != "on" || profileField(text, "Code dirs") != "conf, lib" || profileField(text, "Open dirs") != ".horde, docs, README.md" {
		t.Errorf("profile:\n%s", text)
	}
	if len(f.launches()) != 1 {
		t.Errorf("launches = %q", f.launches())
	}
	if deny := beckSettingsDeny(t, main); !slices.Contains(deny, main+"/lib") || !slices.Contains(deny, main+"/conf") || slices.Contains(deny, main+"/README.md") {
		t.Errorf("denyWrite = %q", deny)
	}
}

// what still refuses on a first-setup profile, and never writes it: an explicit off, --settings-only on a TODO
// Dispatcher, a dispatcher caller (with or without entries to classify), horde spawn, and a classification that closes nothing
func TestBeckFirstStartRefusals(t *testing.T) {
	cases := []struct {
		name, profile string
		files         []string
		args          []string
		env           bool
		want          string
	}{
		{"explicit off", strings.Replace(firstTODO, "TODO (default: off)", "Off", 1), firstFiles, nil, false, "Dispatcher is off"},
		{"settings only", firstTODO, firstFiles, []string{"--settings-only"}, false, "Dispatcher is off"},
		{"caller is a dispatcher", firstTODO, firstFiles, nil, true, "HORDE_BECK_REPO"},
		{"caller is a dispatcher, nothing to classify", "Dispatcher: TODO (default: off)\nCode dirs: conf, lib\nOpen dirs: .horde, docs, README.md\n", firstFiles, nil, true, "HORDE_BECK_REPO"},
		{"nothing closed", firstTODO, []string{"docs/d.md", "README.md"}, nil, false, "nothing closed"},
		{"code dirs none", strings.Replace(firstTODO, "Code dirs: TODO", "Code dirs: none", 1), firstFiles, nil, false, "nothing closed"},
		{"code dirs none, --on", strings.Replace(firstTODO, "Code dirs: TODO", "Code dirs: None", 1), firstFiles, []string{"--on"}, false, "nothing closed"},
		{"nothing closed, --on", firstTODO, []string{"docs/d.md", "README.md"}, []string{"--on"}, false, "nothing closed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newBeckFake(t)
			main := firstRepo(t, c.profile, c.files...)
			t.Setenv("HORDE_BECK_REPO", "")
			if c.env {
				t.Setenv("HORDE_BECK_REPO", main)
			}
			profile := filepath.Join(main, ".horde", "profile.md")
			before := testkit.Read(t, profile)
			var out, errb bytes.Buffer
			if code := run(append(append([]string{"dispatcher"}, c.args...), main), &out, &errb); code != 1 || !strings.Contains(out.String(), c.want) {
				t.Fatalf("exit %d, want 1 naming %q: %s%s", code, c.want, out.String(), errb.String())
			}
			if testkit.Read(t, profile) != before || len(f.changes()) != 0 {
				t.Errorf("profile or sessions changed: %q\n%s", f.changes(), testkit.Read(t, profile))
			}
			if _, err := os.Stat(filepath.Join(os.Getenv("HORDE_HOME"), "beck", beckID(main)+".json")); c.env && err == nil {
				t.Errorf("a dispatcher caller wrote the settings file")
			}
		})
	}
}

// a first start that only switches the key on keeps a bare "Open dirs: TODO" (an empty list written as "" would read
// as docs, .horde next time) and writes no classify row
func TestBeckFirstStartKeyOnly(t *testing.T) {
	newBeckFake(t)
	t.Setenv("HORDE_BECK_REPO", "")
	main := firstRepo(t, "Dispatcher: TODO (default: off)\nCode dirs: conf, lib\nOpen dirs: TODO\n", "lib/x.go", "conf/c.yml")
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	text := testkit.Read(t, filepath.Join(main, ".horde", "profile.md"))
	if profileField(text, "Dispatcher") != "on" || !strings.Contains(text, "\nOpen dirs: TODO\n") || strings.Contains(out.String(), "(Open dirs)") {
		t.Errorf("profile:\n%s\nout:\n%s", text, out.String())
	}
	if log, err := os.ReadFile(filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl")); err == nil && strings.Contains(string(log), "classify") {
		t.Errorf("classify row written: %s", log)
	}
}

// horde spawn on a first-setup profile keeps beckPrepare's refusal (the owner launched once: the log row is there)
func TestSpawnFirstSetupRefuses(t *testing.T) {
	f, main, msg := spawnRepo(t, firstTODO)
	profile := filepath.Join(main, ".horde", "profile.md")
	before := testkit.Read(t, profile)
	var out, errb bytes.Buffer
	if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 1 || !strings.Contains(out.String(), "Dispatcher is off") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if testkit.Read(t, profile) != before || len(f.changes()) != 0 {
		t.Errorf("spawn changed the profile or launched: %q", f.changes())
	}
}
