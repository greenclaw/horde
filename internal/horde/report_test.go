package horde

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sampleBrief = `# Task T1: x
## Stage owners
Spec:               lead (below)
Spec-vs-code check: executor
Implement:          executor
Checks:             executor (every "Done when" line)
Package review:     lead (fresh reviewer)
Fix rounds:         executor (same one)
Live smoke:         lead after integration

## Done when
- §go test ./...§ passes
- Behaviour: the thing works
- Smoke: none

## If blocked
x
`

// taskFixture is a main checkout with .horde/tasks/T1/brief.md.
func taskFixture(t *testing.T) (mainDir, taskDir string) {
	t.Helper()
	mainDir, _ = repo(t)
	taskDir = filepath.Join(mainDir, ".horde", "tasks", "T1")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(sampleBrief, "§", "`"))
	return mainDir, taskDir
}

// checkFixture is taskFixture run from the main checkout: a plain report check dates the files of the tree it
// runs in, which must be the fixture's, not the checkout running go test.
func checkFixture(t *testing.T) (mainDir, taskDir string) {
	t.Helper()
	mainDir, taskDir = taskFixture(t)
	t.Chdir(mainDir)
	return mainDir, taskDir
}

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
	write(t, filepath.Join(taskDir, "report.json"), string(b))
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
	_, taskDir := checkFixture(t)
	if code, out := horde(t, "report", "new", taskDir); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	var r map[string]any
	if err := json.Unmarshal([]byte(read(t, filepath.Join(taskDir, "report.json"))), &r); err != nil {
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
	for _, k := range []string{"changed_files", "decisions_made", "deviations", "shared_file_requests", "residual_risk", "reading_list", "lessons"} {
		if a, ok := r[k].([]any); !ok || len(a) != 0 {
			t.Errorf("%s must be an empty array, got %#v", k, r[k])
		}
	}
	if code, _ := checkNoLedger(t, taskDir); code != 1 {
		t.Error("the skeleton must not pass the check")
	}
}

func TestNonStringStatusIsNamed(t *testing.T) {
	_, taskDir := checkFixture(t)
	// null too: `report new` writes "", so a null was typed by someone.
	for body, got := range map[string]string{`{"status":5}`: "got a number", `{"status":null}`: "got null"} {
		write(t, filepath.Join(taskDir, "report.json"), body)
		code, out := checkNoLedger(t, taskDir)
		if code != 1 || !strings.Contains(out, "status: must be a string") || !strings.Contains(out, got) || strings.Contains(out, "unfilled skeleton") {
			t.Errorf("%s: %d\n%s", body, code, out)
		}
	}
}

func TestNonStringSummaryIsNamed(t *testing.T) {
	_, taskDir := checkFixture(t)
	write(t, filepath.Join(taskDir, "report.json"), `{"status":"","summary":5}`)
	code, out := checkNoLedger(t, taskDir)
	if code != 1 || !strings.Contains(out, "summary: must be a string, got a number") || strings.Contains(out, "unfilled skeleton") {
		t.Errorf("%d\n%s", code, out)
	}
}

func TestReportNewPrintsAllowedValues(t *testing.T) {
	_, taskDir := checkFixture(t)
	if code, out := horde(t, "report", "new", taskDir); code != 0 || !strings.Contains(out, fillLine+"\n") {
		t.Errorf("no fill line; got %d:\n%s", code, out)
	}
}

func TestReportNewRefusesToOverwrite(t *testing.T) {
	_, taskDir := checkFixture(t)
	write(t, filepath.Join(taskDir, "report.json"), "mine")
	if code, _ := horde(t, "report", "new", taskDir); code == 0 {
		t.Error("must refuse")
	}
	if read(t, filepath.Join(taskDir, "report.json")) != "mine" {
		t.Error("file was overwritten")
	}
}

func TestReportNewResolvesTaskId(t *testing.T) {
	mainDir, taskDir := checkFixture(t)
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
	_, taskDir := checkFixture(t)
	r := goodReport()
	r["extra_key"] = 1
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
			`stages: expected an array of {name,status,evidence}, got an object; run "horde report new" for the skeleton`},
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
			_, taskDir := checkFixture(t)
			r := goodReport()
			c.mutate(r)
			writeReport(t, taskDir, r)
			wantProblem(t, taskDir, c.want)
		})
	}
}

func TestEachViolationIsItsOwnLine(t *testing.T) {
	_, taskDir := checkFixture(t)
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
	_, taskDir := checkFixture(t)
	wantProblem(t, taskDir, "report.json")
	write(t, filepath.Join(taskDir, "report.json"), "{nope")
	wantProblem(t, taskDir, "not valid JSON")
	write(t, filepath.Join(taskDir, "report.json"), "[]")
	wantProblem(t, taskDir, "expected an object")
}

