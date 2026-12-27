package horde

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// launches are the logged agent-deck launch calls.
func (f *beckFake) launches() [][]string {
	var out [][]string
	for _, c := range f.calls() {
		if c[0] == "launch" {
			out = append(out, c)
		}
	}
	return out
}

func TestBeckNameLaunchesPartTitle(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	base := filepath.Base(main)
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"b1","title":"`+base+`-beck","status":"running"}]`)
	var out, errb bytes.Buffer
	if code := run([]string{"beck", main, "--name", "site"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	l := f.launches()
	if len(l) != 1 || l[0][4] != base+"-site-dispatcher" {
		t.Fatalf("launches = %q", l)
	}
	rows := strings.Split(strings.TrimSpace(testkit.Read(t, filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl"))), "\n")
	var row map[string]string
	if len(rows) != 1 || json.Unmarshal([]byte(rows[0]), &row) != nil || row["title"] != base+"-site-dispatcher" || row["event"] != "launch" {
		t.Errorf("log rows = %q", rows)
	}
	// the same title again, in any state, is refused before a launch
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"b2","title":"`+base+`-site-beck","status":"stopped"}]`)
	out.Reset()
	if code := run([]string{"beck", "--name=site", main}, &out, &errb); code != 1 || !strings.Contains(out.String(), "session "+base+"-site-beck exists (state stopped)") ||
		!strings.Contains(out.String(), "agent-deck -p personal session send "+base+"-site-beck") {
		t.Errorf("existing title: exit %d: %s", code, out.String())
	}
	if l := f.launches(); len(l) != 1 {
		t.Errorf("launches = %q", l)
	}
}

func TestBeckNameRefusesBadPart(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	for _, bad := range []string{"Site", "a_b", "", "a/b", "a b", "x.y", "--on"} {
		var out, errb bytes.Buffer
		if code := run([]string{"beck", main, "--name", bad}, &out, &errb); code != 64 || !strings.Contains(errb.String(), "--name") {
			t.Errorf("%q: exit %d: %s%s", bad, code, out.String(), errb.String())
		}
	}
	var out, errb bytes.Buffer
	if code := run([]string{"beck", main, "--name"}, &out, &errb); code != 64 {
		t.Errorf("--name without a value: exit %d", code)
	}
	if code := run([]string{"beck", "--settings-only", "--name", "site", main}, &out, &errb); code != 64 { // the settings have no name
		t.Errorf("--name with --settings-only: exit %d", code)
	}
	if c := f.calls(); len(c) != 0 {
		t.Errorf("agent-deck called: %q", c)
	}
}

func TestBeckSwitchTwoBecks(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	base := filepath.Base(main)
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), fmt.Sprintf(`[
{"id":"b-main","title":%q,"path":%q,"profile":"personal"},
{"id":"b-site","title":%q,"path":%q,"profile":"personal"},
{"id":"lead","title":"horde-lead","path":%q,"profile":"personal"}]`, base+"-beck", main, base+"-site-beck", main, main))
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"b-main","status":"waiting","status_source":"live"},{"id":"b-site","status":"waiting","status_source":"live"}]`)
	var out, errb bytes.Buffer
	if code := run([]string{"beck", "--off", "--name", "site", main}, &out, &errb); code != 0 {
		t.Fatalf("--off --name: exit %d: %s%s", code, out.String(), errb.String())
	}
	want := [][]string{{"session", "set", "b-site", "extra-args", ""}, {"session", "set", "b-site", "instructions-file", ""}, {"session", "restart", "--force", "b-site"}}
	if got := f.changes(); !reflect.DeepEqual(got, want) {
		t.Errorf("--off --name site: %q\nwant %q", got, want)
	}
	if !strings.Contains(out.String(), "b-site ("+base+"-site-beck) unrestricted, restarted") {
		t.Errorf("output: %s", out.String())
	}
	// one named beck off leaves the repository-wide Beck: on, so a plain start still passes the Beck check
	if p := testkit.Read(t, filepath.Join(main, ".horde", "profile.md")); !strings.Contains(p, "Beck: on\n") {
		t.Errorf("profile after --off --name:\n%s", p)
	}
	if _, err := beckPrepare(main, false, false); err != nil {
		t.Errorf("a start after --off --name: %v", err)
	}
	out.Reset()
	if code := run([]string{"beck", "--on", main}, &out, &errb); code != 0 {
		t.Fatalf("--on: exit %d: %s%s", code, out.String(), errb.String())
	}
	var ids []string
	for _, c := range f.changes()[3:] {
		if c[1] == "restart" {
			ids = append(ids, c[3])
		}
	}
	if !reflect.DeepEqual(ids, []string{"b-main", "b-site"}) {
		t.Errorf("--on restarted %q, want both becks", ids)
	}
	out.Reset()
	if code := run([]string{"beck", "--off", "--name", "cli", main}, &out, &errb); code != 1 || !strings.Contains(out.String(), "no dispatcher session matched "+base+"-cli-dispatcher") {
		t.Errorf("unknown part: exit %d: %s", code, out.String())
	}
	if code := run([]string{"beck", "--off", "--name", "site", "--session", "b-site", main}, &out, &errb); code != 64 {
		t.Errorf("--name with --session: exit %d", code)
	}
	// a part-beck's id needs no --force
	out.Reset()
	if code := run([]string{"beck", "--off", "--session", "b-site", main}, &out, &errb); code != 0 {
		t.Errorf("--session of a part beck: exit %d: %s", code, out.String())
	}
}

// A session that could not be switched makes the exit code 1; the others are still tried and the profile stays switched.
func TestBeckSwitchFailedSessionExitsOne(t *testing.T) {
	for _, mode := range []string{"off", "on"} {
		for _, call := range []string{"set", "restart", "list"} { // list: whether the session runs cannot be read
			t.Run(mode+" "+call, func(t *testing.T) {
				f := newBeckFake(t)
				main := beckRepo(t, strings.Replace(beckOn, "Beck: on", "Beck: "+map[string]string{"off": "on", "on": "off"}[mode], 1))
				base := filepath.Base(main)
				testkit.Write(t, filepath.Join(f.dir, "sessions.json"), fmt.Sprintf(`[
{"id":"b-main","title":%q,"path":%q,"profile":"work"},
{"id":"b-site","title":%q,"path":%q,"profile":"personal"}]`, base+"-dispatcher", main, base+"-site-dispatcher", main))
				testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"b-main","status":"waiting","status_source":"live"},{"id":"b-site","status":"waiting","status_source":"live"}]`)
				deckWrapped(t, f, "case \"$*\" in '-p work session "+call+" '*|'-p work "+call+" --json') echo 'session locked' >&2; exit 1 ;; esac")
				var out, errb bytes.Buffer
				if code := run([]string{"dispatcher", "--" + mode, main}, &out, &errb); code != 1 {
					t.Errorf("exit %d, want 1: %s%s", code, out.String(), errb.String())
				}
				if s := out.String(); !strings.Contains(s, "session locked; set extra-args and instructions-file and restart it by hand") || !strings.Contains(s, "b-site ("+base+"-site-dispatcher) "+map[string]string{"off": "unrestricted", "on": "restricted"}[mode]+", restarted") {
					t.Errorf("output: %s", s)
				}
				if p := testkit.Read(t, filepath.Join(main, ".horde", "profile.md")); !strings.Contains(p, "Beck: "+mode+"\n") {
					t.Errorf("profile:\n%s", p)
				}
			})
		}
	}
}

