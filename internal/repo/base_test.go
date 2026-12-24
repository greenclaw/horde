package repo

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// stackedOrigin is a main checkout with a bare origin whose branch A holds commits on top of main (a.txt, plus a2.txt
// with two); land then lands A on origin as mode says (merge: a merge commit; squash: one squashed commit; none:
// nothing), moves main on with c.txt and, with del, deletes A on origin. It returns the main checkout and A's tip.
func stackedOrigin(t *testing.T, commits int, mode string, del bool) (main, a string) {
	t.Helper()
	main, _ = testkit.Repo(t)
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, main, "clone", "-q", "--bare", main, bare)
	testkit.Git(t, main, "remote", "add", "origin", bare)
	c := filepath.Join(t.TempDir(), "c")
	testkit.Git(t, main, "clone", "-q", "-b", "main", bare, c)
	testkit.Git(t, c, "checkout", "-q", "-b", "A")
	for i, f := range []string{"a.txt", "a2.txt"}[:commits] {
		testkit.Write(t, filepath.Join(c, f), f+"\n")
		testkit.Git(t, c, "add", f)
		testkit.Git(t, c, "commit", "-q", "-m", "A "+string(rune('1'+i)))
	}
	testkit.Git(t, c, "push", "-q", "origin", "A")
	a = testkit.Git(t, c, "rev-parse", "HEAD")
	testkit.Git(t, main, "fetch", "-q", "origin")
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
	testkit.Git(t, c, "push", "-q", "origin", "main")
	if del {
		testkit.Git(t, c, "push", "-q", "origin", "--delete", "A")
	}
	return main, a
}

func TestEffectiveBase(t *testing.T) {
	const note = "base: A is gone from origin and merged into main: using main"
	const unproven = "base: A is gone from origin; merge into main not proven (a squash?): using main"
	for name, c := range map[string]struct {
		commits    int
		mode       string
		del        bool
		base, note string
	}{
		"merged and deleted":            {1, "merge", true, "main", note},
		"squashed and deleted":          {1, "squash", true, "main", note},
		"deleted, not merged":           {1, "none", true, "main", unproven},
		"merged, still on origin":       {1, "merge", false, "A", ""},
		"two commits squashed, deleted": {2, "squash", true, "main", unproven}, // git cherry proves no multi-commit squash: the default branch all the same
	} {
		t.Run(name, func(t *testing.T) {
			main, a := stackedOrigin(t, c.commits, c.mode, c.del)
			b := EffectiveBase(context.Background(), main, "A", a)
			if b.Name != c.base || b.Note != c.note || b.Gone != c.del || b.Unproven != (c.note == unproven) || b.Err != nil {
				t.Errorf("got %+v; want %q, %q", b, c.base, c.note)
			}
		})
	}
}

