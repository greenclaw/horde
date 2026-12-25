package horde

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// treeRig is a task with a valid report; the test runs from the package dir, a checkout other than the executor's worktree.
func treeRig(t *testing.T) *statusRig {
	t.Helper()
	r := newStatusRig(t, "TR-1", "feature/task/TR-1")
	r.commitInWorktree("a.txt", "one\n", "first commit")
	rep, _ := json.Marshal(map[string]any{
		"task_id": "TR-1", "status": "success", "summary": "done",
		"decisions_made": []string{}, "deviations": []string{},
		"shared_file_requests": []string{}, "residual_risk": []string{}, "lessons": []string{},
	})
	testkit.Write(t, filepath.Join(r.taskDir, "report.json"), string(rep))
	return r
}

func (r *statusRig) stopCheck(sc report.StopCheck) {
	r.t.Helper()
	b, _ := json.Marshal(sc)
	testkit.Write(r.t, filepath.Join(r.taskDir, "stop-check.json"), string(b))
}

// reportLine is the report field of the status output (a multi-line value joined back with newlines).
func (r *statusRig) reportLine() string {
	r.t.Helper()
	var out, errBuf bytes.Buffer
	if code := executor.RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		r.t.Fatalf("status exit %d: %s", code, errBuf.String())
	}
	var lines []string
	in := false
	for _, line := range strings.Split(out.String(), "\n") {
		switch {
		case strings.HasPrefix(line, "report: "):
			return strings.TrimPrefix(line, "report: ")
		case line == "report:":
			in = true
		case in && strings.HasPrefix(line, "  "):
			lines = append(lines, strings.TrimPrefix(line, "  "))
		case in:
			return strings.Join(lines, "\n")
		}
	}
	r.t.Fatalf("no report field in the status output: %q", out.String())
	return ""
}

// The report line is judged from the report's form alone: neither the tree nor a later edit in it plays a part.
func TestStatusReportLine(t *testing.T) {
	invalid := func(r *statusRig) {
		testkit.Write(r.t, filepath.Join(r.taskDir, "report.json"), `{"task_id":"TR-1","status":"success","summary":"x"}`)
	}
	for _, tc := range []struct {
		name  string
		setup func(r *statusRig)
		want  string
	}{
		{"no stop check", func(*statusRig) {}, "status=success, check=pass"},
		{"stop check passed, a file edited since", func(r *statusRig) {
			r.stopCheck(report.StopCheck{OK: true, Tree: r.worktree, Session: "S1"})
			testkit.Write(r.t, filepath.Join(r.worktree, "a.txt"), "later\n")
		}, "status=success, check=pass"},
		{"tree gone", func(r *statusRig) { r.stopCheck(report.StopCheck{OK: true, Tree: r.worktree + "-gone", Session: "S1"}) }, "status=success, check=pass"},
		{"stop check does not parse", func(r *statusRig) { testkit.Write(r.t, filepath.Join(r.taskDir, "stop-check.json"), "{half") }, "status=success, check=unknown (stop-check.json: invalid character 'h' looking for beginning of object key string)"},
		{"stop check cannot be read", func(r *statusRig) {
			if err := os.Mkdir(filepath.Join(r.taskDir, "stop-check.json"), 0o755); err != nil {
				r.t.Fatal(err)
			}
		}, "status=success, check=unknown (stop-check.json: is a directory)"},
		{"invalid, stop check does not parse", func(r *statusRig) {
			invalid(r)
			testkit.Write(r.t, filepath.Join(r.taskDir, "stop-check.json"), "{half")
		}, "status=success, check=fail (decisions_made: required (an array of strings, may be empty))"},
		{"invalid", invalid, "status=success, check=fail (decisions_made: required (an array of strings, may be empty))"},
		{"gave up", func(r *statusRig) {
			invalid(r)
			r.stopCheck(report.StopCheck{GaveUp: true, Problems: []string{"first problem", "second"}, Session: "S1"})
		}, "status=success, check=fail (stop hook gave up: first problem)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := treeRig(t)
			tc.setup(r)
			if got := r.reportLine(); got != tc.want {
				t.Errorf("report line %q, want %q", got, tc.want)
			}
		})
	}
}
