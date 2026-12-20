package gate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// Live: HORDE_LIVE_SCHEMA=1 runs one real reviewer (sonnet) through g.review, the argv the gate builds, on a scratch
// repository whose one commit holds a planted defect; it logs the rendered report (issue 195 smoke, about $0.5).
func TestLiveReviewerSchema(t *testing.T) {
	if os.Getenv("HORDE_LIVE_SCHEMA") == "" {
		t.Skip("HORDE_LIVE_SCHEMA not set")
	}
	main, wt := testkit.Repo(t)
	base := testkit.Git(t, wt, "rev-parse", "HEAD")
	testkit.Write(t, filepath.Join(wt, "clamp.go"), "package calc\n\n// Clamp returns v limited to [lo, hi].\nfunc Clamp(v, lo, hi int) int {\n\tif v < lo {\n\t\treturn lo\n\t}\n\tif v > hi {\n\t\treturn lo\n\t}\n\treturn v\n}\n")
	testkit.Git(t, wt, "add", "clamp.go")
	testkit.Git(t, wt, "commit", "-q", "-m", "feat: Clamp")
	head := testkit.Git(t, wt, "rev-parse", "HEAD")
	dir := filepath.Join(main, ".horde", "tasks", "T-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "report.json"), `{"decisions_made":["Clamp returns hi for v above hi"]}`)
	testkit.Write(t, filepath.Join(dir, "brief.md"), "# Task T-1: Clamp\n\n## Objective\nAdd func Clamp(v, lo, hi int) int in clamp.go: lo for v below lo, hi for v above hi, else v.\n")
	// the real claude needs the real HOME and config dir (Setup isolated them); the scratch repository keeps its git env
	real := map[string]string{}
	for _, kv := range testkit.RealEnv {
		k, v, _ := strings.Cut(kv, "=")
		real[k] = v
	}
	for _, k := range []string{"HOME", "PATH", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(k, real[k])
		if _, ok := real[k]; !ok {
			os.Unsetenv(k)
		}
	}
	out := &strings.Builder{}
	g := &gateRun{dir: dir, tree: wt, base: base, branch: "main", head: head, mode: "session", stdout: out, stderr: out, ctx: context.Background(),
		standard: "the brief"}
	g.allow, g.deny = toolRules(wt)
	file, note, err := g.review("reviewer", "sonnet", nil, nil, "")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	report := testkit.Read(t, file)
	p := parseReview(report)
	t.Logf("note %q\n%s\nreview-reviewer.md:\n%s\nparsed: bad=%q %s", note, out, report, p.bad, p.counts())
	if p.bad != "" || len(p.findings) == 0 {
		t.Errorf("want a parsed report with the planted defect")
	}
}
