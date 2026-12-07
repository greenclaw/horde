package main

// Send: `horde send` messages a task's executor only when the lead has just looked at it: a status.json from
// `horde status` younger than sendStatusTTL with no commit since. A pause request needs no look. Every attempt, a
// refused one too, adds a row to <task dir>/sends.jsonl.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	sendUsage     = "usage: horde send [--keep-model] <task dir> <file> | --pause <task dir>"
	sendStatusTTL = 2 * time.Minute
	pauseText     = "Pause: finish the command you are running, then stop and report your state (last commit, what is done, what is left). Do not start new work until the lead answers."
)

// How long a queued send is asked about. agent-deck watches a typed message for two minutes before it settles it.
var (
	sendPollEvery = time.Second
	sendPollLimit = 5 * time.Minute
)

// sendRow is one line of sends.jsonl. head is the branch head at the attempt, status_at the time of the status.json
// it was made on; either is empty when unknown.
type sendRow struct {
	At       string `json:"at"`
	Kind     string `json:"kind"` // message, pause or model
	File     string `json:"file"`
	Head     string `json:"head"`
	StatusAt string `json:"status_at"`
	Result   string `json:"result"`
	SendID   string `json:"send_id"`
	Model    string `json:"model,omitempty"`  // kind model: the model switched to
	Reason   string `json:"reason,omitempty"` // kind model: the lead's reason
}

func runSend(args []string, stdout, stderr io.Writer) int {
	keep := slices.Contains(args, keepModelFlag)
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == keepModelFlag })
	pause := len(args) == 2 && args[0] == "--pause"
	if len(args) != 2 || !pause && strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[1], "-") {
		fmt.Fprintln(stderr, sendUsage)
		return 64
	}
	if keep && (pause || !fixRoundFile.MatchString(filepath.Base(args[1]))) {
		fmt.Fprintln(stderr, "horde: "+keepModelFlag+" goes with a fix-round-<N>.md file")
		return 64
	}
	task, file := args[0], args[1]
	row := sendRow{Kind: "message"}
	if pause {
		task, file = args[1], ""
		row.Kind = "pause"
	}
	dir, err := resolveTask(task)
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if !pause {
		row.File = file
		if abs, err := filepath.Abs(file); err == nil {
			row.File = abs
		}
	}

	code := 1
	msg, fix := pauseText, ""
	var sess deckSession
	var meta statusProfileRow
	if !pause {
		msg, err = sendFileText(row.File)
	}
	if err == nil && !pause {
		err = decisionNote(dir, row.File)
	}
	if err == nil {
		sess, meta, err = prepareSend(dir, &row)
		if !pause {
			fix = "; run horde status " + dir + " first"
		}
	}
	if err != nil {
		row.Result = "refused: " + foldLines(err.Error())
		fmt.Fprintf(stderr, "horde: send %s%s\n", row.Result, fix)
	} else if !pause && !keep && escalates(row.File, msg, meta) && !alreadySwitched(dir) {
		if why := switchToOpus(dir, sess, row, stderr); why != "" {
			fmt.Fprintf(stderr, "horde: send refused: model switch to opus not proven (%s); send again, or pass %s to send on the current model\n", why, keepModelFlag)
			return 1
		}
		fmt.Fprintf(stdout, "send: session %s switched to opus\n", sess.ID)
		// The switch can take minutes: a commit that landed meanwhile is a head the lead never saw.
		if moved := headMoved(dir); moved {
			row.Result = "refused: a commit landed during the model switch"
			fmt.Fprintf(stderr, "horde: send refused: a commit landed during the model switch; run horde status %s and send again\n", dir)
			row.At = time.Now().UTC().Format(time.RFC3339)
			if err := appendSendRow(dir, row); err != nil {
				fmt.Fprintln(stderr, "horde: sends.jsonl not written:", err)
			}
			return 1
		}
	}
	if err == nil {
		var proven bool
		if meta.Tool == "antigravity" {
			row.Result, proven = sendDirect(sess, msg)
		} else {
			row.Result, row.SendID, proven = sendAndProve(sess, msg)
		}
		to := "session " + sess.ID
		if row.SendID != "" {
			to += ", send_id " + row.SendID
		}
		if proven {
			code = 0
			fmt.Fprintf(stdout, "send: %s (%s)\n", row.Result, to)
		} else {
			fmt.Fprintf(stderr, "send: %s (%s); delivery not proven, look before sending again\n", row.Result, to)
		}
	}
	row.At = time.Now().UTC().Format(time.RFC3339)
	if err := appendSendRow(dir, row); err != nil {
		fmt.Fprintln(stderr, "horde: sends.jsonl not written:", err)
	}
	return code
}

