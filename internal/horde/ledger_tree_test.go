package horde

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// treeLine is a ledger row for "go test ./..." run in tree; tree "" writes a row without the field (old binary).
func treeLine(t *testing.T, ok bool, tree string) string {
	t.Helper()
	m := map[string]any{"ts": time.Now().Format(time.RFC3339Nano), "ok": ok, "cmd": "go test ./..."}
	if tree != "" {
		m["tree"] = tree
	}
	b, _ := json.Marshal(m)
	return string(b) + "\n"
}

// checkIn runs the executor's self-check of tree (--fresh) against one shared session ledger.
func checkIn(t *testing.T, tree string, rows ...string) (int, string) {
	t.Helper()
	_, taskDir := testkit.TaskFixture(t)
	writeReport(t, taskDir, goodReport())
	return horde(t, "report", "check", taskDir, "--ledger", ledgerFile(t, rows...), "--fresh", tree)
}

func twoTrees(t *testing.T) (a, b string) {
	t.Helper()
	return testkit.Repo(t) // a main checkout and a worktree of it: two trees
}

func treeCommandLine(t *testing.T, tree, cmd string) string {
	t.Helper()
	m := map[string]any{"ts": time.Now().Format(time.RFC3339Nano), "ok": true, "cmd": cmd}
	if tree != "" {
		m["tree"] = tree
	}
	b, _ := json.Marshal(m)
	return string(b) + "\n"
}

func TestDirectoryWrappedChecksCountOnlyInsideTree(t *testing.T) {
	a, b := twoTrees(t)
	inside := filepath.Join(a, "sub")
	outside := filepath.Join(b, "sub")
	for _, dir := range []string{inside, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(a, "missing")
	link := filepath.Join(a, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, cmd, want string
	}{
		{"relative subshell cd", "(cd sub && go test ./...)", ""},
		{"relative go -C", "go -C sub test ./...", ""},
		{"absolute subshell cd", "(cd " + inside + " && go test ./...)", ""},
		{"absolute go -C", "go -C " + inside + " test ./...", ""},
		{"relative subshell cd outside", "(cd ../other && go test ./...)", "never ran"},
		{"relative go -C outside", "go -C ../other test ./...", "never ran"},
		{"absolute subshell cd outside", "(cd " + outside + " && go test ./...)", "never ran"},
		{"absolute go -C outside", "go -C " + outside + " test ./...", "never ran"},
		{"subshell cd expansion", "(cd $D && go test ./...)", "never ran"},
		{"go -C expansion", "go -C $D test ./...", "never ran"},
		{"subshell cd unresolvable", "(cd " + missing + " && go test ./...)", "never ran"},
		{"go -C unresolvable", "go -C " + missing + " test ./...", "never ran"},
		{"quoted absolute outside", `(cd "` + outside + `" && go test ./...)`, "never ran"},
		{"semicolon is not subshell cd form", "(cd sub; go test ./...)", "never ran"},
		{"cd dash uses OLDPWD", "(cd - && go test ./...)", "never ran"},
		{"cd option is not a literal directory", "(cd -P && go test ./...)", "never ran"},
		{"cd plus uses the directory stack", "(cd +1 && go test ./...)", "never ran"},
		{"relative subshell symlink parent", "(cd link/.. && go test ./...)", "never ran"},
		{"relative go -C symlink parent", "go -C link/.. test ./...", "never ran"},
		{"absolute subshell symlink parent", "(cd " + link + "/.. && go test ./...)", "never ran"},
		{"absolute go -C symlink parent", "go -C " + link + "/.. test ./...", "never ran"},
		{"subshell brace expansion", "(cd {sub,..} && go test ./...)", "never ran"},
		{"go -C brace expansion", "go -C {sub,..} test ./...", "never ran"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out := checkIn(t, a, treeCommandLine(t, a, c.cmd))
			if c.want == "" {
				if code != 0 {
					t.Errorf("directory-wrapped check did not count: %d %s", code, out)
				}
			} else if code != 1 || !strings.Contains(out, c.want) {
				t.Errorf("want %q, got %d: %s", c.want, code, out)
			}
		})
	}
}

