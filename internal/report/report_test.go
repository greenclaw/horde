package report

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveTaskMissingPathNamedAsGiven(t *testing.T) {
	_, err := ResolveTask("/nonexistent/x/TASK-9")
	if err == nil || err.Error() != "no task directory /nonexistent/x/TASK-9" {
		t.Fatalf("got %v", err)
	}
	_, err = ResolveTask("NOPE-123")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(".horde", "tasks", "NOPE-123")) {
		t.Fatalf("bare id: got %v", err)
	}
}

func TestIsSkeleton(t *testing.T) {
	cases := []struct {
		name string
		r    map[string]any
		want bool
	}{
		{"empty object", map[string]any{}, true},
		{"empty status and summary", map[string]any{"status": "", "summary": ""}, true},
		{"empty status missing summary", map[string]any{"status": ""}, true},
		{"missing status empty summary", map[string]any{"summary": ""}, true},
		{"filled status", map[string]any{"status": "success", "summary": ""}, false},
		{"filled summary", map[string]any{"status": "", "summary": "done"}, false},
		{"both filled", map[string]any{"status": "success", "summary": "done"}, false},
		{"non-string status number", map[string]any{"status": float64(5)}, false},
		{"non-string status null", map[string]any{"status": nil}, false},
		{"non-string summary number", map[string]any{"status": "", "summary": float64(5)}, false},
		{"non-string summary null", map[string]any{"status": "", "summary": nil}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsSkeleton(tc.r); got != tc.want {
				t.Errorf("IsSkeleton(%v) = %v, want %v", tc.r, got, tc.want)
			}
		})
	}
}