// The on row is the owner's consent for horde spawn: one that was not written is said.
func TestBeckSwitchSaysLogRowNotWritten(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	testkit.Write(t, filepath.Join(f.dir, "sessions.json"), fmt.Sprintf(`[{"id":"b-main","title":%q,"path":%q,"profile":"personal"}]`, filepath.Base(main)+"-dispatcher", main))
	if err := os.MkdirAll(filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl"), 0o700); err != nil { // a directory cannot be appended to
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"dispatcher", "--on", main}, &out, &errb); code != 0 || !strings.Contains(out.String(), "dispatcher: log row not written: ") || !strings.Contains(out.String(), " restricted, ") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

func TestSpawnName(t *testing.T) {
	f, main, msg := spawnRepo(t, beckOn)
	base := filepath.Base(main)
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"b1","title":"`+base+`-beck","status":"running"}]`)
	var out, errb bytes.Buffer
	if code := run([]string{"spawn", main, "--message-file", msg, "--name", "site"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if l := f.launches(); len(l) != 1 || l[0][4] != base+"-site-dispatcher" {
		t.Errorf("launches = %q", l)
	}
	testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"b2","title":"`+base+`-site-beck","status":"idle","status_source":"live"}]`)
	out.Reset()
	if code := run([]string{"spawn", main, "--message-file", msg, "--name", "site"}, &out, &errb); code != 1 ||
		!strings.Contains(out.String(), "session "+base+"-site-beck is live") || !strings.Contains(out.String(), "horde tell "+base+"-site-beck") {
		t.Errorf("existing part beck: exit %d: %s", code, out.String())
	}
	if code := run([]string{"spawn", main, "--message-file", msg, "--name", "Bad"}, &out, &errb); code != 64 {
		t.Errorf("bad part: exit %d", code)
	}
}

func TestTasksLeadFilter(t *testing.T) {
	repo := tasksRepo(t)
	brief := func(id, lead string) {
		testkit.Write(t, filepath.Join(repo, ".horde", "tasks", id, "brief.md"), "# Task "+id+"\nTicket: none     Lead session: "+lead+"     Base: main @ abc\n\n## Objective\nLead session: other\n")
	}
	brief("A-open", "r-site-beck")
	brief("B-reported", "r-beck")
	// another field after Lead session, or none at all, still gives the bare title
	testkit.Write(t, filepath.Join(repo, ".horde", "tasks", "C-blocked", "brief.md"), "# Task C\nLead session: r-site-beck     Ticket: none\n")
	testkit.Write(t, filepath.Join(repo, ".horde", "tasks", "D-failed", "brief.md"), "# Task D\nTicket: none     Lead session: r-site-beck\n")
	var out, errb bytes.Buffer
	if code := run([]string{"tasks", "--lead", "r-site-beck", repo}, &out, &errb); code != 0 || strings.Count(out.String(), "\n") != 3 || !strings.HasPrefix(out.String(), "A-open  open") || !strings.Contains(out.String(), "C-blocked") || !strings.Contains(out.String(), "D-failed") {
		t.Errorf("--lead r-site-beck: exit %d: %q %q", code, out.String(), errb.String())
	}
	out.Reset()
	if code := run([]string{"tasks", "--all", "--lead", "r-beck", repo}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "B-reported  reported") || strings.Count(out.String(), "\n") != 1 {
		t.Errorf("--all --lead r-beck: exit %d: %q", code, out.String())
	}
	out.Reset()
	if code := run([]string{"tasks", "--lead", "other", repo}, &out, &errb); code != 0 || out.String() != "" { // a Lead session line below the header does not count
		t.Errorf("--lead other: %q", out.String())
	}
	for _, args := range [][]string{{"--lead"}, {"--lead", "--all", repo}, {"--lead=--all", repo}} { // a flag is never a title
		if code := run(append([]string{"tasks"}, args...), &out, &errb); code != 64 {
			t.Errorf("%q: exit %d", args, code)
		}
	}
}
