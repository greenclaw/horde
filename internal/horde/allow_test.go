package horde

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

// allowFake is newBeckFake with a calling session "chief" (profile personal) in a repository of its own, the current
// directory, and a fake osascript: it keeps its arguments in asked, runs $FAKE_DURING, prints $FAKE_ANSWER and exits
// $FAKE_ASKEXIT. rows are the other sessions of the profile.
func allowFake(t *testing.T, rows ...map[string]any) (f *beckFake, own string) {
	t.Helper()
	f = newBeckFake(t)
	own, _ = testkit.Repo(t)
	own = repo.RealPath(own)
	testkit.Write(t, filepath.Join(f.dir, "current.json"), `{"id":"c-1","profile":"personal"}`)
	testkit.Executable(t, filepath.Join(filepath.Dir(f.dir), "bin", "osascript"), "#!/bin/sh\nprintf '%s\\037' \"$@\" > \"$FAKE/asked\"\n"+
		"[ -z \"$FAKE_DURING\" ] || eval \"$FAKE_DURING\"\nprintf '%s\\n' \"$FAKE_ANSWER\"\nexit ${FAKE_ASKEXIT:-0}\n")
	t.Setenv("FAKE_ANSWER", "yes")
	t.Setenv("HORDE_BECK_REPO", "")
	old := borderOS
	borderOS = "darwin"
	t.Cleanup(func() { borderOS = old })
	t.Chdir(own)
	allowRows(t, f, own, rows...)
	testkit.Write(t, filepath.Join(f.dir, "start.json"), `{"success":true}`)
	testkit.Write(t, filepath.Join(f.dir, "state"), "landed")
	return f, own
}

func allowRows(t *testing.T, f *beckFake, own string, rows ...map[string]any) {
	t.Helper()
	all := []any{map[string]any{"id": "c-1", "title": "chief", "tool": "claude", "status": "running", "status_source": "live", "path": own}}
	for _, r := range rows {
		all = append(all, r)
	}
	writeJSONFile(t, filepath.Join(f.dir, "rows.json"), all)
}

func hordeRun(args ...string) (int, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String() + errb.String()
}

// asked is what the window showed, "" when there was none.
func (f *beckFake) asked() string {
	data, _ := os.ReadFile(filepath.Join(f.dir, "asked"))
	return string(data)
}

// tree is every file under the directories with its content.
func tree(t *testing.T, dirs ...string) string {
	t.Helper()
	var b strings.Builder
	for _, d := range dirs {
		err := filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				fmt.Fprintln(&b, p, os.IsNotExist(err))
				return nil
			}
			data, err := os.ReadFile(p)
			fmt.Fprintf(&b, "%s %s %v\n", p, repo.Sum(string(data)), err)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return b.String()
}

