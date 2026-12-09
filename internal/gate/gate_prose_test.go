package gate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
)

// proseRig is a gate run in the review phase with a fake claude that answers answers in turn, one per run, and keeps
// each prompt as prompt-<n> in fake.
func proseRig(t *testing.T, mode string, answers ...string) (g *gateRun, out *strings.Builder, fake string) {
	t.Helper()
	main, wt := testkit.Repo(t)
	base := testkit.Git(t, wt, "rev-parse", "HEAD")
	testkit.Write(t, filepath.Join(wt, "b.txt"), "b\n")
	testkit.Git(t, wt, "add", "b.txt")
	testkit.Git(t, wt, "commit", "-q", "-m", "b")
	head := testkit.Git(t, wt, "rev-parse", "HEAD")
	dir := filepath.Join(main, ".horde", "tasks", "T-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "report.json"), "{}")
	fake, bin := t.TempDir(), t.TempDir()
	testkit.Executable(t, filepath.Join(bin, "claude"), `#!/bin/sh
n=$(( $(cat "$FAKE/n" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$FAKE/n"
cat > "$FAKE/prompt-$n"
d="$CLAUDE_CONFIG_DIR/projects/$(pwd -P | tr -c 'A-Za-z0-9\n' -)"
mkdir -p "$d"
printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"git diff %s"}}]}}\n{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":false,"content":"diff --git a/b.txt b/b.txt"}]}}\n' "$RANGE" > "$d/run-$n.jsonl"
cat "$FAKE/answer-$n"
`)
	for i, a := range answers {
		testkit.Write(t, filepath.Join(fake, fmt.Sprintf("answer-%d", i+1)),
			testkit.JsonLine(t, map[string]any{"result": a, "subtype": "success", "session_id": fmt.Sprintf("run-%d", i+1)}))
	}
	t.Setenv("FAKE", fake)
	t.Setenv("RANGE", base+".."+head)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out = &strings.Builder{}
	g = &gateRun{dir: dir, tree: wt, base: base, head: head, mode: mode, stdout: out, stderr: out, ctx: context.Background()}
	g.allow, g.deny = toolRules(wt)
	return g, out, fake
}

func runs(t *testing.T, fake string) int {
	t.Helper()
	n := 0
	if b, err := os.ReadFile(filepath.Join(fake, "n")); err == nil {
		fmt.Sscan(string(b), &n)
	}
	return n
}

const rerunAsk = "Your previous answer had text before 'No findings.'."

// Issue 96, case 2: prose before "No findings." gets one re-run of that kind, recorded like any run.
func TestGateRerunsProseBeforeNoFindings(t *testing.T) {
	case2 := testkit.Read(t, "testdata/review-prose-case2.md")
	for name, c := range map[string]struct {
		second, last string
		code         int
	}{
		"well-formed again": {testkit.GateClean, "gate: clean, ready for the lead's ship", 0},
		"off-format again":  {case2, "gate: lead decides (unparsed review security: The change is a mechanical move, and I found nothing in it that opens a security problem.)", 3},
	} {
		t.Run(name, func(t *testing.T) {
			g, out, fake := proseRig(t, "session", case2, c.second)
			code := g.reviewPhase([]string{"security"}, "sonnet", nil, 0)
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if code != c.code || lines[len(lines)-1] != c.last {
				t.Fatalf("%d %s", code, out)
			}
			if n := runs(t, fake); n != 2 {
				t.Fatalf("%d reviewer runs, want 2:\n%s", n, out)
			}
			if strings.Contains(testkit.Read(t, filepath.Join(fake, "prompt-1")), rerunAsk) || !strings.Contains(testkit.Read(t, filepath.Join(fake, "prompt-2")), rerunAsk) {
				t.Error("the re-run instruction is not in the second prompt alone")
			}
			rows, err := ReadReviewRows(g.dir)
			if err != nil || len(rows) != 2 || rows[0].Head != g.head || rows[1].Head != g.head || rows[0].File == rows[1].File {
				t.Errorf("rows %+v %v", rows, err)
			}
		})
	}
}

// Issue 96, case 1: the preamble before the first F line goes with the finding; no re-run.
func TestGateForwardsPreambleBeforeFindings(t *testing.T) {
	g, out, fake := proseRig(t, "subagent", testkit.Read(t, "testdata/review-prose-case1.md"))
	code := g.reviewPhase([]string{"silent-failure"}, "sonnet", nil, 0)
	if code != 3 || !strings.HasSuffix(strings.TrimSpace(out.String()), "gate: lead decides (Mode: subagent: send the findings to the executor with SendMessage yourself)") ||
		!strings.Contains(out.String(), "(0 important, 1 minor)") || runs(t, fake) != 1 {
		t.Fatalf("%d %d runs %s", code, runs(t, fake), out)
	}
}
