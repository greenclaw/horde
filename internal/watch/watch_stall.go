package watch

// Stall: a Claude executor whose last assistant message holds a tool_use without a tool_result for longer than
// stallAfter is most likely held by a permission prompt or a dialog; the brief's lead gets one notice per tool_use id.
// A second signal covers a prompt the transcript cannot show (a REPL answers "(dispatched #N)" at once while its Bash
// waits): agent-deck's substate interactive-menu older than stallAfter, one notice per waiting_since, or per the
// pending tool_use when the transcript has one. When both hold, the menu notice is the only one.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const stallAfter = 5 * time.Minute

// longByDesign are tools that wait long without a prompt (Task: the older name of Agent); Bash and REPL only with a
// timeout above stallAfter.
var longByDesign = map[string]bool{"Poll": true, "Monitor": true, "Agent": true, "Task": true, "Workflow": true}

type pendingTool struct {
	id, name, target, at string
}

func stallNoticeID(taskDir, toolUseID string) string {
	return "ex-" + repo.Sum(fmt.Sprintf("%s\nprompt\n%s", taskDir, toolUseID))[:10]
}

// stallExecutor returns the stall notice of one open session-mode task, if any. keep: this tick cannot tell whether a
// delivered notice is still open (a lookup failed, warned; or the status is not live), so the caller keeps the task's
// offers rather than let prune drop one that the next tick would send again.
func stallExecutor(taskID, taskDir, repoCanon string, execSess watchSession, hasExec bool, wd *watchDeck, warn func(string, ...any)) (ev execEvent, ok, keep bool) {
	if !hasExec || !isClaudeSession(execSess) {
		return
	}
	brief, err := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		warn("%s: stall check: %v", taskID, err)
		return ev, false, true
	}
	if m := report.ModeRe.FindSubmatch(brief); m == nil || string(m[1]) != "session" {
		return
	}
	row, err := wd.statusRow(execSess)
	if err != nil {
		warn("%s: stall check: executor status: %v", taskID, err)
		return ev, false, true
	}
	switch row.Status { // a stopped or failed session waits on nothing, whatever its transcript ends on
	case "running", "waiting", "idle":
	default:
		return ev, false, true
	}
	var menuKey, menuText string
	var menuAt time.Time // when the menu's wait began
	menuBad := false     // an unparseable waiting_since: this tick cannot tell whether a delivered menu notice is still open
	if row.Substate == "interactive-menu" && row.WaitingSince != "" {
		since, err := time.Parse(time.RFC3339Nano, row.WaitingSince)
		switch {
		case err != nil:
			warn("%s: stall check: waiting_since: %v", taskID, err)
			menuBad = true
		case time.Since(since) > stallAfter:
			menuKey, menuAt = "menu:"+row.WaitingSince, since
			menuText = fmt.Sprintf("executor %s waits on a prompt for %d min (agent-deck shows an interactive menu); read it: horde menu %s",
				taskID, int(time.Since(since).Minutes()), repo.ShellWord(taskDir))
		}
	}
	// agent-deck's own transcript_path only: a Claude id guessed by glob may name an older conversation
	p, err := pendingToolUse(row.TranscriptPath)
	if err != nil {
		if menuText != "" {
			return stallEvent(taskDir, menuKey, menuText, repoCanon, execSess, menuAt), true, false
		}
		warn("%s: stall check: transcript not read: %v", taskID, err)
		return ev, false, true
	}
	if menuText != "" {
		// a pending tool_use is the menu's own call: its id keys the notice, so the transcript notice sent before the
		// menu turned 5 min old, or after the menu closes, is the same notice and is not sent twice
		if p != nil {
			menuKey = p.id
		}
		return stallEvent(taskDir, menuKey, menuText, repoCanon, execSess, menuAt), true, false
	}
	if p == nil {
		return ev, false, menuBad
	}
	at, err := time.Parse(time.RFC3339Nano, p.at)
	if err != nil {
		warn("%s: stall check: tool_use %s: %v", taskID, p.id, err)
		return ev, false, true
	}
	if time.Since(at) <= stallAfter {
		return ev, false, menuBad
	}
	text := fmt.Sprintf("executor %s waits on a prompt for %d min: %s %s; open its session and answer, or send it a note when it is free",
		taskID, int(time.Since(at).Minutes()), p.name, capRunes(repo.CollapseSpace(p.target), 120))
	return stallEvent(taskDir, p.id, text, repoCanon, execSess, at), true, false
}

func stallEvent(taskDir, key, text, repoCanon string, execSess watchSession, at time.Time) execEvent {
	e := watchEvent{id: stallNoticeID(taskDir, key), repo: filepath.Base(repoCanon), repoPath: repoCanon, text: text, oneShot: true}
	return execEvent{event: e, kind: "prompt", taskDir: taskDir, repoMain: repoCanon, execSess: execSess, hasExec: true, srcAt: at}
}

// pendingToolUse returns the first tool_use of the last main-chain assistant message that has no tool_result and is
// not long by design; nil when there is none.
// ponytail: reads the whole transcript each tick; read only its tail if large transcripts make the tick slow.
func pendingToolUse(path string) (*pendingTool, error) {
	if path == "" {
		return nil, errors.New("transcript path is unknown")
	}
	var lastMsg string
	var last []pendingTool
	answered := map[string]bool{}
	err := repo.EachLine(path, make([]byte, 1<<20), func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"assistant"`)) && !bytes.Contains(line, []byte(`"user"`)) {
			return true
		}
		var e struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Timestamp   string `json:"timestamp"`
			Message     struct {
				ID      string          `json:"id"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &e) != nil || e.IsSidechain || e.Type != "assistant" && e.Type != "user" {
			return true
		}
		var blocks []struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
		}
		_ = json.Unmarshal(e.Message.Content, &blocks) // a string content holds no tool block
		if e.Type == "user" {
			for _, b := range blocks {
				if b.Type == "tool_result" {
					answered[b.ToolUseID] = true
				}
			}
			return true
		}
		if e.Message.ID != lastMsg || e.Message.ID == "" { // one message may span several entries, one block each
			lastMsg, last = e.Message.ID, nil
		}
		for _, b := range blocks {
			if b.Type != "tool_use" {
				continue
			}
			var in struct {
				Command  string  `json:"command"`
				FilePath string  `json:"file_path"`
				Code     string  `json:"code"`
				Timeout  float64 `json:"timeout"`
			}
			_ = json.Unmarshal(b.Input, &in) // an input without these fields names no target
			if longByDesign[b.Name] || (b.Name == "Bash" || b.Name == "REPL") && in.Timeout > float64(stallAfter/time.Millisecond) {
				continue
			}
			target := in.Command
			if target == "" {
				target = in.FilePath
			}
			if target == "" {
				target = in.Code
			}
			last = append(last, pendingTool{id: b.ID, name: b.Name, target: target, at: e.Timestamp})
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	for _, p := range last {
		if !answered[p.id] {
			return &p, nil
		}
	}
	return nil, nil
}
