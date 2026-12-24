package horde

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

const dispatcherOn = "Dispatcher: on\nCode dirs: backend, *.go\nOpen dirs: docs, .horde\n"

// horde beck is an alias of horde dispatcher: same output, one stderr note first.
func TestDispatcherAliasPrintsNote(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, dispatcherOn)
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", "--settings-only", main}, &out, &errb); code != 0 || errb.Len() != 0 {
		t.Fatalf("dispatcher: exit %d: %s%s", code, out.String(), errb.String())
	}
	want := out.String()
	role := testkit.Read(t, strings.TrimSuffix(strings.TrimSpace(want), ".json")+".md")
	if !strings.Contains(role, "You are the dispatcher of ") || !strings.Contains(role, "launched by horde dispatcher") ||
		!strings.Contains(role, "horde dispatcher --off") || strings.Contains(strings.ToLower(role), "beck") {
		t.Errorf("role text:\n%s", role)
	}
	out.Reset()
	if code := run([]string{"beck", "--settings-only", main}, &out, &errb); code != 0 || out.String() != want {
		t.Fatalf("beck: exit %d: %s%s", code, out.String(), errb.String())
	}
	if got := errb.String(); got != "horde: \"horde beck\" is now \"horde dispatcher\"; the old name will be removed later\n" {
		t.Errorf("stderr = %q", got)
	}
}

func TestDispatcherUsageAndRefusalNames(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, "Dispatcher: off\nCode dirs: backend\n")
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", "--bogus"}, &out, &errb); code != 64 || !strings.Contains(errb.String(), "usage: horde dispatcher ") {
		t.Errorf("usage: exit %d: %s", code, errb.String())
	}
	out.Reset()
	if code := run([]string{"dispatcher", main}, &out, &errb); code != 1 ||
		!strings.HasPrefix(out.String(), "dispatcher: refused Dispatcher is off in ") || !strings.Contains(out.String(), "horde dispatcher --on") {
		t.Errorf("off: exit %d: %s", code, out.String())
	}
}

func TestDispatcherLaunchTitle(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, dispatcherOn)
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", "--name", "cli", main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if got := f.launches(); len(got) != 1 || got[0][4] != filepath.Base(main)+"-cli-dispatcher" {
		t.Errorf("launches = %q", got)
	}
}

// a start refuses while a session of the old title exists, so an old-titled coordinator never gets a twin
func TestDispatcherStartRefusesBesideOldTitle(t *testing.T) {
	for _, c := range []struct{ name, cmd, existing string }{
		{"dispatcher", "dispatcher", "-beck"}, {"alias", "beck", "-beck"}, {"new title", "beck", "-dispatcher"},
		{"part", "dispatcher --name cli", "-cli-beck"}, {"spawn", "spawn", "-beck"}, {"spawn part", "spawn --name cli", "-cli-beck"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, main, msg := spawnRepo(t, dispatcherOn)
			title := filepath.Base(main) + c.existing
			testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"old-1","title":"`+title+`","status":"stopped"}]`)
			args := append(strings.Fields(c.cmd), main)
			if strings.HasPrefix(c.cmd, "spawn") {
				args = append(args, "--message-file", msg)
			}
			var out, errb bytes.Buffer
			code := run(args, &out, &errb)
			want := []string{"refused session " + title + " exists (state stopped)", "session send " + title, "session restart " + title}
			if strings.HasPrefix(c.cmd, "spawn") { // spawn wakes a stopped session, but only one with the dispatcher settings
				want = []string{"refused session " + title + " (old-1, state stopped) cannot be woken"}
			}
			if code != 1 || slices.ContainsFunc(want, func(w string) bool { return !strings.Contains(out.String(), w) }) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if got := f.launches(); len(got) != 0 {
				t.Errorf("launches = %q", got)
			}
		})
	}
}

// --off finds live old-titled sessions beside new ones; --name finds the old part title
func TestDispatcherOffFindsOldTitle(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, dispatcherOn)
	base := filepath.Base(main)
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), fmt.Sprintf(`[
{"id":"old","title":%q,"path":%q,"profile":"personal"},
{"id":"new","title":%q,"path":%q,"profile":"personal"},
{"id":"oldcli","title":%q,"path":%q,"profile":"personal"}]`, base+"-beck", main, base+"-dispatcher", main, base+"-cli-beck", main))
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"old","status":"stopped","status_source":"live"},{"id":"new","status":"stopped","status_source":"live"},{"id":"oldcli","status":"stopped","status_source":"live"}]`)
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", "--off", "--name", "cli", main}, &out, &errb); code != 0 {
		t.Fatalf("--off --name: exit %d: %s%s", code, out.String(), errb.String())
	}
	want := [][]string{{"session", "set", "oldcli", "extra-args", ""}, {"session", "set", "oldcli", "instructions-file", ""}}
	if got := f.changes(); !reflect.DeepEqual(got, want) {
		t.Errorf("--name calls = %q", got)
	}
	if code := run([]string{"dispatcher", "--off", main}, &out, &errb); code != 0 {
		t.Fatalf("--off: exit %d: %s%s", code, out.String(), errb.String())
	}
	var ids []string
	for _, c := range f.changes()[2:] {
		if c[3] == "extra-args" {
			ids = append(ids, c[2])
		}
	}
	if !reflect.DeepEqual(ids, []string{"old", "new", "oldcli"}) {
		t.Errorf("--off switched %q", ids)
	}
	if p := testkit.Read(t, filepath.Join(main, ".horde", "profile.md")); !strings.Contains(p, "Dispatcher: off\n") || strings.Contains(p, "Beck:") {
		t.Errorf("profile:\n%s", p)
	}
}

