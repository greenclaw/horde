package horde

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
)

var (
	ticketLineRe = regexp.MustCompile(`(?m)^Ticket:(.*)$`)
	ticketEndRe  = regexp.MustCompile(` {2,}Lead session:`)
	// none - <text> or none (<text>): the only values starting with none that pass
	ticketReasonRe = regexp.MustCompile(`(?i)^none(?: - (.+)| \((.+)\))$`)
	// #12, #12 <text>, #12, (#12): a number that says neither which board nor whether it is a pull request
	ticketBareRe = regexp.MustCompile(`^\(?#([0-9]+)(?:[^0-9]|$)`)
	// GitHub issue URL, [GitHub ]owner/repo#N, and t:#N (trailing text after the reference is ignored)
	ticketGitHubURLRe = regexp.MustCompile(`(?i)^https?://(?:www\.)?github\.com/([^/\s?#]+)/([^/\s?#]+)/issues/([0-9]+)/?(?:[?#][^\s,;)]*)?(?:[\s,;:).(-]|$)`)
	ticketSlugRe      = regexp.MustCompile(`(?i)^(?:github\s+)?([^/\s#]+)/([^/\s#]+)#([0-9]+)(?:[^0-9]|$)`)
	ticketShortRe     = regexp.MustCompile(`(?i)^t:#([0-9]+)(?:[^0-9]|$)`)
	// Configured remote.origin.url shapes (same syntax as internal/ship/done_pr.go githubURLRe)
	githubOriginURLRe = regexp.MustCompile(`^(?:(?:https?|ssh|git)://(?:[^@/]+@)?([^/:]+)(?::\d+)?/|(?:[^@/]+@)?([^/:]+):)([^/]+)/([^/]+?)(?:\.git)?/?$`)
	// Lead session field in the brief header (matches internal/ship/tasks.go)
	ticketLeadRe      = regexp.MustCompile(`(?m)Lead session:[ \t]*(.*)`)
	ticketNextFieldRe = regexp.MustCompile(`\s{2,}\S[^:]*:|\s+Base:`)
	ticketBaseEndRe   = regexp.MustCompile(`(?:^|\s+)Base:`)
)

// ticketPlaceholders are the brief template's Ticket placeholders, old and current.
var ticketPlaceholders = []string{"<board link or none>", "<board link, or none; with a Board in the profile: none - <why>>",
	"<board link or t:#N, or none; with a Board in the profile: none - <why>>"}

// ticketRefusal is launch's and adopt's ticket check: a header Ticket that is a bare #N is refused (owner 2026-12-15:
// t:#N, pr:#N or owner/repo#N); an unreadable .horde/profile.md refuses (a missing one passes); with a Board in the main
// checkout's profile, a brief whose header Ticket is empty, none or the template placeholder is refused too; "none -
// <why>" and any other value pass.
func ticketRefusal(main string, brief []byte) string {
	if m := ticketBareRe.FindStringSubmatch(ticketValue(brief)); m != nil {
		n := m[1]
		return fmt.Sprintf("brief Ticket is a bare #%s: write t:#%s (the project's board), pr:#%s or owner/repo#%s, or a link", n, n, n, n)
	}
	data, err := os.ReadFile(filepath.Join(main, ".horde", "profile.md"))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		return fmt.Sprintf("cannot read .horde/profile.md for its Board line: %v", err)
	}
	line, _ := repo.ProfileLine(data, "Board:")
	_, v, _ := strings.Cut(line, ":")
	board := repo.ProfileValue(v)
	if board == "" || !ticketless(brief) {
		return ""
	}
	return fmt.Sprintf("brief Ticket is none but .horde/profile.md names a board (%s): give the ticket, or write Ticket: none - <why>", board)
}

// ticketValue is the header's Ticket value, trimmed; "" without one.
func ticketValue(brief []byte) string {
	var v string
	if i := bytes.Index(brief, []byte("\n## ")); i >= 0 { // the header: a Ticket line in the body is not it
		brief = brief[:i]
	}
	if m := ticketLineRe.FindSubmatch(brief); m != nil {
		v = string(m[1])
		if loc := ticketEndRe.FindStringIndex(v); loc != nil {
			v = v[:loc[0]]
		}
	}
	return strings.TrimSpace(v)
}

