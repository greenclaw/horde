package horde

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/ship"
	"github.com/greenclaw/horde/internal/testkit"
)

// mergeFixture is shipFixture with Post-accept paths docs/**, a brief whose Base is trunk, a branch trunk at the
// accepted head and origin pointing at the main checkout itself, so that git fetch origin trunk works offline.
func mergeFixture(t *testing.T) (mainDir, taskDir, accepted string) {
	t.Helper()
	mainDir, taskDir, accepted = shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	brief := filepath.Join(taskDir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "\n", "\nTicket: none     Base: trunk @ "+accepted[:7]+"\n", 1))
	testkit.Git(t, mainDir, "remote", "add", "origin", mainDir)
	testkit.Git(t, mainDir, "branch", "trunk", accepted)
	old := ship.ShipPRTarget
	ship.ShipPRTarget = func(string, int, string) (string, bool) { return "", false }
	t.Cleanup(func() { ship.ShipPRTarget = old })
	return mainDir, taskDir, accepted
}

// onBranch commits files on branch and comes back to the task branch.
func onBranch(t *testing.T, dir, branch string, files map[string]string) string {
	t.Helper()
	testkit.Git(t, dir, "checkout", "-q", branch)
	sha := commitFiles(t, dir, files, "on "+branch)
	testkit.Git(t, dir, "checkout", "-q", "-")
	return sha
}

// mergeIn merges branch into the task branch with --no-ff, adds extra files to the merge commit and returns it.
// A conflicted merge is resolved by writing extra.
func mergeIn(t *testing.T, dir, branch string, extra map[string]string) string {
	t.Helper()
	// the identity is given here as for every test commit: git merge needs one even with --no-commit, and a runner
	// without a derivable one fails the merge. Only a conflict may fail it, and every merge must leave MERGE_HEAD.
	out, err := exec.Command("git", "-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid",
		"merge", "--no-ff", "--no-commit", branch).CombinedOutput()
	if exec.Command("git", "-C", dir, "rev-parse", "-q", "--verify", "MERGE_HEAD").Run() != nil {
		t.Fatalf("git merge --no-ff --no-commit %s left no merge in progress (%v): %s", branch, err, out)
	}
	for rel, content := range extra {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, p, content)
		testkit.Git(t, dir, "add", "--", rel)
	}
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "merge "+branch)
	return testkit.Git(t, dir, "rev-parse", "HEAD")
}

func TestShipBaseMergeWithDocsShipsAndRecords(t *testing.T) {
	mainDir, taskDir, accepted := mergeFixture(t)
	b := onBranch(t, mainDir, "trunk", map[string]string{"lib/base.go": "package lib\n"})
	m := mergeIn(t, mainDir, "trunk", nil)
	prH := commitFiles(t, mainDir, map[string]string{"docs/after.md": "after\n"}, "docs after merge")
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 0 {
		t.Fatalf("expected 0, got %d: %s", code, out)
	}
	pa, ok := readShip(t, filepath.Join(taskDir, "ship.json"))["post_accept"].(map[string]any)
	if !ok {
		t.Fatal("missing post_accept")
	}
	files, _ := pa["files"].([]any)
	merges, _ := pa["merges"].([]any)
	if pa["from"] != accepted || pa["to"] != prH || pa["base"] != b || len(merges) != 1 || merges[0] != m ||
		len(files) != 1 || files[0] != "docs/after.md" {
		t.Errorf("post_accept = %v; want from %s to %s base %s merges [%s] files [docs/after.md]", pa, accepted, prH, b, m)
	}
}

func TestShipBaseMergeRefusesCodeOutsidePostAcceptPaths(t *testing.T) {
	for name, after := range map[string]bool{"in the merge commit": false, "after the merge": true} {
		t.Run(name, func(t *testing.T) {
			mainDir, taskDir, _ := mergeFixture(t)
			onBranch(t, mainDir, "trunk", map[string]string{"lib/base.go": "package lib\n"})
			var prH string
			if after {
				mergeIn(t, mainDir, "trunk", nil)
				prH = commitFiles(t, mainDir, map[string]string{"pkg/evil.go": "package pkg\n"}, "code")
			} else {
				prH = mergeIn(t, mainDir, "trunk", map[string]string{"pkg/evil.go": "package pkg\n"})
			}
			setPRHead(t, prH, nil)
			code, out := horde(t, "ship", taskDir, "7")
			if code != 1 || !strings.Contains(out, "(pkg/evil.go is outside Post-accept paths); the executor must claim completion again") {
				t.Errorf("got %d: %s", code, out)
			}
			if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err == nil {
				t.Error("ship.json written on refusal")
			}
		})
	}
}

