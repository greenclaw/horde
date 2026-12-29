package hooks

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// Only the Report line or the done sentinel claims completion: naming report.json in passing does not.
func TestCompletionClaimNeedsTheReportLine(t *testing.T) {
	for msg, want := range map[string]bool{
		"Done.\n\nReport: /r/.horde/tasks/T1/report.json":              true,
		"Report: `/r/.horde/tasks/T1/report.json`":                     true,
		"**Report:** /r/.horde/tasks/T1/report.json":                   true,
		"**Report**: /r/.horde/tasks/T1/report.json":                   true,
		"report: ~/r/.horde/tasks/T1/report.json":                      true,
		"Report: .horde/tasks/T1/report.json":                          true,
		"Report: [report.json](/r/.horde/tasks/T1/report.json)":        true,
		"Report: </r/a b/.horde/tasks/T1/report.json>":                 true,
		"Report: /Users/x/My Project/.horde/tasks/T/report.json":       true,
		"Report:\n/r/.horde/tasks/T1/report.json\nTests pass.":         false, // one line only
		"Report:\nreport.json is not filled yet":                       false,
		"Report: /x/log pending, then report.json":                     false,
		"Report: report.json":                                          true,
		"finished\n===AGENTDECK_DONE=== status=ok summary=x":           true,
		"===AGENTDECK_DONE=== status=fail summary=x":                   false,
		"waiting for the tests, then I fill report.json":               false,
		"I will end with `Report: <path to report.json>`.":             false,
		"The report is valid; report.json is written, the suite runs.": false,
		"Report: the suite still runs, report.json comes after it":     false,
		"": false,
	} {
		if got := completionClaim(msg); got != want {
			t.Errorf("%q: claim %v, want %v", msg, got, want)
		}
	}
}

// claimAt runs the stop hook on a claim from wt with a valid report of the present form.
func claimAt(t *testing.T, mainDir, wt, taskDir string) string {
	t.Helper()
	testkit.Write(t, filepath.Join(taskDir, "report.json"), `{"task_id": "T1", "status": "success", "summary": "done",
 "decisions_made": [], "deviations": [], "shared_file_requests": [], "residual_risk": [], "lessons": []}`)
	_, out := hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, mainDir), testkit.Claim, map[string]any{"cwd": wt}))
	return out
}

// Nothing committed: the head has no commit of its own and the tree is not clean, whatever the report lists.
func TestStopRefusesNothingCommitted(t *testing.T) {
	for _, c := range []struct {
		name, mode, method string
		do                 func(t *testing.T, mainDir, wt string)
		refused            bool
	}{
		{"an untracked file at Base", "session", "ultra-dev", untracked, true},
		{"an edited file at Base", "session", "dev", func(t *testing.T, _, wt string) { testkit.Write(t, filepath.Join(wt, "a.txt"), "edited\n") }, true},
		{"fast-forwarded onto a newer Base branch", "session", "dev", func(t *testing.T, mainDir, wt string) {
			testkit.Git(t, mainDir, "commit", "-q", "--allow-empty", "-m", "main moved")
			testkit.Git(t, wt, "merge", "-q", "--ff-only", "main")
			untracked(t, mainDir, wt)
		}, true},
		// accepted by the owner: work that lies elsewhere (another checkout, a stash) passes the hook
		{"a clean tree at Base", "session", "dev", func(*testing.T, string, string) {}, false},
		{"only an ignored file", "session", "dev", func(t *testing.T, mainDir, wt string) {
			testkit.Write(t, filepath.Join(mainDir, ".git", "info", "exclude"), "new.go\n")
			untracked(t, mainDir, wt)
		}, false},
		{"a commit of its own and an untracked file", "session", "dev", func(t *testing.T, mainDir, wt string) {
			testkit.Git(t, wt, "commit", "-q", "--allow-empty", "-m", "work")
			untracked(t, mainDir, wt)
		}, false},
		{"subagent", "subagent", "dev", untracked, false},
		{"research", "session", "research", untracked, false},
		{"review", "session", "review", untracked, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			testkit.FbHome(t)
			mainDir, taskDir := testkit.TaskFixture(t)
			wt := filepath.Join(filepath.Dir(mainDir), "wt")
			base := testkit.Git(t, wt, "rev-parse", "HEAD")
			brief := filepath.Join(taskDir, "brief.md")
			testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "\n", "\nBase: main @ "+base[:7]+"\n## Run config\nMode: "+c.mode+"\nMethodology: "+c.method+"\n", 1))
			c.do(t, mainDir, wt)
			out := claimAt(t, mainDir, wt, taskDir)
			sc, written := readStopCheck(t, taskDir)
			if !c.refused {
				if out != "" || !written || !sc.OK {
					t.Fatalf("want accepted: %q %+v", out, sc)
				}
				return
			}
			if !strings.Contains(out, "nothing committed: head "+testkit.Git(t, wt, "rev-parse", "--short=7", "HEAD")+" has no commit beyond Base "+base[:7]+"; commit your work") ||
				!strings.Contains(out, "move scratch files to "+taskDir) {
				t.Fatalf("want the nothing-committed refusal: %s", out)
			}
			if strings.Contains(out, "missing or invalid") || strings.Contains(out, "horde report new") {
				t.Errorf("the refusal must not send the executor back to the report: %s", out)
			}
			if written {
				t.Fatalf("stop-check.json written: %+v", sc)
			}
		})
	}
}

