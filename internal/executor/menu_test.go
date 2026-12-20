package executor

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// newMenuCmdRig is the send menu rig with a fake tmux that serves pane.txt to capture-pane, logs every call to
// tmux.log and, on send-keys, swaps in after-key.json as agent-deck's profile row when one exists.
func newMenuCmdRig(t *testing.T, tool, substate, since string) *menuRig {
	t.Helper()
	r := newMenuRigFor(t, tool, "opus", substate, since)
	testkit.Executable(t, filepath.Join(filepath.Dir(r.fake), "bin", "tmux"), `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE/tmux.log"
[ "$1" = -u ] && shift
case "$1" in
has-session) exit 0 ;;
capture-pane) cat "$FAKE/pane.txt" ;;
send-keys) [ -f "$FAKE/after-key.json" ] && cp "$FAKE/after-key.json" "$FAKE/profile.json"; exit 0 ;;
*) exit 2 ;;
esac
`)
	testkit.Write(t, filepath.Join(r.fake, "pane.txt"), "How is Claude doing this session?\n  1: Bad\n  2: Fine\n  3: Good\n  0: Dismiss\n\n\n")
	// the rig's main checkout is registered, as horde init does
	mainDir, _ := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(filepath.Dir(r.taskDir))))
	home := filepath.Join(filepath.Dir(r.fake), "horde-home")
	t.Setenv("HORDE_HOME", home)
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(home, "repos"), mainDir+"\n")
	every, limit := MenuPollEvery, MenuPollLimit
	MenuPollEvery, MenuPollLimit = time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { MenuPollEvery, MenuPollLimit = every, limit })
	return r
}

