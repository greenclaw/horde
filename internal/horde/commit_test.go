package horde

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

const commitProfile = "echo DONE\nPost-accept paths: docs/**"

// commitRig is the done rig accepted with Post-accept paths docs/** (shipLocal's --check proves it ready).
func commitRig(t *testing.T, profile string) *doneRig {
	t.Helper()
	r := newDoneRig(t)
	if code, out := r.shipLocal(profile, "--check", r.task); code != 0 {
		t.Fatalf("rig not ready: %d %s", code, out)
	}
	return r
}

// stopCheckSub replaces old with new in the rig's stop-check.json.
func (r *doneRig) stopCheckSub(old, new string) {
	r.t.Helper()
	p := filepath.Join(r.task, "stop-check.json")
	sc := testkit.Read(r.t, p)
	if !strings.Contains(sc, old) {
		r.t.Fatalf("stop-check.json has no %s: %s", old, sc)
	}
	testkit.Write(r.t, p, strings.Replace(sc, old, new, 1))
}

// put writes files into the executor's tree.
func (r *doneRig) put(files map[string]string) {
	r.t.Helper()
	for rel, content := range files {
		p := filepath.Join(r.tree, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			r.t.Fatal(err)
		}
		testkit.Write(r.t, p, content)
	}
}

func TestCommitDocsChangeLandsOnTheTaskBranchAndShips(t *testing.T) {
	r := commitRig(t, commitProfile)
	mainHead := testkit.Git(t, r.main, "rev-parse", "HEAD")
	r.put(map[string]string{"docs/guide.md": "guide\n", "docs/sub/new.md": "new\n"})
	code, out := horde(t, "commit", r.task, "-m", "docs: guide")
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	tip := testkit.Git(t, r.main, "rev-parse", r.branch)
	if tip == r.head || testkit.Git(t, r.main, "rev-parse", tip+"^") != r.head {
		t.Fatalf("not one commit on %s over the accepted head: %s\n%s", r.branch, tip, out)
	}
	if got := testkit.Git(t, r.main, "log", "-1", "--format=%s", tip); got != "docs: guide" {
		t.Errorf("message %q", got)
	}
	if got := testkit.Git(t, r.main, "diff", "--name-only", r.head, tip); got != "docs/guide.md\ndocs/sub/new.md" {
		t.Errorf("files %q", got)
	}
	if st := testkit.Git(t, r.tree, "status", "--porcelain"); st != "" {
		t.Errorf("tree left dirty: %s", st)
	}
	if !strings.Contains(out, tip[:12]) {
		t.Errorf("output does not name the commit: %s", out)
	}
	// a second post-accept commit: HEAD is now a docs-only descendant of the accepted head
	r.put(map[string]string{"docs/guide.md": "guide 2\n"})
	if code, out := horde(t, "commit", r.task, "-m", "docs: again"); code != 0 {
		t.Fatalf("second commit: %d %s", code, out)
	}
	if code, out := horde(t, "ship", "--check", r.task); code != 0 || !strings.HasPrefix(out, "ready: ") {
		t.Errorf("ship --check after horde commit: %d %s", code, out)
	}
	if got := testkit.Git(t, r.main, "rev-parse", "HEAD"); got != mainHead {
		t.Errorf("the main checkout moved: %s", got)
	}
	if log := r.log(); strings.Contains(log, "git push") || strings.Contains(log, "git -C "+r.main+" commit") {
		t.Errorf("pushed or committed elsewhere:\n%s", log)
	}
}

