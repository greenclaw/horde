package watch

// Resume: an idle Claude executor whose last turn ended on a temporary API error (a synthetic transcript entry with
// isApiErrorMessage and error "server_error" with apiErrorStatus missing or 5xx, or an older overloaded_error 5xx
// entry without error) while it had open work gets one queued line from horde watch; when that does not help, the
// brief's lead gets a one-shot executor notice. A quota or rate limit (429) is never resumed.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const (
	resumeText   = "The API error was temporary. Continue the task from where you stopped."
	resumeMax    = 3 // resumes per task within resumeWindow
	resumeWindow = time.Hour
)

// resumeState is what watch.json keeps per canonical task dir.
type resumeState struct {
	ErrorAt    string      `json:"error_at,omitempty"`   // timestamp of the API error entry of the current candidate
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
	return "ex-" + repo.Sum(fmt.Sprintf("%s\nresume\n%s", taskDir, errorAt))[:10]
}

// resumeExecutor runs the resume rule for one open task and returns the executor notice to raise, if any. errored:
// a lookup failed this tick, so the caller keeps the task's offers (a raised notice is not sent twice).
func resumeExecutor(taskID, taskDir, repoCanon string, sc report.StopCheck, hasSC bool, scPath string, execSess watchSession, hasExec bool, wd *watchDeck, state *watchState, say, warn func(string, ...any)) (ev execEvent, notice, errored bool) {
	if !hasExec || !isClaudeSession(execSess) {
		return
	}
	fail := func(format string, a ...any) (execEvent, bool, bool) {
		warn("%s: resume check: %s", taskID, fmt.Sprintf(format, a...))
		return execEvent{}, false, true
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
	raise := func(reason string) (execEvent, bool, bool) {
		if rs.Notice == "" {
			warn("%s: executor stopped on a temporary API error, not resumed: %s", taskID, reason)
			rs.Notice = reason
		}
		ev := watchEvent{
			id:       resumeNoticeID(taskDir, rs.ErrorAt),
			repo:     filepath.Base(repoCanon),
			repoPath: repoCanon,
			text:     fmt.Sprintf("%s: executor stopped on a temporary API error and was not resumed (%s); look: horde status %s", taskID, rs.Notice, repo.ShellWord(taskDir)),
			oneShot:  true,
		}
		at, err := time.Parse(time.RFC3339Nano, rs.ErrorAt)
		if err != nil {
			at = rs.FirstSeen
		}
		return execEvent{event: ev, kind: "resume", taskDir: taskDir, repoMain: repoCanon, execSess: execSess, hasExec: true, srcAt: at}, true, false
	}
	lastFailed := func() bool {
		o := state.Offers[rs.Last][execSess.ID]
		return rs.Last != "" && !state.inFlight(rs.Last, execSess.ID) && o != nil && o.Retry
	}

	open, err := openWork(taskDir, sc, hasSC, scPath, warn, taskID)
	if err != nil {
		return fail("%v", err)
	}
	if !open {
		rs.clearCandidate()
		return
	}
	// read only now: a task dir without its brief yet is no error (the brief comes with the launch)
	brief, err := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	if errors.Is(err, os.ErrNotExist) {
		rs.clearCandidate()
		return
	}
	if err != nil {
		return fail("%v", err)
	}
	lead, err := briefLeadSession(filepath.Join(taskDir, "brief.md"))
	if err != nil {
		return fail("%v", err)
	}
	// a subagent task's stop check names the lead's own session and tree: the lead is not resumed
	if m := report.ModeRe.FindSubmatch(brief); m != nil && string(m[1]) == "subagent" || lead != "" && (execSess.Title == lead || execSess.ID == lead) {
		rs.clearCandidate()
		rs.Resumes = nil
		return
	}
	row, err := wd.statusRow(execSess)
	if err != nil {
		return fail("executor status: %v", err)
	}
	switch row.Status {
	case "running":
		rs.clearCandidate()
		return
	case "waiting", "idle":
	default: // stopped, error or unknown: a pending candidate cannot be resumed
		if rs.ErrorAt == "" {
			return
		}
		errorAt, tempErr, err := lastTempAPIError(row.TranscriptPath)
		switch {
		case err != nil:
			return raise(fmt.Sprintf("the executor session is %s and its transcript is unreadable: %s", row.Status, executor.FoldLines(err.Error())))
		case !tempErr: // it recovered (a resume landed or someone typed) before it stopped
			rs.clearCandidate()
			return
		case errorAt != rs.ErrorAt:
			rs.clearCandidate()
			rs.ErrorAt, rs.FirstSeen = errorAt, now
		}
		if rs.Notice == "" && lastFailed() {
			return raise("the resume message failed or is uncertain")
		}
		return raise(fmt.Sprintf("the executor session is %s", row.Status))
	}
	// agent-deck's own transcript_path only: a Claude id guessed by glob may name an older conversation
	errorAt, tempErr, err := lastTempAPIError(row.TranscriptPath)
	if err != nil {
		if !rs.Unreadable {
			warn("%s: executor transcript unreadable, not resumed: %s", taskID, executor.FoldLines(err.Error()))
			rs.Unreadable = true
		}
		return execEvent{}, false, true
	}
	rs.Unreadable = false
	if !tempErr {
		rs.clearCandidate()
		return
	}
	if rs.ErrorAt != errorAt { // first seen: resumed on the next tick
		rs.clearCandidate()
		rs.ErrorAt, rs.FirstSeen = errorAt, now
		return
	}
	if rs.Notice != "" {
		return raise(rs.Notice)
	}
	if rs.Last != "" {
		if state.inFlight(rs.Last, execSess.ID) {
			return
		}
		if lastFailed() {
			return raise("the resume message failed or is uncertain")
		}
		// it arrived, yet the error entry is still last (a lagging status or transcript): one tick before the next
		rs.Last = ""
		return
	}
	if len(rs.Resumes) >= resumeMax {
		return raise(fmt.Sprintf("%d resumes within %s did not help", resumeMax, resumeWindow))
	}
	id := "rs-" + repo.Sum(fmt.Sprintf("%s\n%s", taskDir, now.Format(time.RFC3339Nano)))[:10]
	sendID, err := mail.Send(execSess.DeckSession, resumeText, "")
	result := "queued"
	if err != nil {
		if sendID != "" {
			if st, serr := mail.Status(execSess.Profile, sendID); serr == nil && st.State == "landed" {
				result = "landed"
				err = nil
			} else if serr != nil || st.State == "uncertain" {
				result = "uncertain: " + executor.FoldLines(err.Error())
				if rerr := executor.AppendSendRow(taskDir, executor.SendRow{At: now.UTC().Format(time.RFC3339), Kind: "resume", Result: result, SendID: sendID}); rerr != nil {
					warn("%s: sends.jsonl not written: %v", taskID, rerr)
				}
				state.Sends = append(state.Sends, queuedSend{Session: execSess.ID, Profile: execSess.Profile, SendID: sendID, At: now, Events: []string{id}})
				state.track(id, execSess.ID).Offered = now
				rs.Resumes = append(rs.Resumes, now)
				rs.Last = id
				warn("%s: resume letter %s waits in the mailbox (uncertain ring: %s)", taskID, sendID, executor.FoldLines(err.Error()))
				return
			}
		}
		if err != nil {
			result = "failed: " + executor.FoldLines(err.Error())
		}
	}
	if rerr := executor.AppendSendRow(taskDir, executor.SendRow{At: now.UTC().Format(time.RFC3339), Kind: "resume", Result: result, SendID: sendID}); rerr != nil {
		warn("%s: sends.jsonl not written: %v", taskID, rerr)
	}
	if err != nil {
		if sendID != "" {
			return raise(fmt.Sprintf("the resume letter %s waits in the mailbox (last ring failed: %s)", sendID, executor.FoldLines(err.Error())))
		}
		return raise("the resume message could not be queued: " + executor.FoldLines(err.Error()))
	}
	state.Sends = append(state.Sends, queuedSend{Session: execSess.ID, Profile: execSess.Profile, SendID: sendID, At: now, Events: []string{id}})
	state.track(id, execSess.ID).Offered = now
	rs.Resumes = append(rs.Resumes, now)
	rs.Last = id
	say("%s: executor stopped on a temporary API error at %s, resume queued (%d of %d within %s)", taskID, errorAt, len(rs.Resumes), resumeMax, resumeWindow)
	return
}

// openWork: a message after the last claim, or no claim and a launch; and no pause after that message. A row counts
// when it may have arrived: not refused, not failed (uncertain counts both ways: a missed resume costs more).
func openWork(taskDir string, sc report.StopCheck, hasSC bool, scPath string, warn func(string, ...any), taskID string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(taskDir, "sends.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	var lastMsg, lastPause, lastUntaken time.Time
	for _, line := range strings.Split(string(data), "\n") {
		var r executor.SendRow
		if json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, r.At)
		if err != nil {
			continue
		}
		untaken := r.Kind == "message" && mail.IsMailID(r.SendID) && mail.IsUntaken(r.SendID)
		r.Result, at = mail.ResolveRow(r.SendID, r.Result, at)
		switch {
		case untaken:
			if at.After(lastUntaken) {
				lastUntaken = at
			}
			if at.After(lastMsg) {
				lastMsg = at
			}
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
	if !lastUntaken.IsZero() {
		return true, nil // an untaken mailbox message cannot be answered by a claim
	}
	if !hasSC {
		return !lastMsg.IsZero() || repo.FileExists(filepath.Join(taskDir, "launch.txt")), nil
	}
	claimAt, ok := stopCheckTime(scPath, sc, warn, taskID)
	if !ok {
		return false, errors.New("stop-check.json time unknown")
	}
	return lastMsg.After(claimAt), nil
}

// lastTempAPIError reads the last main-chain user or assistant entry of a Claude transcript: its timestamp, and
// whether it is a synthetic temporary API error entry (isApiErrorMessage with error "server_error" and apiErrorStatus
// missing or 5xx, or an older overloaded_error 5xx entry without error). A rate limit or quota error is not; a user
// entry after the error (a resume that landed) is not either.
func lastTempAPIError(path string) (at string, tempErr bool, err error) {
	if path == "" {
		return "", false, errors.New("transcript path is unknown")
	}
	found := false
	err = repo.EachLine(path, make([]byte, 1<<20), func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"assistant"`)) && !bytes.Contains(line, []byte(`"user"`)) {
			return true
		}
		var e struct {
			Type              string          `json:"type"`
			IsSidechain       bool            `json:"isSidechain"`
			Timestamp         string          `json:"timestamp"`
			Error             json.RawMessage `json:"error"`
			IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
			APIErrorType      string          `json:"apiErrorType"`
			APIErrorStatus    json.RawMessage `json:"apiErrorStatus"`
		}
		if json.Unmarshal(line, &e) != nil || e.Type != "assistant" && e.Type != "user" || e.IsSidechain {
			return true
		}
		found = true
		at = e.Timestamp
		errKind, errMissing := parseErrorKind(e.Error)
		status, statusMissing, statusOK := parseAPIStatus(e.APIErrorStatus)
		is5xx := statusOK && !statusMissing && status >= 500 && status <= 599
		tempErr = e.Type == "assistant" && e.IsAPIErrorMessage && (errKind == "server_error" && (statusMissing || is5xx) || errMissing && e.APIErrorType == "overloaded_error" && is5xx)
		return true
	})
	return at, tempErr && found, err // no assistant entry yet: not a candidate
}

func parseErrorKind(raw json.RawMessage) (kind string, missing bool) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return "", true
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		return s, false
	}
	return "", false
}

func parseAPIStatus(raw json.RawMessage) (status int, missing, ok bool) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return 0, true, true
	}
	if json.Unmarshal(b, &status) == nil {
		return status, false, true
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		n, err := strconv.Atoi(s)
		return n, false, err == nil
	}
	return 0, false, false
}