func (r *menuRig) menu(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := RunMenu(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func (r *menuRig) tmuxLog() string {
	b, _ := os.ReadFile(filepath.Join(r.fake, "tmux.log"))
	return string(b)
}

// afterKey makes the next send-keys leave agent-deck's row with this substate and waiting_since.
func (r *menuRig) afterKey(substate, since string) {
	row := testkit.Read(r.t, filepath.Join(r.fake, "profile.json"))
	row = regexp.MustCompile(`"substate":"[^"]*"`).ReplaceAllLiteralString(row, fmt.Sprintf(`"substate":%q`, substate))
	row = regexp.MustCompile(`"waiting_since":"[^"]*"`).ReplaceAllLiteralString(row, fmt.Sprintf(`"waiting_since":%q`, since))
	testkit.Write(r.t, filepath.Join(r.fake, "after-key.json"), row)
}

// show runs horde menu without an option, as a lead does before a pick.
func (r *menuRig) show() {
	r.t.Helper()
	if code, _, errOut := r.menu(r.taskDir); code != 0 {
		r.t.Fatalf("show: exit %d: %q", code, errOut)
	}
}

func paneSum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

const menuSince = "2026-12-10T12:00:00Z"

// Show prints the visible pane (last 40 lines) and waiting_since, types nothing and records a row.
func TestMenuShow(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	var long strings.Builder
	for i := 1; i <= 50; i++ {
		fmt.Fprintf(&long, "line %02d\n", i)
	}
	testkit.Write(t, filepath.Join(r.fake, "pane.txt"), long.String()+"\n\n")
	code, out, errOut := r.menu(r.taskDir)
	if code != 0 {
		t.Fatalf("exit %d: %q", code, errOut)
	}
	if !strings.Contains(out, "line 11\n") || !strings.Contains(out, "line 50\n") || strings.Contains(out, "line 10\n") {
		t.Errorf("not the last 40 lines: %q", out)
	}
	if !strings.Contains(out, "waiting since "+menuSince) {
		t.Errorf("no waiting_since: %q", out)
	}
	if strings.Contains(r.tmuxLog(), "send-keys") {
		t.Errorf("show typed a key: %q", r.tmuxLog())
	}
	if !strings.Contains(r.tmuxLog(), "capture-pane -p -t =tm-1:") {
		t.Errorf("tmux calls %q", r.tmuxLog())
	}
	row := r.lastRow()
	var shown strings.Builder
	for i := 11; i <= 50; i++ {
		fmt.Fprintf(&shown, "line %02d\n", i)
	}
	if row.Kind != "menu" || row.Key != "" || row.Result != "shown" || row.PaneSHA != paneSum(shown.String()) {
		t.Errorf("row %+v", row)
	}
}

// --pick 2 sends exactly the one key 2 and reports answered once the substate clears.
func TestMenuPickAnswered(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	r.afterKey("", "")
	r.show()
	code, out, errOut := r.menu(r.taskDir, "--pick", "2")
	if code != 0 || !strings.Contains(out, "menu: answered (2)") {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
	if n := strings.Count(r.tmuxLog(), "send-keys"); n != 1 || !strings.Contains(r.tmuxLog(), "send-keys -t =tm-1: 2\n") {
		t.Errorf("send-keys x%d: %q", n, r.tmuxLog())
	}
	if r.sent() {
		t.Error("agent-deck received a send")
	}
	if row := r.lastRow(); row.Kind != "menu" || row.Key != "2" || row.Result != "answered" || row.PaneSHA == "" {
		t.Errorf("row %+v", row)
	}
}

// A changed waiting_since is a new wait: the menu that was shown is answered.
func TestMenuPickNewWait(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	r.afterKey("interactive-menu", "2026-12-10T12:09:00Z")
	r.show()
	if code, out, errOut := r.menu(r.taskDir, "--pick", "1"); code != 0 || !strings.Contains(out, "menu: answered (1)") {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
}

// --escape sends Escape.
func TestMenuEscape(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	r.afterKey("", "")
	r.show()
	if code, out, errOut := r.menu(r.taskDir, "--escape"); code != 0 || !strings.Contains(out, "menu: answered (Escape)") {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
	if !strings.Contains(r.tmuxLog(), "send-keys -t =tm-1: Escape\n") || strings.Count(r.tmuxLog(), "send-keys") != 1 {
		t.Errorf("tmux calls %q", r.tmuxLog())
	}
}

// A menu still open after the key: exit 1 naming the pane's last line, and never a second key.
func TestMenuStillOpen(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	r.show()
	code, _, errOut := r.menu(r.taskDir, "--pick", "3")
	if code != 1 || !strings.Contains(errOut, "menu: still open after 3") || !strings.Contains(errOut, "0: Dismiss") {
		t.Fatalf("exit %d: %q", code, errOut)
	}
	if n := strings.Count(r.tmuxLog(), "send-keys"); n != 1 {
		t.Errorf("send-keys x%d", n)
	}
	if row := r.lastRow(); row.Key != "3" || !strings.HasPrefix(row.Result, "still open") {
		t.Errorf("row %+v", row)
	}
}

// No open menu: refused before any tmux call that reads or types, with a row.
func TestMenuNoMenu(t *testing.T) {
	for _, args := range [][]string{{}, {"--pick", "1"}, {"--escape"}} {
		r := newMenuCmdRig(t, "claude", "", "")
		code, _, errOut := r.menu(append([]string{r.taskDir}, args...)...)
		if code != 1 || !strings.Contains(errOut, "menu: no open menu in MN-1") {
			t.Fatalf("%v: exit %d: %q", args, code, errOut)
		}
		if strings.Contains(r.tmuxLog(), "send-keys") || strings.Contains(r.tmuxLog(), "capture-pane") {
			t.Errorf("%v: tmux calls %q", args, r.tmuxLog())
		}
		if row := r.lastRow(); row.Kind != "menu" || !strings.HasPrefix(row.Result, "refused") {
			t.Errorf("%v: row %+v", args, row)
		}
	}
}

// Only the task's session-mode Claude executor is answered: never the caller's own session (a lead or the beck), a
// subagent task's (the lead's) session or another harness.
func TestMenuRefusesNonExecutor(t *testing.T) {
	cases := map[string]func(r *menuRig){
		"own session": func(r *menuRig) { t.Setenv("AGENTDECK_INSTANCE_ID", "sess-1") },
		"subagent mode": func(r *menuRig) {
			b := filepath.Join(r.taskDir, "brief.md")
			testkit.Write(t, b, strings.Replace(testkit.Read(t, b), "Mode: session", "Mode: subagent", 1))
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
			setup(r)
			code, _, errOut := r.menu(r.taskDir, "--pick", "1")
			if code != 1 || !strings.Contains(errOut, "menu: refused") {
				t.Fatalf("exit %d: %q", code, errOut)
			}
			if strings.Contains(r.tmuxLog(), "send-keys") {
				t.Errorf("tmux calls %q", r.tmuxLog())
			}
			if row := r.lastRow(); row.Kind != "menu" || !strings.HasPrefix(row.Result, "refused") {
				t.Errorf("row %+v", row)
			}
		})
	}
	t.Run("codex", func(t *testing.T) {
		r := newMenuCmdRig(t, "codex", "interactive-menu", menuSince)
		if code, _, errOut := r.menu(r.taskDir, "--pick", "1"); code != 1 || !strings.Contains(errOut, "not claude") {
			t.Fatalf("exit %d: %q", code, errOut)
		}
		if strings.Contains(r.tmuxLog(), "send-keys") {
			t.Errorf("tmux calls %q", r.tmuxLog())
		}
	})
}

// One digit 0-9 or Escape, nothing else.
func TestMenuUsage(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	for _, args := range [][]string{{}, {r.taskDir, "--pick"}, {r.taskDir, "--pick", "-1"}, {r.taskDir, "--pick", "10"},
		{r.taskDir, "--pick", "x"}, {r.taskDir, "--pick", "1", "--escape"}, {r.taskDir, "--enter"}, {"--escape"}} {
		if code, _, _ := r.menu(args...); code != 64 {
			t.Errorf("%q: exit %d", args, code)
		}
	}
	if strings.Contains(r.tmuxLog(), "send-keys") {
		t.Errorf("tmux calls %q", r.tmuxLog())
	}
}

// A pick goes only to the pane last shown: no show yet, or a pane that changed since, is shown instead and refused
// without a key; the pick after that show lands.
func TestMenuPickNeedsTheShownPane(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	r.afterKey("", "")
	code, out, errOut := r.menu(r.taskDir, "--pick", "1")
	if code != 1 || !strings.Contains(out, "2: Fine") || !strings.Contains(errOut, "differs from the last one shown") {
		t.Fatalf("no show: exit %d: %q %q", code, out, errOut)
	}
	if strings.Contains(r.tmuxLog(), "send-keys") {
		t.Fatalf("a key without a show: %q", r.tmuxLog())
	}
	if row := r.lastRow(); row.Key != "1" || !strings.HasPrefix(row.Result, "shown (pick refused") || row.PaneSHA == "" {
		t.Errorf("row %+v", row)
	}
	testkit.Write(t, filepath.Join(r.fake, "pane.txt"), "Allow this command?\n  1: Yes\n  2: No\n")
	if code, _, errOut := r.menu(r.taskDir, "--pick", "1"); code != 1 || !strings.Contains(errOut, "differs") || strings.Contains(r.tmuxLog(), "send-keys") {
		t.Fatalf("changed pane: exit %d: %q %q", code, errOut, r.tmuxLog())
	}
	if code, out, errOut := r.menu(r.taskDir, "--pick", "1"); code != 0 || !strings.Contains(out, "menu: answered (1)") {
		t.Fatalf("pick after its show: exit %d: %q %q", code, out, errOut)
	}
}

// A cached (not live) or stopped row is not trusted: no key goes to it, and a cached row after the key proves nothing.
func TestMenuNeedsLiveRow(t *testing.T) {
	for name, repl := range map[string][2]string{"cached": {`"status_source":"live"`, `"status_source":"cached"`}, "stopped": {`"status":"waiting"`, `"status":"stopped"`}} {
		t.Run(name, func(t *testing.T) {
			r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
			p := filepath.Join(r.fake, "profile.json")
			testkit.Write(t, p, strings.Replace(testkit.Read(t, p), repl[0], repl[1], 1))
			code, _, errOut := r.menu(r.taskDir, "--pick", "1")
			if code != 1 || !strings.Contains(errOut, "is not live") || strings.Contains(r.tmuxLog(), "send-keys") {
				t.Fatalf("exit %d: %q %q", code, errOut, r.tmuxLog())
			}
		})
	}
	t.Run("cached after the key", func(t *testing.T) {
		r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
		r.afterKey("", "")
		a := filepath.Join(r.fake, "after-key.json")
		testkit.Write(t, a, strings.Replace(testkit.Read(t, a), `"status_source":"live"`, `"status_source":"cached"`, 1))
		r.show()
		if code, _, errOut := r.menu(r.taskDir, "--pick", "1"); code != 1 || !strings.Contains(errOut, "still open after 1") {
			t.Fatalf("exit %d: %q", code, errOut)
		}
	})
}

// A usage error on a task that resolves is a row too.
func TestMenuUsageRow(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	if code, _, _ := r.menu(r.taskDir, "--pick", "10"); code != 64 {
		t.Fatalf("exit %d", code)
	}
	if row := r.lastRow(); row.Kind != "menu" || row.Result != "refused: usage: --pick 10" {
		t.Errorf("row %+v", row)
	}
}

// The caller's own session in the executor's tree (a lead or beck working there) is never the one answered.
func TestMenuCallerInExecutorTree(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	all := filepath.Join(r.fake, "all.json")
	var rows []map[string]string
	if err := json.Unmarshal([]byte(testkit.Read(t, all)), &rows); err != nil {
		t.Fatal(err)
	}
	rows = append(rows, map[string]string{"id": "lead-session", "title": "lead", "path": rows[0]["path"], "profile": "personal"})
	// a stop check naming the tree, so the executor is found by title and the shared-tree guard itself refuses
	testkit.Write(t, filepath.Join(r.taskDir, "stop-check.json"), fmt.Sprintf(`{"ok":true,"tree":%q,"session":""}`, rows[0]["path"]))
	b, _ := json.Marshal(rows)
	testkit.Write(t, all, string(b))
	for _, args := range [][]string{{r.taskDir}, {r.taskDir, "--pick", "1"}} { // show first, then the pick
		code, _, errOut := r.menu(args...)
		if code != 1 || !strings.Contains(errOut, "lead-session (lead) also uses") || strings.Contains(r.tmuxLog(), "send-keys") {
			t.Fatalf("%v: exit %d: %q %q", args, code, errOut, r.tmuxLog())
		}
		if row := r.lastRow(); !strings.HasPrefix(row.Result, "refused: ") || !strings.Contains(row.Result, "also uses") {
			t.Errorf("%v: row %+v", args, row)
		}
	}
}

// A brief copied into the main checkout outside .horde/tasks is no task: refused as such, and no row is written there,
// a usage error included.
func TestMenuForgedTaskDir(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	mainDir := filepath.Dir(filepath.Dir(filepath.Dir(r.taskDir)))
	forged := filepath.Join(mainDir, "docs", "MN-1")
	if err := os.MkdirAll(forged, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(forged, "brief.md"), testkit.Read(t, filepath.Join(r.taskDir, "brief.md")))
	code, _, errOut := r.menu(forged, "--pick", "1")
	if code != 1 || !strings.Contains(errOut, "not a task directory") || strings.Contains(r.tmuxLog(), "send-keys") {
		t.Fatalf("exit %d: %q %q", code, errOut, r.tmuxLog())
	}
	if code, _, _ := r.menu(forged, "--pick", "10"); code != 64 {
		t.Fatalf("usage: exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(forged, "sends.jsonl")); !os.IsNotExist(err) {
		t.Errorf("sends.jsonl written: %v", err)
	}
}

// A stop-check.json naming a tree other than the task branch's worktree (a lead's checkout) reaches no session there.
func TestMenuTreeNotTaskWorktree(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	mainDir := filepath.Dir(filepath.Dir(filepath.Dir(r.taskDir)))
	other := filepath.Join(t.TempDir(), "other")
	testkit.Git(t, mainDir, "worktree", "add", "-b", "lead-branch", other, "HEAD")
	other, _ = filepath.EvalSymlinks(other)
	testkit.Write(t, filepath.Join(r.fake, "all.json"), fmt.Sprintf(`[{"id":"sess-1","title":"MN-1","path":%q,"profile":"personal"}]`, other))
	testkit.Write(t, filepath.Join(r.taskDir, "stop-check.json"), fmt.Sprintf(`{"ok":true,"tree":%q,"session":""}`, other))
	code, _, errOut := r.menu(r.taskDir, "--pick", "1")
	if code != 1 || !strings.Contains(errOut, "not the task branch's worktree") || strings.Contains(r.tmuxLog(), "send-keys") {
		t.Fatalf("exit %d: %q %q", code, errOut, r.tmuxLog())
	}
	if row := r.lastRow(); row.Kind != "menu" || !strings.HasPrefix(row.Result, "refused: ") || !strings.Contains(row.Result, "not the task branch's worktree") {
		t.Errorf("row %+v", row)
	}
}

// A symlinked sends.jsonl is not followed: its target stays as it was.
func TestMenuSymlinkedSendsNotFollowed(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	target := filepath.Join(r.fake, "code.go")
	testkit.Write(t, target, "package x\n")
	if err := os.Symlink(target, filepath.Join(r.taskDir, "sends.jsonl")); err != nil {
		t.Fatal(err)
	}
	_, _, errOut := r.menu(r.taskDir)
	if !strings.Contains(errOut, "sends.jsonl not written") || testkit.Read(t, target) != "package x\n" {
		t.Fatalf("stderr %q, target %q", errOut, testkit.Read(t, target))
	}
}

// --pick 0 (the feedback survey's Dismiss) is one key "0", like any other digit.
func TestMenuPickZero(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	r.afterKey("", "")
	r.show()
	if code, out, errOut := r.menu(r.taskDir, "--pick", "0"); code != 0 || !strings.Contains(out, "menu: answered (0)") {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
	if n := strings.Count(r.tmuxLog(), "send-keys"); n != 1 || !strings.Contains(r.tmuxLog(), "send-keys -t =tm-1: 0\n") {
		t.Errorf("send-keys x%d: %q", n, r.tmuxLog())
	}
	if row := r.lastRow(); row.Key != "0" || row.Result != "answered" {
		t.Errorf("row %+v", row)
	}
}

// security: task/<ID> checked out in the main checkout (where the leads sit) is refused.
func TestMenuTaskBranchInMainCheckout(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	mainDir := filepath.Dir(filepath.Dir(filepath.Dir(r.taskDir)))
	var rows []map[string]string
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(r.fake, "all.json"))), &rows); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, mainDir, "worktree", "remove", "--force", rows[0]["path"])
	testkit.Git(t, mainDir, "checkout", "-q", "feature/task/MN-1")
	realMain, _ := filepath.EvalSymlinks(mainDir)
	testkit.Write(t, filepath.Join(r.fake, "all.json"), fmt.Sprintf(`[{"id":"sess-1","title":"MN-1","path":%q,"profile":"personal"}]`, realMain))
	code, _, errOut := r.menu(r.taskDir, "--pick", "1")
	if code != 1 || !strings.Contains(errOut, "checked out in the main checkout") || strings.Contains(r.tmuxLog(), "send-keys") {
		t.Fatalf("exit %d: %q %q", code, errOut, r.tmuxLog())
	}
	if row := r.lastRow(); row.Kind != "menu" || !strings.HasPrefix(row.Result, "refused: ") || !strings.Contains(row.Result, "checked out in the main checkout") {
		t.Errorf("row %+v", row)
	}
}

// security: a worktree path that is a symlink (the directory moved and a link left in its place) is refused, and so
// is a stop-check.json tree that names the worktree by another spelling.
func TestMenuSymlinkedWorktree(t *testing.T) {
	t.Run("symlinked worktree", func(t *testing.T) {
		r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
		var rows []map[string]string
		if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(r.fake, "all.json"))), &rows); err != nil {
			t.Fatal(err)
		}
		wt := rows[0]["path"]
		if err := os.Rename(wt, wt+"-real"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(wt+"-real", wt); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := r.menu(r.taskDir, "--pick", "1")
		if code != 1 || !strings.Contains(errOut, "is not its own real path") || strings.Contains(r.tmuxLog(), "send-keys") {
			t.Fatalf("exit %d: %q %q", code, errOut, r.tmuxLog())
		}
		if row := r.lastRow(); row.Kind != "menu" || !strings.HasPrefix(row.Result, "refused: ") || !strings.Contains(row.Result, "is not its own real path") {
			t.Errorf("row %+v", row)
		}
	})
	t.Run("stop-check tree by another spelling", func(t *testing.T) {
		r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
		var rows []map[string]string
		if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(r.fake, "all.json"))), &rows); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(rows[0]["path"], link); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(r.taskDir, "stop-check.json"), fmt.Sprintf(`{"ok":true,"tree":%q,"session":""}`, link))
		code, _, errOut := r.menu(r.taskDir, "--pick", "1")
		if code != 1 || !strings.Contains(errOut, "is not the task branch's worktree") || strings.Contains(r.tmuxLog(), "send-keys") {
			t.Fatalf("exit %d: %q %q", code, errOut, r.tmuxLog())
		}
		if row := r.lastRow(); row.Kind != "menu" || !strings.HasPrefix(row.Result, "refused: ") || !strings.Contains(row.Result, "is not the task branch's worktree") {
			t.Errorf("row %+v", row)
		}
	})
}

