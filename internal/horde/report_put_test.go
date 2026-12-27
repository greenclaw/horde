package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func skeletonLine(taskDir string) string {
	return "report.json is the unfilled skeleton: fill it (status, summary), then run horde report check " + taskDir + "; " + fillLine
}

const fillLine = "fill: status one of success|partial_success|blocked|failed; success means that every Done-when line holds on the last commit and every stage of the executor is done; otherwise the status is partial_success and deviations names what does not hold or was not run"

// putStdin runs horde report put with the given stdin.
func putStdin(t *testing.T, input string, args ...string) (int, string) {
	t.Helper()
	old := stdin
	stdin = strings.NewReader(input)
	defer func() { stdin = old }()
	return horde(t, append([]string{"report", "put"}, args...)...)
}

func TestReportPutFromStdinAndFile(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	path := filepath.Join(taskDir, "report.json")
	code, out := putStdin(t, `{"a":1}`, taskDir)
	if code != 0 || strings.TrimSpace(out) != "written: "+path || testkit.Read(t, path) != `{"a":1}` {
		t.Fatalf("stdin: %d %q", code, out)
	}
	src := filepath.Join(t.TempDir(), "mine.json")
	testkit.Write(t, src, `{"b":2}`)
	if code, out = putStdin(t, "", taskDir, src); code != 0 || testkit.Read(t, path) != `{"b":2}` {
		t.Fatalf("file: %d %q", code, out)
	}
	if m, _ := filepath.Glob(filepath.Join(taskDir, ".horde-tmp-*")); len(m) != 0 {
		t.Errorf("temp files left: %v", m)
	}
}

func TestReportPutRefusals(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	path := filepath.Join(taskDir, "report.json")
	testkit.Write(t, path, `{"keep":1}`)
	noBrief := t.TempDir()
	big := `{"x":"` + strings.Repeat("a", 1<<20) + `"}`
	cases := []struct{ name, dir, in, want string }{
		{"no brief", noBrief, `{}`, "brief.md"},
		{"empty", taskDir, "  \n", "empty"},
		{"not an object", taskDir, `[1]`, "JSON object"},
		{"not json", taskDir, `nope`, "JSON object"},
		{"too big", taskDir, big, "1 MB"},
	}
	for _, c := range cases {
		code, out := putStdin(t, c.in, c.dir)
		if code != 1 || !strings.Contains(out, c.want) || strings.Count(strings.TrimSpace(out), "\n") != 0 {
			t.Errorf("%s: want one line with %q, exit 1; got %d %q", c.name, c.want, code, out)
		}
	}
	if testkit.Read(t, path) != `{"keep":1}` {
		t.Error("a refused put must leave the existing report alone")
	}
	if _, err := os.Stat(filepath.Join(noBrief, "report.json")); err == nil {
		t.Error("a refused put wrote a file")
	}
}

func TestReportPutReplacesExistingReport(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	writeReport(t, taskDir, goodReport())
	if code, out := putStdin(t, `{"new":true}`, taskDir); code != 0 {
		t.Fatal(out)
	}
	if got := testkit.Read(t, filepath.Join(taskDir, "report.json")); got != `{"new":true}` {
		t.Errorf("not replaced: %s", got)
	}
}

func TestUnfilledSkeletonIsOneLine(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	if code, out := horde(t, "report", "new", taskDir); code != 0 {
		t.Fatal(out)
	}
	code, out := checkReport(t, taskDir)
	if code != 1 || strings.TrimSpace(out) != skeletonLine(taskDir) {
		t.Errorf("want exactly the skeleton line; got %d:\n%s", code, out)
	}
}

func TestStopSaysSkeletonInOneLine(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	horde(t, "report", "new", taskDir)
	_, out := hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, mainDir), testkit.Claim, nil))
	d, reason := decision(t, out)
	if d != "block" || !strings.Contains(reason, skeletonLine(taskDir)) || strings.Contains(reason, "summary: ") {
		t.Errorf("reason: %s", reason)
	}
}

func TestStatusWithOtherEmptyFieldsKeepsFieldProblems(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	r := goodReport()
	r["summary"] = ""
	writeReport(t, taskDir, r)
	code, out := checkReport(t, taskDir)
	if code != 1 || strings.Contains(out, "unfilled skeleton") || !strings.Contains(out, "summary: must not be empty") {
		t.Errorf("want field-by-field problems; got %d:\n%s", code, out)
	}
}
