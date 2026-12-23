package digest

import (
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

// both fills every source on both sides; each text of a side carries that side's marker.
func (e digestEnv) both(t *testing.T) {
	t.Helper()
	e.register(t, "personal", "work")
	for side, mark := range map[string]string{"personal": "PRIVATE", "work": "SECRET"} {
		ts := "2026-11-15T10:00:00Z"
		e.transcript(t, side, "s1.jsonl", bashUse(ts, side+"1", "echo "+mark), refusal(ts, side+"1", "PreToolUse:Bash hook error: "+mark),
			stopRow(ts, side+"s", "Stop hook feedback:\n["+mark+"]: x"))
		e.feedback(t, ts, "note", e.repo(side), mark)
		e.report(t, side, "T-"+mark, ts, obj{"lessons": []any{mark}})
		e.ledger(t, side, "S-"+mark, ts, false, "1", mark)
		e.ledger(t, side, "S-"+mark, ts, false, "2", mark)
	}
}

// Nothing of the other side is counted or printed, and its repositories are not opened (their .horde is unreadable
// here). Its transcripts are opened only as far as the first cwd, which decides their side.
func TestDigestSideBoundary(t *testing.T) {
	for side, other := range map[string]string{"personal": "work", "work": "personal"} {
		t.Run(side, func(t *testing.T) {
			e := newDigestEnv(t)
			e.both(t)
			locked := filepath.Join(e.repo(other), ".horde")
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
			mark, foreign := "PRIVATE", "SECRET"
			if side == "work" {
				mark, foreign = foreign, mark
			}
			for _, format := range []string{"--json", "--prompt"} {
				out, errs, code := digestRun(t, "--side", side, "--since", winSince, "--until", winUntil, format)
				if code != 0 || errs != "" || strings.Contains(out, foreign) || !strings.Contains(out, mark) {
					t.Errorf("%s: exit %d, stderr %q\n%s", format, code, errs, out)
				}
			}
			d := digestJSON(t, side)
			want := map[string]int{"premise": 0, "refusals": 1, "refusals_previous": 0, "denied": 0, "denied_previous": 0, "stop": 1, "stop_previous": 0, "ledger_repeats": 1, "feedback": 1, "lessons": 1}
			if !reflect.DeepEqual(d.Totals, want) {
				t.Errorf("totals %v, want %v", d.Totals, want)
			}
		})
	}
}

// A registered path that is a symlink into $HOME/work is work.
func TestDigestSymlinkedWorkRepoIsWork(t *testing.T) {
	e := newDigestEnv(t)
	e.report(t, "work", "T-1", "2026-11-15T10:00:00Z", obj{"lessons": []any{"SECRET"}})
	link := filepath.Join(e.home, "projects-link")
	if err := os.Symlink(e.repo("work"), link); err != nil {
		t.Fatal(err)
	}
	appendFile(t, filepath.Join(e.data, "repos"), link+"\n")
	if d := digestJSON(t, "personal"); len(d.Lessons) != 0 {
		t.Errorf("personal side read a work repo: %+v", d.Lessons)
	}
	if d := digestJSON(t, "work"); len(d.Lessons) != 1 {
		t.Errorf("work side: %+v", d.Lessons)
	}
}

func TestDigestDefaultSideFollowsDirectory(t *testing.T) {
	e := newDigestEnv(t)
	for _, c := range []struct{ dir, side string }{
		{filepath.Join(e.home, "work", "acme", "sub"), "work"},
		{filepath.Join(e.home, "workshop"), "personal"},
		{e.home, "personal"},
	} {
		if err := os.MkdirAll(c.dir, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(c.dir)
		if out, errs, _ := digestRun(t, "--since", "2000-01-01T00:00:00Z"); !strings.HasPrefix(out, "no new signals for "+c.side+" ") {
			t.Errorf("%s: %q %q", c.dir, out, errs)
		}
	}
}

// raw appends rows to <projects>/<folder>/<rel> exactly as given.
func (e digestEnv) raw(t *testing.T, folder, rel string, rows ...map[string]any) {
	t.Helper()
	for _, r := range rows {
		appendFile(t, filepath.Join(e.home, ".claude", "projects", folder, rel), testkit.JsonLine(t, r))
	}
}

// Counting spec rev 2: the first cwd of a file decides its side; the folder name only when no row has one.
func TestDigestTranscriptSide(t *testing.T) {
	for _, homeName := range []string{"home", "john.doe_x y"} {
		t.Run(homeName, func(t *testing.T) {
			e := newDigestEnvAt(t, homeName)
			n := 0
			// file writes one transcript with one refusal named after the case; cwd "" means no row has one.
			file := func(name, folder, cwd string) {
				n++
				row := refusal("2026-11-15T10:00:00Z", fmt.Sprintf("id%d", n), "PreToolUse:Bash hook error: "+name)
				if cwd == "" {
					e.raw(t, folder, fmt.Sprintf("s%d.jsonl", n), row)
					return
				}
				// the first row with a string cwd decides; an odd one before it and a different one after it do not
				first := obj{"type": "mode", "cwd": 7}
				second := obj{"type": "system", "cwd": cwd}
				row["cwd"] = e.home + "/projects/later"
				if strings.HasPrefix(name, "personal") {
					row["cwd"] = e.home + "/work/later"
				}
				e.raw(t, folder, fmt.Sprintf("s%d.jsonl", n), first, second, row)
			}
			work := encoded(e.home + "/work/acme")
			personal := encoded(e.home + "/projects/app")
			temp := "/private/tmp/claude-501/" + work + "/sess/scratchpad"

			file("personal work-tools cwd", encoded(e.home+"/work-tools"), e.home+"/work-tools")
			file("personal cwd beats a work folder", work, e.home+"/projects/app")
			file("personal home cwd", personal, e.home)
			file("personal temp of a personal session", personal, "/tmp/claude-501/"+personal+"/s/scratchpad")
			file("personal no cwd", personal, "")
			file("personal no cwd, the work directory itself", encoded(e.home+"/work"), "")
			file("personal no cwd, temp of a personal session", encoded("/private/tmp/claude-501/"+personal), "")
			file("work cwd in another case", personal, e.home+"/Work/x")
			file("work directory itself", personal, e.home+"/work")
			file("work uncleaned cwd", personal, e.home+"//projects/../work/acme/")
			file("work scratchpad", personal, temp)
			file("work scratchpad under tmp in another case", personal, strings.ToUpper("/tmp/claude-501/"+work)+"/x")
			file("work no cwd", work, "")
			file("work no cwd in another case", strings.ToUpper(work)+"-OTHER", "") // a folder of its own on any file system
			file("work no cwd, temp folder", encoded(temp), "")

			for _, side := range []string{"personal", "work"} {
				var got []string
				for k := range digestJSON(t, side).Groups {
					got = append(got, strings.TrimPrefix(k, "Bash: "))
				}
				want := map[string]int{"personal": 7, "work": 8}[side]
				for _, name := range got {
					if !strings.HasPrefix(name, side) {
						t.Errorf("%s side counted %q", side, name)
					}
				}
				if len(got) != want {
					slices.Sort(got)
					t.Errorf("%s side counted %d files, want %d: %q", side, len(got), want, got)
				}
			}
		})
	}
}

// An unreadable transcript has no readable cwd, so its folder name decides whose problem it is.
func TestDigestUnreadableTranscriptOfTheOtherSide(t *testing.T) {
	e := newDigestEnv(t)
	e.both(t)
	folder := e.projectDir("work") + "-two"
	appendFile(t, filepath.Join(folder, "s.jsonl"), "{}\n")
	for _, p := range []string{filepath.Join(e.projectDir("work"), "s1.jsonl"), folder} {
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p, 0o755) })
	}
	if _, errs, code := digestRun(t, "--side", "personal"); code != 0 || errs != "" {
		t.Errorf("personal: %d %q", code, errs)
	}
	_, errs, code := digestRun(t, "--side", "work")
	if code != 1 || !strings.Contains(errs, "s1.jsonl") || !strings.Contains(errs, "-two") {
		t.Errorf("work: %d %q", code, errs)
	}
}

