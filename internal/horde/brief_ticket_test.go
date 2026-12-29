package horde

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

const ticketRefused = "brief Ticket is none but .horde/profile.md names a board (x): give the ticket, or write Ticket: none - <why>"

func TestTicketless(t *testing.T) {
	for v, want := range map[string]bool{
		"":                          true,
		"none":                      true,
		"NONE":                      true,
		"<board link or none>":      true,
		ticketPlaceholders[1]:       true,
		ticketPlaceholders[2]:       true,
		"t:#12":                     false,
		"pr:#3":                     false,
		"o/r#4":                     false,
		"none - spike":              false,
		"none (spike)":              false,
		"none -":                    true,
		"none ()":                   true,
		"none - <why>":              true,
		"none (<why>)":              true,
		"none:":                     true,
		"none: x":                   true,
		"none x":                    true,
		"None - spike":              false,
		"none ( )":                  true,
		"nonesuch-1":                true,
		"PROJ-12":                   false,
		"https://example.invalid/1": false,
	} {
		brief := "# Task T1: x\nTicket: " + v + "     Lead session: lead     Base: main @ abc\n"
		if got := ticketless([]byte(brief)); got != want {
			t.Errorf("Ticket %q: ticketless %v, want %v", v, got, want)
		}
	}
	if !ticketless([]byte("# Task T1: x\nBase: main @ abc\n")) {
		t.Error("a brief without a Ticket line is ticketless")
	}
	if !ticketless([]byte("# Task T1: x\nBase: main @ abc\n\n## Context\nTicket: https://example.invalid/1\n")) {
		t.Error("a Ticket line below the header is not the header's")
	}
}

// setBoard writes the main checkout's profile Board line; "" removes the key.
func setBoard(t *testing.T, main, board string) {
	t.Helper()
	p := filepath.Join(main, ".horde", "profile.md")
	old, _ := os.ReadFile(p)
	var keep []string
	for _, l := range strings.Split(string(old), "\n") {
		if !strings.HasPrefix(l, "Board:") {
			keep = append(keep, l)
		}
	}
	text := strings.Join(keep, "\n")
	if board != "" {
		text += "\nBoard: " + board + "\n"
	}
	testkit.Write(t, p, text)
}

func TestLaunchBoardTicket(t *testing.T) {
	for name, c := range map[string]struct {
		board, ticket string
		refused       bool
	}{
		"board, none":         {"x", "none", true},
		"board, placeholder":  {"x", "<board link or none>", true},
		"board, reason dash":  {"x", "none - spike", false},
		"board, reason paren": {"x", "none (spike)", false},
		"board, link":         {"x", "https://example.invalid/1", false},
		"no board key":        {"", "none", false},
		"board none":          {"none", "none", false},
		"board TODO":          {"TODO (default: none)", "none", false},
	} {
		t.Run(name, func(t *testing.T) {
			f, main, task := launchRepo(t, "Base: ", "Ticket: "+c.ticket+"     Lead session: lead     Base: ")
			setBoard(t, main, c.board)
			var out, errb bytes.Buffer
			code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
			if c.refused {
				if code != 1 || !strings.Contains(errb.String(), "launch: refused "+ticketRefused) {
					t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
				}
				if ch := f.changes(); len(ch) != 0 {
					t.Errorf("agent-deck launched: %q", ch)
				}
				for _, p := range []string{filepath.Join(task, "launch.txt"), filepath.Join(main, ".worktrees")} {
					if _, err := os.Stat(p); err == nil {
						t.Errorf("refusal created %s", p)
					}
				}
				if b := testkit.Git(t, main, "branch", "--list", "feature/task/T1"); b != "" {
					t.Errorf("refusal created branch %q", b)
				}
				return
			}
			if code != 0 || len(f.changes()) == 0 {
				t.Errorf("exit %d, launched %q: %s%s", code, f.changes(), out.String(), errb.String())
			}
		})
	}
}

// A bare #N says neither which board nor whether it is a pull request: refused with or without a Board.
func TestLaunchBareTicket(t *testing.T) {
	for name, c := range map[string]struct {
		board, ticket string
		refused       bool
	}{
		"bare, no board":      {"", "#12", true},
		"bare, board":         {"x", "#12", true},
		"bare with text":      {"", "#12 fix the gate", true},
		"board item":          {"", "t:#12", false},
		"pull request":        {"x", "pr:#12", false},
		"other repository":    {"", "o/r#12", false},
		"hash word, no board": {"", "#x", false},
		"bare, comma":         {"", "#12, gate", true},
		"bare, dot":           {"", "#12.", true},
		"bare, parens":        {"", "(#12)", true},
		"bare, dash":          {"", "#12-x", true},
	} {
		t.Run(name, func(t *testing.T) {
			f, main, task := launchRepo(t, "Base: ", "Ticket: "+c.ticket+"     Lead session: lead     Base: ")
			setBoard(t, main, c.board)
			var out, errb bytes.Buffer
			code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
			if !c.refused {
				if code != 0 || len(f.changes()) == 0 {
					t.Errorf("exit %d, launched %q: %s%s", code, f.changes(), out.String(), errb.String())
				}
				return
			}
			if code != 1 || !strings.Contains(errb.String(), "launch: refused "+bareRefused) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
			if _, err := os.Stat(filepath.Join(task, "launch.txt")); err == nil {
				t.Error("refusal wrote launch.txt")
			}
			if b := testkit.Git(t, main, "branch", "--list", "feature/task/T1"); b != "" {
				t.Errorf("refusal created branch %q", b)
			}
		})
	}
}

