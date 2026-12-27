package gate

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

const (
	goneNote     = "base: A is gone from origin and merged into main: using main\n"
	unprovenNote = "base: A is gone from origin; merge into main not proven (a squash?): using main\n"
)

// goneRig is proseRig stacked on another task's branch A (2026-12-14): the brief's Base is A @ <A's tip> and the
// executor's tree restarts there; then origin lands A on main as mode says (merge: a merge commit; squash: one squashed
// commit; none: nothing), moves main on with c.txt and deletes A, and the executor merges origin/main. The main
// checkout keeps its stale origin/A, as a lead's checkout that never pruned.
func goneRig(t *testing.T, mode string) (g *gateRun, out *strings.Builder) {
	t.Helper()
	g, out, _ = proseRig(t, "session")
	main := filepath.Dir(filepath.Dir(filepath.Dir(g.dir)))
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, main, "clone", "-q", "--bare", main, bare)
	testkit.Git(t, main, "remote", "add", "origin", bare)
	c := filepath.Join(t.TempDir(), "c")
	testkit.Git(t, main, "clone", "-q", "-b", "main", bare, c)
	testkit.Git(t, c, "checkout", "-q", "-b", "A")
	testkit.Write(t, filepath.Join(c, "stack.txt"), "a\n")
	testkit.Git(t, c, "add", "stack.txt")
	testkit.Git(t, c, "commit", "-q", "-m", "A")
	testkit.Git(t, c, "push", "-q", "origin", "A")
	a := testkit.Git(t, c, "rev-parse", "HEAD")
	testkit.Git(t, main, "fetch", "-q", "origin")
	testkit.Git(t, g.tree, "reset", "-q", "--hard", a)
	testkit.Write(t, filepath.Join(g.tree, "b.txt"), "b\n")
	testkit.Git(t, g.tree, "add", "b.txt")
	testkit.Git(t, g.tree, "commit", "-q", "-m", "b")
	g.base, g.branch = a, "A"
	testkit.Git(t, c, "checkout", "-q", "main")
	switch mode {
	case "merge":
		testkit.Git(t, c, "merge", "-q", "--no-ff", "-m", "merge A", "A")
	case "squash":
		testkit.Git(t, c, "merge", "-q", "--squash", "A")
		testkit.Git(t, c, "commit", "-q", "-m", "A squashed")
	}
	testkit.Write(t, filepath.Join(c, "c.txt"), "c\n")
	testkit.Git(t, c, "add", "c.txt")
	testkit.Git(t, c, "commit", "-q", "-m", "main moved")
	testkit.Git(t, c, "push", "-q", "origin", "main", ":A")
	testkit.Git(t, main, "fetch", "-q", "origin")
	testkit.Git(t, g.tree, "merge", "-q", "--no-edit", "origin/main")
	g.head = testkit.Git(t, g.tree, "rev-parse", "HEAD")
	return g, out
}

// A Base branch deleted on origin: the task's range starts at the merge-base with origin/main, so the base's own files
// are not the task's, the base check merges with origin/main, and one note says whether the merge is proven.
func TestGateBaseGoneUsesTheDefaultBranch(t *testing.T) {
	for mode, c := range map[string]struct{ note, files string }{
		"merge": {goneNote, "b.txt"}, "squash": {goneNote, "b.txt"},
		"none": {unprovenNote, "b.txt\nstack.txt"}, // A's own file is not in main: a pull request into main carries it
	} {
		t.Run(mode, func(t *testing.T) {
			g, out := goneRig(t, mode)
			main := filepath.Dir(filepath.Dir(filepath.Dir(g.dir)))
			if want := testkit.Git(t, main, "merge-base", g.head, "refs/remotes/origin/main"); g.rangeStart() != want {
				t.Errorf("range starts at %s, want the merge-base with origin/main %s\n%s", g.rangeStart(), want, out)
			}
			if files, err := g.changedFiles(); err != nil || files != c.files {
				t.Errorf("changed files %q, %v; want %q", files, err, c.files)
			}
			ref, need, err := g.baseCheck()
			if err != nil || ref != "origin/main" || !need.none() {
				t.Errorf("base check: %q %v %v", ref, need, err)
			}
			if strings.Count(out.String(), c.note) != 1 || strings.Count(out.String(), "base: ") != 1 || strings.Contains(out.String(), "warning:") {
				t.Errorf("want one note and no warning:\n%s", out)
			}
		})
	}
}

// Reviewer F2 of 855aae2: a Base line written origin/<branch> names a live branch; it is not gone, and the gate keeps
// the name as written (no note, no default branch).
func TestGateBaseOriginPrefixIsNotGone(t *testing.T) {
	g, out, _ := proseRig(t, "session")
	main := filepath.Dir(filepath.Dir(filepath.Dir(g.dir)))
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, main, "clone", "-q", "--bare", main, bare)
	testkit.Git(t, main, "remote", "add", "origin", bare)
	g.branch = "origin/main"
	if b := g.effective(); b.Name != "origin/main" || b.Gone || b.Note != "" {
		t.Errorf("effective base %+v", b)
	}
	if strings.Contains(out.String(), "base: ") {
		t.Errorf("a note for a live branch:\n%s", out)
	}
}

