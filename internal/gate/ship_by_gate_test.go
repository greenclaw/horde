package gate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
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
		"dirty":     {func(wt string) { testkit.Write(t, filepath.Join(wt, "a.txt"), "changed\n") }, "has uncommitted changes to tracked files"},
		"untracked": {func(wt string) { testkit.Write(t, filepath.Join(wt, "new.go"), "package x\n") }, "has uncommitted changes to tracked files"}, // "or untracked files" may be cut off: the line ends after 200 characters, most of them the path
		"moved":     {func(wt string) { testkit.Git(t, wt, "commit", "-q", "--allow-empty", "-m", "moved") }, "moved from the accepted head"},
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

// shipGate is a gate run on a clean tree of a fresh repository whose profile has profile, with HordePath at a script.
func shipGate(t *testing.T, profile, script string) (*gateRun, *strings.Builder, string) {
	t.Helper()
	main, wt := testkit.Repo(t)
	dir := filepath.Join(main, ".horde", "tasks", "T-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), profile)
	exe := filepath.Join(t.TempDir(), "horde")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	orig, delay := HordePath, shipWaitDelay
	HordePath, shipWaitDelay = func() (string, error) { return exe, nil }, 200*time.Millisecond
	t.Cleanup(func() { HordePath, shipWaitDelay = orig, delay })
	var out strings.Builder
	g := &gateRun{dir: dir, tree: wt, head: testkit.Git(t, wt, "rev-parse", "HEAD"), mode: "session", stdout: &out, stderr: &out, ctx: context.Background()}
	return g, &out, t.TempDir()
}

const unitOn = "Ship command: make ship\nShip by gate: on\n"

// With the key unknown, a failure to read it prints today's line.
func TestShipByGateUnreadableKeyIsOff(t *testing.T) {
	g, out, _ := shipGate(t, unitOn, "exit 1\n")
	g.dir = t.TempDir() // no repository: the main checkout is unknown
	if code := g.shipByGate(); code != 0 || out.String() != cleanLine+"\n" {
		t.Fatalf("no main checkout: %d %s", code, out)
	}
	g, out, _ = shipGate(t, unitOn, "exit 1\n")
	profile := filepath.Join(g.dir, "..", "..", "profile.md")
	if err := os.Remove(profile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(profile, 0o755); err != nil { // unreadable as a file
		t.Fatal(err)
	}
	if code := g.shipByGate(); code != 0 || out.String() != cleanLine+"\n" {
		t.Fatalf("unreadable profile: %d %s", code, out)
	}
}

// horde ship exited 0 with DONE; a child of its ship command keeping the pipe open does not make it a failure.
func TestShipByGatePipeHeldAfterDone(t *testing.T) {
	g, out, _ := shipGate(t, unitOn, "echo 'pull request pr:#3'\necho DONE\nsleep 3 &\n")
	if code := g.shipByGate(); code != 0 || !strings.HasSuffix(out.String(), "gate: shipped (pr:#3)\n") {
		t.Fatalf("%d %s", code, out)
	}
}

// Ship command: merge prints no pull request; its merged line followed by DONE is the shipped result.
func TestShipByGateMergedIntoBase(t *testing.T) {
	g, out, _ := shipGate(t, "Ship command: merge\nShip by gate: on\n", "echo 'merged 0123456789ab into main'\necho 'done: ok'\necho DONE\n")
	if code := g.shipByGate(); code != 0 || !strings.HasSuffix(out.String(), "gate: shipped (merged into main)\n") {
		t.Fatalf("%d %s", code, out)
	}
	g, out, _ = shipGate(t, "Ship command: merge\nShip by gate: on\n", "echo 'merged 0123456789ab into main'\necho 'horde: x' >&2\nexit 1\n")
	if code := g.shipByGate(); code != 3 || !strings.Contains(out.String(), "gate: lead decides (ship: ") {
		t.Fatalf("failed ship: %d %s", code, out)
	}
}

// An interrupt stops the whole group, also a ship command that ignores SIGTERM.
func TestShipByGateInterruptKillsTheGroup(t *testing.T) {
	g, out, d := shipGate(t, unitOn, "")
	exe, _ := HordePath()
	if err := os.WriteFile(exe, []byte("#!/bin/sh\ntrap '' TERM\n(sleep 1; touch "+d+"/late) &\ntouch "+d+"/started\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.ctx = ctx
	go func() {
		for {
			if _, err := os.Stat(filepath.Join(d, "started")); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	start := time.Now()
	if code := g.shipByGate(); code != 3 || !strings.Contains(out.String(), "gate: lead decides (ship: interrupted;") || time.Since(start) > 5*time.Second {
		t.Fatalf("%d %s", code, out)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(d, "late")); err == nil {
		t.Error("a child that ignored SIGTERM kept running")
	}
}

func TestHeadTail(t *testing.T) {
	w := &headTail{}
	w.Write([]byte("pull request #1\n"))
	for range 3 * headTailMax / 4 {
		w.Write([]byte("xxxx"))
	}
	w.Write([]byte("\nDONE\n"))
	if len(w.head) != headTailMax || len(w.tail) != headTailMax || !strings.HasPrefix(string(w.head), "pull request #1\n") || lastLine(w.tail) != "DONE" {
		t.Fatalf("head %d tail %d", len(w.head), len(w.tail))
	}
}

// horde ship prints pull request pr:#N; a binary built before that printed pull request #N.
func TestShipPRLineBothForms(t *testing.T) {
	for line, want := range map[string]string{"pull request pr:#12\n": "12", "pull request #12\r\n": "12", "pull request pr:12\n": "", "pull request #12 x\n": ""} {
		m := shipPRRe.FindStringSubmatch("x\n" + line)
		if got := ""; m != nil {
			got = m[1]
			if got != want {
				t.Errorf("%q: got %q, want %q", line, got, want)
			}
		} else if want != "" {
			t.Errorf("%q: no match, want %q", line, want)
		}
	}
}