const bareRefused = "brief Ticket is a bare #12: write t:#12 (the project's board), pr:#12 or owner/repo#12, or a link"

func TestLaunchRefusesAnUnreadableProfile(t *testing.T) {
	f, main, task := launchRepo(t)
	p := filepath.Join(main, ".horde", "profile.md")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o755); err != nil { // reading a directory fails, whoever runs the test
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "launch: refused cannot read .horde/profile.md") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if ch := f.changes(); len(ch) != 0 {
		t.Errorf("agent-deck launched: %q", ch)
	}
}

func TestAdoptBoardTicket(t *testing.T) {
	brief := strings.Replace(adoptBrief, "\n\n", "\nTicket: TICKET     Lead session: lead     Base: main @ abc\n\n", 1)
	for name, c := range map[string]struct {
		board, ticket, want string
	}{
		"board, none":   {"x", "none", "adopt: refused " + ticketRefused},
		"board, reason": {"x", "none - spike", ""},
		"board, link":   {"x", "https://example.invalid/1", ""},
		"board none":    {"none", "none", ""},
		"no board key":  {"", "none", ""},
		"unreadable":    {"DIR", "none", "adopt: refused cannot read .horde/profile.md"},
		"bare":          {"", "#12", "adopt: refused " + bareRefused},
		"board item":    {"x", "t:#12", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAdoptRig(t)
			testkit.Write(t, filepath.Join(r.task, "brief.md"), strings.Replace(brief, "TICKET", c.ticket, 1))
			main := filepath.Dir(filepath.Dir(filepath.Dir(r.task)))
			if c.board == "DIR" {
				if err := os.MkdirAll(filepath.Join(main, ".horde", "profile.md"), 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				setBoard(t, main, c.board)
			}
			code, out := horde(t, "adopt", r.task, "worker")
			if c.want != "" {
				if code != 1 || !strings.Contains(out, c.want) {
					t.Errorf("exit %d: %s", code, out)
				}
				r.untouched()
				return
			}
			if code != 0 {
				t.Errorf("exit %d: %s", code, out)
			}
		})
	}
}

// setGitHubOrigin points origin at a fake GitHub URL backed by a local bare repo so git fetch never touches the network.
func setGitHubOrigin(t *testing.T, main, url string) {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, main, "init", "--bare", "-q", bare)
	testkit.Git(t, main, "remote", "add", "origin", url)
	testkit.Git(t, main, "config", "url."+bare+".insteadOf", url)
}