// Dispatcher: is read first; Beck: only when the profile has no Dispatcher: line; --off flips the key the profile has
func TestDispatcherKeyFallsBackToBeck(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	if _, err := beckPrepare(main, false, false); err != nil {
		t.Errorf("Beck: on alone: %v", err)
	}
	profile := filepath.Join(main, ".horde", "profile.md")
	testkit.Write(t, profile, "# p\nDispatcher: off\n"+beckOn)
	if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), "Dispatcher is off") {
		t.Errorf("Dispatcher: off beside Beck: on: %v", err)
	}
	testkit.Write(t, profile, "# p\n"+beckOn)
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), fmt.Sprintf(`[{"id":"old","title":%q,"path":%q,"profile":"personal"}]`, filepath.Base(main)+"-beck", main))
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"old","status":"stopped","status_source":"live"}]`)
	var out, errb bytes.Buffer
	if code := run([]string{"beck", "--off", main}, &out, &errb); code != 0 {
		t.Fatalf("--off: exit %d: %s%s", code, out.String(), errb.String())
	}
	if p := testkit.Read(t, profile); !strings.Contains(p, "Beck: off\n") || strings.Contains(p, "Dispatcher:") {
		t.Errorf("profile:\n%s", p)
	}
}

func TestProfileSetRefusesDispatcherAndBeck(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, dispatcherOn)
	for _, key := range []string{"dispatcher", "Dispatcher", "beck"} {
		var out, errb bytes.Buffer
		if code := run([]string{"profile", "set", key, "off", "--dir", main}, &out, &errb); code == 0 {
			t.Errorf("%s: exit 0: %s", key, out.String())
		}
	}
	if p := testkit.Read(t, filepath.Join(main, ".horde", "profile.md")); !strings.Contains(p, "Dispatcher: on\n") {
		t.Errorf("profile changed:\n%s", p)
	}
}

// horde init renames a Beck: line in place (value and comment kept); a profile with both keys keeps both
func TestInitRenamesBeckKey(t *testing.T) {
	for _, c := range []struct{ name, before, want, action string }{
		{"rename", "# p\n## Beck (experiment)\n" + oldBeckComment + "\nBeck: on <!-- mine -->\n", "## Dispatcher (experiment)\n<!-- Code dirs: comma-separated top-level names or globs (*.go), or sub-paths without a glob (.claude/scripts), a dispatcher may not write; every tracked top-level entry goes in Code dirs or Open dirs, and an untracked or ignored entry Open dirs does not list is closed too. Open dirs: what a dispatcher may write; a sub-path (.claude/sessions) opens only itself inside a closed entry. -->\nDispatcher: on <!-- mine -->\n", "renamed key Beck to Dispatcher"},
		{"both", "# p\n## Dispatcher\nBeck: on\nDispatcher: off\n", "Beck: on\nDispatcher: off\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			mainDir, _ := testkit.Repo(t)
			profile := filepath.Join(mainDir, ".horde", "profile.md")
			if err := os.MkdirAll(filepath.Dir(profile), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, profile, c.before)
			actions, err := initRepo(mainDir)
			if err != nil {
				t.Fatal(err)
			}
			got := testkit.Read(t, profile)
			if !strings.Contains(got, c.want) || strings.Count(got, "Dispatcher:") != 1 {
				t.Errorf("profile:\n%s", got)
			}
			joined := strings.Join(actions, "\n")
			if c.action != "" && strings.Count(joined, c.action) != 1 || c.action == "" && strings.Contains(joined, "renamed key") {
				t.Errorf("actions = %q", actions)
			}
			if c.name == "rename" && strings.Contains(strings.ToLower(got), "beck") {
				t.Errorf("Beck: kept:\n%s", got)
			}
		})
	}
}

// --on with no session in a profile written before the rename names the key it flipped
func TestDispatcherFirstOnNamesOldKey(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, strings.Replace(beckOn, "Beck: on", "Beck: off", 1))
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", "--on", main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if s := out.String(); !strings.Contains(s, "dispatcher: Beck: on in ") || !strings.Contains(s, "dispatcher: Beck is on; no dispatcher session") {
		t.Errorf("output:\n%s", s)
	}
}

// --on names the ignored top-level directories a dispatcher finds closed, with the command that opens one; it asks nothing.
func TestDispatcherOnNamesIgnoredDirs(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn+"Tests: x\n")
	testkit.Write(t, filepath.Join(main, ".gitignore"), "/data/\nnotes/\n/backend/gen/\n/docs2\n.cache/\n__pycache__/\nnode_modules/\nbuild/\ndist/\n/file\n/.horde/\n/z*/\n/half/*\n!/half/kept\n")
	profile := filepath.Join(main, ".horde", "profile.md")
	testkit.Write(t, profile, strings.Replace(testkit.Read(t, profile), "Open dirs: docs, .horde", "Open dirs: docs, .horde, docs2, *.md, .gitignore", 1))
	put := func(names ...string) {
		for _, f := range names {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(main, f)), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(main, f), "x\n")
		}
	}
	put("half/kept", "half/other")
	testkit.Git(t, main, "add", ".gitignore", "half/kept")
	testkit.Git(t, main, "commit", "-q", "-m", "ignore")
	testkit.Write(t, profile, strings.Replace(testkit.Read(t, profile), "Code dirs: backend", "Code dirs: half, backend", 1))
	on := func() string {
		t.Helper()
		var out, errb bytes.Buffer
		if code := run([]string{"dispatcher", "--on", main}, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
		}
		return out.String()
	}
	put("untracked/a") // closed as well, but not ignored: a new file of the project
	if out := on(); strings.Contains(out, "closed to the dispatcher") {
		t.Errorf("a line without any such directory:\n%s", out)
	}
	put("data/a", "notes/b/c", "backend/gen/x", "docs2/a", ".cache/a", "__pycache__/a", "node_modules/a", "build/a", "dist/a", "file")
	want := "closed to the dispatcher, not tracked by git: data, notes; open one with horde profile set \"Open dirs\" \"docs, .horde, docs2, *.md, .gitignore, <dir>\"\n"
	if out := on(); strings.Count(out, want) != 1 {
		t.Errorf("want %q in:\n%s", want, out)
	}
	for _, n := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "a", "b"} {
		put("z" + n + "/x")
	}
	if out := on(); !strings.Contains(out, "git: data, notes, z1, z2, z3, z4, z5, z6, z7, z8 and 3 more; open one") {
		t.Errorf("not capped at ten:\n%s", out)
	}
	role := filepath.Join(os.Getenv("HORDE_HOME"), "beck", beckID(main)+".md")
	if text := testkit.Read(t, role); !strings.Contains(text, "horde profile set \"Open dirs\" \"<current list>, <dir>\"") {
		t.Errorf("the role text does not say how to open one:\n%s", text)
	}
}
