package gate

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// devBrief is a brief whose Package review is dev-review-gate, with the Live smoke owner and Smoke bullet given.
func devBrief(owner, smoke string) string {
	if owner != "" {
		owner = "Live smoke: " + owner + "\n"
	}
	if smoke != "" {
		smoke = "- Smoke: " + smoke + "\n"
	}
	return "# Task T-1: x\nBase: main @ 0000000\n## Stage owners\nImplement: executor\n" + owner +
		"Package review: lead (dev-review-gate)\n## Done when\n- `go test ./...` passes\n" + smoke
}

func TestDevReviewCallArgs(t *testing.T) {
	for _, c := range []struct {
		name, owner, smoke, status string
		risk                       bool
		want                       string
	}{
		{"lead smoke, no risk list", "lead after integration", "none", "success", false, "pending"},
		{"lead smoke, risk list", "lead after integration", "`bin/horde init`", "success", true, "pending"},
		{"executor smoke, success", "executor", "`bin/horde init`", "success", true, "pass"},
		{"executor smoke in prose, success", "executor", "the gate prints the call", "success", false, "pass"},
		{"executor smoke, partial_success", "executor", "`bin/horde init`", "partial_success", false, "pending"},
		{"executor smoke, no status", "executor", "`bin/horde init`", "", false, "pending"},
		{"executor owner, Smoke none", "executor", "none", "success", false, "pending"},
		{"executor owner, no Smoke bullet", "executor", "", "success", false, "pending"},
		{"no Live smoke line: the executor's", "", "`bin/horde init`", "success", false, "pass"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, _, _ := proseRig(t, "session")
			testkit.Write(t, filepath.Join(g.dir, "brief.md"), devBrief(c.owner, c.smoke))
			testkit.Write(t, filepath.Join(g.dir, "report.json"), `{"status":"`+c.status+`"}`)
			risks := "none: no risk list"
			if c.risk {
				risks = filepath.Join(g.dir, riskName)
				testkit.Write(t, risks, "# Risk list\n")
			}
			branch := testkit.Git(t, g.tree, "branch", "--show-current")
			call := g.devReviewCall()
			want := map[string]any{"tree": g.tree, "branch": branch, "head": g.head, "files": []any{"b.txt"}, "testsGreen": true,
				"smoke": map[string]any{"tier": "live", "result": c.want}, "risks": risks}
			if args := printedArgs(t, call); !reflect.DeepEqual(args, want) {
				t.Errorf("args %v, want %v", args, want)
			}
			for _, want := range []string{
				"Verdict: ship", "Verdict: fix first", "- F<n> | important|minor | <file>:<line> | <text>", "No findings.", "horde review " + g.dir + " dev-review-gate",
			} {
				if !strings.Contains(call, want) {
					t.Errorf("the call lacks %s:\n%s", want, call)
				}
			}
		})
	}
}

// A Verdict line with another value is named, never read as a missing line (feedback 2026-12-10).
func TestVerdictLineNotShipOrFixFirst(t *testing.T) {
	const line = "Verdict: incomplete (live smoke pending)"
	want := `Verdict line "` + line + `" is not ship or fix first`
	g, _, _ := proseRig(t, "session")
	file := filepath.Join(g.dir, "review-dev-review-gate.md")
	testkit.Write(t, file, "- F1 | minor | a.go:1 | x\n"+line+"\n")
	if got := g.summary("dev-review-gate", file); !strings.Contains(got, want) || strings.Contains(got, "no Verdict line") {
		t.Errorf("summary %q, want it to name %q", got, want)
	}
	if p := parseReview("- F1 | minor | a.go:1 | x\n" + line); p.bad != want {
		t.Errorf("parseReview bad %q, want %q", p.bad, want)
	}
	dashed := `Verdict line "- ` + line + `" is not ship or fix first`
	for answer, want := range map[string]string{"- F1 | minor | a.go:1 | x\n- " + line: dashed, "No findings.\nVerdict: ship\nVerified: x\n" + line: want} {
		testkit.Write(t, file, answer+"\n")
		if got := g.summary("dev-review-gate", file); !strings.Contains(got, want) {
			t.Errorf("summary of %q is %q, want it to name %q", answer, got, want)
		}
	}
	if p := parseReview("- F1 | minor | a.go:1 | x\n- " + line); p.bad != dashed {
		t.Errorf("parseReview of a dashed line: bad %q", p.bad)
	}
	testkit.Write(t, file, "- F1 | minor | a.go:1 | x\n")
	if got := g.summary("dev-review-gate", file); !strings.Contains(got, "no Verdict line") {
		t.Errorf("summary %q without a Verdict line, want no Verdict line", got)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}
}
