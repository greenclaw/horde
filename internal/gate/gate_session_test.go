package gate

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

var givenIDRe = regexp.MustCompile(` --session-id ([0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12})\s`)

// startedPath is the transcript path the started line with prefix must name for run n of the fake: the one of the id
// that run was given.
func startedPath(t *testing.T, g *gateRun, fake, n string) string {
	t.Helper()
	m := givenIDRe.FindStringSubmatch(testkit.Read(t, filepath.Join(fake, "args-"+n)))
	if m == nil {
		t.Fatalf("run %s got no version 4 --session-id", n)
	}
	real, err := filepath.EvalSymlinks(g.tree)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", repo.ProjectDirName(real), m[1]+".jsonl")
}

// The started line of a review and of the risk list names the transcript of the run while it is going (t:#277); each
// run has an id of its own, and the record keeps the id of the result, here another one: this claude ignores the flag.
func TestStartedLineNamesTranscript(t *testing.T) {
	g, out, fake := proseRig(t, "subagent", testkit.GateClean, testkit.GateClean, "a risk")
	for range 2 {
		if _, _, err := g.review("security", "sonnet", nil, nil, ""); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	if code := g.riskPhase(); code != 2 || !strings.Contains(out.String(), "risk list: written to ") {
		t.Fatalf("risk phase: %d %s", code, out)
	}
	one, two, risk := startedPath(t, g, fake, "1"), startedPath(t, g, fake, "2"), startedPath(t, g, fake, "3")
	if one == two {
		t.Errorf("both runs got the same id: %s", one)
	}
	started := "review security: started (sonnet, " + g.base[:7] + ".." + g.head[:7] + "), transcript "
	for _, want := range []string{started + one, started + two, "risk list: asking opus, transcript " + risk} {
		if !strings.Contains("\n"+out.String(), "\n"+want+"\n") {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	rows, err := ReadReviewRows(g.dir)
	if err != nil || len(rows) != 2 || rows[0].SessionID != "run-1" || rows[1].SessionID != "run-2" {
		t.Errorf("rows %+v %v", rows, err)
	}
}

// claude hashes a project directory name over 200 characters: the path is not known, so no id and no path, never a guess.
func TestNewSessionUnknownPath(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	long := filepath.Join(t.TempDir(), strings.Repeat("a", 120), strings.Repeat("b", 120))
	if err := os.MkdirAll(long, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{long, filepath.Join(long, "gone")} {
		if id, path := newSession(dir); id != "" || path != "" {
			t.Errorf("%s: %q %q", dir, id, path)
		}
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "relative") // the gate and claude resolve it from different directories
	if id, path := newSession(t.TempDir()); id != "" || path != "" {
		t.Errorf("relative config dir: %q %q", id, path)
	}
}
