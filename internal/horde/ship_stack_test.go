package horde

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/ship"
	"github.com/greenclaw/horde/internal/testkit"
)

// A task cut from the branch of another task that is accepted but not merged (t:#98): it ships only after its parent,
// and then into the parent's own base.

// shipped records q as shipped at head.
func (r *queueRig) shipped(q queueTask, head string) {
	testkit.Write(r.t, filepath.Join(q.dir, "ship.json"), `{"pr":3,"ok":true,"pr_head":"`+head+`","head":"`+r.start+`"}`)
}

// squash lands branch on origin's base as one commit and moves base on; the branch stays on origin.
func (r *queueRig) squash(branch, base string) {
	r.t.Helper()
	clone := filepath.Join(r.t.TempDir(), "c")
	testkit.Git(r.t, r.main, "clone", "-q", "-b", base, r.origin, clone)
	testkit.Git(r.t, clone, "merge", "-q", "--squash", "origin/"+branch)
	testkit.Git(r.t, clone, "commit", "-q", "-m", "squashed "+branch)
	commitFiles(r.t, clone, map[string]string{"moved.txt": "m\n"}, "moved")
	testkit.Git(r.t, clone, "push", "-q", "origin", base)
}

// refusedShip: every form refuses with want; nothing is pushed, opened or run.
func (r *queueRig) refusedShip(q queueTask, want ...string) {
	r.t.Helper()
	for _, args := range [][]string{{"ship", "--check", q.dir}, {"ship", q.dir}, {"ship", q.dir, "7"}} {
		code, out := horde(r.t, args...)
		if code != 1 || !strings.Contains(out, "not accepted, nothing was run:") {
			r.t.Errorf("%v: %d %s", args, code, out)
		}
		for _, w := range want {
			if !strings.Contains(out, w) {
				r.t.Errorf("%v: no %q in %s", args, w, out)
			}
		}
	}
	log, _ := os.ReadFile(filepath.Join(r.fake, "log"))
	if r.originRef("refs/heads/task/"+q.id) != "" || strings.Contains(string(log), "pr create") || r.ran() != 0 || exists(filepath.Join(q.dir, "ship.json")) {
		r.t.Errorf("something was shipped: %s", log)
	}
}

// A tip with two merge bases with origin's main is refused before the push (pr:#362, 2026-12-24); after one merge of
// main it ships.
func TestShipRefusesTwoMergeBases(t *testing.T) {
	r := newQueueRig(t, queueShip)
	q := r.task("A", "p.txt", "p\n")
	clone := filepath.Join(t.TempDir(), "c")
	testkit.Git(t, r.main, "clone", "-q", r.origin, clone)
	commitFiles(t, clone, map[string]string{"moved.txt": "m\n"}, "moved")
	testkit.Git(t, clone, "push", "-q", "origin", "main")
	parent := q.head
	mergeMain := func() {
		testkit.Git(t, q.tree, "fetch", "-q", "origin")
		testkit.Git(t, q.tree, "merge", "-q", "--no-edit", "origin/main")
		q.head = testkit.Git(t, q.tree, "rev-parse", "HEAD")
		stopCheckWith(t, q.dir, `"head": "`+q.head+`", "dirty": false, "tree": "`+q.tree+`"`)
	}
	mergeMain()
	commitFiles(t, q.tree, map[string]string{"b.txt": "b\n"}, "more")
	q.head = testkit.Git(t, q.tree, "rev-parse", "HEAD")
	stopCheckWith(t, q.dir, `"head": "`+q.head+`", "dirty": false, "tree": "`+q.tree+`"`)
	if code, out := horde(t, "ship", "--check", q.dir); code != 0 {
		t.Fatalf("one merge base: %d %s", code, out)
	}
	testkit.Git(t, clone, "fetch", "-q", r.main, "task/A")
	testkit.Git(t, clone, "merge", "-q", "--no-ff", "-m", "merge the parent", parent)
	testkit.Git(t, clone, "push", "-q", "origin", "main")
	for _, args := range [][]string{{"ship", "--check", q.dir}, {"ship", q.dir}} {
		code, out := horde(t, args...)
		if code != 1 || !strings.Contains(out, "not accepted, nothing was run: task A: the head "+q.head+" has 2 merge bases with origin/main") ||
			!strings.Contains(out, "Merge origin/main once (a merge commit, no rebase)") {
			t.Errorf("%v: %d %s", args, code, out)
		}
	}
	if r.originRef("refs/heads/task/A") != "" || r.ran() != 0 {
		t.Error("something was pushed or run")
	}
	mergeMain()
	if code, out := horde(t, "ship", q.dir); r.ran() != 1 {
		t.Errorf("after the merge: %d %s", code, out)
	}
}

