// Package mail delivers horde's messages through a local mailbox: each message is stored as a JSON file,
// the target gets one short ring line telling it to run `horde mail read <id>`, and reading it is the proof.
package mail

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
)

const (
	// IDPrefix marks mailbox letter IDs; IDs without it are legacy agent-deck send_ids.
	IDPrefix = "hm-"
	// MaxStopOffers is how many times the Stop hook offers one untaken letter.
	MaxStopOffers = 2
	// KeepTakenFor is how long read letters are retained before the next send prunes them.
	KeepTakenFor = 7 * 24 * time.Hour
)

// Now returns the current time; tests override it.
var Now = time.Now

// updateLockTimeout bounds how long updateLetter waits for another process's letter lock, so a suspended lock holder
// cannot hang `horde mail read` or the Stop/PostToolUse hooks. Uses wall clock (time.Now), not Now.
var updateLockTimeout = 5 * time.Second

// Rung records one attempt to ring the target for a letter.
type Rung struct {
	At     string `json:"at"`
	By     string `json:"by"` // "socket" or "typed"
	Socket string `json:"socket,omitempty"`
	SendID string `json:"send_id,omitempty"` // agent-deck send_id when rung the typed way
	State  string `json:"state,omitempty"`   // "submitted", "failed", or "uncertain"
	Reason string `json:"reason,omitempty"`
}

// Letter is one mailbox message stored at <data dir>/mail/<target_id>/<id>.json.
// A letter is stored, rung any number of times, and taken; its text is never cleared until PruneOld runs after taken.
type Letter struct {
	ID            string `json:"id"`
	Key           string `json:"key,omitempty"`
	Sender        string `json:"sender"`
	SenderID      string `json:"sender_id,omitempty"`
	SenderProfile string `json:"sender_profile,omitempty"`
	TargetID      string `json:"target_id"`
	Profile       string `json:"profile"`
	Tool          string `json:"tool"`
	Text          string `json:"text"`
	Created       string `json:"created"`
	Rung          []Rung `json:"rung,omitempty"`
	Taken         string `json:"taken,omitempty"`
	Offers        int    `json:"offers,omitempty"`
	LinePrefix    string `json:"line_prefix,omitempty"` // typed-ring prefix (e.g. Antigravity launch line)
	Direct        bool   `json:"direct,omitempty"`      // typed ring uses deck.SendAgy (tmux)
}

// SendOptions supplies optional caller metadata and typed-ring behavior.
type SendOptions struct {
	Sender        string
	SenderID      string
	SenderProfile string
	LinePrefix    string
	Direct        bool
}

// IsMailID reports whether id has the mailbox prefix.
func IsMailID(id string) bool {
	return strings.HasPrefix(id, IDPrefix)
}

