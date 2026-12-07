package main

// Resume: an idle Claude executor whose last turn ended on a transient API overload (a synthetic transcript entry
// with apiErrorType overloaded_error) while it had open work gets one queued line from horde watch; when that does not
// help, the brief's lead gets a one-shot executor notice. A quota or rate limit (429) is never resumed.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	resumeText   = "The API error was temporary. Continue the task from where you stopped."
	resumeMax    = 3 // resumes per task within resumeWindow
	resumeWindow = time.Hour
)

// resumeState is what watch.json keeps per canonical task dir.
type resumeState struct {
	ErrorAt    string      `json:"error_at,omitempty"`   // timestamp of the overload entry of the current candidate
	FirstSeen  time.Time   `json:"first_seen,omitzero"`  // the tick that first saw it
	Resumes    []time.Time `json:"resumes,omitempty"`    // resumes queued within resumeWindow
	Last       string      `json:"last,omitempty"`       // rs- id of the last resume send, settled by checkSends
	Notice     string      `json:"notice,omitempty"`     // why the candidate was not resumed: its ex- notice is raised
	Unreadable bool        `json:"unreadable,omitempty"` // the transcript could not be read: logged once
}

func (r *resumeState) clearCandidate() {
	r.ErrorAt, r.FirstSeen, r.Last, r.Notice = "", time.Time{}, "", ""
}

func resumeNoticeID(taskDir, errorAt string) string {
	return "ex-" + sum(fmt.Sprintf("%s\nresume\n%s", taskDir, errorAt))[:10]
}

// resumeExecutor runs the resume rule for one open task and returns the executor notice to raise, if any.
func resumeExecutor(taskID, taskDir, repoCanon string, sc stopCheck, hasSC bool, scPath string, execSess watchSession, hasExec bool, wd *watchDeck, state *watchState, say, warn func(string, ...any)) (execEvent, bool) {
	if !hasExec || !isClaudeSession(execSess) {
		return execEvent{}, false
	}
	if state.Resume == nil {
		state.Resume = map[string]*resumeState{}
	}
	rs := state.Resume[taskDir]
	if rs == nil {
		rs = &resumeState{}
		state.Resume[taskDir] = rs
	}
	now := time.Now()
	rs.Resumes = slices.DeleteFunc(rs.Resumes, func(t time.Time) bool { return now.Sub(t) > resumeWindow })
	defer func() {
		if rs.ErrorAt == "" && len(rs.Resumes) == 0 && !rs.Unreadable {
			delete(state.Resume, taskDir)
		}
	}()

	open, err := openWork(taskDir, sc, hasSC, scPath, warn, taskID)
	if err != nil {
		warn("%s: resume check: %v", taskID, err)
		return execEvent{}, false
	}
	if !open {
		rs.clearCandidate()
		return execEvent{}, false
	}
	row, err := wd.statusRow(execSess)
	if err != nil {
		warn("%s: resume check: executor status: %v", taskID, err)
		return execEvent{}, false
	}
	if row.Status != "waiting" && row.Status != "idle" { // running a turn, stopped or unknown
		rs.clearCandidate()
		return execEvent{}, false
	}
	// agent-deck's own transcript_path only: a Claude id guessed by glob may name an older conversation
	errorAt, overloaded, err := lastOverload(row.TranscriptPath)
	if err != nil {
		if !rs.Unreadable {
			warn("%s: executor transcript unreadable, not resumed: %v", taskID, err)
			rs.Unreadable = true
		}
		return execEvent{}, false
	}
	rs.Unreadable = false
	if !overloaded {
		rs.clearCandidate()
		return execEvent{}, false
	}
	if rs.ErrorAt != errorAt { // first seen: resumed on the next tick
		rs.clearCandidate()
		rs.ErrorAt, rs.FirstSeen = errorAt, now
		return execEvent{}, false
	}
	notice := func(reason string) (execEvent, bool) {
		if rs.Notice == "" {
			warn("%s: executor stopped on an API overload, not resumed: %s", taskID, reason)
			rs.Notice = reason
		}
		ev := watchEvent{
			id:       resumeNoticeID(taskDir, errorAt),
			repo:     filepath.Base(repoCanon),
			repoPath: repoCanon,
			text:     fmt.Sprintf("%s: executor stopped on an API overload and was not resumed (%s); look: horde status %s", taskID, rs.Notice, taskDir),
			oneShot:  true,
		}
		return execEvent{event: ev, kind: "resume", taskDir: taskDir, repoMain: repoCanon, execSess: execSess, hasExec: true}, true
	}
	if rs.Notice != "" {
		return notice(rs.Notice)
	}
	if rs.Last != "" {
		if state.inFlight(rs.Last, execSess.ID) {
			return execEvent{}, false
		}
		if o := state.Offers[rs.Last][execSess.ID]; o != nil && o.Retry {
			return notice("the resume message failed or is uncertain")
		}
		// it arrived, yet the error entry is still last (a lagging status or transcript): one tick before the next
		rs.Last = ""
		return execEvent{}, false
	}
	if len(rs.Resumes) >= resumeMax {
		return notice(fmt.Sprintf("%d resumes within %s did not help", resumeMax, resumeWindow))
	}
	id := "rs-" + sum(fmt.Sprintf("%s\n%s", taskDir, now.Format(time.RFC3339Nano)))[:10]
	sendID, err := sendQueued(execSess.deckSession, resumeText)
	result := "queued"
	if err != nil {
		result = "failed: " + foldLines(err.Error())
	}
	if rerr := appendSendRow(taskDir, sendRow{At: now.UTC().Format(time.RFC3339), Kind: "resume", Result: result, SendID: sendID}); rerr != nil {
		warn("%s: sends.jsonl not written: %v", taskID, rerr)
	}
	if err != nil {
		return notice("the resume message could not be queued: " + foldLines(err.Error()))
	}
	state.Sends = append(state.Sends, queuedSend{Session: execSess.ID, Profile: execSess.Profile, SendID: sendID, At: now, Events: []string{id}})
	state.track(id, execSess.ID).Offered = now
	rs.Resumes = append(rs.Resumes, now)
	rs.Last = id
	say("%s: executor stopped on an API overload at %s, resume queued (%d of %d within %s)", taskID, errorAt, len(rs.Resumes), resumeMax, resumeWindow)
	return execEvent{}, false
}

