package horde

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/testkit"
)

// Ship by gate: a clean gate runs `horde ship <task dir>` itself when the profile says so.

const gateProfile = "## Checks\nTests: go test ./...\nLint: `go vet ./...`\nDocs: none\n## Review\nReviewer standard (what counts as a defect here): smallest change\n"

// newShipGateRig is a gate rig whose reviews come back clean, with the profile's Ship lines and a fake horde that logs
// its arguments and directory to horde.log, prints ship.out (and ship.err to stderr) and exits with ship.exit; with
// ship.slow it hangs, and a child of it would touch ship.late after 2 s.
func newShipGateRig(t *testing.T, shipLines string) *gateRig {
	t.Helper()
	r := newGateRig(t, testkit.GateClean)
	testkit.Write(t, filepath.Join(r.mainDir, ".horde", "profile.md"), gateProfile+"## Ship\n"+shipLines)
	fake := filepath.Join(r.bin, "horde")
	testkit.Executable(t, fake, `#!/bin/sh
echo "$* dir=$(pwd -P)" >> "$FAKE/horde.log"
[ -f "$FAKE/ship.slow" ] && { (sleep 2; touch "$FAKE/ship.late") & exec sleep 30; }
cat "$FAKE/ship.out"
[ -f "$FAKE/ship.err" ] && cat "$FAKE/ship.err" >&2
exit "$(cat "$FAKE/ship.exit")"
`)
	r.shipAnswer(0, "pull request pr:#7\nmerged\nDONE\n")
	orig := gate.HordePath
	gate.HordePath = func() (string, error) { return fake, nil }
	t.Cleanup(func() { gate.HordePath = orig })
	return r
}

func (r *gateRig) shipAnswer(code int, out string) {
	testkit.Write(r.t, filepath.Join(r.fake, "ship.exit"), strconv.Itoa(code))
	testkit.Write(r.t, filepath.Join(r.fake, "ship.out"), out)
}

func (r *gateRig) shipLog() string {
	b, _ := os.ReadFile(filepath.Join(r.fake, "horde.log"))
	return string(b)
}

const shipOn = "Ship command: make ship\nShip by gate: On <!-- on: a clean horde gate ships -->\n" // any case

func TestGateShipByGateOff(t *testing.T) {
	synced, _ := syncProfile("# p\n## Ship\nShip command: make ship\n", profileMD) // a profile made before the key
	if !strings.Contains(synced, "\nShip by gate: TODO (default: off ") {
		t.Fatalf("an old profile does not get the key as off:\n%s", synced)
	}
	for name, lines := range map[string]string{
		"no key":         "Ship command: make ship\n",
		"synced default": synced[strings.Index(synced, "Ship command"):],
		"off":            "Ship command: make ship\nShip by gate: off\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := newShipGateRig(t, lines)
			r.answered()
			if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" || r.shipLog() != "" {
				t.Fatalf("%d %s\nhorde.log: %s", code, out, r.shipLog())
			}
		})
	}
}

func TestGateShipByGateShips(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	r.answered()
	code, out, last := r.gate()
	if code != 0 || last != "gate: shipped (pr:#7)" || !strings.Contains(out, "merged\nDONE\n") {
		t.Fatalf("%d %s", code, out)
	}
	main, _ := filepath.EvalSymlinks(r.mainDir)
	if got, want := r.shipLog(), "ship "+r.taskDir+" dir="+main+"\n"; got != want {
		t.Errorf("horde ran as %q, want %q", got, want)
	}
}

// DONE is the last line of horde ship's stdout; a warning on stderr after it does not undo the ship.
func TestGateShipByGateStderrAfterDone(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	r.shipAnswer(0, "pull request #7\r\nmerged\nDONE\n")
	testkit.Write(t, filepath.Join(r.fake, "ship.err"), "warning: something after DONE\n")
	r.answered()
	if code, out, _ := r.gate(); code != 0 || !strings.Contains(out, "gate: shipped (pr:#7)\n") {
		t.Fatalf("%d %s", code, out)
	}
}

