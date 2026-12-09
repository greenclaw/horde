package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
)

// The reviews check the tree when they are recorded, so only a change after the last one reaches this step.
func TestShipByGateTreeChanged(t *testing.T) {
	orig := HordePath
	HordePath = func() (string, error) { t.Error("horde ship ran"); return "", nil }
	t.Cleanup(func() { HordePath = orig })
	for name, c := range map[string]struct {
		change func(wt string)
		want   string
	}{
		"dirty": {func(wt string) { testkit.Write(t, filepath.Join(wt, "a.txt"), "changed\n") }, "has uncommitted changes to tracked files"},
		"moved": {func(wt string) { testkit.Git(t, wt, "commit", "-q", "--allow-empty", "-m", "moved") }, "moved from the accepted head"},
	} {
		t.Run(name, func(t *testing.T) {
			main, wt := testkit.Repo(t)
			if err := os.MkdirAll(filepath.Join(main, ".horde", "tasks", "T-1"), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), "Ship command: make ship\nShip by gate: on\n")
			g := &gateRun{dir: filepath.Join(main, ".horde", "tasks", "T-1"), tree: wt, head: testkit.Git(t, wt, "rev-parse", "HEAD"), mode: "session"}
			var out strings.Builder
			g.stdout = &out
			c.change(wt)
			if code := g.shipByGate(); code != 3 || !strings.HasPrefix(out.String(), "gate: lead decides (tree: ") || !strings.Contains(out.String(), c.want) {
				t.Fatalf("%d %s", code, out.String())
			}
		})
	}
}

func TestProfileKey(t *testing.T) {
	profile := []byte("Ship command (x: y; `{pr}`): make ship <!-- c -->\nShip by gate: TODO (default: off)\n- Beck: on\n")
	for key, want := range map[string]string{"Ship command": "make ship", "Ship by gate": "", "Beck": "on", "Missing": ""} {
		if got := profileKey(profile, key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
	for _, line := range []string{ // a Ship command that is none, as written or as the template leaves it
		"Ship command (the lead runs it through `horde ship`; `{pr}` is the pull request number): none <!-- the lead pushes -->",
		"Ship command (the lead runs it through `horde ship`; `{pr}` is the pull request number): TODO, or \"none\" <!-- none: x -->",
		"Ship command: \"none\"",
	} {
		if got := profileKey([]byte(line+"\n"), "Ship command"); got != "" {
			t.Errorf("%s: %q, want none", line, got)
		}
	}
}
