package report

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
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

func TestReportNonObjectAndSkeletonNameTaskDir(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	reportPath := filepath.Join(taskDir, "report.json")
	testkit.Write(t, reportPath, "[]\n")

	var out, errOut bytes.Buffer
	if code := RunReport([]string{"check", taskDir}, strings.NewReader(""), &out, &errOut); code == 0 {
		t.Fatalf("expected check to refuse array report.json")
	}
	wantNonObj := `remove ` + reportPath + `, then run "horde report new ` + taskDir + `"`
	if !strings.Contains(out.String(), wantNonObj) {
		t.Errorf("non-object check output = %q, want substring %q", out.String(), wantNonObj)
	}

	if err := os.Remove(reportPath); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := RunReport([]string{"new", taskDir}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("report new failed (%d): %s %s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := RunReport([]string{"check", taskDir}, strings.NewReader(""), &out, &errOut); code == 0 {
		t.Fatalf("expected check to refuse unfilled skeleton")
	}
	wantSkel := `then run horde report check ` + taskDir + `;`
	if !strings.Contains(out.String(), wantSkel) {
		t.Errorf("skeleton check output = %q, want substring %q", out.String(), wantSkel)
	}
}