func TestShipStackedWaitsForItsParent(t *testing.T) {
	for name, c := range map[string]struct {
		base string
		push bool
	}{
		"parent branch on origin":    {"task/A", true},
		"parent branch never pushed": {"task/A", false},
		"origin/ prefix":             {"origin/task/A", true},
		"Base names main":            {"main", false},
		"another branch prefix":      {"me/feature/task/A", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newQueueRig(t, queueShip)
			a := r.task("A", "p.txt", "a\n")
			if c.push {
				testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
			}
			r.taskOn("S", "s.txt", "s\n", c.base, a.head) // a sibling holds the commit too and is not the parent
			b := r.taskOn("B", "b.txt", "b\n", c.base, a.head)
			r.refusedShip(b, "ship A first: this task is cut from its branch", "horde done "+a.dir)
		})
	}
}

func TestShipStackedRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(r *queueRig, a queueTask)
		want  string
	}{
		"parent closed": {func(r *queueRig, a queueTask) {
			testkit.Write(r.t, filepath.Join(a.dir, "closed.json"), `{"reason":"no"}`)
		}, "task A was closed and will not ship: rebase this task onto main"},
		"parent rewritten":     {func(r *queueRig, a queueTask) { r.shipped(a, r.start) }, "was rewritten after that: rebase this task onto main"},
		"unreadable ship.json": {func(r *queueRig, a queueTask) { testkit.Write(r.t, filepath.Join(a.dir, "ship.json"), "{") }, "ship.json"},
		"ship without a head":  {func(r *queueRig, a queueTask) { testkit.Write(r.t, filepath.Join(a.dir, "ship.json"), `{"ok":true}`) }, "names no shipped head"},
		"unknown shipped head": {func(r *queueRig, a queueTask) { r.shipped(a, strings.Repeat("1", 40)) }, "is not in this repository"},
		"unreadable brief": {func(r *queueRig, a queueTask) {
			r.shipped(a, a.head)
			_ = os.Remove(filepath.Join(a.dir, "brief.md"))
		}, "brief.md"},
		"unreadable grandparent": {func(r *queueRig, a queueTask) {
			r.shipped(a, a.head)
			brief := filepath.Join(a.dir, "brief.md")
			testkit.Write(r.t, brief, strings.Replace(testkit.Read(r.t, brief), "Base: main @", "Base: task/G @", 1))
			if err := os.MkdirAll(filepath.Join(r.main, ".horde", "tasks", "G"), 0o755); err != nil {
				r.t.Fatal(err)
			}
		}, filepath.Join("tasks", "G", "brief.md")},
		"failed parent ship": {func(r *queueRig, a queueTask) {
			testkit.Write(r.t, filepath.Join(a.dir, "ship.json"), `{"pr":3,"ok":false}`)
		}, "ship A first"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newQueueRig(t, queueShip)
			a := r.task("A", "p.txt", "a\n")
			b := r.taskOn("B", "b.txt", "b\n", "task/A", a.head)
			c.setup(r, a)
			r.refusedShip(b, c.want)
		})
	}
	t.Run("Base line without a readable branch", func(t *testing.T) {
		r := newQueueRig(t, queueShip)
		a := r.task("A", "p.txt", "a\n")
		b := r.taskOn("B", "b.txt", "b\n", "task/A (accepted)", a.head)
		r.refusedShip(b, "the brief's Base line names a commit but no readable branch")
	})
	t.Run("a task without any head left", func(t *testing.T) {
		r := newQueueRig(t, queueShip)
		a := r.task("A", "p.txt", "a\n")
		b := r.taskOn("B", "b.txt", "b\n", "wip", a.head) // wip was never pushed
		testkit.Write(t, filepath.Join(a.dir, "ship.json"), "{")
		testkit.Git(t, r.main, "worktree", "remove", "--force", a.tree)
		testkit.Git(t, r.main, "branch", "-q", "-D", "task/A")
		r.refusedShip(b, filepath.Join("tasks", "A", "ship.json"))
	})
	t.Run("parent went into a deleted task branch", func(t *testing.T) {
		r := newQueueRig(t, queueShip)
		a := r.taskOn("A", "p.txt", "a\n", "task/X", r.start) // its Base commit is in main, its work is not
		b := r.taskOn("B", "b.txt", "b\n", "task/A", a.head)
		r.shipped(a, a.head)
		r.refusedShip(b, "task A, which this one is stacked on, shipped into task/X", "the commit "+a.head[:12]+" this task was cut from is not proven")
	})
	t.Run("grandparent rewritten", func(t *testing.T) {
		r := newQueueRig(t, queueShip)
		g := r.task("G", "g.txt", "g\n")
		a := r.taskOn("A", "p.txt", "a\n", "task/G", g.head)
		b := r.taskOn("B", "b.txt", "b\n", "task/A", a.head)
		r.shipped(g, r.start)
		r.shipped(a, a.head)
		r.refusedShip(b, "the commit "+g.head[:12]+" task A, which this one is stacked on, was cut from")
	})
	t.Run("no parent", func(t *testing.T) {
		r := newQueueRig(t, queueShip)
		loose := commitFiles(t, r.main, map[string]string{"x.txt": "x\n"}, "not pushed")
		r.refusedShip(r.taskOn("B", "b.txt", "b\n", "main", loose), "Base commit "+loose[:12]+" is not in origin/main")
	})
	t.Run("task branch without a task", func(t *testing.T) {
		r := newQueueRig(t, queueShip)
		loose := commitFiles(t, r.main, map[string]string{"x.txt": "x\n"}, "of a removed task")
		testkit.Git(t, r.main, "push", "-q", "origin", loose+":refs/heads/task/X")
		b := r.taskOn("B", "b.txt", "b\n", "task/X", loose)
		r.refusedShip(b, "the brief's Base branch task/X is a task's, and no task here has that name")
		// merged and deleted: its commit is proven in main, so the task is an ordinary one
		testkit.Git(t, r.main, "push", "-q", "origin", loose+":refs/heads/main", ":task/X")
		if code, out := horde(t, "ship", b.dir); code != 0 || testkit.Read(t, filepath.Join(r.fake, "pr7.base")) != "main" {
			t.Errorf("%d %s", code, out)
		}
	})
	t.Run("unreadable origin", func(t *testing.T) {
		r := newQueueRig(t, queueShip)
		a := r.task("A", "p.txt", "a\n")
		b := r.taskOn("B", "b.txt", "b\n", "main", a.head)
		testkit.Git(t, r.main, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
		r.refusedShip(b, "git ls-remote --heads origin refs/heads/main")
	})
}

