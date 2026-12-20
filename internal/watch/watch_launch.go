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
	"regexp"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/repo"
)

const (
	launchMarkerFile = "launch-queued.json"
	launchIdleTicks  = 2 // agent-deck's own pending message may land late
	launchMaxFailed  = 3
	launchStuckTicks = 6 // ticks a started session cannot be sent to before the lead is told (about 30 minutes)
)

var claudeIDRe = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// launchTranscript names the session's Claude transcript: agent-deck's transcript_path, else the one file
// <claude config dir>/projects/*/<claude session id>.jsonl. agent-deck names no path for a session that never got a
// message (observed 2026-12-14, v1.16.45), and Claude writes that file only with the first message: no file, no line.
// known is false when neither the path nor a Claude session id is there.
func launchTranscript(path, claudeID string) (string, bool, error) {
	if path != "" {
		return path, true, nil
	}
	if !claudeIDRe.MatchString(claudeID) {
		return "", false, nil
	}
	dir, err := repo.ClaudeConfigDir()
	if err != nil {
		return "", false, err
	}
	matches, err := filepath.Glob(filepath.Join(dir, "projects", "*", claudeID+".jsonl"))
	if err != nil || len(matches) > 1 {
		return "", false, fmt.Errorf("transcript of Claude session %s: %d files (%v)", claudeID, len(matches), err)
	}
	if len(matches) == 0 {
		return "", true, nil
	}
	return matches[0], true, nil
}

var keyUnsafeRe = regexp.MustCompile(`[^A-Za-z0-9._:-]`)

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
	Notice    string    `json:"notice,omitempty"`  // "failed", "stuck" or "gone": its ex- notice is raised until delivered
	Stuck     int       `json:"stuck,omitempty"`   // ticks the started session could not be sent to
	Why       string    `json:"why,omitempty"`     // why, for the "stuck" notice
	NoTree    bool      `json:"no_tree,omitempty"` // the reason is the task worktree, which horde send needs too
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
	// the line landed: horde launch kept transition records off until now; a failed switch-on still removes the marker
	landed := func(why string) {
		if err := deck.TransitionNotifyOn(sess.Profile, sess.ID, taskID); err != nil {
			warn("%s: %v", taskID, err)
		}
		remove(why)
	}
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
		if m.Notice == "stuck" {
			send := fmt.Sprintf("horde send %s launch.txt", taskDir)
			if m.NoTree { // horde send finds the tree as this check does (deck.WorktreeByTask) and would refuse
				send = fmt.Sprintf("fix the task's branch or worktree (feature/task/%s or task/%s) and horde send %s launch.txt, or send it raw: agent-deck -p %s session send %s --queue --json --message-file %s, then prove it landed: agent-deck -p %s session send-status <its send_id> --json must say state landed (queued proves nothing)",
					taskID, taskID, taskDir, m.Profile, m.Session, launchPath, m.Profile)
			}
			text = fmt.Sprintf("%s: the queued executor session %s (profile %s) has started and cannot be sent its task line: %s; look (agent-deck -p %s session output %s), then, if it has none: %s",
				taskID, m.Session, m.Profile, m.Why, m.Profile, m.Session, send)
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
		at, _ := time.Parse(time.RFC3339Nano, m.TS) // unparseable: zero, never forwarded
		return execEvent{event: ev, kind: "launch", taskDir: taskDir, repoMain: repoCanon, execSess: sess, hasExec: found, srcAt: at}, true, false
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
	if m.Notice == "gone" { // listed again: one listing missed it
		m.Notice = ""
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
	tr, known, err := launchTranscript(row.TranscriptPath, sess.Claude)
	var has bool
	if err == nil {
		has, err = transcriptHasLine(tr, task)
	}
	if err != nil {
		warn("%s: queued launch: transcript: %v", taskID, err)
		return execEvent{}, false, true
	}
	if has {
		landed("the task line is in the session's transcript")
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
			landed(fmt.Sprintf("send %s landed", m.SendID))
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
	// stopped or another state: maybe not started yet, so a quiet wait; running: busy with a line, a quiet wait too
	stuck, noTree, quiet := "", false, row.Status != "waiting" && row.Status != "idle" && row.Status != "error"
	if wt, werr := deck.WorktreeByTask(wts, taskID); !quiet {
		switch live, lerr := wd.live(sess.DeckSession); {
		case row.Status == "error":
			stuck = "its agent-deck status is error"
		case werr != nil:
			stuck, noTree = werr.Error(), true
		case !repo.SamePath(sess.Path, wt.Path):
			stuck, noTree = fmt.Sprintf("its path %s is not the task worktree %s", sess.Path, wt.Path), true
		case !known:
			stuck = "agent-deck names neither its transcript nor its Claude session id, so a line it got cannot be seen"
		case lerr != nil:
			stuck = "its liveness is unknown: " + executor.FoldLines(lerr.Error())
		case !live:
			stuck = "its tmux session is not live"
		}
	}
	if quiet || stuck != "" {
		m.IdleTicks = 0
		if stuck == "" {
			m.Stuck = 0
		} else if m.Stuck++; m.Stuck >= launchStuckTicks {
			m.Why, m.NoTree = stuck, noTree
			setNotice("stuck", stuck)
		}
		return notice()
	}
	if m.Stuck = 0; m.Notice == "stuck" {
		m.Notice = ""
	}
	if m.IdleTicks++; m.IdleTicks < launchIdleTicks {
		return notice()
	}
	m.IdleTicks = 0
	// agent-deck refuses a key reused for another target: the session is in it, so a relaunch within 7 days gets its own
	key := capRunes(keyUnsafeRe.ReplaceAllString(fmt.Sprintf("horde-launch-%s-%s-%s-%d", taskID, sess.ID, repo.Sum(task)[:12], m.KeyGen), "_"), 128)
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