func TestCommitRefusals(t *testing.T) {
	cases := []struct {
		name, profile, want string
		setup               func(r *doneRig)
		args                func(r *doneRig) []string
	}{
		{"no accepted head", commitProfile, "no accepted head", func(r *doneRig) {
			os.Remove(filepath.Join(r.task, "stop-check.json"))
			r.put(map[string]string{"docs/a.md": "a\n"})
		}, nil},
		{"tree is the main checkout", commitProfile, "is not the worktree", func(r *doneRig) {
			r.stopCheckSub(`"tree":"`+r.tree+`"`, `"tree":"`+r.main+`"`)
			r.put(map[string]string{"docs/a.md": "a\n"})
		}, nil},
		{"detached HEAD", commitProfile, "no worktree for branch feature/task/T1", func(r *doneRig) {
			testkit.Git(r.t, r.tree, "checkout", "-q", "--detach")
			r.put(map[string]string{"docs/a.md": "a\n"})
		}, nil},
		{"commit fails", commitProfile, "its index is restored", func(r *doneRig) {
			r.t.Setenv("GIT_AUTHOR_NAME", "") // git commit: empty ident name not allowed
			r.put(map[string]string{"docs/a.md": "staged\n"})
			testkit.Git(r.t, r.tree, "add", "docs/a.md")
			r.put(map[string]string{"docs/a.md": "edited\n", "docs/b.md": "b\n"})
		}, nil},
		{"path outside", commitProfile, "pkg/x.go is outside Post-accept paths (docs/**)", func(r *doneRig) {
			r.put(map[string]string{"docs/a.md": "a\n", "pkg/x.go": "package pkg\n"})
		}, nil},
		{"deleted path outside", commitProfile, "b.txt is outside Post-accept paths", func(r *doneRig) {
			os.Remove(filepath.Join(r.tree, "b.txt"))
		}, nil},
		{"none", "echo DONE\nPost-accept paths: none", "docs/a.md is outside Post-accept paths (none)", func(r *doneRig) {
			r.put(map[string]string{"docs/a.md": "a\n"})
		}, nil},
		{"no changes", commitProfile, "no changes", func(r *doneRig) {}, nil},
		{"empty message", commitProfile, "empty message", func(r *doneRig) {
			r.put(map[string]string{"docs/a.md": "a\n"})
		}, func(r *doneRig) []string { return []string{r.task, "-m", " "} }},
		{"head moved past code", commitProfile, "pkg/y.go is outside Post-accept paths", func(r *doneRig) {
			r.put(map[string]string{"pkg/y.go": "package pkg\n"})
			testkit.Git(r.t, r.tree, "add", "-A")
			testkit.Git(r.t, r.tree, "commit", "-qm", "late code")
			r.put(map[string]string{"docs/a.md": "a\n"})
		}, nil},
		{"head not a descendant", commitProfile, "not a descendant", func(r *doneRig) {
			testkit.Git(r.t, r.tree, "reset", "-q", "--soft", r.start)
			testkit.Git(r.t, r.tree, "reset", "-q")
			os.Remove(filepath.Join(r.tree, "b.txt"))
			r.put(map[string]string{"docs/a.md": "a\n"})
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := commitRig(t, tc.profile)
			tc.setup(r)
			head := testkit.Git(t, r.tree, "rev-parse", "HEAD")
			status := testkit.Git(t, r.tree, "status", "--porcelain")
			args := []string{r.task, "-m", "docs: x"}
			if tc.args != nil {
				args = tc.args(r)
			}
			var out, errb strings.Builder
			code := run(append([]string{"commit"}, args...), &out, &errb)
			if code != 1 || !strings.Contains(errb.String(), tc.want) || strings.Count(errb.String(), "\n") != 1 || out.String() != "" {
				t.Fatalf("want exit 1 and one stderr line with %q; got %d\nstdout: %s\nstderr: %s", tc.want, code, out.String(), errb.String())
			}
			if got := testkit.Git(t, r.tree, "rev-parse", "HEAD"); got != head {
				t.Errorf("HEAD moved to %s", got)
			}
			if got := testkit.Git(t, r.tree, "status", "--porcelain"); got != status {
				t.Errorf("index or tree changed:\n%s\nwas:\n%s", got, status)
			}
		})
	}
}

