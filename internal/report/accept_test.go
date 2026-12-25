package report

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestAcceptClockFlag(t *testing.T) {
	mainDir := testkit.InitRepo(t)
	testkit.Write(t, filepath.Join(mainDir, "a.txt"), "one\n")
	testkit.Git(t, mainDir, "add", "a.txt")
	testkit.Git(t, mainDir, "commit", "-q", "-m", "init")
	base := testkit.Git(t, mainDir, "rev-parse", "HEAD")

	testkit.Write(t, filepath.Join(mainDir, "a.txt"), "two\n")
	testkit.Git(t, mainDir, "add", "a.txt")
	testkit.Git(t, mainDir, "commit", "-q", "-m", "change")
	head := testkit.Git(t, mainDir, "rev-parse", "HEAD")

	taskDir := filepath.Join(mainDir, ".horde", "tasks", "T1")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), "# Task T1\nTicket: t:#1  Base: main @ "+base+"\n\n## Done when\n- Behaviour: works\n")

	writeReport := func(status string) {
		t.Helper()
		b, err := json.Marshal(map[string]any{
			"task_id": "T1", "status": status, "summary": "done",
			"stages":               []any{map[string]any{"name": "implement", "status": "done"}},
			"done_when":            []any{map[string]any{"check": "works", "kind": "behaviour", "result": "pass", "evidence": "ok"}},
			"changed_files":        []any{"a.txt"},
			"decisions_made":       []any{},
			"deviations":           []any{},
			"shared_file_requests": []any{},
			"residual_risk":        []any{},
			"reading_list":         []any{},
			"lessons":              []any{},
		})
		if err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(taskDir, "report.json"), string(b))
	}
	writeStop := func(sc StopCheck) {
		t.Helper()
		b, err := json.Marshal(sc)
		if err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), string(b))
	}

	writeReport("success")
	sum := FileSum(filepath.Join(taskDir, "report.json"))
	// checked_at is before a.txt's modification time
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	writeStop(StopCheck{OK: true, CheckedAt: past, ReportSHA256: sum, Tree: mainDir, Head: head})

	var out, errBuf bytes.Buffer
	if _, code := Accept(taskDir, &out, &errBuf, true); code != 1 || !strings.Contains(out.String(), "after the stop check at ") {
		t.Fatalf("clock=true should refuse newer file: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if sc, code := Accept(taskDir, &out, &errBuf, false); code != 0 || sc.Head != head || strings.TrimSpace(out.String()) != "ok, status: success" {
		t.Fatalf("clock=false should accept: code=%d sc=%+v out=%q err=%q", code, sc, out.String(), errBuf.String())
	}

	// clock=false still enforces stop-check failure, gave_up, report hash and status.
	for name, tc := range map[string]struct {
		sc     StopCheck
		status string
		want   string
	}{
		"gave_up": {StopCheck{OK: true, GaveUp: true, Problems: []string{"boom"}, CheckedAt: past, ReportSHA256: sum, Tree: mainDir, Head: head}, "success", "gave up"},
		"not_ok":  {StopCheck{OK: false, CheckedAt: past, ReportSHA256: sum, Tree: mainDir, Head: head}, "success", "did not pass"},
		"changed": {StopCheck{OK: true, CheckedAt: past, ReportSHA256: "deadbeef", Tree: mainDir, Head: head}, "success", "report.json changed after the stop check"},
		"blocked": {StopCheck{OK: true, CheckedAt: past, ReportSHA256: "", Tree: mainDir, Head: head}, "blocked", "not accepted: the executor reports status blocked"},
	} {
		t.Run(name, func(t *testing.T) {
			writeReport(tc.status)
			if tc.sc.ReportSHA256 == "" {
				tc.sc.ReportSHA256 = FileSum(filepath.Join(taskDir, "report.json"))
			}
			writeStop(tc.sc)
			out.Reset()
			errBuf.Reset()
			if _, code := Accept(taskDir, &out, &errBuf, false); code != 1 || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("clock=false %s: code=%d out=%q want=%q", name, code, out.String(), tc.want)
			}
		})
	}
}
