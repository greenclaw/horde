package horde

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

func goodReport() map[string]any {
	return map[string]any{
		"task_id": "T1", "status": "success", "summary": "done",
		"stages": []any{
			map[string]any{"name": "spec_vs_code_check", "status": "done", "evidence": "read"},
			map[string]any{"name": "implement", "status": "done"},
			map[string]any{"name": "checks", "status": "done"},
		},
		"done_when": []any{
			map[string]any{"check": "go test ./...", "kind": "command", "result": "pass", "evidence": ""},
			map[string]any{"check": "the thing works", "kind": "behaviour", "result": "pass", "evidence": "saw it"},
			map[string]any{"check": "none", "kind": "behaviour", "result": "pass", "evidence": "no smoke"},
		},
		"changed_files": []any{}, "decisions_made": []any{}, "deviations": []any{}, "shared_file_requests": []any{},
		"residual_risk": []any{}, "reading_list": []any{}, "lessons": []any{},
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

func checkNoLedger(t *testing.T, taskDir string, extra ...string) (int, string) {
	return horde(t, append([]string{"report", "check", taskDir, "--no-ledger"}, extra...)...)
}

func wantProblem(t *testing.T, taskDir, substr string, extra ...string) {
	t.Helper()
	code, out := checkNoLedger(t, taskDir, extra...)
	if code != 1 || !strings.Contains(out, substr) {
		t.Errorf("want exit 1 with %q; got %d:\n%s", substr, code, out)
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
	var names []string
	for _, s := range r["stages"].([]any) {
		m := s.(map[string]any)
		names = append(names, m["name"].(string))
		if m["status"] != "" {
			t.Errorf("stage status must be empty: %v", m)
		}
	}
	if strings.Join(names, ",") != "spec_vs_code_check,implement,checks" {
		t.Errorf("stages: %v", names)
	}
	dw := r["done_when"].([]any)
	if len(dw) != 2 { // "Smoke: none" yields nothing
		t.Fatalf("done_when: %v", dw)
	}
	for i, want := range [][2]string{{"go test ./...", "command"}, {"the thing works", "behaviour"}} {
		m := dw[i].(map[string]any)
		if m["check"] != want[0] || m["kind"] != want[1] || m["result"] != "" || m["evidence"] != "" {
			t.Errorf("done_when[%d]: %v", i, m)
		}
	}
	if _, ok := r["reading_list"]; ok {
		t.Error("reading_list must not be in the skeleton")
	}
	for _, s := range r["stages"].([]any) {
		if _, ok := s.(map[string]any)["evidence"]; ok {
			t.Errorf("stage evidence must not be in the skeleton: %v", s)
		}
	}
	for _, k := range []string{"changed_files", "decisions_made", "deviations", "shared_file_requests", "residual_risk", "lessons"} {
		if a, ok := r[k].([]any); !ok || len(a) != 0 {
			t.Errorf("%s must be an empty array, got %#v", k, r[k])
		}
	}
	if code, _ := checkNoLedger(t, taskDir); code != 1 {
		t.Error("the skeleton must not pass the check")
	}
}

func TestNonStringStatusIsNamed(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	// null too: `report new` writes "", so a null was typed by someone.
	for body, got := range map[string]string{`{"status":5}`: "got a number", `{"status":null}`: "got null"} {
		testkit.Write(t, filepath.Join(taskDir, "report.json"), body)
		code, out := checkNoLedger(t, taskDir)
		if code != 1 || !strings.Contains(out, "status: must be a string") || !strings.Contains(out, got) || strings.Contains(out, "unfilled skeleton") {
			t.Errorf("%s: %d\n%s", body, code, out)
		}
	}
}

func TestNonStringSummaryIsNamed(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	testkit.Write(t, filepath.Join(taskDir, "report.json"), `{"status":"","summary":5}`)
	code, out := checkNoLedger(t, taskDir)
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

// Rule 1 (schema).
func TestReportCheckAcceptsGoodReport(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport()
	r["extra_key"] = 1
	writeReport(t, taskDir, r)
	if code, out := checkNoLedger(t, taskDir); code != 0 || strings.TrimSpace(out) != "ok" {
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestReportCheckAcceptsReportWithoutUnreadFields(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport() // the good report above has both: it covers the older form
	delete(r, "reading_list")
	for _, s := range r["stages"].([]any) {
		delete(s.(map[string]any), "evidence")
	}
	writeReport(t, taskDir, r)
	if code, out := checkNoLedger(t, taskDir); code != 0 || strings.TrimSpace(out) != "ok" {
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestReportSchemaViolations(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(r map[string]any)
		want   string
	}{
		{"status words", func(r map[string]any) { r["status"] = "done" }, "status: expected one of success, partial_success, blocked, failed"},
		{"empty summary", func(r map[string]any) { r["summary"] = "" }, "summary"},
		{"stages object", func(r map[string]any) { r["stages"] = map[string]any{"a": "b"} },
			`stages: expected an array of {name,status}, got an object; run "horde report new" for the skeleton`},
		{"done_when object", func(r map[string]any) { r["done_when"] = map[string]any{"a": "b"} },
			`done_when: expected an array of {check,kind,result,evidence}, got an object`},
		{"missing array", func(r map[string]any) { delete(r, "lessons") }, "lessons: required"},
		{"array of numbers", func(r map[string]any) { r["decisions_made"] = []any{1} }, "decisions_made[0]: expected a string"},
		{"stage status", func(r map[string]any) { r["stages"].([]any)[0].(map[string]any)["status"] = "ok" }, "stages[0].status: expected one of done, skipped, n/a"},
		{"skipped without reason", func(r map[string]any) { r["stages"].([]any)[0].(map[string]any)["status"] = "n/a" }, "stages[0].reason"},
		{"kind", func(r map[string]any) { r["done_when"].([]any)[0].(map[string]any)["kind"] = "cmd" }, "done_when[0].kind: expected one of command, behaviour"},
		{"result", func(r map[string]any) { r["done_when"].([]any)[0].(map[string]any)["result"] = "ok" }, "done_when[0].result: expected one of pass, fail, skipped"},
		{"behaviour needs evidence", func(r map[string]any) { r["done_when"].([]any)[1].(map[string]any)["evidence"] = "" }, "done_when[1].evidence"},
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
	_, out := checkNoLedger(t, taskDir)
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

// Rule 2.
func TestTaskIdMustMatchDirectory(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport()
	r["task_id"] = "OTHER"
	writeReport(t, taskDir, r)
	wantProblem(t, taskDir, `task_id: "OTHER" is not the task directory name "T1"`)
}

// Rule 3.
func TestStageAttestation(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport()
	r["stages"] = []any{map[string]any{"name": "implement", "status": "done"}}
	writeReport(t, taskDir, r)
	wantProblem(t, taskDir, `stages: missing "spec_vs_code_check"`)
	_, out := checkNoLedger(t, taskDir)
	if !strings.Contains(out, `missing "checks"`) || strings.Contains(out, "fix_rounds") || strings.Contains(out, "package_review") {
		t.Errorf("only executor-owned stages except Fix rounds: %s", out)
	}
}

func TestStageNamesAreNormalised(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport()
	r["stages"] = []any{
		map[string]any{"name": "Spec-vs-code check", "status": "done"},
		map[string]any{"name": " IMPLEMENT ", "status": "done"},
		map[string]any{"name": "checks", "status": "done"},
	}
	writeReport(t, taskDir, r)
	if code, out := checkNoLedger(t, taskDir); code != 0 {
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestMissingBriefIsAProblem(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	writeReport(t, taskDir, goodReport())
	os.Remove(filepath.Join(taskDir, "brief.md"))
	wantProblem(t, taskDir, "brief.md")
}

// Rule 4.
func TestSuccessNeedsEveryCheckPassingAndNoSkippedStage(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport()
	r["done_when"].([]any)[0].(map[string]any)["result"] = "fail"
	writeReport(t, taskDir, r)
	wantProblem(t, taskDir, `status is success but done_when[0] "go test ./..." has result fail`)
	r["status"] = "partial_success"
	writeReport(t, taskDir, r)
	if code, out := checkNoLedger(t, taskDir); code != 0 {
		t.Errorf("partial_success may carry a failing check: %s", out)
	}
	r = goodReport()
	s := r["stages"].([]any)[0].(map[string]any)
	s["status"], s["reason"] = "skipped", "no time"
	writeReport(t, taskDir, r)
	wantProblem(t, taskDir, `status is success but required stage "spec_vs_code_check" is skipped`)
}

// --accept replaces rule 7: the lead needs a stop check recorded for exactly this report.
func TestAcceptNeedsAStopCheckOfThisReport(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	writeReport(t, taskDir, goodReport())
	acc := func() (int, string) { return horde(t, "report", "check", taskDir, "--accept") }
	if code, out := acc(); code != 1 || !strings.Contains(out, "no stop check recorded") {
		t.Errorf("%d %s", code, out)
	}
	stop := filepath.Join(taskDir, "stop-check.json")
	testkit.Write(t, stop, `{"ok": true, "checked_at": "2020-01-01T00:00:00Z", "report_sha256": "`+report.FileSum(filepath.Join(taskDir, "report.json"))+`"}`)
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
	testkit.Write(t, stop, `{"ok": false, "gave_up": true, "problems": ["ledger: broken thing"]}`)
	if code, out := acc(); code != 1 || !strings.Contains(out, "gave up") || !strings.Contains(out, "ledger: broken thing") {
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

// Default mode is the executor's pre-check: every session's ledger, no stop-check rule, freshness of the current directory.
func TestDefaultCheckReadsEveryLedgerOfTheMainCheckout(t *testing.T) {
	mainDir, taskDir := testkit.CheckFixture(t)
	writeReport(t, taskDir, goodReport())
	dir := filepath.Join(mainDir, ".horde", "ledger")
	os.MkdirAll(dir, 0o755)
	testkit.Write(t, filepath.Join(dir, "A.jsonl"), ledgerLine(t, time.Now(), true, "other"))
	testkit.Write(t, filepath.Join(dir, "B.jsonl"), ledgerLine(t, time.Now(), true, "go test ./..."))
	testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": false, "gave_up": true}`)
	if code, out := horde(t, "report", "check", taskDir); code != 0 || strings.TrimSpace(out) != "ok" {
		t.Errorf("%d %s", code, out)
	}
	os.Remove(filepath.Join(dir, "B.jsonl"))
	if code, out := horde(t, "report", "check", taskDir); code != 1 || !strings.Contains(out, "never ran") {
		t.Errorf("%d %s", code, out)
	}
}

// Rule 8: the brief's command checks must be in the report with kind command.
func TestBriefCommandChecksMustBeInTheReport(t *testing.T) {
	const want = `done_when: the brief's command check "go test ./..."`
	cases := map[string]func(r map[string]any){
		"empty done_when": func(r map[string]any) { r["done_when"] = []any{} },
		"relabelled":      func(r map[string]any) { r["done_when"].([]any)[0].(map[string]any)["kind"] = "behaviour" },
		"deleted": func(r map[string]any) {
			r["done_when"] = r["done_when"].([]any)[1:]
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			_, taskDir := testkit.TaskFixture(t)
			r := goodReport()
			mutate(r)
			r["status"] = "partial_success"
			writeReport(t, taskDir, r)
			wantProblem(t, taskDir, want)
		})
	}
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport()
	r["status"] = "partial_success"
	r["done_when"].([]any)[0].(map[string]any)["result"] = "fail"
	writeReport(t, taskDir, r)
	if code, out := checkNoLedger(t, taskDir); code != 0 {
		t.Errorf("a failed command check is allowed in a partial report: %s", out)
	}
}

func TestCommandCheckMustBeOneCommand(t *testing.T) {
	for _, c := range []string{"cd x && go test ./...", "go test ./... | tail", "a; b"} {
		_, taskDir := testkit.TaskFixture(t)
		r := goodReport()
		r["done_when"] = append(r["done_when"].([]any), map[string]any{"check": c, "kind": "command", "result": "pass", "evidence": ""})
		writeReport(t, taskDir, r)
		wantProblem(t, taskDir, "a command check must be one command")
	}
}

func TestLeadSmokeNeedsNoReportRow(t *testing.T) {
	for _, bullet := range []string{"none (the lead runs it)", "§bin/horde init§"} {
		_, taskDir := testkit.TaskFixture(t)
		brief := strings.Replace(testkit.SampleBrief, "- Smoke: none", "- Smoke: "+bullet, 1)
		testkit.Write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(brief, "§", "`"))
		if code, out := horde(t, "report", "new", taskDir); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if got := testkit.Read(t, filepath.Join(taskDir, "report.json")); strings.Contains(got, strings.Trim(bullet, "§")) {
			t.Errorf("%q: the skeleton has a Smoke item:\n%s", bullet, got)
		}
		r := goodReport()
		r["done_when"] = r["done_when"].([]any)[:2]
		writeReport(t, taskDir, r)
		if code, out := checkNoLedger(t, taskDir); code != 0 {
			t.Errorf("%q: success without a Smoke row refused: %s", bullet, out)
		}
	}
}

// --accept names the status; a valid report that says blocked or failed is not accepted work.
func TestAcceptSaysTheStatusAndRefusesBlockedOrFailed(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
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
		if c.status != "success" { // the success-only rules stay out of the way
			r["done_when"] = []any{
				map[string]any{"check": "go test ./...", "kind": "command", "result": "skipped"},
				map[string]any{"check": "the thing works", "kind": "behaviour", "result": "skipped", "evidence": "not reached"},
				map[string]any{"check": "none", "kind": "behaviour", "result": "skipped", "evidence": "n/a"},
			}
		}
		writeReport(t, taskDir, r)
		testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "checked_at": "2020-01-01T00:00:00Z", "report_sha256": "`+report.FileSum(filepath.Join(taskDir, "report.json"))+`"}`)
		code, out := horde(t, "report", "check", taskDir, "--accept")
		if code != c.code || strings.TrimSpace(out) != c.want {
			t.Errorf("%s: want %d %q, got %d %q", c.status, c.code, c.want, code, out)
		}
		if code, out := checkNoLedger(t, taskDir); code != 0 || strings.TrimSpace(out) != "ok" {
			t.Errorf("%s: the default mode is unchanged: %d %q", c.status, code, out)
		}
	}
}

// A lead's edit of a Post-accept path after the stop check does not void it; any other edit still does.
func TestAcceptExemptsPostAcceptPathsFromTheClock(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	start := time.Now().Add(-time.Hour)
	checked := start.Add(10 * time.Minute)
	later := start.Add(20 * time.Minute)
	put := func(rel, content string, at time.Time) {
		t.Helper()
		p := filepath.Join(mainDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, p, content)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	put("main.go", "package main\n", start)
	put("old.go", "package main\n", start)
	put("docs/x.md", "x\n", start)
	put("docs/y.md", "y\n", start)
	testkit.Git(t, mainDir, "add", "-A")
	testkit.Git(t, mainDir, "commit", "-q", "-m", "files")
	brief := filepath.Join(taskDir, "brief.md")
	testkit.Write(t, brief, "Base: main @ "+strings.TrimSpace(testkit.Git(t, mainDir, "rev-parse", "HEAD"))+"\n"+testkit.Read(t, brief))
	// The task deleted a code file before its claim and lists it: that does not switch the exemption off.
	testkit.Git(t, mainDir, "rm", "-q", "old.go")
	testkit.Git(t, mainDir, "commit", "-q", "-m", "delete old.go")
	r := goodReport()
	r["changed_files"] = []any{"old.go (deleted)", "main.go"}
	stopCheck := func(r map[string]any) {
		t.Helper()
		writeReport(t, taskDir, r)
		head := strings.TrimSpace(testkit.Git(t, mainDir, "rev-parse", "HEAD"))
		sc := map[string]any{"ok": true, "checked_at": checked.Format(time.RFC3339Nano), "head": head,
			"report_sha256": report.FileSum(filepath.Join(taskDir, "report.json")), "tree": mainDir}
		data, _ := json.Marshal(sc)
		testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), string(data))
	}
	stopCheck(r)
	profile := filepath.Join(mainDir, ".horde", "profile.md")
	acc := func() (int, string, string) {
		t.Helper()
		var out, errb strings.Builder
		code := run([]string{"report", "check", "--accept", taskDir}, &out, &errb)
		return code, out.String(), errb.String()
	}
	refused := func(label, name, why string) {
		t.Helper()
		code, out, errb := acc()
		// why follows the stop check's time directly, so an empty why proves today's text, with no clause.
		want := regexp.MustCompile(regexp.QuoteMeta(name) + ` changed at \S+, after the stop check at \S+` + regexp.QuoteMeta(why) + "; the executor must claim completion again")
		if code != 1 || !want.MatchString(out+errb) {
			t.Errorf("%s: want a refusal naming %s%s: %d %s%s", label, name, why, code, out, errb)
		}
	}

	put("docs/x.md", "changed\n", later)
	put("docs/y.md", "changed\n", later.Add(time.Second))
	refused("no Post-accept paths key", "docs/y.md", "")
	testkit.Write(t, profile, "Post-accept paths: none\n")
	refused("Post-accept paths none", "docs/y.md", "")
	testkit.Write(t, profile, "Post-accept paths: docs/** <!-- c -->\n")
	if code, out, errb := acc(); code != 0 || strings.Contains(out, "exempt") ||
		!strings.Contains(errb, "note: changed after the stop check, exempt as Post-accept paths: ") || !strings.Contains(errb, "docs/x.md") || !strings.Contains(errb, "docs/y.md") {
		t.Errorf("docs-only edit: want acceptance with a stderr note naming both files: %d stdout=%q stderr=%q", code, out, errb)
	}

	// A symlink outside the globs is code even when it points into the docs.
	if err := os.Symlink("docs/x.md", filepath.Join(mainDir, "link.go")); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, mainDir, "add", "link.go")
	refused("code symlink into docs", "docs/x.md", "")
	testkit.Git(t, mainDir, "rm", "-q", "-f", "link.go")

	// A code file deleted after the stop check switches the exemption off.
	testkit.Git(t, mainDir, "rm", "-q", "main.go")
	refused("a code deletion after the stop check", "docs/y.md", " (Post-accept paths exemption off: main.go is gone)")
	testkit.Git(t, mainDir, "checkout", "-q", "HEAD", "--", "main.go")
	if err := os.Chtimes(filepath.Join(mainDir, "main.go"), start, start); err != nil {
		t.Fatal(err)
	}

	put("main.go", "package main // 2\n", later.Add(-time.Minute))
	refused("code and docs edits", "main.go", "")
	testkit.Git(t, mainDir, "checkout", "-q", "docs")
	refused("code edit", "main.go", "")
	testkit.Git(t, mainDir, "checkout", "-q", "main.go")
	if err := os.Chtimes(filepath.Join(mainDir, "main.go"), start, start); err != nil {
		t.Fatal(err)
	}

	// Listed code removed after the claim by an amend, or left untracked and removed: the exemption is off.
	put("new.go", "package main\n", start)
	testkit.Git(t, mainDir, "add", "new.go")
	testkit.Git(t, mainDir, "commit", "-q", "-m", "new.go")
	r3 := goodReport()
	r3["changed_files"] = []any{"old.go (deleted)", "main.go", "new.go"}
	stopCheck(r3)
	testkit.Git(t, mainDir, "rm", "-q", "new.go")
	testkit.Git(t, mainDir, "commit", "-q", "--amend", "--allow-empty", "-m", "amended")
	put("docs/x.md", "changed\n", later)
	refused("listed code removed by an amend", "docs/x.md", " (Post-accept paths exemption off: new.go is gone)")
	testkit.Git(t, mainDir, "checkout", "-q", "docs")
	testkit.Git(t, mainDir, "reset", "-q", "--soft", "HEAD~1")
	put("main.go", "package main\n", start)
	put("new.go", "package main\n", start) // untracked
	stopCheck(r3)
	if err := os.Remove(filepath.Join(mainDir, "new.go")); err != nil {
		t.Fatal(err)
	}
	put("docs/x.md", "changed\n", later)
	refused("listed untracked code removed", "docs/x.md", " (Post-accept paths exemption off: new.go is gone)")
}

// Without a readable time of the check nothing says whether a file changed after it: refused, naming the field.
func TestAcceptRefusesWithoutAReadableCheckedAt(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	writeReport(t, taskDir, goodReport())
	sum := report.FileSum(filepath.Join(taskDir, "report.json"))
	for _, at := range []string{"", `"checked_at": "", `, `"checked_at": "yesterday", `} {
		testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, `+at+`"tree": "`+mainDir+`", "report_sha256": "`+sum+`"}`)
		if code, out := horde(t, "report", "check", taskDir, "--accept"); code != 1 || !strings.Contains(out, "checked_at") || !strings.Contains(out, "claim completion again") {
			t.Errorf("%q: %d %s", at, code, out)
		}
	}
}
