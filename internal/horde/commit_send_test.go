package horde

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/testkit"
)

// A lead's horde commit is a look of the lead at its new head, unless the head under it was one the lead had not seen:
// then the executor's commit still refuses the next fix round.
func TestSendAfterHordeCommit(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(r *gateRig)
		seen  bool
	}{
		{"on the claimed head", func(r *gateRig) {}, true},
		{"twice", func(r *gateRig) { r.hordeCommit("docs/first.md") }, true},
		{"after an executor's commit", func(r *gateRig) { r.commitFiles("docs: executor", "docs/x.md") }, false},
		{"after an executor's commit between two", func(r *gateRig) {
			r.hordeCommit("docs/first.md")
			r.commitFiles("docs: executor", "docs/x.md")
		}, false},
		{"after an executor's commit the lead looked at", func(r *gateRig) {
			r.commitFiles("docs: executor", "docs/x.md")
			r.looked(0)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newShipGateRig(t, "Ship command: make ship\nPost-accept paths: docs/**\n")
			c.setup(r)
			tip := r.hordeCommit("docs/lead.md")
			code, out, errOut := r.send(r.taskDir, r.fixRound(1, "- [docs] fix it\n"))
			if refused := strings.Contains(errOut, "the executor committed since"); c.seen && (code != 0 || strings.Contains(out, "send: note:")) || !c.seen && (code != 1 || !refused) {
				t.Fatalf("%d %s %s", code, out, errOut)
			}
			if got := r.statusHead(); got != tip { // a send that goes on and a refusal over a moved head both record it
				t.Errorf("status.json head %s, want %s", got, tip)
			}
		})
	}
}

// What horde commit writes is a look that saw the head only.
func TestCommitRecordsTheLook(t *testing.T) {
	r := newShipGateRig(t, "Ship command: make ship\nPost-accept paths: docs/**\n")
	r.looked(0)
	tip := r.hordeCommit("docs/lead.md")
	if !executor.SeenHead(r.taskDir, tip) {
		t.Error("the lead's commit is not a seen head")
	}
	if got := testkit.Read(t, filepath.Join(r.taskDir, "status.json")); !strings.Contains(got, `"executor_state": "unknown"`) || !strings.Contains(got, `"branch": "feature/task/SD-1"`) {
		t.Errorf("status.json: %s", got)
	}
}