// A docs-only conflict proves the conflict refusal comes before the Post-accept diff (the resolution is docs only).
func TestShipBaseMergeRefusesConflictResolution(t *testing.T) {
	for _, shared := range []string{"docs/shared.md", "pkg/shared.go"} {
		t.Run(shared, func(t *testing.T) {
			mainDir, taskDir, _ := mergeFixture(t)
			accepted := commitFiles(t, mainDir, map[string]string{shared: "task\n"}, "task side")
			stopCheckWith(t, taskDir, `"head": "`+accepted+`", "dirty": false`)
			onBranch(t, mainDir, "trunk", map[string]string{shared: "base\n"})
			prH := mergeIn(t, mainDir, "trunk", map[string]string{shared: "both\n"})
			setPRHead(t, prH, nil)

			code, out := horde(t, "ship", taskDir, "7")
			want := "not accepted, nothing was run: the merge of trunk needed conflict resolution; the executor must claim completion again\n"
			if code != 1 || out != want {
				t.Errorf("got (%d, %q), want (1, %q)", code, out, want)
			}
		})
	}
}

// A single-branch clone or a custom refspec: git fetch origin trunk would not update origin/trunk.
func TestShipBaseMergeFetchesBaseWhateverTheRefspec(t *testing.T) {
	mainDir, taskDir, _ := mergeFixture(t)
	testkit.Git(t, mainDir, "config", "remote.origin.fetch", "+refs/heads/nothing:refs/remotes/origin/nothing")
	onBranch(t, mainDir, "trunk", map[string]string{"lib/base.go": "package lib\n"})
	mergeIn(t, mainDir, "trunk", nil)
	prH := commitFiles(t, mainDir, map[string]string{"docs/after.md": "after\n"}, "docs")
	setPRHead(t, prH, nil)
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Errorf("got %d: %s", code, out)
	}
}

// The lead merged the task into base: the PR head's first-parent line is base's, not the task's.
func TestShipBaseMergeRefusesAcceptedHeadOffFirstParentLine(t *testing.T) {
	mainDir, taskDir, _ := mergeFixture(t)
	accepted := commitFiles(t, mainDir, map[string]string{"pkg/task.go": "package pkg\n"}, "task")
	stopCheckWith(t, taskDir, `"head": "`+accepted+`", "dirty": false`)
	task := testkit.Git(t, mainDir, "rev-parse", "--abbrev-ref", "HEAD")
	onBranch(t, mainDir, "trunk", map[string]string{"lib/base.go": "package lib\n"})
	testkit.Git(t, mainDir, "checkout", "-q", "-b", "lander", "trunk")
	prH := mergeIn(t, mainDir, task, nil)
	testkit.Git(t, mainDir, "checkout", "-q", task)
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "(merge commit "+prH+", and the accepted head is not on the pull request head's first-parent line); the executor must claim completion again") {
		t.Errorf("got %d: %s", code, out)
	}
}

func TestShipBaseMergeRefusesBaseLineWithoutBranch(t *testing.T) {
	for name, line := range map[string]string{"sha only": "Base: ", "empty": "Base:"} {
		t.Run(name, func(t *testing.T) {
			mainDir, taskDir, accepted := mergeFixture(t)
			brief := filepath.Join(taskDir, "brief.md")
			value := accepted[:7]
			if name == "empty" {
				value = ""
			}
			testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: trunk @ "+accepted[:7], line+value, 1))
			onBranch(t, mainDir, "trunk", map[string]string{"lib/base.go": "package lib\n"})
			setPRHead(t, mergeIn(t, mainDir, "trunk", nil), nil)

			code, out := horde(t, "ship", taskDir, "7")
			if code != 1 || !strings.Contains(out, "not accepted, nothing was run: base merge: ") ||
				!strings.Contains(out, "Base") || strings.Contains(out, "claim completion again") {
				t.Errorf("got %d: %s", code, out)
			}
		})
	}
}

