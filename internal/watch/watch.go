package watch

// Watch: one polling tick that tells the live horde leads of a repository about events nobody has taken. launchd
// runs it every few minutes; recipients are computed from agent-deck on every tick, nothing is subscribed.

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/feedback"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
)

const (
	reofferAfter        = 2 * time.Hour
	stalledAfter        = 15 * time.Minute
	claimActivityWindow = 5 * time.Minute  // a stop check this close before the last activity belongs to it
	deliveryWindow      = 30 * time.Minute // agent-deck gives a queued send up after this
	maxOffers           = 3                // per event and recipient
	maxFailed           = 3                // attempts that did not arrive, per event and recipient
	watchInterval       = 300              // seconds between two ticks under launchd
	watchLabel          = "com.horde.watch"
	watchUsage          = "usage: horde watch [--plist] --repo <main checkout> | --seed"
)

type watchEvent struct {
	id, due, repo, repoPath, text string
	oneShot                       bool // ex- events: offered until one delivery is proven, no claim needed
	owner                         bool // ow- events: the same lifecycle, listed under their own heading
	release                       bool // rr- events: the same lifecycle, listed under their own heading (remind_release.go)
	hint                          string
}

// watchState is <data dir>/watch.json.
type watchState struct {
	Seeded           []string                          `json:"seeded,omitempty"`             // event ids that are never offered
	SeededRepos      []string                          `json:"seeded_repos,omitempty"`       // canonical repo paths already seeded for ex- events
	PendingSeedTasks []string                          `json:"pending_seed_tasks,omitempty"` // canonical task dirs that errored during repo seed
	ExecTasks        map[string]string                 `json:"exec_tasks,omitempty"`         // ex- event id -> canonical task dir
	GraceSkipped     map[string]string                 `json:"grace_skipped,omitempty"`      // ex- event id -> parent session id skipped during recordGrace
	OwnerDays        map[string]string                 `json:"owner_days,omitempty"`         // ow- event id -> its local day
	OwnerChecked     map[string]time.Time              `json:"owner_checked,omitempty"`      // canonical repo path -> its last GitHub check
	Offers           map[string]map[string]*watchOffer `json:"offers"`                       // event id, then recipient session id
	Sends            []queuedSend                      `json:"sends,omitempty"`              // queued, outcome not yet known
	Resume           map[string]*resumeState           `json:"resume,omitempty"`             // canonical task dir -> its temporary API-error resumes (watch_resume.go)
	DoneTried        map[string]time.Time              `json:"done_tried,omitempty"`         // canonical task dir -> its last unproven horde done (watch_done.go)
	DoneNotices      map[string]doneNotice             `json:"done_notices,omitempty"`       // canonical task dir -> its closed notice until delivered (watch_done.go)
	DoneUnproven     map[string]*doneUnproven          `json:"done_unproven,omitempty"`      // canonical task dir -> since when its merge is unproven (watch_done.go)
	ReleaseChecked   map[string]time.Time              `json:"release_checked,omitempty"`    // main checkout -> its last read of origin's tags (remind_release.go)
	ReleasePending   map[string]*releasePending        `json:"release_pending,omitempty"`    // main checkout -> its release notice until a delivery is proven
	NoRoute          map[string]time.Time              `json:"no_route,omitempty"`           // ex- event id -> when "nobody to forward to" was last logged (watch_route.go)
	ErrorSeen        map[string]errorSeen              `json:"error_seen,omitempty"`         // session id -> its live "error" readings
}

// errorSeen is one session's unbroken run of live "error" readings: the tick times of the first and the last one.
type errorSeen struct {
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}

// errorConfirmAfter keeps two ticks close together (one LaunchAgent per repository, one state file) from being two
// readings; past errorForget without a reading the run is broken.
var errorConfirmAfter = time.Minute

const errorForget = 30 * time.Minute

// errorStands is deck.Deck.ErrorStands for the tick started at tick: nested claude runs write their end under an
// executor's id (2026-12-22), so an error is believed only when an earlier tick read it too.
func (s *watchState) errorStands(tick time.Time) func(string, bool) bool {
	return func(id string, isError bool) bool {
		if !isError {
			delete(s.ErrorSeen, id)
			return false
		}
		seen, ok := s.ErrorSeen[id]
		if !ok || tick.Sub(seen.Last) > errorForget {
			seen = errorSeen{First: tick}
		}
		seen.Last = tick
		if s.ErrorSeen == nil {
			s.ErrorSeen = map[string]errorSeen{}
		}
		s.ErrorSeen[id] = seen
		return seen.First.Before(tick) && tick.Sub(seen.First) >= errorConfirmAfter
	}
}

// watchOffer is what one recipient has had of one event.
type watchOffer struct {
	Offered time.Time `json:"offered,omitzero"` // when the last send to it was queued
	Count   int       `json:"count"`            // offers that arrived or may have
	Failed  int       `json:"failed"`           // attempts that did not arrive
	Retry   bool      `json:"retry,omitempty"`  // the last attempt is to be repeated without waiting
	Proven  bool      `json:"proven,omitempty"` // agent-deck answered landed for a send: what fires a release reminder

	BlockedSince time.Time `json:"blocked_since,omitzero"` // first send of a streak a typed draft held back (composer_blocked)
	MailID       string    `json:"mail_id,omitempty"`      // untaken mailbox letter to re-ring on retry instead of duplicating

	LeftToDeck bool `json:"left_to_deck,omitempty"` // a Claude child's claim the lead had already seen through agent-deck: never due
}

// due: never offered, to be repeated, or offered long enough ago; and neither limit reached.
func (o *watchOffer) due() bool {
	return o == nil || !o.LeftToDeck && o.Count < maxOffers && o.Failed < maxFailed && (o.Retry || time.Since(o.Offered) > reofferAfter)
}

// dueOneShot: never offered, or the last attempt failed/was uncertain and neither limit is reached.
func (o *watchOffer) dueOneShot() bool {
	return o == nil || !o.LeftToDeck && o.Count < maxOffers && o.Failed < maxFailed && o.Retry
}

// queuedSend is one message in agent-deck's send queue.
type queuedSend struct {
	Session string    `json:"session"`
	Profile string    `json:"profile"`
	SendID  string    `json:"send_id"`
	At      time.Time `json:"at"`
	Events  []string  `json:"events"`
	Counted bool      `json:"counted,omitempty"` // failure already counted in offerAll; kept so a late read still marks landed
}

type sendOutcome int

const (
	landed   sendOutcome = iota // delivered, proven
	arrived                     // settled without proof either way; doubtful for a release notice
	doubtful                    // may have arrived: counted, and repeated
	lost                        // nothing was typed: repeated
	blocked                     // the target's typed draft held it back (composer_blocked): repeated, not failed for blockedFor
)

// blockedFor: how long sends a typed draft holds back are retried without counting as failed attempts.
const blockedFor = 24 * time.Hour

