package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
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
