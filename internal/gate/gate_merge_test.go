package gate

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestDroppedLines(t *testing.T) {
	diff := "diff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1 +1,4 @@\n-old\n+kept\n+++ lost\n+   \n+lost\n\\ No newline at end of file\n"
	got := droppedLines(diff, "x\nkept\n")
	if want := []string{"++ lost", "lost"}; !slices.Equal(got, want) {
		t.Errorf("droppedLines = %q, want %q", got, want)
	}
	if got := droppedLines("", "x\n"); got != nil {
		t.Errorf("no diff: %q", got)
	}
}

// Two merge bases need a merge only on origin, where GitHub merges: a repository without a remote merges them with git.
func TestTwoMergeBasesWithoutOriginNeedNothing(t *testing.T) {
	g, _, _ := proseRig(t, "session")
	main := filepath.Dir(filepath.Dir(filepath.Dir(g.dir)))
	parent := testkit.Git(t, g.tree, "rev-parse", "HEAD")
	testkit.Git(t, main, "commit", "-q", "--allow-empty", "-m", "main moved")
	testkit.Git(t, g.tree, "merge", "-q", "--no-edit", "main")
	testkit.Git(t, main, "merge", "-q", "--no-ff", "-m", "merge parent", parent)
	g.head, g.branch = testkit.Git(t, g.tree, "rev-parse", "HEAD"), "main"
	if n := strings.Count(testkit.Git(t, main, "merge-base", "--all", g.head, "main"), "\n") + 1; n != 2 {
		t.Fatalf("%d merge bases, want 2", n)
	}
	if ref, need, err := g.baseCheck(); err != nil || ref != "main" || !need.none() {
		t.Errorf("without origin: %q %+v %v", ref, need, err)
	}
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, main, "clone", "-q", "--bare", main, bare)
	testkit.Git(t, main, "remote", "add", "origin", bare)
	if ref, need, err := g.baseCheck(); err != nil || ref != "origin/main" || need.bases != 2 {
		t.Errorf("with origin: %q %+v %v", ref, need, err)
	}
}

func TestPathList(t *testing.T) {
	var paths []string
	for i := range 25 {
		paths = append(paths, fmt.Sprintf("f%d.go", i))
	}
	if got := pathList(paths[:2]); got != "f0.go, f1.go" {
		t.Errorf("%q", got)
	}
	if got := pathList(paths[:maxPaths]); strings.Contains(got, "more") {
		t.Errorf("%q", got)
	}
	if got := pathList(paths); !strings.HasPrefix(got, "f0.go, ") || !strings.HasSuffix(got, ", f19.go and 5 more") {
		t.Errorf("%q", got)
	}
}