// After the parent's squash merge its branch is still on origin: the child goes to the parent's own base and adds only
// its own change, also when that base is not the default branch.
func TestShipStackedAfterTheParent(t *testing.T) {
	for _, into := range []string{"main", "dev"} {
		for _, line := range []string{"task/A", "main"} {
			t.Run(line+" into "+into, func(t *testing.T) {
				r := newQueueRig(t, queueShip)
				testkit.Git(t, r.main, "push", "-q", "origin", "main:dev")
				testkit.Git(t, r.main, "fetch", "-q", "origin")
				a := r.taskOn("A", "p.txt", "a\n", into, r.start)
				testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
				b := r.taskOn("B", "b.txt", "b\n", line, a.head)
				r.squash("task/A", into)
				r.shipped(a, a.head)
				code, out := horde(t, "ship", b.dir)
				if code != 0 || r.ran() != 1 || !strings.Contains(out, "\nDONE\n") || strings.Contains(out, "hint: a check") != (into != "main") {
					t.Fatalf("%d %s", code, out)
				}
				if got := testkit.Read(t, filepath.Join(r.fake, "pr7.base")); got != into {
					t.Errorf("pull request into %q, want %s", got, into)
				}
				clone := filepath.Join(t.TempDir(), "m")
				testkit.Git(t, r.main, "clone", "-q", "-b", into, r.origin, clone)
				testkit.Git(t, clone, "merge", "-q", "--no-ff", "-m", "m", "origin/task/B")
				if got := testkit.Git(t, clone, "diff", "--name-only", "HEAD^1", "HEAD"); got != "b.txt" {
					t.Errorf("the merge adds %q, want only b.txt", got)
				}
			})
		}
	}
}