func consentRows(t *testing.T) string {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl"))
	var out []string
	for _, l := range strings.Split(string(data), "\n") {
		if strings.Contains(l, `"event":"allow"`) || strings.Contains(l, `"event":"revoke"`) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

const beckOffNew = "Dispatcher: off\nCode dirs: backend\nOpen dirs: docs, .horde\n" // main.go is in neither list

// bareRepo is a repository without .horde/.
func bareRepo(t *testing.T) string {
	t.Helper()
	main := beckRepo(t, "")
	if err := os.RemoveAll(filepath.Join(main, ".horde")); err != nil {
		t.Fatal(err)
	}
	return main
}

func msgFile(t *testing.T, own string) string {
	t.Helper()
	msg := filepath.Join(own, ".horde", "msg.md")
	if err := os.MkdirAll(filepath.Dir(msg), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, msg, "go on with the docs\n")
	return msg
}

// a No, no answer and every error of the window write nothing: not in the repositories, not in horde's data
func TestAllowWithoutAYesWritesNothing(t *testing.T) {
	for _, c := range []struct{ name, answer, exit, os string }{
		{"no", "no", "0", "darwin"}, {"time limit", "timeout", "0", "darwin"}, {"early yes", "early", "0", "darwin"},
		{"error after a yes", "yes", "1", "darwin"}, {"unclear", "yes or no", "0", "darwin"}, {"no macOS", "yes", "0", "linux"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, own := allowFake(t)
			t.Setenv("FAKE_ANSWER", c.answer)
			t.Setenv("FAKE_ASKEXIT", c.exit)
			borderOS = c.os
			bare, off, sess := bareRepo(t), beckRepo(t, beckOffNew), beckRepo(t, beckOn)
			dirs := []string{own, bare, off, sess, os.Getenv("HORDE_HOME")}
			before := tree(t, dirs...)
			code, out := hordeRun("allow", bare, off, "--sessions-only", sess)
			if code != 1 || !strings.Contains(out, "allow: refused: the owner did not say yes") {
				t.Errorf("exit %d: %s", code, out)
			}
			if after := tree(t, dirs...); after != before {
				t.Errorf("written:\n%s\nbefore:\n%s", after, before)
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck called: %q", ch)
			}
		})
	}
}

// one yes: init, a key that is off, an unclassified entry and a sessions-only repository, shown first and done as shown;
// horde spawn passes afterwards, and only where the window said so
func TestAllowDoesWhatTheWindowShowed(t *testing.T) {
	f, own := allowFake(t)
	bare, off, sess := bareRepo(t), beckRepo(t, beckOffNew), beckRepo(t, beckOn)
	sessBefore := tree(t, sess)
	code, out := hordeRun("allow", bare, off, "--sessions-only", sess)
	if code != 0 || strings.Contains(out, "not written") {
		t.Fatalf("exit %d: %s", code, out)
	}
	args := strings.Split(f.asked(), "\x1f")
	if len(args) < 9 {
		t.Fatalf("asked = %q", args)
	}
	caption, text := args[6], args[7]
	if !strings.Contains(caption, "session chief (agent-deck profile personal)") {
		t.Errorf("caption = %q", caption)
	}
	blocks := strings.Split(text, "\n\n")
	for i, want := range [][]string{
		{bare + "\n", "start dispatchers and stopped sessions", "horde init runs there", "Dispatcher: not set -> on", "(Code dirs): backend, main.go", "(Open dirs): .horde, docs"},
		{off + "\n", "start dispatchers and stopped sessions", "Dispatcher: off -> on", "(Code dirs): backend, main.go", "(Open dirs): docs, .horde", "new in Code dirs: main.go"},
		{sess + "\n", "start stopped sessions only"},
	} {
		for _, w := range want {
			if len(blocks) != 3 || !strings.Contains(blocks[i], w) {
				t.Errorf("block %d lacks %q: %q", i, w, text)
			}
		}
	}
	if len(blocks) == 3 && (strings.Contains(blocks[1], "init") || strings.Contains(blocks[2], "Dispatcher")) {
		t.Errorf("too much told: %q", text)
	}
	for _, main := range []string{bare, off} {
		p := testkit.Read(t, filepath.Join(main, ".horde", "profile.md"))
		if profileField(p, "Dispatcher") != "on" || profileField(p, "Code dirs") != "backend, main.go" {
			t.Errorf("%s: profile = %s", main, p)
		}
	}
	if !strings.Contains(testkit.Read(t, filepath.Join(os.Getenv("HORDE_HOME"), "repos")), bare) || !exists(filepath.Join(bare, ".horde", "HORDE.md")) {
		t.Error("horde init did not run")
	}
	if tree(t, sess) != sessBefore {
		t.Error("the sessions-only repository was written")
	}
	rows := consentRows(t)
	for main, scope := range map[string]string{bare: "dispatcher", off: "dispatcher", sess: "sessions"} {
		if !strings.Contains(rows, `"repo":"`+main+`","event":"allow","scope":"`+scope+`","session":"c-1","title":"chief"`) {
			t.Errorf("no %s row for %s: %s", scope, main, rows)
		}
	}
	_, list := hordeRun("allow", "--list")
	if len(strings.Split(strings.TrimSpace(list), "\n")) != 3 || !strings.Contains(list, sess+"  sessions  2") || !strings.Contains(list, off+"  dispatcher  2") {
		t.Errorf("list: %s", list)
	}
	msg := msgFile(t, own)
	for _, main := range []string{bare, off} {
		if code, out := hordeRun("spawn", main, "--message-file", msg); code != 0 {
			t.Errorf("spawn after the yes: exit %d: %s", code, out)
		}
	}
	n := len(f.changes())
	if code, out := hordeRun("spawn", sess, "--message-file", msg); code != 1 || !strings.Contains(out, "allowed only stopped sessions") || len(f.changes()) != n {
		t.Errorf("exit %d: %s", code, out)
	}
}

// what changed while the window was up is not touched; the others are done
func TestAllowSkipsWhatChangedMeanwhile(t *testing.T) {
	for _, c := range []struct{ name, during, scope string }{
		{"profile", "echo 'Docs: x' >> \"$CHANGED/.horde/profile.md\"", ""},
		{"tracked entry", "echo x > \"$CHANGED/new.py\"; git -C \"$CHANGED\" add new.py", ""},
		{"gone", "mv \"$CHANGED\" \"$CHANGED.away\"", ""},
		{"gone, sessions only", "mv \"$CHANGED\" \"$CHANGED.away\"", "--sessions-only"},
		{"another repository in its place", "mv \"$CHANGED\" \"$CHANGED.away\"; ln -s \"$OTHER\" \"$CHANGED\"", ""},
		{"init ran", "mkdir \"$BARE/.horde\"; echo 'Dispatcher: off' > \"$BARE/.horde/profile.md\"", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _ = allowFake(t)
			a, changed, b, bare := beckRepo(t, beckOffNew), beckRepo(t, beckOffNew), beckRepo(t, beckOffNew), bareRepo(t)
			t.Setenv("CHANGED", changed)
			t.Setenv("OTHER", beckRepo(t, beckOffNew))
			t.Setenv("BARE", bare)
			t.Setenv("FAKE_DURING", c.during)
			args := []string{"allow", a, b, changed}
			if c.scope != "" {
				args = []string{"allow", a, b, c.scope, changed}
			}
			if c.name == "init ran" {
				changed, args = bare, []string{"allow", a, b, bare}
			}
			code, out := hordeRun(args...)
			if code != 1 || !strings.Contains(out, "allow: "+changed+": not allowed: not touched: ") {
				t.Errorf("exit %d: %s", code, out)
			}
			rows := consentRows(t)
			if strings.Contains(rows, `"`+changed+`"`) || strings.Count(rows, "\n") != 1 || !strings.Contains(rows, `"`+a+`"`) || !strings.Contains(rows, `"`+b+`"`) {
				t.Errorf("rows: %s", rows)
			}
			for _, dir := range []string{changed, changed + ".away", os.Getenv("OTHER")} {
				if data, err := os.ReadFile(filepath.Join(dir, ".horde", "profile.md")); err == nil && !strings.Contains(string(data), "Dispatcher: off") {
					t.Errorf("%s was written: %s", dir, data)
				}
			}
			if !strings.Contains(testkit.Read(t, filepath.Join(b, ".horde", "profile.md")), "Dispatcher: on") {
				t.Error("an unchanged repository was not done")
			}
		})
	}
}

