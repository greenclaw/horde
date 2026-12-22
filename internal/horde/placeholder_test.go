package horde

import (
	"bytes"
	"strings"
	"testing"

	"path/filepath"

	"github.com/greenclaw/horde/internal/testkit"
)

const redBaseSmoke = "- Smoke: `HORDE_HOME=<scratch dir> ./bin/horde init <scratch repo>`\n"

// placeholderBullets: Done-when lines that are not refused for a placeholder.
var placeholderAllowed = map[string]string{
	"push placeholder": "- `git push -u origin <your task branch>`\n",
	"set-upstream":     "- `git push --set-upstream origin <your task branch>`\n",
	"redirection":      "- `horde report put /x/task < /x/report.json`\n",
	"behaviour":        "- Behaviour: `HORDE_HOME=<scratch dir> ./bin/horde init <scratch repo>` refuses\n",
	"prose":            "- the <scratch dir> stays empty\n",
	"closing tag":      "- `grep -q '</text>' file.txt`\n",
}

// placeholderRefused: Done-when lines refused, with the placeholder the refusal names.
var placeholderRefused = map[string][2]string{
	"red-base smoke":               {redBaseSmoke, "<scratch dir>"},
	"&& segment":                   {"- `go vet ./... && ./bin/horde init <scratch repo>`\n", "<scratch repo>"},
	"push mid-word":                {"- `git push -u origin feature/<id>`\n", "<id>"},
	"push two holders":             {"- `git push -u origin <a> <b>`\n", "<a>"},
	"redirect no space":            {"- `cmd <in>out`\n", "<in>"},
	"closing tag then placeholder": {"- `grep -q '</text>' <scratch dir>`\n", "<scratch dir>"},
	"tag pair":                     {"- `grep -q '<text>x</text>' file.txt`\n", "<text>"},
}

func TestLaunchRefusesAPlaceholderInACommandCheck(t *testing.T) {
	for name, c := range placeholderRefused {
		t.Run(name, func(t *testing.T) {
			f, _, task := launchRepo(t, "- Behaviour: it works\n", "- Behaviour: it works\n"+c[0])
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 ||
				!strings.Contains(errb.String(), "command check holds a placeholder ("+c[1]+")") {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
		})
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
	for name, c := range placeholderRefused {
		t.Run(name, func(t *testing.T) {
			r := newAdoptRig(t)
			testkit.Write(t, filepath.Join(r.task, "brief.md"), adoptBrief+c[0])
			code, out := horde(t, "adopt", r.task, "worker")
			if code != 1 || !strings.Contains(out, "command check holds a placeholder ("+c[1]+")") {
				t.Errorf("exit %d:\n%s", code, out)
			}
			r.untouched()
		})
	}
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

// A Smoke bullet whose Live smoke owner is not the executor is a lead check (ParseBrief's leadSmoke): the executor
// never runs it and report check never requires it, so its placeholder is not refused.
func TestLeadOwnedSmokePlaceholderIsAllowed(t *testing.T) {
	_, _, task := launchRepo(t, "Implement: executor\n", "Implement: executor\nLive smoke: lead\n",
		"- Behaviour: it works\n", "- Behaviour: it works\n"+redBaseSmoke)
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || strings.Contains(errb.String(), "placeholder") {
		t.Errorf("launch: exit %d: %s%s", code, out.String(), errb.String())
	}
	r := newAdoptRig(t)
	testkit.Write(t, filepath.Join(r.task, "brief.md"),
		strings.Replace(adoptBrief, "Implement: executor\n", "Implement: executor\nLive smoke: lead\n", 1)+redBaseSmoke)
	if code, out := horde(t, "adopt", r.task, "worker"); code != 0 || strings.Contains(out, "placeholder") {
		t.Errorf("adopt: exit %d:\n%s", code, out)
	}
}
