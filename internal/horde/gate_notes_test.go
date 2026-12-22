package horde

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// A clean gate names horde commit for the profile's Post-accept paths and says when the brief left the profile's
// full Tests out; fix and merge rounds print no notes.

const notePrefix = "gate: note: "

func TestGateCleanNotes(t *testing.T) {
	r := newShipGateRig(t, "Ship command: make ship\nPost-accept paths: docs/**, *.md\n")
	r.answered()
	code, out, last := r.gate()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	want := []string{
		"gate: note: docs edits after acceptance (docs/**, *.md) go in with horde commit " + r.taskDir + " -m <message> --from <dir> (<dir>: the edited copies, laid out as the repository)",
		"gate: note: the brief narrows Tests; the profile's full command (go test ./...) did not run on " + r.headSHA[:7],
		"gate: clean, ready for the lead's ship",
	}
	if code != 0 || last != want[2] || len(lines) < 3 || strings.Join(lines[len(lines)-3:], "\n") != strings.Join(want, "\n") {
		t.Fatalf("%d %s", code, out)
	}
}

// A profile whose Tests is none gets no Tests note, one without Post-accept paths no commit note (a brief that runs
// the full Tests: internal/gate TestCleanNotes, since a command check here needs a ledger).
func TestGateCleanNotesNone(t *testing.T) {
	r := newShipGateRig(t, "Ship command: make ship\n")
	testkit.Write(t, filepath.Join(r.mainDir, ".horde", "profile.md"), strings.Replace(gateProfile, "Tests: go test ./...", "Tests: none", 1)+"## Ship\nShip command: make ship\n")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" || strings.Contains(out, notePrefix) {
		t.Fatalf("%d %s", code, out)
	}
}

// Ship by gate on: the notes come before horde ship runs, and the ship still runs.
func TestGateCleanNotesBeforeShip(t *testing.T) {
	r := newShipGateRig(t, shipOn+"Post-accept paths: docs/**\n")
	r.answered()
	code, out, last := r.gate()
	i, j := strings.Index(out, notePrefix+"docs edits"), strings.Index(out, "gate: clean, running horde ship")
	if code != 0 || last != "gate: shipped (pr:#7)" || i < 0 || j < i || !strings.Contains(out, notePrefix+"the brief narrows Tests") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestGateRoundsPrintNoNotes(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	testkit.Write(t, filepath.Join(r.mainDir, ".horde", "profile.md"), gateProfile+"Post-accept paths: docs/**\n")
	r.answered()
	if code, out, last := r.gate(); code != 0 || !strings.HasPrefix(last, "gate: fix round 1 sent") || strings.Contains(out, notePrefix) {
		t.Fatalf("fix round: %d %s", code, out)
	}
	m := newShipGateRig(t, shipOn+"Post-accept paths: docs/**\n")
	m.origin("b.txt", "theirs\n")
	m.answered()
	if code, out, last := m.gate(); code != 0 || last != "gate: merge round 1 sent (conflict with origin/main)" || strings.Contains(out, notePrefix) {
		t.Fatalf("merge round: %d %s", code, out)
	}
}
