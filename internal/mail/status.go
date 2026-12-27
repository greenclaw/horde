package mail

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
)

// Status reports delivery state in deck.SendState terms. IDs without the hm- prefix are asked from agent-deck.
// A taken letter always reports landed (even after a failed ring); an untaken letter's state comes from its last ring.
func Status(profile, id string) (deck.SendState, error) {
	if !IsMailID(id) {
		return deck.SendStatus(profile, id)
	}
	var st deck.SendState
	if id == "" {
		return st, errors.New("no letter id")
	}
	l, _, err := findLetter(id)
	if err != nil {
		return st, err
	}
	if l.Taken != "" {
		return deck.SendState{State: "landed", LandedAt: l.Taken, Settled: true}, nil
	}
	if len(l.Rung) == 0 {
		return deck.SendState{State: "queued", Settled: false}, nil
	}
	last := l.Rung[len(l.Rung)-1]
	if last.State == "failed" {
		return deck.SendState{State: "failed", Reason: last.Reason, Settled: true}, nil
	}
	if last.State == "uncertain" {
		return deck.SendState{State: "uncertain", Reason: last.Reason, Settled: false}, nil
	}
	if last.By == "typed" && !l.Direct && last.SendID == "" {
		return deck.SendState{State: "uncertain", Reason: "agent-deck gave no send_id", Settled: false}, nil
	}
	if last.By == "typed" && last.SendID != "" {
		prof := l.Profile
		if prof == "" {
			prof = profile
		}
		dst, derr := deck.SendStatus(prof, last.SendID)
		if derr != nil {
			if p, perr := letterPath(l.TargetID, l.ID); perr == nil {
				if fresh, lerr := loadLetter(p); lerr == nil && fresh.Taken != "" {
					return deck.SendState{State: "landed", LandedAt: fresh.Taken, Settled: true}, nil
				}
			}
			return deck.SendState{}, derr
		}
		if dst.State == "failed" {
			// Reload before recording the failed verdict: only update this rung if it is still the last rung and untaken.
			updated, uerr := updateLetter(l.TargetID, l.ID, func(disk *Letter) bool {
				if disk.Taken != "" || len(disk.Rung) == 0 {
					return false
				}
				idx := len(disk.Rung) - 1
				if disk.Rung[idx].By != "typed" || disk.Rung[idx].SendID != last.SendID {
					return false
				}
				disk.Rung[idx].State = "failed"
				disk.Rung[idx].Reason = dst.Reason
				return true
			})
			if uerr != nil {
				if p, perr := letterPath(l.TargetID, l.ID); perr == nil {
					if fresh, lerr := loadLetter(p); lerr == nil && fresh.Taken != "" {
						return deck.SendState{State: "landed", LandedAt: fresh.Taken, Settled: true}, nil
					}
				}
				return deck.SendState{}, fmt.Errorf("agent-deck says failed (%s), not recorded: %w", dst.Reason, uerr)
			}
			if updated.Taken != "" {
				return deck.SendState{State: "landed", LandedAt: updated.Taken, Settled: true}, nil
			}
			if len(updated.Rung) > 0 && (updated.Rung[len(updated.Rung)-1].By != "typed" || updated.Rung[len(updated.Rung)-1].SendID != last.SendID) {
				return deck.SendState{State: "submitted", Settled: false}, nil
			}
			return deck.SendState{State: "failed", Reason: dst.Reason, Settled: true}, nil
		}
		if dst.State == "uncertain" {
			return dst, nil
		}
		if dst.State != "landed" && dst.Settled {
			return deck.SendState{State: "submitted", Reason: dst.Reason, Settled: true}, nil
		}
	}
	return deck.SendState{State: "submitted", Settled: false}, nil
}

// RungByHorde reports whether id is a readable untaken mailbox letter whose last ring was submitted by horde itself
// (over the Claude messaging socket to the target's current live process, or typed directly through tmux), not queued
// through agent-deck.
func RungByHorde(id string) bool {
	if !IsMailID(id) {
		return false
	}
	l, _, err := findLetter(id)
	if err != nil || l.Taken != "" || len(l.Rung) == 0 {
		return false
	}
	last := l.Rung[len(l.Rung)-1]
	if last.State != "submitted" {
		return false
	}
	if last.By == "socket" {
		if last.Socket == "" {
			return false
		}
		rec, ok := FindClaudeRecord(l.Profile, l.TargetID)
		return ok && rec.MessagingSocketPath == last.Socket
	}
	return last.By == "typed" && l.Direct && last.SendID == ""
}