func addOtherTask(t *testing.T, main, id, ticket, lead string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(main, ".horde", "tasks", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	leadPart := ""
	if lead != "" {
		leadPart = "     Lead session: " + lead
	}
	testkit.Write(t, filepath.Join(dir, "brief.md"), "# Task "+id+": other\nTicket: "+ticket+leadPart+"     Base: main @ abc\n\n## Run config\nMode: session\n\n## Objective\nTicket: t:#99\n")
	for name, body := range files {
		testkit.Write(t, filepath.Join(dir, name), body)
	}
	return dir
}

func TestLaunchDuplicateTicket(t *testing.T) {
	const ghURL = "git@github.com:acme/widget.git"
	for name, c := range map[string]struct {
		origin      string
		myTicket    string
		otherTicket string
		otherLead   string
		otherFiles  map[string]string
		refused     bool
		wantKey     string
		wantLead    string
	}{
		"t:#12 vs github link": {
			origin: ghURL, myTicket: "t:#12",
			otherTicket: "https://github.com/acme/widget/issues/12", otherLead: "other-lead",
			refused: true, wantKey: "acme/widget#12", wantLead: "other-lead",
		},
		"t:#12 vs github link with slash query fragment": {
			origin: ghURL, myTicket: "t:#12",
			otherTicket: "https://github.com/ACME/Widget/issues/12/?ref=x#issuecomment-5", otherLead: "lead-b",
			refused: true, wantKey: "acme/widget#12", wantLead: "lead-b",
		},
		"t:#12 vs owner/repo#12": {
			origin: ghURL, myTicket: "t:#12",
			otherTicket: "Acme/Widget#12", otherLead: "lead-b",
			refused: true, wantKey: "acme/widget#12", wantLead: "lead-b",
		},
		"t:#12 with trailing words": {
			origin: ghURL, myTicket: "t:#12 fix the gate",
			otherTicket: "https://github.com/acme/widget/issues/12 some words", otherLead: "lead-b",
			refused: true, wantKey: "acme/widget#12", wantLead: "lead-b",
		},
		"multiple tickets compares first only hit": {
			origin: ghURL, myTicket: "t:#12, t:#13",
			otherTicket: "t:#12", otherLead: "lead-b",
			refused: true, wantKey: "acme/widget#12", wantLead: "lead-b",
		},
		"multiple tickets compares first only miss": {
			origin: ghURL, myTicket: "t:#12, t:#13",
			otherTicket: "t:#13", otherLead: "lead-b",
			refused: false,
		},
		"non-github origin keeps t:#12": {
			origin: "https://gitlab.example/acme/widget.git", myTicket: "t:#12",
			otherTicket: "https://github.com/acme/widget/issues/12", otherLead: "lead-b",
			refused: false,
		},
		"non-github origin matches t:#12": {
			origin: "https://gitlab.example/acme/widget.git", myTicket: "t:#12",
			otherTicket: "T:#12 extra", otherLead: "lead-b",
			refused: true, wantKey: "t:#12", wantLead: "lead-b",
		},
		"no origin matches t:#12": {
			myTicket: "t:#12", otherTicket: "t:#12", otherLead: "lead-b",
			refused: true, wantKey: "t:#12", wantLead: "lead-b",
		},
		"ok ship.json passes": {
			origin: ghURL, myTicket: "t:#12",
			otherTicket: "https://github.com/acme/widget/issues/12", otherLead: "lead-b",
			otherFiles: map[string]string{"ship.json": `{"ok": true, "pr": 5}`},
			refused:    false,
		},
		"closed.json passes": {
			origin: ghURL, myTicket: "t:#12",
			otherTicket: "https://github.com/acme/widget/issues/12", otherLead: "lead-b",
			otherFiles: map[string]string{"closed.json": `{"reason": "dup"}`},
			refused:    false,
		},
		"failed ship.json refuses": {
			origin: ghURL, myTicket: "t:#12",
			otherTicket: "https://github.com/acme/widget/issues/12", otherLead: "lead-b",
			otherFiles: map[string]string{"ship.json": `{"ok": false, "last_line": "boom"}`},
			refused:    true, wantKey: "acme/widget#12", wantLead: "lead-b",
		},
		"report.json unshipped refuses": {
			origin: ghURL, myTicket: "t:#12",
			otherTicket: "https://github.com/acme/widget/issues/12", otherLead: "lead-b",
			otherFiles: map[string]string{"report.json": `{"status": "done"}`},
			refused:    true, wantKey: "acme/widget#12", wantLead: "lead-b",
		},
		"pr:#12 does not collide with t:#12": {
			origin: ghURL, myTicket: "t:#12",
			otherTicket: "pr:#12", otherLead: "lead-b",
			refused: false,
		},
		"two pr:#12 refuse": {
			origin: ghURL, myTicket: "pr:#12",
			otherTicket: "PR:#12", otherLead: "lead-b",
			refused: true, wantKey: "pr:#12", wantLead: "lead-b",
		},
		"two none - why pass": {
			origin: ghURL, myTicket: "none - spike a",
			otherTicket: "none - spike a", otherLead: "lead-b",
			refused: false,
		},
		"two none pass": {
			myTicket: "none", otherTicket: "none", otherLead: "lead-b",
			refused: false,
		},
		"two placeholders pass": {
			myTicket: "<board link or none>", otherTicket: "<board link or none>", otherLead: "lead-b",
			refused: false,
		},
		"two empty pass": {
			myTicket: "", otherTicket: "", otherLead: "lead-b",
			refused: false,
		},
		"other repo same number passes": {
			origin: ghURL, myTicket: "t:#12",
			otherTicket: "other/repo#12", otherLead: "lead-b",
			refused: false,
		},
		"free text ignores case and collapses spaces": {
			myTicket: "PROJ-12   bug", otherTicket: "proj-12 bug", otherLead: "lead-b",
			refused: true, wantKey: "proj-12 bug", wantLead: "lead-b",
		},
		"missing lead session": {
			origin: ghURL, myTicket: "t:#12",
			otherTicket: "acme/widget#12", otherLead: "",
			refused: true, wantKey: "acme/widget#12", wantLead: "unknown",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, main, task := launchRepo(t, "Base: ", "Ticket: "+c.myTicket+"     Lead session: lead     Base: ")
			if c.origin != "" {
				setGitHubOrigin(t, main, c.origin)
			}
			other := addOtherTask(t, main, "OTHER", c.otherTicket, c.otherLead, c.otherFiles)
			var out, errb bytes.Buffer
			code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
			if c.refused {
				want := "launch: refused ticket " + c.wantKey + " is already held by unfinished task OTHER (lead session " + c.wantLead + "): finish it, close it (horde close " + repo.ShellWord(other) + " <reason>), cut a second part from its branch (Base: feature/task/OTHER @ <sha>) or give this brief its own ticket"
				if code != 1 || !strings.Contains(errb.String(), want) {
					t.Errorf("exit %d: got %q, want %q", code, errb.String(), want)
				}
				if ch := f.changes(); len(ch) != 0 {
					t.Errorf("agent-deck launched: %q", ch)
				}
				for _, p := range []string{filepath.Join(task, "launch.txt"), filepath.Join(main, ".worktrees")} {
					if _, err := os.Stat(p); err == nil {
						t.Errorf("refusal created %s", p)
					}
				}
				if b := testkit.Git(t, main, "branch", "--list", "feature/task/T1"); b != "" {
					t.Errorf("refusal created branch %q", b)
				}
				return
			}
			if code != 0 || len(f.changes()) == 0 {
				t.Errorf("exit %d, launched %q: %s%s", code, f.changes(), out.String(), errb.String())
			}
		})
	}
}

