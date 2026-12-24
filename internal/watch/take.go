package watch

// Claims: `horde take <id>` gives one agent-deck session an exclusive hold on an event for two hours, kept in
// <data dir>/claims/<id>.json.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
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

func RunTake(args []string, stdout, stderr io.Writer) int {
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
	checkedKnown := false
	switch op {
	case "take":
		if err := checkKnownEvent(dir, id); err != nil {
			return "", err
		}
		checkedKnown = true
	case "--done", "--hold":
		if _, err := os.Stat(claimPath(dir, id)); errors.Is(err, os.ErrNotExist) {
			if err := checkKnownEvent(dir, id); err != nil {
				return "", err
			}
			checkedKnown = true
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

	if op == "--release" {
		switch {
		case !readable:
			return "", fmt.Errorf("%s is not claimed", id)
		case !mine:
			return "", fmt.Errorf("%s is held by %s, only the holder may do this", id, holder)
		case c.DoneAt != nil:
			return "", fmt.Errorf("%s is already done, it stays done", id)
		}
		return "released " + id, os.Remove(path)
	}

	lease, verb := claimLease, "took"
	if op == "--hold" {
		lease, verb = holdLease, "held"
	}
	fresh := takeClaim{ID: id, Session: session, Profile: profile, At: now, LeaseUntil: now.Add(lease)}
	if op == "--done" {
		fresh.DoneAt = &now
	}
	until := "lease until " + fresh.LeaseUntil.Format(time.RFC3339)
	switch {
	case !found:
		if op == "--done" || op == "--hold" {
			if !checkedKnown {
				if err := checkKnownEvent(dir, id); err != nil {
					return "", err
				}
			}
		}
		if op == "--done" {
			return "done " + id, createClaim(path, fresh)
		}
		return fmt.Sprintf("%s %s, %s", verb, id, until), createClaim(path, fresh)
	case !readable:
		if op == "--done" || op == "--hold" {
			if !checkedKnown {
				if err := checkKnownEvent(dir, id); err != nil {
					return "", err
				}
			}
		}
		if op == "--done" {
			return fmt.Sprintf("done %s (claim file was unreadable)", id), writeClaim(path, fresh)
		}
		if op == "--hold" {
			return fmt.Sprintf("held %s, %s", id, until), writeClaim(path, fresh)
		}
		return fmt.Sprintf("took over %s: its claim file was unreadable, %s", id, until), writeClaim(path, fresh)
	case c.DoneAt != nil && mine:
		return id + " is already done", nil
	case c.DoneAt != nil:
		return "", fmt.Errorf("%s is already done by %s", id, holder)
	case mine:
		if op == "--done" {
			c.DoneAt = &now
			return "done " + id, writeClaim(path, c)
		}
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
		d, err := deck.ReadDeck()
		live := false
		if err == nil {
			live, err = d.SessionLive(c.Session)
		}
		switch {
		case err != nil:
			return "", fmt.Errorf("%s is held by %s until %s and agent-deck cannot check whether it is live: %w", id, holder, c.LeaseUntil.Format(time.RFC3339), err)
		case live:
			if op == "--done" {
				return "", fmt.Errorf("%s is held by %s, only the holder may do this", id, holder)
			}
			return "", fmt.Errorf("%s is held by %s until %s", id, holder, c.LeaseUntil.Format(time.RFC3339))
		}
	}
	if op == "--done" {
		return fmt.Sprintf("done %s (took over from %s: %s)", id, holder, why), writeClaim(path, fresh)
	}
	if op == "--hold" {
		return fmt.Sprintf("held %s, %s", id, until), writeClaim(path, fresh)
	}
	return fmt.Sprintf("took over %s from %s: %s, %s", id, holder, why, until), writeClaim(path, fresh)
}

// checkKnownEvent reports whether id names a current feedback note, reminder, or watch-state notice.
func checkKnownEvent(dir, id string) error {
	events, err := feedbackEvents(dir)
	if err != nil {
		return err
	}
	known := slices.ContainsFunc(events, func(e watchEvent) bool { return e.id == id })
	if !known {
		rows, err := readReminders(dir)
		if err != nil {
			return err
		}
		known = slices.ContainsFunc(rows, func(r reminderRow) bool { return reminderID(r) == id })
	}
	if !known && (strings.HasPrefix(id, "ex-") || strings.HasPrefix(id, "ow-")) {
		// executor and owner notices live only in the watch state; atomic writes make an unlocked read safe
		st, err := loadWatchState(filepath.Join(dir, "watch.json"))
		if err != nil {
			return fmt.Errorf("%s is not a current event: no feedback note or reminder has that id, and the watch state is unreadable: %w", id, err)
		}
		_, known = st.Offers[id]
	}
	if !known {
		if strings.HasPrefix(id, "ex-") || strings.HasPrefix(id, "ow-") {
			return fmt.Errorf("%s is not a current event: no feedback note or reminder has that id and it is no longer in the watch state", id)
		}
		return fmt.Errorf("%s is not a current event: no feedback note or reminder has that id", id)
	}
	return nil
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
