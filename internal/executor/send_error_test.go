package executor

import (
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/testkit"
)

// An error that every reading repeats stands for a send, although its tmux session is there.
func TestSendRefusesAStandingError(t *testing.T) {
	old := deck.ErrorRereadWait
	deck.ErrorRereadWait = 0
	t.Cleanup(func() { deck.ErrorRereadWait = old })
	r := newMenuRig(t, "", "")
	p := r.fake + "/profile.json"
	testkit.Write(t, p, strings.Replace(testkit.Read(t, p), `"status":"waiting"`, `"status":"error"`, 1))
	code, errOut := r.send(r.taskDir, r.msg)
	if code == 0 || r.sent() || !strings.Contains(errOut, "is not live (status error") {
		t.Errorf("code %d sent %v: %s", code, r.sent(), errOut)
	}
}