// RunWatch exits 64 on wrong flags. A tick otherwise always exits 0: its errors go to stderr, which launchd logs.
func RunWatch(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repoDir := fs.String("repo", "", "")
	plist := fs.Bool("plist", false, "")
	seed := fs.Bool("seed", false, "")
	err := fs.Parse(args)
	if err != nil || fs.NArg() > 0 || *seed && (*plist || *repoDir != "") || !*seed && *repoDir == "" {
		fmt.Fprintln(stderr, watchUsage)
		return 64
	}
	say := func(w io.Writer, format string, a ...any) {
		fmt.Fprintf(w, "%s watch: %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, a...))
	}
	fail := func(format string, a ...any) { say(stderr, format, a...) }
	if *seed {
		n, err := seedWatch()
		if err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		fmt.Fprintf(stdout, "seeded: %d note(s) recorded so far will not be offered\n", n)
		return 0
	}
	common, err := repo.CommonDir(*repoDir)
	if *plist {
		var text string
		if err == nil {
			text, err = watchPlist(filepath.Dir(common))
		}
		if err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		fmt.Fprint(stdout, text)
		return 0
	}
	if err == nil {
		err = watchTick(filepath.Dir(common), func(format string, a ...any) { say(stdout, format, a...) }, fail)
	}
	if err != nil {
		fail("%v", err)
	}
	return 0
}

// lockWatch takes the one lock of watch.json and returns the file's path.
func lockWatch() (dir, state string, unlock func(), err error) {
	if dir, err = repo.DataDir(); err != nil {
		return "", "", nil, err
	}
	unlock, err = lockFile(filepath.Join(dir, "watch.lock")) // a manual run may overlap the scheduled one
	return dir, filepath.Join(dir, "watch.json"), unlock, err
}

// seedWatch marks every note recorded so far as not to be offered.
func seedWatch() (int, error) {
	dir, path, unlock, err := lockWatch()
	if err != nil {
		return 0, err
	}
	defer unlock()
	state, _ := loadWatchState(path) // a bad state is replaced by this one
	events, err := feedbackEvents(dir)
	if err != nil {
		return 0, err
	}
	state.seed(events)
	return len(events), saveWatchState(path, state)
}

func (s *watchState) seed(events []watchEvent) {
	for _, e := range events {
		if !slices.Contains(s.Seeded, e.id) {
			s.Seeded = append(s.Seeded, e.id)
		}
	}
}

// watchTick checks what became of the queued sends, then sends every live lead one message listing the events that
// are due to it.
func watchTick(main string, say, warn func(string, ...any)) error {
	dir, path, unlock, err := lockWatch()
	if err != nil {
		return err
	}
	defer unlock()
	state, bad := loadWatchState(path)
	fbEvents, err := feedbackEvents(dir)
	if err != nil {
		return err
	}
	rmAll, err := reminderEvents(dir)
	if err != nil {
		return err
	}
	allOpen := append(fbEvents, rmAll...)
	if bad != nil { // what was sent is unknown: stay quiet rather than send the backlog again
		state.seed(allOpen)
		if err := saveWatchState(path, state); err != nil {
			return fmt.Errorf("nothing sent: %w; the state could not be rewritten: %v", bad, err)
		}
		return fmt.Errorf("nothing sent: %w; the state is rewritten with all %d current events seeded", bad, len(allOpen))
	}
	allOpen = slices.DeleteFunc(allOpen, func(e watchEvent) bool { return slices.Contains(state.Seeded, e.id) })
	claims, err := readClaims(dir, allOpen)
	if err != nil {
		return err
	}
	allOpen = slices.DeleteFunc(allOpen, func(e watchEvent) bool { return claims[e.id].DoneAt != nil })
	events := slices.DeleteFunc(slices.Clone(allOpen), func(e watchEvent) bool {
		return e.due != "" && e.repoPath != "" && !repo.SamePath(e.repoPath, main)
	})
	// A tick that cannot remember its sends would repeat them every time, so it proves the state writable first.
	if err := saveWatchState(path, state); err != nil {
		return fmt.Errorf("state not writable, nothing sent: %w", err)
	}
	state.checkSends(say, warn)
	releases := releaseEvents(dir, &state, say, warn) // remind_release.go
	repos, repoErr := repo.ReadRepos()
	if repoErr != nil {
		warn("cannot read repos registry: %v", repoErr)
	}
	repoTasks, erroredRepos, totalOpen := scanOpenTasks(repos, &state, say, warn)
	// one agent-deck read serves closeMerged and the tick, unless closeMerged removed sessions or worktrees
	stands := state.errorStands(time.Now())
	readDeck := func() (*watchDeck, error) {
		wd, err := readWatchDeck()
		if wd != nil {
			wd.Deck.ErrorStands = stands
		}
		return wd, err
	}
	var shared *watchDeck
	var sharedErr error // a failed read is not repeated within the tick
	closedN := closeMerged(repoTasks, &state, func() (*watchDeck, error) {
		if shared == nil && sharedErr == nil {
			shared, sharedErr = readDeck()
		}
		return shared, sharedErr
	}, say, warn) // watch_done.go
	totalOpen -= closedN
	ownerCands := ownerCandidates(repos, &state)
	hasMail := mail.HasUntaken()
	if len(events) > 0 || totalOpen > 0 || len(ownerCands) > 0 || len(state.DoneNotices) > 0 || len(releases) > 0 || hasMail {
		wd, derr := shared, sharedErr
		if wd == nil && derr == nil || closedN > 0 {
			wd, derr = readDeck()
		}
		if derr != nil {
			state.prune(allOpen, nil, erroredRepos, true)
			if serr := saveWatchState(path, state); serr != nil {
				warn("state not saved, the next tick may repeat this one: %v", serr)
			}
			return derr
		}
		if hasMail {
			liveOf := func(tool string) func(profile, targetID string) bool {
				return func(profile, targetID string) bool {
					for _, s := range wd.Deck.All {
						if s.ID == targetID && s.Profile == profile && s.Tool == tool {
							live, err := wd.Deck.Live(s)
							return err == nil && live
						}
					}
					return false
				}
			}
			mail.RingChangedSockets(liveOf("claude"), say)
			mail.RingFailedAgy(liveOf("antigravity"), say)
		}
		execs, erroredTasks, wtErrRepos := collectExecutorEvents(repoTasks, wd, &state, say, warn)
		execs = append(execs, doneEvents(&state, warn)...)
		maps.Copy(erroredRepos, wtErrRepos)
		owners := ownerEvents(ownerCands, wd, &state, warn)
		openAll := slices.Clone(allOpen)
		for _, ee := range execs {
			openAll = append(openAll, ee.event)
		}
		for _, re := range releases {
			openAll = append(openAll, re.event)
		}
		state.prune(openAll, erroredTasks, erroredRepos, repoErr != nil)
		// ex- and ow- events are not in allOpen
		var notices []watchEvent
		for _, ee := range execs {
			notices = append(notices, ee.event)
		}
		for _, oe := range owners {
			notices = append(notices, oe.event)
		}
		// a failure here leaves the notices unclaimed this tick; feedback and reminder offers go on
		nc, cerr := readClaims(dir, notices)
		if cerr != nil {
			warn("reading claims for executor and owner notices: %v", cerr)
		}
		maps.Copy(claims, nc)
		// re-read feedback and reminder claims separately so a failing ex-/ow- claim cannot leave a finished event offered
		maps.Copy(claims, readFreshClaims(dir, events, warn, "reading claims for feedback and reminder events"))
		events = slices.DeleteFunc(events, func(e watchEvent) bool { return claims[e.id].DoneAt != nil })
		err = offerAll(main, events, claims, execs, owners, releases, wd, &state, say, warn)
	} else {
		state.prune(allOpen, nil, erroredRepos, repoErr != nil)
	}
	if serr := saveWatchState(path, state); serr != nil {
		warn("state not saved, the next tick may repeat this one: %v", serr)
	}
	return err
}

// execRepoFromTaskDir extracts <repo> from <repo>/.horde/tasks/<ID>.
func execRepoFromTaskDir(taskDir string) string {
	return filepath.Dir(filepath.Dir(filepath.Dir(taskDir)))
}

// prune forgets every event that is no longer open: its note is gone or seeded, somebody finished it, or its task
// was ended. Offers for a task that errored this tick are kept (unless ship.Ended is true).
func (s *watchState) prune(open []watchEvent, erroredTasks, erroredRepos map[string]bool, keepAllExec bool) {
	s.forgetOwnerDays()
	maps.DeleteFunc(s.ErrorSeen, func(_ string, e errorSeen) bool { return time.Since(e.Last) > errorForget })
	maps.DeleteFunc(s.NoRoute, func(_ string, at time.Time) bool { return time.Since(at) >= noRouteEvery })
	maps.DeleteFunc(s.Offers, func(id string, _ map[string]*watchOffer) bool {
		if strings.HasPrefix(id, "ow-") { // not in open: kept for its day and the next
			_, kept := s.OwnerDays[id]
			return !kept
		}
		if slices.ContainsFunc(open, func(e watchEvent) bool { return e.id == id }) {
			return false
		}
		if strings.HasPrefix(id, "rr-") { // a release notice, kept until its reminders are recorded fired
			for _, p := range s.ReleasePending {
				if p.Event == id {
					return false
				}
			}
			return true
		}
		if strings.HasPrefix(id, "rs-") { // a resume send, kept until the task's next resume or its end
			for _, rs := range s.Resume {
				if rs.Last == id {
					return false
				}
			}
			return true
		}
		if strings.HasPrefix(id, "ex-") {
			taskDir := s.ExecTasks[id]
			if _, pending := s.DoneNotices[taskDir]; pending && taskDir != "" { // its task has ship.json by design (watch_done.go)
				return false
			}
			if taskDir != "" {
				if ship.Ended(taskDir) {
					return true
				}
				if keepAllExec || erroredTasks[taskDir] || erroredRepos[execRepoFromTaskDir(taskDir)] {
					return false
				}
			} else if keepAllExec {
				return false
			}
		}
		return true
	})
	maps.DeleteFunc(s.GraceSkipped, func(id, _ string) bool {
		if slices.ContainsFunc(open, func(e watchEvent) bool { return e.id == id }) {
			return false
		}
		taskDir := s.ExecTasks[id]
		if taskDir != "" {
			if ship.Ended(taskDir) {
				return true
			}
			if keepAllExec || erroredTasks[taskDir] || erroredRepos[execRepoFromTaskDir(taskDir)] {
				return false
			}
		} else if keepAllExec {
			return false
		}
		return true
	})
	maps.DeleteFunc(s.Resume, func(taskDir string, _ *resumeState) bool {
		fi, err := os.Stat(taskDir)
		return err != nil || !fi.IsDir() || ship.Ended(taskDir)
	})
	maps.DeleteFunc(s.ExecTasks, func(id, _ string) bool {
		return s.Offers[id] == nil && s.GraceSkipped[id] == ""
	})
	s.PendingSeedTasks = slices.DeleteFunc(s.PendingSeedTasks, func(taskDir string) bool {
		fi, err := os.Stat(taskDir)
		return err != nil || !fi.IsDir() || ship.Ended(taskDir)
	})
}

// delivered reports whether one delivery of id has already been proven to any recipient,
// including a Claude child claim already seen by its parent through agent-deck (LeftToDeck).
func (s *watchState) delivered(id string) bool {
	for _, o := range s.Offers[id] {
		if o != nil && (o.LeftToDeck || o.Count > 0 && !o.Retry) {
			return true
		}
	}
	return false
}

// proven reports whether agent-deck answered landed for a send of id to any recipient; delivered also counts an
// earlier offer that only may have arrived.
func (s *watchState) proven(id string) bool {
	for _, o := range s.Offers[id] {
		if o != nil && o.Proven {
			return true
		}
	}
	return false
}

// checkSends asks agent-deck what became of each queued send. An uncertain one is left alone until agent-deck's
// delivery window has passed, since it may still land.
func (s *watchState) checkSends(say, warn func(string, ...any)) {
	if len(s.Sends) == 0 {
		return
	}
	total := len(s.Sends)
	var open []queuedSend
	var delivered, failed, uncertain, unproven int
	for _, q := range s.Sends {
		st, err := mail.Status(q.Profile, q.SendID)
		age := time.Since(q.At)
		old := age > reofferAfter // long past the window: no answer will come
		var exit *exec.ExitError
		unknownID := q.SendID == "" || errors.As(err, &exit) && exit.ExitCode() == 2
		switch {
		case err != nil && !unknownID && !old:
			warn("send %s to %s: status unreadable, asking again next tick: %v", q.SendID, q.Session, err)
			open = append(open, q)
		case err != nil:
			warn("send %s to %s: giving up on its status: %v", q.SendID, q.Session, err)
			unproven++
			s.record(q.Events, q.Session, arrived, say, warn)
		case st.State == "landed":
			delivered++
			for _, id := range q.Events {
				if o := s.Offers[id][q.Session]; o != nil && o.MailID == q.SendID {
					o.MailID = ""
				}
			}
			s.record(q.Events, q.Session, landed, say, warn)
		case st.State == "failed":
			if q.Counted {
				continue // already counted when offerAll returned failed; still untaken
			}
			warn("send %s to %s failed: %s", q.SendID, q.Session, st.Reason)
			failed++
			outcome := lost
			if strings.Contains(st.Reason, "composer_blocked") {
				outcome = blocked
			}
			if mail.IsMailID(q.SendID) {
				for _, id := range q.Events {
					if o := s.track(id, q.Session); o != nil {
						o.MailID = q.SendID
					}
				}
			}
			s.record(q.Events, q.Session, outcome, say, warn)
		case st.State == "uncertain" && age > deliveryWindow:
			if q.Counted {
				continue
			}
			warn("send %s to %s is still uncertain: %s", q.SendID, q.Session, st.Reason)
			uncertain++
			if mail.IsMailID(q.SendID) {
				for _, id := range q.Events {
					if o := s.track(id, q.Session); o != nil {
						o.MailID = q.SendID
					}
				}
			}
			s.record(q.Events, q.Session, doubtful, say, warn)
		case st.State != "uncertain" && (st.Settled || old): // typed or submitted for good, without proof
			if q.Counted {
				continue
			}
			unproven++
			// Keep MailID while untaken so any later re-offer rings the same letter instead of creating a duplicate.
			if mail.IsMailID(q.SendID) {
				for _, id := range q.Events {
					if o := s.track(id, q.Session); o != nil {
						o.MailID = q.SendID
					}
				}
			}
			s.record(q.Events, q.Session, arrived, say, warn)
		default:
			open = append(open, q)
		}
	}
	s.Sends = open
	say("delivery: %d delivered, %d failed, %d uncertain, %d unproven, %d pending of %d queued send(s)",
		delivered, failed, uncertain, unproven, len(open), total)
}

// record notes the outcome of a send to session for each of its events that is still tracked, and logs when
// that reaches a limit (warn for one-shot ex-, ow- and rr- events, say for regular events).
func (s *watchState) record(events []string, session string, outcome sendOutcome, say, warn func(string, ...any)) {
	for _, id := range events {
		o := s.Offers[id][session]
		if o == nil {
			continue
		}
		log := say
		if strings.HasPrefix(id, "ex-") || strings.HasPrefix(id, "ow-") || strings.HasPrefix(id, "rr-") {
			log = warn
		}
		outcome := outcome
		if outcome == arrived && strings.HasPrefix(id, "rr-") { // fired means delivered: offered again up to the limits
			outcome = doubtful
		}
		o.Proven = o.Proven || outcome == landed
		o.Retry = outcome != landed && outcome != arrived
		if outcome == landed {
			o.Offered = time.Now()
		}
		if outcome != blocked {
			o.BlockedSince = time.Time{}
		} else if o.BlockedSince.IsZero() {
			o.BlockedSince = time.Now()
		}
		if outcome == blocked && time.Since(o.BlockedSince) < blockedFor {
			continue // the owner is typing there: retried on the next tick, not a failed attempt
		} // past the day each blocked send is a failed attempt (brief decision: 24h, then today's three-attempt rule)
		if outcome == lost || outcome == blocked {
			if o.Failed++; o.Failed == maxFailed {
				log("%s: giving up on session %s after %d failed attempts", id, session, maxFailed)
			}
		} else if o.Count++; o.Count == maxOffers {
			log("%s: offered to session %s %d times, not again", id, session, maxOffers)
		}
	}
}

// recordGrace: a claim younger than this may precede agent-deck's own record of it.
const recordGrace = 2 * time.Minute

type peekResult struct {
	from map[string]bool // child session ids with a record
	err  error
}

// inboxChildren lists the child session ids in one non-consuming agent-deck answer (cached per key and tick). Empty or
// null is no records. A record that should name a child and does not makes the answer unreadable: with onlyParent,
// that is a record of target_kind "parent" (peek also holds other kinds); otherwise any record.
func inboxChildren(cache map[string]peekResult, key, what string, s deck.DeckSession, onlyParent bool, warn func(string, ...any), args ...string) peekResult {
	if r, ok := cache[key]; ok {
		return r
	}
	r := peekResult{from: map[string]bool{}}
	out, err := deck.Run(".", deck.DeckArgs(s.Profile, args...)...)
	var recs []struct {
		Child string `json:"child_session_id"`
		Kind  string `json:"target_kind"`
	}
	if t := strings.TrimSpace(out); err == nil && t != "" && t != "null" {
		err = json.Unmarshal([]byte(t), &recs)
	}
	for _, x := range recs {
		if x.Child != "" {
			r.from[x.Child] = true
		} else if err == nil && (!onlyParent || x.Kind == "parent") {
			err = errors.New("a record without child_session_id")
		}
	}
	if err != nil {
		r.err = err
		warn("%s of %s (%s): %v, offering its executor events", what, s.ID, s.Title, err)
	}
	cache[key] = r
	return r
}

// pendingFrom says whether agent-deck still holds a record from child for lead s that the lead has not drained: in
// its inbox (peek, non-consuming) or in the dead-letter queue (a completion whose delivery failed; listed for the whole
// host, a record names only its child). Then a queued notice must end the lead's wait. A failed answer says yes (a
// duplicate notice is cheaper than a missed one) and warns once per tick.
func pendingFrom(cache map[string]peekResult, s deck.DeckSession, child string, warn func(string, ...any)) bool {
	p := inboxChildren(cache, "peek/"+s.Profile+"/"+s.ID, "inbox peek", s, true, warn, "inbox", "peek", "--json", s.ID)
	if p.err != nil || p.from[child] {
		return true
	}
	d := inboxChildren(cache, "dead/"+s.Profile, "inbox dead-letter list", s, false, warn, "inbox", "dead-letter", "list", "--store", "dead-letter", "--json")
	return d.err != nil || d.from[child]
}

// track returns the record of an event for one recipient, creating it.
func (s *watchState) track(id, session string) *watchOffer {
	if s.Offers[id] == nil {
		s.Offers[id] = map[string]*watchOffer{}
	}
	if s.Offers[id][session] == nil {
		s.Offers[id][session] = &watchOffer{}
	}
	return s.Offers[id][session]
}

// inFlight says whether a send of the event to the session still has no outcome.
func (s *watchState) inFlight(id, session string) bool {
	return slices.ContainsFunc(s.Sends, func(q queuedSend) bool { return q.Session == session && slices.Contains(q.Events, id) })
}

// claimBeforeFailedShip marks a claim strictly older than an existing ship.json as already handled: a failed ship
// reopened by a later non-answering sends.jsonl row (model, pause, menu or a refused send) must not re-offer the
// claim the lead already tried to ship.
func claimBeforeFailedShip(ee execEvent, state *watchState, say func(string, ...any)) bool {
	if ee.srcAt.IsZero() {
		return false
	}
	fi, err := os.Stat(filepath.Join(ee.taskDir, "ship.json"))
	if err != nil || fi.IsDir() || !ee.srcAt.Before(fi.ModTime()) {
		return false
	}
	o := state.track(ee.event.id, answeredBy)
	o.Count, o.Retry = 1, false
	if state.ExecTasks == nil {
		state.ExecTasks = map[string]string{}
	}
	state.ExecTasks[ee.event.id] = ee.taskDir
	say("%s: claim predates failed ship.json (%s), notice %s not sent", filepath.Base(ee.taskDir), fi.ModTime().UTC().Format(time.RFC3339), ee.event.id)
	return true
}

// readFreshClaims re-reads claims for events, falling back to per-event reads if the batch fails on one claim file.
func readFreshClaims(dir string, events []watchEvent, warn func(string, ...any), label string) map[string]takeClaim {
	if len(events) == 0 {
		return nil
	}
	if c, err := readClaims(dir, events); err == nil {
		return c
	} else if len(events) == 1 {
		warn("%s: %v", label, err)
		return nil
	}
	// If the claims directory itself cannot be created/locked, avoid repeating the same error per event.
	if fi, err := os.Stat(filepath.Join(dir, "claims")); err == nil && !fi.IsDir() {
		warn("%s: %s is not a directory", label, filepath.Join(dir, "claims"))
		return nil
	}
	out := map[string]takeClaim{}
	for _, e := range events {
		c, err := readClaims(dir, []watchEvent{e})
		if err != nil {
			warn("%s (%s): %v", label, e.id, err)
			continue
		}
		maps.Copy(out, c)
	}
	return out
}

// offerAll sends every due recipient one message combining feedback/reminder events (for main's live leads) and
// executor events (for each task's brief lead, or fallback to that task repo's live leads), and records the sends.
func offerAll(main string, open []watchEvent, claims map[string]takeClaim, execs []execEvent, owners []ownerEvent, releases []releaseEvent, wd *watchDeck, state *watchState, say, warn func(string, ...any)) error {
	claimsDir, _ := repo.DataDir()
	var order []deck.DeckSession
	bySession := map[string][]watchEvent{}
	taskByID := map[string]string{}
	addFor := func(s deck.DeckSession, e watchEvent) {
		if _, exists := bySession[s.ID]; !exists {
			order = append(order, s)
		}
		if !slices.ContainsFunc(bySession[s.ID], func(x watchEvent) bool { return x.id == e.id }) {
			bySession[s.ID] = append(bySession[s.ID], e)
		}
	}

	// held: a live session holds a claim on the event (a done claim has been dropped before), so nobody is offered it
	held := func(id string) bool {
		c, claimed := claims[id]
		if !claimed || !time.Now().Before(c.LeaseUntil) {
			return false
		}
		live, err := wd.SessionLive(c.Session)
		if err != nil { // unknown is not dead
			warn("%s stays with session %s: %v", id, c.Session, err)
		}
		return live || err != nil
	}
	var free []watchEvent
	for _, e := range open {
		if !held(e.id) {
			free = append(free, e)
		}
	}
	var leadErr error
	if len(free) > 0 {
		leads, err := wd.leadSessions(main, warn)
		if err != nil {
			leadErr = fmt.Errorf("lead sessions for %s: %w", main, err)
		} else {
			for _, s := range leads {
				for _, e := range free {
					if !state.inFlight(e.id, s.ID) && state.Offers[e.id][s.ID].due() {
						addFor(s, e)
					}
				}
			}
		}
	}

	whyOf := map[string]string{} // session id + "\x00" + event id -> why it goes there; "" is "repo lead"
	peeks := map[string]peekResult{}
	for _, ee := range execs {
		if slices.Contains(state.Seeded, ee.event.id) || state.delivered(ee.event.id) || claims[ee.event.id].DoneAt != nil || held(ee.event.id) {
			continue
		}
		if ee.kind == "claimed" && (staleClaim(ee, state, say, warn) || claimBeforeFailedShip(ee, state, say)) { // watch_claim.go
			continue
		}
		rt, ok := routeExec(ee, wd, state, true, warn) // watch_route.go
		if !ok {
			continue
		}
		recipients := rt.sessions
		ev := ee.event
		if rt.note != "" {
			ev.text = fmt.Sprintf("%s (%s)", ev.text, rt.note)
		}
		if rt.forwarded != "" {
			ev.text += " " + rt.forwarded
		}
		markLeftToDeck := func(parentID string) {
			o := state.track(ev.id, parentID)
			o.LeftToDeck, o.Retry = true, false
			if state.ExecTasks == nil {
				state.ExecTasks = map[string]string{}
			}
			state.ExecTasks[ev.id] = ee.taskDir
			delete(state.GraceSkipped, ev.id)
		}
		// If the executor's Claude parent is among the recipients and already saw the claim through agent-deck,
		// skip every recipient this tick (mark LeftToDeck once past recordGrace, else record GraceSkipped so
		// removing the child before the next tick does not re-offer to the parent while a vanished parent still
		// falls back to another lead).
		if ee.kind == "claimed" && ee.hasExec && isClaudeSession(ee.execSess) && ee.execSess.ParentSessionID != "" {
			if i := slices.IndexFunc(recipients, func(s deck.DeckSession) bool { return ee.execSess.ParentSessionID == s.ID }); i >= 0 {
				parent := recipients[i]
				if !state.inFlight(ev.id, parent.ID) && state.Offers[ev.id][parent.ID].dueOneShot() &&
					!pendingFrom(peeks, parent, ee.execSess.ID, warn) && ee.claimAtOK {
					if time.Since(ee.claimAt) >= recordGrace {
						// agent-deck's own record already reached the lead: leave it there, for good (#183, #16).
						markLeftToDeck(parent.ID)
					} else {
						if state.GraceSkipped == nil {
							state.GraceSkipped = map[string]string{}
						}
						state.GraceSkipped[ev.id] = parent.ID
						if state.ExecTasks == nil {
							state.ExecTasks = map[string]string{}
						}
						state.ExecTasks[ev.id] = ee.taskDir
					}
					continue
				}
			}
		} else if ee.kind == "claimed" && !ee.hasExec && !ee.execErr {
			if parentID := state.GraceSkipped[ev.id]; parentID != "" &&
				slices.ContainsFunc(recipients, func(s deck.DeckSession) bool { return s.ID == parentID }) {
				markLeftToDeck(parentID)
				continue
			}
		}
		for _, s := range recipients {
			if state.inFlight(ev.id, s.ID) || !state.Offers[ev.id][s.ID].dueOneShot() {
				continue
			}
			delete(state.GraceSkipped, ev.id)
			taskByID[ev.id] = ee.taskDir
			whyOf[s.ID+"\x00"+ev.id] = rt.why
			addFor(s, ev)
		}
	}

	for _, oe := range owners {
		ev := oe.event
		if slices.Contains(state.Seeded, ev.id) || state.delivered(ev.id) || claims[ev.id].DoneAt != nil || held(ev.id) {
			continue
		}
		leads, err := wd.leadSessions(oe.repoMain, warn)
		if err != nil {
			warn("%s: lead sessions for %s: %v", ev.id, oe.repoMain, err)
		}
		for _, s := range leads {
			if !state.inFlight(ev.id, s.ID) && state.Offers[ev.id][s.ID].dueOneShot() {
				addFor(s, ev)
			}
		}
	}

	for _, re := range releases {
		ev := re.event
		if state.proven(ev.id) {
			continue
		}
		recipients := releaseRecipients(re, wd, warn)
		state.noteSpent(re.repoMain, ev.id, recipients)
		for _, s := range recipients {
			if !state.inFlight(ev.id, s.ID) && state.Offers[ev.id][s.ID].dueOneShot() {
				addFor(s, ev)
			}
		}
	}

	rememberTask := func(id string) {
		if dir, ok := taskByID[id]; ok {
			if state.ExecTasks == nil {
				state.ExecTasks = map[string]string{}
			}
			state.ExecTasks[id] = dir
		}
	}
	offered, sends, queued := map[string]bool{}, 0, 0
	for _, s := range order {
		due := bySession[s.ID]
		if len(due) == 0 {
			continue
		}
		// Partition due events: events with an existing untaken mailbox letter re-ring that letter by id
		// (so a changed event set never duplicates the earlier live letter); fresh events share one new letter.
		type sendGroup struct {
			mailID string
			events []watchEvent
		}
		var groups []sendGroup
		byMail := map[string]int{}
		var fresh []watchEvent
		for _, e := range due {
			mid := ""
			if o := state.Offers[e.id][s.ID]; o != nil && o.MailID != "" {
				st, serr := mail.Status(s.Profile, o.MailID)
				switch {
				case serr == nil && st.State == "landed", errors.Is(serr, os.ErrNotExist):
					// Read (or pruned >7d after being read): mark landed and never resend.
					o.MailID = ""
					rememberTask(e.id)
					state.record([]string{e.id}, s.ID, landed, say, warn)
					continue
				case serr != nil && !mail.IsUntaken(o.MailID):
					// Unreadable letter file: send a fresh letter instead of looping uncertain until arrived.
					warn("mail %s status unreadable, sending fresh notice for %s: %v", o.MailID, e.id, serr)
					o.MailID = ""
				case serr != nil:
					// Letter itself is readable and untaken (agent-deck send-status failed): keep ringing the same letter.
					mid = o.MailID
				default:
					mid = o.MailID
				}
			}
			if mid == "" {
				fresh = append(fresh, e)
				continue
			}
			if idx, ok := byMail[mid]; ok {
				groups[idx].events = append(groups[idx].events, e)
			} else {
				byMail[mid] = len(groups)
				groups = append(groups, sendGroup{mailID: mid, events: []watchEvent{e}})
			}
		}
		if len(fresh) > 0 {
			groups = append(groups, sendGroup{events: fresh})
		}
		for _, grp := range groups {
			if claimsDir != "" {
				fresh := readFreshClaims(claimsDir, grp.events, warn, "reading claims before send")
				grp.events = slices.DeleteFunc(grp.events, func(e watchEvent) bool {
					return fresh[e.id].DoneAt != nil
				})
				if len(grp.events) == 0 {
					continue
				}
			}
			ids := make([]string, len(grp.events))
			whys := make([]string, len(grp.events))
			for i, e := range grp.events {
				ids[i] = e.id
				whys[i] = whyOf[s.ID+"\x00"+e.id]
				if o := state.Offers[e.id][s.ID]; o != nil && o.Retry && !o.BlockedSince.IsZero() {
					whys[i] = "retry after composer_blocked"
				} else if whys[i] == "" {
					whys[i] = "repo lead"
				}
			}
			sends++
			now := time.Now()
			var sendID string
			var err error
			if grp.mailID != "" {
				sendID = grp.mailID
				var by string
				by, err = mail.Ring(sendID)
				if err == nil && by == "taken" {
					for _, id := range ids {
						o := state.track(id, s.ID)
						o.MailID = ""
						rememberTask(id)
					}
					state.record(ids, s.ID, landed, say, warn)
					continue
				}
			} else {
				sendID, err = mail.Send(s, watchMessage(grp.events), "")
			}
			if err != nil {
				if sendID != "" {
					st, serr := mail.Status(s.Profile, sendID)
					if serr == nil && st.State == "landed" {
						for _, id := range ids {
							o := state.track(id, s.ID)
							o.MailID = ""
							rememberTask(id)
						}
						state.record(ids, s.ID, landed, say, warn)
						continue
					}
					if serr == nil && st.State == "failed" {
						warn("send to %s (%s, profile %s) failed: %v", s.ID, s.Title, s.Profile, err)
						for _, id := range ids {
							o := state.track(id, s.ID)
							o.MailID = sendID
							rememberTask(id)
						}
						state.record(ids, s.ID, lost, say, warn)
						// Keep sendID so checkSends catches a late read (e.g. via Stop hook) before retrying.
						state.Sends = append(state.Sends, queuedSend{Session: s.ID, Profile: s.Profile, SendID: sendID, At: now, Events: ids, Counted: true})
						continue
					}
					warn("send to %s (%s, profile %s) uncertain (kept as %s): %v", s.ID, s.Title, s.Profile, sendID, err)
					queued++
					state.Sends = append(state.Sends, queuedSend{Session: s.ID, Profile: s.Profile, SendID: sendID, At: now, Events: ids})
					for _, id := range ids {
						o := state.track(id, s.ID)
						o.Offered, o.Retry, o.MailID = now, false, sendID
						rememberTask(id)
						offered[id] = true
					}
					continue
				}
				warn("send to %s (%s, profile %s) failed: %v", s.ID, s.Title, s.Profile, err)
				for _, id := range ids {
					state.track(id, s.ID)
					rememberTask(id)
				}
				state.record(ids, s.ID, lost, say, warn)
				continue
			}
			queued++
			state.Sends = append(state.Sends, queuedSend{Session: s.ID, Profile: s.Profile, SendID: sendID, At: now, Events: ids})
			for _, id := range ids {
				o := state.track(id, s.ID)
				o.Offered, o.Retry, o.MailID = now, false, sendID
				rememberTask(id)
				offered[id] = true
			}
			say("queued %d event(s) for %s (%s, profile %s): exit 0, send_id %s", len(grp.events), s.ID, s.Title, s.Profile, sendID)
			for i, id := range ids {
				say("deliver %s -> %s (%s): %s", id, s.Title, s.Profile, whys[i])
			}
		}
	}
	if sends > 0 {
		say("offered %d event(s): %d of %d send(s) queued", len(offered), queued, sends)
	}
	return leadErr
}

type watchSession struct {
	deck.DeckSession
	Command         string `json:"command"`
	ParentSessionID string `json:"parent_session_id"`
	Conversation    string `json:"conversation"`
	ConversationID  string `json:"conversation_id"`
	LastActivity    string `json:"last_activity_at"` // RFC 3339; picks the profile fallback (watch_route.go)
}

type watchStatusProfile struct {
	rows map[string]executor.StatusProfileRow
	err  error
}

type watchDeck struct {
	*deck.Deck
	leads       map[string]leadsResult
	sessions    []watchSession
	statusProfs map[string]watchStatusProfile
	worktrees   map[string][]deck.WorktreeEntry
}

type leadsResult struct {
	sessions []deck.DeckSession
	err      error
}

// leadSessions is the package function once per repository and tick: its warnings are not repeated and every
// recipient list of the tick is the same one.
func (wd *watchDeck) leadSessions(main string, warn func(string, ...any)) ([]deck.DeckSession, error) {
	return wd.leadSessionsIn(main, "", warn)
}

// leadSessionsIn is leadSessions of one profile ("" for all), cached the same way.
func (wd *watchDeck) leadSessionsIn(main, profile string, warn func(string, ...any)) ([]deck.DeckSession, error) {
	key := repo.Canon(main) + "\x00" + profile
	if c, ok := wd.leads[key]; ok {
		return c.sessions, c.err
	}
	if wd.leads == nil {
		wd.leads = map[string]leadsResult{}
	}
	sessions, err := deck.LeadSessionsIn(main, profile, wd.Deck, warn)
	wd.leads[key] = leadsResult{sessions, err}
	return sessions, err
}

func readWatchDeck() (*watchDeck, error) {
	var sessions []watchSession
	if err := deck.ListAll(&sessions); err != nil {
		return nil, err
	}
	all := make([]deck.DeckSession, len(sessions))
	for i, s := range sessions {
		all[i] = s.DeckSession
	}
	return &watchDeck{
		Deck:        &deck.Deck{All: all, Profiles: map[string]deck.DeckProfile{}},
		sessions:    sessions,
		statusProfs: map[string]watchStatusProfile{},
		worktrees:   map[string][]deck.WorktreeEntry{},
	}, nil
}

func (wd *watchDeck) loadProfile(profile string) watchStatusProfile {
	if p, ok := wd.statusProfs[profile]; ok {
		return p
	}
	out, err := deck.Run(".", deck.DeckArgs(profile, "list", "--json")...)
	if err != nil {
		p := watchStatusProfile{err: err}
		wd.statusProfs[profile] = p
		wd.Deck.Profiles[profile] = deck.DeckProfile{Err: err}
		return p
	}
	var rows []executor.StatusProfileRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		p := watchStatusProfile{err: err}
		wd.statusProfs[profile] = p
		wd.Deck.Profiles[profile] = deck.DeckProfile{Err: err}
		return p
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	if err := deck.CheckOwnRow(profile, ids); err != nil {
		p := watchStatusProfile{err: err}
		wd.statusProfs[profile] = p
		wd.Deck.Profiles[profile] = deck.DeckProfile{Err: err}
		return p
	}
	sByID := make(map[string]executor.StatusProfileRow, len(rows))
	dByID := make(map[string]deck.DeckRow, len(rows))
	for _, r := range rows {
		sByID[r.ID] = r
		dByID[r.ID] = r.DeckRow
	}
	p := watchStatusProfile{rows: sByID}
	wd.statusProfs[profile] = p
	wd.Deck.Profiles[profile] = deck.DeckProfile{Rows: dByID}
	return p
}

// sessionsNamed lists sessions as "<id> (profile <p>)".
func sessionsNamed(ss []deck.DeckSession) string {
	var parts []string
	for _, s := range ss {
		parts = append(parts, s.ID+" (profile "+s.Profile+")")
	}
	return strings.Join(parts, ", ")
}

// statusNote is what the profile's listing says of s, for a warning that names why it is not live.
func (wd *watchDeck) statusNote(s deck.DeckSession) string {
	p := wd.loadProfile(s.Profile)
	if p.err != nil {
		return fmt.Sprintf("statuses of profile %s unreadable: %v", s.Profile, p.err)
	}
	r, ok := p.rows[s.ID]
	if !ok {
		return "not listed in its profile"
	}
	note := fmt.Sprintf("status %s (%s)", r.Status, r.StatusSource)
	if r.StatusSource != "live" {
		note += ", no tmux session " + r.TmuxSession
	}
	return note
}

func (wd *watchDeck) live(s deck.DeckSession) (bool, error) {
	wd.loadProfile(s.Profile)
	return wd.Deck.Live(s)
}

func (wd *watchDeck) statusRow(s watchSession) (executor.StatusProfileRow, error) {
	p := wd.loadProfile(s.Profile)
	if p.err != nil {
		return executor.StatusProfileRow{}, fmt.Errorf("statuses of profile %s: %w", s.Profile, p.err)
	}
	r, ok := p.rows[s.ID]
	if !ok {
		return executor.StatusProfileRow{}, errors.New("session not listed in profile")
	}
	if r.Tool == "" {
		r.Tool = s.Tool
	}
	if r.Command == "" {
		r.Command = s.Command
	}
	if r.Conversation == "" {
		r.Conversation = s.Conversation
	}
	if r.ConversationID == "" {
		r.ConversationID = s.ConversationID
	}
	if r.Path == "" {
		r.Path = s.Path
	}
	return r, nil
}

func (wd *watchDeck) repoWorktrees(repoMain string) ([]deck.WorktreeEntry, error) {
	key := repo.Canon(repoMain)
	if wts, ok := wd.worktrees[key]; ok {
		return wts, nil
	}
	wts, err := deck.ListWorktrees(key)
	if err != nil {
		return nil, err
	}
	wd.worktrees[key] = wts
	return wts, nil
}

type execEvent struct {
	event     watchEvent
	kind      string // "claimed", "stalled", "resume" or "prompt"
	taskDir   string
	repoMain  string
	execSess  watchSession
	hasExec   bool
	execErr   bool      // TaskExecutorLookup failed: cannot prove whether the executor session is gone
	claimAt   time.Time // when the stop check of a claim by a Claude executor was made
	claimAtOK bool
	sc        report.StopCheck // kind claimed: the stop check claimed
	noForward bool             // asks for no action: the profile fallback skips it (watch_route.go)
	srcAt     time.Time        // when its source record (stop check, stall, API error, closed task) was made; zero: unknown
}

func isClaudeSession(s watchSession) bool {
	return s.Tool == "claude" || (s.Tool == "" && s.Claude != "")
}

func capRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func claimedEventID(taskDir string, sc report.StopCheck) string {
	return "ex-" + repo.Sum(fmt.Sprintf("%s\n%t\n%t\n%s\n%s", taskDir, sc.OK, sc.GaveUp, sc.ReportSHA256, sc.Head))[:10]
}

func claimedEventText(taskID, taskDir string, sc report.StopCheck) string {
	read := "horde report check " + repo.ShellWord(taskDir)
	if sc.OK {
		return fmt.Sprintf("%s: executor claimed completion, stop check ok; read: %s", taskID, read)
	}
	if len(sc.Problems) > 0 {
		return fmt.Sprintf("%s: executor claimed completion, stop check refused (%s); read: %s", taskID, capRunes(sc.Problems[0], 120), read)
	}
	return fmt.Sprintf("%s: executor claimed completion, stop check refused; read: %s", taskID, read)
}

func stalledEventID(taskDir string, activity time.Time) string {
	return "ex-" + repo.Sum(fmt.Sprintf("%s\nstalled\n%s", taskDir, activity.UTC().Format(time.RFC3339Nano)))[:10]
}

func stopCheckTime(path string, sc report.StopCheck, warn func(string, ...any), taskID string) (time.Time, bool) {
	if sc.CheckedAt != "" {
		if t, err := time.Parse(time.RFC3339Nano, sc.CheckedAt); err == nil {
			return t, true
		}
		if t, err := time.Parse(time.RFC3339, sc.CheckedAt); err == nil {
			return t, true
		}
		warn("%s: unparseable stop-check.json checked_at %q, falling back to file mtime", taskID, sc.CheckedAt)
	}
	if fi, err := os.Stat(path); err == nil {
		return fi.ModTime(), true
	}
	warn("%s: cannot determine stop-check.json time", taskID)
	return time.Time{}, false
}

// scanOpenTasks inspects registered repos on disk without calling agent-deck. Repos with no open tasks are
// seeded immediately so idle ticks do not spawn agent-deck subprocesses.
func scanOpenTasks(repos []string, state *watchState, say, warn func(string, ...any)) (map[string][]string, map[string]bool, int) {
	repoTasks := map[string][]string{}
	erroredRepos := map[string]bool{}
	seenRepo := map[string]bool{}
	totalOpen := 0
	for _, repoPath := range repos {
		repoCanon := repo.Canon(repoPath)
		if seenRepo[repoCanon] {
			continue
		}
		seenRepo[repoCanon] = true
		tasksDir := filepath.Join(repoCanon, ".horde", "tasks")
		entries, err := os.ReadDir(tasksDir)
		if errors.Is(err, os.ErrNotExist) {
			if !slices.Contains(state.SeededRepos, repoCanon) {
				state.SeededRepos = append(state.SeededRepos, repoCanon)
				say("seeded repo %s: 0 executor event(s)", repoCanon)
			}
			continue
		}
		if err != nil {
			warn("repo %s: cannot read tasks: %v", repoCanon, err)
			erroredRepos[repoCanon] = true
			continue
		}
		var openIDs []string
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			taskID := entry.Name()
			taskDir := filepath.Join(tasksDir, taskID)
			if ship.Ended(taskDir) {
				continue
			}
			openIDs = append(openIDs, taskID)
		}
		if len(openIDs) == 0 {
			if !slices.Contains(state.SeededRepos, repoCanon) {
				state.SeededRepos = append(state.SeededRepos, repoCanon)
				say("seeded repo %s: 0 executor event(s)", repoCanon)
			}
			continue
		}
		repoTasks[repoCanon] = openIDs
		totalOpen += len(openIDs)
	}
	return repoTasks, erroredRepos, totalOpen
}