func TestLaunchDuplicateTicketEdgeDirs(t *testing.T) {
	t.Run("missing brief.md skipped silently", func(t *testing.T) {
		f, main, task := launchRepo(t, "Base: ", "Ticket: t:#12     Lead session: lead     Base: ")
		setGitHubOrigin(t, main, "git@github.com:acme/widget.git")
		if err := os.MkdirAll(filepath.Join(main, ".horde", "tasks", "EMPTY"), 0o755); err != nil {
			t.Fatal(err)
		}
		var out, errb bytes.Buffer
		if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || len(f.changes()) == 0 {
			t.Fatalf("exit %d, launched %q: %s%s", code, f.changes(), out.String(), errb.String())
		}
		if strings.Contains(errb.String(), "EMPTY") {
			t.Errorf("unexpected warning for missing brief.md: %s", errb.String())
		}
	})

	t.Run("unreadable brief.md warns on stderr and continues", func(t *testing.T) {
		f, main, task := launchRepo(t, "Base: ", "Ticket: t:#12     Lead session: lead     Base: ")
		setGitHubOrigin(t, main, "git@github.com:acme/widget.git")
		bad := filepath.Join(main, ".horde", "tasks", "BAD", "brief.md")
		if err := os.MkdirAll(bad, 0o755); err != nil {
			t.Fatal(err)
		}
		var out, errb bytes.Buffer
		if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || len(f.changes()) == 0 {
			t.Fatalf("exit %d, launched %q: %s%s", code, f.changes(), out.String(), errb.String())
		}
		if !strings.Contains(errb.String(), "warning") || !strings.Contains(errb.String(), "BAD") {
			t.Errorf("expected warning naming BAD on stderr, got %q", errb.String())
		}
	})

	t.Run("self dir via symlink is skipped", func(t *testing.T) {
		f, main, task := launchRepo(t, "Base: ", "Ticket: t:#12     Lead session: lead     Base: ")
		setGitHubOrigin(t, main, "git@github.com:acme/widget.git")
		link := filepath.Join(main, ".horde", "tasks", "ALIAS")
		if err := os.Symlink(task, link); err != nil {
			t.Fatal(err)
		}
		var out, errb bytes.Buffer
		if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || len(f.changes()) == 0 {
			t.Fatalf("exit %d, launched %q: %s%s", code, f.changes(), out.String(), errb.String())
		}
	})

	t.Run("body Ticket line ignored", func(t *testing.T) {
		f, main, task := launchRepo(t, "Base: ", "Ticket: t:#12     Lead session: lead     Base: ")
		setGitHubOrigin(t, main, "git@github.com:acme/widget.git")
		bodyDir := filepath.Join(main, ".horde", "tasks", "BODY")
		if err := os.MkdirAll(bodyDir, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(bodyDir, "brief.md"),
			"# Task BODY: other\nTicket: none - ok     Lead session: lead-b     Base: main @ abc\n\n## Context\nTicket: t:#12\n")
		var out, errb bytes.Buffer
		if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || len(f.changes()) == 0 {
			t.Fatalf("exit %d, launched %q: %s%s", code, f.changes(), out.String(), errb.String())
		}
	})
}