// ResolveRow refreshes a sends.jsonl row's result and timestamp from the mailbox when sendID is a mailbox id.
// Non-mailbox ids return the inputs unchanged. Because only taken letters are ever pruned, a missing letter counts as
// landed at the row's own time; any other read error returns uncertain naming the error.
func ResolveRow(sendID, result string, at time.Time) (string, time.Time) {
	if !IsMailID(sendID) {
		return result, at
	}
	l, _, err := findLetter(sendID)
	if errors.Is(err, os.ErrNotExist) {
		return "landed", at
	}
	if err != nil {
		return strings.TrimSuffix("uncertain: mail unreadable: "+err.Error(), ": "), at
	}
	if l.Taken != "" {
		if t, perr := time.Parse(time.RFC3339Nano, l.Taken); perr == nil {
			return "landed", t
		}
		return "landed", at
	}
	if len(l.Rung) == 0 {
		return "queued", at
	}
	last := l.Rung[len(l.Rung)-1]
	switch last.State {
	case "failed":
		return strings.TrimSuffix("failed: "+last.Reason, ": "), at
	case "uncertain":
		return strings.TrimSuffix("uncertain: "+last.Reason, ": "), at
	}
	return "submitted", at
}

// MarkTakenFromHook marks letter id as taken for sessionID when the sandbox blocked `horde mail read` from writing it.
// For Claude targets, when evSessionID is non-empty and the target has a live cli record, it refuses to mark for a
// different session id. It ignores all errors.
func MarkTakenFromHook(sessionID, id, evSessionID string) {
	if !validSessionID(sessionID) || !validMailID(id) {
		return
	}
	path, err := letterPath(sessionID, id)
	if err != nil {
		return
	}
	l, err := loadLetter(path)
	if err != nil || l.Taken != "" {
		return
	}
	if sockEnv := os.Getenv("CLAUDE_CODE_MESSAGING_SOCKET"); sockEnv != "" && l.Tool == "claude" {
		rec, ok := FindClaudeRecord(l.Profile, l.TargetID)
		if !ok || rec.MessagingSocketPath != sockEnv {
			return
		}
	}
	if evSessionID != "" && l.Tool == "claude" {
		rec, ok := FindClaudeRecord(l.Profile, l.TargetID)
		if ok && rec.SessionID != evSessionID {
			return
		}
	}
	_, _ = updateLetter(sessionID, id, func(disk *Letter) bool {
		if disk.Taken != "" {
			return false
		}
		disk.Taken = Now().UTC().Format(time.RFC3339)
		return true
	})
}

// OfferNext returns the ring line of the oldest untaken letter for sessionID that has been offered fewer
// than MaxStopOffers times, incrementing its offer count. For Claude targets, evSessionID must equal the sessionId in
// the target's live cli record (nested runs inherit AGENTDECK_INSTANCE_ID). Unreadable letters are silently skipped.
func OfferNext(sessionID, evSessionID string) string {
	if !validSessionID(sessionID) {
		return ""
	}
	root, err := mailRoot()
	if err != nil {
		return ""
	}
	sd := filepath.Join(root, sessionID)
	files, err := os.ReadDir(sd)
	if err != nil {
		return ""
	}
	var candidates []Letter
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		l, err := loadLetter(filepath.Join(sd, f.Name()))
		if err != nil || l.Taken != "" || l.Offers >= MaxStopOffers {
			continue
		}
		candidates = append(candidates, l)
	}
	if len(candidates) == 0 {
		return ""
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Created != candidates[j].Created {
			return candidates[i].Created < candidates[j].Created
		}
		return candidates[i].ID < candidates[j].ID
	})
	var rec SessionRecord
	recLoaded, recOK := false, false
	for _, l := range candidates {
		if l.Tool == "claude" {
			if !recLoaded {
				rec, recOK = FindClaudeRecord(l.Profile, l.TargetID)
				recLoaded = true
			}
			if !recOK || evSessionID == "" || rec.SessionID != evSessionID {
				continue
			}
		}
		offered := false
		updated, err := updateLetter(sessionID, l.ID, func(disk *Letter) bool {
			if disk.Taken != "" || disk.Offers >= MaxStopOffers {
				return false
			}
			disk.Offers++
			offered = true
			return true
		})
		if err != nil {
			return "" // never block if we cannot record the offer
		}
		if !offered {
			continue
		}
		return RingLine(updated)
	}
	return ""
}
