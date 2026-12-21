package executor

// Escalation: round 2 or later of a fix-round file that holds an [execution] or [review] finding, sent to a sonnet Claude Code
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

	"github.com/greenclaw/horde/internal/deck"
)

const keepModelFlag = "--keep-model"

var (
	FixRoundFile   = regexp.MustCompile(`^fix-round-([0-9]+)\.md$`)
	executionLine  = regexp.MustCompile(`^\s*(?:(?:[-*]|[0-9]+\.)\s+)?\[(?:execution|review)\]`) // [review]: a round horde gate wrote
	switchWaitIdle = "2m"
	switchTimeout  = 5 * time.Minute
)

// escalates reports whether sending text, read from file, to row's session must first switch it to opus. It does not
// look at the pause, the --keep-model flag or an earlier switch.
func escalates(file, text string, r StatusProfileRow) bool {
	m := FixRoundFile.FindStringSubmatch(filepath.Base(file))
	if m == nil || r.Tool != "claude" || modelFamily(r.Model) != "sonnet" {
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

// alreadySwitched is true when the last successful model row in sends.jsonl (refused rows do not count) names opus:
// the executor is on opus by our hand.
func alreadySwitched(dir string) bool { return lastSwitchedModel(dir) == "opus" }

// lastSwitchedModel is the model of the last successful model row in sends.jsonl, "" when there is none. It is the
// current model even when agent-deck's own record lags (a "switched; set failed" row).
func lastSwitchedModel(dir string) string {
	r, _ := lastSwitched(dir)
	return r.Model
}

// lastSwitched is the last successful model row of sends.jsonl; a missing file is no row, any other read error is
// returned.
func lastSwitched(dir string) (SendRow, error) {
	data, err := os.ReadFile(filepath.Join(dir, "sends.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return SendRow{}, err
	}
	var last SendRow
	for _, line := range strings.Split(string(data), "\n") {
		var r SendRow
		if json.Unmarshal([]byte(line), &r) == nil && r.Kind == "model" && strings.HasPrefix(r.Result, "switched") {
			last = r
		}
	}
	return last, nil
}

// switchToOpus is the escalation's switch: switchRow with the send's own row, so the row keeps its file and head.
func switchToOpus(dir string, sess deck.DeckSession, row SendRow, stderr interface{ Write([]byte) (int, error) }) string {
	return switchRow(dir, sess, row, "opus", stderr)
}

// switchModel switches sess to model and records the attempt, with the reason, in sends.jsonl. It returns "" when the
// switch is proven, else why not.
func switchModel(dir string, sess deck.DeckSession, model, reason string, stderr interface{ Write([]byte) (int, error) }) string {
	return switchRow(dir, sess, SendRow{Reason: reason}, model, stderr)
}

// switchRow runs the switch and records its attempt. A failed persist step is only a warning.
func switchRow(dir string, sess deck.DeckSession, row SendRow, model string, stderr interface{ Write([]byte) (int, error) }) string {
	why := runSlashCommand(context.Background(), sess, switchTimeout, "/model "+model, "--json", "--wait-idle", switchWaitIdle)
	row.Kind, row.Model, row.SendID = "model", model, ""
	if why == "" {
		row.Result = "switched"
		if out, errOut, err := deckRun(context.Background(), sess, switchTimeout, "session", "set", sess.ID, "model", model); err != nil {
			f := FoldLines(err.Error() + ": " + out + errOut)
			row.Result += "; set failed: " + f
			fmt.Fprintln(stderr, "horde: warning: session set model "+model+" failed:", f)
		}
	} else {
		row.Result = "refused: " + why
	}
	row.At = time.Now().UTC().Format(time.RFC3339)
	if err := AppendSendRow(dir, row); err != nil {
		fmt.Fprintln(stderr, "horde: sends.jsonl not written:", err)
	}
	return why
}

// runSlashCommand runs a slash command in sess through agent-deck and returns "" when its verdict says the command
// succeeded, else why not.
func runSlashCommand(ctx context.Context, sess deck.DeckSession, limit time.Duration, command string, opts ...string) string {
	out, errOut, err := deckRun(ctx, sess, limit, append([]string{"session", "command", sess.ID, command}, opts...)...)
	var v struct {
		OK    *bool  `json:"ok"`
		Error string `json:"error"`
	}
	jsonErr := json.Unmarshal([]byte(out), &v)
	switch {
	case jsonErr == nil && v.OK != nil && *v.OK && err == nil:
		return ""
	case v.Error != "":
		return FoldLines(v.Error)
	case err != nil:
		return FoldLines(err.Error() + ": " + out + errOut)
	case jsonErr != nil:
		return "no readable verdict: " + FoldLines(out+errOut)
	}
	return "verdict is not ok: " + FoldLines(out+errOut)
}

// deckRun runs agent-deck in sess's profile, for at most limit or until ctx ends, and returns stdout and stderr apart.
func deckRun(ctx context.Context, sess deck.DeckSession, limit time.Duration, args ...string) (stdout, stderr string, err error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agent-deck", deck.DeckArgs(sess.Profile, args...)...)
	cmd.Env = deck.Env()
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &out, &errOut, 5*time.Second
	err = cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("no answer within %s: %w", limit, err)
	}
	return out.String(), errOut.String(), err
}