func TestAdoptDuplicateTicket(t *testing.T) {
	brief := strings.Replace(adoptBrief, "\n\n", "\nTicket: TICKET     Lead session: lead     Base: main @ abc\n\n", 1)
	for name, c := range map[string]struct {
		myTicket, otherTicket string
		otherFiles            map[string]string
		refused               bool
		unreadable            bool
	}{
		"t:#12 vs github link": {
			myTicket: "t:#12", otherTicket: "https://github.com/acme/widget/issues/12", refused: true,
		},
		"ok ship.json passes": {
			myTicket: "t:#12", otherTicket: "https://github.com/acme/widget/issues/12",
			otherFiles: map[string]string{"ship.json": `{"ok": true, "pr": 5}`},
		},
		"closed.json passes": {
			myTicket: "t:#12", otherTicket: "https://github.com/acme/widget/issues/12",
			otherFiles: map[string]string{"closed.json": `{"reason": "done"}`},
		},
		"two none - why pass": {
			myTicket: "none - reason", otherTicket: "none - reason",
		},
		"unreadable brief warns and continues": {
			myTicket: "t:#12", unreadable: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAdoptRig(t)
			main := filepath.Dir(filepath.Dir(filepath.Dir(r.task)))
			setGitHubOrigin(t, main, "git@github.com:acme/widget.git")
			testkit.Write(t, filepath.Join(r.task, "brief.md"), strings.Replace(brief, "TICKET", c.myTicket, 1))
			var other string
			if c.unreadable {
				if err := os.MkdirAll(filepath.Join(main, ".horde", "tasks", "BAD", "brief.md"), 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				other = addOtherTask(t, main, "OTHER", c.otherTicket, "other-lead", c.otherFiles)
			}
			var out, errb bytes.Buffer
			code := run([]string{"adopt", r.task, "worker"}, &out, &errb)
			if c.refused {
				want := "adopt: refused ticket acme/widget#12 is already held by unfinished task OTHER (lead session other-lead): finish it, close it (horde close " + repo.ShellWord(other) + " <reason>), cut a second part from its branch (Base: feature/task/OTHER @ <sha>) or give this brief its own ticket"
				if code != 1 || !strings.Contains(out.String(), want) {
					t.Errorf("exit %d: stdout=%q stderr=%q, want %q", code, out.String(), errb.String(), want)
				}
				r.untouched()
				return
			}
			if code != 0 {
				t.Errorf("exit %d: stdout=%q stderr=%q", code, out.String(), errb.String())
			}
			if c.unreadable && (!strings.Contains(errb.String(), "warning") || !strings.Contains(errb.String(), "BAD")) {
				t.Errorf("expected warning naming BAD on stderr, got %q", errb.String())
			}
		})
	}
}