// Repository paths are compared without regard to case; a path that is not absolute belongs to neither side.
func TestDigestRepoPaths(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	e.feedback(t, ts, "note", filepath.Join(e.home, "Work", "acme"), "SECRET upper")
	e.feedback(t, ts, "note", filepath.Join(e.home, "WORK"), "SECRET root")
	e.feedback(t, ts, "note", "work/acme", "relative")
	e.feedback(t, ts, "note", ".", "dot")
	e.feedback(t, "2026-11-01T10:00:00Z", "note", "old/relative", "outside the window")
	appendFile(t, filepath.Join(e.data, "feedback.jsonl"), `{"ts":"`+ts+`","kind":"note","repo":7,"text":"odd repo"}`+"\n")
	appendFile(t, filepath.Join(e.data, "repos"), "projects/app\n~/work/acme\n")
	e.report(t, "personal", "T-1", ts, obj{"lessons": []any{"reached through a relative path"}})
	t.Chdir(e.home) // where the relative registry line would resolve
	for side, texts := range map[string]int{"personal": 0, "work": 2} {
		d := digestJSON(t, side)
		if d.Totals["feedback"] != texts || len(d.Lessons) != 0 {
			t.Errorf("%s: totals %v, lessons %+v", side, d.Totals, d.Lessons)
		}
		want := []string{"skipped 2 registry paths that are not absolute", "skipped 3 feedback rows whose repo is not an absolute path"}
		if !reflect.DeepEqual(d.Notes, want) {
			t.Errorf("%s: notes %q", side, d.Notes)
		}
	}
}

