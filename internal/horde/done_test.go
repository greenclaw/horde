package horde

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
	"github.com/greenclaw/horde/internal/testkit"
)

const doneBrief = `# Task T1: x
Ticket: none     Lead session: l     Base: @BASE@ @ @SHA@

## Run config
Mode: @MODE@

## Stage owners
Spec-vs-code check: executor
Implement:          executor
Checks:             executor (every "Done when" line)
Package review:     none

## Done when
- §go test ./...§ passes
- Behaviour: the thing works
- Smoke: none

## Decisions
- Base: not-the-header-value
`

// doneRig is a session-mode task T1 whose executor worked in its own worktree on feature/task/T1, one commit ahead of
// main, with fake agent-deck and gh and a logging git first on PATH.
type doneRig struct {
	t                                    *testing.T
	main, tree, task, fake, head, branch string
	start                                string // main when the task was cut: the brief's Base commit
	dirtyClaim                           bool   // shipLocal's stop check saw uncommitted files
}

func newDoneRig(t *testing.T) *doneRig {
	t.Helper()
	mainDir, _ := testkit.Repo(t)
	r := &doneRig{t: t, main: mainDir, tree: filepath.Join(mainDir, ".worktrees", "t1"),
		task: filepath.Join(mainDir, ".horde", "tasks", "T1"), fake: t.TempDir(), branch: "feature/task/T1"}
	testkit.Write(t, filepath.Join(mainDir, ".git", "info", "exclude"), ".horde/\n.worktrees/\n")
	r.start = testkit.Git(t, mainDir, "rev-parse", "HEAD")
	testkit.Git(t, mainDir, "worktree", "add", "-q", r.tree, "-b", r.branch)
	testkit.Write(t, filepath.Join(r.tree, "b.txt"), "b\n")
	testkit.Git(t, r.tree, "add", "-A")
	testkit.Git(t, r.tree, "commit", "-q", "-m", "work")
	r.head = testkit.Git(t, r.tree, "rev-parse", "HEAD")
	if err := os.MkdirAll(r.task, 0o755); err != nil {
		t.Fatal(err)
	}
	r.brief("main", "session")
	r.stopCheck("claude-1", r.tree)
	r.sessions(r.session("ad-1", "T1", r.tree, "claude-1", "default"))

	if testkit.RealGit == "" {
		t.Fatal("no git on PATH")
	}
	bin := t.TempDir()
	for name, script := range map[string]string{
		"git": `echo "git $*" >> "$FAKE/log"
if [ -n "$FAKE_FETCH_ONCE" ] && [ "$*" = "fetch origin +refs/heads/main:refs/remotes/origin/main" ]; then
  [ ! -e "$FAKE/fetched" ] || { echo "fetch broke" >&2; exit 128; }
  : > "$FAKE/fetched"
fi
[ -z "$FAKE_LS_REMOTE_FAIL" ] || [ "$1" != ls-remote ] || { echo "ls-remote broke" >&2; exit 128; }
exec "$REAL_GIT" "$@"
`,
		"gh": ghHintSh + `echo "gh $*" >> "$FAKE/log"
case "$1 $2" in
"pr list") [ -z "$FAKE_GH_FAIL" ] || { echo "$FAKE_GH_FAIL" >&2; exit 1; }
  cat "$FAKE/prs.json" 2>/dev/null || echo "[]" ;;
*) [ -z "$FAKE_GH_NOJSON" ] || exit 0
  echo "{\"state\":\"$FAKE_STATE\"}" ;;
esac
`,
		"agent-deck": `echo "agent-deck $*" >> "$FAKE/log"
[ "$1" != -p ] || shift 2
case "$1 $2" in
` + testkit.DeckProfileCase + `"list --json") [ "$3" = -all ] || [ ! -e "$FAKE/rows.json" ] || { cat "$FAKE/rows.json"; exit 0; }; [ "$3" = -all ] && [ -z "$FAKE_LIST_FAIL" ] || { echo "$FAKE_LIST_FAIL" >&2; exit 1; }; ` + testkit.CatWithSelf(`"$FAKE/sessions.json"`) + ` ;;
"session stop") [ -z "$FAKE_DIRTY_ON_STOP" ] || echo late > "$FAKE_TREE/late.txt"
  [ -z "$FAKE_STOP_FAIL" ] || { echo "Error: session 'T1' is not running" >&2; exit 1; } ;;
"remove "*) [ -z "$FAKE_REMOVE_FAIL" ] || { echo "remove refused" >&2; exit 1; }
  [ -n "$FAKE_KEEP_TREE" ] || "$REAL_GIT" -C "$FAKE_MAIN" worktree remove "$FAKE_TREE" ;;
esac
`,
		"tmux": `echo "tmux $*" >> "$FAKE/log"
[ -z "$FAKE_TMUX_REQUIRE_UNSET" ] || [ -z "$TMUX" ] || { echo "inherited TMUX" >&2; exit 1; }
[ -z "$FAKE_TMUX_FAIL" ] || { echo "$FAKE_TMUX_FAIL" >&2; exit 1; }
if [ "$LC_ALL" = C ] && [ "$1" != -u ] && [ -n "$FAKE_TMUX_C_PANES" ]; then
  FAKE_TMUX_PANES="$FAKE_TMUX_C_PANES"
fi
[ -z "$FAKE_TMUX_PANES" ] || printf '%s\n' "$FAKE_TMUX_PANES"
`,
	} {
		path := filepath.Join(bin, name)
		testkit.Executable(t, path, "#!/bin/sh\n"+script)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("REAL_GIT", testkit.RealGit)
	t.Setenv("FAKE", r.fake)
	t.Setenv("FAKE_MAIN", r.main)
	t.Setenv("FAKE_TREE", r.tree)
	t.Setenv("FAKE_STATE", "MERGED")
	t.Setenv("GH_HINT", ghHint)
	t.Setenv("AGENTDECK_INSTANCE_ID", "lead-1")
	for _, k := range []string{"FAKE_LIST_FAIL", "FAKE_REMOVE_FAIL", "FAKE_KEEP_TREE", "FAKE_DIRTY_ON_STOP", "FAKE_STOP_FAIL", "FAKE_TMUX_FAIL", "FAKE_TMUX_PANES", "FAKE_TMUX_C_PANES", "FAKE_TMUX_REQUIRE_UNSET", "FAKE_FETCH_ONCE", "FAKE_LS_REMOTE_FAIL", "FAKE_GH_NOJSON", "FAKE_GH_FAIL"} {
		t.Setenv(k, "")
	}
	return r
}

func (r *doneRig) brief(base, mode string) {
	s := strings.NewReplacer("§", "`", "@BASE@", base, "@SHA@", r.start, "@MODE@", mode).Replace(doneBrief)
	testkit.Write(r.t, filepath.Join(r.task, "brief.md"), s)
}

func (r *doneRig) stopCheck(session, tree string) {
	testkit.Write(r.t, filepath.Join(r.task, "stop-check.json"), fmt.Sprintf(`{"ok":true,"session":%q,"tree":%q,"head":%q}`, session, tree, r.head))
}

// session is one row of `agent-deck list --json -all`: it names the profile and has no status.
func (r *doneRig) session(id, title, path, claude, profile string) string {
	return fmt.Sprintf(`{"id":%q,"title":%q,"path":%q,"claude_session_id":%q,"profile":%q}`, id, title, path, claude, profile)
}

func (r *doneRig) sessions(s ...string) {
	testkit.Write(r.t, filepath.Join(r.fake, "sessions.json"), "["+strings.Join(s, ",")+"]")
}

// rows gives session ad-2 a status in its profile's own listing.
func (r *doneRig) rows(status string) {
	testkit.Write(r.t, filepath.Join(r.fake, "rows.json"), fmt.Sprintf(`[{"id":"lead-1"},{"id":"ad-2","status":%q,"status_source":"live"}]`, status))
}

func (r *doneRig) shipped(pr int) {
	testkit.Write(r.t, filepath.Join(r.task, "ship.json"), fmt.Sprintf(`{"pr":%d,"ok":true,"pr_head":%q}`, pr, r.head))
}

func (r *doneRig) log() string {
	b, _ := os.ReadFile(filepath.Join(r.fake, "log"))
	return string(b)
}

func (r *doneRig) hasBranch() bool {
	return testkit.Git(r.t, r.main, "branch", "--list", r.branch) != ""
}

func (r *doneRig) hasTree() bool {
	_, err := os.Stat(r.tree)
	return err == nil
}

// untouched: nothing was stopped or removed.
func (r *doneRig) untouched(name, out string) {
	r.t.Helper()
	r.nothingRun(name, out)
	if !r.hasTree() || !r.hasBranch() {
		r.t.Errorf("%s: tree %v branch %v:\n%s", name, r.hasTree(), r.hasBranch(), out)
	}
}

// nothingRun: no command that stops or removes anything ran.
func (r *doneRig) nothingRun(name, out string) {
	r.t.Helper()
	log := r.log()
	for _, bad := range []string{"session stop", " remove ad-", "worktree remove", "worktree prune", "branch -D"} {
		if strings.Contains(log, bad) {
			r.t.Errorf("%s: ran %q:\n%s", name, bad, out)
		}
	}
}

// linkAll links the programs a fake needs into bin, before PATH is cut down to it.
func linkAll(bin string, names ...string) error {
	for _, n := range names {
		p, err := exec.LookPath(n)
		if err == nil {
			err = os.Symlink(p, filepath.Join(bin, n))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func lastOf(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

func TestDoneMergedPRRemovesEverything(t *testing.T) {
	r := newDoneRig(t)
	r.shipped(7)
	code, out := horde(t, "done", r.task)
	if code != 0 || lastOf(out) != "done: ok" {
		t.Fatalf("%d\n%s", code, out)
	}
	if r.hasTree() || r.hasBranch() {
		t.Errorf("tree %v branch %v\n%s", r.hasTree(), r.hasBranch(), out)
	}
	log := r.log()
	for _, want := range []string{"agent-deck -p default list --json -all", "agent-deck -p default session stop ad-1", "agent-deck -p default remove ad-1", "gh pr view 7 --json state", "worktree prune", "branch -D feature/task/T1"} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %q in\n%s", want, log)
		}
	}
	if strings.Contains(log, "pull") || strings.Contains(log, "worktree remove "+r.tree) {
		t.Errorf("pulled, or removed a tree agent-deck had removed:\n%s", log)
	}
}

// A stopped or never-started session fails `session stop`; remove, which refuses a live process, decides, and the
// failed stop is not worth a line. The fake leaves the tree, so done removes it.
func TestDoneStopFailureLeavesTheDecisionToRemove(t *testing.T) {
	r := newDoneRig(t)
	r.shipped(7)
	t.Setenv("FAKE_STOP_FAIL", "1")
	t.Setenv("FAKE_KEEP_TREE", "1")
	code, out := horde(t, "done", r.task)
	if code != 0 || r.hasTree() || r.hasBranch() || strings.Contains(out, "not running") || strings.Contains(out, "stopped agent-deck") {
		t.Errorf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
	}
	if log := r.log(); !strings.Contains(log, "worktree remove "+r.tree) || strings.Contains(log, "--force") {
		t.Errorf("%s", log)
	}
}

// A second run (ship repeated on a merged PR) finds nothing and says ok.
func TestDoneTwice(t *testing.T) {
	r := newDoneRig(t)
	r.shipped(7)
	horde(t, "done", r.task)
	r.sessions()
	if code, out := horde(t, "done", r.task); code != 0 || lastOf(out) != "done: ok" {
		t.Errorf("%d\n%s", code, out)
	}
}

func TestDoneWithoutAgentDeckRowChecksTmuxPanes(t *testing.T) {
	t.Run("pane inside tree blocks", func(t *testing.T) {
		r := newDoneRig(t)
		r.shipped(7)
		r.sessions()
		pane := filepath.Join(r.tree, "subdir")
		if err := os.Mkdir(pane, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FAKE_TMUX_PANES", "0\torphaned\t"+pane)
		code, out := horde(t, "done", r.task)
		want := fmt.Sprintf("tmux session orphaned still has a pane in %s; agent-deck has no row for it (it may have been dropped by another agent-deck TUI); stop it, then run horde done again", r.tree)
		if code != 1 || !strings.Contains(out, want) || lastOf(out) != "done: left worktree "+r.tree+", branch "+r.branch {
			t.Errorf("%d\n%s", code, out)
		}
		r.untouched("live tmux pane", out)
		if log := r.log(); !strings.Contains(log, "tmux -u list-panes -a -F #{pane_dead}\t#{session_name}\t#{pane_current_path}") {
			t.Errorf("tmux was not queried with the pane format:\n%s", log)
		}
	})

	t.Run("C locale underscore blocks", func(t *testing.T) {
		r := newDoneRig(t)
		r.shipped(7)
		r.sessions()
		t.Setenv("LC_ALL", "C")
		t.Setenv("FAKE_TMUX_C_PANES", "orphaned_"+r.tree)
		t.Setenv("FAKE_TMUX_PANES", "0\torphaned\t"+r.tree)
		code, out := horde(t, "done", r.task)
		if code != 1 || !strings.Contains(out, "tmux session orphaned still has a pane in "+r.tree) {
			t.Errorf("%d\n%s", code, out)
		}
		r.untouched("C locale tmux pane", out)
	})

	t.Run("unparseable pane line blocks", func(t *testing.T) {
		r := newDoneRig(t)
		r.shipped(7)
		r.sessions()
		t.Setenv("FAKE_TMUX_PANES", "orphaned_"+r.tree)
		code, out := horde(t, "done", r.task)
		if code != 1 || !strings.Contains(out, "tmux check failed: cannot parse tmux pane line ") {
			t.Errorf("%d\n%s", code, out)
		}
		r.untouched("unparseable tmux pane", out)
	})

	// With remain-on-exit, tmux lists an exited pane with an empty path.
	t.Run("dead pane is skipped", func(t *testing.T) {
		r := newDoneRig(t)
		r.shipped(7)
		r.sessions()
		t.Setenv("FAKE_TMUX_PANES", "1\texited\t\n0\torphaned\t"+r.tree)
		code, out := horde(t, "done", r.task)
		if code != 1 || !strings.Contains(out, "tmux session orphaned still has a pane in "+r.tree) {
			t.Errorf("%d\n%s", code, out)
		}
		r.untouched("dead pane before a live one", out)
	})

	t.Run("live pane with an empty path blocks", func(t *testing.T) {
		r := newDoneRig(t)
		r.shipped(7)
		r.sessions()
		t.Setenv("FAKE_TMUX_PANES", "0\tnowhere\t")
		code, out := horde(t, "done", r.task)
		if code != 1 || !strings.Contains(out, "tmux check failed: cannot parse tmux pane line ") {
			t.Errorf("%d\n%s", code, out)
		}
		r.untouched("live pane without a path", out)
	})

	t.Run("inherited TMUX does not select another server", func(t *testing.T) {
		r := newDoneRig(t)
		r.shipped(7)
		r.sessions()
		t.Setenv("TMUX", "/tmp/other-server,123,0")
		t.Setenv("FAKE_TMUX_REQUIRE_UNSET", "1")
		t.Setenv("FAKE_TMUX_PANES", "0\tdefault-server\t"+r.tree)
		code, out := horde(t, "done", r.task)
		if code != 1 || !strings.Contains(out, "tmux session default-server still has a pane in "+r.tree) {
			t.Errorf("%d\n%s", code, out)
		}
		r.untouched("inherited TMUX", out)
	})

	t.Run("sibling with path prefix does not block", func(t *testing.T) {
		r := newDoneRig(t)
		r.shipped(7)
		r.sessions()
		t.Setenv("FAKE_TMUX_PANES", "0\tsibling\t"+r.tree+"-2")
		code, out := horde(t, "done", r.task)
		if code != 0 || r.hasTree() || r.hasBranch() || lastOf(out) != "done: ok" {
			t.Errorf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
		}
	})

	t.Run("other tmux failure blocks", func(t *testing.T) {
		for _, failure := range []string{"permission denied", "error connecting to /tmp/tmux-501/default (Permission denied)"} {
			r := newDoneRig(t)
			r.shipped(7)
			r.sessions()
			t.Setenv("FAKE_TMUX_FAIL", failure)
			code, out := horde(t, "done", r.task)
			if code != 1 || !strings.Contains(out, "tmux check failed: ") || !strings.Contains(out, failure) ||
				!strings.Contains(out, "; cannot prove no session uses "+r.tree) || lastOf(out) != "done: left worktree "+r.tree+", branch "+r.branch {
				t.Errorf("%q: %d\n%s", failure, code, out)
			}
			r.untouched(failure, out)
		}
	})

	t.Run("missing socket does not block", func(t *testing.T) {
		r := newDoneRig(t)
		r.shipped(7)
		r.sessions()
		t.Setenv("FAKE_TMUX_FAIL", "error connecting to /tmp/tmux-501/default (No such file or directory)")
		code, out := horde(t, "done", r.task)
		if code != 0 || r.hasTree() || r.hasBranch() || lastOf(out) != "done: ok" {
			t.Errorf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
		}
	})

	t.Run("tmux not installed does not block", func(t *testing.T) {
		r := newDoneRig(t)
		r.shipped(7)
		r.sessions()
		cat, err := exec.LookPath("cat") // the fake agent-deck needs it
		if err != nil {
			t.Fatal(err)
		}
		fake, err := exec.LookPath("tmux")
		if err != nil {
			t.Fatal(err)
		}
		bin := filepath.Dir(fake)
		if err := errors.Join(os.Remove(fake), os.Symlink(cat, filepath.Join(bin, "cat")), linkAll(bin, "grep", "sed")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin) // no real tmux behind the fake one
		code, out := horde(t, "done", r.task)
		if code != 0 || r.hasTree() || r.hasBranch() || lastOf(out) != "done: ok" || !strings.Contains(out, "tmux check unavailable") {
			t.Errorf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
		}
	})

	t.Run("no tmux server does not block", func(t *testing.T) {
		r := newDoneRig(t)
		r.shipped(7)
		r.sessions()
		t.Setenv("FAKE_TMUX_FAIL", "no server running on /tmp/tmux-501/default")
		code, out := horde(t, "done", r.task)
		if code != 0 || r.hasTree() || r.hasBranch() || lastOf(out) != "done: ok" || !strings.Contains(out, "tmux check unavailable") {
			t.Errorf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
		}
	})
}

func TestDoneDirtyTreeRemovesNothing(t *testing.T) {
	r := newDoneRig(t)
	r.shipped(7)
	testkit.Write(t, filepath.Join(r.tree, "a.txt"), "edited\n")
	testkit.Write(t, filepath.Join(r.tree, "new.txt"), "n\n")
	testkit.Git(t, r.main, "config", "status.showUntrackedFiles", "no") // must not hide new.txt
	code, out := horde(t, "done", r.task)
	if code != 1 || !strings.Contains(out, " M a.txt") || !strings.Contains(out, "?? new.txt") || !strings.HasPrefix(lastOf(out), "done: left ") {
		t.Errorf("%d\n%s", code, out)
	}
	r.untouched("dirty", out)
}

func TestDoneTreeDirtiedWhileStoppingIsKept(t *testing.T) {
	r := newDoneRig(t)
	r.shipped(7)
	t.Setenv("FAKE_DIRTY_ON_STOP", "1")
	code, out := horde(t, "done", r.task)
	if code != 1 || !strings.Contains(out, "late.txt") || strings.Contains(r.log(), " remove ad-") || !r.hasTree() {
		t.Errorf("%d\n%s\n%s", code, out, r.log())
	}
}

func TestDoneSubagentBriefDoesNothing(t *testing.T) {
	for _, mode := range []string{"subagent", "session | subagent", ""} {
		r := newDoneRig(t)
		r.shipped(7)
		r.brief("main", mode)
		code, out := horde(t, "done", r.task)
		if code != 0 || strings.TrimSpace(out) != "done: subagent task, nothing to clean" {
			t.Errorf("%q: %d %s", mode, code, out)
		}
		if strings.Contains(r.log(), "agent-deck") {
			t.Errorf("%q: %s", mode, r.log())
		}
	}
}

func TestDoneRefusals(t *testing.T) {
	cases := map[string]struct {
		set  func(t *testing.T, r *doneRig)
		want string
	}{
		"own session": {func(t *testing.T, r *doneRig) { t.Setenv("AGENTDECK_INSTANCE_ID", "ad-1") }, "this session"},
		"tree is main": {func(t *testing.T, r *doneRig) {
			r.stopCheck("claude-1", r.main)
			r.sessions(r.session("ad-1", "T1", r.main, "claude-1", "default"))
		}, "main checkout"},
		"caller's tree": {func(t *testing.T, r *doneRig) { t.Chdir(r.tree) }, "caller"},
		"no stop check, caller's tree": {func(t *testing.T, r *doneRig) {
			os.Remove(filepath.Join(r.task, "stop-check.json"))
			t.Chdir(r.tree)
		}, "the tree on branch feature/task/T1 is the caller's working tree"},
		"no stop check, tree is main": {func(t *testing.T, r *doneRig) {
			os.Remove(filepath.Join(r.task, "stop-check.json"))
			testkit.Git(t, r.tree, "branch", "-m", "other")
			r.branch = "other"
			testkit.Git(t, r.main, "checkout", "-q", "-b", "feature/task/T1")
		}, "the tree on branch feature/task/T1 is the main checkout"},
		"another session shares the tree": {func(t *testing.T, r *doneRig) {
			r.sessions(r.session("ad-1", "T1", r.tree, "claude-1", "default"), r.session("ad-2", "other", r.tree, "claude-2", "default"))
		}, "ad-2"},
		"another session below the tree": {func(t *testing.T, r *doneRig) {
			r.rows("waiting")
			r.sessions(r.session("ad-1", "T1", r.tree, "claude-1", "default"), r.session("ad-2", "other", filepath.Join(r.tree, "sub"), "claude-2", "default"))
		}, "ad-2"},
		"unknown session in the tree": {func(t *testing.T, r *doneRig) { r.sessions(r.session("ad-2", "other", r.tree, "claude-2", "default")) }, "ad-2"},
		"empty session id requires the task title": {func(t *testing.T, r *doneRig) {
			r.stopCheck("", r.tree)
			r.sessions(r.session("ad-9", "external", r.tree, "", "default"))
		}, "also uses"},
		"two fallback matches": {func(t *testing.T, r *doneRig) {
			r.sessions(r.session("ad-2", "T1", r.tree, "x", "default"), r.session("ad-3", "T1", r.tree, "y", "default"))
		}, "ad-2"},
		"session lives elsewhere": {func(t *testing.T, r *doneRig) {
			r.sessions(r.session("ad-1", "T1", filepath.Join(r.main, "..", "wt"), "claude-1", "default"))
		}, "not in"},
		"list fails": {func(t *testing.T, r *doneRig) { t.Setenv("FAKE_LIST_FAIL", "1") }, "agent-deck -p default list --json -all"},
		"unreadable stop check": {func(t *testing.T, r *doneRig) {
			p := filepath.Join(r.task, "stop-check.json")
			os.Remove(p)
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}, "stop-check.json"},
		"no stop check, no matching worktree": {func(t *testing.T, r *doneRig) {
			os.Remove(filepath.Join(r.task, "stop-check.json"))
			testkit.Git(t, r.tree, "checkout", "-q", "-b", "other")
		}, "no worktree for branch"},
		"no stop check, decoy branches only": {func(t *testing.T, r *doneRig) {
			os.Remove(filepath.Join(r.task, "stop-check.json"))
			testkit.Git(t, r.tree, "checkout", "-q", "-b", "task/T10")
			testkit.Git(t, r.main, "worktree", "add", "-q", filepath.Join(r.main, ".worktrees", "t1-old"), "-b", "feature/task/T1-old")
		}, "no worktree for branch"},
		"no stop check, two matching worktrees": {func(t *testing.T, r *doneRig) {
			os.Remove(filepath.Join(r.task, "stop-check.json"))
			testkit.Git(t, r.main, "worktree", "add", "-q", filepath.Join(r.main, ".worktrees", "t1-alt"), "-b", "task/T1")
		}, "multiple worktrees"},
		"stop check without a tree": {func(t *testing.T, r *doneRig) { r.stopCheck("claude-1", "") }, "stop-check.json"},
		"tree of another repository": {func(t *testing.T, r *doneRig) {
			_, other := testkit.Repo(t)
			r.stopCheck("claude-1", other)
			r.sessions(r.session("ad-1", "T1", other, "claude-1", "default"))
		}, "not a worktree"},
		"detached tree": {func(t *testing.T, r *doneRig) { testkit.Git(t, r.tree, "checkout", "-q", "--detach") }, "detached"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newDoneRig(t)
			r.shipped(7)
			c.set(t, r)
			code, out := horde(t, "done", r.task)
			if code != 1 || !strings.Contains(out, c.want) || !strings.HasPrefix(lastOf(out), "done: left everything") {
				t.Errorf("%d %s", code, out)
			}
			r.untouched(name, out)
		})
	}
}

// A stopped session below the tree holds nothing there.
func TestDoneIgnoresAStoppedSessionBelowTheTree(t *testing.T) {
	r := newDoneRig(t)
	r.shipped(7)
	r.rows("stopped")
	r.sessions(r.session("ad-1", "T1", r.tree, "claude-1", "default"), r.session("ad-2", "other", filepath.Join(r.tree, "sub"), "claude-2", "default"))
	if code, out := horde(t, "done", r.task); code != 0 || r.hasTree() || strings.Contains(r.log(), "remove ad-2") {
		t.Errorf("%d %s", code, out)
	}
}

func TestDoneFallbackByPathAndTitle(t *testing.T) {
	r := newDoneRig(t)
	r.shipped(7)
	r.sessions(r.session("ad-9", "T1", r.tree, "changed-id", "default"))
	if code, out := horde(t, "done", r.task); code != 0 || !strings.Contains(r.log(), "-p default remove ad-9") {
		t.Errorf("%d %s", code, out)
	}
}

func TestDoneWithoutStopCheckFindsTreeByBranch(t *testing.T) {
	for _, branch := range []string{"feature/task/T1", "task/T1"} {
		t.Run(branch, func(t *testing.T) {
			r := newDoneRig(t)
			if branch != r.branch {
				testkit.Git(t, r.tree, "branch", "-m", branch)
				r.branch = branch
			}
			os.Remove(filepath.Join(r.task, "stop-check.json"))
			r.sessions(r.session("ad-9", "external", r.tree, "", "default"))
			r.shipped(7)
			code, out := horde(t, "done", r.task)
			if code != 0 || lastOf(out) != "done: ok" {
				t.Fatalf("%d\n%s", code, out)
			}
			if r.hasTree() || r.hasBranch() {
				t.Errorf("tree %v branch %v\n%s", r.hasTree(), r.hasBranch(), out)
			}
			log := r.log()
			for _, want := range []string{"agent-deck -p default session stop ad-9", "agent-deck -p default remove ad-9", "branch -D " + branch} {
				if !strings.Contains(log, want) {
					t.Errorf("missing %q in\n%s", want, log)
				}
			}
		})
	}
}

func TestDoneWithoutStopCheckRefusesTwoSessions(t *testing.T) {
	r := newDoneRig(t)
	os.Remove(filepath.Join(r.task, "stop-check.json"))
	r.sessions(
		r.session("ad-9", "external", r.tree, "", "default"),
		r.session("ad-10", "other", r.tree, "", "work"),
	)
	r.shipped(7)
	code, out := horde(t, "done", r.task)
	if code != 1 || !strings.Contains(out, "ad-9") || !strings.Contains(out, "ad-10") {
		t.Errorf("%d\n%s", code, out)
	}
	r.untouched("two sessions on the fallback tree", out)
}

// Without a stop check (an executor without Claude hooks) the task branch's tip is the head done proves and records.
func TestDoneWithoutStopCheckRecordsTheBranchTip(t *testing.T) {
	r := newDoneRig(t)
	os.Remove(filepath.Join(r.task, "stop-check.json"))
	r.sessions(r.toolSession("antigravity"))
	testkit.Git(t, r.main, "merge", "-q", "--no-ff", "-m", "merge", r.branch)
	code, out := horde(t, "done", r.task)
	rec, ok := r.record()
	if code != 0 || r.hasTree() || r.hasBranch() || !ok || rec.Head != r.head || rec.Proof != "main" {
		t.Errorf("%d tree %v branch %v record %+v\n%s", code, r.hasTree(), r.hasBranch(), rec, out)
	}
}

// toolSession is the executor's row naming its tool.
func (r *doneRig) toolSession(tool string) string {
	return fmt.Sprintf(`{"id":"ad-1","title":"T1","path":%q,"profile":"default","tool":%q}`, r.tree, tool)
}

// A Claude executor without a stop check has not claimed: its merged branch is never recorded, whoever runs horde done.
func TestDoneWithoutStopCheckNeverRecordsAClaudeTask(t *testing.T) {
	for _, row := range []string{"claude", ""} {
		r := newDoneRig(t)
		os.Remove(filepath.Join(r.task, "stop-check.json"))
		r.sessions(r.toolSession(row))
		testkit.Git(t, r.main, "merge", "-q", "--no-ff", "-m", "merge", r.branch)
		code, out := horde(t, "done", r.task)
		if _, ok := r.record(); code != 1 || ok || !r.hasBranch() || !strings.Contains(out, "no recorded head") ||
			!strings.Contains(out, "done: no record: no stop check, and no agent-deck session names an executor tool other than claude") {
			t.Errorf("tool %q: %d record %v branch %v\n%s", row, code, ok, r.hasBranch(), out)
		}
	}
}

func TestDoneWithoutStopCheckUsesLaunchJSON(t *testing.T) {
	for _, c := range []struct {
		name     string
		sessions func(r *doneRig) []string
		launch   string
		wantRec  bool
	}{
		{"no row with agy", func(r *doneRig) []string { return nil }, `{"harness":"agy"}`, true},
		{"no row with claude", func(r *doneRig) []string { return nil }, `{"harness":"claude"}`, false},
		{"claude row with agy", func(r *doneRig) []string { return []string{r.toolSession("claude")} }, `{"harness":"agy"}`, false},
		{"no-tool row with agy", func(r *doneRig) []string { return []string{r.toolSession("")} }, `{"harness":"agy"}`, true},
		{"no-tool row with claude id and agy", func(r *doneRig) []string {
			return []string{fmt.Sprintf(`{"id":"ad-1","title":"T1","path":%q,"profile":"default","tool":"","claude_session_id":"cc-1"}`, r.tree)}
		}, `{"harness":"agy"}`, false},
		{"kimi row plus no-tool row with agy", func(r *doneRig) []string {
			return []string{r.toolSession("kimi"), fmt.Sprintf(`{"id":"ad-2","title":"T1","path":%q,"profile":"default","tool":""}`, r.tree)}
		}, `{"harness":"agy"}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newDoneRig(t)
			os.Remove(filepath.Join(r.task, "stop-check.json"))
			testkit.Write(t, filepath.Join(r.task, "launch.json"), c.launch)
			r.sessions(c.sessions(r)...)
			testkit.Git(t, r.main, "merge", "-q", "--no-ff", "-m", "merge", r.branch)
			code, out := horde(t, "done", r.task)
			rec, ok := r.record()
			if c.wantRec {
				if code != 0 || !ok || rec.Head != r.head || r.hasBranch() {
					t.Errorf("code %d rec %+v (%v) branch %v\n%s", code, rec, ok, r.hasBranch(), out)
				}
				return
			}
			if code != 1 || ok || !r.hasBranch() || !strings.Contains(out, "done: no record: no stop check, and no agent-deck session names an executor tool other than claude") {
				t.Errorf("code %d rec %+v (%v) branch %v\n%s", code, rec, ok, r.hasBranch(), out)
			}
		})
	}
}

// A branch whose tip is on the base's first-parent line (fast-forwarded) holds nothing that tells its work from the base's.
func TestDoneWithoutStopCheckOrOwnWorkKeepsBranch(t *testing.T) {
	r := newDoneRig(t)
	os.Remove(filepath.Join(r.task, "stop-check.json"))
	r.sessions(r.toolSession("antigravity"))
	testkit.Git(t, r.main, "merge", "-q", "--ff-only", r.branch)
	code, out := horde(t, "done", r.task)
	if _, ok := r.record(); code != 1 || ok || r.hasTree() || !r.hasBranch() || !strings.Contains(out, "no recorded head") || lastOf(out) != "done: left branch "+r.branch ||
		!strings.Contains(out, "done: no record: the task branch holds no commit of its own after Base (empty, or fast-forwarded into the base)") {
		t.Errorf("%d tree %v branch %v record %v\n%s", code, r.hasTree(), r.hasBranch(), ok, out)
	}
}

// hookless makes the task one of an executor without Claude hooks, whose session row is gone or below.
func (r *doneRig) hookless(rows ...string) {
	os.Remove(filepath.Join(r.task, "stop-check.json"))
	testkit.Write(r.t, filepath.Join(r.task, "launch.json"), `{"harness":"agy"}`)
	r.sessions(rows...)
}

// The worktree was removed by hand and there is no stop check to name it: a merged task still ends in one run.
func TestDoneWithoutStopCheckEndsWhenTheTreeIsGone(t *testing.T) {
	merged := func(t *testing.T) *doneRig {
		r := newDoneRig(t)
		r.merge()
		return r
	}
	squashed := func(t *testing.T) *doneRig {
		r, _ := squashRig(t)
		return r
	}
	for name, c := range map[string]struct {
		rig      func(*testing.T) *doneRig
		row      bool
		noBranch bool
	}{
		"merge commit, session row":   {merged, true, false},
		"merge commit, no row":        {merged, false, false},
		"squash merge, session row":   {squashed, true, false},
		"squash merge, no row":        {squashed, false, false},
		"no branch and no row either": {merged, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := c.rig(t)
			r.hookless()
			if c.row {
				r.hookless(r.toolSession("antigravity"))
			}
			t.Setenv("FAKE_KEEP_TREE", "1") // agent-deck has no tree to remove
			testkit.Git(t, r.main, "worktree", "remove", r.tree)
			if c.noBranch {
				testkit.Git(t, r.main, "branch", "-D", r.branch)
				r.shipped(7)
			}
			code, out := horde(t, "done", r.task)
			if _, ok := r.record(); code != 0 || lastOf(out) != "done: ok" || r.hasBranch() || !ok {
				t.Fatalf("%d branch %v record %v\n%s", code, r.hasBranch(), ok, out)
			}
			if strings.Contains(r.log(), " remove ad-1") != c.row {
				t.Errorf("session removed: want %v\n%s", c.row, r.log())
			}
			r.sessions()
			if code, out := horde(t, "done", r.task); code != 0 || lastOf(out) != "done: ok" {
				t.Errorf("second run: %d\n%s", code, out)
			}
		})
	}
}

// Nothing of the task is left to find and no ship is recorded: never launched, or on a branch of another name.
func TestDoneWithoutStopCheckOrAnyTraceRefuses(t *testing.T) {
	for file, text := range map[string]string{"": "", "ship.json": `{"pr":7,"ok":false}`, "closed.json": `{"reason":"x"}`} {
		r := newDoneRig(t)
		r.hookless()
		testkit.Git(t, r.main, "worktree", "remove", r.tree)
		testkit.Git(t, r.main, "branch", "-D", r.branch)
		if file != "" {
			testkit.Write(t, filepath.Join(r.task, file), text)
		}
		code, out := horde(t, "done", r.task)
		last := lastOf(out)
		if code != 1 || !strings.HasPrefix(last, "done: left everything: no worktree of task T1 and no branch feature/task/T1 or task/T1 was found") ||
			strings.Contains(last, "horde close ends a task that did not ship") != (file != "closed.json") {
			t.Errorf("%q: %d\n%s", file, code, out)
		}
	}
}

// The session is left but no task branch: the work may be on a branch of another name, so the session stays, unless a
// record says that the task ended.
func TestDoneWithoutStopCheckKeepsTheSessionWithoutABranch(t *testing.T) {
	for file, text := range map[string]string{"": "", "ship.json": `{"pr":7,"ok":true}`, "closed.json": `{"reason":"x"}`} {
		r := newDoneRig(t)
		r.hookless(r.toolSession("antigravity"))
		t.Setenv("FAKE_KEEP_TREE", "1")
		testkit.Git(t, r.main, "worktree", "remove", r.tree)
		testkit.Git(t, r.main, "branch", "-m", r.branch, "me/"+r.branch)
		if file != "" {
			testkit.Write(t, filepath.Join(r.task, file), text)
		}
		os.Remove(filepath.Join(r.fake, "log")) // holds the removal above
		code, out := horde(t, "done", r.task)
		if file != "" {
			if code != 0 || lastOf(out) != "done: ok" || !strings.Contains(r.log(), " remove ad-1") {
				t.Errorf("%q: %d\n%s", file, code, out)
			}
			continue
		}
		if code != 1 || !strings.HasPrefix(lastOf(out), "done: left everything: no worktree of task T1 and no branch feature/task/T1 or task/T1 was found") {
			t.Errorf("%d\n%s", code, out)
		}
		r.nothingRun("no branch", out)
	}
}

// A tree switched to another branch and then deleted without git: the task's branch goes, the other one stays.
func TestDoneWithoutStopCheckKeepsTheBranchAGoneTreeWasSwitchedTo(t *testing.T) {
	r := newDoneRig(t)
	r.merge()
	r.hookless(r.toolSession("antigravity"))
	t.Setenv("FAKE_KEEP_TREE", "1")
	testkit.Git(t, r.tree, "checkout", "-q", "-b", "other")
	if err := os.RemoveAll(r.tree); err != nil {
		t.Fatal(err)
	}
	code, out := horde(t, "done", r.task)
	if code != 0 || lastOf(out) != "done: ok" || r.hasBranch() || testkit.Git(t, r.main, "branch", "--list", "other") == "" {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

// Without a stop check a tree that may still exist is never taken for a removed one.
func TestDoneWithoutStopCheckRefusesATreeThatMayExist(t *testing.T) {
	// a session of another title in the directory agent-deck makes is not proven to be the task's
	t.Run("another session on the gone path", func(t *testing.T) {
		r := newDoneRig(t)
		r.merge()
		tree := filepath.Join(r.main, ".worktrees", "feature-task-T1")
		r.hookless(r.session("ad-2", "other", tree, "", "default"))
		testkit.Git(t, r.main, "worktree", "remove", r.tree)
		os.Remove(filepath.Join(r.fake, "log")) // holds the removal above
		code, out := horde(t, "done", r.task)
		if code != 1 || !strings.Contains(lastOf(out), "ad-2") || !r.hasBranch() {
			t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
		}
		r.nothingRun("another session", out)
	})
	named := func(r *doneRig) { // the directory agent-deck makes for the branch
		tree := filepath.Join(r.main, ".worktrees", "feature-task-T1")
		testkit.Git(r.t, r.main, "worktree", "move", r.tree, tree)
		r.tree = tree
	}
	for name, c := range map[string]struct {
		set  func(r *doneRig)
		want string // "" = the tree
	}{
		"detached with an uncommitted file": {func(r *doneRig) {
			testkit.Git(r.t, r.tree, "checkout", "-q", "--detach")
			testkit.Write(r.t, filepath.Join(r.tree, "new.txt"), "n\n")
		}, ""},
		"on another branch": {func(r *doneRig) {
			named(r)
			testkit.Git(r.t, r.tree, "checkout", "-q", "-b", "other")
		}, ""},
		"on the task's branch under a prefix": {func(r *doneRig) {
			testkit.Git(r.t, r.tree, "checkout", "-q", "-b", "me/feature/task/T1")
		}, ""},
		"rebase in progress": {func(r *doneRig) {
			cmd := exec.Command(testkit.RealGit, "-C", r.tree, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "rebase", "--force-rebase", "-x", "false", r.start)
			if out, err := cmd.CombinedOutput(); err == nil {
				r.t.Fatalf("the rebase did not stop:\n%s", out)
			}
			if _, err := os.Stat(testkit.Git(r.t, r.tree, "rev-parse", "--path-format=absolute", "--git-path", "rebase-merge")); err != nil {
				r.t.Fatal(err)
			}
		}, ""},
		"a row whose path exists": {func(r *doneRig) {
			r.sessions(r.toolSession("antigravity"))
			testkit.Git(r.t, r.tree, "checkout", "-q", "-b", "other")
		}, ""},
		"the default path exists, not a worktree": {func(r *doneRig) {
			testkit.Git(r.t, r.tree, "checkout", "-q", "-b", "other")
			if err := os.Mkdir(filepath.Join(r.main, ".worktrees", "feature-task-T1"), 0o755); err != nil {
				r.t.Fatal(err)
			}
		}, "feature-task-T1 exists"},
		"two rows": {func(r *doneRig) {
			testkit.Git(r.t, r.tree, "checkout", "-q", "-b", "other")
			gone := filepath.Join(r.main, ".worktrees", "gone")
			r.sessions(r.session("ad-1", "T1", gone+"1", "", "default"), r.session("ad-2", "T1", gone+"2", "", "default"))
		}, "ad-1 and ad-2"},
		"a row whose path cannot be read": {func(r *doneRig) {
			testkit.Git(r.t, r.tree, "checkout", "-q", "-b", "other")
			r.sessions(r.session("ad-1", "T1", filepath.Join(r.main, "a.txt", "x"), "", "default"))
		}, "not a directory"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDoneRig(t)
			r.merge()
			r.hookless()
			c.set(r)
			want := c.want
			if want == "" {
				want = r.tree
			}
			code, out := horde(t, "done", r.task)
			if last := lastOf(out); code != 1 || !strings.HasPrefix(last, "done: left everything: ") || !strings.Contains(last, want) {
				t.Errorf("%d\n%s", code, out)
			}
			r.untouched(name, out)
		})
	}
}

// The release hint and the open records come before the last line, which a lead or a script reads.
func TestDoneLastLineStaysLast(t *testing.T) {
	for name, c := range map[string]struct {
		dirty, listFail bool
		code            int
		last            string
	}{
		"ok":                       {false, false, 0, "done: ok"},
		"left":                     {true, false, 1, "done: left everything: "},
		"left, a multi-line cause": {false, true, 1, "done: left everything: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			r, _ := cherryRig(t)
			r.brief("dev", "session")
			s := testkit.Read(t, filepath.Join(r.task, "brief.md"))
			testkit.Write(t, filepath.Join(r.task, "brief.md"), strings.Replace(s, "Ticket: none", "Ticket: t:#26", 1))
			memoryNote(t, r.main, "note.md", "t:#26 is unresolved\n")
			r.merge()
			testkit.Git(t, r.main, "push", "-q", "origin", "main:dev")
			if c.dirty {
				testkit.Write(t, filepath.Join(r.tree, "new.txt"), "n\n")
			}
			if c.listFail {
				t.Setenv("FAKE_LIST_FAIL", "first\nsecond")
			}
			code, out := horde(t, "done", r.task)
			if code != c.code || !strings.HasPrefix(lastOf(out), c.last) || !strings.Contains(out, openHeader) ||
				strings.Contains(out, "hint: a check that needs the next release: ") != (c.code == 0) {
				t.Errorf("%d\n%s", code, out)
			}
		})
	}
}

// Sessions of every profile count, and the executor's session is stopped and removed in its own profile.
func TestDoneSeesEveryProfile(t *testing.T) {
	r := newDoneRig(t)
	r.shipped(7)
	r.sessions(r.session("ad-1", "T1", r.tree, "claude-1", "default"), r.session("ad-2", "other", r.tree, "claude-2", "work"))
	code, out := horde(t, "done", r.task)
	if code != 1 || !strings.Contains(out, "ad-2") {
		t.Errorf("%d %s", code, out)
	}
	r.untouched("another profile shares the tree", out)

	r.sessions(r.session("ad-1", "T1", r.tree, "claude-1", "work"))
	code, out = horde(t, "done", r.task)
	if log := r.log(); code != 0 || !strings.Contains(log, "agent-deck -p work session stop ad-1") || !strings.Contains(log, "agent-deck -p work remove ad-1") {
		t.Errorf("%d %s\n%s", code, out, log)
	}
}

func TestDoneSquashMergedPRDeletesTheBranch(t *testing.T) {
	r := newDoneRig(t)
	r.shipped(7) // main never receives r.head
	if code, out := horde(t, "done", r.task); code != 0 || r.hasBranch() {
		t.Errorf("%d %s", code, out)
	}
}

func TestDoneUnprovenBranchIsKept(t *testing.T) {
	cases := map[string]func(t *testing.T, r *doneRig){
		"PR not merged": func(t *testing.T, r *doneRig) { r.shipped(7); t.Setenv("FAKE_STATE", "OPEN") },
		"commit after the PR head": func(t *testing.T, r *doneRig) {
			r.shipped(7)
			testkit.Git(t, r.tree, "commit", "-q", "--allow-empty", "-m", "later")
		},
		"head not in the base": func(t *testing.T, r *doneRig) {},
		"recorded head merged, a later commit not": func(t *testing.T, r *doneRig) {
			testkit.Git(t, r.main, "merge", "-q", "--ff-only", r.branch)
			testkit.Git(t, r.tree, "commit", "-q", "--allow-empty", "-m", "later")
		},
		"base does not exist": func(t *testing.T, r *doneRig) { r.brief("nope", "session") },
		"task closed": func(t *testing.T, r *doneRig) {
			r.shipped(7)
			testkit.Write(t, filepath.Join(r.task, "closed.json"), `{"reason":"x"}`)
		},
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			r := newDoneRig(t)
			set(t, r)
			code, out := horde(t, "done", r.task)
			if code != 1 || !r.hasBranch() || r.hasTree() || lastOf(out) != "done: left branch "+r.branch {
				t.Errorf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
			}
		})
	}
}

func TestDoneWithoutRemoteProvesAgainstTheLocalBase(t *testing.T) {
	r := newDoneRig(t)
	testkit.Git(t, r.main, "merge", "-q", "--no-ff", "-m", "merge", r.branch)
	code, out := horde(t, "done", r.task)
	if code != 0 || r.hasBranch() {
		t.Fatalf("%d %s", code, out)
	}
	if log := r.log(); strings.Contains(log, "fetch") || strings.Contains(log, "pull") || strings.Contains(log, "gh ") {
		t.Errorf("%s", log)
	}
}

// With a remote the proof is origin/<base> after a fetch; the local base is stale and nothing is pulled.
// "origin/dev" in the brief means the same branch; without a Base: value origin/HEAD names it.
func TestDoneFetchesTheBaseOfTheBrief(t *testing.T) {
	for _, base := range []string{"dev", "origin/dev", ""} {
		r := newDoneRig(t)
		origin := filepath.Join(t.TempDir(), "origin.git")
		testkit.Git(t, r.main, "init", "-q", "--bare", origin)
		testkit.Git(t, r.main, "remote", "add", "origin", origin)
		testkit.Git(t, r.main, "branch", "dev")
		testkit.Git(t, r.main, "push", "-q", "origin", "dev", r.branch+":refs/heads/merged")
		testkit.Git(t, origin, "update-ref", "refs/heads/dev", r.head) // merged on the server only
		r.brief(base, "session")
		if base == "" {
			testkit.Git(t, r.main, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/dev")
			s := testkit.Read(t, filepath.Join(r.task, "brief.md"))
			testkit.Write(t, filepath.Join(r.task, "brief.md"), strings.Replace(s, "Base:  @ "+r.start, "", 1))
		}
		code, out := horde(t, "done", r.task)
		if code != 0 || r.hasBranch() {
			t.Errorf("%q: %d %s", base, code, out)
		}
		if log := r.log(); !strings.Contains(log, "fetch origin +refs/heads/dev:refs/remotes/origin/dev\n") || strings.Contains(log, "pull") {
			t.Errorf("%q: %s", base, log)
		}
	}
}

// A "Base:" in the title is not the base line: done fetches the branch of the header form.
func TestDoneBaseBranchIgnoresTitleText(t *testing.T) {
	r := newDoneRig(t)
	origin := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, r.main, "init", "-q", "--bare", origin)
	testkit.Git(t, r.main, "remote", "add", "origin", origin)
	testkit.Git(t, r.main, "branch", "dev")
	testkit.Git(t, r.main, "push", "-q", "origin", "dev", r.branch+":refs/heads/merged")
	testkit.Git(t, origin, "update-ref", "refs/heads/dev", r.head)
	r.brief("dev", "session")
	b := filepath.Join(r.task, "brief.md")
	testkit.Write(t, b, strings.Replace(testkit.Read(t, b), "# Task T1: x", "# Task T1: tests on Base: a detached worktree", 1))
	code, out := horde(t, "done", r.task)
	if log := r.log(); code != 0 || !strings.Contains(log, "fetch origin +refs/heads/dev:refs/remotes/origin/dev\n") || strings.Contains(log, "fetch origin +refs/heads/a:refs/remotes/origin/a\n") {
		t.Errorf("%d %s\n%s", code, out, log)
	}
}

func TestDoneRemoveFailureLeavesTheRest(t *testing.T) {
	r := newDoneRig(t)
	r.shipped(7)
	t.Setenv("FAKE_REMOVE_FAIL", "1")
	t.Setenv("FAKE_STOP_FAIL", "1")
	code, out := horde(t, "done", r.task)
	if code != 1 || !strings.Contains(out, "remove refused") || !strings.Contains(out, "not running") || !r.hasTree() || !r.hasBranch() || !strings.Contains(lastOf(out), "session ad-1") {
		t.Errorf("%d %s", code, out)
	}
}

func TestDoneUsage(t *testing.T) {
	if code, _ := horde(t, "done"); code != 64 {
		t.Errorf("%d", code)
	}
	if code, out := horde(t, "done", t.TempDir()); code != 1 || !strings.Contains(out, "brief.md") {
		t.Errorf("%d %s", code, out)
	}
}

func TestCloseCleansUpAndKeepsTheBranch(t *testing.T) {
	r := newDoneRig(t)
	code, out := horde(t, "close", r.task, "not", "needed")
	if code != 0 || r.hasTree() || !r.hasBranch() || lastOf(out) != "done: left branch "+r.branch {
		t.Errorf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
	}
}

// ship accepts the rig's task and runs a ship command; it returns stdout and stderr apart.
func (r *doneRig) ship(command string, flags ...string) (int, string, string) {
	writeReport(r.t, r.task, goodReport())
	testkit.Write(r.t, filepath.Join(r.task, "stop-check.json"), fmt.Sprintf(`{"ok":true,"report_sha256":%q,"session":"claude-1","tree":%q,"head":%q,"dirty":false}`,
		report.FileSum(filepath.Join(r.task, "report.json")), r.tree, r.head))
	testkit.Write(r.t, filepath.Join(r.main, ".horde", "profile.md"), shipLabel+command+"\n")
	setPRHead(r.t, r.head, nil)
	var out, errb strings.Builder
	code := run(append(append([]string{"ship"}, flags...), r.task, "7"), &out, &errb)
	return code, out.String(), errb.String()
}

func TestShipRunsDoneBeforeItsDoneLine(t *testing.T) {
	r := newDoneRig(t)
	code, out, errs := r.ship("echo merged; echo DONE")
	if code != 0 || !strings.HasPrefix(out, "merged\n") || !strings.HasSuffix(out, "done: ok\nDONE\n") || strings.Count(out, "DONE") != 1 {
		t.Errorf("%d %q %s", code, out, errs)
	}
	if r.hasTree() || r.hasBranch() {
		t.Errorf("tree %v branch %v", r.hasTree(), r.hasBranch())
	}
}

func TestShipKeepSkipsCleanupAndDoneCleansLater(t *testing.T) {
	r := newDoneRig(t)
	code, out, errs := r.ship("echo merged; echo DONE", "--keep")
	want := "merged\ncleanup skipped (--keep): run horde done " + r.task + " when the worktree is no longer needed\nDONE\n"
	if code != 0 || out != want {
		t.Fatalf("%d %q %s", code, out, errs)
	}
	if rec := testkit.Read(t, filepath.Join(r.task, "ship.json")); !strings.Contains(rec, `"ok": true`) || !strings.Contains(rec, `"last_line": "DONE"`) {
		t.Errorf("ship.json: %s", rec)
	}
	r.untouched("ship --keep", out)
	if rec := readShip(t, filepath.Join(r.task, "ship.json")); rec["pr"] != float64(7) || rec["pr_head"] != r.head {
		t.Errorf("ship.json: %v", rec)
	}
	wantTail := "  pr:#7, cleanup pending: horde done " + r.task + "\n"
	if code, listed := horde(t, "tasks", r.main); code != 0 || !strings.Contains(listed, "shipped") || !strings.HasSuffix(listed, wantTail) {
		t.Errorf("tasks after ship --keep: %d %q", code, listed)
	}
	code, out = horde(t, "done", r.task)
	if !strings.Contains(r.log(), "gh pr view 7 --json state") {
		t.Errorf("the merge was not proven through the pull request:\n%s", r.log())
	}
	if code != 0 || lastOf(out) != "done: ok" || r.hasTree() || r.hasBranch() || !strings.Contains(r.log(), "remove ad-1") {
		t.Errorf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
	}
	if code, listed := horde(t, "tasks", r.main); code != 0 || strings.Contains(listed, "T1") {
		t.Errorf("tasks after done: %d %q", code, listed)
	}
	if code, all := horde(t, "tasks", "--all", r.main); code != 0 || !strings.Contains(all, "shipped") || !strings.HasSuffix(all, "  pr:#7\n") {
		t.Errorf("tasks --all after done: %d %q", code, all)
	}
}

func TestDoneAfterShipKeepNamesALaterCommit(t *testing.T) {
	r := newDoneRig(t)
	if code, out, errs := r.ship("echo DONE", "--keep"); code != 0 {
		t.Fatalf("%d %q %s", code, out, errs)
	}
	testkit.Git(t, r.tree, "commit", "-q", "--allow-empty", "-m", "after the ship")
	tip := testkit.Git(t, r.tree, "rev-parse", "HEAD")
	code, out := horde(t, "done", r.task)
	why := "kept branch " + r.branch + ": " + tip + " is not proven to be in " + r.head
	if code != 1 || !strings.Contains(out, why) || lastOf(out) != "done: left branch "+r.branch || !r.hasBranch() || r.hasTree() {
		t.Errorf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
	}
}

func TestShipKeepUsage(t *testing.T) {
	for _, args := range [][]string{
		{"--keep", "--no-task", "5"}, {"--no-task", "--keep", "5"}, {"--no-task", "5", "--keep"},
		{"T1", "--keep", "5"}, {"T1", "5", "--keep"}, {"--keep", "--keep", "5"}, {"--keep", "5"},
		{"--keep=1", "T1", "5"}, {"--keep=1", "5"}, {"-keep", "T1", "5"}, {"-keep", "5"}, {"T1", "x"}, {"--keep", "T1", "x"},
	} {
		code, out := horde(t, append([]string{"ship"}, args...)...)
		if code != 64 || !strings.Contains(out, ship.ShipUsage) {
			t.Errorf("%v: %d %s", args, code, out)
		}
	}
}

func TestShipLastLineStaysDoneWhenCleanupLeavesSomething(t *testing.T) {
	r := newDoneRig(t)
	testkit.Write(t, filepath.Join(r.tree, "new.txt"), "n\n")
	code, out, errs := r.ship(`printf 'DONE\nmore\nDONE'`)
	if code != 0 || !strings.HasPrefix(out, "DONE\nmore\n") || !strings.Contains(out, "done: left everything") || !strings.HasSuffix(out, "\nDONE") {
		t.Errorf("%d %q %s", code, out, errs)
	}
	r.untouched("ship with a dirty tree", out)
}

func TestShipWithoutARecordPrintsNoDone(t *testing.T) {
	r := newDoneRig(t)
	if err := os.Mkdir(filepath.Join(r.task, "ship.json"), 0o755); err != nil { // the record cannot be written over it
		t.Fatal(err)
	}
	code, out, errs := r.ship("echo merged; echo DONE")
	if code != 1 || out != "merged\n" || !strings.Contains(errs, "cannot write") {
		t.Errorf("%d %q %s", code, out, errs)
	}
	r.untouched("no ship record", out)
}

func TestFailedShipDoesNotCleanUp(t *testing.T) {
	r := newDoneRig(t)
	code, out, _ := r.ship("echo merged; echo DONE; exit 3")
	if code != 3 || out != "merged\n" {
		t.Errorf("%d %q", code, out)
	}
	r.untouched("failed ship", out)
}

// A branch cut from a feature base and merged on through the default branch: the server's HEAD proves it, or
// origin/main when HEAD names nothing; merged into neither, both refs are named; the base alone proves it silently.
func TestDoneProvesThroughTheDefaultBranch(t *testing.T) {
	cases := []struct {
		name, def, into string // def: origin's HEAD branch ("" = names nothing); into: the origin branch that gets the commits
		later           bool   // a commit after the stop check: tip != head
		partial         bool   // only the recorded head reaches into, not the later tip
		proof           string // "" = kept
	}{
		{"origin HEAD is dev", "dev", "dev", false, false, "origin/dev"},
		{"origin HEAD names nothing, origin/main", "", "main", false, false, "origin/main"},
		{"merged into neither", "dev", "", false, false, ""},
		{"base proves alone", "dev", "feat", false, false, "silent"},
		{"later commit proven by the default branch", "dev", "dev", true, false, "origin/dev"},
		{"later commit missing from the default branch", "dev", "dev", true, true, ""},
		{"unusable base falls through", "dev", "dev", false, false, "origin/dev"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newDoneRig(t)
			origin := filepath.Join(t.TempDir(), "origin.git")
			testkit.Git(t, r.main, "init", "-q", "--bare", origin)
			testkit.Git(t, r.main, "remote", "add", "origin", origin)
			testkit.Git(t, r.main, "branch", "feat")
			testkit.Git(t, r.main, "branch", "dev")
			testkit.Git(t, r.main, "push", "-q", "origin", "feat", "dev", "main")
			// the HEAD of the server decides what a fetch (git 2.48+) sets as origin/HEAD: a missing branch sets nothing
			head := c.def
			if head == "" {
				head = "nope"
			}
			testkit.Git(t, origin, "symbolic-ref", "HEAD", "refs/heads/"+head)
			testkit.Git(t, r.main, "fetch", "-q", "origin")
			testkit.Git(t, r.main, "update-ref", "-d", "refs/remotes/origin/HEAD") // works on every git version, set or not
			if c.def != "" {
				testkit.Git(t, r.main, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main") // stale: the server says c.def
			}
			if c.partial {
				testkit.Git(t, r.main, "push", "-q", "origin", r.branch+":refs/heads/merged")
				testkit.Git(t, origin, "update-ref", "refs/heads/"+c.into, r.head)
			}
			if c.later {
				testkit.Git(t, r.tree, "commit", "-q", "--allow-empty", "-m", "later")
			}
			testkit.Git(t, r.main, "push", "-q", "-f", "origin", r.branch+":refs/heads/merged")
			if c.into != "" && !c.partial {
				testkit.Git(t, origin, "update-ref", "refs/heads/"+c.into, testkit.Git(t, r.tree, "rev-parse", "HEAD"))
			}
			base := "feat"
			if strings.HasPrefix(c.name, "unusable") {
				base = "a:b"
			}
			r.brief(base, "session")
			code, out := horde(t, "done", r.task)
			switch c.proof {
			case "":
				if code != 1 || !r.hasBranch() || (!c.partial && !strings.Contains(out, "origin/feat")) || !strings.Contains(out, "origin/dev") && !strings.Contains(out, "origin/"+c.def) {
					t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
				}
			case "silent":
				if code != 0 || r.hasBranch() || strings.Contains(out, "proven through") {
					t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
				}
			default:
				if code != 0 || r.hasBranch() || !strings.Contains(out, "proven through "+c.proof) {
					t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
				}
			}
		})
	}
}

// No Base: value: the default branch resolves through the one resolver, also when a local branch origin/dev exists
// (symbolic-ref --short would then print remotes/origin/dev).
func TestDoneWithoutBaseUsesTheDefaultBranchResolver(t *testing.T) {
	r := newDoneRig(t)
	origin := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, r.main, "init", "-q", "--bare", origin)
	testkit.Git(t, r.main, "remote", "add", "origin", origin)
	testkit.Git(t, r.main, "branch", "dev")
	testkit.Git(t, r.main, "push", "-q", "origin", "dev", r.branch+":refs/heads/merged")
	testkit.Git(t, origin, "update-ref", "refs/heads/dev", r.head)
	testkit.Git(t, origin, "symbolic-ref", "HEAD", "refs/heads/dev")
	testkit.Git(t, r.main, "fetch", "-q", "origin")
	testkit.Git(t, r.main, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/dev")
	testkit.Git(t, r.main, "branch", "origin/dev") // a local branch with the ambiguous name
	s := testkit.Read(t, filepath.Join(r.task, "brief.md"))
	testkit.Write(t, filepath.Join(r.task, "brief.md"), strings.Replace(s, "Base: main @ "+r.start, "", 1))
	code, out := horde(t, "done", r.task)
	if code != 0 || r.hasBranch() || strings.Contains(out, "proven through") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

func TestDoneNamesRecordsStillCallingItOpenOnlyWithAProvenMerge(t *testing.T) {
	noBranch := func(r *doneRig) {
		testkit.Git(r.t, r.main, "worktree", "remove", r.tree)
		testkit.Git(r.t, r.main, "branch", "-D", r.branch)
	}
	for name, c := range map[string]struct {
		record, state string
		named         bool
		before        func(r *doneRig)
	}{
		"recorded as shipped":                  {`{"pr":7,"ok":true}`, "MERGED", true, nil},
		"failed ship, merge proven":            {`{"pr":7,"ok":false}`, "MERGED", true, nil},
		"failed ship, merge not proven":        {`{"pr":7,"ok":false}`, "OPEN", false, nil},
		"recorded, pull request still open":    {`{"pr":7,"ok":true}`, "OPEN", false, nil},
		"recorded by done after its own proof": {`{"command":"horde done","pr":7,"ok":true}`, "OPEN", true, nil},
		"recorded, branch already gone":        {`{"pr":7,"ok":true}`, "OPEN", true, noBranch},
		"not recorded, branch already gone":    {`{"pr":7,"ok":false}`, "OPEN", false, noBranch},
		"proven, the branch cannot be deleted": {`{"pr":7,"ok":false}`, "MERGED", true, func(r *doneRig) {
			testkit.Write(r.t, filepath.Join(r.main, ".git", "refs", "heads", "feature", "task", "T1.lock"), "")
		}},
		"recorded, tree and branch ref gone, still listed": {`{"pr":7,"ok":true}`, "OPEN", true, func(r *doneRig) {
			if err := os.RemoveAll(r.tree); err != nil {
				r.t.Fatal(err)
			}
			testkit.Git(r.t, r.main, "update-ref", "-d", "refs/heads/"+r.branch)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			r := newDoneRig(t)
			note := memoryNote(t, r.main, "note.md", "pr:#7 is unresolved\n")
			testkit.Write(t, filepath.Join(r.task, "ship.json"), strings.Replace(c.record, "}", fmt.Sprintf(`,"pr_head":%q}`, r.head), 1))
			t.Setenv("FAKE_STATE", c.state)
			if c.before != nil {
				c.before(r)
			}
			_, out := horde(t, "done", r.task)
			want := 0
			if c.named {
				want = 1
			}
			if strings.Count(out, openHeader+"  "+note+":1: pr:#7 is unresolved\n") != want {
				t.Errorf("want %d:\n%s", want, out)
			}
		})
	}
	// horde watch runs done's cleanup too, and nobody reads its output
	t.Run("watch", func(t *testing.T) {
		t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
		r := newDoneRig(t)
		memoryNote(t, r.main, "note.md", "pr:#7 is unresolved\n")
		r.shipped(7)
		var out strings.Builder
		if _, clean := ship.CleanupIfMerged(r.task, &out); !clean || strings.Contains(out.String(), "still called open") {
			t.Errorf("%v\n%s", clean, out.String())
		}
	})
}
