package horde

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"horde/internal/gate"
	"horde/internal/testkit"
)

// Ship by gate: a clean gate runs `horde ship <task dir>` itself when the profile says so.

const gateProfile = "## Checks\nTests: go test ./...\nLint: `go vet ./...`\nDocs: none\n## Review\nReviewer standard (what counts as a defect here): smallest change\n"

// newShipGateRig is a gate rig whose reviews come back clean, with the profile's Ship lines and a fake horde that logs
// its arguments and directory to horde.log, prints ship.out and exits with ship.exit.
func newShipGateRig(t *testing.T, shipLines string) *gateRig {
	t.Helper()
	r := newGateRig(t, testkit.GateClean)
	testkit.Write(t, filepath.Join(r.mainDir, ".horde", "profile.md"), gateProfile+"## Ship\n"+shipLines)
	fake := filepath.Join(r.bin, "horde")
	executable(t, fake, `#!/bin/sh
echo "$* dir=$(pwd -P)" >> "$FAKE/horde.log"
cat "$FAKE/ship.out"
exit "$(cat "$FAKE/ship.exit")"
`)
	r.shipAnswer(0, "pull request #7\nmerged\nDONE\n")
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

const shipOn = "Ship command: make ship\nShip by gate: on <!-- on: a clean horde gate ships -->\n"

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
	if code != 0 || last != "gate: shipped (PR 7)" || !strings.Contains(out, "merged\nDONE\n") {
		t.Fatalf("%d %s", code, out)
	}
	main, _ := filepath.EvalSymlinks(r.mainDir)
	if got, want := r.shipLog(), "ship "+r.taskDir+" dir="+main+"\n"; got != want {
		t.Errorf("horde ran as %q, want %q", got, want)
	}
}

func TestGateShipByGateShipFails(t *testing.T) {
	for _, c := range []struct {
		name, out, want string
		code            int
	}{
		{"exit 1", "pull request #7\nnot accepted, nothing was run: x\n", "gate: lead decides (ship: not accepted, nothing was run: x)", 1},
		{"no DONE", "pull request #7\nwaiting for checks\n\n", "gate: lead decides (ship: waiting for checks)", 0},
		{"no output", "", "gate: lead decides (ship: exit status 1, no output)", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newShipGateRig(t, shipOn)
			r.shipAnswer(c.code, c.out)
			r.answered()
			if code, out, last := r.gate(); code != 3 || last != c.want || !strings.HasPrefix(r.shipLog(), "ship ") {
				t.Fatalf("%d %s", code, out)
			}
		})
	}
}

const shipNote = "gate: clean, ready for the lead's ship (Ship by gate needs Mode: session and a Ship command)"

func TestGateShipByGateNeedsSessionAndCommand(t *testing.T) {
	r := newShipGateRig(t, "Ship command (the lead runs it through `horde ship`; `{pr}` is the pull request number): none\nShip by gate: on\n")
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
