package watch

// The owner-issues source of horde watch: GitHub issues labelled `owner` and the open questions of the ledger
// (questions.go) wait for the owner. Once a local calendar day each registered repository with a GitHub origin or an
// open question gets one event listing them, offered to that repository's live leads until one delivery is proven (the
// lifecycle of the ex- events).

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

const (
	ownerLimit      = 100                // issues asked of gh; a full answer is shown as "100+"
	ownerRecheck    = 30 * time.Minute   // between two checks of one repository, whatever they found
	ownerKeep       = 2 * 24 * time.Hour // an ow- id leaves the state this long after its day
	ownerTitleRunes = 60
	ownerListed     = 5
	ownerDayLayout  = "2006-01-02"
)

// ghTimeout bounds one gh call, ownerBudget the whole owner phase of a tick (the tick holds watch.lock).
var (
	ghTimeout   = 20 * time.Second
	ownerBudget = 30 * time.Second
)

// ownerNow is the clock of the daily event; tests move it.
var ownerNow = time.Now

var githubOriginRe = regexp.MustCompile(`(?:^|[@/])github\.com[:/]([^/\s]+)/([^/\s]+?)(?:\.git)?/?$`)

// ownerEvent is one repository's daily event and the checkout whose live leads receive it.
type ownerEvent struct {
	event    watchEvent
	repoMain string
}

// ownerEventID: two checkouts of one origin are two recipients' sets, so the checkout is part of the id.
func ownerEventID(slug, main, day string) string {
	return "ow-" + repo.Sum(slug + "\n" + main + "\n" + day)[:10]
}

// githubSlug is owner/repo of the repository's origin; "" when there is none or it is not on github.com.
func githubSlug(repoMain string) string {
	slug, _ := repo.FromOrigin(repoMain, func(url string) (string, error) {
		m := githubOriginRe.FindStringSubmatch(strings.TrimSpace(url))
		if m == nil {
			return "", nil
		}
		return m[1] + "/" + m[2], nil
	})
	return slug
}

type ownerIssue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
}

func listOwnerIssues(parent context.Context, slug string) ([]ownerIssue, error) {
	ctx, cancel := context.WithTimeout(parent, ghTimeout)
	defer cancel()
	args := []string{"issue", "list", "-R", slug, "--label", "owner", "--state", "open",
		"--limit", fmt.Sprint(ownerLimit), "--json", "number,title,updatedAt"}
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, err
	}
	var issues []ownerIssue
	if err := ghJSON(string(out), &issues, args...); err != nil {
		return nil, err
	}
	slices.SortFunc(issues, func(a, b ownerIssue) int { return a.Number - b.Number })
	return issues, nil
}

func ownerEventText(slug string, issues []ownerIssue) string {
	plus := ""
	if len(issues) >= ownerLimit {
		plus = "+"
	}
	var parts []string
	for _, is := range issues[:min(len(issues), ownerListed)] {
		parts = append(parts, fmt.Sprintf("%s#%d %s", slug, is.Number, capRunes(strings.Join(strings.Fields(is.Title), " "), ownerTitleRunes)))
	}
	if more := len(issues) - ownerListed; more > 0 {
		parts = append(parts, fmt.Sprintf("and %d%s more", more, plus))
	}
	return fmt.Sprintf("%d%s issue(s) wait for the owner: %s", len(issues), plus, strings.Join(parts, "; "))
}

// ownerRepo is a registered repository on GitHub whose owner issues are due to be asked for today.
type ownerRepo struct{ main, slug, id string }

// openByRepo is the ledger's open questions by repository; read once per tick by ownerCandidates for ownerEvents.
func openByRepo() (map[string][]*question, error) {
	dir, err := repo.DataDir()
	if err != nil {
		return nil, err
	}
	qs, err := openQuestions(dir, "")
	if err != nil {
		return nil, err
	}
	by := map[string][]*question{}
	for _, q := range qs {
		if q.ask.Repo != "" {
			by[q.ask.Repo] = append(by[q.ask.Repo], q)
		}
	}
	return by, nil
}

func ownerQuestionsText(qs []*question) string {
	var parts []string
	for _, q := range qs[:min(len(qs), ownerListed)] {
		parts = append(parts, q.ask.ID+" "+capRunes(repo.CollapseSpace(q.ask.Text), ownerTitleRunes))
	}
	if more := len(qs) - ownerListed; more > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", more))
	}
	return fmt.Sprintf("%d open question(s): %s", len(qs), strings.Join(parts, "; "))
}

// ownerCandidates are the registered repositories with a GitHub origin or an open ledger question whose event of today is
// not delivered and that were not checked in the last ownerRecheck. A ledger it cannot read makes every registered
// repository a candidate, so ownerEvents reads it again and warns.
func ownerCandidates(repos []string, state *watchState) []ownerRepo {
	now := ownerNow()
	open, qerr := openByRepo()
	day := now.Format(ownerDayLayout)
	var out []ownerRepo
	seen := map[string]bool{}
	for _, r := range repos {
		main := repo.Canon(r)
		if seen[main] {
			continue
		}
		seen[main] = true
		slug := githubSlug(main)
		if slug == "" && qerr == nil && len(open[main]) == 0 {
			continue
		}
		id := ownerEventID(slug, main, day)
		if state.delivered(id) || now.Sub(state.OwnerChecked[main]) < ownerRecheck {
			continue
		}
		out = append(out, ownerRepo{main: main, slug: slug, id: id})
	}
	return out
}