// A brief that cannot be read tells neither Mode nor Base: the claim is refused with the reason, not passed unchecked.
func TestStopRefusesAnUnreadableBrief(t *testing.T) {
	testkit.FbHome(t)
	mainDir, taskDir := testkit.TaskFixture(t)
	wt := filepath.Join(filepath.Dir(mainDir), "wt")
	untracked(t, mainDir, wt)
	brief := filepath.Join(taskDir, "brief.md")
	if err := os.Chmod(brief, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(brief, 0o644) })
	out := claimAt(t, mainDir, wt, taskDir)
	if _, written := readStopCheck(t, taskDir); written || !strings.Contains(out, "Stop refused: brief.md: ") || !strings.Contains(out, "permission denied") {
		t.Fatalf("want a refusal that names the brief: %q, stop check written %v", out, written)
	}
}

func untracked(t *testing.T, _, wt string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wt, "new.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStopDirtyCountsUntrackedNotIgnored(t *testing.T) {
	for file, dirty := range map[string]bool{"scratch.txt": true, "build.log": false} {
		mainDir, taskDir := testkit.TaskFixture(t)
		wt := filepath.Join(filepath.Dir(mainDir), "wt")
		testkit.Write(t, filepath.Join(mainDir, ".git", "info", "exclude"), "*.log\n")
		testkit.Git(t, wt, "commit", "-q", "--allow-empty", "-m", "work")
		testkit.Write(t, filepath.Join(wt, file), "x\n")
		if out := claimAt(t, mainDir, wt, taskDir); out != "" {
			t.Fatalf("%s: refused: %s", file, out)
		}
		if sc, ok := readStopCheck(t, taskDir); !ok || !sc.OK || sc.Dirty != dirty {
			t.Errorf("%s: stop-check %+v, want ok and dirty=%v", file, sc, dirty)
		}
	}
}

func TestStopHookQuotesReportCommandsForSpacedPath(t *testing.T) {
	testkit.FbHome(t)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mainDir := filepath.Join(parent, "my repo")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, mainDir, "init", "-q", "-b", "main")
	testkit.Git(t, mainDir, "config", "user.email", "t@example.com")
	testkit.Git(t, mainDir, "config", "user.name", "t")
	testkit.Write(t, filepath.Join(mainDir, "a.txt"), "a\n")
	testkit.Git(t, mainDir, "add", "a.txt")
	testkit.Git(t, mainDir, "commit", "-q", "-m", "init")
	taskDir := filepath.Join(mainDir, ".horde", "tasks", "T1")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), "# Task T1\nMode: session\nMethodology: dev\n## Stage owners\nImplement: executor\n## Done when\n- ok\n")
	_, out := hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, mainDir), testkit.Claim, map[string]any{"cwd": mainDir}))
	var dec struct{ Reason string }
	if err := json.Unmarshal([]byte(out), &dec); err != nil {
		t.Fatalf("bad hook JSON %q: %v", out, err)
	}
	for _, prefix := range []string{"`horde report new ", "`horde report check "} {
		_, rest, ok := strings.Cut(dec.Reason, prefix)
		if !ok {
			t.Fatalf("missing %q in %q", prefix, dec.Reason)
		}
		arg, _, _ := strings.Cut(rest, "`")
		split, err := exec.Command("sh", "-c", `printf '%s\0' `+arg).Output()
		if err != nil {
			t.Fatalf("sh split %q failed: %v", arg, err)
		}
		if got := strings.Split(strings.TrimSuffix(string(split), "\x00"), "\x00"); len(got) != 1 || got[0] != taskDir {
			t.Errorf("%s%s split to %q, want [%q]", prefix, arg, got, taskDir)
		}
	}
}
