package main

// Escalation: round 2 or later of a fix-round file that holds an [execution] finding, sent to a sonnet Claude Code
// executor, first switches that session to opus in place (agent-deck's own /model runner, whose verdict is the proof).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const keepModelFlag = "--keep-model"

var (
	fixRoundFile   = regexp.MustCompile(`^fix-round-([0-9]+)\.md$`)
	executionLine  = regexp.MustCompile(`^\s*(?:(?:[-*]|[0-9]+\.)\s+)?\[execution\]`)
	switchWaitIdle = "2m"
	switchTimeout  = 5 * time.Minute
)

// escalates reports whether sending text, read from file, to row's session must first switch it to opus. It does not
// look at the pause, the --keep-model flag or an earlier switch.
func escalates(file, text string, r statusProfileRow) bool {
	m := fixRoundFile.FindStringSubmatch(filepath.Base(file))
	if m == nil || r.Tool != "claude" || r.Model != "sonnet" && !strings.HasPrefix(r.Model, "claude-sonnet-") {
		return false
	}
	if n, _ := strconv.Atoi(m[1]); n < 2 {
		return false
	}
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		if executionLine.MatchString(sc.Text()) {
			return true
		}
	}
	return false
}

// alreadySwitched is true when sends.jsonl holds a successful model row: the executor is on opus by our hand.
func alreadySwitched(dir string) bool {
	data, _ := os.ReadFile(filepath.Join(dir, "sends.jsonl"))
	for _, line := range strings.Split(string(data), "\n") {
		var r sendRow
		if json.Unmarshal([]byte(line), &r) == nil && r.Kind == "model" && strings.HasPrefix(r.Result, "switched") {
			return true
		}
	}
	return false
}

// switchToOpus runs the switch and records its attempt in sends.jsonl. It returns "" when the switch is proven, else
// the reason. A failed persist step is only a warning.
func switchToOpus(dir string, sess deckSession, row sendRow, stderr interface{ Write([]byte) (int, error) }) string {
	reason := runModelCommand(sess)
	row.Kind, row.Model, row.SendID = "model", "opus", ""
	if reason == "" {
		row.Result = "switched"
		if out, errOut, err := deckRun(sess, "session", "set", sess.ID, "model", "opus"); err != nil {
			why := foldLines(err.Error() + ": " + out + errOut)
			row.Result += "; set failed: " + why
			fmt.Fprintln(stderr, "horde: warning: session set model opus failed:", why)
		}
	} else {
		row.Result = "refused: " + reason
	}
	row.At = time.Now().UTC().Format(time.RFC3339)
	if err := appendSendRow(dir, row); err != nil {
		fmt.Fprintln(stderr, "horde: sends.jsonl not written:", err)
	}
	return reason
}

// runModelCommand returns "" when agent-deck's verdict says the switch succeeded, else why not.
func runModelCommand(sess deckSession) string {
	out, errOut, err := deckRun(sess, "session", "command", sess.ID, "/model opus", "--json", "--wait-idle", switchWaitIdle)
	var v struct {
		OK    *bool  `json:"ok"`
		Error string `json:"error"`
	}
	jsonErr := json.Unmarshal([]byte(out), &v)
	switch {
	case jsonErr == nil && v.OK != nil && *v.OK && err == nil:
		return ""
	case v.Error != "":
		return foldLines(v.Error)
	case err != nil:
		return foldLines(err.Error() + ": " + out + errOut)
	case jsonErr != nil:
		return "no readable verdict: " + foldLines(out+errOut)
	}
	return "verdict is not ok: " + foldLines(out+errOut)
}

// deckRun runs agent-deck in sess's profile and returns stdout and stderr apart.
func deckRun(sess deckSession, args ...string) (stdout, stderr string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), switchTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agent-deck", deckArgs(sess.Profile, args...)...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &out, &errOut, 5*time.Second
	err = cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return out.String(), errOut.String(), err
}

// headMoved reports whether the branch head now differs from the one status.json saw, or cannot be read.
func headMoved(dir string) bool {
	var seen taskStatusRecord
	data, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil || json.Unmarshal(data, &seen) != nil {
		return true
	}
	ex, err := findSendExecutor(dir)
	return err != nil || ex.head == "" || ex.head != seen.Head
}