// The parent shipped into rel, which then left origin: what counts is whether the child's own Base commit reached the
// default branch, and when that is not proven every form says so.
func TestShipStackedOnAGoneBaseOfTheParent(t *testing.T) {
	for _, merged := range []bool{false, true} {
		t.Run("merged "+strconv.FormatBool(merged), func(t *testing.T) {
			r := newQueueRig(t, queueShip)
			a := r.taskOn("A", "p.txt", "a\n", "rel", r.start)
			b := r.taskOn("B", "b.txt", "b\n", "task/A", a.head)
			r.shipped(a, a.head)
			want := "base: rel is gone from origin; merge into main not proven (a squash?): using main; task/A: task A has shipped"
			if merged {
				testkit.Git(t, r.main, "push", "-q", "origin", a.head+":refs/heads/main")
				want = "base: rel is gone from origin and merged into main: using main; task/A: task A has shipped"
			}
			testkit.Git(t, r.main, "push", "-q", "origin", "task/B")
			testkit.Write(t, filepath.Join(r.fake, "pr7.branch"), "task/B")
			testkit.Write(t, filepath.Join(r.fake, "pr7.base"), "main")
			for _, args := range [][]string{{"ship", "--check", b.dir}, {"ship", "--keep", b.dir, "7"}, {"ship", b.dir}} {
				if code, out := horde(t, args...); code != 0 || !strings.Contains(out, want) {
					t.Errorf("%v: %d %s", args, code, out)
				}
			}
		})
	}
}

// failLsRemote makes the n-th git ls-remote from now on fail once; the answer tells whether there was one.
func (r *queueRig) failLsRemote(n int) (reached func() bool) {
	r.t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		r.t.Fatal(err)
	}
	bin, count := r.t.TempDir(), filepath.Join(r.fake, "ls-remote")
	testkit.Executable(r.t, filepath.Join(bin, "git"), `#!/bin/sh
case " $* " in *" ls-remote "*)
  echo x >> "`+count+`"
  [ "$(wc -l < "`+count+`")" -eq `+strconv.Itoa(n)+` ] && { echo "fatal: network down" >&2; exit 128; } ;;
esac
exec "`+real+`" "$@"
`)
	r.t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return func() bool {
		b, _ := os.ReadFile(count)
		return strings.Count(string(b), "x") >= n
	}
}

// Whichever one git ls-remote fails, a stacked task never ships into its parent's branch, nor into main when the parent
// went elsewhere: it goes to the parent's base or is refused.
func TestShipStackedWithOneFailedCall(t *testing.T) {
	for name, c := range map[string]struct {
		line, into string
		byHand     bool // the pull request is open already, into the wrong branch
	}{
		"parent's branch":    {"task/A", "main", false},
		"parent went to rel": {"main", "rel", false},
		"opened by hand":     {"task/A", "main", true},
	} {
		t.Run(name, func(t *testing.T) {
			refused := 0
			for n, more := 1, true; more; n++ {
				t.Run(strconv.Itoa(n), func(t *testing.T) {
					r := newQueueRig(t, queueShip)
					testkit.Git(t, r.main, "push", "-q", "origin", "main:rel")
					a := r.taskOn("A", "p.txt", "a\n", c.into, r.start)
					testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
					b := r.taskOn("B", "b.txt", "b\n", c.line, a.head)
					r.shipped(a, a.head)
					args := []string{"ship", b.dir}
					if c.byHand {
						testkit.Git(t, r.main, "push", "-q", "origin", "task/B")
						testkit.Write(t, filepath.Join(r.fake, "pr7.branch"), "task/B")
						testkit.Write(t, filepath.Join(r.fake, "pr7.base"), c.line)
						args = append(args, "7")
					}
					reached := r.failLsRemote(n)
					code, out := horde(t, args...)
					more = reached()
					base, _ := os.ReadFile(filepath.Join(r.fake, "pr7.base"))
					if c.byHand && (code == 0 || r.ran() != 0) || !c.byHand && len(base) > 0 && string(base) != c.into {
						t.Errorf("pull request into %q: %d %s", base, code, out)
					}
					if code != 0 {
						refused++
					}
				})
			}
			if refused == 0 {
				t.Error("no failed call refused: the fake git was not used")
			}
		})
	}
}

