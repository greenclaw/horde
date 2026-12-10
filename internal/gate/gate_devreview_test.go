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
	if owner != "" {
		owner = "Live smoke: " + owner + "\n"
	}
	return "# Task T-1: x\nBase: main @ 0000000\n## Stage owners\nImplement: executor\n" + owner +
		"Package review: lead (dev-review-gate)\n## Done when\n- `go test ./...` passes\n- Smoke: " + smoke + "\n"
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
		{"no Live smoke line: the executor's", "", "`bin/horde init`", smokeRow("pass"), false, "pass"},
		{"a passed check named in the bullet, smoke row missing", "executor", "`bin/horde init` after `go test ./...`",
			testkit.JsonLine(t, map[string]any{"done_when": []map[string]any{{"check": "go test ./...", "kind": "command", "result": "pass"}}}), false, "pending"},
		{"prose bullet quoting a passed command, its own row missing", "executor", "run `go test ./...` and see ok",
			testkit.JsonLine(t, map[string]any{"done_when": []map[string]any{{"check": "go test ./...", "kind": "command", "result": "pass"}}}), false, "pending"},
		{"prose bullet quoting a passed command, its own row failed", "executor", "run `go test ./...` and see ok",
			testkit.JsonLine(t, map[string]any{"done_when": []map[string]any{{"check": "go test ./...", "kind": "command", "result": "pass"}, {"check": "run `go test ./...` and see ok", "kind": "behaviour", "result": "fail"}}}), false, "pending"},
		{"prose bullet passed", "executor", "run `go test ./...` and see ok",
			testkit.JsonLine(t, map[string]any{"done_when": []map[string]any{{"check": "run `go test ./...` and see ok", "kind": "behaviour", "result": "pass"}}}), false, "pass"},
		{"two leading spans passed", "executor", "`bin/horde init` and `a && b` exits 0",
			testkit.JsonLine(t, map[string]any{"done_when": []map[string]any{{"check": "bin/horde init", "kind": "command", "result": "pass"}, {"check": "a", "kind": "command", "result": "pass"}, {"check": "b", "kind": "command", "result": "pass"}}}), false, "pass"},
		{"behaviour smoke passed", "executor", "the gate prints the call",
			testkit.JsonLine(t, map[string]any{"done_when": []map[string]any{{"check": "the gate prints the call", "kind": "behaviour", "result": "pass"}}}), false, "pass"},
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
				"Verdict: ship", "Verdict: fix first", "- F<n> | important|minor | <file>:<line> | <text>", "No findings.", "horde review " + g.dir + " dev-review-gate",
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