// FindParent tells a task's parent from its siblings, from tasks cut later and from closed or merged-in work, and
// EffectiveBase follows a chain of shipped parents to the base of the first.
func TestFindParentAndChain(t *testing.T) {
	main, start := testkit.Repo(t) // no origin: the local branches stand in
	start = testkit.Git(t, main, "rev-parse", "HEAD")
	task := func(id, branch, base, sha, from string) (head string) {
		testkit.Git(t, main, "checkout", "-q", "-b", branch, from)
		testkit.Write(t, filepath.Join(main, "work-"+id), id)
		testkit.Git(t, main, "add", "work-"+id)
		testkit.Git(t, main, "commit", "-q", "-m", id)
		head = testkit.Git(t, main, "rev-parse", "HEAD")
		testkit.Git(t, main, "checkout", "-q", "main")
		if err := os.MkdirAll(filepath.Join(main, ".horde", "tasks", id), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(main, ".horde", "tasks", id, "brief.md"), "# Task "+id+": x\nBase: "+base+" @ "+sha+"\n\n## Objective\n")
		return head
	}
	ship := func(id, json string) { testkit.Write(t, filepath.Join(main, ".horde", "tasks", id, "ship.json"), json) }
	p := task("P", "me/task/P", "dev", start, start)
	b := task("B", "task/B", "main", p, p)
	task("A", "task/A", "main", p, p) // a sibling, first by name
	task("C", "task/C", "task/B", b, b)

	find := func(branch, sha string) Parent {
		t.Helper()
		got, err := FindParent(context.Background(), main, branch, sha)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := find("main", start); got.Stacked {
		t.Errorf("ordinary: %+v", got)
	}
	if got := find("main", p); !got.Stacked || filepath.Base(got.Dir) != "P" || got.Holds {
		t.Errorf("by commit: %+v", got)
	}
	// neither a stray file nor a directory whose files cannot be read hides the parent
	testkit.Write(t, filepath.Join(main, ".horde", "tasks", ".DS_Store"), "x")
	if err := os.MkdirAll(filepath.Join(main, ".horde", "tasks", "0-old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := find("gone", start); got.Dir != "" || !got.Gone {
		t.Errorf("a stray file: %+v", got)
	}
	ship("0-old", "{")
	if got := find("main", p); filepath.Base(got.Dir) != "P" {
		t.Errorf("beside unreadable entries: %+v", got)
	}
	_ = os.Remove(filepath.Join(main, ".horde", "tasks", "0-old", "ship.json"))
	if got := find("main", b[:9]); filepath.Base(got.Dir) != "B" {
		t.Errorf("by short commit: %+v", got)
	}
	if got := find("task/gone", b); filepath.Base(got.Dir) != "B" {
		t.Errorf("no task of that name: %+v", got)
	}
	ship("P", `{"ok":true,"head":"`+p+`"}`)
	ship("B", `{"ok":true,"head":"`+start+`","pr_head":"`+start+`","tip":"`+b+`"}`) // an integration pull request: tip counts
	if got := EffectiveBase(context.Background(), main, "task/B", b); got.Name != "dev" || got.Err != nil || !strings.Contains(got.Note, "cut from task B, which has shipped: using dev") {
		t.Errorf("chain: %+v", got)
	}
	ship("P", "{")
	// the gate prints the note alone, so it must carry the error and the branch still used
	if got := EffectiveBase(context.Background(), main, "task/B", b); got.Err == nil || got.Name != "task/B" || !strings.HasPrefix(got.Note, "warning: base: task/B: ") || !strings.HasSuffix(got.Note, "; using task/B") {
		t.Errorf("unreadable grandparent: %+v", got)
	}
	if got := EffectiveBase(context.Background(), main, "main", "deadbeef"); got.Err == nil || !strings.Contains(got.Note, "not a commit here") {
		t.Errorf("unknown Base commit: %+v", got)
	}
	// two briefs that name each other end
	testkit.Write(t, filepath.Join(main, ".horde", "tasks", "B", "brief.md"), "# Task B: x\nBase: task/B @ "+b+"\n")
	if got := EffectiveBase(context.Background(), main, "task/B", b); got.Err == nil || !strings.Contains(got.Err.Error(), "stacked tasks") {
		t.Errorf("cycle: %+v", got)
	}
}

// A shipped into rel, which left origin without reaching main: A's own Base commit is in main, the commit the child was
// cut from is not, so the base stays unproven and the note says so.
func TestEffectiveBaseOfAParentWithAGoneBase(t *testing.T) {
	for _, mode := range []string{"none", "merge"} {
		main, a := stackedOrigin(t, 2, mode, true)
		dir := filepath.Join(main, ".horde", "tasks", "A")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(dir, "brief.md"), "# Task A: x\nBase: rel @ "+testkit.Git(t, main, "rev-parse", "main")+"\n")
		testkit.Write(t, filepath.Join(dir, "ship.json"), `{"ok":true,"head":"`+a+`"}`)
		b := EffectiveBase(context.Background(), main, "task/A", a)
		if b.Name != "main" || !b.Gone || b.Unproven != (mode == "none") || b.Err != nil || !strings.HasPrefix(b.Note, "base: rel is gone from origin") || !strings.HasSuffix(b.Note, "; task/A: task A has shipped") {
			t.Errorf("%s: %+v", mode, b)
		}
	}
}

// The origin/ prefix is dropped for the lookup, as ship and done drop it: a live origin/A is not gone, and the name
// stays as written.
func TestEffectiveBaseOriginPrefix(t *testing.T) {
	main, a := stackedOrigin(t, 1, "merge", false)
	if b := EffectiveBase(context.Background(), main, "origin/A", a); b.Name != "origin/A" || b.Note != "" || b.Gone {
		t.Errorf("live origin/A: %+v", b)
	}
	main, a = stackedOrigin(t, 1, "merge", true)
	if b := EffectiveBase(context.Background(), main, "origin/A", a); b.Name != "main" || b.Unproven {
		t.Errorf("gone origin/A: %+v", b)
	}
}

// No Base commit is not proven; a git failure inside the proof (an unknown commit) is named in the note, not called a
// squash; both hold the ship for the lead.
func TestEffectiveBaseUnprovenNotes(t *testing.T) {
	main, _ := stackedOrigin(t, 1, "merge", true)
	if b := EffectiveBase(context.Background(), main, "A", ""); b.Name != "main" || !b.Unproven || !strings.Contains(b.Note, "not proven (a squash?)") {
		t.Errorf("no Base commit: %+v", b)
	}
	if b := EffectiveBase(context.Background(), main, "A", "deadbeef"); b.Name != "main" || !b.Unproven || !strings.Contains(b.Note, "merge into main not checked (") {
		t.Errorf("unknown commit: %+v", b)
	}
}

// A failing ls-remote is a network error, not a deleted branch: the branch as written, the error named; no origin
// remote or an unusable name keeps the branch silently.
func TestEffectiveBaseKeepsTheBranch(t *testing.T) {
	main, a := stackedOrigin(t, 1, "merge", true)
	for name, branch := range map[string]string{"option": "-A", "refspec": "A:x"} {
		if b := EffectiveBase(context.Background(), main, branch, a); b.Name != branch || b.Note != "" || b.Err != nil {
			t.Errorf("%s: %+v", name, b)
		}
	}
	testkit.Git(t, main, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	if b := EffectiveBase(context.Background(), main, "A", a); b.Name != "A" || b.Note != "" || b.Gone || b.Err == nil || !strings.Contains(b.Err.Error(), "git ls-remote --heads origin refs/heads/A") {
		t.Errorf("ls-remote failing: %+v", b)
	}
	testkit.Git(t, main, "remote", "remove", "origin")
	if b := EffectiveBase(context.Background(), main, "A", a); b.Name != "A" || b.Note != "" || b.Err != nil {
		t.Errorf("no origin: %+v", b)
	}
}