// security: a repository nobody registered (a beck can git init one) whose task worktree entry names another checkout
// is refused by the registry, before every other check; the registered rig still answers.
func TestMenuUnregisteredRepo(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	x := filepath.Join(t.TempDir(), "x")
	testkit.Git(t, filepath.Dir(x), "init", "-q", "-b", "main", x)
	x, _ = filepath.EvalSymlinks(x)
	testkit.Git(t, x, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "init")
	testkit.Git(t, x, "worktree", "add", "-q", "-b", "feature/task/MN-1", filepath.Join(filepath.Dir(x), "x-wt"), "HEAD")
	other, _ := filepath.EvalSymlinks(t.TempDir()) // the checkout the forged entry names
	testkit.Write(t, filepath.Join(x, ".git", "worktrees", "x-wt", "gitdir"), filepath.Join(other, ".git")+"\n")
	task := filepath.Join(x, ".horde", "tasks", "MN-1")
	if err := os.MkdirAll(task, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(task, "brief.md"), testkit.Read(t, filepath.Join(r.taskDir, "brief.md")))
	saved := testkit.Read(t, filepath.Join(r.fake, "all.json"))
	testkit.Write(t, filepath.Join(r.fake, "all.json"), fmt.Sprintf(`[{"id":"sess-1","title":"MN-1","path":%q,"profile":"personal"}]`, other))
	code, _, errOut := r.menu(task, "--pick", "1")
	if want := "menu: refused: " + x + " is not a repository registered by horde init"; code != 1 || !strings.Contains(errOut, want) {
		t.Fatalf("exit %d: %q, want %q", code, errOut, want)
	}
	if strings.Contains(r.tmuxLog(), "send-keys") {
		t.Fatalf("tmux calls %q", r.tmuxLog())
	}
	if _, err := os.Stat(filepath.Join(task, "sends.jsonl")); !os.IsNotExist(err) {
		t.Errorf("sends.jsonl written: %v", err)
	}
	testkit.Write(t, filepath.Join(r.fake, "all.json"), saved)
	r.afterKey("", "")
	r.show()
	if code, out, errOut := r.menu(r.taskDir, "--pick", "1"); code != 0 || !strings.Contains(out, "menu: answered (1)") {
		t.Fatalf("registered rig: exit %d: %q %q", code, out, errOut)
	}
}

