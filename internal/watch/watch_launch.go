package watch

// Queued launch: horde launch leaves <task dir>/launch-queued.json when agent-deck queues the executor behind its
// group's max_concurrent cap. Once that session is live, in the task's worktree and idle on two consecutive ticks
// without the task line in its transcript, the line is queued to it with an idempotency key and settled through
// send-status on later ticks. agent-deck v1.16.45's changelog (#2879) says it delivers a queued session's message
// itself: the line is then in the transcript and the marker goes without a send.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"horde/internal/deck"
	"horde/internal/executor"
	"horde/internal/repo"
)

const (
	launchMarkerFile = "launch-queued.json"
	launchIdleTicks  = 2 // agent-deck's own pending message may land late
	launchMaxFailed  = 3
	launchBlindTicks = 6 // idle ticks without a transcript path before the lead is told (about 30 minutes)
)

// dropLaunchMarker removes a finished task's launch-queued.json: the lead ended the task, nothing is left to send.
func dropLaunchMarker(taskID, taskDir string, say, warn func(string, ...any)) {
	err := os.Remove(filepath.Join(taskDir, launchMarkerFile))
	switch {
	case err == nil:
		say("%s: task finished, %s removed", taskID, launchMarkerFile)
	case !errors.Is(err, os.ErrNotExist):
		warn("%s: %s not removed: %v", taskID, launchMarkerFile, err)
	}
}

// launchMarker: the first four fields are horde launch's, the rest the watch's progress.
type launchMarker struct {
	Session   string    `json:"session"`
	Title     string    `json:"title"`
	Profile   string    `json:"profile"`
	TS        string    `json:"ts"`
	IdleTicks int       `json:"idle_ticks,omitempty"`
	SendID    string    `json:"send_id,omitempty"` // the send in flight
	SentAt    time.Time `json:"sent_at,omitzero"`
	Failed    int       `json:"failed,omitempty"`  // attempts that did not land
	KeyGen    int       `json:"key_gen,omitempty"` // raised after a send agent-deck ended unlanded: its key would replay it
	Notice    string    `json:"notice,omitempty"`  // "failed", "blind" or "gone": its ex- notice is raised until delivered
}

