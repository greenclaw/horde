package ship

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

func TestOpenRefForms(t *testing.T) {
	const name = "github.com/o/r"
	ticket := openRef("# T\nTicket: t:#26     Lead session: l", name, 7)
	for line, want := range map[string]bool{
		"t:#26": true, "(T:#26)": true, "pr:#7.": true, "o/r#26": true, "O/R#7": true,
		"https://github.com/o/r/issues/26": true, "see https://github.com/o/r/pull/7#x": true, "github.com/o/r#26": true,
		"t:#266": false, "pr:#26": false, "t:#7": false, "#26": false, "at:#26": false,
		"x/r#26": false, "no/r#26": false, "https://github.com/x/r/issues/26": false, "https://github.com/o/r/issues/266": false,
	} {
		if got := ticket.MatchString(line); got != want {
			t.Errorf("%q: %v", line, got)
		}
	}
	// what a header Ticket is searched as, with the repository known or not; lines: "+" matches, "-" does not
	for _, c := range []struct {
		header, name string
		yes, no      []string
	}{
		{"o/r#26", name, []string{"t:#26", "o/r#26", "https://github.com/o/r/issues/26"}, []string{"pr:#26"}},
		{"GitHub O/R#26     Lead session: l", name, []string{"t:#26", "o/r#26"}, nil},
		{"https://github.com/o/r/issues/26", name, []string{"t:#26", "o/r#26"}, []string{"pr:#26"}},
		// t:#N is the brief's ticket whatever the repository is
		{"o/r#26", "", []string{"t:#26"}, []string{"o/r#26"}},
		{"x/y#26", name, []string{"t:#26"}, []string{"x/y#26", "o/r#26"}},
		{"https://github.com/x/y/issues/26", "", []string{"t:#26"}, []string{"https://github.com/x/y/issues/26"}},
		{"https://github.com/x/y/issues/26", name, []string{"t:#26"}, []string{"o/r#26", "https://github.com/o/r/issues/26"}},
		// a pull request's URL is pr:, and only this repository's
		{"https://github.com/o/r/pull/26", name, []string{"pr:#26", "o/r#26"}, []string{"t:#26"}},
		// every reference of the line
		{"t:#12, t:#13     Lead session: t:#99", name, []string{"t:#12", "t:#13", "o/r#13"}, []string{"t:#99"}},
		{"[t:#26](https://github.com/o/r/issues/27)", name, []string{"t:#26", "t:#27"}, nil},
		{"o/r#12 and pr:#13", name, []string{"t:#12", "pr:#13"}, []string{"t:#13"}},
		{"_t:#26_", name, []string{"t:#26"}, nil},
		{"**t:#26**     Lead session: l", name, []string{"t:#26", "o/r#26"}, nil},
		{"`t:#26`, **_o/r#27_**", name, []string{"t:#26", "t:#27"}, nil},
		{"[**t:#26**](https://github.com/o/r/issues/26), `pr:#27`", name, []string{"t:#26", "pr:#27"}, nil},
		// the list of references ends at prose or a parenthesis: what the header only mentions was not shipped
		{"t:#26 (follow-up of t:#12)", name, []string{"t:#26"}, []string{"t:#12"}},
		{"o/r#26 (t:#12 before it)", name, []string{"t:#26"}, []string{"t:#12"}},
		{"t:#26, after t:#12 and o/r#13", name, []string{"t:#26"}, []string{"t:#12", "t:#13", "o/r#13"}},
		{"[t:#26](https://board.example/t/26), [t:#27](https://board.example/t/27)", name, []string{"t:#26", "t:#27"}, nil},
		{"[GitHub o/r#26](https://github.com/o/r/issues/26#c-1) & t:#27", name, []string{"t:#26", "t:#27"}, nil},
	} {
		re := openRef("Ticket: "+c.header+"\n", c.name, 0)
		if re == nil {
			t.Errorf("%q %q: nothing to search", c.header, c.name)
			continue
		}
		for want, lines := range map[bool][]string{true: c.yes, false: c.no} {
			for _, line := range lines {
				if got := re.MatchString(line); got != want {
					t.Errorf("%q %q: %q: %v", c.header, c.name, line, got)
				}
			}
		}
	}
	for _, header := range []string{"none - after t:#26", "#26", "https://board.example/issue/AB-26", "https://github.com/x/y/pull/26"} {
		if re := openRef("Ticket: "+header, name, 0); re != nil {
			t.Errorf("%q: %v", header, re)
		}
	}
}