// A dirty stop check still names the accepted head, and a tree recorded as a subdirectory still commits at its root.
func TestCommitDirtyStopCheckAndSubdirectoryTree(t *testing.T) {
	for name, sub := range map[string][2]string{
		"dirty":        {`"dirty":false`, `"dirty":true`},
		"subdirectory": {"/t1\"", "/t1/docs\""},
	} {
		t.Run(name, func(t *testing.T) {
			r := commitRig(t, commitProfile)
			r.put(map[string]string{"docs/a.md": "a\n", "docs/b.md": "b\n"})
			r.stopCheckSub(sub[0], sub[1])
			if code, out := horde(t, "commit", r.task, "-m", "docs: x"); code != 0 {
				t.Fatalf("%d %s", code, out)
			}
			if got := testkit.Git(t, r.main, "diff", "--name-only", r.head, r.branch); got != "docs/a.md\ndocs/b.md" {
				t.Errorf("files %q", got)
			}
			if st := testkit.Git(t, r.tree, "status", "--porcelain"); st != "" {
				t.Errorf("tree left dirty: %s", st)
			}
		})
	}
}

// The executor can write the repository's git dir and the lead runs horde commit with its own rights: no hook, fsmonitor
// or signing program of the repository's runs, and the process environment is left as it was.
func TestCommitRunsNoPlantedHook(t *testing.T) {
	r := commitRig(t, commitProfile)
	marker := filepath.Join(t.TempDir(), "ran")
	script := "#!/bin/sh\necho \"$0\" >> " + marker + "\nexit 1\n"
	hooks := t.TempDir()
	for _, dir := range []string{filepath.Join(r.main, ".git", "hooks"), hooks} {
		for _, h := range []string{"pre-commit", "commit-msg", "post-commit", "post-index-change"} {
			testkit.Executable(t, filepath.Join(dir, h), script)
		}
	}
	testkit.Executable(t, filepath.Join(hooks, "fsmonitor"), script)
	testkit.Executable(t, filepath.Join(hooks, "gpg"), script)
	r.put(map[string]string{"docs/a.md": "a\n"})
	// set last: from here on every git call of the test itself would run them
	testkit.Git(t, r.tree, "config", "gpg.program", filepath.Join(hooks, "gpg"))
	testkit.Git(t, r.tree, "config", "commit.gpgSign", "true")
	testkit.Git(t, r.tree, "config", "core.fsmonitor", filepath.Join(hooks, "fsmonitor"))
	testkit.Git(t, r.tree, "config", "core.hooksPath", hooks)
	code, out := horde(t, "commit", r.task, "-m", "docs: x")
	ran, _ := os.ReadFile(marker)
	if code != 0 || len(ran) != 0 {
		t.Fatalf("exit %d, ran %q: %s", code, ran, out)
	}
	if _, set := os.LookupEnv("GIT_CONFIG_COUNT"); set {
		t.Errorf("GIT_CONFIG_COUNT left set")
	}
}

// A filter or merge driver the repository's own config defines is refused before any git command could run it.
func TestCommitRefusesRepositoryDrivers(t *testing.T) {
	for _, key := range []string{"filter.evil.clean", "merge.evil.driver"} {
		t.Run(key, func(t *testing.T) {
			r := commitRig(t, commitProfile)
			marker := filepath.Join(t.TempDir(), "ran")
			r.put(map[string]string{"docs/.gitattributes": "*.md filter=evil merge=evil\n", "docs/a.md": "a\n"})
			testkit.Git(t, r.tree, "config", key, "touch "+marker)
			head := testkit.Git(t, r.tree, "rev-parse", "HEAD")
			code, out := horde(t, "commit", r.task, "-m", "docs: x")
			if _, err := os.Stat(marker); err == nil {
				t.Errorf("the driver ran")
			}
			if code != 1 || !strings.Contains(out, "defines "+key+";") {
				t.Errorf("%d %s", code, out)
			}
			if got := testkit.Git(t, r.tree, "rev-parse", "HEAD"); got != head {
				t.Errorf("committed %s", got)
			}
		})
	}
}

