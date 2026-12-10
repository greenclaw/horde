package gate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
)

// devBrief is a brief whose Package review is dev-review-gate, with the Live smoke owner and Smoke bullet given.
func devBrief(owner, smoke string) string {
	return "# Task T-1: x\nBase: main @ 0000000\n## Stage owners\nImplement: executor\nLive smoke: " + owner +
		"\nPackage review: lead (dev-review-gate)\n## Done when\n- `go test ./...` passes\n- Smoke: " + smoke + "\n"
}

func TestDevReviewCallArgs(t *testing.T) {
	smokeRow := func(result string) string {
		return testkit.JsonLine(t, map[string]any{"done_when": []map[string]any{
			{"check": "go test ./...", "kind": "command", "result": "pass", "evidence": ""},
			{"check": "bin/horde init", "kind": "command", "result": result, "evidence": ""}}})
	}
	for _, c := range []struct {
		name, owner, smoke, report string
		risk                       bool
		want                       string
	}{
		{"lead smoke, no risk list", "lead after integration", "none", "{}", false, "pending"},
		{"lead smoke, risk list", "lead after integration", "none", "{}", true, "pending"},
		{"executor smoke passed", "executor", "`bin/horde init`", smokeRow("pass"), true, "pass"},
		{"executor smoke failed", "executor", "`bin/horde init`", smokeRow("fail"), false, "pending"},
		{"executor smoke not in the report", "executor", "`bin/horde init`", "{}", false, "pending"},
		{"executor owner, Smoke none", "executor", "none", smokeRow("pass"), false, "pending"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, _, _ := proseRig(t, "session")
			testkit.Write(t, filepath.Join(g.dir, "brief.md"), devBrief(c.owner, c.smoke))
			testkit.Write(t, filepath.Join(g.dir, "report.json"), c.report)
			risks := "none: no risk list"
			if c.risk {
				risks = filepath.Join(g.dir, riskName)
				testkit.Write(t, risks, "# Risk list\n")
			}
			branch := testkit.Git(t, g.tree, "branch", "--show-current")
			call := g.devReviewCall()
			files, _ := json.Marshal([]string{"b.txt"})
			for _, want := range []string{
				"tree: " + quote(g.tree), "branch: " + quote(branch), "head: " + quote(g.head), "files: " + string(files),
				"testsGreen: true", "smoke: {tier: \"live\", result: \"" + c.want + "\"}", "risks: " + quote(risks),
				"Verdict: ship", "Verdict: fix first", "horde review " + g.dir + " dev-review-gate",
			} {
				if !strings.Contains(call, want) {
					t.Errorf("the call lacks %s:\n%s", want, call)
				}
			}
		})
	}
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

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
	testkit.Write(t, file, "- F1 | minor | a.go:1 | x\n")
	if got := g.summary("dev-review-gate", file); !strings.Contains(got, "no Verdict line") {
		t.Errorf("summary %q without a Verdict line, want no Verdict line", got)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}
}