// what refuses the whole call: no window and nothing written, also for the good repositories beside it
func TestAllowRefusesTheWholeCall(t *testing.T) {
	for _, c := range []struct {
		name string
		prep func(t *testing.T, f *beckFake, own, good string) []string
		want string
	}{
		{"no git repository", func(t *testing.T, f *beckFake, own, good string) []string { return []string{good, t.TempDir()} }, "not a git repository"},
		{"missing directory", func(t *testing.T, f *beckFake, own, good string) []string { return []string{good, good + "x"} }, good404},
		{"own by the current directory", func(t *testing.T, f *beckFake, own, good string) []string { return []string{good, own} }, "your own repository"},
		{"own as a dispatcher", func(t *testing.T, f *beckFake, own, good string) []string {
			t.Setenv("HORDE_BECK_REPO", good)
			return []string{good}
		}, "your own repository"},
		{"own by the session's path", func(t *testing.T, f *beckFake, own, good string) []string {
			t.Chdir(t.TempDir())
			return []string{good, own}
		}, "your own repository"},
		{"repeated through a link", func(t *testing.T, f *beckFake, own, good string) []string {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(good, link); err != nil {
				t.Fatal(err)
			}
			return []string{good, "--sessions-only", link}
		}, "the same repository"},
		{"another profile", func(t *testing.T, f *beckFake, own, good string) []string {
			testkit.Write(t, filepath.Join(f.dir, "sessions.json"), `[{"id":"w-1","title":"secret title","profile":"work","path":"`+good+`/docs"}]`)
			return []string{good}
		}, "another agent-deck profile"},
		{"another profile, in a tree outside", func(t *testing.T, f *beckFake, own, good string) []string {
			wt := filepath.Join(t.TempDir(), "wt")
			testkit.Git(t, good, "worktree", "add", "-q", "--detach", wt)
			testkit.Write(t, filepath.Join(f.dir, "sessions.json"), `[{"id":"w-1","title":"secret title","profile":"work","path":"`+wt+`"}]`)
			return []string{good}
		}, "another agent-deck profile"},
		{"outside a session", func(t *testing.T, f *beckFake, own, good string) []string {
			if err := os.Remove(filepath.Join(f.dir, "current.json")); err != nil {
				t.Fatal(err)
			}
			return []string{good}
		}, "not inside an agent-deck session"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, own := allowFake(t)
			good := beckRepo(t, beckOffNew)
			args := c.prep(t, f, own, good)
			before := tree(t, good, own, os.Getenv("HORDE_HOME"))
			code, out := hordeRun(append([]string{"allow"}, args...)...)
			if code != 1 || !strings.Contains(out, "allow: refused: ") || !strings.Contains(out, c.want) {
				t.Errorf("exit %d: %s", code, out)
			}
			if f.asked() != "" || tree(t, good, own, os.Getenv("HORDE_HOME")) != before {
				t.Error("asked or written")
			}
			if strings.Contains(out, "secret title") || strings.Contains(out, "work") {
				t.Errorf("the other profile is named: %s", out)
			}
		})
	}
}