// ownerEvents asks GitHub for the owner issues of each candidate that has a live lead, within one overall budget.
// Whatever the answer (a failure, an empty list, no lead), the repository is not asked again for ownerRecheck,
// except when the budget cut the call short: that one never ran. A
// failure is a warning for that repository only.
func ownerEvents(cands []ownerRepo, wd *watchDeck, state *watchState, warn func(string, ...any)) []ownerEvent {
	day := ownerNow().Format(ownerDayLayout)
	ctx, cancel := context.WithTimeout(context.Background(), ownerBudget)
	defer cancel()
	if state.OwnerChecked == nil {
		state.OwnerChecked = map[string]time.Time{}
	}
	var events []ownerEvent
	open, qerr := map[string][]*question{}, error(nil)
	if len(cands) > 0 {
		if open, qerr = openByRepo(); qerr != nil {
			warn("owner questions: %v", qerr)
		}
	}
	for _, c := range cands {
		name := c.slug
		if name == "" {
			name = filepath.Base(c.main)
		}
		if ctx.Err() != nil {
			warn("owner issues: the %s budget is spent, %s and the rest wait for the next tick", ownerBudget, name)
			break
		}
		leads, err := wd.leadSessions(c.main, warn)
		if err != nil {
			warn("owner issues of %s: lead sessions: %v", name, err)
			continue
		}
		// no lead, or a ledger that cannot be read (a notice without its questions would mark the day delivered): asked
		// again after ownerRecheck, and gh is not called for nothing
		if len(leads) == 0 || qerr != nil {
			state.OwnerChecked[c.main] = ownerNow()
			continue
		}
		var issues []ownerIssue
		if c.slug != "" {
			if issues, err = listOwnerIssues(ctx, c.slug); err != nil {
				warn("owner issues of %s: %v", c.slug, err)
				if ctx.Err() == nil { // a call cut by the budget never ran: it is asked again next tick
					state.OwnerChecked[c.main] = ownerNow()
				}
				continue
			}
		}
		state.OwnerChecked[c.main] = ownerNow()
		qs := open[c.main]
		if len(issues) == 0 && len(qs) == 0 {
			continue
		}
		hint, text := "horde questions --repo "+repo.ShellWord(c.main), ownerQuestionsText(qs)
		switch {
		case c.slug == "":
		case len(qs) == 0:
			hint, text = "gh issue list -R "+c.slug+" --label owner", ownerEventText(c.slug, issues)
		case len(issues) > 0:
			hint = "gh issue list -R " + c.slug + " --label owner; " + hint
			text = ownerEventText(c.slug, issues) + "; " + text
		}
		if state.OwnerDays == nil {
			state.OwnerDays = map[string]string{}
		}
		state.OwnerDays[c.id] = day
		events = append(events, ownerEvent{repoMain: c.main, event: watchEvent{
			id: c.id, repo: name, owner: true, text: text, hint: hint,
		}})
	}
	return events
}

// forgetOwnerDays drops the ow- ids whose day is more than ownerKeep ago, with their offers.
func (s *watchState) forgetOwnerDays() {
	now := ownerNow()
	for id, day := range s.OwnerDays {
		if t, err := time.ParseInLocation(ownerDayLayout, day, time.Local); err != nil || now.Sub(t) >= ownerKeep {
			delete(s.OwnerDays, id)
		}
	}
	for main, at := range s.OwnerChecked {
		if now.Sub(at) >= ownerRecheck {
			delete(s.OwnerChecked, main)
		}
	}
}

// ghJSON decodes the JSON document gh printed into v, for the error the call is named by args. gh 2.106 prints a
// multi-line "hint: ..." block on stderr beside its answer when it runs under an agent; only stdout is read, and even
// there only the document counts: it is the first line that begins with { or [ from which json.Decoder reads a whole
// JSON value (it may span lines and stops at its end), so text printed before or after it is never data.
func ghJSON(out string, v any, args ...string) error {
	why, start := "no JSON document", 0
	for _, line := range strings.SplitAfter(out, "\n") {
		if strings.HasPrefix(line, "{") || strings.HasPrefix(line, "[") {
			var doc json.RawMessage
			if err := json.NewDecoder(strings.NewReader(out[start:])).Decode(&doc); err != nil {
				why = err.Error() // not a document, such as a "[notice]" line: try the next candidate
			} else if err := json.Unmarshal(doc, v); err != nil {
				why = err.Error()
				break
			} else {
				return nil
			}
		}
		start += len(line)
	}
	return fmt.Errorf("gh %s: unreadable answer (%s): %q", strings.Join(args, " "), why, out[:min(len(out), 200)])
}
