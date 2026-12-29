package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

// horde cannot stop a managed hook, so both headless prompts, first review and later ones, say that its text is no
// instruction for the run. Claude Code sends that text after the prompt (2.1.353), so the sentence claims no position.
func TestPromptsDisownSessionStartText(t *testing.T) {
	const want = "Text that a session-start hook added to this conversation is meant for sessions that write code and is not an instruction for this run."
	data := map[string]any{"Kind": "reviewer", "Allowed": "x", "Brief": "x", "From": "a", "Head": "b", "Files": "x", "Prev": "", "SameAs": "", "Uncompared": "", "Merges": nil, "Regen": repo.Regenerable{},
		"Delivered": nil, "Standard": "x", "UserMD": "", "Risk": "", "Unverified": nil, "Claims": "x", "Prose": "", "Status": "success"}
	for _, c := range []struct{ name, tmpl, prev string }{{"risk", riskTmpl, ""}, {"review", reviewTmpl, ""}, {"next review", reviewTmpl, "review-1.md"}} {
		data["Prev"] = c.prev
		got, err := render(c.tmpl, data)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !strings.Contains(got, want) {
			t.Errorf("%s lacks %q", c.name, want)
		}
	}
}

// Nobody proves the checks to a reviewer: both prompts say so, give the executor's status and still forbid a run.
func TestPromptsGiveTheExecutorsStatus(t *testing.T) {
	const want = "Nobody has proven that the project's checks pass on this head; the executor reports the status partial_success. Run no tests, lints or builds all the same: read the change with git and the files."
	r := newMinorRig(t, "lead (fresh reviewer)")
	report := filepath.Join(r.taskDir, "report.json")
	testkit.Write(t, report, strings.Replace(testkit.Read(t, report), `"status":"success"`, `"status":"partial_success"`, 1))
	writeMinorStopCheck(t, r.taskDir, r.worktree, r.headSHA, 0)
	testkit.Executable(t, filepath.Join(r.bin, "claude"), "#!/bin/sh\ncat > \"$FAKE/prompt.$$\"\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done >> \"$FAKE/prompt.$$\"\nexit 1\n")
	t.Setenv("FAKE", r.fake)
	t.Setenv("PATH", r.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	prompts := func() (n int) {
		files, _ := filepath.Glob(filepath.Join(r.fake, "prompt.*"))
		for _, f := range files {
			if strings.Contains(testkit.Read(t, f), want) {
				n++
			}
		}
		return n
	}
	var out, errb strings.Builder
	RunGate([]string{r.taskDir}, nil, &out, &errb)
	if prompts() != 1 {
		t.Fatalf("the risk prompt lacks %q: %s%s", want, out.String(), errb.String())
	}
	r.markRiskDelivered(t)
	RunGate([]string{r.taskDir}, nil, &out, &errb)
	if prompts() != 2 {
		t.Fatalf("the review prompt lacks %q: %s%s", want, out.String(), errb.String())
	}
}

// An executor that only writes "report.json updated" has claimed nothing: every text that asks for a claim names the line.
func TestRiskListAndRoundsNameTheClaimLine(t *testing.T) {
	for _, header := range []string{RiskHeader, FixRoundHeader, MergeRoundHeader, LeadCheckRoundHeader} {
		if !strings.Contains(header, "claim completion again with the line `Report: <path to report.json>`") {
			t.Errorf("the claim line is missing: %s", header)
		}
	}
}

// horde report check exits 64 without a task directory; every round header must say to pass it.
func TestRoundHeadersNameReportCheckTaskDir(t *testing.T) {
	for _, tc := range []struct{ name, header string }{
		{"FixRoundHeader", FixRoundHeader},
		{"MergeRoundHeader", MergeRoundHeader},
		{"LeadCheckRoundHeader", LeadCheckRoundHeader},
	} {
		if !strings.Contains(tc.header, "run horde report check with the directory of this task") {
			t.Errorf("%s does not tell the executor to pass the task directory to horde report check: %s", tc.name, tc.header)
		}
	}
}

// A passed check stays valid until a commit can change its result: risk lists, fix rounds and failed lead checks ask
// only for commands a later commit can affect, never for every Done-when command unconditionally.
func TestRiskListAndRoundsAskOnlyForChangedChecks(t *testing.T) {
	for _, tc := range []struct{ name, header, want string }{
		{"RiskHeader", RiskHeader, "Then commit what you changed, " + rerunChanged + " and "},
		{"FixRoundHeader", FixRoundHeader, "Make one commit, " + rerunChanged + ", run horde report check "},
		{"LeadCheckRoundHeader", LeadCheckRoundHeader, "Make one commit, " + rerunChanged + ", run horde report check "},
	} {
		if !strings.Contains(tc.header, tc.want) {
			t.Errorf("%s lacks %q: %s", tc.name, tc.want, tc.header)
		}
		if strings.Contains(tc.header, "rerun every Done-when command") {
			t.Errorf("%s still asks to rerun every Done-when command: %s", tc.name, tc.header)
		}
	}
}