func sendFileText(file string) (string, error) {
	text, err := os.ReadFile(file)
	if err == nil && len(bytes.TrimSpace(text)) == 0 {
		err = fmt.Errorf("%s is empty", file)
	}
	return string(text), err
}

// prepareSend returns the executor's session and its tool, or why nothing may be sent. A message (not a pause) needs
// a fresh status.json, an unmoved branch head and a live session.
func prepareSend(dir string, row *sendRow) (sess deckSession, meta statusProfileRow, err error) {
	pause := row.Kind == "pause"
	// Read first, so a refusal row still names what the lead had seen.
	var seen taskStatusRecord
	data, readErr := os.ReadFile(filepath.Join(dir, "status.json"))
	if readErr == nil {
		readErr = json.Unmarshal(data, &seen)
	}
	row.StatusAt = seen.At
	ex, exErr := findSendExecutor(dir)
	row.Head = ex.head

	if !pause {
		switch at, atErr := time.Parse(time.RFC3339, seen.At); {
		case errors.Is(readErr, os.ErrNotExist):
			return sess, meta, errors.New("status.json is missing")
		case readErr != nil || atErr != nil:
			return sess, meta, fmt.Errorf("status.json is unreadable: %w", errors.Join(readErr, atErr))
		case time.Since(at) > sendStatusTTL:
			return sess, meta, fmt.Errorf("status.json is %s old (limit %s)", time.Since(at).Round(time.Second), sendStatusTTL)
		case exErr == nil && ex.head == "":
			return sess, meta, errors.New("the branch head is unknown")
		case exErr == nil && ex.head != seen.Head:
			return sess, meta, fmt.Errorf("the branch head is %s and status.json saw %s: a commit landed since you looked", ex.head, seen.Head)
		}
	}

	notFound := func(err error) (deckSession, statusProfileRow, error) {
		return deckSession{}, meta, fmt.Errorf("the executor's session cannot be found: %w", err)
	}
	if exErr != nil {
		return notFound(exErr)
	}
	sess, err = executorSession(ex.tree, ex.claude, filepath.Base(dir), ex.byBranch, "the executor's tree "+ex.tree)
	if err != nil {
		return notFound(err)
	}
	if sess.ID == "" {
		return notFound(fmt.Errorf("no agent-deck session uses %s", ex.tree))
	}
	r, err := readStatusProfileRow(sess)
	if err != nil {
		return notFound(err)
	}
	if !pause {
		d := &deck{profiles: map[string]deckProfile{sess.Profile: {rows: map[string]deckRow{sess.ID: r.deckRow}}}}
		live, err := d.live(sess)
		switch {
		case err != nil:
			return sess, meta, fmt.Errorf("the executor's session %s cannot be shown to be live: %w", sess.ID, err)
		case !live:
			return sess, meta, fmt.Errorf("the executor's session %s is not live (status %s, source %s)", sess.ID, r.Status, r.StatusSource)
		}
	}
	return sess, r, nil
}

type sendExecutor struct {
	tree, head, claude string
	byBranch           bool // no stop check yet: the task branch's worktree names the tree
}