// collectExecutorEvents scans open tasks for Source A (claimed completion) and Source B (stalled Antigravity
// executor). The first time a repo is seen, its current ex- events are seeded without offering and any task that
// errored is recorded in PendingSeedTasks so its events are seeded (not offered) when its lookup first succeeds.
func collectExecutorEvents(repoTasks map[string][]string, wd *watchDeck, state *watchState, say, warn func(string, ...any)) ([]execEvent, map[string]bool, map[string]bool) {
	var open []execEvent
	erroredTasks := map[string]bool{}
	resumeErrored := map[string]bool{} // a failed resume check: offers kept, seeding not deferred
	erroredRepos := map[string]bool{}
	repos := slices.Sorted(maps.Keys(repoTasks))
	sessionByID := make(map[string]watchSession, len(wd.sessions))
	for _, s := range wd.sessions {
		sessionByID[s.ID] = s
	}
	for _, repoCanon := range repos {
		wts, err := wd.repoWorktrees(repoCanon)
		if err != nil {
			warn("repo %s: git worktrees: %v", repoCanon, err)
			erroredRepos[repoCanon] = true
			continue
		}
		tasksDir := filepath.Join(repoCanon, ".horde", "tasks")
		var repoEvents, resumeEvents []execEvent
		var repoErrored []string
		for _, taskID := range repoTasks[repoCanon] {
			taskDir := filepath.Join(tasksDir, taskID)
			markErr := func() {
				if !erroredTasks[taskDir] {
					erroredTasks[taskDir] = true
					repoErrored = append(repoErrored, taskDir)
				}
			}
			scPath := filepath.Join(taskDir, "stop-check.json")
			scData, scErr := os.ReadFile(scPath)
			hasSC := scErr == nil
			if scErr != nil && !errors.Is(scErr, os.ErrNotExist) {
				warn("%s: unreadable stop-check.json: %v", taskID, scErr)
				markErr()
				continue
			}
			var sc report.StopCheck
			if hasSC {
				if err := json.Unmarshal(scData, &sc); err != nil {
					warn("%s: invalid stop-check.json: %v", taskID, err)
					markErr()
					continue
				}
			}
			// ponytail: executor.TaskExecutorLookup calls deck.ExecutorSession, which runs one
			// `agent-deck list --json -all` per open task per tick (N+1); upgrade by passing
			// the tick's session list into deck.ExecutorSession when internal/deck may change.
			deckSess, hasExec, execErr := executor.TaskExecutorLookup(taskID, sc, hasSC, wts)
			var execSess watchSession
			if execErr != nil {
				warn("%s: executor session lookup: %v", taskID, execErr)
				markErr()
				hasExec = false
			} else if hasExec {
				if ws, ok := sessionByID[deckSess.ID]; ok {
					execSess = ws
				} else {
					execSess = watchSession{DeckSession: deckSess}
				}
			}
			if hasSC {
				ev := watchEvent{
					id:       claimedEventID(taskDir, sc),
					repo:     filepath.Base(repoCanon),
					repoPath: repoCanon,
					text:     claimedEventText(taskID, taskDir, sc),
					oneShot:  true,
				}
				ce := execEvent{
					event: ev, kind: "claimed", taskDir: taskDir, repoMain: repoCanon,
					execSess: execSess, hasExec: hasExec, execErr: execErr != nil, sc: sc,
				}
				if hasExec && isClaudeSession(execSess) {
					ce.claimAt, ce.claimAtOK = stopCheckTime(scPath, sc, warn, taskID)
					ce.srcAt = ce.claimAt
				} else { // quiet: only a Claude claim's time was ever warned about, and a warning here would repeat every tick
					ce.srcAt, _ = stopCheckTime(scPath, sc, func(string, ...any) {}, taskID)
				}
				repoEvents = append(repoEvents, ce)
			}
			if ee, ok, failed := resumeExecutor(taskID, taskDir, repoCanon, sc, hasSC, scPath, execSess, hasExec && execErr == nil, wd, state, say, warn); ok {
				resumeEvents = append(resumeEvents, ee) // never seeded: it takes two ticks of watching to arise
			} else if failed {
				resumeErrored[taskDir] = true // keeps the task's offers, but never defers its seeding
			}
			// a stall is live when first seen too: never seeded either (watch_stall.go)
			if ee, ok, keep := stallExecutor(taskID, taskDir, repoCanon, execSess, hasExec && execErr == nil, wd, warn); ok {
				resumeEvents = append(resumeEvents, ee)
			} else if keep {
				resumeErrored[taskDir] = true
			}
			if execErr == nil && hasExec && (execSess.Tool == "antigravity" || execSess.Tool == "") {
				row, rowErr := wd.statusRow(execSess)
				if rowErr != nil {
					warn("%s: executor status lookup failed: %v", taskID, rowErr)
					markErr()
				} else if row.Tool == "antigravity" {
					mtime, lk, actErr := executor.AntigravityActivityNote(taskID, row)
					if lk.WsErr != nil {
						warn("%s: antigravity workspace lookup failed, matched by title: %v", taskID, lk.WsErr)
					}
					if actErr != nil {
						warn("%s: antigravity status unknown: %v", taskID, actErr)
						markErr()
					} else if time.Since(mtime) > stalledAfter {
						newerSC := false
						scTimeErr := false
						// A claim is not idleness: a check made at most claimActivityWindow before the last activity (or
						// after it) answers it, the final message landing after the check (#68). An older check, ok or
						// not, does not: a fix round after it that goes idle is stalled; a claim then rewrites the check.
						if hasSC {
							scTime, ok := stopCheckTime(scPath, sc, warn, taskID)
							if !ok {
								markErr()
								scTimeErr = true
							} else if !scTime.Before(mtime.Add(-claimActivityWindow)) {
								newerSC = true
							}
						}
						if !newerSC && !scTimeErr {
							evID := stalledEventID(taskDir, mtime)
							text := fmt.Sprintf("%s: Antigravity executor idle since %s without a completion claim; look: horde status %s", taskID, mtime.Format(time.RFC3339), repo.ShellWord(taskDir))
							// agy logs are read only while the one-shot notice has not yet been seeded or delivered (a notice
							// still in flight or exhausted for one lead may still be offered to another recipient)
							needLimit := slices.Contains(state.SeededRepos, repoCanon) &&
								!slices.Contains(state.Seeded, evID) &&
								!state.delivered(evID)
							if needLimit {
								limitLine, limitWarn := executor.AntigravityLimitNote(row)
								if limitWarn != "" {
									warn("%s: %s", taskID, limitWarn)
								}
								if limitLine != "" {
									text += "; " + limitLine
								}
							}
							ev := watchEvent{
								id:       evID,
								repo:     filepath.Base(repoCanon),
								repoPath: repoCanon,
								text:     text,
								oneShot:  true,
							}
							repoEvents = append(repoEvents, execEvent{
								event: ev, kind: "stalled", taskDir: taskDir, repoMain: repoCanon,
								execSess: execSess, hasExec: hasExec, srcAt: mtime,
							})
						}
					}
				}
			}
		}
		open = append(open, resumeEvents...)
		if !slices.Contains(state.SeededRepos, repoCanon) {
			for _, ee := range repoEvents {
				state.seed([]watchEvent{ee.event})
			}
			for _, td := range repoErrored {
				if !slices.Contains(state.PendingSeedTasks, td) {
					state.PendingSeedTasks = append(state.PendingSeedTasks, td)
				}
			}
			state.SeededRepos = append(state.SeededRepos, repoCanon)
			say("seeded repo %s: %d executor event(s)", repoCanon, len(repoEvents))
			if len(repoErrored) > 0 {
				warn("repo %s: %d task(s) deferred for per-task seeding on lookup error", repoCanon, len(repoErrored))
			}
			continue
		}
		for _, ee := range repoEvents {
			if slices.Contains(state.PendingSeedTasks, ee.taskDir) {
				state.seed([]watchEvent{ee.event})
				continue
			}
			open = append(open, ee)
		}
		state.PendingSeedTasks = slices.DeleteFunc(state.PendingSeedTasks, func(td string) bool {
			return execRepoFromTaskDir(td) == repoCanon && !erroredTasks[td]
		})
	}
	maps.Copy(erroredTasks, resumeErrored)
	return open, erroredTasks, erroredRepos
}

