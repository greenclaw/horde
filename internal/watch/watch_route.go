package watch

// Routing of executor (ex-) notices: the brief's lead session, else the task repository's live leads, else one live
// lead of another registered repository in the lead's agent-deck profile (the profile fallback).

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
)

const (
	forwardMaxAge = 24 * time.Hour   // an older source record is never forwarded: the backlog before the fallback stays put
	noRouteEvery  = 30 * time.Minute // "nobody to forward to" is logged once per event in this time
)

// execRoute is where one executor notice goes and why.
type execRoute struct {
	sessions  []deck.DeckSession
	note      string // added to the event's text: why its lead did not get it
	why       string // "lead session", "repo lead" or "profile fallback", for the deliver line
	forwarded string // the mark on the event's line when it goes to another repository's lead
}

// resolveExecRecipients is routeExec without the profile fallback (remind_release.go).
func resolveExecRecipients(ee execEvent, wd *watchDeck, warn func(string, ...any)) ([]deck.DeckSession, string, bool) {
	rt, ok := routeExec(ee, wd, nil, false, warn)
	return rt.sessions, rt.note, ok
}

func routeExec(ee execEvent, wd *watchDeck, state *watchState, forward bool, warn func(string, ...any)) (execRoute, bool) {
	taskID := filepath.Base(ee.taskDir)
	leadTitle, err := briefLeadSession(filepath.Join(ee.taskDir, "brief.md"))
	if err != nil {
		warn("%s: unreadable brief: %v", taskID, err)
		return execRoute{}, false
	}
	wts, err := wd.repoWorktrees(ee.repoMain)
	if err != nil {
		warn("%s: git worktrees: %v", taskID, err)
		return execRoute{}, false
	}
	repoProfiles := map[string]bool{}
	for _, s := range wd.Deck.All {
		if slices.ContainsFunc(wts, func(wt deck.WorktreeEntry) bool { return s.Path != "" && repo.SamePath(s.Path, wt.Path) }) {
			repoProfiles[s.Profile] = true
		}
	}
	fallback := func(note string) (execRoute, bool) {
		leads, err := wd.leadSessions(ee.repoMain, warn)
		if err != nil {
			warn("%s: fallback lead lookup failed: %v", taskID, err)
			return execRoute{}, false
		}
		if len(leads) > 0 {
			return execRoute{sessions: leads, note: note, why: "repo lead"}, true
		}
		fresh := !ee.srcAt.IsZero() && time.Since(ee.srcAt) < forwardMaxAge
		plain := func() (execRoute, bool) {
			age := ""
			if forward && ee.srcAt.IsZero() {
				age = " (source time unknown: not forwarded)"
			}
			warn("%s: %s and no live non-executor session in %s%s", taskID, note, ee.repoMain, age)
			return execRoute{}, false
		}
		// only a live session already offered this event can keep it past the day: otherwise the backlog reads nothing more
		if !forward || ee.noForward || !fresh && !wd.liveOffered(state.Offers[ee.event.id]) {
			return plain()
		}
		// a session already offered this event keeps it (its retries and limits), even once the source is a day old
		s, sticky, why := wd.profileFallback(ee.repoMain, leadTitle, repoProfiles, state.Offers[ee.event.id], warn)
		if !sticky && !fresh {
			return plain()
		}
		if why != "" {
			if _, logged := state.NoRoute[ee.event.id]; !logged {
				warn("%s: nobody to forward to (%s: %s and no live non-executor session in %s): %s", ee.event.id, taskID, note, ee.repoMain, why)
				if state.NoRoute == nil {
					state.NoRoute = map[string]time.Time{}
				}
				state.NoRoute[ee.event.id] = time.Now()
			}
			return execRoute{}, false
		}
		mark := fmt.Sprintf("[forwarded: no live lead of %s]", filepath.Base(ee.repoMain))
		return execRoute{sessions: []deck.DeckSession{s}, note: note, why: "profile fallback", forwarded: mark}, true
	}
	if leadTitle == "" {
		return fallback("lead session not found")
	}
	var inRepo, other []deck.DeckSession
	for _, s := range wd.Deck.All {
		if s.Title != leadTitle {
			continue
		}
		if repoProfiles[s.Profile] {
			inRepo = append(inRepo, s)
		} else {
			other = append(other, s)
		}
	}
	var notLive []string // found in a profile but not live: the note says so instead of "not found"
	liveOf := func(cands []deck.DeckSession) ([]deck.DeckSession, error) {
		var live []deck.DeckSession
		for _, s := range cands {
			ok, err := wd.live(s)
			if err != nil {
				return nil, err
			}
			if ok {
				live = append(live, s)
			} else {
				note := fmt.Sprintf("%s (profile %s) %s", s.ID, s.Profile, wd.statusNote(s))
				notLive = append(notLive, note)
				warn("%s: lead session %s is not live: %s", taskID, leadTitle, note)
			}
		}
		return live, nil
	}
	for _, cands := range [][]deck.DeckSession{inRepo, other} {
		matches, err := liveOf(cands)
		if err != nil {
			warn("%s: lead session lookup failed: %v", taskID, err)
			return execRoute{}, false
		}
		if len(matches) == 1 {
			return execRoute{sessions: matches, why: "lead session"}, true
		}
		if len(matches) > 1 {
			return fallback(fmt.Sprintf("lead session %s ambiguous: %s", leadTitle, sessionsNamed(matches)))
		}
	}
	if len(notLive) > 0 {
		return fallback(fmt.Sprintf("lead session %s not live: %s", leadTitle, strings.Join(notLive, "; ")))
	}
	return fallback(fmt.Sprintf("lead session %s not found", leadTitle))
}