const good404 = "o such file"

// a repository whose plan fails is named and left out of the window; the others go on
func TestAllowLeavesOutWhatCannotWork(t *testing.T) {
	f, _ := allowFake(t)
	good, none := beckRepo(t, beckOffNew), beckRepo(t, "Dispatcher: on\nCode dirs: none\nOpen dirs: docs, .horde, backend, main.go\n")
	code, out := hordeRun("allow", none, good)
	if code != 1 || !strings.Contains(out, "allow: "+none+": left out: ") || !strings.Contains(out, "allow: "+good+": allowed (dispatcher)") {
		t.Errorf("exit %d: %s", code, out)
	}
	if strings.Contains(f.asked(), none) || strings.Contains(consentRows(t), none) {
		t.Errorf("asked = %q", f.asked())
	}
	if code, out := hordeRun("allow", none); code != 1 || !strings.Contains(out, "no repository is left") {
		t.Errorf("exit %d: %s", code, out)
	}
}

// a dispatcher may ask: the three refusals to it do not stop what the owner said yes to
func TestAllowFromADispatcher(t *testing.T) {
	_, own := allowFake(t)
	t.Setenv("HORDE_BECK_REPO", own)
	off, bare := beckRepo(t, beckOffNew), bareRepo(t)
	if code, out := hordeRun("allow", off, bare); code != 0 || strings.Count(out, ": allowed (dispatcher)") != 2 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if code, out := hordeRun("spawn", off, "--message-file", msgFile(t, own)); code != 0 {
		t.Errorf("spawn: exit %d: %s", code, out)
	}
}

