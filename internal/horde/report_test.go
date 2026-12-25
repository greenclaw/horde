package horde

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

func goodReport() map[string]any {
	return map[string]any{
		"task_id": "T1", "status": "success", "summary": "done",
		"decisions_made": []any{}, "deviations": []any{}, "shared_file_requests": []any{}, "residual_risk": []any{}, "lessons": []any{},
	}
}

func writeReport(t *testing.T, taskDir string, r map[string]any) {
	t.Helper()
	b, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(taskDir, "report.json"), string(b))
}

// horde runs the CLI and returns exit code and stdout.
func horde(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errb strings.Builder
	code := run(args, &out, &errb)
	return code, out.String() + errb.String()
}

func checkReport(t *testing.T, taskDir string) (int, string) {
	return horde(t, "report", "check", taskDir)
}

func wantProblem(t *testing.T, taskDir, substr string) {
	t.Helper()
	code, out := checkReport(t, taskDir)
	if code != 1 || !strings.Contains(out, substr) {
		t.Errorf("want exit 1 with %q; got %d:\n%s", substr, code, out)
	}
}

// The ledger's flags went on 2026-12-25: they are a usage error, not silently ignored.
func TestReportCheckRefusesTheOldFlags(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	writeReport(t, taskDir, goodReport())
	for _, args := range [][]string{{"--no-ledger"}, {"--session", "S1"}, {"--ledger", "x"}, {"--fresh", "."}, {"second"}} {
		if code, out := horde(t, append([]string{"report", "check", taskDir}, args...)...); code != 64 || !strings.Contains(out, "usage: horde report new") {
			t.Errorf("%v: %d %s", args, code, out)
		}
	}
}

func TestReportNewWritesSkeleton(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	if code, out := horde(t, "report", "new", taskDir); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	var r map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(taskDir, "report.json"))), &r); err != nil {
		t.Fatal(err)
	}
	if r["task_id"] != "T1" || r["status"] != "" || r["summary"] != "" {
		t.Errorf("header: %v", r)
	}
	var keys []string
	for k := range r {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if got := strings.Join(keys, " "); got != "decisions_made deviations lessons residual_risk shared_file_requests status summary task_id" {
		t.Errorf("fields: %s", got)
	}
	for _, k := range []string{"decisions_made", "deviations", "shared_file_requests", "residual_risk", "lessons"} {
		if a, ok := r[k].([]any); !ok || len(a) != 0 {
			t.Errorf("%s must be an empty array, got %#v", k, r[k])
		}
	}
	if code, _ := checkReport(t, taskDir); code != 1 {
		t.Error("the skeleton must not pass the check")
	}
}

func TestNonStringStatusIsNamed(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	// null too: `report new` writes "", so a null was typed by someone.
	for body, got := range map[string]string{`{"status":5}`: "got a number", `{"status":null}`: "got null"} {
		testkit.Write(t, filepath.Join(taskDir, "report.json"), body)
		code, out := checkReport(t, taskDir)
		if code != 1 || !strings.Contains(out, "status: must be a string") || !strings.Contains(out, got) || strings.Contains(out, "unfilled skeleton") {
			t.Errorf("%s: %d\n%s", body, code, out)
		}
	}
}

func TestNonStringSummaryIsNamed(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	testkit.Write(t, filepath.Join(taskDir, "report.json"), `{"status":"","summary":5}`)
	code, out := checkReport(t, taskDir)
	if code != 1 || !strings.Contains(out, "summary: must be a string, got a number") || strings.Contains(out, "unfilled skeleton") {
		t.Errorf("%d\n%s", code, out)
	}
}

func TestReportNewPrintsAllowedValues(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	if code, out := horde(t, "report", "new", taskDir); code != 0 || !strings.Contains(out, fillLine+"\n") {
		t.Errorf("no fill line; got %d:\n%s", code, out)
	}
}

func TestReportNewRefusesToOverwrite(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	testkit.Write(t, filepath.Join(taskDir, "report.json"), "mine")
	if code, _ := horde(t, "report", "new", taskDir); code == 0 {
		t.Error("must refuse")
	}
	if testkit.Read(t, filepath.Join(taskDir, "report.json")) != "mine" {
		t.Error("file was overwritten")
	}
}

func TestReportNewResolvesTaskId(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	t.Chdir(mainDir)
	if code, out := horde(t, "report", "new", "T1"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(taskDir, "report.json")); err != nil {
		t.Error(err)
	}
}

func TestReportCheckAcceptsGoodReport(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport()
	check := func() {
		t.Helper()
		writeReport(t, taskDir, r)
		if code, out := checkReport(t, taskDir); code != 0 || strings.TrimSpace(out) != "ok" {
			t.Errorf("exit %d: %s", code, out)
		}
	}
	check()
	// unknown fields are ignored without a word: a report of a task open on 2026-12-25 still has these, whatever they say
	r["extra_key"], r["reading_list"] = 1, []any{}
	r["stages"] = []any{map[string]any{"name": "implement", "status": "skipped"}}
	r["done_when"] = []any{map[string]any{"check": "go test ./...", "kind": "command", "result": "fail"}}
	r["changed_files"] = "a.txt"
	check()
}