// openWork: a message after the last claim, or no claim and a launch; and no pause after that message. A row counts
// when it may have arrived: not refused, not failed (uncertain counts both ways: a missed resume costs more).
func openWork(taskDir string, sc stopCheck, hasSC bool, scPath string, warn func(string, ...any), taskID string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(taskDir, "sends.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	var lastMsg, lastPause time.Time
	for _, line := range strings.Split(string(data), "\n") {
		var r sendRow
		if json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, r.At)
		if err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(r.Result, "refused") || strings.HasPrefix(r.Result, "failed"):
		case r.Kind == "message":
			if at.After(lastMsg) {
				lastMsg = at
			}
		case r.Kind == "pause":
			if at.After(lastPause) {
				lastPause = at
			}
		}
	}
	if !lastPause.IsZero() && !lastPause.Before(lastMsg) {
		return false, nil // the lead paused it
	}
	if !hasSC {
		return !lastMsg.IsZero() || fileExists(filepath.Join(taskDir, "launch.txt")), nil
	}
	claimAt, ok := stopCheckTime(scPath, sc, warn, taskID)
	if !ok {
		return false, errors.New("stop-check.json time unknown")
	}
	return lastMsg.After(claimAt), nil
}

// lastOverload reads the last main-chain user or assistant entry of a Claude transcript: its timestamp, and whether it
// is the synthetic API error entry of a server overload (529 or another 5xx). A rate limit or quota error is not; a
// user entry after the error (a resume that landed) is not either.
func lastOverload(path string) (at string, overloaded bool, err error) {
	if path == "" {
		return "", false, errors.New("transcript path is unknown")
	}
	found := false
	err = eachLine(path, make([]byte, 1<<20), func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"assistant"`)) && !bytes.Contains(line, []byte(`"user"`)) {
			return true
		}
		var e struct {
			Type              string `json:"type"`
			IsSidechain       bool   `json:"isSidechain"`
			Timestamp         string `json:"timestamp"`
			IsAPIErrorMessage bool   `json:"isApiErrorMessage"`
			APIErrorType      string `json:"apiErrorType"`
			APIErrorStatus    int    `json:"apiErrorStatus"`
		}
		if json.Unmarshal(line, &e) != nil || e.Type != "assistant" && e.Type != "user" || e.IsSidechain {
			return true
		}
		found = true
		at = e.Timestamp
		overloaded = e.Type == "assistant" && e.IsAPIErrorMessage && e.APIErrorType == "overloaded_error" && e.APIErrorStatus >= 500 && e.APIErrorStatus <= 599
		return true
	})
	return at, overloaded && found, err // no assistant entry yet: not a candidate
}
