package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// put writes path, creating its directory.
func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, path, body)
}

// taskTree makes a main checkout with .horde/HORDE.md and a linked worktree on branch, returning both.
func taskTree(t *testing.T, branch string) (mainDir, tree string) {
	t.Helper()
	mainDir, _ = testkit.Repo(t)
	put(t, filepath.Join(mainDir, ".horde", "HORDE.md"), "contract\n")
	tree = filepath.Join(mainDir, ".worktrees", strings.ReplaceAll(branch, "/", "-"))
	testkit.Git(t, mainDir, "worktree", "add", "-q", "-b", branch, tree)
	return mainDir, tree
}

// sessionStart feeds testdata/session-start-<source>.json with cwd set and returns additionalContext.
func sessionStart(t *testing.T, source, cwd string) string {
	t.Helper()
	ev := strings.ReplaceAll(testkit.Read(t, filepath.Join("testdata", "session-start-"+source+".json")), "{{CWD}}", cwd)
	code, out := hookRun(t, "session-start", ev)
	var parsed sessionStartOutput
	if code != 0 || json.Unmarshal([]byte(out), &parsed) != nil {
		t.Fatalf("(%d, %q)", code, out)
	}
	return parsed.HookSpecificOutput.AdditionalContext
}

func plainContext(mainDir string) string {
	return "This repository uses horde, a delegation contract. Read " + filepath.Join(mainDir, ".horde", "HORDE.md") + " at ticket take-up and before you hand work to another agent or session, and use the `delegate` skill."
}

// A headless run horde starts (repo.ClaudeEnv) gets no pointer and no task block; any other value changes nothing.
func TestSessionStartHeadless(t *testing.T) {
	mainDir, tree := taskTree(t, "feature/task/T1")
	put(t, filepath.Join(mainDir, ".horde", "tasks", "T1", "brief.md"), "# Task T1\n")
	for _, src := range []string{"startup", "compact"} {
		t.Setenv("HORDE_HEADLESS", "0")
		if got := sessionStart(t, src, tree); !strings.HasPrefix(got, plainContext(mainDir)) {
			t.Errorf("%s with HORDE_HEADLESS=0: got %q", src, got)
		}
		t.Setenv("HORDE_HEADLESS", "1")
		ev := strings.ReplaceAll(testkit.Read(t, filepath.Join("testdata", "session-start-"+src+".json")), "{{CWD}}", tree)
		if code, out := hookRun(t, "session-start", ev); code != 0 || out != "" {
			t.Errorf("%s with HORDE_HEADLESS=1: (%d, %q), want (0, \"\")", src, code, out)
		}
	}
}

