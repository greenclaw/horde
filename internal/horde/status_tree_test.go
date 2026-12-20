package horde

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// treeRig is a task whose one command check is claimed passed; the test runs from the package dir,
// which is a checkout other than the executor's worktree.
func treeRig(t *testing.T) *statusRig {
	t.Helper()
	r := newStatusRig(t, "TR-1", "feature/task/TR-1")
	r.commitInWorktree("a.txt", "one\n", "first commit")
	rep, _ := json.Marshal(map[string]any{
		"task_id": "TR-1", "status": "success", "summary": "done",
		"stages":        []any{map[string]any{"name": "implement", "status": "done", "evidence": "ok"}},
		"done_when":     []any{map[string]any{"check": "go test ./...", "kind": "command", "result": "pass", "evidence": "ok"}, map[string]any{"check": "it works", "kind": "behaviour", "result": "pass", "evidence": "ok"}},
		"changed_files": []string{"a.txt"}, "decisions_made": []string{}, "deviations": []string{},
		"shared_file_requests": []string{}, "residual_risk": []string{}, "reading_list": []string{}, "lessons": []string{},
	})
	testkit.Write(t, filepath.Join(r.taskDir, "report.json"), string(rep))
	return r
}

func (r *statusRig) ledger(session string, at time.Time, ok bool) {
	r.t.Helper()
	b, _ := json.Marshal(report.Entry{TS: at, OK: ok, Cmd: "go test ./...", Tree: r.worktree})
	dir := filepath.Join(r.mainDir, ".horde", "ledger")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(dir, session+".jsonl"), string(b)+"\n")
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

func TestStatusReportChecksExecutorTree(t *testing.T) {
	soon := time.Now().Add(time.Minute)
	for _, tc := range []struct {
		name  string
		setup func(r *statusRig)
		want  []string
	}{
		{"stop-check tree", func(r *statusRig) {
			r.ledger("S1", soon, true)
			r.stopCheck(report.StopCheck{OK: true, Tree: r.worktree, Session: "S1"})
		}, []string{"status=success, check=pass"}},
		{"no stop-check", func(r *statusRig) { r.ledger("S1", soon, true) }, []string{"status=success, check=pass"}},
		{"stop-check without a tree", func(r *statusRig) {
			r.ledger("S1", soon, true)
			r.stopCheck(report.StopCheck{Session: "S1"})
		}, []string{"status=success, check=pass"}},
		{"stop-check does not parse", func(r *statusRig) {
			r.ledger("S1", soon, true)
			testkit.Write(r.t, filepath.Join(r.taskDir, "stop-check.json"), "{half")
		}, []string{"status=success, check=unknown (ledger rules skipped: stop-check.json: not valid JSON"}},
		{"another session failed later", func(r *statusRig) {
			r.ledger("S1", soon, true)
			r.ledger("S2", soon.Add(time.Minute), false)
			r.stopCheck(report.StopCheck{OK: true, Tree: r.worktree, Session: "S1"})
		}, []string{"status=success, check=pass"}},
		{"changed after the pass", func(r *statusRig) { r.ledger("S1", time.Now().Add(-time.Hour), true) },
			[]string{"check=fail (", "a.txt changed at"}},
		{"gave up", func(r *statusRig) {
			r.ledger("S1", soon, true)
			r.stopCheck(report.StopCheck{GaveUp: true, Problems: []string{"first problem", "second"}, Session: "S1"})
		}, []string{"status=success, check=fail (stop hook gave up: first problem)"}},
		{"tree gone", func(r *statusRig) {
			r.ledger("S1", soon, true)
			r.stopCheck(report.StopCheck{OK: true, Tree: r.worktree + "-gone", Session: "S1"})
		}, []string{"status=success, check=unknown (ledger rules skipped: ", "-gone"}},
		{"tree path is no longer a checkout", func(r *statusRig) {
			r.ledger("S1", soon, true)
			left := filepath.Join(r.mainDir, ".worktrees", "left")
			if err := os.MkdirAll(left, 0o755); err != nil {
				r.t.Fatal(err)
			}
			r.stopCheck(report.StopCheck{OK: true, Tree: left, Session: "S1"})
		}, []string{"status=success, check=unknown (ledger rules skipped: ", "not a git checkout"}},
		// Decided limit: until the new session stops, only the session of the last stop is read.
		{"newer pass only in another session", func(r *statusRig) {
			r.ledger("S1", time.Now().Add(-time.Hour), true)
			r.ledger("S2", soon, true)
			r.stopCheck(report.StopCheck{OK: true, Tree: r.worktree, Session: "S1"})
		}, []string{"check=fail (", "a.txt changed at"}},
		{"tree unknown", func(r *statusRig) { testkit.Git(r.t, r.mainDir, "worktree", "remove", "--force", r.worktree) },
			[]string{"status=success, check=unknown (ledger rules skipped: "}},
		{"tree unknown, report invalid", func(r *statusRig) {
			testkit.Git(r.t, r.mainDir, "worktree", "remove", "--force", r.worktree)
			testkit.Write(r.t, filepath.Join(r.taskDir, "report.json"), `{"status":"success","summary":"x"}`)
		}, []string{"status=success, check=fail ("}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := treeRig(t)
			tc.setup(r)
			got := r.reportLine()
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("report line %q, want %q", got, want)
				}
			}
		})
	}
}