var (
	leadSessionRe = regexp.MustCompile(`(?m)Lead session:[ \t]*(.*)`)
	nextFieldRe   = regexp.MustCompile(`\s+Base:`)
)

func briefLeadSession(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	header, _, _ := strings.Cut(string(data), "\n## ")
	m := leadSessionRe.FindStringSubmatch(header)
	if m == nil {
		return "", nil
	}
	val := m[1]
	if loc := nextFieldRe.FindStringIndex(val); loc != nil {
		val = val[:loc[0]]
	}
	return strings.TrimSpace(val), nil
}

// watchKinds are the feedback kinds that are offered; stop-refused and launch-refused are not.
var watchKinds = map[string]bool{"note": true, "digest": true, "digest-error": true}

// feedbackEvents is the source of events: every row of a kind in watchKinds. A further source is one more
// function like this one.
func feedbackEvents(dir string) ([]watchEvent, error) {
	data, err := os.ReadFile(filepath.Join(dir, "feedback.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var events []watchEvent
	seen := map[string]bool{}
	for _, line := range strings.SplitAfter(string(data), "\n") {
		var r feedback.FeedbackRow
		if !strings.HasSuffix(line, "\n") || json.Unmarshal([]byte(line), &r) != nil || !watchKinds[r.Kind] {
			continue
		}
		if id := feedback.FeedbackID(r); !seen[id] {
			seen[id] = true
			repo := ""
			if r.Repo != "" {
				repo = filepath.Base(r.Repo)
			}
			events = append(events, watchEvent{id: id, repo: repo, text: r.Text})
		}
	}
	return events, nil
}

// reminderEvents is the second source of events: due reminders across all repos.
func reminderEvents(dir string) ([]watchEvent, error) {
	rows, err := readReminders(dir)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var events []watchEvent
	for _, r := range rows {
		if r.Kind != "" { // on-release reminders: remind_release.go
			continue
		}
		due, err := time.ParseInLocation("2006-01-02", r.Due, time.Local)
		if err != nil || due.After(today) {
			continue
		}
		repo := ""
		if r.Repo != "" {
			repo = filepath.Base(r.Repo)
		}
		events = append(events, watchEvent{id: reminderID(r), due: r.Due, repo: repo, repoPath: r.Repo, text: r.Text})
	}
	return events, nil
}

// loadWatchState returns the stored state, or an empty one. A missing file is a first run; a file that cannot be read
// or does not hold a state is an error, returned with the empty state.
func loadWatchState(path string) (watchState, error) {
	empty := watchState{Offers: map[string]map[string]*watchOffer{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return empty, err
	}
	var s watchState
	if err := json.Unmarshal(data, &s); err != nil {
		return empty, fmt.Errorf("%s is corrupt: %w", path, err)
	}
	if s.Offers == nil {
		return empty, fmt.Errorf("%s is corrupt: it holds no offers", path)
	}
	return s, nil
}

func saveWatchState(path string, s watchState) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return repo.WriteAtomicMode(path, append(data, '\n'), 0o600)
}

// watchMessage is typed into another session's prompt, so event text keeps only what prints.
// Runs of spaces inside single-quoted shell words (started at a word boundary, including escaped apostrophes) stay intact;
// control whitespace such as tabs or newlines still becomes a single space so raw control keys never reach the prompt.
func watchMessage(events []watchEvent) string {
	clean := func(s string) string {
		s = strings.Map(func(r rune) rune {
			switch {
			case unicode.IsSpace(r):
				return ' '
			case !unicode.IsPrint(r): // control, format, bidi and zero-width characters
				return -1
			}
			return r
		}, s)
		s = strings.Trim(s, " ")
		var out strings.Builder
		inQuote, prevSpace := false, true
		for i := 0; i < len(s); i++ {
			c := s[i]
			switch {
			case inQuote && c == '\'':
				if strings.HasPrefix(s[i:], `'\''`) {
					out.WriteString(`'\''`)
					i += 3
					prevSpace = false
					continue
				}
				inQuote = false
				out.WriteByte(c)
				prevSpace = false
			case !inQuote && c == '\'' && prevSpace:
				inQuote = true
				out.WriteByte(c)
				prevSpace = false
			case !inQuote && c == ' ':
				if !prevSpace {
					out.WriteByte(' ')
				}
				prevSpace = true
			default:
				out.WriteByte(c)
				prevSpace = c == ' '
			}
		}
		return out.String()
	}
	var regular, execs, owners, releases []watchEvent
	for _, e := range events {
		if e.release {
			releases = append(releases, e)
		} else if e.owner {
			owners = append(owners, e)
		} else if e.oneShot {
			execs = append(execs, e)
		} else {
			regular = append(regular, e)
		}
	}
	var b strings.Builder
	if len(regular) > 0 {
		fmt.Fprintf(&b, "[horde watch] automatic notice, not from the owner: %d new or unclaimed\n", len(regular))
		for _, e := range regular {
			text := []rune(clean(e.text))
			if e.due != "" {
				fmt.Fprintf(&b, "%s  due %s  %s  %s\n", e.id, clean(e.due), clean(e.repo), string(text[:min(len(text), 100)]))
			} else {
				fmt.Fprintf(&b, "%s  %s  %s\n", e.id, clean(e.repo), string(text[:min(len(text), 100)]))
			}
		}
		b.WriteString("Read: horde feedback show <id> | take one: horde take <id> (waiting for the owner: horde take --hold <id>) | finished: horde take --done <id>\n")
	}
	if len(execs) > 0 {
		if len(regular) > 0 {
			fmt.Fprintf(&b, "\nExecutor updates (%d):\n", len(execs))
		} else {
			fmt.Fprintf(&b, "[horde watch] automatic notice, not from the owner: %d executor update(s)\n", len(execs))
		}
		for _, e := range execs {
			fmt.Fprintf(&b, "%s  %s  %s\n", e.id, clean(e.repo), clean(e.text))
		}
	}
	if len(owners) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		} else {
			b.WriteString("[horde watch] automatic notice, not from the owner\n")
		}
		fmt.Fprintf(&b, "Waiting for the owner (%d):\n", len(owners))
		for _, e := range owners {
			fmt.Fprintf(&b, "%s  %s  %s\n    list: %s\n", e.id, clean(e.repo), clean(e.text), clean(e.hint))
		}
	}
	if len(releases) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		} else {
			b.WriteString("[horde watch] automatic notice, not from the owner\n")
		}
		fmt.Fprintf(&b, "Released, checks to run now (%d):\n", len(releases))
		for _, e := range releases {
			fmt.Fprintf(&b, "%s  %s  %s\n    %s\n", e.id, clean(e.repo), clean(e.text), clean(e.hint))
		}
	}
	return b.String()
}

