package horde

// Claims: `horde take <id>` gives one agent-deck session an exclusive hold on an event for two hours, kept in
// <data dir>/claims/<id>.json.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"horde/internal/repo"
)

const (
	claimLease = 2 * time.Hour
	holdLease  = 7 * 24 * time.Hour // --hold: a lead waiting for the owner keeps its claim
	takeUsage  = "usage: horde take <id> | --hold <id> | --done <id> | --release <id>"
)

// takeIDRe keeps an id a plain file name: no separator and no leading dot (the lock file has one).
var takeIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

type takeClaim struct {
	ID         string     `json:"id"`
	Session    string     `json:"session"`
	Profile    string     `json:"profile"`
	At         time.Time  `json:"at"`
	LeaseUntil time.Time  `json:"lease_until"`
	DoneAt     *time.Time `json:"done_at,omitempty"`
}

func runTake(args []string, stdout, stderr io.Writer) int {
	op := "take"
	if len(args) == 2 && (args[0] == "--done" || args[0] == "--release" || args[0] == "--hold") {
		op, args = args[0], args[1:]
	}
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, takeUsage)
		return 64
	}
	msg, err := take(op, args[0], os.Getenv("AGENTDECK_INSTANCE_ID"), os.Getenv("AGENTDECK_PROFILE"))
	if err != nil {
		fmt.Fprintln(stderr, "horde: take refused:", err)
		return 1
	}
	fmt.Fprintln(stdout, msg)
	return 0
}

// take reads, decides and writes under one lock, so of two sessions racing for an id exactly one wins.
func take(op, id, session, profile string) (string, error) {
	if !takeIDRe.MatchString(id) {
		return "", fmt.Errorf("%q is not an event id", id)
	}
	if session == "" {
		return "", errors.New("not inside an agent-deck session (AGENTDECK_INSTANCE_ID is empty), a claim needs a holder")
	}
	dir, err := repo.DataDir()
	if err != nil {
		return "", err
	}
	if op == "take" {
		events, err := feedbackEvents(dir)
		if err != nil {
			return "", err
		}
		known := slices.ContainsFunc(events, func(e watchEvent) bool { return e.id == id })
		if !known {
			rows, err := readReminders(dir)
			if err != nil {
				return "", err
			}
			known = slices.ContainsFunc(rows, func(r reminderRow) bool { return reminderID(r) == id })
		}
		if !known && (strings.HasPrefix(id, "ex-") || strings.HasPrefix(id, "ow-")) {
			// executor and owner notices live only in the watch state; atomic writes make an unlocked read safe
			st, err := loadWatchState(filepath.Join(dir, "watch.json"))
			if err != nil {
				return "", fmt.Errorf("%s is not a current event: no feedback note or reminder has that id, and the watch state is unreadable: %w", id, err)
			}
			_, known = st.Offers[id]
		}
		if !known {
			if strings.HasPrefix(id, "ex-") || strings.HasPrefix(id, "ow-") {
				return "", fmt.Errorf("%s is not a current event: no feedback note or reminder has that id and it is no longer in the watch state", id)
			}
			return "", fmt.Errorf("%s is not a current event: no feedback note or reminder has that id", id)
		}
	}
	unlock, err := lockClaims(dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	path := claimPath(dir, id)
	c, found, readable, err := readClaim(path)
	if err != nil {
		return "", err
	}
	now := time.Now()
	mine := readable && c.Session == session
	holder := fmt.Sprintf("session %s (profile %s)", c.Session, c.Profile)

	if op == "--done" || op == "--release" {
		switch {
		case !readable:
			return "", fmt.Errorf("%s is not claimed", id)
		case !mine:
			return "", fmt.Errorf("%s is held by %s, only the holder may do this", id, holder)
		case op == "--release" && c.DoneAt != nil:
			return "", fmt.Errorf("%s is already done, it stays done", id)
		case op == "--release":
			return "released " + id, os.Remove(path)
		case c.DoneAt != nil:
			return id + " is already done", nil
		}
		c.DoneAt = &now
		return "done " + id, writeClaim(path, c)
	}

	lease, verb := claimLease, "took"
	if op == "--hold" {
		lease, verb = holdLease, "held"
	}
	fresh := takeClaim{ID: id, Session: session, Profile: profile, At: now, LeaseUntil: now.Add(lease)}
	until := "lease until " + fresh.LeaseUntil.Format(time.RFC3339)
	switch {
	case !found:
		return fmt.Sprintf("%s %s, %s", verb, id, until), createClaim(path, fresh)
	case !readable:
		if op == "--hold" {
			return fmt.Sprintf("held %s, %s", id, until), writeClaim(path, fresh)
		}
		return fmt.Sprintf("took over %s: its claim file was unreadable, %s", id, until), writeClaim(path, fresh)
	case c.DoneAt != nil && mine:
		return id + " is already done", nil
	case c.DoneAt != nil:
		return "", fmt.Errorf("%s is already done by %s", id, holder)
	case mine:
		// a plain take renews but never shortens the caller's own lease
		if fresh.LeaseUntil.Before(c.LeaseUntil) {
			fresh.LeaseUntil = c.LeaseUntil
			until = "lease until " + fresh.LeaseUntil.Format(time.RFC3339)
		}
		c.LeaseUntil = fresh.LeaseUntil
		if op == "--hold" {
			return fmt.Sprintf("held %s, %s", id, until), writeClaim(path, c)
		}
		return fmt.Sprintf("renewed %s, %s", id, until), writeClaim(path, c)
	}
	why := "lease expired"
	if now.Before(c.LeaseUntil) {
		why = "not live in agent-deck"
		d, err := readDeck()
		live := false
		if err == nil {
			live, err = d.sessionLive(c.Session)
		}
		switch {
		case err != nil:
			return "", fmt.Errorf("%s is held by %s until %s and agent-deck cannot check whether it is live: %w", id, holder, c.LeaseUntil.Format(time.RFC3339), err)
		case live:
			return "", fmt.Errorf("%s is held by %s until %s", id, holder, c.LeaseUntil.Format(time.RFC3339))
		}
	}
	if op == "--hold" {
		return fmt.Sprintf("held %s, %s", id, until), writeClaim(path, fresh)
	}
	return fmt.Sprintf("took over %s from %s: %s, %s", id, holder, why, until), writeClaim(path, fresh)
}

func claimPath(dir, id string) string { return filepath.Join(dir, "claims", id+".json") }

// lockClaims serializes every reader and writer of the claim files.
func lockClaims(dir string) (func(), error) { return lockFile(filepath.Join(dir, "claims", ".lock")) }

// lockFile waits for an exclusive lock on path; the kernel drops it when the process dies, so it never goes stale.
func lockFile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() { f.Close() }, nil
}