func TestTicketKey(t *testing.T) {
	gh := func() string { return "acme/widget" }
	noGH := func() string { return "" }
	cases := []struct {
		ticket string
		origin func() string
		want   string
	}{
		{"https://github.com/Owner/Repo/issues/12", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12/", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12?foo=bar", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12#issuecomment-1", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12/?foo=bar#c", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12 fix bug", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12, https://github.com/Owner/Repo/issues/13", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12; t:#13", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12)", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12.", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12(note)", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12-followup", gh, "owner/repo#12"},
		{"http://github.com/Owner/Repo/issues/12", gh, "owner/repo#12"},
		{"https://www.github.com/Owner/Repo/issues/12/", gh, "owner/repo#12"},
		{"https://github.com/Owner/Repo/issues/12/comments", gh, "https://github.com/owner/repo/issues/12/comments"},
		{"https://github.com/Owner/Repo/pull/12", gh, "https://github.com/owner/repo/pull/12"},
		{"Owner/Repo#12", gh, "owner/repo#12"},
		{"GitHub Owner/Repo#63", gh, "owner/repo#63"},
		{"GitHub Owner/Repo#63 (+ question from #64)", gh, "owner/repo#63"},
		{"Owner/Repo#12.", gh, "owner/repo#12"},
		{"Owner/Repo#12(note)", gh, "owner/repo#12"},
		{"Owner/Repo#12-x", gh, "owner/repo#12"},
		{"Owner/Repo#12 some words", gh, "owner/repo#12"},
		{"Owner/Repo#12, Owner/Repo#13", gh, "owner/repo#12"},
		{"Owner/Repo#12; other", gh, "owner/repo#12"},
		{"Owner/Repo#12: title", gh, "owner/repo#12"},
		{"t:#12", gh, "acme/widget#12"},
		{"t:#12.", gh, "acme/widget#12"},
		{"t:#12(note)", gh, "acme/widget#12"},
		{"t:#12-followup", gh, "acme/widget#12"},
		{"T:#12 some words", gh, "acme/widget#12"},
		{"t:#12, t:#13", gh, "acme/widget#12"},
		{"t:#12", noGH, "t:#12"},
		{"pr:#12", gh, "pr:#12"},
		{"PR:#12", gh, "pr:#12"},
		{"pr:#12, pr:#13", gh, "pr:#12"},
		{"PROJ-12, PROJ-13", gh, "proj-12"},
		{"PROJ-12; PROJ-13", gh, "proj-12"},
		{"https://linear.app/team/ENG-1, https://linear.app/team/ENG-2", gh, "https://linear.app/team/eng-1"},
		{"owner request, part A", gh, "owner request, part a"},
		{"owner request, part B", gh, "owner request, part b"},
		{"owner request; part A", gh, "owner request; part a"},
		{"PROJ-12   extra", gh, "proj-12 extra"},
		{"", gh, ""},
		{"none", gh, ""},
		{"NONE", gh, ""},
		{"none - spike", gh, ""},
		{"none (why)", gh, ""},
		{"nonesuch-1", gh, ""},
		{ticketPlaceholders[0], gh, ""},
		{ticketPlaceholders[1], gh, ""},
		{ticketPlaceholders[2], gh, ""},
	}
	for _, c := range cases {
		brief := []byte("# Task T1: x\nTicket: " + c.ticket + "     Lead session: lead     Base: main @ abc\n")
		if got := ticketKey(brief, c.origin); got != c.want {
			t.Errorf("ticketKey(%q) = %q, want %q", c.ticket, got, c.want)
		}
	}
	bodyOnly := []byte("# Task T1: x\nBase: main @ abc\n\n## Context\nTicket: t:#12\n")
	if got := ticketKey(bodyOnly, gh); got != "" {
		t.Errorf("body Ticket produced %q, want empty", got)
	}
	noLead := []byte("# Task T1: x\nTicket: PROJ-12     Base: main @ abc\n")
	if got := ticketKey(noLead, gh); got != "proj-12" {
		t.Errorf("free-text ticket without Lead session = %q, want %q", got, "proj-12")
	}
	noLeadList := []byte("# Task T1: x\nTicket: PROJ-12, PROJ-13     Base: main @ abc\n")
	if got := ticketKey(noLeadList, gh); got != "proj-12" {
		t.Errorf("free-text list without Lead session = %q, want %q", got, "proj-12")
	}
	noLeadEmpty := []byte("# Task T1: x\nTicket:     Base: main @ abc\n")
	if got := ticketKey(noLeadEmpty, gh); got != "" {
		t.Errorf("empty ticket without Lead session = %q, want empty", got)
	}
	for ticket, want := range map[string]string{
		"GitHub  https://github.com/o/r/issues/12": "github https://github.com/o/r/issues/12",
		"GitHub  https://github.com/o/r/issues/13": "github https://github.com/o/r/issues/13",
		"Fix  spacing: part A":                     "fix spacing: part a",
		"Fix  spacing: part B":                     "fix spacing: part b",
	} {
		b := []byte("# Task T1: x\nTicket: " + ticket + "     Lead session: lead     Base: main @ abc\n")
		if got := ticketKey(b, gh); got != want {
			t.Errorf("ticketKey(%q) = %q, want %q", ticket, got, want)
		}
	}
}

func TestParseGitHubOrigin(t *testing.T) {
	old := ticketSSHHostname
	defer func() { ticketSSHHostname = old }()
	ticketSSHHostname = func(host string) (string, error) {
		switch host {
		case "github.com-work":
			return "github.com", nil
		case "github-443":
			return "ssh.github.com", nil
		case "ssh-broken":
			return host, errors.New("ssh -G failed")
		}
		return host, nil
	}
	for url, want := range map[string]string{
		"git@github.com:Acme/Widget.git":             "acme/widget",
		"git@github.com:acme/widget":                 "acme/widget",
		"git@github.com-work:Acme/Widget.git":        "acme/widget",
		"git@github-443:Acme/Widget.git":             "acme/widget",
		"https://github.com/Acme/Widget":             "acme/widget",
		"https://github.com/acme/widget.git/":        "acme/widget",
		"https://user@github.com/acme/widget.git":    "acme/widget",
		"ssh://git@github.com:22/Acme/Widget.git":    "acme/widget",
		"git://github.com/acme/widget.git":           "acme/widget",
		"https://GitHub.com/acme/widget.git":         "acme/widget",
		"git@notgithub.com:acme/widget.git":          "",
		"https://github.com.evil.example/acme/w.git": "",
		"https://gitlab.com/acme/widget.git":         "",
		"/tmp/bare/origin.git":                       "",
		"https://github.com/acme":                    "",
	} {
		if got, err := parseGitHubOrigin(url); got != want || err != nil {
			t.Errorf("parseGitHubOrigin(%q) = (%q, %v), want (%q, nil)", url, got, err, want)
		}
	}
	if got, err := parseGitHubOrigin("git@ssh-broken:Acme/Widget.git"); got != "" || err == nil {
		t.Errorf("parseGitHubOrigin broken ssh = (%q, %v), want (\"\", error)", got, err)
	}
}

func TestOriginGitHubSlugInsteadOfShorthand(t *testing.T) {
	main, _ := testkit.Repo(t)
	testkit.Git(t, main, "remote", "add", "origin", "gh:Acme/Widget.git")
	testkit.Git(t, main, "config", "url.git@github.com:.insteadOf", "gh:")
	if got, err := originGitHubSlug(main); got != "acme/widget" || err != nil {
		t.Errorf("originGitHubSlug shorthand = (%q, %v), want (%q, nil)", got, err, "acme/widget")
	}
}

func TestDuplicateTicketWarnsOnOriginResolutionError(t *testing.T) {
	old := ticketSSHHostname
	defer func() { ticketSSHHostname = old }()
	ticketSSHHostname = func(host string) (string, error) {
		return host, errors.New("ssh -G boom")
	}
	main, _ := testkit.Repo(t)
	testkit.Git(t, main, "remote", "add", "origin", "git@ssh-broken:Acme/Widget.git")
	tasksDir := filepath.Join(main, ".horde", "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	addOtherTask(t, main, "OTHER", "https://github.com/acme/widget/issues/12", "lead-b", nil)
	brief := []byte("# Task T1: x\nTicket: t:#12     Lead session: lead     Base: main @ abc\n")
	var errb bytes.Buffer
	_ = duplicateTicketRefusal("launch", main, filepath.Join(tasksDir, "T1"), brief, &errb)
	if !strings.Contains(errb.String(), "launch: warning: cannot resolve origin remote") || !strings.Contains(errb.String(), "ssh -G boom") {
		t.Errorf("expected origin resolution warning on stderr, got %q", errb.String())
	}
	if strings.Count(errb.String(), "cannot resolve origin remote") != 1 {
		t.Errorf("expected exactly one origin warning, got %q", errb.String())
	}
}

func TestDuplicateTicketRefusesUnreadableTasksDir(t *testing.T) {
	main, _ := testkit.Repo(t)
	tasksDir := filepath.Join(main, ".horde", "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Replacing tasksDir with a regular file fails os.ReadDir even as root.
	if err := os.RemoveAll(tasksDir); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, tasksDir, "not a dir")
	brief := []byte("# Task T1: x\nTicket: t:#12     Lead session: lead     Base: main @ abc\n")
	var errb bytes.Buffer
	why := duplicateTicketRefusal("launch", main, filepath.Join(tasksDir, "T1"), brief, &errb)
	if !strings.Contains(why, "cannot read") || !strings.Contains(why, tasksDir) {
		t.Errorf("got %q, want cannot read refusal naming %s", why, tasksDir)
	}
}

func TestDuplicateTicketWarnsOnStatError(t *testing.T) {
	main, _ := testkit.Repo(t)
	tasksDir := filepath.Join(main, ".horde", "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A symlink loop fails os.Stat with ELOOP (not os.ErrNotExist) on all platforms and users.
	loop := filepath.Join(tasksDir, "LOOP")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	brief := []byte("# Task T1: x\nTicket: t:#12     Lead session: lead     Base: main @ abc\n")
	var errb bytes.Buffer
	if why := duplicateTicketRefusal("launch", main, filepath.Join(tasksDir, "T1"), brief, &errb); why != "" {
		t.Fatalf("unexpected refusal: %q", why)
	}
	if !strings.Contains(errb.String(), "warning: cannot stat") || !strings.Contains(errb.String(), "LOOP") {
		t.Errorf("expected stat warning naming LOOP, got %q", errb.String())
	}
}

func TestDuplicateTicketAllowsStackedParts(t *testing.T) {
	writeTask := func(t *testing.T, main, id, ticket, base string) string {
		t.Helper()
		dir := filepath.Join(main, ".horde", "tasks", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(dir, "brief.md"), "# Task "+id+": part\nTicket: "+ticket+"     Lead session: lead-a     Base: "+base+"\n\n## Run config\nMode: session\n")
		return dir
	}

	t.Run("direct stack accepts all branch forms", func(t *testing.T) {
		for _, base := range []string{
			"feature/task/PART1 @ abc1234",
			"origin/feature/task/PART1 @ abc1234",
			"task/PART1 @ abc1234",
			"origin/task/PART1 @ abc1234",
		} {
			t.Run(base, func(t *testing.T) {
				main, _ := testkit.Repo(t)
				writeTask(t, main, "PART1", "t:#12", "main @ abc1234")
				part2 := filepath.Join(main, ".horde", "tasks", "PART2")
				brief := []byte("# Task PART2: part\nTicket: t:#12     Lead session: lead-a     Base: " + base + "\n\n## Run config\nMode: session\n")
				var errb bytes.Buffer
				if why := duplicateTicketRefusal("launch", main, part2, brief, &errb); why != "" {
					t.Fatalf("stacked brief on %q refused: %s", base, why)
				}
			})
		}
	})

	t.Run("chain stack passes", func(t *testing.T) {
		main, _ := testkit.Repo(t)
		writeTask(t, main, "PART1", "t:#12", "main @ abc1234")
		writeTask(t, main, "PART2", "t:#12", "task/PART1 @ def5678")
		part3 := filepath.Join(main, ".horde", "tasks", "PART3")
		brief := []byte("# Task PART3: part\nTicket: t:#12     Lead session: lead-a     Base: feature/task/PART2 @ 0123456\n")
		var errb bytes.Buffer
		if why := duplicateTicketRefusal("launch", main, part3, brief, &errb); why != "" {
			t.Fatalf("chain-stacked PART3 refused: %s", why)
		}
	})

	t.Run("relaunching base task passes when stacked parts exist", func(t *testing.T) {
		main, _ := testkit.Repo(t)
		part1 := writeTask(t, main, "PART1", "t:#12", "main @ abc1234")
		writeTask(t, main, "PART2", "t:#12", "feature/task/PART1 @ def5678")
		writeTask(t, main, "PART3", "t:#12", "task/PART2 @ 0123456")
		brief := []byte("# Task PART1: part\nTicket: t:#12     Lead session: lead-a     Base: main @ abc1234\n")
		var errb bytes.Buffer
		if why := duplicateTicketRefusal("launch", main, part1, brief, &errb); why != "" {
			t.Fatalf("relaunching PART1 with stacked PART2/PART3 refused: %s", why)
		}
	})

	t.Run("cycle terminates and refuses unrelated holder", func(t *testing.T) {
		main, _ := testkit.Repo(t)
		writeTask(t, main, "PART1", "t:#12", "main @ abc1234")
		writeTask(t, main, "PART2", "t:#12", "feature/task/PART3 @ def5678")
		writeTask(t, main, "PART3", "t:#12", "feature/task/PART2 @ 0123456")
		part4 := filepath.Join(main, ".horde", "tasks", "PART4")
		brief := []byte("# Task PART4: part\nTicket: t:#12     Lead session: lead-a     Base: feature/task/PART2 @ 789abcd\n")
		var errb bytes.Buffer
		why := duplicateTicketRefusal("launch", main, part4, brief, &errb)
		if !strings.Contains(why, "unfinished task PART1") || !strings.Contains(why, "Base: feature/task/PART1 @ <sha>") {
			t.Fatalf("got %q, want refusal naming PART1 and Base hint", why)
		}
	})

	t.Run("sibling on same base still refuses with Base hint", func(t *testing.T) {
		main, _ := testkit.Repo(t)
		writeTask(t, main, "PART1", "t:#12", "main @ abc1234")
		writeTask(t, main, "PART2", "t:#12", "feature/task/PART1 @ def5678")
		part3 := filepath.Join(main, ".horde", "tasks", "PART3")
		brief := []byte("# Task PART3: part\nTicket: t:#12     Lead session: lead-a     Base: feature/task/PART1 @ def5678\n")
		var errb bytes.Buffer
		why := duplicateTicketRefusal("launch", main, part3, brief, &errb)
		if !strings.Contains(why, "unfinished task PART2") || !strings.Contains(why, "Base: feature/task/PART2 @ <sha>") {
			t.Fatalf("got %q, want refusal naming PART2 and Base hint", why)
		}
	})

	t.Run("non-matching branch and body Base still refuse", func(t *testing.T) {
		for name, briefText := range map[string]string{
			"other prefix": "# Task PART2: p\nTicket: t:#12     Lead session: lead-a     Base: other/feature/task/PART1 @ abc1234\n",
			"suffix id":    "# Task PART2: p\nTicket: t:#12     Lead session: lead-a     Base: feature/task/PART1-x @ abc1234\n",
			"body Base":    "# Task PART2: p\nTicket: t:#12     Lead session: lead-a     Base: main @ abc1234\n\n## Context\nBase: feature/task/PART1 @ abc1234\n",
		} {
			t.Run(name, func(t *testing.T) {
				main, _ := testkit.Repo(t)
				writeTask(t, main, "PART1", "t:#12", "main @ abc1234")
				part2 := filepath.Join(main, ".horde", "tasks", "PART2")
				var errb bytes.Buffer
				why := duplicateTicketRefusal("launch", main, part2, []byte(briefText), &errb)
				if !strings.Contains(why, "unfinished task PART1") || !strings.Contains(why, "Base: feature/task/PART1 @ <sha>") {
					t.Fatalf("got %q, want refusal naming PART1 and Base hint", why)
				}
			})
		}
	})
}