// A task dir given through a symlink still finds the main checkout and its profile.
func TestGateShipByGateSymlinkedTaskDir(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	r.answered()
	link := filepath.Join(t.TempDir(), "SD-1") // report check wants the task id as the name
	if err := os.Symlink(r.taskDir, link); err != nil {
		t.Fatal(err)
	}
	code, out := horde(t, "gate", link)
	main, _ := filepath.EvalSymlinks(r.mainDir)
	if code != 0 || !strings.HasSuffix(strings.TrimSpace(out), "gate: shipped (pr:#7)") || r.shipLog() != "ship "+link+" dir="+main+"\n" {
		t.Fatalf("%d %s\nhorde.log: %s", code, out, r.shipLog())
	}
}

// A signal to the gate stops horde ship and what it started, and hands the task to the lead.
func TestGateShipByGateInterrupted(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	r.answered()
	testkit.Write(t, filepath.Join(r.fake, "ship.slow"), "")
	go func() {
		for r.shipLog() == "" { // horde ship started, so the gate's signal handler is in place
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		syscall.Kill(os.Getpid(), syscall.SIGINT)
	}()
	start := time.Now()
	code, out, last := r.gate()
	if code != 3 || !strings.HasPrefix(last, "gate: lead decides (ship: interrupted;") || time.Since(start) > 10*time.Second {
		t.Fatalf("%d %s", code, out)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(r.fake, "ship.late")); err == nil {
		t.Error("a child of the interrupted ship kept running")
	}
}

func TestGateShipByGateShipFails(t *testing.T) {
	for _, c := range []struct {
		name, out, err, want string
		code                 int
	}{
		{"exit 1", "pull request pr:#7\nnot accepted, nothing was run: x\n", "", "gate: lead decides (ship: not accepted, nothing was run: x)", 1},
		{"exit 1, stderr", "", "horde: boom\n", "gate: lead decides (ship: stderr: horde: boom)", 1},
		{"cause on stdout, a warning on stderr", "pull request pr:#7\nnot accepted, nothing was run: x\n", "warning: y\n", "gate: lead decides (ship: not accepted, nothing was run: x; stderr: warning: y)", 1},
		{"no DONE", "pull request pr:#7\nwaiting for checks\n\n", "", "gate: lead decides (ship: waiting for checks)", 0},
		{"DONE without the PR line", "merged\nDONE\n", "", "gate: lead decides (ship: DONE, but no \"pull request pr:#N\" or \"merged <tip> into <base>\" line before it; check what shipped)", 0},
		{"no output", "", "", "gate: lead decides (ship: exit status 1, no output)", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newShipGateRig(t, shipOn)
			r.shipAnswer(c.code, c.out)
			if c.err != "" {
				testkit.Write(t, filepath.Join(r.fake, "ship.err"), c.err)
			}
			r.answered()
			// the rig prints stderr after stdout, so the gate's line is not always the last
			if code, out, _ := r.gate(); code != 3 || !strings.Contains(out, "\n"+c.want+"\n") || !strings.HasPrefix(r.shipLog(), "ship ") {
				t.Fatalf("%d %s", code, out)
			}
		})
	}
}

const shipNote = "gate: clean, ready for the lead's ship (Ship by gate needs Mode: session and a Ship command)"

func TestGateShipByGateNeedsSessionAndCommand(t *testing.T) {
	r := newShipGateRig(t, "Ship command (the lead runs it through `horde ship`; `{pr}` is the pull request number): none <!-- the lead pushes -->\nShip by gate: on\n")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != shipNote || r.shipLog() != "" {
		t.Fatalf("Ship command none: %d %s", code, out)
	}

	r = newShipGateRig(t, shipOn)
	r.setBrief("subagent", testkit.PkgSpecS)
	if code, out, _ := r.gate(); code != 2 {
		t.Fatalf("risk: %d %s", code, out)
	}
	if code, out, _ := r.gate("--risk-delivered"); code != 0 {
		t.Fatalf("risk delivered: %d %s", code, out)
	}
	r.claim(2 * time.Second)
	if code, out, last := r.gate(); code != 0 || last != shipNote || r.shipLog() != "" {
		t.Fatalf("Mode subagent: %d %s", code, out)
	}
}