func TestOpenWords(t *testing.T) {
	for line, want := range map[string]bool{
		"open": true, "PROPOSED": true, "pending,": true, "planned": true, "waiting.": true, "TODO:": true, "unresolved": true,
		"Not  Started": true, "reopened": false, "opened": false, "started": false, "todos": false,
	} {
		if got := openWordRe.MatchString(line); got != want {
			t.Errorf("%q: %v", line, got)
		}
	}
}

func TestOpenRecordsOutput(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	main, _ := testkit.Repo(t)
	brief := []byte("Ticket: o/r#26\n\n## Context\nTicket: t:#99\n")
	run := func() (string, string) {
		var out, errb strings.Builder
		openRecords(main, brief, 0, &out, &errb)
		return out.String(), errb.String()
	}
	if out, errb := run(); out != "" || errb != "" { // no memory directory, no .horde, no origin
		t.Errorf("%q %q", out, errb)
	}
	testkit.Git(t, main, "remote", "add", "origin", "git@github.com:o/r.git")
	memory := filepath.Join(config, "projects", repo.ProjectDirName(main), "memory")
	for _, dir := range []string{filepath.Join(memory, "sub.md"), filepath.Join(main, ".horde", "tasks")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// only *.md directly in the two directories; profile.md is skipped in .horde alone
	for _, p := range []string{filepath.Join(memory, "a.txt"), filepath.Join(memory, "sub.md", "deep.md"),
		filepath.Join(main, ".horde", "profile.md"), filepath.Join(main, ".horde", "tasks", "brief.md")} {
		testkit.Write(t, p, "t:#26 open\n")
	}
	if out, errb := run(); out != "" || errb != "" {
		t.Errorf("%q %q", out, errb)
	}
	long := "\t o/r#26   is\topen " + strings.Repeat("ю", 200) + "\r\n"
	note := filepath.Join(memory, "profile.md")
	testkit.Write(t, note, long+strings.Repeat("t:#26 open\n", 22)+"t:#99 open\n")
	out, errb := run()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	first := "  " + note + ":1: " + repo.FirstRunes("o/r#26 is open "+strings.Repeat("ю", 200), 160)
	if errb != "" || len(lines) != 22 || lines[0] != "done: still called open in:" || lines[1] != first ||
		lines[20] != "  "+note+":"+strconv.Itoa(20)+": t:#26 open" || lines[21] != "  ... and 3 more" {
		t.Errorf("%q\n%s", errb, out)
	}
	// an unreadable directory is one warning, and the other one is still read
	testkit.Write(t, filepath.Join(main, ".horde", "n.md"), "t:#26 todo\n")
	if err := os.RemoveAll(memory); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, memory, "not a directory\n")
	if out, errb = run(); strings.Count(errb, "\n") != 1 || !strings.Contains(errb, "warning") || !strings.Contains(out, "n.md:1: t:#26 todo") {
		t.Errorf("%q\n%s", errb, out)
	}
}