// findSendExecutor finds the executor's tree and branch head the way `horde status` does, so the two heads compare.
// An error means the tree is unknown; an unreadable head is only left empty, since a pause needs no head.
func findSendExecutor(dir string) (sendExecutor, error) {
	var ex sendExecutor
	var sc stopCheck
	data, err := os.ReadFile(filepath.Join(dir, "stop-check.json"))
	ex.byBranch = errors.Is(err, os.ErrNotExist)
	switch {
	case err == nil:
		if json.Unmarshal(data, &sc) != nil || !filepath.IsAbs(sc.Tree) {
			return ex, errors.New("stop-check.json names no executor tree")
		}
		ex.tree, ex.claude = sc.Tree, sc.Session
	case !ex.byBranch:
		return ex, err
	}
	common, err := commonDirBy(func(args ...string) (string, error) { return doneRun(".", "git", args...) }, dir)
	if err != nil {
		return ex, err
	}
	main := filepath.Dir(common)
	wts, err := listWorktrees(main)
	if err != nil {
		return ex, err
	}
	branch := ""
	if ex.byBranch {
		wt, err := worktreeByTask(wts, filepath.Base(dir))
		if err != nil {
			return ex, err
		}
		ex.tree, branch = wt.path, wt.branch
	} else {
		for _, wt := range wts {
			if samePath(wt.path, ex.tree) {
				branch = wt.branch
			}
		}
	}
	at, ref := ex.tree, "HEAD"
	if branch != "" {
		at, ref = main, "refs/heads/"+branch
	}
	if head, err := doneRun(at, "git", "rev-parse", ref); err == nil { // a failed rev-parse echoes its argument
		ex.head = head
	}
	return ex, nil
}

// sendAndProve queues msg and asks agent-deck about it until the answer is final. Only a message seen in the target's
// transcript ("landed") is proven, as in `horde watch`.
func sendAndProve(s deckSession, msg string) (result, sendID string, proven bool) {
	sendID, err := sendQueued(s, msg)
	if err != nil {
		return "failed: " + foldLines(err.Error()), "", false
	}
	q := queuedSend{Profile: s.Profile, SendID: sendID}
	for deadline := time.Now().Add(sendPollLimit); ; time.Sleep(sendPollEvery) {
		st, err := sendStatus(q)
		var exit *exec.ExitError
		switch {
		case err == nil && st.State == "landed":
			return st.State, sendID, true
		case err == nil && (st.State == "failed" || st.State == "uncertain" || st.Settled):
			return strings.TrimSuffix(st.State+": "+foldLines(st.Reason), ": "), sendID, false
		case sendID == "" || errors.As(err, &exit) && exit.ExitCode() == 2: // no answer will come
			return "uncertain: " + foldLines(err.Error()), sendID, false
		case time.Now().Before(deadline):
		case err != nil:
			return "uncertain: " + foldLines(err.Error()), sendID, false
		default:
			return fmt.Sprintf("uncertain: still %s after %s, it may yet arrive", st.State, sendPollLimit), sendID, false
		}
	}
}

// sendDirect is the send to an Antigravity session, whose composer agent-deck does not detect: --no-wait, no send_id,
// and the delivery verdict of the reply is the proof. Only a verdict starting with "delivered" counts.
func sendDirect(s deckSession, msg string) (result string, proven bool) {
	ctx, cancel := context.WithTimeout(context.Background(), doneTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agent-deck", deckArgs(s.Profile, "session", "send", "--no-wait", "--json", "--message-file", "-", s.ID)...)
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = strings.NewReader(msg), &out, &errOut, 5*time.Second
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) { // it exited 0 and something it started still holds an output pipe
		err = nil
	}
	var r struct {
		Delivery string `json:"delivery"`
		Error    string `json:"error"`
	}
	_ = json.Unmarshal(out.Bytes(), &r) // no readable verdict is a failure below
	verdict := foldLines(strings.TrimSuffix(r.Delivery+": "+r.Error, ": "))
	switch {
	case err == nil && strings.HasPrefix(r.Delivery, "delivered"):
		return verdict, true
	case r.Delivery != "":
		return verdict, false
	}
	why := r.Error
	if why == "" {
		why = out.String() + errOut.String()
	}
	if err != nil {
		why = err.Error() + ": " + why
	}
	return "failed: no delivery verdict: " + foldLines(why), false
}

// foldLines folds any text, such as another program's stderr, into one line.
func foldLines(s string) string { return strings.Join(strings.Fields(s), " ") }

// appendSendRow adds one line with a single O_APPEND write, so concurrent sends do not interleave.
func appendSendRow(dir string, row sendRow) error {
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "sends.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
