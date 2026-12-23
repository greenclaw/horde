package gate

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

// cleanNotes prints the clean verdict's note lines: which commit ranges each review kind covered, how to commit docs
// after acceptance when the profile has Post-accept paths, and that the profile's Tests did not run when no Done-when
// command check of the brief is that command. Notes never change the verdict; a profile, brief or reviews file that
// cannot be read prints nothing for its note.
func (g *gateRun) cleanNotes(profile []byte) {
	g.reviewCovers()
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

// reviewCovers prints one line per kind of the brief's Package review naming the commit ranges its chain of reviews
// covered, oldest first, ending with "; not covered: <rangeStart>..<first from>" when the first range starts after
// rangeStart (neither at it nor at an ancestor of it). A row without from ends the chain as "up to <head> (<date>,
// range not recorded)". It never changes the verdict or exit code; unreadable rows or kinds print nothing.
func (g *gateRun) reviewCovers() {
	kinds, err := requiredReviewKinds(g.dir)
	if err != nil || len(kinds) == 0 {
		return
	}
	rows, err := ReadReviewRows(g.dir)
	if err != nil || len(rows) == 0 {
		return
	}
	for _, kind := range kinds {
		startIdx := latestReviewFor(g.tree, rows, kind, g.head)
		if startIdx < 0 {
			continue
		}
		chain := reviewChain(rows, kind, startIdx)
		parts := make([]string, len(chain))
		for i, r := range chain {
			if r.From == "" {
				parts[i] = fmt.Sprintf("up to %.7s (%s, range not recorded)", r.Head, rowDate(r.TS))
			} else {
				parts[i] = fmt.Sprintf("%.7s..%.7s (%s)", r.From, r.Head, rowDate(r.TS))
			}
		}
		line := fmt.Sprintf("review %s: covers %s", kind, strings.Join(parts, ", "))
		if first := chain[0].From; first != "" {
			if start := g.rangeStart(); start != "" {
				if ok, known := isAncestorChecked(g.tree, first, start); known && !ok {
					line += fmt.Sprintf("; not covered: %.7s..%.7s", start, first)
				}
			}
		}
		fmt.Fprintln(g.stdout, line)
	}
}

// latestReviewFor returns the index of the newest row of kind on head, or else the nearest ancestor row (matching
// reviewPhase's prev selection, covering carried-over reviews and regeneration merges made in clean).
func latestReviewFor(tree string, rows []reviewRow, kind, head string) int {
	onHead, prev := -1, -1
	for j, r := range rows {
		switch {
		case r.Kind != kind:
		case r.Head == head:
			onHead = j
		case r.Head != "" && isAncestor(tree, r.Head, head) && (prev < 0 || isAncestor(tree, rows[prev].Head, r.Head)):
			prev = j
		}
	}
	if onHead >= 0 {
		return onHead
	}
	return prev
}

// reviewChain walks backwards from startIdx through the newest unused row of the same kind whose head equals the
// current row's from, stopping at a row without from or when no match remains, and returns the rows oldest first.
func reviewChain(rows []reviewRow, kind string, startIdx int) []reviewRow {
	used := make([]bool, len(rows))
	var chain []reviewRow
	for idx := startIdx; idx >= 0 && !used[idx]; {
		used[idx] = true
		r := rows[idx]
		chain = append(chain, r)
		if r.From == "" {
			break
		}
		next := -1
		for j := len(rows) - 1; j >= 0; j-- {
			if !used[j] && rows[j].Kind == kind && rows[j].Head == r.From {
				next = j
				break
			}
		}
		idx = next
	}
	slices.Reverse(chain)
	return chain
}

func rowDate(ts string) string {
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t.Format("2006-01-02")
	}
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

// isAncestorChecked reports whether a is b or an ancestor of b in tree. known is false on git errors other than
// exit code 1 (which proves a is not an ancestor of b), so a missing commit or failed git call is not read as a gap.
func isAncestorChecked(tree, a, b string) (ok, known bool) {
	err := exec.Command("git", "-C", tree, "merge-base", "--is-ancestor", a, b).Run()
	if err == nil {
		return true, true
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, true
	}
	return false, false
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
