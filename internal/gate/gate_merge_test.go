package gate

import (
	"fmt"
	"strings"
	"testing"
)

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
