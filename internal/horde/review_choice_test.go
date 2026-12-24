package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

const launchPkgLine = "Package review:     none"

var reviewChoiceRefused = map[string]struct {
	line string // empty removes the line
	want []string
}{
	"loose silent-failure": {
		line: "Package review:     lead (fresh reviewer + silent-failure)",
		want: []string{"names silent-failure outside a specialist list"},
	},
	"template specialist list": {
		line: "Package review:     lead (fresh reviewer + the matching specialist: security, performance or silent-failure)",
		want: []string{"still offers a choice", "comma", "and", "lead (fresh reviewer)"},
	},
	"missing line": {
		line: "",
		want: []string{"has no Package review line"},
	},
	"unknown specialist": {
		line: "Package review:     lead (fresh reviewer + the matching specialist: ui)",
		want: []string{"unknown specialist \"ui\""},
	},
	"security or performance": {
		line: "Package review:     lead (fresh reviewer + the matching specialist: security or performance)",
		want: []string{"still offers a choice", "security or performance", "lead (fresh reviewer)"},
	},
	"template alternatives": {
		line: "Package review:     lead (fresh reviewer) | none",
		want: []string{"still offers alternatives for Package review"},
	},
	"none with pipe": {
		line: "Package review:     none | lead (fresh reviewer)",
		want: []string{"still offers alternatives for Package review"},
	},
	"none or lead": {
		line: "Package review:     none or lead (fresh reviewer)",
		want: []string{"still offers a choice"},
	},
	"two review options with or": {
		line: "Package review:     lead (dev-review-gate) or lead (fresh reviewer)",
		want: []string{"still offers a choice"},
	},
	"second specialist list": {
		line: "Package review:     lead (fresh reviewer + the matching specialist: security) (specialist: performance or silent-failure)",
		want: []string{"more than one specialist: list"},
	},
	"empty specialist list": {
		line: "Package review:     lead (fresh reviewer + the matching specialist: )",
		want: []string{"empty specialist list"},
	},
	"slash-separated specialists": {
		line: "Package review:     lead (fresh reviewer + the matching specialist: security/performance/silent-failure)",
		want: []string{"still offers a choice", "lead (fresh reviewer)"},
	},
}

var reviewChoiceAllowed = map[string]string{
	"none":            "Package review:     none",
	"none with why":   "Package review:     none - docs only",
	"none docs or":    "Package review:     none - docs or tests only",
	"none reason opt": "Package review:     none - the dev-review-gate or fresh reviewer runs on the integration branch",
	"fresh reviewer":  "Package review:     lead (fresh reviewer)",
	"dev-review-gate": "Package review:     lead (dev-review-gate)",
	"one specialist":  "Package review:     lead (fresh reviewer + the matching specialist: security)",
	"two comma":       "Package review:     lead (fresh reviewer + the matching specialist: security, performance)",
	"two and":         "Package review:     lead (fresh reviewer + the matching specialist: security and performance)",
}

func TestLaunchRefusesBadPackageReview(t *testing.T) {
	for name, c := range reviewChoiceRefused {
		t.Run(name, func(t *testing.T) {
			repl := []string{launchPkgLine + "\n", ""}
			if c.line != "" {
				repl = []string{launchPkgLine, c.line}
			}
			f, main, task := launchRepo(t, repl...)
			var out, errb bytes.Buffer
			code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
			if code != 1 {
				t.Errorf("exit %d, want 1: %s%s", code, out.String(), errb.String())
			}
			for _, w := range c.want {
				if !strings.Contains(errb.String(), w) {
					t.Errorf("stderr %q lacks %q", errb.String(), w)
				}
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
			for _, p := range []string{filepath.Join(task, "launch.txt"), filepath.Join(task, "launch.json"), filepath.Join(main, ".worktrees")} {
				if _, err := os.Stat(p); err == nil {
					t.Errorf("refusal created %s", p)
				}
			}
			if b := testkit.Git(t, main, "branch", "--list", "feature/task/T1"); b != "" {
				t.Errorf("refusal created branch %q", b)
			}
		})
	}
}

func TestLaunchAllowsValidPackageReview(t *testing.T) {
	for name, line := range reviewChoiceAllowed {
		t.Run(name, func(t *testing.T) {
			f, _, task := launchRepo(t, launchPkgLine, line)
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || len(f.changes()) != 1 {
				t.Errorf("exit %d, launched %q: %s%s", code, f.changes(), out.String(), errb.String())
			}
		})
	}
}

func TestAdoptRefusesBadPackageReview(t *testing.T) {
	for name, c := range reviewChoiceRefused {
		t.Run(name, func(t *testing.T) {
			r := newAdoptRig(t)
			brief := strings.Replace(adoptBrief, launchPkgLine+"\n", "", 1)
			if c.line != "" {
				brief = strings.Replace(adoptBrief, launchPkgLine, c.line, 1)
			}
			testkit.Write(t, filepath.Join(r.task, "brief.md"), brief)
			code, out := horde(t, "adopt", r.task, "worker")
			if code != 1 {
				t.Errorf("exit %d, want 1:\n%s", code, out)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("out %q lacks %q", out, w)
				}
			}
			r.untouched()
		})
	}
}

func TestAdoptAllowsValidPackageReview(t *testing.T) {
	for name, line := range reviewChoiceAllowed {
		t.Run(name, func(t *testing.T) {
			r := newAdoptRig(t)
			testkit.Write(t, filepath.Join(r.task, "brief.md"), strings.Replace(adoptBrief, launchPkgLine, line, 1))
			if code, out := horde(t, "adopt", r.task, "worker"); code != 0 {
				t.Errorf("exit %d:\n%s", code, out)
			}
		})
	}
}