// A Base line written origin/<branch> strips origin/ for rangeStart, baseCheck and regenHead instead of fetching
// refs/heads/origin/<branch> or comparing against origin/origin/<branch>.
func TestGateBaseOriginPrefixStripped(t *testing.T) {
	g, out, _ := proseRig(t, "session")
	main := filepath.Dir(filepath.Dir(filepath.Dir(g.dir)))
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, main, "clone", "-q", "--bare", main, bare)
	testkit.Git(t, main, "remote", "add", "origin", bare)
	testkit.Git(t, main, "fetch", "-q", "origin")
	g.branch = "origin/main"

	if ref, need, err := g.baseCheck(); err != nil || ref != "origin/main" || !need.none() {
		t.Errorf("baseCheck: ref=%q need=%+v err=%v", ref, need, err)
	}
	wantStart := testkit.Git(t, main, "merge-base", g.head, "refs/remotes/origin/main")
	if got := g.rangeStart(); got != wantStart || strings.Contains(out.String(), "warning:") {
		t.Errorf("rangeStart: got %s want %s\n%s", got, wantStart, out)
	}

	// regenHead accepts rec.Ref "origin/main" for a real conflicting regenerated merge on Base: origin/main @ <sha>,
	// and names "origin/main" (not origin/origin/main) on mismatch.
	testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), "Regenerable: gen.txt -> true\n")
	testkit.Write(t, filepath.Join(g.dir, "brief.md"), "# Task T: regen\nBase: origin/main @ "+g.base+"\n")
	testkit.Write(t, filepath.Join(main, "gen.txt"), "base-side\n")
	testkit.Git(t, main, "add", "gen.txt")
	testkit.Git(t, main, "commit", "-q", "-m", "main gen")
	testkit.Git(t, main, "push", "-q", "origin", "main")
	testkit.Git(t, main, "fetch", "-q", "origin")
	testkit.Write(t, filepath.Join(g.tree, "gen.txt"), "task-side\n")
	testkit.Git(t, g.tree, "add", "gen.txt")
	testkit.Git(t, g.tree, "commit", "-q", "-m", "task gen")
	from := testkit.Git(t, g.tree, "rev-parse", "HEAD")
	if out, err := exec.Command("git", "-C", g.tree, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "merge.ff=false", "merge", "-q", "--no-commit", "refs/remotes/origin/main").CombinedOutput(); err == nil {
		t.Fatalf("expected merge conflict in gen.txt: %s", out)
	} else if !strings.Contains(string(out), "CONFLICT") {
		t.Fatalf("merge failed unexpectedly: %v\n%s", err, out)
	}
	testkit.Write(t, filepath.Join(g.tree, "gen.txt"), "base-side\ntask-side\n")
	testkit.Git(t, g.tree, "add", "gen.txt")
	testkit.Git(t, g.tree, "commit", "-q", "--no-edit", "-m", "regen merge")
	to := testkit.Git(t, g.tree, "rev-parse", "HEAD")
	if p := testkit.Git(t, g.tree, "log", "-1", "--format=%P", to); len(strings.Fields(p)) != 2 {
		t.Fatalf("to %s is not a merge commit: parents=%q", to, p)
	}
	testkit.Write(t, filepath.Join(g.dir, "regen.json"), testkit.JsonLine(t, RegenRecord{From: from, To: to, Path: "gen.txt", Ref: "origin/main"}))
	sc := report.StopCheck{OK: true, Head: from, Tree: g.tree}
	if got, err := regenHead(g.dir, sc, func() repo.Base { return repo.Base{Name: "origin/main"} }); err != nil || got != to {
		t.Errorf("regenHead(origin/main) = (%q, %v), want (%q, nil)", got, err, to)
	}
	testkit.Write(t, filepath.Join(g.dir, "regen.json"), testkit.JsonLine(t, RegenRecord{From: from, To: to, Path: "gen.txt", Ref: "origin/other"}))
	_, err := regenHead(g.dir, sc, func() repo.Base { return repo.Base{Name: "origin/main", Err: errBaseUnresolved} })
	if err == nil || !strings.Contains(err.Error(), "not origin/main,") {
		t.Errorf("regenHead mismatch error: %v", err)
	}
}

// An ls-remote that fails is a network error, not a deleted branch: today's fetch failure, warning and fallback to the
// brief's Base, no note.
func TestGateBaseGoneOtherwiseKeepsTheBranch(t *testing.T) {
	for _, mode := range []string{"merge", "none"} {
		t.Run(mode, func(t *testing.T) {
			g, out := goneRig(t, mode)
			main := filepath.Dir(filepath.Dir(filepath.Dir(g.dir)))
			testkit.Git(t, main, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
			if got := g.rangeStart(); got != g.base {
				t.Errorf("range starts at %s, want the brief's Base %s", got, g.base)
			}
			if _, _, err := g.baseCheck(); err == nil || !strings.Contains(err.Error(), "git fetch origin A failed") {
				t.Errorf("base check: %v", err)
			}
			if s := out.String(); strings.Contains(s, "base: ") || !strings.Contains(s, "warning: git fetch origin A failed") {
				t.Errorf("want today's warning and no note:\n%s", s)
			}
		})
	}
}
