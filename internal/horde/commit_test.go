package horde

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"horde/internal/testkit"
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
		{"dirty stop check", commitProfile, "no accepted head", func(r *doneRig) {
			sc := testkit.Read(r.t, filepath.Join(r.task, "stop-check.json"))
			testkit.Write(r.t, filepath.Join(r.task, "stop-check.json"), strings.Replace(sc, `"dirty":false`, `"dirty":true`, 1))
			r.put(map[string]string{"docs/a.md": "a\n"})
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

func TestCommitUsage(t *testing.T) {
	r := commitRig(t, commitProfile)
	for _, args := range [][]string{{}, {r.task}, {r.task, "-m"}, {"-m", "x"}, {r.task, "x", "-m", "y"}} {
		if code, out := horde(t, append([]string{"commit"}, args...)...); code != 64 || !strings.Contains(out, "usage: horde commit") {
			t.Errorf("%q: %d %s", args, code, out)
		}
	}
}

func TestBeckRunsHordeCommitOutsideTheSandbox(t *testing.T) {
	if !slices.Contains(beckExcluded, "horde commit *") {
		t.Errorf("beckExcluded = %q", beckExcluded)
	}
}