// security: git's worktree list is not trusted alone. A worktrees/<name>/gitdir rewritten to name another checkout,
// or a worktree's .git file rewritten to another worktree's admin dir, is refused by the tree's own git answers
// (common dir, HEAD), before any row.
func TestMenuTreeDisagreesWithList(t *testing.T) {
	setup := func(t *testing.T) (r *menuRig, mainDir, wt string) {
		r = newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
		var rows []map[string]string
		if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(r.fake, "all.json"))), &rows); err != nil {
			t.Fatal(err)
		}
		mainDir, _ = filepath.EvalSymlinks(filepath.Dir(filepath.Dir(filepath.Dir(r.taskDir))))
		return r, mainDir, rows[0]["path"]
	}
	check := func(t *testing.T, r *menuRig, want string) {
		t.Helper()
		code, _, errOut := r.menu(r.taskDir, "--pick", "1")
		if code != 1 || !strings.Contains(errOut, "menu: refused: ") || !strings.Contains(errOut, want) || strings.Contains(r.tmuxLog(), "send-keys") {
			t.Fatalf("exit %d: %q (want %q) %q", code, errOut, want, r.tmuxLog())
		}
		if _, err := os.Stat(filepath.Join(r.taskDir, "sends.jsonl")); !os.IsNotExist(err) {
			t.Errorf("a row was written: %v", err)
		}
	}
	t.Run("gitdir names another checkout", func(t *testing.T) {
		r, mainDir, wt := setup(t)
		other := filepath.Join(t.TempDir(), "other")
		testkit.Git(t, filepath.Dir(other), "init", "-q", "-b", "feature/task/MN-1", other)
		other, _ = filepath.EvalSymlinks(other)
		testkit.Write(t, filepath.Join(mainDir, ".git", "worktrees", filepath.Base(wt), "gitdir"), filepath.Join(other, ".git")+"\n")
		testkit.Write(t, filepath.Join(r.fake, "all.json"), fmt.Sprintf(`[{"id":"sess-1","title":"MN-1","path":%q,"profile":"personal"}]`, other))
		check(t, r, "not to the task's repository")
	})
	t.Run(".git file names another worktree", func(t *testing.T) {
		r, mainDir, wt := setup(t)
		wt2 := filepath.Join(t.TempDir(), "wt2")
		testkit.Git(t, mainDir, "worktree", "add", "-q", "-b", "lead-branch", wt2, "HEAD")
		testkit.Write(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(mainDir, ".git", "worktrees", "wt2")+"\n")
		check(t, r, "has HEAD refs/heads/lead-branch, not refs/heads/feature/task/MN-1")
	})
}