func TestShipSideBranchMerge(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		ok   bool
	}{"code is refused": {"pkg/side.go", false}, "docs ship": {"docs/side.md", true}} {
		t.Run(name, func(t *testing.T) {
			mainDir, taskDir, accepted := mergeFixture(t)
			testkit.Git(t, mainDir, "branch", "side", accepted)
			onBranch(t, mainDir, "side", map[string]string{tc.file: "side\n"})
			prH := mergeIn(t, mainDir, "side", nil)
			setPRHead(t, prH, nil)
			code, out := horde(t, "ship", taskDir, "7")
			if tc.ok && code != 0 || !tc.ok && (code != 1 || !strings.Contains(out, tc.file+" is outside Post-accept paths")) {
				t.Errorf("got %d: %s", code, out)
			}
		})
	}
}

func TestShipBaseMergeRefusesRenameSubmoduleAndNonASCII(t *testing.T) {
	cases := map[string]func(t *testing.T, mainDir, taskDir string) (prH, want string){
		"rename": func(t *testing.T, mainDir, taskDir string) (string, string) {
			accepted := commitFiles(t, mainDir, map[string]string{"pkg/x.go": "package pkg\n"}, "code")
			stopCheckWith(t, taskDir, `"head": "`+accepted+`", "dirty": false`)
			mergeIn(t, mainDir, "trunk", nil)
			if err := os.MkdirAll(filepath.Join(mainDir, "docs"), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Git(t, mainDir, "mv", "pkg/x.go", "docs/x.md")
			testkit.Git(t, mainDir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "move to docs")
			return testkit.Git(t, mainDir, "rev-parse", "HEAD"), "pkg/x.go"
		},
		"submodule": func(t *testing.T, mainDir, taskDir string) (string, string) {
			testkit.Git(t, mainDir, "config", "diff.ignoreSubmodules", "all")
			first := testkit.Git(t, mainDir, "rev-parse", "HEAD")
			testkit.Git(t, mainDir, "update-index", "--add", "--cacheinfo", "160000,"+first+",sub")
			testkit.Git(t, mainDir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "add submodule")
			accepted := testkit.Git(t, mainDir, "rev-parse", "HEAD")
			stopCheckWith(t, taskDir, `"head": "`+accepted+`", "dirty": false`)
			mergeIn(t, mainDir, "trunk", nil)
			testkit.Git(t, mainDir, "update-index", "--cacheinfo", "160000,"+accepted+",sub")
			testkit.Git(t, mainDir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "bump submodule")
			return testkit.Git(t, mainDir, "rev-parse", "HEAD"), "sub"
		},
		"non-ASCII": func(t *testing.T, mainDir, taskDir string) (string, string) {
			testkit.Git(t, mainDir, "config", "core.quotePath", "true")
			return mergeIn(t, mainDir, "trunk", map[string]string{"pkg/é.go": "package pkg\n"}), "pkg/é.go"
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			mainDir, taskDir, _ := mergeFixture(t)
			onBranch(t, mainDir, "trunk", map[string]string{"lib/base.go": "package lib\n"})
			prH, want := setup(t, mainDir, taskDir)
			setPRHead(t, prH, nil)
			code, out := horde(t, "ship", taskDir, "7")
			if code != 1 || !strings.Contains(out, "("+want+" is outside Post-accept paths)") {
				t.Errorf("got %d: %s", code, out)
			}
		})
	}
}

func TestShipBaseMergeRefusesFailedFetch(t *testing.T) {
	mainDir, taskDir, _ := mergeFixture(t)
	onBranch(t, mainDir, "trunk", map[string]string{"lib/base.go": "package lib\n"})
	prH := mergeIn(t, mainDir, "trunk", nil)
	testkit.Git(t, mainDir, "fetch", "-q", "origin", "+refs/heads/trunk:refs/remotes/origin/trunk") // holds the Base commit: not a stacked task
	testkit.Git(t, mainDir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone"))
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "not accepted, nothing was run: base merge: git fetch origin trunk failed (") ||
		!strings.Contains(out, "then run horde ship again") || strings.Contains(out, "claim completion again") {
		t.Errorf("got %d: %s", code, out)
	}
}