func ticketless(brief []byte) bool {
	v := ticketValue(brief)
	if v == "" {
		return true
	}
	if len(v) >= 4 && strings.EqualFold(v[:4], "none") {
		m := ticketReasonRe.FindStringSubmatch(v)
		if m == nil {
			return true
		}
		why := strings.TrimSpace(m[1] + m[2])
		return why == "" || why == "<why>" // the placeholder's own <why> is no reason
	}
	for _, p := range ticketPlaceholders {
		if v == p {
			return true
		}
	}
	return false
}

// duplicateTicketRefusal refuses a brief whose normalized header Ticket matches another unfinished task
// in <main>/.horde/tasks, unless this brief is stacked on that holder (its header Base names feature/task/<ID>
// or task/<ID>, with or without origin/, directly or through a chain of holding tasks). It skips the task's
// own directory (repo.SamePath) and finished tasks (ship.TaskState); refuses an unreadable .horde/tasks directory
// (a missing one passes); prints a stderr warning and skips entries with a non-ENOENT os.Stat error or an
// unreadable brief.md; and skips missing brief.md files silently.
func duplicateTicketRefusal(prefix, main, taskDir string, brief []byte, stderr io.Writer) string {
	var originRead bool
	var originSlug string
	origin := func() string {
		if !originRead {
			originRead = true
			var err error
			originSlug, err = originGitHubSlug(main)
			if err != nil {
				fmt.Fprintf(stderr, "%s: warning: cannot resolve origin remote for t:#N comparison: %v\n", prefix, err)
			}
		}
		return originSlug
	}
	key := ticketKey(brief, origin)
	if key == "" {
		return ""
	}
	tasksDir := filepath.Join(main, ".horde", "tasks")
	entries, err := os.ReadDir(tasksDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		return fmt.Sprintf("cannot read %s to check for duplicate tickets: %v", tasksDir, err)
	}
	type holder struct {
		id, dir, lead string
	}
	var holders []holder
	holderBrief := map[string][]byte{}
	selfID := filepath.Base(taskDir)
	for _, e := range entries {
		other := filepath.Join(tasksDir, e.Name())
		fi, err := os.Stat(other)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(stderr, "%s: warning: cannot stat %s: %v\n", prefix, other, err)
			}
			continue
		}
		if !fi.IsDir() {
			continue
		}
		if repo.SamePath(other, taskDir) {
			selfID = e.Name()
			continue
		}
		if _, _, _, finished := ship.TaskState(other); finished {
			continue
		}
		otherBriefPath := filepath.Join(other, "brief.md")
		otherBrief, err := os.ReadFile(otherBriefPath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			fmt.Fprintf(stderr, "%s: warning: cannot read %s: %v\n", prefix, otherBriefPath, err)
			continue
		}
		if ticketKey(otherBrief, origin) != key {
			continue
		}
		lead := briefLead(otherBrief)
		if lead == "" {
			lead = "unknown"
		}
		holders = append(holders, holder{id: e.Name(), dir: other, lead: lead})
		holderBrief[e.Name()] = otherBrief
	}
	stacked := map[string]bool{}
	cur := brief
	for {
		baseID := stackedBaseTask(cur)
		if baseID == "" || stacked[baseID] {
			break
		}
		stacked[baseID] = true
		next, ok := holderBrief[baseID]
		if !ok {
			break
		}
		cur = next
	}
	for _, h := range holders {
		if stacked[h.id] || reachesTask(holderBrief[h.id], selfID, holderBrief) {
			continue
		}
		return fmt.Sprintf("ticket %s is already held by unfinished task %s (lead session %s): finish it, close it (horde close %s <reason>), cut a second part from its branch (Base: feature/task/%s @ <sha>) or give this brief its own ticket", key, h.id, h.lead, repo.ShellWord(h.dir), h.id)
	}
	return ""
}

// reachesTask reports whether walking header Base links from start through holders reaches target, visiting each task once.
func reachesTask(start []byte, target string, holders map[string][]byte) bool {
	seen := map[string]bool{}
	cur := start
	for {
		baseID := stackedBaseTask(cur)
		if baseID == "" || seen[baseID] {
			return false
		}
		if baseID == target {
			return true
		}
		seen[baseID] = true
		next, ok := holders[baseID]
		if !ok {
			return false
		}
		cur = next
	}
}