// liveOffered says whether a session offers names is live (an earlier fallback pick; the task repository's own leads
// are not live once the fallback is reached). An unreadable status counts as not live.
func (wd *watchDeck) liveOffered(offers map[string]*watchOffer) bool {
	for _, s := range wd.Deck.All {
		if offers[s.ID] != nil {
			if ok, _ := wd.live(s); ok {
				return true
			}
		}
	}
	return false
}

// profileFallback picks one live non-executor lead of another registered repository in the lead profile: a dispatcher
// first, else the newest activity. The lead profile is the profile of the brief's lead rows, else the single profile
// of the task repository's sessions. A candidate already in offers (an earlier tick's pick) wins over both, so a
// forwarded notice stays with one session and its attempt limits; sticky says so. why says what is missing when there
// is none.
func (wd *watchDeck) profileFallback(taskRepo, leadTitle string, repoProfiles map[string]bool, offers map[string]*watchOffer, warn func(string, ...any)) (deck.DeckSession, bool, string) {
	profiles := map[string]bool{}
	for _, s := range wd.Deck.All {
		if leadTitle != "" && s.Title == leadTitle {
			profiles[s.Profile] = true
		}
	}
	from := "the lead session's rows"
	if len(profiles) == 0 {
		profiles, from = repoProfiles, "the task repository's sessions"
	}
	if len(profiles) != 1 {
		return deck.DeckSession{}, false, fmt.Sprintf("no single lead profile in %s (%d profiles)", from, len(profiles))
	}
	var profile string
	for p := range profiles {
		profile = p
	}
	repos, err := repo.ReadRepos()
	if err != nil {
		return deck.DeckSession{}, false, fmt.Sprintf("repos registry unreadable: %v", err)
	}
	activity := map[string]time.Time{}
	for _, s := range wd.sessions {
		if t, err := time.Parse(time.RFC3339Nano, s.LastActivity); err == nil {
			activity[s.Profile+"\x00"+s.ID] = t
		}
	}
	var best deck.DeckSession
	bestRank, found := 0, false
	var bestAt time.Time
	seen := map[string]bool{repo.Canon(taskRepo): true}
	for _, r := range repos {
		if c := repo.Canon(r); seen[c] {
			continue
		} else {
			seen[c] = true
		}
		leads, err := wd.leadSessionsIn(r, profile, warn)
		if err != nil {
			warn("profile fallback: lead sessions of %s: %v", r, err)
			continue
		}
		for _, s := range leads {
			rank := 0
			if offers[s.ID] != nil {
				rank = 2
			} else if strings.HasSuffix(s.Title, "-dispatcher") || strings.HasSuffix(s.Title, "-beck") {
				rank = 1
			}
			at := activity[s.Profile+"\x00"+s.ID]
			if !found || rank > bestRank || rank == bestRank && at.After(bestAt) {
				best, bestRank, bestAt, found = s, rank, at, true
			}
		}
	}
	if !found {
		return deck.DeckSession{}, false, fmt.Sprintf("no live lead of another registered repository in profile %s", profile)
	}
	return best, bestRank == 2, ""
}