// On the personal side a line of a sample that names a path under $HOME/work is hidden; the call still counts. The
// work side shows its samples as they are.
func TestDigestPersonalSamplesHideWorkPaths(t *testing.T) {
	for _, side := range []string{"personal", "work"} {
		t.Run(side, func(t *testing.T) {
			e := newDigestEnv(t)
			filler := strings.Repeat("x", 200)
			head := func(command string) string { return repo.OneLine(command, 160) }
			cases := []struct {
				command  string
				personal func(command string) string // the sample on the personal side
			}{
				{"cat " + e.home + "/work/acme/a", nil},
				{"cat " + strings.ToUpper(e.home+"/work/acme") + "/b", nil},
				{"ls " + e.home + "/work", nil},
				{"ls " + e.home + "/work-tools/acme", nil}, // over-hidden: the safe direction
				{"ls ~/work/acme", nil},
				{"ls $HOME/work", nil},
				{"ls ${HOME}/work/acme", nil},
				{"ls " + e.home + "/workshop/x ~/works/y /srv/work/z", head},
				// hidden line by line: only in a trigger line
				{"echo " + filler + "\nmarker8 " + e.home + "/work/acme/c", func(c string) string { return head(c) + "\nline 2: " + hiddenText }},
				// the cut around a late trigger would start inside the path
				{"echo " + filler + " " + e.home + "/work/acme/d marker9", func(c string) string { return head(c) + "\nline 1: " + hiddenText }},
				// a path past everything that is shown is not printed
				{"echo " + filler + " " + e.home + "/work/acme/e", head},
			}
			ts := "2026-11-15T10:00:00Z"
			for i, c := range cases {
				id := fmt.Sprintf("id%d", i)
				e.transcript(t, side, "s1.jsonl", bashUse(ts, id, c.command),
					refusal(ts, id, fmt.Sprintf("PreToolUse:Bash hook error: marker%d is blocked", i)))
			}
			e.transcript(t, side, "s1.jsonl", toolUse(ts, "w", "Write", obj{"file_path": e.home + "/work/acme/f"}),
				refusal(ts, "w", "PreToolUse:Write hook error: no"))

			d := digestJSON(t, side)
			for i, c := range cases {
				g := d.Groups[fmt.Sprintf("Bash: marker%d is blocked", i)]
				if g.Total != 1 || len(g.Samples) != 1 {
					t.Fatalf("case %d: %+v", i, g)
				}
				switch {
				case side == "work":
					if !strings.HasPrefix(g.Samples[0], head(c.command)) || strings.Contains(g.Samples[0], hiddenText) {
						t.Errorf("case %d: work sample changed: %q", i, g.Samples[0])
					}
				case c.personal == nil:
					if g.Samples[0] != hiddenText {
						t.Errorf("case %d: %q, want it hidden", i, g.Samples[0])
					}
				case g.Samples[0] != c.personal(c.command):
					t.Errorf("case %d: sample\n got %q\nwant %q", i, g.Samples[0], c.personal(c.command))
				}
			}
			if g := d.Groups["Write: no"]; g.Total != 1 || (g.Samples[0] == hiddenText) != (side == "personal") {
				t.Errorf("tool input: %+v", g)
			}
			out, _, _ := digestRun(t, "--side", side, "--since", winSince, "--until", winUntil, "--prompt")
			if got := strings.Contains(strings.ToLower(out), "work/acme"); got != (side == "work") {
				t.Errorf("work paths in the text output: %v\n%s", got, out)
			}
		})
	}
}

