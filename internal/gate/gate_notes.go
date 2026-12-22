package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
)

// cleanNotes prints the clean verdict's note lines: how to commit docs after acceptance when the profile has Post-accept
// paths, and that the profile's Tests did not run when no Done-when command check of the brief is that command. Notes
// never change the verdict; a profile or brief that cannot be read prints nothing for its note.
func (g *gateRun) cleanNotes(profile []byte) {
	// Ship command merge ships only the accepted head, so a post-accept commit would be refused (ship.shipOne).
	if paths := profileKey(profile, "Post-accept paths"); paths != "" && profileKey(profile, "Ship command") != "merge" {
		if dir, err := filepath.Abs(g.dir); err == nil { // a command the lead can run from anywhere
			if os.Getenv("HORDE_BECK_REPO") != "" { // beckRepoEnv in internal/horde: horde commit refuses in a beck
				fmt.Fprintf(g.stdout, "gate: note: docs edits after acceptance (%s) go to the executor as a fix round with a - [docs] line (horde commit is refused in a dispatcher)\n", paths)
			} else {
				fmt.Fprintf(g.stdout, "gate: note: docs edits after acceptance (%s) go in with horde commit %s -m <message> --from <dir> (<dir>: the edited copies, laid out as the repository)\n", paths, repo.Canon(dir))
			}
		}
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

// The patterns of report.bulletChecks (unexported there).
var (
	noteLabelRe = regexp.MustCompile(`^[A-Za-z][A-Za-z-]*(?: [A-Za-z-]+)?:\s+`)
	behaviourRe = regexp.MustCompile(`(?i)^behaviou?r:`)
	exitsRe     = regexp.MustCompile(`^\s*exits\s+([0-9]+)\b`)
	noteSmokeRe = regexp.MustCompile(`(?i)^smoke:\s`)
)

// briefRuns says whether a Done-when bullet runs cmd and expects it to pass, reading the bullet as report.bulletChecks
// does: after an optional label, its leading backtick spans joined by and, then, a comma or &&. A span equal to cmd
// counts, and so does an && segment of it when no segment before it in its span, and no span before it that is only a cd or
// pushd, changes the directory. A bullet with an unquoted pipe or ; in a span (a behaviour check there), a Behaviour bullet, a lone span
// followed by "exits N" with N other than 0 and a Smoke bullet whose Live smoke owner is not the executor (report
// moves it to leadSmoke) never count.
// ponytail: a lighter copy of report.bulletChecks; && is split without reading quotes.
func briefRuns(brief []byte, cmd string) bool {
	owner, _ := briefSmoke(brief)
	smokeOurs := strings.HasPrefix(owner, "executor")
	section := ""
	for _, line := range strings.Split(string(brief), "\n") {
		if h, ok := strings.CutPrefix(line, "## "); ok {
			section = strings.TrimSpace(h)
			continue
		}
		text, bullet := strings.CutPrefix(strings.TrimSpace(line), "- ")
		if section != "Done when" || !bullet || behaviourRe.MatchString(text) || !smokeOurs && noteSmokeRe.MatchString(text) {
			continue
		}
		if bulletRuns(strings.TrimSpace(noteLabelRe.ReplaceAllString(text, "")), cmd) {
			return true
		}
	}
	return false
}

func bulletRuns(full, cmd string) bool {
	var spans []string
	for rest := full; ; {
		m := smokeSpanRe.FindStringSubmatch(rest)
		if m == nil {
			break
		}
		if unquotedPipe(m[1]) {
			return false
		}
		spans = append(spans, m[1])
		rest = rest[len(m[0]):]
		j := smokeJoinRe.FindString(rest)
		if j == "" || !strings.HasPrefix(rest[len(j):], "`") {
			break
		}
		rest = rest[len(j):]
	}
	if len(spans) == 1 && strings.Count(full, "`") == 2 {
		if m := exitsRe.FindStringSubmatch(full[strings.LastIndex(full, "`")+1:]); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n != 0 {
				return false
			}
		}
	}
	for _, span := range spans {
		if strings.TrimSpace(span) == cmd {
			return true
		}
		segs := strings.Split(span, "&&")
		for _, seg := range segs {
			seg = strings.TrimSpace(seg)
			if seg == cmd {
				return true
			}
			if w := strings.Fields(seg); len(w) > 0 && (w[0] == "cd" || w[0] == "pushd") {
				if len(segs) == 1 { // a span that is only a cd moves the spans after it: the bullet ends
					return false
				}
				break // a cd inside a chain ends only that span; the next span is a check of its own
			}
		}
	}
	return false
}

// unquotedPipe says whether s holds a | or ; outside single and double quotes.
func unquotedPipe(s string) bool {
	var quote rune
	escaped := false
	for _, c := range s {
		switch {
		case escaped:
			escaped = false
		case c == '\\' && quote != '\'':
			escaped = true
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '|' || c == ';':
			return true
		}
	}
	return false
}