// A pull request opened by hand into the parent's branch would merge there after the parent has shipped.
func TestShipStackedRefusesAPRIntoTheParentsBranch(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a := r.task("A", "p.txt", "a\n")
	b := r.taskOn("B", "b.txt", "b\n", "task/A", a.head)
	testkit.Git(t, r.main, "push", "-q", "origin", "task/A", "task/B")
	r.shipped(a, a.head)
	testkit.Write(t, filepath.Join(r.fake, "pr7.branch"), "task/B")
	testkit.Write(t, filepath.Join(r.fake, "pr7.base"), "task/A")
	if code, out := horde(t, "ship", b.dir, "7"); code != 1 || !strings.Contains(out, "targets task/A, not main") || r.ran() != 0 {
		t.Errorf("%d %s", code, out)
	}
}

// Ship command merge, no remote: the same refusal, then a merge into the parent's base and a full cleanup.
func TestShipStackedMergeCommand(t *testing.T) {
	r := newQueueRig(t, "merge")
	testkit.Git(t, r.main, "remote", "remove", "origin")
	a := r.task("A", "p.txt", "a\n")
	b := r.taskOn("B", "b.txt", "b\n", "task/A", a.head)
	if code, out := horde(t, "ship", b.dir); code != 1 || !strings.Contains(out, "ship A first") {
		t.Fatalf("%d %s", code, out)
	}
	if code, out := horde(t, "ship", a.dir); code != 0 {
		t.Fatalf("parent: %d %s", code, out)
	}
	code, out := horde(t, "ship", b.dir)
	if code != 0 || !strings.Contains(out, "into main\n") || !strings.Contains(out, "done: ok") {
		t.Fatalf("child: %d %s", code, out)
	}
}

// An ordinary task on a main that moved passes, also when the local origin/main is behind the brief's Base.
func TestShipOrdinaryTaskOnAMovedMain(t *testing.T) {
	r := newQueueRig(t, queueShip)
	next := commitFiles(t, r.main, map[string]string{"n.txt": "n\n"}, "next")
	testkit.Git(t, r.main, "push", "-q", "origin", "main")
	testkit.Git(t, r.main, "update-ref", "refs/remotes/origin/main", r.start)
	r.task("A", "p.txt", "a\n")
	b := r.taskOn("B", "b.txt", "b\n", "main", next)
	commitFiles(t, r.main, map[string]string{"n2.txt": "n\n"}, "moved on")
	testkit.Git(t, r.main, "push", "-q", "origin", "main")
	testkit.Git(t, r.main, "update-ref", "refs/remotes/origin/main", r.start)
	if code, out := horde(t, "ship", b.dir); code != 0 || r.ran() != 1 {
		t.Fatalf("%d %s", code, out)
	}
}

func TestShipTasksNamesTheStackedWay(t *testing.T) {
	r := newQueueRig(t, queueShip)
	testkit.Git(t, r.main, "push", "-q", "origin", "main:dev")
	a, b := r.task("A", "p.txt", "a\n"), r.taskOn("B", "b.txt", "b\n", "dev", r.start)
	if code, out := horde(t, "ship", "--tasks", a.dir, b.dir); code != 1 || !strings.Contains(out, "ship the parent first, then the child") {
		t.Errorf("%d %s", code, out)
	}
}

// The parent shipped into the branch of a task that has not shipped itself: the child waits for that one.
func TestShipStackedWaitsForItsGrandparent(t *testing.T) {
	for _, push := range []bool{true, false} {
		for _, line := range []string{"task/A", "main"} {
			t.Run(line+" pushed "+strconv.FormatBool(push), func(t *testing.T) {
				r := newQueueRig(t, queueShip)
				g := r.task("G", "g.txt", "g\n")
				if push {
					testkit.Git(t, r.main, "push", "-q", "origin", "task/G")
				}
				a := r.taskOn("A", "p.txt", "a\n", "task/G", g.head)
				r.shipped(a, a.head)
				b := r.taskOn("B", "b.txt", "b\n", line, a.head)
				r.refusedShip(b, "ship G first", "horde done "+g.dir)
			})
		}
	}
}

