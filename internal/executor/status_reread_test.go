package executor

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/testkit"
)

func TestStatusReadsAnErrorAgain(t *testing.T) {
	old := deck.ErrorRereadWait
	deck.ErrorRereadWait = 0
	t.Cleanup(func() { deck.ErrorRereadWait = old })
	for name, c := range map[string]struct{ first, then, want string }{
		"error once then running": {"error", "running", "running"},
		"error every time":        {"error", "error", "error"},
		"stopped is believed":     {"stopped", "running", "stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAgyLimitRig(t, "ERR-1", "")
			t.Setenv("AGENTDECK_INSTANCE_ID", "")
			row := func(status string) string {
				return `[{"id":"sess-x","status":"` + status + `","status_source":"live","tool":"claude"}]`
			}
			// the first listing moves the later answer into place
			testkit.Write(t, filepath.Join(r.fake, "profile.json"), row(c.first))
			testkit.Write(t, filepath.Join(r.fake, "next.json"), row(c.then))
			var out, errBuf bytes.Buffer
			if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
				t.Fatalf("exit %d: %s", code, errBuf.String())
			}
			if !strings.Contains(out.String(), "state: "+c.want+"\n") {
				t.Errorf("want state %s:\n%s", c.want, out.String())
			}
		})
	}
}