// stackedBaseTask returns the task ID when the brief header's Base branch is feature/task/<ID> or task/<ID>
// (with or without origin/), else "".
func stackedBaseTask(brief []byte) string {
	header, _, _ := bytes.Cut(brief, []byte("\n## "))
	m := report.BaseBranchRe.FindSubmatch(header)
	if m == nil {
		return ""
	}
	b := strings.TrimPrefix(string(m[1]), "origin/")
	var id string
	switch {
	case strings.HasPrefix(b, "feature/task/"):
		id = strings.TrimPrefix(b, "feature/task/")
	case strings.HasPrefix(b, "task/"):
		id = strings.TrimPrefix(b, "task/")
	default:
		return ""
	}
	if id == "" || strings.Contains(id, "/") {
		return ""
	}
	return id
}

// ticketKey returns the normalized comparison key for a brief's header Ticket, or "" when it is never compared
// (empty, placeholder, or starting with none). It cuts before Base: when Lead session: is absent, normalizes GitHub
// issue URLs (trailing slash, query or fragment dropped), `[GitHub ]owner/repo#N`, and t:#N (via origin when on
// github.com; origin is called only for t:#N) to lowercase `owner/repo#N`, ignoring trailing text after the
// reference. pr:#N and other text are compared as written with whitespace collapsed and case ignored, cutting at
// `,` or `;` only when the text before it is a single token with no space or tab.
func ticketKey(brief []byte, origin func() string) string {
	v := ticketValue(brief)
	if loc := ticketBaseEndRe.FindStringIndex(v); loc != nil {
		v = strings.TrimSpace(v[:loc[0]])
	}
	if v == "" || (len(v) >= 4 && strings.EqualFold(v[:4], "none")) {
		return ""
	}
	for _, p := range ticketPlaceholders {
		if v == p {
			return ""
		}
	}
	if m := ticketGitHubURLRe.FindStringSubmatch(v); m != nil {
		return strings.ToLower(m[1] + "/" + m[2] + "#" + m[3])
	}
	if m := ticketSlugRe.FindStringSubmatch(v); m != nil {
		return strings.ToLower(m[1] + "/" + m[2] + "#" + m[3])
	}
	if m := ticketShortRe.FindStringSubmatch(v); m != nil {
		if origin != nil {
			if slug := origin(); slug != "" {
				return slug + "#" + m[1]
			}
		}
		return "t:#" + m[1]
	}
	if i := strings.IndexAny(v, ",;"); i >= 0 {
		if first := strings.TrimSpace(v[:i]); first != "" && !strings.ContainsAny(first, " \t") {
			v = first
		}
	}
	return strings.ToLower(strings.Join(strings.Fields(v), " "))
}

// ticketSSHHostname resolves an SSH host alias via `ssh -G` (no network); tests replace it.
var ticketSSHHostname = func(host string) (string, error) {
	out, err := repo.DoneRun(".", "ssh", "-G", "--", host)
	if err != nil {
		return host, err
	}
	for _, line := range strings.Split(out, "\n") {
		if h, ok := strings.CutPrefix(line, "hostname "); ok && h != "" {
			return h, nil
		}
	}
	return host, nil
}

// originGitHubSlug returns lowercase owner/repo when main's origin remote is on github.com, else "" (repo.FromOrigin:
// the configured URL first, then the one with url.*.insteadOf applied). An SSH host alias is resolved by
// ticketSSHHostname. Absent origin and non-GitHub remotes return ("", nil); command failures return an error.
func originGitHubSlug(main string) (string, error) {
	return repo.FromOrigin(main, parseGitHubOrigin)
}

func parseGitHubOrigin(url string) (string, error) {
	trimmed := strings.TrimSpace(url)
	m := githubOriginURLRe.FindStringSubmatch(trimmed)
	if m == nil {
		return "", nil
	}
	host := m[1] + m[2]
	var sshErr error
	if !strings.HasPrefix(strings.ToLower(trimmed), "http") && !strings.EqualFold(host, "github.com") {
		host, sshErr = ticketSSHHostname(host)
	}
	if !strings.EqualFold(host, "github.com") && !strings.EqualFold(host, "ssh.github.com") {
		return "", sshErr
	}
	return strings.ToLower(m[3] + "/" + m[4]), nil
}

// briefLead is the Lead session field of a brief's header (the text before the first "## " section); "" when absent.
func briefLead(brief []byte) string {
	header, _, _ := bytes.Cut(brief, []byte("\n## "))
	m := ticketLeadRe.FindSubmatch(header)
	if m == nil {
		return ""
	}
	val := string(m[1])
	if loc := ticketNextFieldRe.FindStringIndex(val); loc != nil {
		val = val[:loc[0]]
	}
	return strings.TrimSpace(val)
}
