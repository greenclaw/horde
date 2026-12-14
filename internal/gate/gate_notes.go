package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// cleanNotes prints the clean verdict's note lines: how to commit docs after acceptance when the profile has Post-accept
// paths, and that the profile's Tests did not run when no Done-when command check of the brief is that command. Notes
// never change the verdict; a profile or brief that cannot be read prints nothing for its note.
func (g *gateRun) cleanNotes(profile []byte) {
	if paths := profileKey(profile, "Post-accept paths"); paths != "" {
		fmt.Fprintf(g.stdout, "gate: note: docs edits after acceptance (%s) go in with horde commit %s -m <message>\n", paths, g.dir)
	}
	tests := profileKey(profile, "Tests")
	if tests == "" {
		return
	}
	brief, err := os.ReadFile(filepath.Join(g.dir, "brief.md"))
	if err != nil || briefRuns(brief, tests) {
		return
	}
	fmt.Fprintf(g.stdout, "gate: note: the brief narrows Tests; the profile's full command (%s) did not run on %.7s\n", tests, g.head)
}

var behaviourRe = regexp.MustCompile(`(?i)^behaviou?r:`)

// briefRuns says whether a Done-when bullet's leading backtick spans (after an optional label such as "Tests:", joined
// as report.bulletChecks joins them) hold cmd, as a whole span or one of its && segments, after trimming.
// ponytail: a lighter copy of report.bulletChecks (unexported there); a span with a pipe or ; still counts here.
func briefRuns(brief []byte, cmd string) bool {
	section := ""
	for _, line := range strings.Split(string(brief), "\n") {
		if h, ok := strings.CutPrefix(line, "## "); ok {
			section = strings.TrimSpace(h)
			continue
		}
		text, bullet := strings.CutPrefix(strings.TrimSpace(line), "- ")
		if section != "Done when" || !bullet || behaviourRe.MatchString(text) { // a Behaviour bullet is never a command
			continue
		}
		if !strings.HasPrefix(text, "`") { // a label first, as "Tests: `go test ./...`"
			if _, v, ok := strings.Cut(text, ":"); ok {
				text = strings.TrimSpace(v)
			}
		}
		for rest := text; ; {
			m := smokeSpanRe.FindStringSubmatch(rest)
			if m == nil {
				break
			}
			if strings.TrimSpace(m[1]) == cmd {
				return true
			}
			for _, seg := range strings.Split(m[1], "&&") {
				if strings.TrimSpace(seg) == cmd {
					return true
				}
			}
			rest = rest[len(m[0]):]
			j := smokeJoinRe.FindString(rest)
			if j == "" || !strings.HasPrefix(rest[len(j):], "`") {
				break
			}
			rest = rest[len(j):]
		}
	}
	return false
}