// The older refusals of the executor lookup are rows: no task worktree, a stop-check.json that cannot be read.
func TestMenuLookupRefusalsAreRows(t *testing.T) {
	t.Run("no task worktree", func(t *testing.T) {
		r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
		removeTaskWorktree(t, r)
		code, _, errOut := r.menu(r.taskDir, "--pick", "1")
		if code != 1 || !strings.Contains(errOut, "menu: refused: ") || strings.Contains(r.tmuxLog(), "send-keys") {
			t.Fatalf("exit %d: %q", code, errOut)
		}
		if row := r.lastRow(); row.Kind != "menu" || !strings.HasPrefix(row.Result, "refused: the executor's session cannot be found") {
			t.Errorf("row %+v", row)
		}
	})
	t.Run("bad stop-check.json", func(t *testing.T) {
		r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
		testkit.Write(t, filepath.Join(r.taskDir, "stop-check.json"), "{")
		code, _, errOut := r.menu(r.taskDir, "--pick", "1")
		if code != 1 || !strings.Contains(errOut, "stop-check.json names no executor tree") || strings.Contains(r.tmuxLog(), "send-keys") {
			t.Fatalf("exit %d: %q", code, errOut)
		}
		if row := r.lastRow(); row.Kind != "menu" || !strings.HasPrefix(row.Result, "refused: ") || !strings.Contains(row.Result, "stop-check.json names no executor tree") {
			t.Errorf("row %+v", row)
		}
	})
}

// A subagent task has no task worktree: the Mode check comes first and is a row.
func TestMenuSubagentWithoutWorktree(t *testing.T) {
	r := newMenuCmdRig(t, "claude", "interactive-menu", menuSince)
	removeTaskWorktree(t, r)
	b := filepath.Join(r.taskDir, "brief.md")
	testkit.Write(t, b, strings.Replace(testkit.Read(t, b), "Mode: session", "Mode: subagent", 1))
	code, _, errOut := r.menu(r.taskDir, "--pick", "1")
	if code != 1 || !strings.Contains(errOut, "the brief's Mode is not session") {
		t.Fatalf("exit %d: %q", code, errOut)
	}
	if row := r.lastRow(); row.Kind != "menu" || !strings.HasPrefix(row.Result, "refused: ") || !strings.Contains(row.Result, "the brief's Mode is not session") {
		t.Errorf("row %+v", row)
	}
}

func removeTaskWorktree(t *testing.T, r *menuRig) {
	t.Helper()
	var rows []map[string]string
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(r.fake, "all.json"))), &rows); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, filepath.Dir(filepath.Dir(filepath.Dir(r.taskDir))), "worktree", "remove", "--force", rows[0]["path"])
}