// Base already holds the PR head (merged by hand, or a re-run after the ship command merged): every parent of the lead's
// merges is then in base, so a side branch would pass as base; the ship is refused whatever the files.
func TestShipBaseMergeRefusesWhenBaseHoldsThePRHead(t *testing.T) {
	for _, how := range []string{"fast-forward", "merge commit"} {
		for _, merged := range []string{"base then docs", "side branch with code"} {
			t.Run(how+" "+merged, func(t *testing.T) {
				mainDir, taskDir, accepted := mergeFixture(t)
				var prH string
				if merged == "base then docs" {
					onBranch(t, mainDir, "trunk", map[string]string{"lib/base.go": "package lib\n"})
					mergeIn(t, mainDir, "trunk", nil)
					prH = commitFiles(t, mainDir, map[string]string{"docs/after.md": "x\n"}, "after the merge")
				} else {
					testkit.Git(t, mainDir, "branch", "side", accepted)
					onBranch(t, mainDir, "side", map[string]string{"pkg/side.go": "package pkg\n"})
					prH = mergeIn(t, mainDir, "side", nil)
				}
				task := testkit.Git(t, mainDir, "rev-parse", "--abbrev-ref", "HEAD")
				if how == "fast-forward" {
					testkit.Git(t, mainDir, "branch", "-f", "trunk", prH)
				} else {
					testkit.Git(t, mainDir, "checkout", "-q", "trunk")
					mergeIn(t, mainDir, task, nil)
					testkit.Git(t, mainDir, "checkout", "-q", task)
				}
				setPRHead(t, prH, nil)
				code, out := horde(t, "ship", taskDir, "7")
				want := "not accepted, nothing was run: pull request pr:#7 is already in trunk; horde ship cannot tell what the merges brought in; the executor must claim completion again\n"
				if code != 1 || out != want {
					t.Errorf("got (%d, %q), want (1, %q)", code, out, want)
				}
				if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err == nil {
					t.Error("ship.json written on refusal")
				}
			})
		}
	}
}

// GitHub could not be read for the PR target: a transient failure, the lead runs horde ship again.
func TestShipBaseMergePRTargetUnknownSaysRunAgain(t *testing.T) {
	mainDir, taskDir, _ := mergeFixture(t)
	ship.ShipPRTarget = func(_ string, pr int, _ string) (string, bool) {
		return "the base branch of pull request pr:#7 is unknown (gh: timed out)", true
	}
	onBranch(t, mainDir, "trunk", map[string]string{"lib/base.go": "package lib\n"})
	setPRHead(t, mergeIn(t, mainDir, "trunk", nil), nil)
	code, out := horde(t, "ship", taskDir, "7")
	want := "not accepted, nothing was run: base merge: the base branch of pull request pr:#7 is unknown (gh: timed out); run horde ship again\n"
	if code != 1 || out != want {
		t.Errorf("got (%d, %q), want (1, %q)", code, out, want)
	}
}

// A file name that looks like a lead-step refusal is still a path refusal with the re-claim text.
func TestShipBaseMergePathRefusalIsNeverALeadStep(t *testing.T) {
	mainDir, taskDir, _ := mergeFixture(t)
	onBranch(t, mainDir, "trunk", map[string]string{"lib/base.go": "package lib\n"})
	prH := mergeIn(t, mainDir, "trunk", map[string]string{"base merge: run horde ship again": "x\n"})
	setPRHead(t, prH, nil)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "outside Post-accept paths); the executor must claim completion again on the new head") {
		t.Errorf("got %d: %s", code, out)
	}
}

// Commits base brought in ship only into base: a pull request into another branch is refused.
func TestShipBaseMergeRefusesPRIntoAnotherBranch(t *testing.T) {
	mainDir, taskDir, _ := mergeFixture(t)
	ship.ShipPRTarget = func(_ string, pr int, base string) (string, bool) {
		return "pull request pr:#7 targets main, not " + base + ", the base of the tasks", false
	}
	onBranch(t, mainDir, "trunk", map[string]string{"lib/base.go": "package lib\n"})
	setPRHead(t, mergeIn(t, mainDir, "trunk", nil), nil)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "not accepted, nothing was run: base merge: pull request pr:#7 targets main, not trunk") ||
		strings.Contains(out, "claim completion again on the new head") {
		t.Errorf("got %d: %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err == nil {
		t.Error("ship.json written on refusal")
	}
}
