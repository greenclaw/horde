package horde

import (
	"bytes"
	"strings"
	"testing"

	"path/filepath"

	"horde/internal/testkit"
)

const redBaseSmoke = "- Smoke: `HORDE_HOME=<scratch dir> ./bin/horde init <scratch repo>`\n"

// placeholderBullets: Done-when lines that are not refused for a placeholder.
var placeholderAllowed = map[string]string{
	"push placeholder": "- `git push -u origin <your task branch>`\n",
	"set-upstream":     "- `git push --set-upstream origin <your task branch>`\n",
	"redirection":      "- `horde report put /x/task < /x/report.json`\n",
	"behaviour":        "- Behaviour: `HORDE_HOME=<scratch dir> ./bin/horde init <scratch repo>` refuses\n",
	"prose":            "- the <scratch dir> stays empty\n",
}

func TestLaunchRefusesAPlaceholderInACommandCheck(t *testing.T) {
	f, _, task := launchRepo(t, "- Behaviour: it works\n", "- Behaviour: it works\n"+redBaseSmoke)
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 ||
		!strings.Contains(errb.String(), "command check holds a placeholder (<scratch dir>)") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if ch := f.changes(); len(ch) != 0 {
		t.Errorf("agent-deck launched: %q", ch)
	}
}

func TestLaunchAllowsNonPlaceholderAngles(t *testing.T) {
	for name, line := range placeholderAllowed {
		t.Run(name, func(t *testing.T) {
			_, _, task := launchRepo(t, "- Behaviour: it works\n", "- Behaviour: it works\n"+line)
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || strings.Contains(errb.String(), "placeholder") {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
		})
	}
}

func TestAdoptRefusesAPlaceholderInACommandCheck(t *testing.T) {
	r := newAdoptRig(t)
	testkit.Write(t, filepath.Join(r.task, "brief.md"), adoptBrief+redBaseSmoke)
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 1 || !strings.Contains(out, "command check holds a placeholder (<scratch dir>)") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	r.untouched()
}

func TestAdoptAllowsNonPlaceholderAngles(t *testing.T) {
	for name, line := range placeholderAllowed {
		t.Run(name, func(t *testing.T) {
			r := newAdoptRig(t)
			testkit.Write(t, filepath.Join(r.task, "brief.md"), adoptBrief+line)
			if code, out := horde(t, "adopt", r.task, "worker"); code != 0 || strings.Contains(out, "placeholder") {
				t.Errorf("exit %d:\n%s", code, out)
			}
		})
	}
}