// Rule 2.
func TestTaskIdMustMatchDirectory(t *testing.T) {
	_, taskDir := checkFixture(t)
	r := goodReport()
	r["task_id"] = "OTHER"
	writeReport(t, taskDir, r)
	wantProblem(t, taskDir, `task_id: "OTHER" is not the task directory name "T1"`)
}

// Rule 3.
func TestStageAttestation(t *testing.T) {
	_, taskDir := checkFixture(t)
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
	_, taskDir := checkFixture(t)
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
	_, taskDir := checkFixture(t)
	writeReport(t, taskDir, goodReport())
	os.Remove(filepath.Join(taskDir, "brief.md"))
	wantProblem(t, taskDir, "brief.md")
}

// Rule 4.
func TestSuccessNeedsEveryCheckPassingAndNoSkippedStage(t *testing.T) {
	_, taskDir := checkFixture(t)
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
	_, taskDir := checkFixture(t)
	writeReport(t, taskDir, goodReport())
	acc := func() (int, string) { return horde(t, "report", "check", taskDir, "--accept") }
	if code, out := acc(); code != 1 || !strings.Contains(out, "no stop check recorded") {
		t.Errorf("%d %s", code, out)
	}
	stop := filepath.Join(taskDir, "stop-check.json")
	write(t, stop, `{"ok": true, "report_sha256": "`+fileSum(filepath.Join(taskDir, "report.json"))+`"}`)
	if code, out := acc(); code != 0 {
		t.Errorf("%d %s", code, out)
	}
	r := goodReport()
	r["lessons"] = []any{"edited later"}
	writeReport(t, taskDir, r)
	if code, out := acc(); code != 1 || !strings.Contains(out, "changed after the stop check") {
		t.Errorf("%d %s", code, out)
	}
	write(t, stop, `{"ok": true}`)
	if code, out := acc(); code != 1 || !strings.Contains(out, "changed after the stop check") {
		t.Errorf("a stop check without a hash proves nothing: %d %s", code, out)
	}
	write(t, stop, `{"ok": false, "gave_up": true, "problems": ["ledger: broken thing"]}`)
	if code, out := acc(); code != 1 || !strings.Contains(out, "gave up") || !strings.Contains(out, "ledger: broken thing") {
		t.Errorf("%d %s", code, out)
	}
}

func TestAcceptStillAppliesTheSchemaAndTheBrief(t *testing.T) {
	_, taskDir := checkFixture(t)
	r := goodReport()
	r["status"] = "done"
	writeReport(t, taskDir, r)
	write(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "report_sha256": "`+fileSum(filepath.Join(taskDir, "report.json"))+`"}`)
	if code, out := horde(t, "report", "check", taskDir, "--accept"); code != 1 || !strings.Contains(out, "status:") {
		t.Errorf("%d %s", code, out)
	}
}

// Default mode is the executor's pre-check: every session's ledger, no stop-check rule, freshness of the current directory.
func TestDefaultCheckReadsEveryLedgerOfTheMainCheckout(t *testing.T) {
	mainDir, taskDir := checkFixture(t)
	writeReport(t, taskDir, goodReport())
	dir := filepath.Join(mainDir, ".horde", "ledger")
	os.MkdirAll(dir, 0o755)
	write(t, filepath.Join(dir, "A.jsonl"), ledgerLine(t, time.Now(), true, "other"))
	write(t, filepath.Join(dir, "B.jsonl"), ledgerLine(t, time.Now(), true, "go test ./..."))
	write(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": false, "gave_up": true}`)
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
			_, taskDir := checkFixture(t)
			r := goodReport()
			mutate(r)
			r["status"] = "partial_success"
			writeReport(t, taskDir, r)
			wantProblem(t, taskDir, want)
		})
	}
	_, taskDir := checkFixture(t)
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
		_, taskDir := checkFixture(t)
		r := goodReport()
		r["done_when"] = append(r["done_when"].([]any), map[string]any{"check": c, "kind": "command", "result": "pass", "evidence": ""})
		writeReport(t, taskDir, r)
		wantProblem(t, taskDir, "a command check must be one command")
	}
}