func TestReportSchemaViolations(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(r map[string]any)
		want   string
	}{
		{"status words", func(r map[string]any) { r["status"] = "done" }, "status: expected one of success, partial_success, blocked, failed"},
		{"empty summary", func(r map[string]any) { r["summary"] = "" }, "summary"},
		{"missing array", func(r map[string]any) { delete(r, "lessons") }, "lessons: required"},
		{"array of numbers", func(r map[string]any) { r["decisions_made"] = []any{1} }, "decisions_made[0]: expected a string"},
		{"task_id type", func(r map[string]any) { r["task_id"] = 5 }, "task_id: expected a string"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, taskDir := testkit.TaskFixture(t)
			r := goodReport()
			c.mutate(r)
			writeReport(t, taskDir, r)
			wantProblem(t, taskDir, c.want)
		})
	}
}

func TestEachViolationIsItsOwnLine(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport()
	r["status"], r["summary"] = "done", ""
	delete(r, "lessons")
	writeReport(t, taskDir, r)
	_, out := checkReport(t, taskDir)
	if n := len(strings.Split(strings.TrimSpace(out), "\n")); n != 3 {
		t.Errorf("want 3 lines, got %d:\n%s", n, out)
	}
}

func TestMalformedAndMissingReport(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	wantProblem(t, taskDir, "report.json")
	testkit.Write(t, filepath.Join(taskDir, "report.json"), "{nope")
	wantProblem(t, taskDir, "not valid JSON")
	testkit.Write(t, filepath.Join(taskDir, "report.json"), "[]")
	wantProblem(t, taskDir, "expected an object")
}

func TestTaskIdMustMatchDirectory(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport()
	r["task_id"] = "OTHER"
	writeReport(t, taskDir, r)
	wantProblem(t, taskDir, `task_id: "OTHER" is not the task directory name "T1"`)
}

// --accept: the lead needs a stop check recorded for exactly this report.
func TestAcceptNeedsAStopCheckOfThisReport(t *testing.T) {
	mainDir, taskDir := acceptFixture(t)
	writeReport(t, taskDir, goodReport())
	acc := func() (int, string) { return horde(t, "report", "check", taskDir, "--accept") }
	if code, out := acc(); code != 1 || !strings.Contains(out, "no stop check recorded") {
		t.Errorf("%d %s", code, out)
	}
	stop := filepath.Join(taskDir, "stop-check.json")
	tree := `"tree": "` + mainDir + `", "head": "` + testkit.Git(t, mainDir, "rev-parse", "HEAD") + `", `
	testkit.Write(t, stop, `{"ok": true, `+tree+`"checked_at": "2020-01-01T00:00:00Z", "report_sha256": "`+report.FileSum(filepath.Join(taskDir, "report.json"))+`"}`)
	if code, out := acc(); code != 0 {
		t.Errorf("%d %s", code, out)
	}
	r := goodReport()
	r["lessons"] = []any{"edited later"}
	writeReport(t, taskDir, r)
	if code, out := acc(); code != 1 || !strings.Contains(out, "changed after the stop check") {
		t.Errorf("%d %s", code, out)
	}
	testkit.Write(t, stop, `{"ok": true}`)
	if code, out := acc(); code != 1 || !strings.Contains(out, "changed after the stop check") {
		t.Errorf("a stop check without a hash proves nothing: %d %s", code, out)
	}
	testkit.Write(t, stop, `{"ok": false, "gave_up": true, "problems": ["summary: broken thing"]}`)
	if code, out := acc(); code != 1 || !strings.Contains(out, "gave up") || !strings.Contains(out, "summary: broken thing") {
		t.Errorf("%d %s", code, out)
	}
}

func TestAcceptStillAppliesTheSchemaAndTheBrief(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport()
	r["status"] = "done"
	writeReport(t, taskDir, r)
	testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "report_sha256": "`+report.FileSum(filepath.Join(taskDir, "report.json"))+`"}`)
	if code, out := horde(t, "report", "check", taskDir, "--accept"); code != 1 || !strings.Contains(out, "status:") {
		t.Errorf("%d %s", code, out)
	}
}

// acceptFixture is TaskFixture with .horde/ excluded, as horde init does: the main checkout is clean.
func acceptFixture(t *testing.T) (mainDir, taskDir string) {
	t.Helper()
	mainDir, taskDir = testkit.TaskFixture(t)
	testkit.Write(t, filepath.Join(mainDir, ".git", "info", "exclude"), ".horde/\n")
	return mainDir, taskDir
}

// --accept names the status; a valid report that says blocked or failed is not accepted work.
func TestAcceptSaysTheStatusAndRefusesBlockedOrFailed(t *testing.T) {
	mainDir, taskDir := acceptFixture(t)
	head := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	for _, c := range []struct {
		status string
		code   int
		want   string
	}{
		{"success", 0, "ok, status: success"},
		{"partial_success", 0, "ok, status: partial_success"},
		{"blocked", 1, "not accepted: the executor reports status blocked\nneeds the schema"},
		{"failed", 1, "not accepted: the executor reports status failed\nneeds the schema"},
	} {
		r := goodReport()
		r["status"], r["summary"] = c.status, "needs the schema"
		writeReport(t, taskDir, r)
		testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "tree": "`+mainDir+`", "head": "`+head+`", "checked_at": "2020-01-01T00:00:00Z", "report_sha256": "`+report.FileSum(filepath.Join(taskDir, "report.json"))+`"}`)
		code, out := horde(t, "report", "check", taskDir, "--accept")
		if code != c.code || strings.TrimSpace(out) != c.want {
			t.Errorf("%s: want %d %q, got %d %q", c.status, c.code, c.want, code, out)
		}
		if code, out := checkReport(t, taskDir); code != 0 || strings.TrimSpace(out) != "ok" {
			t.Errorf("%s: the default mode is unchanged: %d %q", c.status, code, out)
		}
	}
}