// Markdown's underscores hide no match, and a state word inside a link or the repository's name is not a state.
func TestOpenRecordsLineText(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	main, _ := testkit.Repo(t)
	testkit.Git(t, main, "remote", "add", "origin", "git@github.com:acme/open.git")
	note := filepath.Join(main, ".horde", "n.md")
	if err := os.MkdirAll(filepath.Dir(note), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, note, strings.Join([]string{
		"t:#26 is _open_",
		"_t:#26_ is open",
		"__t:#26__: __TODO__",
		"acme/open#26 is done",
		"t:#26 done, https://github.com/acme/open/issues/26",
		"t:#26 done in acme/open, see other/waiting#3",
		"t:#26 done in open_records.go",
		"acme/open#26 is pending",
		"|https://github.com/acme/open/issues/26|open|",
		"t:#26,https://example.com/x,todo",
	}, "\n")+"\n")
	var out, errb strings.Builder
	openRecords(main, []byte("Ticket: t:#26"), 0, &out, &errb)
	want := "done: still called open in:\n"
	for _, l := range []string{":1: t:#26 is _open_", ":2: _t:#26_ is open", ":3: __t:#26__: __TODO__", ":8: acme/open#26 is pending", ":9: |https://github.com/acme/open/issues/26|open|", ":10: t:#26,https://example.com/x,todo"} {
		want += "  " + note + l + "\n"
	}
	if out.String() != want || errb.Len() != 0 {
		t.Errorf("%q\n%s", errb.String(), out.String())
	}
}

func TestOpenRecordsOrigin(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	main, _ := testkit.Repo(t)
	note := filepath.Join(main, ".horde", "n.md")
	if err := os.MkdirAll(filepath.Dir(note), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, note, "acme/tool#26 open\nt:#26 todo\n")
	run := func() (string, string) {
		var out, errb strings.Builder
		openRecords(main, []byte("Ticket: t:#26"), 0, &out, &errb)
		return out.String(), errb.String()
	}
	// an insteadOf shorthand names the repository only after git rewrites it
	testkit.Git(t, main, "remote", "add", "origin", "gh:acme/tool")
	testkit.Git(t, main, "config", "url.git@github.com:.insteadOf", "gh:")
	if out, errb := run(); !strings.Contains(out, "n.md:1: acme/tool#26 open") || errb != "" {
		t.Errorf("%q\n%s", errb, out)
	}
	// a host without a dot that git rewrites nowhere is the host
	testkit.Git(t, main, "remote", "set-url", "origin", "git@myserver:acme/tool.git")
	if out, errb := run(); !strings.Contains(out, "n.md:1: acme/tool#26 open") || errb != "" {
		t.Errorf("%q\n%s", errb, out)
	}
	// an origin that cannot be read is one warning; the bare forms still count
	testkit.Write(t, filepath.Join(main, ".git", "config"), "[broken\n")
	if out, errb := run(); !strings.Contains(out, "n.md:2: t:#26 todo") || strings.Count(errb, "\n") != 1 || !strings.Contains(errb, "origin") {
		t.Errorf("%q\n%s", errb, out)
	}
}

// The repository's name is taken out of a line only as a whole name, not out of the middle of words.
func TestOpenNoiseWholeName(t *testing.T) {
	if got := openNoise("github.com/o/r").ReplaceAllString("todo/review of o/r", "_"); got != "todo/review of _" {
		t.Error(got)
	}
}

// Claude Code hashes a directory name over 200 characters, which horde does not follow: it says so.
func TestOpenRecordsLongCheckoutPath(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	main := filepath.Join(t.TempDir(), strings.Repeat("a", 100), strings.Repeat("b", 100))
	note := filepath.Join(main, ".horde", "n.md")
	if err := os.MkdirAll(filepath.Dir(note), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, note, "t:#26 open\n")
	var out, errb strings.Builder
	openRecords(main, []byte("Ticket: t:#26"), 0, &out, &errb)
	if !strings.Contains(out.String(), "n.md:1: t:#26 open") || strings.Count(errb.String(), "\n") != 1 || !strings.Contains(errb.String(), "200 characters") {
		t.Errorf("%q\n%s", errb.String(), out.String())
	}
}