// watchPlist is the LaunchAgent that runs a tick for main. launchd gives a job a minimal PATH, so the plist names the
// directories of agent-deck (found now, and first), horde, and the tmux and git they start.
func watchPlist(main string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	agentDeck, err := exec.LookPath("agent-deck")
	if err != nil {
		return "", err
	}
	if agentDeck, err = filepath.Abs(agentDeck); err != nil {
		return "", err
	}
	dirs := []string{filepath.Dir(agentDeck), filepath.Dir(exe)}
	for _, name := range []string{"tmux", "git", "gh"} {
		if p, err := exec.LookPath(name); err == nil && filepath.IsAbs(p) {
			dirs = append(dirs, filepath.Dir(p))
		}
	}
	var path []string
	for _, d := range append(dirs, "/usr/bin", "/bin", "/usr/sbin", "/sbin") {
		if !slices.Contains(path, d) {
			path = append(path, d)
		}
	}
	data, err := repo.DataDir()
	if err != nil {
		return "", err
	}
	if data, err = filepath.Abs(data); err != nil { // launchd starts the job in /
		return "", err
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		return "", err
	}
	str := func(s string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s)) // a Builder never fails
		return "<string>" + b.String() + "</string>"
	}
	env := "<key>PATH</key>" + str(strings.Join(path, ":"))
	if os.Getenv("HORDE_HOME") != "" || os.Getenv("XDG_DATA_HOME") != "" { // the job must see the same data dir
		env += "<key>HORDE_HOME</key>" + str(data)
	}
	log := str(filepath.Join(data, "watch.log"))
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>` + str(watchLabel) + `
	<key>StartInterval</key><integer>` + fmt.Sprint(watchInterval) + `</integer>
	<key>ProgramArguments</key>
	<array>` + str(exe) + str("watch") + str("--repo") + str(main) + `</array>
	<key>EnvironmentVariables</key>
	<dict>` + env + `</dict>
	<key>StandardOutPath</key>` + log + `
	<key>StandardErrorPath</key>` + log + `
	<!-- launchd must not kill what agent-deck leaves running to deliver a queued send -->
	<key>AbandonProcessGroup</key><true/>
</dict>
</plist>
`, nil
}