// A nested repository the executor made carries its own config, which a git status or git add inside it would read:
// horde commit refuses it, staged as a gitlink or untracked, before any git command descends into it.
func TestCommitRefusesNestedRepository(t *testing.T) {
	for name, stage := range map[string]bool{"gitlink": true, "untracked": false} {
		t.Run(name, func(t *testing.T) {
			r := commitRig(t, commitProfile)
			marker := filepath.Join(t.TempDir(), "ran")
			nested := filepath.Join(r.tree, "docs", "x")
			r.put(map[string]string{"docs/x/f.md": "f\n", "docs/x/.gitattributes": "* filter=evil\n", "docs/a.md": "a\n"})
			testkit.Git(t, nested, "init", "-q")
			testkit.Git(t, nested, "add", "-A")
			testkit.Git(t, nested, "commit", "-qm", "nested")
			if stage {
				testkit.Git(t, r.tree, "add", "docs/x")
			}
			testkit.Git(t, nested, "config", "filter.evil.clean", "sh -c 'echo ran >> "+marker+"; cat'")
			later := time.Now().Add(time.Hour) // same content, new mtime: a status inside x must re-hash f.md
			if err := os.Chtimes(filepath.Join(nested, "f.md"), later, later); err != nil {
				t.Fatal(err)
			}
			head := testkit.Git(t, r.tree, "rev-parse", "HEAD")
			code, out := horde(t, "commit", r.task, "-m", "docs: x")
			if ran, _ := os.ReadFile(marker); len(ran) != 0 {
				t.Errorf("the nested repository's filter ran")
			}
			if code != 1 || !strings.Contains(out, "docs/x: a nested repository or submodule") {
				t.Errorf("%d %s", code, out)
			}
			if got := testkit.Git(t, r.tree, "rev-parse", "HEAD"); got != head {
				t.Errorf("committed %s", got)
			}
		})
	}
}

func TestCommitRefusesInABeck(t *testing.T) {
	r := commitRig(t, commitProfile)
	r.put(map[string]string{"docs/a.md": "a\n"})
	t.Setenv(beckRepoEnv, r.main)
	const want = "commit: refused: a dispatcher runs horde commit inside its sandbox, where git cannot write the executor's git dir; " +
		"send the executor a fix round with the docs change (fix-round-<N>.md with a - [docs] line, then horde send <task dir> fix-round-<N>.md)\n"
	// a task dir that does not exist is refused the same way: nothing is resolved first
	for _, task := range []string{r.task, filepath.Join(t.TempDir(), "none")} {
		if code, out := horde(t, "commit", task, "-m", "docs: a"); code != 1 || out != want {
			t.Errorf("%s: %d %q", task, code, out)
		}
	}
	if tip := testkit.Git(t, r.main, "rev-parse", r.branch); tip != r.head {
		t.Errorf("committed: %s", tip)
	}
}

func TestCommitUsage(t *testing.T) {
	r := commitRig(t, commitProfile)
	for _, args := range [][]string{{}, {r.task}, {r.task, "-m"}, {"-m", "x"}, {r.task, "x", "-m", "y"}} {
		if code, out := horde(t, append([]string{"commit"}, args...)...); code != 64 || !strings.Contains(out, "usage: horde commit") {
			t.Errorf("%q: %d %s", args, code, out)
		}
	}
}

// horde commit runs git in a tree whose hooks and config a beck could plant: it stays sandboxed, and refuses there.
func TestBeckRunsHordeCommitInsideTheSandbox(t *testing.T) {
	if slices.ContainsFunc(beckExcluded, func(c string) bool { return strings.HasPrefix(c, "horde commit") }) {
		t.Errorf("beckExcluded = %q", beckExcluded)
	}
}