// a repository with a dispatcher session: in order, only the consent row is written; with the key off and the settings
// cleared (horde dispatcher --off), both are shown and set right, nothing is restarted, and spawn wakes it afterwards
func TestAllowWithADispatcherSession(t *testing.T) {
	for _, cleared := range []bool{false, true} {
		t.Run(fmt.Sprintf("cleared %v", cleared), func(t *testing.T) {
			f, own := allowFake(t)
			main := beckRepo(t, beckOn)
			p, err := beckPrepare(main, false, false)
			if err != nil {
				t.Fatal(err)
			}
			row := wakeRow("d-1", filepath.Base(main)+"-dispatcher", main, "stopped", "--settings", p.settings)
			show := func(files ...any) {
				writeJSONFile(t, filepath.Join(f.dir, "show.json"), map[string]any{"id": "d-1", "instructions_files": files})
			}
			role := map[string]any{"path": p.role}
			show(role)
			if cleared {
				testkit.Write(t, p.profile, strings.Replace(testkit.Read(t, p.profile), "Beck: on", "Beck: off", 1))
				delete(row, "extra_args")
				show()
			}
			allowRows(t, f, own, row)
			before := tree(t, main)
			code, out := hordeRun("allow", main)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, out)
			}
			var set [][]string
			for _, c := range f.changes() {
				if c[1] != "set" {
					t.Errorf("called %q", c)
				}
				set = append(set, c)
			}
			if !cleared {
				if tree(t, main) != before || len(set) != 0 || !strings.Contains(f.asked(), "nothing else changes there") {
					t.Errorf("more than the row: %q, asked %q", set, f.asked())
				}
			} else {
				if len(set) != 2 || !slices.Contains(set[0], p.settings) || !slices.Contains(set[1], p.role) {
					t.Errorf("set = %q", set)
				}
				if a := f.asked(); !strings.Contains(a, "Beck: off -> on") || !strings.Contains(a, "session "+filepath.Base(main)+"-dispatcher (d-1) lacks the dispatcher settings") {
					t.Errorf("asked = %q", a)
				}
				row["extra_args"] = []string{"--settings", p.settings}
				show(role)
				allowRows(t, f, own, row)
			}
			if code, out := hordeRun("spawn", main, "--message-file", msgFile(t, own)); code != 0 || !strings.Contains(out, "spawn: woke") {
				t.Errorf("spawn: exit %d: %s", code, out)
			}
		})
	}
}

// a revoke ends every consent before it, launch and on rows too, without a window; a later yes counts again
func TestAllowRevoke(t *testing.T) {
	f, own := allowFake(t)
	msg := msgFile(t, own)
	for _, event := range []string{"launch", "on", "allow"} {
		main := repo.RealPath(beckRepo(t, beckOn))
		if event == "allow" {
			if code, out := hordeRun("allow", main); code != 0 {
				t.Fatalf("exit %d: %s", code, out)
			}
			if err := os.Remove(filepath.Join(f.dir, "asked")); err != nil {
				t.Fatal(err)
			}
		} else if err := beckLog(main, event, "o-1", ""); err != nil {
			t.Fatal(err)
		}
		n := len(f.changes())
		if code, out := hordeRun("allow", "--revoke", filepath.Join(main, "docs")); code != 0 || !strings.Contains(out, main+": revoked") || f.asked() != "" {
			t.Errorf("%s: exit %d: %s", event, code, out)
		}
		if code, out := hordeRun("spawn", main, "--message-file", msg); code != 1 || !strings.Contains(out, "was revoked") || len(f.changes()) != n {
			t.Errorf("%s: exit %d: %s", event, code, out)
		}
		if _, out := hordeRun("allow", "--list"); strings.Contains(out, main) {
			t.Errorf("%s: still listed: %s", event, out)
		}
		if code, out := hordeRun("allow", "--revoke", main); code != 1 || !strings.Contains(out, "no consent counts") {
			t.Errorf("%s: exit %d: %s", event, code, out)
		}
	}
	main := beckRepo(t, beckOn)
	hordeRun("allow", main)
	hordeRun("allow", "--revoke", main)
	if code, out := hordeRun("allow", main); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if code, out := hordeRun("spawn", main, "--message-file", msg); code != 0 {
		t.Errorf("allowed again: exit %d: %s", code, out)
	}
	// a repository that is gone can be revoked too, also when named through a link to its parent directory
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(main), link); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(main, main+".away"); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{main, filepath.Join(link, filepath.Base(main))} {
		if err := beckLog(repo.RealPath(main), "on", "", ""); err != nil {
			t.Fatal(err)
		}
		if code, out := hordeRun("allow", "--revoke", arg); code != 0 || strings.Count(out, ": revoked") != 1 {
			t.Errorf("%s: exit %d: %s", arg, code, out)
		}
		if _, out := hordeRun("allow", "--list"); !strings.Contains(out, "no consent counts now") {
			t.Errorf("%s: still listed: %s", arg, out)
		}
	}
}