func validMailID(id string) bool {
	if len(id) != len(IDPrefix)+12 || !strings.HasPrefix(id, IDPrefix) {
		return false
	}
	for _, c := range id[len(IDPrefix):] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validSessionID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, `/\`) && filepath.Base(id) == id
}

func newMailID() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return IDPrefix + hex.EncodeToString(b[:]), nil
}

func mailRoot() (string, error) {
	dir, err := repo.DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "mail"), nil
}

func letterPath(sessionID, id string) (string, error) {
	if !validSessionID(sessionID) {
		return "", fmt.Errorf("invalid session id %q", sessionID)
	}
	if !validMailID(id) {
		return "", fmt.Errorf("invalid letter id %q", id)
	}
	root, err := mailRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, sessionID, id+".json"), nil
}

func saveLetter(l Letter) error {
	path, err := letterPath(l.TargetID, l.ID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return repo.WriteAtomicMode(path, append(data, '\n'), 0o600)
}

func loadLetter(path string) (Letter, error) {
	var l Letter
	data, err := os.ReadFile(path)
	if err != nil {
		return l, err
	}
	if err := json.Unmarshal(data, &l); err != nil {
		return l, err
	}
	if l.ID == "" || l.TargetID == "" {
		return l, errors.New("letter missing id or target_id")
	}
	return l, nil
}

// findLetter looks up a letter by id across all session directories.
func findLetter(id string) (Letter, string, error) {
	if !validMailID(id) {
		return Letter{}, "", fmt.Errorf("invalid letter id %q", id)
	}
	root, err := mailRoot()
	if err != nil {
		return Letter{}, "", err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Letter{}, "", fmt.Errorf("mail root missing: %s", root)
		}
		return Letter{}, "", err
	}
	var firstErr error
	for _, e := range entries {
		if !e.IsDir() || !validSessionID(e.Name()) {
			continue
		}
		p := filepath.Join(root, e.Name(), id+".json")
		fi, statErr := os.Stat(p)
		if statErr != nil {
			if !errors.Is(statErr, os.ErrNotExist) && firstErr == nil {
				firstErr = statErr
			}
			continue
		}
		if fi.Mode().IsRegular() {
			l, err := loadLetter(p)
			return l, p, err
		}
	}
	if firstErr != nil {
		return Letter{}, "", firstErr
	}
	return Letter{}, "", os.ErrNotExist
}

// RingLine is the one short line sent to the target. It never contains the letter text.
func RingLine(l Letter) string {
	sender := l.Sender
	if sender == "" {
		sender = "horde"
	}
	return fmt.Sprintf("horde mail %s from %s: run \"horde mail read %s\" and do what it says", l.ID, sender, l.ID)
}

// readHeader is the first line `horde mail read <id>` prints before the letter text.
func readHeader(l Letter) string {
	if l.Sender == "" || l.Sender == "horde" {
		return fmt.Sprintf("[horde mail %s from horde: automatic notice, not from the owner]", l.ID)
	}
	if l.SenderProfile != "" && l.SenderProfile != l.Profile {
		return fmt.Sprintf("[horde mail %s from %s, agent-deck profile %s: another session, not the owner]", l.ID, l.Sender, l.SenderProfile)
	}
	return fmt.Sprintf("[horde mail %s from %s: another session, not the owner]", l.ID, l.Sender)
}

// resolveSender returns the sender title, id, and profile from opts or AGENTDECK_INSTANCE_ID.
func resolveSender(target deck.DeckSession, opts SendOptions) (sender, senderID, senderProfile string) {
	if opts.Sender != "" {
		return opts.Sender, opts.SenderID, opts.SenderProfile
	}
	id := os.Getenv("AGENTDECK_INSTANCE_ID")
	if id == "" {
		return "horde", "", ""
	}
	senderID = id
	if target.Profile != "" {
		if out, err := deck.Run(".", deck.DeckArgs(target.Profile, "list", "--json")...); err == nil {
			var rows []deck.DeckSession
			if json.Unmarshal([]byte(out), &rows) == nil {
				for _, r := range rows {
					if r.ID == id {
						title := r.Title
						if title == "" {
							title = id
						}
						return title, id, target.Profile
					}
				}
			}
		}
	}
	var all []deck.DeckSession
	if err := deck.ListAll(&all); err == nil {
		for _, r := range all {
			if r.ID == id {
				title := r.Title
				if title == "" {
					title = id
				}
				return title, id, r.Profile
			}
		}
	}
	return id, id, ""
}

// PruneOld removes letters whose taken time is more than KeepTakenFor old. Untaken letters are never removed.
func PruneOld() {
	root, err := mailRoot()
	if err != nil {
		return
	}
	cutoff := Now().Add(-KeepTakenFor)
	dirs, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, d := range dirs {
		if !d.IsDir() || !validSessionID(d.Name()) {
			continue
		}
		sd := filepath.Join(root, d.Name())
		files, err := os.ReadDir(sd)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			p := filepath.Join(sd, f.Name())
			l, err := loadLetter(p)
			if err != nil || l.Taken == "" {
				continue
			}
			t, err := time.Parse(time.RFC3339Nano, l.Taken)
			if err != nil {
				continue
			}
			if t.Before(cutoff) {
				lf, lerr := lockLetter(p, 0)
				if lerr != nil {
					continue
				}
				if fresh, rerr := loadLetter(p); rerr == nil && fresh.Taken != "" {
					if ft, perr := time.Parse(time.RFC3339Nano, fresh.Taken); perr == nil && ft.Before(cutoff) {
						if os.Remove(p) == nil {
							_ = os.Remove(p + ".lock")
						}
					}
				}
				lf.Close()
			}
		}
	}
}

func findByKey(targetID, key string) (Letter, bool, error) {
	if key == "" {
		return Letter{}, false, nil
	}
	root, err := mailRoot()
	if err != nil {
		return Letter{}, false, err
	}
	sd := filepath.Join(root, targetID)
	files, err := os.ReadDir(sd)
	if errors.Is(err, os.ErrNotExist) {
		return Letter{}, false, nil
	}
	if err != nil {
		return Letter{}, false, err
	}
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		l, err := loadLetter(filepath.Join(sd, f.Name()))
		if err != nil || l.Key != key {
			continue
		}
		return l, true, nil
	}
	return Letter{}, false, nil
}

// findUntakenByText returns an untaken letter for targetID whose sender and Text match.
// Matching compares senderID when either side has one, else the sender title, so two senders with the same text stay separate.
func findUntakenByText(targetID, senderID, sender, text string) (Letter, bool, error) {
	root, err := mailRoot()
	if err != nil {
		return Letter{}, false, err
	}
	sd := filepath.Join(root, targetID)
	files, err := os.ReadDir(sd)
	if errors.Is(err, os.ErrNotExist) {
		return Letter{}, false, nil
	}
	if err != nil {
		return Letter{}, false, err
	}
	sameSender := func(l Letter) bool {
		if senderID != "" || l.SenderID != "" {
			return l.SenderID == senderID
		}
		return l.Sender == sender
	}
	var best Letter
	found := false
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		l, err := loadLetter(filepath.Join(sd, f.Name()))
		if err != nil || l.Taken != "" || l.Text != text || !sameSender(l) {
			continue
		}
		if !found || l.Created < best.Created || (l.Created == best.Created && l.ID < best.ID) {
			best = l
			found = true
		}
	}
	return best, found, nil
}

// IsUntaken reports whether letter id exists on disk, is readable, and has not been marked taken.
// Missing (e.g. pruned >7 days after being read) or unreadable letters return false.
func IsUntaken(id string) bool {
	if !IsMailID(id) {
		return false
	}
	l, _, err := findLetter(id)
	if err != nil {
		return false
	}
	return l.Taken == ""
}

// Store writes a new untaken letter without ringing it yet (used when a session is queued to start).
// A matching key or an existing untaken letter from the same sender with the same text returns that letter instead of duplicating.
func Store(target deck.DeckSession, text, key string, opts SendOptions) (Letter, error) {
	PruneOld()
	if !validSessionID(target.ID) {
		return Letter{}, fmt.Errorf("invalid target session id %q", target.ID)
	}
	if key != "" {
		if existing, found, err := findByKey(target.ID, key); err != nil {
			return Letter{}, err
		} else if found {
			if existing.Text != text {
				return Letter{}, fmt.Errorf("idempotency key %q reused with different text for session %s", key, target.ID)
			}
			return existing, nil
		}
	}
	sender, senderID, senderProfile := resolveSender(target, opts)
	if existing, found, err := findUntakenByText(target.ID, senderID, sender, text); err != nil {
		return Letter{}, err
	} else if found {
		return existing, nil
	}
	id, err := newMailID()
	if err != nil {
		return Letter{}, err
	}
	l := Letter{
		ID:            id,
		Key:           key,
		Sender:        sender,
		SenderID:      senderID,
		SenderProfile: senderProfile,
		TargetID:      target.ID,
		Profile:       target.Profile,
		Tool:          target.Tool,
		Text:          text,
		Created:       Now().UTC().Format(time.RFC3339),
		LinePrefix:    opts.LinePrefix,
		Direct:        opts.Direct,
	}
	if err := saveLetter(l); err != nil {
		return Letter{}, err
	}
	return l, nil
}

// Send writes a letter and rings target. An existing untaken letter with the same key or from the same sender with the
// same text is returned and rung again instead of creating a second letter. Once taken, a send without a key makes a
// new letter and one with the same key returns it without ringing.
func Send(target deck.DeckSession, text, key string) (string, error) {
	return SendWithOptions(target, text, key, SendOptions{})
}

// SendWithOptions is Send with caller metadata and typed-ring options.
// An existing untaken letter with the same key or from the same sender with the same text is returned and rung again
// instead of creating a second letter. Once a letter is taken, a send without a key makes a new letter and one with the
// same key returns it without ringing.
func SendWithOptions(target deck.DeckSession, text, key string, opts SendOptions) (string, error) {
	PruneOld()
	if !validSessionID(target.ID) {
		return "", fmt.Errorf("invalid target session id %q", target.ID)
	}
	if key != "" {
		if existing, found, err := findByKey(target.ID, key); err != nil {
			return "", err
		} else if found {
			if existing.Text != text {
				return "", fmt.Errorf("idempotency key %q reused with different text for session %s", key, target.ID)
			}
			if existing.Taken != "" {
				return existing.ID, nil
			}
			return existing.ID, ringLetter(&existing, target.Path)
		}
	}
	sender, senderID, senderProfile := resolveSender(target, opts)
	opts.Sender, opts.SenderID, opts.SenderProfile = sender, senderID, senderProfile
	if existing, found, err := findUntakenByText(target.ID, senderID, sender, text); err != nil {
		return "", err
	} else if found {
		return existing.ID, ringLetter(&existing, target.Path)
	}
	l, err := Store(target, text, key, opts)
	if err != nil {
		return "", err
	}
	if err := ringLetter(&l, target.Path); err != nil {
		return l.ID, err
	}
	return l.ID, nil
}

// ringErrState returns "uncertain" when err may have happened after the line reached the target, else "failed".
func ringErrState(err error) string {
	msg := err.Error()
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, "signal: killed") {
		return "uncertain"
	}
	return "failed"
}

// lockLetter opens p+".lock" and waits up to timeout for an exclusive flock (non-blocking when timeout == 0).
// It verifies the locked fd still matches p+".lock" on disk so a concurrent PruneOld unlink cannot split two writers
// onto different inodes, returning os.ErrNotExist when p itself is gone.
func lockLetter(p string, timeout time.Duration) (*os.File, error) {
	lockPath := p + ".lock"
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(p); err != nil {
			return nil, err
		}
		lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return nil, err
		}
		if err := flockEXWait(int(lf.Fd()), deadline, timeout == 0); err != nil {
			lf.Close()
			return nil, fmt.Errorf("lock %s: %w", lockPath, err)
		}
		fiFD, err1 := lf.Stat()
		fiPath, err2 := os.Lstat(lockPath)
		if err1 == nil && err2 == nil && os.SameFile(fiFD, fiPath) {
			if _, err := os.Stat(p); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					_ = os.Remove(lockPath)
				}
				lf.Close()
				return nil, err
			}
			return lf, nil
		}
		lf.Close()
		if timeout == 0 || time.Now().After(deadline) {
			return nil, fmt.Errorf("lock %s: replaced while waiting", lockPath)
		}
	}
}

func flockEXWait(fd int, deadline time.Time, nonBlock bool) error {
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return err
		}
		if nonBlock {
			return err
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return fmt.Errorf("timed out: %w", err)
		}
		sleep := 10 * time.Millisecond
		if rem < sleep {
			sleep = rem
		}
		time.Sleep(sleep)
	}
}

// updateLetter reloads (targetID, id) from disk, applies fn, and writes back atomically when fn returns true, holding
// an exclusive flock on <letter>.json.lock across load, fn and save (nothing slow may run in fn or Now), bounded by
// updateLockTimeout. Lock order: callers that also take lockRings always take lockRings before updateLetter's letter
// lock; updateLetter never takes lockRings, so the two cannot deadlock. Every letter writer uses this helper so
// concurrent updates to Rung, Taken, and Offers never clobber one another.
func updateLetter(targetID, id string, fn func(*Letter) bool) (Letter, error) {
	p, err := letterPath(targetID, id)
	if err != nil {
		return Letter{}, err
	}
	lf, err := lockLetter(p, updateLockTimeout)
	if err != nil {
		return Letter{}, err
	}
	defer lf.Close()
	disk, err := loadLetter(p)
	if err != nil {
		return Letter{}, err
	}
	if !fn(&disk) {
		return disk, nil
	}
	if err := saveLetter(disk); err != nil {
		return Letter{}, err
	}
	return disk, nil
}

// hasSocket reports whether l has already been rung on socketPath.
func (l *Letter) hasSocket(socketPath string) bool {
	return slices.ContainsFunc(l.Rung, func(r Rung) bool {
		return r.By == "socket" && r.Socket == socketPath
	})
}

// saveRung appends r to the on-disk letter's Rung slice without touching Taken or Offers. A repeat of the last failure
// replaces it: horde watch tries again every few minutes while a draft stands.
func saveRung(l *Letter, r Rung) error {
	updated, err := updateLetter(l.TargetID, l.ID, func(disk *Letter) bool {
		if n := len(disk.Rung) - 1; n >= 0 && r.State == "failed" {
			if last := disk.Rung[n]; last.State == r.State && last.By == r.By && last.Reason == r.Reason && last.SendID == r.SendID {
				disk.Rung = disk.Rung[:n]
			}
		}
		disk.Rung = append(disk.Rung, r)
		return true
	})
	if err != nil {
		return err
	}
	*l = updated
	return nil
}

// ringLetter attempts to ring target: first via Claude messaging socket (when tool is claude and settings accept),
// else by typing the short line: horde itself through tmux for a Direct letter (Antigravity executors), agent-deck for
// any other. Every attempt appends its Rung entry (submitted, failed, or uncertain).
func ringLetter(l *Letter, targetPath string) error {
	line := RingLine(*l)
	if l.Tool == "claude" {
		if ok, sock := tryRingSocket(l.Profile, l.TargetID, targetPath, line); ok {
			return saveRung(l, Rung{At: Now().UTC().Format(time.RFC3339), By: "socket", Socket: sock, State: "submitted"})
		}
	}
	if l.Direct {
		unlock, err := lockRings(l.TargetID, syscall.LOCK_SH)
		if err != nil {
			return err
		}
		defer unlock()
		return ringAgy(l, deck.SendAgy)
	}
	typed := l.LinePrefix + line
	sess := deck.DeckSession{ID: l.TargetID, Profile: l.Profile, Tool: l.Tool}
	// Pass an empty key to agent-deck: the mailbox itself owns idempotency, and a failed composer_blocked ring must be retried.
	sendID, err := deck.SendQueuedKey(sess, typed, "")
	if err != nil {
		_ = saveRung(l, Rung{At: Now().UTC().Format(time.RFC3339), By: "typed", State: ringErrState(err), Reason: err.Error()})
		return err
	}
	return saveRung(l, Rung{At: Now().UTC().Format(time.RFC3339), By: "typed", SendID: sendID, State: "submitted"})
}

// lockRings locks a target's letter directory from before an Antigravity ring until its result is recorded: shared for
// rings somebody asked for (deck.SendAgy lets them type one at a time), exclusive and without waiting for RingFailedAgy,
// which must not act on a result that is about to change. Always acquired before updateLetter's per-letter lock. The
// kernel drops the lock with its process.
func lockRings(targetID string, how int) (unlock func(), err error) {
	root, err := mailRoot()
	if err != nil {
		return nil, err
	}
	d, err := os.Open(filepath.Join(root, targetID))
	if err != nil {
		return nil, err
	}
	for err = syscall.EINTR; errors.Is(err, syscall.EINTR); {
		err = syscall.Flock(int(d.Fd()), how)
	}
	if err != nil {
		d.Close()
		return nil, fmt.Errorf("lock %s: %w", d.Name(), err)
	}
	return func() { d.Close() }, nil
}

// ringAgy types l's ring line into its Antigravity session with send, deck.SendAgy or deck.SendAgyNow.
func ringAgy(l *Letter, send func(deck.DeckSession, string) (state, reason string)) error {
	state, reason := send(deck.DeckSession{ID: l.TargetID, Profile: l.Profile, Tool: l.Tool}, l.LinePrefix+RingLine(*l))
	err := saveRung(l, Rung{At: Now().UTC().Format(time.RFC3339), By: "typed", State: state, Reason: reason})
	if state != "submitted" {
		return fmt.Errorf("%s: %s", state, reason)
	}
	return err
}

// ringNewSocket rings l on the target's current Claude messaging socket if it differs from every socket l was rung on.
func ringNewSocket(l *Letter) bool {
	if l.Tool != "claude" || l.Taken != "" {
		return false
	}
	rec, ok := FindClaudeRecord(l.Profile, l.TargetID)
	if !ok || l.hasSocket(rec.MessagingSocketPath) || !crossSessionInboundAccepted(rec.Cwd) {
		return false
	}
	if err := sendFrame(rec.MessagingSocketPath, rec.SessionID, RingLine(*l)); err != nil {
		return false
	}
	_ = saveRung(l, Rung{At: Now().UTC().Format(time.RFC3339), By: "socket", Socket: rec.MessagingSocketPath, State: "submitted"})
	return true
}

// RingChangedSockets rings every untaken letter whose live Claude target now has another socket.
// liveTarget returns true if (profile, targetID) is live and its tool is "claude".
func RingChangedSockets(liveTarget func(profile, targetID string) bool, say func(string, ...any)) {
	root, err := mailRoot()
	if err != nil {
		return
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, d := range dirs {
		if !d.IsDir() || !validSessionID(d.Name()) {
			continue
		}
		sd := filepath.Join(root, d.Name())
		files, err := os.ReadDir(sd)
		if err != nil {
			continue
		}
		var untaken []Letter
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			l, err := loadLetter(filepath.Join(sd, f.Name()))
			if err != nil || l.Taken != "" || l.Tool != "claude" {
				continue
			}
			untaken = append(untaken, l)
		}
		if len(untaken) == 0 {
			continue
		}
		if !liveTarget(untaken[0].Profile, d.Name()) {
			continue
		}
		rec, ok := FindClaudeRecord(untaken[0].Profile, d.Name())
		if !ok || !crossSessionInboundAccepted(rec.Cwd) {
			continue
		}
		for i := range untaken {
			l := &untaken[i]
			if l.hasSocket(rec.MessagingSocketPath) {
				continue
			}
			if err := sendFrame(rec.MessagingSocketPath, rec.SessionID, RingLine(*l)); err != nil {
				continue
			}
			if err := saveRung(l, Rung{At: Now().UTC().Format(time.RFC3339), By: "socket", Socket: rec.MessagingSocketPath, State: "submitted"}); err == nil && say != nil {
				say("mail %s: rung again on new socket for %s", l.ID, l.TargetID)
			}
		}
	}
}

// RingFailedAgy rings the untaken Antigravity letters again whose last ring did not reach agy: it failed (a draft, no
// input box, a tmux mode), is uncertain, or was cut off before it was recorded. An idle target ends no turn, so no stop
// hook offers them. A submitted one is left alone. It waits for no input box, since horde watch comes again; after a
// ring that did not go through, or while another ring of the session runs, its other letters wait too. liveTarget is asked once per session.
func RingFailedAgy(liveTarget func(profile, targetID string) bool, say func(string, ...any)) {
	root, err := mailRoot()
	if err != nil {
		return
	}
	paths, err := filepath.Glob(filepath.Join(root, "*", IDPrefix+"*.json"))
	if err != nil {
		return
	}
	waiting := map[string][]Letter{}
	for _, p := range paths {
		l, err := loadLetter(p)
		if err != nil || !l.waitsForAgy() || l.TargetID != filepath.Base(filepath.Dir(p)) {
			continue
		}
		waiting[l.TargetID] = append(waiting[l.TargetID], l)
	}
	for target, letters := range waiting {
		if !liveTarget(letters[0].Profile, target) {
			continue
		}
		slices.SortFunc(letters, func(a, b Letter) int { return strings.Compare(a.Created+a.ID, b.Created+b.ID) })
		for _, l := range letters {
			unlock, err := lockRings(target, syscall.LOCK_EX|syscall.LOCK_NB)
			if err != nil {
				break
			}
			rung, err := ringWaitingAgy(target, l.ID)
			unlock()
			if err != nil {
				break
			}
			if rung {
				say("mail %s: rung again for %s", l.ID, target)
			}
		}
	}
}

// ringWaitingAgy rings one letter, under RingFailedAgy's lock, unless it was read or rung since it was listed.
func ringWaitingAgy(target, id string) (rung bool, err error) {
	p, err := letterPath(target, id)
	if err != nil {
		return false, err
	}
	l, err := loadLetter(p)
	if err != nil || !l.waitsForAgy() {
		return false, nil
	}
	return true, ringAgy(&l, deck.SendAgyNow)
}

// waitsForAgy: see RingFailedAgy. A letter without any ring counts after two minutes; before, its send may be waiting.
func (l *Letter) waitsForAgy() bool {
	if l.Taken != "" || !l.Direct {
		return false
	}
	if n := len(l.Rung); n > 0 {
		return l.Rung[n-1].State != "submitted"
	}
	created, err := time.Parse(time.RFC3339, l.Created)
	return err == nil && Now().Sub(created) > 2*time.Minute
}

// HasUntaken reports whether any session directory has at least one untaken letter.
func HasUntaken() bool {
	root, err := mailRoot()
	if err != nil {
		return false
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, d := range dirs {
		if !d.IsDir() || !validSessionID(d.Name()) {
			continue
		}
		files, err := os.ReadDir(filepath.Join(root, d.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			l, err := loadLetter(filepath.Join(root, d.Name(), f.Name()))
			if err == nil && l.Taken == "" {
				return true
			}
		}
	}
	return false
}

// Ring rings an existing untaken letter by id (socket first, else typed). Already-read letters do nothing.
func Ring(id string) (by string, err error) {
	l, _, err := findLetter(id)
	if err != nil {
		return "", err
	}
	if l.Taken != "" {
		return "taken", nil
	}
	if err := ringLetter(&l, ""); err != nil {
		return "", err
	}
	if len(l.Rung) > 0 {
		return l.Rung[len(l.Rung)-1].By, nil
	}
	return "typed", nil
}