// readClaim: found says the file exists, readable that it names a holder.
func readClaim(path string) (c takeClaim, found, readable bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return takeClaim{}, false, false, nil
	}
	if err != nil {
		return takeClaim{}, false, false, err
	}
	if json.Unmarshal(data, &c) != nil || c.Session == "" {
		return takeClaim{}, true, false, nil
	}
	return c, true, true, nil
}

// readClaims returns the readable claims on the events.
func readClaims(dir string, events []watchEvent) (map[string]takeClaim, error) {
	unlock, err := lockClaims(dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	claims := map[string]takeClaim{}
	for _, e := range events {
		c, _, readable, err := readClaim(claimPath(dir, e.id))
		if err != nil {
			return nil, err
		}
		if readable {
			claims[e.id] = c
		}
	}
	return claims, nil
}

// createClaim writes a claim that must not exist yet.
func createClaim(path string, c takeClaim) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func writeClaim(path string, c takeClaim) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return repo.WriteAtomicMode(path, append(data, '\n'), 0o600)
}

// Everything below talks to agent-deck, for claim holders and for the recipients of `horde watch`.

// deck is one reading of agent-deck: every session of every profile, and each profile's statuses once asked for.
type deck struct {
	all      []deckSession
	profiles map[string]deckProfile
}

type deckProfile struct {
	rows map[string]deckRow
	err  error
}

// deckRow is one row of a profile's `agent-deck list --json`. status_source says how fresh status is: "live" was just
// refreshed, "cached" is the stored value, "stale" is the last observation because the pane capture timed out.
type deckRow struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	StatusSource string `json:"status_source"`
	TmuxSession  string `json:"tmux_session"`
}

func readDeck() (*deck, error) {
	d := &deck{profiles: map[string]deckProfile{}}
	out, err := doneRun(".", "agent-deck", "list", "--json", "-all")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(out), &d.all); err != nil {
		return nil, fmt.Errorf("agent-deck list --json -all: %w", err)
	}
	return d, nil
}

// deckArgs puts the profile in front of an agent-deck command.
func deckArgs(profile string, args ...string) []string {
	if profile == "" {
		return args
	}
	return append([]string{"-p", profile}, args...)
}

