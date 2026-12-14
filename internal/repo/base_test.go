package repo

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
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
			if base, note := EffectiveBase(context.Background(), main, "A", a); base != c.base || note != c.note {
				t.Errorf("got %q, %q; want %q, %q", base, note, c.base, c.note)
			}
		})
	}
}

// A failing ls-remote is a network error, not a deleted branch; no origin remote or an unusable name keeps the branch.
func TestEffectiveBaseKeepsTheBranch(t *testing.T) {
	main, a := stackedOrigin(t, 1, "merge", true)
	if base, note := EffectiveBase(context.Background(), main, "A", ""); base != "main" || !strings.Contains(note, "not proven") {
		t.Errorf("no Base commit: got %q, %q; want main, not proven", base, note)
	}
	for name, c := range map[string]struct{ branch, sha string }{"option": {"-A", a}, "refspec": {"A:x", a}} {
		if base, note := EffectiveBase(context.Background(), main, c.branch, c.sha); base != c.branch || note != "" {
			t.Errorf("%s: got %q, %q", name, base, note)
		}
	}
	testkit.Git(t, main, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	if base, note := EffectiveBase(context.Background(), main, "A", a); base != "A" || note != "" {
		t.Errorf("ls-remote failing: got %q, %q", base, note)
	}
	testkit.Git(t, main, "remote", "remove", "origin")
	if base, note := EffectiveBase(context.Background(), main, "A", a); base != "A" || note != "" {
		t.Errorf("no origin: got %q, %q", base, note)
	}
}
