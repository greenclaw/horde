package watch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/mail"
)

// answeredBy is the pseudo recipient a stale claim notice is recorded as delivered to.
const answeredBy = "answered"

// claimAnswered names the send that answered a claim checked at claimAt: the first sends.jsonl row of kind message (horde
// send, the gate's risk list, --risk-delivered) or fix-round (the gate writing a round) later than the claim, neither
// refused nor failed. Rows have whole seconds: one in the claim's own second may precede it and does not count. "" when none; an error when the file
// cannot be read or a line is not JSON, so the notice is offered as before.
func claimAnswered(taskDir string, claimAt time.Time) (string, error) {
	data, err := os.ReadFile(filepath.Join(taskDir, "sends.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for i, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var r executor.SendRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return "", fmt.Errorf("line %d: %w", i+1, err)
		}
		// launch.txt is the task line (horde watch's queued launch or a resend of it), never an answer to a claim
		if r.Kind != "message" && r.Kind != "fix-round" || filepath.Base(r.File) == "launch.txt" {
			continue
		}
		at, err := time.Parse(time.RFC3339, r.At)
		if err != nil {
			continue
		}
		r.Result, at = mail.ResolveRow(r.SendID, r.Result, at)
		if strings.HasPrefix(r.Result, "refused") || strings.HasPrefix(r.Result, "failed") || !at.After(claimAt) {
			continue
		}
		return fmt.Sprintf("%s %s (%s, %s)", r.Kind, filepath.Base(r.File), r.Result, r.At), nil
	}
	return "", nil
}

// staleClaim records a claim notice the lead or the gate already answered as delivered, without sending it.
func staleClaim(ee execEvent, state *watchState, say, warn func(string, ...any)) bool {
	taskID := filepath.Base(ee.taskDir)
	claimAt, ok := ee.claimAt, ee.claimAtOK
	if ee.hasExec && isClaudeSession(ee.execSess) { // collectExecutorEvents already read the time and warned
		if !ok {
			return false
		}
	} else if claimAt, ok = stopCheckTime(filepath.Join(ee.taskDir, "stop-check.json"), ee.sc, warn, taskID); !ok {
		return false
	}
	by, err := claimAnswered(ee.taskDir, claimAt)
	if err != nil {
		warn("%s: sends.jsonl unreadable, offering the claim notice: %v", taskID, err)
		return false
	}
	if by == "" {
		return false
	}
	o := state.track(ee.event.id, answeredBy)
	o.Count, o.Retry = 1, false
	if state.ExecTasks == nil {
		state.ExecTasks = map[string]string{}
	}
	state.ExecTasks[ee.event.id] = ee.taskDir
	say("%s: claim already answered by %s, notice %s not sent", taskID, by, ee.event.id)
	return true
}