// Every string of the personal output passes through one function, whatever field it sits in.
func TestDigestPersonalOutputHidesWorkPaths(t *testing.T) {
	e := newDigestEnv(t)
	e.register(t, "personal")
	ts := "2026-11-15T10:00:00Z"
	work := e.home + "/work/acme"
	e.transcript(t, "personal", "s1.jsonl",
		bashUse(ts, "A", "cat "+work+"/sample"), refusal(ts, "A", "PreToolUse:Bash hook error: ["+work+"/one.sh]: blocked"),
		refusal(ts, "B", "PreToolUse:Bash hook error: ["+work+"/two.sh]: blocked"),
		refusal(ts, "C", "PreToolUse:Bash hook error: ["+work+"/two.sh]: blocked"),
		stopRow(ts, "s", "Stop hook feedback:\n[~/work/acme/stop.py]: no"))
	appendFile(t, filepath.Join(e.home, ".local", "share", "claude-managed-settings", "premise-check.json"),
		testkit.JsonLine(t, obj{"claude_version": "1", "at": ts, "results": []any{obj{"rule": "glob", "holds": false, "output": "no such file " + work}}}))
	for _, id := range []string{"1", "2"} {
		e.ledger(t, "personal", "S1", ts, false, id, "make -C "+work)
	}
	e.feedback(t, ts, "note", e.repo("personal"), "first line\nsee "+work)
	e.report(t, "personal", "T-1", ts, obj{"lessons": []any{"copied from " + work, "kept lesson"}})

	args := []string{"--side", "personal", "--since", winSince, "--until", winUntil}
	for _, format := range [][]string{nil, {"--json"}} {
		out, errs, code := digestRun(t, append(args, format...)...)
		if code != 0 || errs != "" || strings.Contains(strings.ToLower(out+errs), strings.ToLower(e.home+"/work")) || strings.Contains(out, "acme") {
			t.Errorf("%v: exit %d, stderr %q\n%s", format, code, errs, out)
		}
		if !strings.Contains(out, hiddenText) || !strings.Contains(out, "kept lesson") {
			t.Errorf("%v: placeholder or the clean lesson missing:\n%s", format, out)
		}
	}
	// hidden group keys stay apart, and every count stays
	d := digestJSON(t, "personal")
	var totals []int
	for k, g := range d.Groups {
		if !strings.HasPrefix(k, hiddenText) {
			t.Errorf("group key %q", k)
		}
		totals = append(totals, g.Total)
	}
	slices.Sort(totals)
	if !reflect.DeepEqual(totals, []int{1, 1, 2}) {
		t.Errorf("group totals %v", totals)
	}
	want := map[string]int{"premise": 1, "refusals": 3, "refusals_previous": 0, "denied": 0, "denied_previous": 0, "stop": 1, "stop_previous": 0, "ledger_repeats": 1, "feedback": 1, "lessons": 2}
	if !reflect.DeepEqual(d.Totals, want) || d.Premise[0].Rule != "glob" || d.Feedback[0].Latest[0].Text != hiddenText || d.LedgerRepeats[0].Command != hiddenText {
		t.Errorf("totals %v, premise %+v, feedback %+v, ledger %+v", d.Totals, d.Premise, d.Feedback, d.LedgerRepeats)
	}
	// notes and unreadable sources go to stderr through the same function
	for _, premise := range []string{e.home + "/work/none.json", e.home + "/work"} {
		if err := os.MkdirAll(filepath.Join(e.home, "work"), 0o755); err != nil {
			t.Fatal(err)
		}
		out, errs, _ := digestRun(t, append(args, "--premise-state", premise)...)
		if !strings.Contains(errs, hiddenText) || strings.Contains(out+errs, e.home+"/work") {
			t.Errorf("%s: stderr %q\n%s", premise, errs, out)
		}
	}
}
