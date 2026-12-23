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
	for header, want := range map[string]bool{
		"Ticket: o/r#26": true, "Ticket: GitHub O/R#26     Lead session: l": true, "Ticket: https://github.com/o/r/issues/26": true,
		"Ticket: x/y#26": false, "Ticket: none - after t:#26": false, "Ticket: #26": false, "Ticket: https://board.example/issue/AB-26": false,
	} {
		if got := openRef(header, name, 0) != nil; got != want {
			t.Errorf("%q: %v", header, got)
		}
	}
	// without a known repository only the t: and pr: forms count
	if re := openRef("Ticket: t:#26", "", 0); re.MatchString("o/r#26") || !re.MatchString("t:#26") {
		t.Error(re)
	}
	if openRef("Ticket: o/r#26", "", 0) != nil {
		t.Error("a repository form without a repository")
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