func TestSessionStartTaskBlock(t *testing.T) {
	mainDir, tree := taskTree(t, "feature/task/T1")
	taskDir := filepath.Join(mainDir, ".horde", "tasks", "T1")
	brief := filepath.Join(taskDir, "brief.md")
	put(t, brief, "# Task T1\n")
	put(t, filepath.Join(taskDir, "fix-round-1.md"), "- [review] old\n")
	put(t, filepath.Join(taskDir, "fix-round-2.md"), "- [review] x\n")
	put(t, filepath.Join(taskDir, "report.json"), `{"status": "done"}`)
	head := strings.TrimSpace(testkit.Git(t, tree, "rev-parse", "HEAD"))[:12]
	round := filepath.Join(taskDir, "fix-round-2.md")
	wantBlock := "\n\nTask T1. Brief: " + brief + ". Branch feature/task/T1 at " + head + ".\n" +
		"Fix round: " + round + ", open.\n" +
		"Report: " + filepath.Join(taskDir, "report.json") + ", status done.\n" +
		"Re-read the brief and the open fix round before going on."

	for _, src := range []string{"compact", "resume"} {
		t.Run(src, func(t *testing.T) {
			if got, want := sessionStart(t, src, tree), plainContext(mainDir)+wantBlock; got != want {
				t.Errorf("got %q\nwant %q", got, want)
			}
		})
	}
	t.Run("startup prints only the plain line", func(t *testing.T) {
		if got := sessionStart(t, "startup", tree); got != plainContext(mainDir) {
			t.Errorf("got %q", got)
		}
	})
	t.Run("compact in the main checkout prints only the plain line", func(t *testing.T) {
		if got := sessionStart(t, "compact", mainDir); got != plainContext(mainDir) {
			t.Errorf("got %q", got)
		}
	})
	t.Run("a later passing claim answers the round", func(t *testing.T) {
		sent := time.Now().Add(-time.Hour).UTC()
		put(t, filepath.Join(taskDir, "sends.jsonl"),
			`{"at":"`+sent.Format(time.RFC3339)+`","kind":"fix-round","file":"`+round+`"}`+"\n"+
				`{"at":"`+sent.Add(-time.Hour).Format(time.RFC3339)+`","kind":"message","file":"fix-round-2.md"}`+"\n"+
				`{"at":"`+sent.Add(time.Hour).Format(time.RFC3339)+`","kind":"compact","file":"`+round+`","result":"compacted"}`+"\n") // no send: the claim still answers
		put(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "head": "abcdef0123456789", "checked_at": "`+sent.Add(time.Minute).Format(time.RFC3339Nano)+`"}`)
		defer os.Remove(filepath.Join(taskDir, "stop-check.json"))
		got := sessionStart(t, "compact", tree)
		if !strings.Contains(got, "Fix round: "+round+", answered by the claim at abcdef012345.") {
			t.Errorf("got %q", got)
		}
		// A claim before the newest send leaves it open.
		put(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "head": "abcdef0123456789", "checked_at": "`+sent.Add(-time.Minute).Format(time.RFC3339Nano)+`"}`)
		if got := sessionStart(t, "compact", tree); !strings.Contains(got, round+", open.") {
			t.Errorf("got %q", got)
		}
	})
	t.Run("refused sends, same-second claims and a headless claim", func(t *testing.T) {
		sent := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
		claim := func(at time.Time, head string) {
			put(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "head": "`+head+`", "checked_at": "`+at.Format(time.RFC3339Nano)+`"}`)
		}
		put(t, filepath.Join(taskDir, "sends.jsonl"),
			`{"at":"`+sent.Format(time.RFC3339)+`","kind":"fix-round","file":"`+round+`","result":"written"}`+"\n"+
				`{"at":"`+sent.Add(2*time.Hour).Format(time.RFC3339)+`","kind":"message","file":"`+round+`","result":"refused: moved head"}`+"\n"+
				`{"at":"`+sent.Add(2*time.Hour).Format(time.RFC3339)+`","kind":"message","file":"`+round+`","result":"failed: x"}`+"\n")
		claim(sent.Add(time.Minute), "abcdef0123456789")
		if got := sessionStart(t, "compact", tree); !strings.Contains(got, round+", answered by the claim at abcdef012345.") {
			t.Errorf("refused re-send after the claim: got %q", got)
		}
		claim(sent.Add(500*time.Millisecond), "abcdef0123456789")
		if got := sessionStart(t, "compact", tree); !strings.Contains(got, round+", open.") {
			t.Errorf("claim in the send's second: got %q", got)
		}
		claim(sent.Add(time.Minute), "")
		if got := sessionStart(t, "compact", tree); !strings.Contains(got, round+", answered by a later claim.") {
			t.Errorf("headless claim: got %q", got)
		}
		os.Remove(filepath.Join(taskDir, "stop-check.json"))
		os.Remove(filepath.Join(taskDir, "sends.jsonl"))
	})
	t.Run("an unproven round needs a commit to read as answered", func(t *testing.T) { // as horde gate reads it
		sent := time.Now().Add(-time.Hour).UTC()
		for _, c := range []struct{ result, head, want string }{
			{"submitted: not seen", "abcdef0123456789", ", open."},
			{"submitted: not seen", "", ", open."},
			{"submitted: not seen", "fedcba9876543210", ", answered by the claim at abcdef012345."},
			{"landed", "abcdef0123456789", ", answered by the claim at abcdef012345."},
		} {
			put(t, filepath.Join(taskDir, "sends.jsonl"), `{"at":"`+sent.Format(time.RFC3339)+`","kind":"message","file":"`+round+`","head":"`+c.head+`","result":"`+c.result+`"}`+"\n")
			put(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "head": "abcdef0123456789", "checked_at": "`+sent.Add(time.Minute).Format(time.RFC3339Nano)+`"}`)
			if got := sessionStart(t, "compact", tree); !strings.Contains(got, round+c.want) {
				t.Errorf("%+v: got %q", c, got)
			}
		}
		os.Remove(filepath.Join(taskDir, "stop-check.json"))
		os.Remove(filepath.Join(taskDir, "sends.jsonl"))
	})
	t.Run("an unreadable stop check or sends.jsonl drops only the round line", func(t *testing.T) {
		sc, sends := filepath.Join(taskDir, "stop-check.json"), filepath.Join(taskDir, "sends.jsonl")
		check := func(name string) {
			t.Helper()
			got := sessionStart(t, "compact", tree)
			if strings.Contains(got, "Fix round:") || !strings.Contains(got, "Report: ") || !strings.Contains(got, "Task T1. Brief:") {
				t.Errorf("%s: got %q", name, got)
			}
		}
		put(t, sc, "{bad")
		check("stop-check not JSON")
		put(t, sc, `{"ok": true, "head": "abc", "checked_at": "yesterday"}`)
		check("checked_at unparseable")
		os.Remove(sc)
		put(t, sends, "{bad\n")
		check("sends row not JSON")
		put(t, sends, `{"at":"soon","kind":"message","file":"fix-round-2.md"}`+"\n")
		check("matching row without a valid time")
		os.Remove(sends)
		if err := os.Mkdir(sc, 0o755); err != nil {
			t.Fatal(err)
		}
		check("stop-check unreadable (a directory)")
		os.Remove(sc)
	})
	t.Run("report without a status and unreadable report", func(t *testing.T) {
		rp := filepath.Join(taskDir, "report.json")
		put(t, rp, `{"status": ""}`)
		if got := sessionStart(t, "compact", tree); !strings.Contains(got, "Report: "+rp+", status not set yet.") {
			t.Errorf("empty status: got %q", got)
		}
		put(t, rp, `{bad`)
		if got := sessionStart(t, "compact", tree); strings.Contains(got, "Report:") || !strings.Contains(got, "Re-read the brief") {
			t.Errorf("unreadable report: got %q", got)
		}
		put(t, rp, `{"status": "done"}`)
	})
	t.Run("a claim without a sends row is dated against the round file", func(t *testing.T) {
		os.Remove(filepath.Join(taskDir, "sends.jsonl"))
		put(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": false, "head": "abc", "checked_at": "`+time.Now().Add(time.Hour).Format(time.RFC3339Nano)+`"}`)
		if got := sessionStart(t, "compact", tree); !strings.Contains(got, round+", open.") {
			t.Errorf("failed claim: got %q", got)
		}
		put(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "head": "abc", "checked_at": "`+time.Now().Add(time.Hour).Format(time.RFC3339Nano)+`"}`)
		if got := sessionStart(t, "compact", tree); !strings.Contains(got, round+", answered by the claim at abc.") {
			t.Errorf("passing claim: got %q", got)
		}
		os.Remove(filepath.Join(taskDir, "stop-check.json"))
	})
	t.Run("no report and no rounds", func(t *testing.T) {
		for _, f := range []string{"report.json", "fix-round-1.md", "fix-round-2.md"} {
			os.Remove(filepath.Join(taskDir, f))
		}
		want := plainContext(mainDir) + "\n\nTask T1. Brief: " + brief + ". Branch feature/task/T1 at " + head + ".\nReport: no report yet.\nRe-read the brief and the open fix round before going on."
		if got := sessionStart(t, "compact", tree); got != want {
			t.Errorf("got %q\nwant %q", got, want)
		}
	})
	t.Run("missing brief prints only the plain line", func(t *testing.T) {
		os.Remove(brief)
		if got := sessionStart(t, "compact", tree); got != plainContext(mainDir) {
			t.Errorf("got %q", got)
		}
	})
}

func TestSessionStartTaskBlockBranchForms(t *testing.T) {
	for _, c := range []struct {
		branch string
		block  bool
	}{{"task/T1", true}, {"feature/x", false}, {"feature/task/T2", false}} {
		t.Run(c.branch, func(t *testing.T) {
			mainDir, tree := taskTree(t, c.branch)
			put(t, filepath.Join(mainDir, ".horde", "tasks", "T1", "brief.md"), "# T1\n")
			got := sessionStart(t, "compact", tree)
			if has := strings.Contains(got, "Task T1. Brief:"); has != c.block {
				t.Errorf("block=%v, got %q", has, got)
			}
		})
	}
}