func TestDirectoryWrappedChecksNeedARecordedTree(t *testing.T) {
	a, _ := twoTrees(t)
	for _, cmd := range []string{"(cd sub && go test ./...)", "go -C sub test ./..."} {
		t.Run(cmd, func(t *testing.T) {
			code, out := checkIn(t, a, treeCommandLine(t, "", cmd))
			if code != 1 || !strings.Contains(out, "never ran") {
				t.Errorf("a row without a tree proved a directory-wrapped check: %d %s", code, out)
			}
		})
	}
}

func TestRunInAnotherTreeIsNotProof(t *testing.T) {
	a, b := twoTrees(t)
	code, out := checkIn(t, a, treeLine(t, true, b))
	if code != 1 || !strings.Contains(out, "another tree") || !strings.Contains(out, b) {
		t.Errorf("a pass in tree B proved a claim in tree A: %d %s", code, out)
	}
}

func TestRunInThisTreeIsProof(t *testing.T) {
	a, b := twoTrees(t)
	if code, out := checkIn(t, a, treeLine(t, true, b), treeLine(t, true, a)); code != 0 {
		t.Errorf("%d %s", code, out)
	}
	if code, out := checkIn(t, b, treeLine(t, true, b)); code != 0 {
		t.Errorf("worktree is a tree of its own: %d %s", code, out)
	}
}

func TestFailureInAnotherTreeDoesNotSpoilAPass(t *testing.T) {
	a, b := twoTrees(t)
	if code, out := checkIn(t, a, treeLine(t, true, a), treeLine(t, false, b)); code != 0 {
		t.Errorf("%d %s", code, out)
	}
}

func TestRowWithoutTreeStillCounts(t *testing.T) {
	a, _ := twoTrees(t)
	if code, out := checkIn(t, a, treeLine(t, true, "")); code != 0 {
		t.Errorf("an old row must keep counting: %d %s", code, out)
	}
}

func TestTreesCompareThroughSymlinks(t *testing.T) {
	a, b := twoTrees(t)
	link := filepath.Join(filepath.Dir(a), "link-to-b")
	if err := os.Symlink(b, link); err != nil {
		t.Fatal(err)
	}
	if code, out := checkIn(t, b, treeLine(t, true, link)); code != 0 {
		t.Errorf("row written through a symlink: %d %s", code, out)
	}
	if code, out := checkIn(t, link, treeLine(t, true, b)); code != 0 {
		t.Errorf("--fresh given through a symlink: %d %s", code, out)
	}
	if code, _ := checkIn(t, a, treeLine(t, true, link)); code != 1 {
		t.Error("a symlink to B must not count for A")
	}
}

func TestPostToolRecordsTheTreeOfCwd(t *testing.T) {
	a, _ := testkit.TaskFixture(t)
	b := filepath.Join(filepath.Dir(a), "wt")
	sub := filepath.Join(b, "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	hookRun(t, "post-tool", liveEvent(sub, "PostToolUse", liveSuccess))
	rows := testkit.ReadLedger(t, ledgerPath(a))
	if len(rows) != 1 || rows[0]["tree"] != b {
		t.Errorf("want tree %s, got %v", b, rows)
	}
}

func TestRelativeFreshStillBindsTheTree(t *testing.T) {
	a, b := twoTrees(t)
	t.Chdir(a)
	code, out := checkIn(t, ".", treeLine(t, true, b))
	if code != 1 || !strings.Contains(out, "another tree") || !strings.Contains(out, b) {
		t.Errorf("--fresh . switched the tree rule off: %d %s", code, out)
	}
	if code, out := checkIn(t, ".", treeLine(t, true, a)); code != 0 {
		t.Errorf("%d %s", code, out)
	}
}

func TestFreshOutsideACheckoutIsOneProblem(t *testing.T) {
	_, b := twoTrees(t)
	code, out := checkIn(t, t.TempDir(), treeLine(t, true, b))
	if code != 1 || !strings.Contains(out, "not inside a git checkout") {
		t.Errorf("%d %s", code, out)
	}
}

func TestOldPassThenNewFailureInThisTreeRefuses(t *testing.T) {
	a, _ := twoTrees(t)
	code, out := checkIn(t, a, treeLine(t, true, ""), treeLine(t, false, a))
	if code != 1 || !strings.Contains(out, "failed") {
		t.Errorf("%d %s", code, out)
	}
}