// live reports whether s is running. A live status other than stopped or error says so; a cached or stale status
// proves nothing, so tmux is asked whether the session exists. Only a session that `-all` listed may be asked about:
// `agent-deck -p <unknown profile> list` creates the profile.
func (d *deck) live(s deckSession) (bool, error) {
	p, ok := d.profiles[s.Profile]
	if !ok {
		p = readProfile(s.Profile)
		d.profiles[s.Profile] = p
	}
	if p.err != nil {
		return false, fmt.Errorf("statuses of profile %s: %w", s.Profile, p.err)
	}
	r, listed := p.rows[s.ID]
	switch {
	case !listed:
		return false, nil
	case r.StatusSource == "live":
		return r.Status != "stopped" && r.Status != "error", nil
	}
	return tmuxHasSession(r.TmuxSession)
}

func readProfile(profile string) deckProfile {
	out, err := doneRun(".", "agent-deck", deckArgs(profile, "list", "--json")...)
	if err != nil {
		return deckProfile{err: err}
	}
	var rows []deckRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return deckProfile{err: err}
	}
	byID := map[string]deckRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	return deckProfile{rows: byID}
}

// tmuxHasSession asks the tmux server agent-deck uses (not the one this process may run inside) for this exact name.
func tmuxHasSession(name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	env := slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "TMUX=") })
	_, err := doneRunEnv(env, ".", "tmux", "-u", "has-session", "-t", "="+name)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, exec.ErrNotFound): // no tmux to ask is not an answer
		return false, err
	case noTmux(err) || strings.Contains(err.Error(), "can't find session"):
		return false, nil
	}
	return false, err
}

// sessionLive is live for a session known by id alone; a session agent-deck no longer lists is not live.
func (d *deck) sessionLive(id string) (bool, error) {
	i := slices.IndexFunc(d.all, func(s deckSession) bool { return s.ID == id })
	if i < 0 {
		return false, nil
	}
	return d.live(d.all[i])
}

// leadSessions are the live sessions sitting in the main checkout or one of its worktrees, minus executors: those in
// a worktree on a task branch whose task directory exists.
func leadSessions(main string, d *deck, warn func(string, ...any)) ([]deckSession, error) {
	wts, err := listWorktrees(main)
	if err != nil {
		return nil, err
	}
	var leads []deckSession
	for _, s := range d.all {
		i := slices.IndexFunc(wts, func(wt worktreeEntry) bool { return s.Path != "" && samePath(s.Path, wt.path) })
		if i < 0 || executorBranch(main, wts[i].branch) {
			continue
		}
		live, err := d.live(s)
		if err != nil {
			warn("skipped %s: %v", s.ID, err)
		}
		if live {
			leads = append(leads, s)
		}
	}
	return leads, nil
}

func executorBranch(main, branch string) bool {
	id, ok := strings.CutPrefix(strings.TrimPrefix(branch, "feature/"), "task/")
	if !ok || id == "" {
		return false
	}
	fi, err := os.Stat(filepath.Join(main, ".horde", "tasks", id))
	return err == nil && fi.IsDir()
}

// sendQueued hands msg to agent-deck's send queue on stdin, so neither its length nor its text meets a command line,
// and returns the id to ask about its delivery.
func sendQueued(s deckSession, msg string) (string, error) {
	args := deckArgs(s.Profile, "session", "send", "--queue", "--json", "--message-file", "-", s.ID)
	ctx, cancel := context.WithTimeout(context.Background(), doneTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agent-deck", args...)
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = strings.NewReader(msg), &out, &errOut, 5*time.Second
	// ErrWaitDelay: it exited 0 and something it started still holds an output pipe.
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()+errOut.String()))
	}
	var r struct {
		SendID string `json:"send_id"`
	}
	_ = json.Unmarshal(out.Bytes(), &r) // queued all the same: without an id its status check gives up and counts it
	return r.SendID, nil
}

type sendState struct {
	State   string `json:"state"` // queued, typing, typed, uncertain, submitted, landed or failed
	Reason  string `json:"reason"`
	Settled bool   `json:"settled"` // typed or submitted will not change any more
}

func sendStatus(q queuedSend) (sendState, error) {
	var st sendState
	if q.SendID == "" {
		return st, errors.New("agent-deck gave no send_id")
	}
	out, err := doneRun(".", "agent-deck", deckArgs(q.Profile, "session", "send-status", q.SendID, "--json")...)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil || st.State == "" {
		return st, fmt.Errorf("agent-deck session send-status: no state in %q", out)
	}
	return st, nil
}
