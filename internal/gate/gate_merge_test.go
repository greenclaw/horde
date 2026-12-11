package gate

import (
	"fmt"
	"slices"
	"strings"
	"testing"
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