func TestBulletChecks(t *testing.T) {
	cases := []struct{ bullet, want string }{
		{"`go vet ./...` and `go test ./...` pass in /x", "command:go vet ./...|command:go test ./..."},
		{"Tests: `go test ./...`", "command:go test ./..."},
		{"`cd x && go test ./...` passes", "command:cd x|command:go test ./..."},
		{"`a`, `b` then `c` pass", "command:a|command:b|command:c"},
		{"`a` or `b` pass", "command:a"},
		{"`FOO=1 go test ./... 2>&1` passes", "command:FOO=1 go test ./... 2>&1"},
		{"Behaviour: a path `x/y.go` is written", "behaviour:a path `x/y.go` is written"},
		{"Behaviour: `hook-said.txt` holds the refusal.", "behaviour:`hook-said.txt` holds the refusal."},
		{"behavior: `go test ./...` passes", "behaviour:`go test ./...` passes"},
		{"Tests: `go test ./...`", "command:go test ./..."},
		{"Run the skill `ultra-dev` on it", "behaviour:Run the skill `ultra-dev` on it"},
		{"Lint: `go list ./... | wc -l` prints 1", "behaviour:`go list ./... | wc -l` prints 1"},
		{"`a; b` passes", "behaviour:`a; b` passes"},
		{"`a || b` passes", "behaviour:`a || b` passes"},
		{"`go list ./... | wc -l` and `go test ./...` pass", "behaviour:`go list ./... | wc -l` and `go test ./...` pass"},
		{"`a && b | c` passes", "behaviour:`a && b | c` passes"},
		{"Smoke: none", ""},
		{"none", ""},
		{"Smoke: `bin/horde init`", "command:bin/horde init"},
		{"the output has `go test` in it", "behaviour:the output has `go test` in it"},
	}
	for _, c := range cases {
		var got []string
		for _, it := range bulletChecks(c.bullet) {
			got = append(got, it.Kind+":"+it.Check)
		}
		if g := strings.Join(got, "|"); g != c.want {
			t.Errorf("%q: got %q, want %q", c.bullet, g, c.want)
		}
	}
}

// A "Smoke:" bullet is the executor's check only when it is not "none" and Live smoke does not name someone else.
func TestSmokeItemOnlyForItsExecutorOwner(t *testing.T) {
	const lead = "Live smoke:         lead after integration"
	cases := []struct {
		owner, bullet string
		item          bool
	}{
		{lead, "Smoke: none (the lead runs it)", false},
		{lead, "Smoke: `bin/horde init`", false},
		{lead, "smoke: upload a file", false},
		{"Live smoke: none", "Smoke: `bin/horde init`", false},
		{"Live smoke:", "Smoke: `bin/horde init`", false},
		{"Live smoke: executor (the Smoke line below)", "Smoke: `bin/horde init`", true},
		{"Live smoke: executor", "Smoke: nonexistent ids return 404", true},
		{"Live smoke: executor", "Smoke: none for the executor (lead runs it)", false},
		{"Live smoke: executor", "SMOKE: none, the lead runs it", false},
		{"Live smoke: executor", "Smoke: none.", false},
		{"", "Smoke: `bin/horde init`", true},
		{"", "Smoke: none (the lead runs it)", false},
		{lead, "Behaviour: smoke is visible", true},
	}
	for _, c := range cases {
		_, taskDir := checkFixture(t)
		// Done when comes first: the filter must not depend on the section order.
		brief := "# Task T1: x\n## Done when\n- " + c.bullet + "\n## Stage owners\nImplement: executor\n" + c.owner + "\n"
		write(t, filepath.Join(taskDir, "brief.md"), brief)
		b, err := parseBrief(filepath.Join(taskDir, "brief.md"))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(b.doneWhen) == 1; got != c.item {
			t.Errorf("%q + %q: item %v, want %v (%v)", c.owner, c.bullet, got, c.item, b.doneWhen)
		}
	}
}

func TestLeadSmokeNeedsNoReportRow(t *testing.T) {
	for _, bullet := range []string{"none (the lead runs it)", "§bin/horde init§"} {
		_, taskDir := checkFixture(t)
		brief := strings.Replace(sampleBrief, "- Smoke: none", "- Smoke: "+bullet, 1)
		write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(brief, "§", "`"))
		if code, out := horde(t, "report", "new", taskDir); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if got := read(t, filepath.Join(taskDir, "report.json")); strings.Contains(got, strings.Trim(bullet, "§")) {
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
	_, taskDir := checkFixture(t)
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
		write(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "checked_at": "2020-01-01T00:00:00Z", "report_sha256": "`+fileSum(filepath.Join(taskDir, "report.json"))+`"}`)
		code, out := horde(t, "report", "check", taskDir, "--accept")
		if code != c.code || strings.TrimSpace(out) != c.want {
			t.Errorf("%s: want %d %q, got %d %q", c.status, c.code, c.want, code, out)
		}
		if code, out := checkNoLedger(t, taskDir); code != 0 || strings.TrimSpace(out) != "ok" {
			t.Errorf("%s: the default mode is unchanged: %d %q", c.status, code, out)
		}
	}
}

func TestResolveTaskMissingPathNamedAsGiven(t *testing.T) {
	_, err := resolveTask("/nonexistent/x/TASK-9")
	if err == nil || err.Error() != "no task directory /nonexistent/x/TASK-9" {
		t.Fatalf("got %v", err)
	}
	_, err = resolveTask("NOPE-123")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(".horde", "tasks", "NOPE-123")) {
		t.Fatalf("bare id: got %v", err)
	}
}