// launchQueued runs the queued-launch rule for one open task and returns the executor notice to raise, if any.
// errored: something could not be read this tick, so the caller keeps the task's offers.
func launchQueued(taskID, taskDir, repoCanon string, wts []deck.WorktreeEntry, wd *watchDeck, state *watchState, say, warn func(string, ...any)) (execEvent, bool, bool) {
	path := filepath.Join(taskDir, launchMarkerFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return execEvent{}, false, false
	}
	var m launchMarker
	if err == nil {
		if err = json.Unmarshal(data, &m); err == nil && (m.Session == "" || m.Profile == "") {
			err = errors.New("no session or profile")
		}
	}
	if err != nil {
		warn("%s: %s unreadable: %v", taskID, launchMarkerFile, err)
		return execEvent{}, false, true
	}
	removed := false
	save := func() {
		if removed {
			return
		}
		if err := repo.WriteJSON(path, m); err != nil {
			warn("%s: %s not rewritten: %v", taskID, launchMarkerFile, err)
		}
	}
	remove := func(why string) {
		if err := os.Remove(path); err != nil {
			warn("%s: %s not removed: %v", taskID, launchMarkerFile, err)
			return
		}
		removed = true
		say("%s: queued launch settled, %s removed: %s", taskID, launchMarkerFile, why)
	}
	var sess watchSession
	found := false
	for _, s := range wd.sessions { // launch stored the id, or the title when agent-deck printed no id
		if s.Profile == m.Profile && (s.ID == m.Session || s.Title == m.Session) {
			sess, found = s, true
			break
		}
	}
	launchPath := filepath.Join(taskDir, "launch.txt")
	notice := func() (execEvent, bool, bool) {
		if m.Notice == "" {
			return execEvent{}, false, false
		}
		id := "ex-" + repo.Sum(fmt.Sprintf("%s\nlaunch-queued\n%s\n%s\n%s", taskDir, m.TS, m.Session, m.Notice))[:10]
		text := fmt.Sprintf("%s: the queued executor session %s (profile %s) did not get its task line after %d attempts; send it: horde send %s launch.txt",
			taskID, m.Session, m.Profile, m.Failed, taskDir)
		if m.Notice == "blind" {
			text = fmt.Sprintf("%s: the queued executor session %s (profile %s) is idle and agent-deck names no transcript, so horde cannot tell whether it has its task line; look (agent-deck -p %s session output %s), then horde send %s launch.txt if it has none",
				taskID, m.Session, m.Profile, m.Profile, m.Session, taskDir)
		}
		if m.Notice == "gone" {
			if state.delivered(id) {
				remove("the lead was told the session is gone")
				return execEvent{}, false, false
			}
			text = fmt.Sprintf("%s: the queued executor session %s (profile %s) is gone before its task line landed; relaunch (horde launch %s) or close the task",
				taskID, m.Session, m.Profile, taskDir)
		}
		ev := watchEvent{id: id, repo: filepath.Base(repoCanon), repoPath: repoCanon, text: text, oneShot: true}
		return execEvent{event: ev, kind: "launch", taskDir: taskDir, repoMain: repoCanon, execSess: sess, hasExec: found}, true, false
	}
	setNotice := func(kind, why string) {
		if m.Notice != kind {
			m.Notice = kind
			warn("%s: queued launch: %s", taskID, why)
		}
	}
	if !found {
		setNotice("gone", fmt.Sprintf("session %s (profile %s) is no longer listed", m.Session, m.Profile))
		save()
		return notice()
	}
	line, err := os.ReadFile(launchPath)
	if err != nil {
		warn("%s: queued launch: %v", taskID, err)
		return execEvent{}, false, true
	}
	task := strings.TrimSpace(string(line))
	if p := wd.loadProfile(sess.Profile); p.err == nil {
		if _, listed := p.rows[sess.ID]; !listed { // still queued: its profile lists it once it starts
			m.IdleTicks = 0
			save()
			return notice()
		}
	}
	row, err := wd.statusRow(sess)
	if err != nil {
		warn("%s: queued launch: executor status: %v", taskID, err)
		return execEvent{}, false, true
	}
	has, err := transcriptHasLine(row.TranscriptPath, task)
	if err != nil {
		warn("%s: queued launch: transcript: %v", taskID, err)
		return execEvent{}, false, true
	}
	if has {
		remove("the task line is in the session's transcript")
		return execEvent{}, false, false
	}
	defer save()
	if m.SendID != "" || !m.SentAt.IsZero() { // a send in flight: settle it before anything else
		st, err := deck.SendStatus(m.Profile, m.SendID)
		age := time.Since(m.SentAt)
		var exit *exec.ExitError
		dead := ""
		switch {
		case err != nil && (m.SendID == "" || errors.As(err, &exit) && exit.ExitCode() == 2 || age > reofferAfter):
			dead = fmt.Sprintf("status unknown: %v", err) // it may have landed: the same key replays it, never types it twice
		case err != nil:
			warn("%s: queued launch: send %s: status unreadable, asking again next tick: %v", taskID, m.SendID, err)
			return notice()
		case st.State == "landed":
			remove(fmt.Sprintf("send %s landed", m.SendID))
			return execEvent{}, false, false
		case st.State == "failed": // nothing landed: a new key, since the old one would replay this failed send
			dead = "failed: " + st.Reason
			m.KeyGen++
		case age > deliveryWindow: // uncertain or typed: it may have landed, so the same key
			dead = fmt.Sprintf("%s after %s: %s", st.State, deliveryWindow, st.Reason)
		default:
			return notice() // inside agent-deck's delivery window: never sent again
		}
		warn("%s: queued launch: send %s to %s did not land (%s)", taskID, m.SendID, m.Session, dead)
		m.Failed++
		m.SendID, m.SentAt = "", time.Time{}
	}
	if m.Failed >= launchMaxFailed { // no more sends; a line the lead sends still settles the marker
		setNotice("failed", fmt.Sprintf("%d attempts to send the task line to %s did not land", m.Failed, m.Session))
		return notice()
	}
	wt, err := deck.WorktreeByTask(wts, taskID)
	idle := err == nil && repo.SamePath(sess.Path, wt.Path) && (row.Status == "waiting" || row.Status == "idle")
	if idle {
		live, lerr := wd.live(sess.DeckSession)
		idle = lerr == nil && live
	}
	if !idle { // not started yet (no worktree, another path) or busy: wait for two idle ticks in a row
		m.IdleTicks = 0
		return notice()
	}
	if m.Notice == "blind" && row.TranscriptPath != "" {
		m.Notice = ""
	}
	if m.IdleTicks++; row.TranscriptPath == "" { // a line agent-deck may deliver could not be seen: never send blind
		if m.IdleTicks >= launchBlindTicks {
			setNotice("blind", fmt.Sprintf("agent-deck names no transcript for %s, so the task line cannot be checked", m.Session))
		}
		return notice()
	}
	if m.IdleTicks < launchIdleTicks {
		return notice()
	}
	m.IdleTicks = 0
	key := capRunes(fmt.Sprintf("horde-launch-%s-%s-%d", taskID, repo.Sum(task)[:12], m.KeyGen), 128)
	now := time.Now()
	sendID, err := deck.SendQueuedKey(sess.DeckSession, task, key)
	result := "queued"
	if err != nil {
		result = "failed: " + executor.FoldLines(err.Error())
	}
	if rerr := executor.AppendSendRow(taskDir, executor.SendRow{At: now.UTC().Format(time.RFC3339), Kind: "message", File: launchPath, Result: result, SendID: sendID}); rerr != nil {
		warn("%s: sends.jsonl not written: %v", taskID, rerr)
	}
	if err != nil { // the same key next time: if agent-deck queued it after all, the repeat replays that send
		m.Failed++
		warn("%s: queued launch: task line not queued to %s: %s", taskID, m.Session, executor.FoldLines(err.Error()))
		if m.Failed >= launchMaxFailed {
			setNotice("failed", fmt.Sprintf("%d attempts to send the task line to %s did not land", m.Failed, m.Session))
		}
		return notice()
	}
	m.SendID, m.SentAt = sendID, now
	say("%s: queued launch: task line queued to %s (send %s, key %s)", taskID, m.Session, sendID, key)
	return notice()
}

// transcriptHasLine: a main-chain user message of the Claude transcript holds line. A missing or unnamed transcript
// holds nothing yet (a session that got no message may have none).
func transcriptHasLine(path, line string) (bool, error) {
	if path == "" {
		return false, nil
	}
	found := false
	err := repo.EachLine(path, make([]byte, 1<<20), func(b []byte) bool {
		if !bytes.Contains(b, []byte(`"user"`)) {
			return true
		}
		var e struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				Content any `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(b, &e) != nil || e.Type != "user" || e.IsSidechain {
			return true
		}
		found = strings.Contains(userText(e.Message.Content), line)
		return !found
	})
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return found, err
}

// userText is a message's text: a string, or the text of its blocks.
func userText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	var parts []string
	blocks, _ := content.([]any)
	for _, b := range blocks {
		if m, ok := b.(map[string]any); ok {
			if t, ok := m["text"].(string); ok {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n")
}