// Ship command merge beside an origin: the --tasks build refuses as every other form does.
func TestShipTasksBuildRefusesShipCommandMerge(t *testing.T) {
	r := newQueueRig(t, "merge")
	a := r.task("A", "p.txt", "a\n")
	b, c := r.taskOn("B", "b.txt", "b\n", "task/A", a.head), r.taskOn("C", "c.txt", "c\n", "task/A", a.head)
	code, out := horde(t, "ship", "--tasks", b.dir, c.dir)
	if code != 1 || !strings.Contains(out, "Ship command: merge") || exists(filepath.Join(r.fake, "pr7.branch")) || r.originRef("refs/heads/integration/*") != "" {
		t.Errorf("%d %s", code, out)
	}
}

// horde done records the branch tip it proved, so a child cut from a commit after the parent's claim ships.
func TestShipStackedOnACommitAfterTheParentsClaim(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a := r.task("A", "p.txt", "a\n")
	tip := commitFiles(t, a.tree, map[string]string{"doc.md": "d\n"}, "docs after the claim")
	b := r.taskOn("B", "b.txt", "b\n", "task/A", tip)
	commitFiles(t, r.main, map[string]string{"moved.txt": "m\n"}, "moved")
	testkit.Git(t, r.main, "cherry-pick", "-x", a.head, tip) // proven by patch only: main never holds the tip itself
	testkit.Git(t, r.main, "push", "-q", "origin", "main")
	if code, out := horde(t, "done", a.dir); code != 0 {
		t.Fatalf("done: %d %s", code, out)
	}
	if m := readShip(t, filepath.Join(a.dir, "ship.json")); m["tip"] != tip || m["head"] != a.head {
		t.Errorf("the record holds %v, want the tip %s", m, tip)
	}
	if code, out := horde(t, "ship", b.dir); code != 0 || testkit.Read(t, filepath.Join(r.fake, "pr7.base")) != "main" {
		t.Errorf("%d %s", code, out)
	}
}

// With a parent that cannot be read, a child merged only into the parent's branch is neither recorded nor cleaned up,
// closed or not, until the parent can be read.
func TestDoneStackedOnAnUnreadableParent(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a := r.task("A", "p.txt", "a\n")
	b := r.taskOn("B", "b.txt", "b\n", "task/A", a.head)
	testkit.Git(t, a.tree, "merge", "-q", "--no-ff", "-m", "merge B", "task/B")
	testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
	testkit.Write(t, filepath.Join(a.dir, "ship.json"), "{")
	var said strings.Builder // horde watch reports only a "done: no record: " line, and starts its clock by it
	if recorded, _ := ship.CleanupIfMerged(b.dir, &said); recorded || !strings.Contains(said.String(), "done: no record: the task this one was cut from cannot be read: ") {
		t.Errorf("watch: %v %s", recorded, said.String())
	}
	code, out := horde(t, "done", b.dir)
	if code != 1 || !strings.Contains(out, "done: left everything: ") || !strings.Contains(out, "ship.json") || exists(filepath.Join(b.dir, "ship.json")) || !exists(b.tree) {
		t.Errorf("%d %s", code, out)
	}
	if code, out := horde(t, "close", b.dir, "not needed"); !exists(b.tree) {
		t.Errorf("close: %d %s", code, out)
	}
	_ = os.Remove(filepath.Join(a.dir, "ship.json"))
	if code, out := horde(t, "done", b.dir); exists(b.tree) {
		t.Errorf("readable again: %d %s", code, out)
	}
}

// The parent's shipped head is not in this repository (pruned, or pushed from elsewhere): its pull request brings it.
func TestShipStackedFetchesTheParentsHead(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a := r.task("A", "p.txt", "a\n")
	testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
	b := r.taskOn("B", "b.txt", "b\n", "task/A", a.head)
	clone := filepath.Join(t.TempDir(), "c")
	testkit.Git(t, r.main, "clone", "-q", "-b", "task/A", r.origin, clone)
	head := commitFiles(t, clone, map[string]string{"fix.txt": "f\n"}, "fix round")
	testkit.Git(t, clone, "push", "-q", "origin", "HEAD:refs/pull/3/head")
	r.shipped(a, head)
	if code, out := horde(t, "ship", b.dir); code != 0 || r.ran() != 1 {
		t.Errorf("%d %s", code, out)
	}
}