// the consent is for the path: a link to the repository is that repository, but a link put in its place is another one
func TestAllowFollowsNoLink(t *testing.T) {
	f, own := allowFake(t)
	msg, main, other := msgFile(t, own), beckRepo(t, beckOn), beckRepo(t, beckOn)
	if code, out := hordeRun("allow", main); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(main, link); err != nil {
		t.Fatal(err)
	}
	if code, out := hordeRun("spawn", link, "--message-file", msg); code != 0 {
		t.Errorf("exit %d: %s", code, out)
	}
	n := len(f.changes())
	if err := os.Rename(main, main+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, main); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"spawn", main, "--message-file", msg}, "never launched a dispatcher"},
		{[]string{"spawn", main, "--session", "docs", "--message-file", msg}, "has not allowed starting sessions"},
	} {
		if code, out := hordeRun(c.args...); code != 1 || !strings.Contains(out, c.want) || len(f.changes()) != n {
			t.Errorf("%q: exit %d: %s", c.args, code, out)
		}
	}
}

func TestAllowUsage(t *testing.T) {
	f, _ := allowFake(t)
	for _, args := range [][]string{nil, {"--sessions-only"}, {"a", "--sessions-only"}, {"--revoke"}, {"--list", "a"}, {"a", "--revoke", "b"},
		{"--revoke", "--sessions-only", "a"}, {"--sessions-only", "a", "--sessions-only", "b"}, {"--yes", "a"}, {""}} {
		if code, out := hordeRun(append([]string{"allow"}, args...)...); code != 64 || !strings.Contains(out, "usage: horde allow") {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
	if f.asked() != "" {
		t.Error("asked")
	}
}

// sessionRepo is an allowed repository with a stopped session docs in it, and the caller's message file.
func sessionRepo(t *testing.T, scope string) (f *beckFake, own, main, msg string, row map[string]any) {
	t.Helper()
	f, own = allowFake(t)
	main = repo.RealPath(beckRepo(t, beckOn))
	args := []string{"allow", main}
	if scope == "sessions" {
		args = []string{"allow", "--sessions-only", main}
	}
	if code, out := hordeRun(args...); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	row = wakeRow("s-9", "docs", main, "stopped", "--model", "x")
	allowRows(t, f, own, row)
	return f, own, main, msgFile(t, own), row
}

func TestSpawnSessionStartsAStoppedOne(t *testing.T) {
	for _, scope := range []string{"dispatcher", "sessions"} {
		for _, where := range []string{"main", "worktree"} {
			t.Run(scope+" "+where, func(t *testing.T) {
				f, own, main, msg, row := sessionRepo(t, scope)
				if where == "worktree" {
					wt := filepath.Join(t.TempDir(), "wt")
					testkit.Git(t, main, "worktree", "add", "-q", "--detach", wt)
					row["path"] = wt
					allowRows(t, f, own, row)
				}
				code, out := hordeRun("spawn", main, "--session", "docs", "--message-file", msg)
				if code != 0 || !strings.Contains(out, "spawn: woke docs, message delivered") {
					t.Fatalf("exit %d: %s", code, out)
				}
				ch := f.changes()
				if len(ch) != 2 || !slices.Equal(ch[0], []string{"session", "start", "s-9", "--json"}) || ch[1][1] != "send" || !slices.Contains(ch[1], "--idempotency-key") {
					t.Errorf("calls = %q", ch)
				}
				if got := testkit.Read(t, filepath.Join(f.dir, "sent")); got != "[horde tell from chief]\n\ngo on with the docs" {
					t.Errorf("sent %q", got)
				}
				if rows := wakeLogRows(t); len(rows) != 1 || rows[0]["repo"] != main || rows[0]["session"] != "s-9" {
					t.Errorf("wake rows = %q", rows)
				}
			})
		}
	}
}

// the printed command repeats exactly the signed text, which no file of the caller holds
func TestSpawnSessionUnprovenNamesTheRepeat(t *testing.T) {
	f, _, main, msg, _ := sessionRepo(t, "sessions")
	testkit.Write(t, filepath.Join(f.dir, "start.json"), `{"success":true,"status":"queued"}`)
	code, out := hordeRun("spawn", main, "--session", "docs", "--message-file", msg)
	_, rest, ok := strings.Cut(out, "--message-file ")
	file, _, _ := strings.Cut(rest, " ")
	if code != 1 || !ok || !strings.Contains(out, "--idempotency-key horde-wake-s-9-") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got := testkit.Read(t, file); got != "[horde tell from chief]\n\ngo on with the docs" {
		t.Errorf("the repeat sends %q", got)
	}
}

func TestSpawnSessionRefusals(t *testing.T) {
	type env struct {
		f              *beckFake
		own, main, msg string
		row            map[string]any
	}
	for _, c := range []struct {
		name string
		prep func(t *testing.T, e *env) []string // nil: spawn main --session docs
		want string
	}{
		{"not allowed", func(t *testing.T, e *env) []string {
			return []string{beckRepo(t, beckOn), "--session", "docs"}
		}, "has not allowed starting sessions"},
		{"revoked", func(t *testing.T, e *env) []string { hordeRun("allow", "--revoke", e.main); return nil }, "has not allowed starting sessions"},
		{"no such title", func(t *testing.T, e *env) []string { return []string{e.main, "--session", "doc"} }, "no session titled"},
		{"two sessions", func(t *testing.T, e *env) []string {
			allowRows(t, e.f, e.own, e.row, wakeRow("s-8", "docs", e.main, "stopped"))
			return nil
		}, "2 sessions titled"},
		{"another repository", func(t *testing.T, e *env) []string {
			e.row["path"] = beckRepo(t, beckOn)
			return nil
		}, "does not sit in"},
		{"directory gone", func(t *testing.T, e *env) []string {
			e.row["path"] = filepath.Join(e.main, ".worktrees", "gone")
			return nil
		}, "directory is gone"},
		{"not claude", func(t *testing.T, e *env) []string { e.row["tool"] = "codex"; return nil }, "tool codex"},
		{"live", func(t *testing.T, e *env) []string { e.row["status"] = "idle"; return nil }, "horde tell docs --message-file"},
		{"task executor", func(t *testing.T, e *env) []string {
			if err := os.MkdirAll(filepath.Join(e.main, ".horde", "tasks", "docs"), 0o755); err != nil {
				t.Fatal(err)
			}
			return nil
		}, "task executor"},
		{"dispatcher title", func(t *testing.T, e *env) []string {
			return []string{e.main, "--session", filepath.Base(e.main) + "-dispatcher"}
		}, "is a dispatcher title"},
		{"own repository", func(t *testing.T, e *env) []string { return []string{e.own, "--session", "docs"} }, "own repository"},
		{"message file outside the caller's repository", func(t *testing.T, e *env) []string {
			e.msg = filepath.Join(t.TempDir(), "m.md")
			testkit.Write(t, e.msg, "x\n")
			return nil
		}, "outside the main checkout"},
		{"empty message file", func(t *testing.T, e *env) []string { testkit.Write(t, e.msg, " \n"); return nil }, "is empty"},
		{"start fails", func(t *testing.T, e *env) []string { t.Setenv("FAKE_STARTFAIL", "1"); return nil }, "did not start"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := &env{}
			e.f, e.own, e.main, e.msg, e.row = sessionRepo(t, "dispatcher")
			args := c.prep(t, e)
			if args == nil {
				args = []string{e.main, "--session", "docs"}
			}
			if c.name != "two sessions" {
				allowRows(t, e.f, e.own, e.row)
			}
			code, out := hordeRun(append(append([]string{"spawn"}, args...), "--message-file", e.msg)...)
			if code != 1 || !strings.Contains(out, "spawn: refused ") || !strings.Contains(out, c.want) {
				t.Errorf("exit %d: %s", code, out)
			}
			for _, ch := range e.f.changes() {
				if c.name != "start fails" || ch[1] != "start" {
					t.Errorf("called %q", ch)
				}
			}
		})
	}
	f, _ := allowFake(t)
	for _, args := range [][]string{{"--session"}, {"--session", ""}, {"--session="}, {"--session", "a", "--session", "b"}, {"--session", "a", "--name", "p"}, {"--session", "a", "--profile", "work"}} {
		if code, out := hordeRun(append([]string{"spawn", "x", "--message-file", "y"}, args...)...); code != 64 {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
	if len(f.calls()) != 0 {
		t.Errorf("calls = %q", f.calls())
	}
}
