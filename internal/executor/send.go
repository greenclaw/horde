package executor

// Send: `horde send` collects and prints the executor's status itself, then sends. A fix round is refused when the branch
// head is one the lead has not seen (neither that of the previous status.json nor that of the last accepted report,
// stop-check.json) unless --anyway is given; any other message goes with a note.
// A pause request needs no look. Every attempt, a refused one too, adds a row to <task dir>/sends.jsonl.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const (
	anywayFlag        = "--anyway"
	sendUsage         = "usage: horde send [--keep-model] [--anyway] <task dir> <file> | <task dir> -m <text> | --pause <task dir>"
	pauseText         = "Pause: finish the command you are running, then stop and report your state (last commit, what is done, what is left). Do not start new work until the lead answers."
	busyResult        = "submitted: the executor is working; the letter waits in the mailbox and is read when its turn ends"
	agyContinueHeader = "The task goes on; a message from the lead:"
)

// How long a queued send is asked about. agent-deck watches a typed message for two minutes before it settles it.
// SendBusyAfter and SendBusyCheckEvery govern when horde send may stop waiting on a working executor's mailbox letter.
var (
	SendPollEvery      = time.Second
	SendPollLimit      = 5 * time.Minute
	SendBusyAfter      = 30 * time.Second
	SendBusyCheckEvery = 10 * time.Second
	SendNow            = time.Now
)

// SendRow is one line of sends.jsonl. at is, for a message horde send sent, when it was in front of the executor, when
// agent-deck says so (sendAndProveOpts); for a row horde watch queued the time of queueing; else the end of the attempt. head
// is the branch head at the attempt, status_at the time of the status.json it was made on (for a pause: the last one
// there was); either is empty when unknown.
type SendRow struct {
	At       string `json:"at"`
	Kind     string `json:"kind"` // message, pause, model, compact, fix-round or menu
	File     string `json:"file"`
	Head     string `json:"head"`
	StatusAt string `json:"status_at"`
	Result   string `json:"result"`
	SendID   string `json:"send_id"`
	Model    string `json:"model,omitempty"`          // kind model: the model switched to
	Reason   string `json:"reason,omitempty"`         // kind model: the lead's reason
	By       string `json:"by,omitempty"`             // kind fix-round: who wrote the round (gate)
	Key      string `json:"key,omitempty"`            // kind menu: the key sent (a digit or Escape); empty when the menu was only shown
	PaneSHA  string `json:"pane_sha256,omitempty"`    // kind menu: sha256 of the pane text shown
	Context  int    `json:"context_tokens,omitempty"` // kind compact: the context before it
	Session  string `json:"session,omitempty"`        // antigravity launch.txt: the agent-deck session targeted
}

// Proven: agent-deck, or the lead for a subagent, says the message reached the executor.
func (r SendRow) Proven() bool {
	return r.Result == "landed" || strings.HasPrefix(r.Result, "delivered")
}

// RunSend runs a send with the full SendPollLimit wait (used by horde gate and horde launch).
func RunSend(args []string, stdout, stderr io.Writer) int {
	return runSend(args, stdout, stderr, false)
}

// RunSendAllowBusy is RunSend for `horde send`: a mailbox letter whose last ring was delivered by horde itself
// stops waiting after SendBusyAfter when the executor is live and working now, exiting 0 with busyResult.
func RunSendAllowBusy(args []string, stdout, stderr io.Writer) int {
	return runSend(args, stdout, stderr, true)
}

func runSend(args []string, stdout, stderr io.Writer, allowBusy bool) int {
	var savedMsg string
	if len(args) == 3 && args[1] == "-m" && !strings.HasPrefix(args[0], "-") {
		task, text := args[0], args[2]
		if strings.TrimSpace(text) == "" {
			fmt.Fprintln(stderr, "horde: send refused: message is empty")
			return 1
		}
		dir, err := report.ResolveTask(task)
		if err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		if real, err := filepath.EvalSymlinks(dir); err == nil { // the task id is the directory's name, not a link's
			dir = real
		}
		if fi, statErr := os.Lstat(filepath.Join(dir, "brief.md")); statErr != nil || !fi.Mode().IsRegular() {
			fmt.Fprintf(stderr, "horde: send refused: %s is not a task directory (no brief.md)\n", dir)
			return 1
		}
		name, err := repo.CreateUnique(dir, "message-"+SendNow().UTC().Format("20060102T150405Z"), []byte(text))
		if err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		savedMsg = filepath.Join(dir, name)
		args = []string{dir, savedMsg}
	}
	keep := slices.Contains(args, keepModelFlag)
	anyway := slices.Contains(args, anywayFlag)
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == keepModelFlag || a == anywayFlag })
	pause := len(args) == 2 && args[0] == "--pause"
	if len(args) != 2 || !pause && strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[1], "-") {
		fmt.Fprintln(stderr, sendUsage)
		return 64
	}
	if keep && (pause || !FixRoundFile.MatchString(filepath.Base(args[1]))) {
		fmt.Fprintln(stderr, "horde: "+keepModelFlag+" goes with a fix-round-<N>.md file")
		return 64
	}
	if anyway && (pause || !FixRoundFile.MatchString(filepath.Base(args[1])) && filepath.Base(args[1]) != "launch.txt") {
		fmt.Fprintln(stderr, "horde: "+anywayFlag+" goes with a fix-round-<N>.md or launch.txt file")
		return 64
	}
	task, file := args[0], args[1]
	row := SendRow{Kind: "message"}
	if pause {
		task, file = args[1], ""
		row.Kind = "pause"
	}
	dir, err := report.ResolveTask(task)
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil { // the task id is the directory's name, not a link's
		dir = real
	}
	if !pause {
		row.File = file
		// A bare name is the delegate skill's fix-round-N.md: look in the task dir first.
		// Any lookup failure but "absent" keeps the task path, so the read refuses instead of sending a stale cwd file.
		if fi, statErr := os.Stat(filepath.Join(dir, file)); filepath.Base(file) == file && (statErr == nil && fi.Mode().IsRegular() || statErr != nil && !errors.Is(statErr, os.ErrNotExist)) {
			file = filepath.Join(dir, file)
			row.File = file
		}
		if abs, err := filepath.Abs(file); err == nil {
			row.File = abs
		}
	}

	code := 1
	msg := pauseText
	var sess deck.DeckSession
	var meta StatusProfileRow
	if !pause {
		msg, err = SendFileText(row.File)
	}
	if err == nil && !pause {
		err = DecisionNote(dir, row.File)
	}
	if err == nil {
		sess, meta, err = prepareSend(dir, &row, anyway, stdout)
	}
	if err != nil {
		row.Result = "refused: " + FoldLines(err.Error())
		if savedMsg != "" {
			fmt.Fprintf(stderr, "horde: send %s (message saved to %s)\n", row.Result, savedMsg)
		} else {
			fmt.Fprintf(stderr, "horde: send %s\n", row.Result)
		}
	} else if !pause {
		if old, ok := needsCompact(row.File, sess, meta); ok {
			// horde gate traps these signals, so the send reads them itself: an interrupt is no failed compaction
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			compactSession(ctx, dir, sess, meta, row, old, stdout, stderr) // before the model switch, which rewrites the whole context
			if ctx.Err() == nil && !lookAgain(dir, sess, &row, anyway, "compaction", stdout, stderr) {
				return 1
			}
			if ctx.Err() != nil {
				refuseSend(dir, row, errors.New("interrupted during the compaction"),
					"; /compact may still be running in the session, send again after it ends", stderr) // only the agent-deck client was stopped
				return 1
			}
			stop()
		}
		if !keep && escalates(row.File, msg, meta) && !alreadySwitched(dir) {
			if why := switchToOpus(dir, sess, row, stderr); why != "" {
				fmt.Fprintf(stderr, "horde: send refused: model switch to opus not proven (%s); send again, or pass %s to send on the current model\n", why, keepModelFlag)
				return 1
			}
			fmt.Fprintf(stdout, "send: session %s switched to opus\n", sess.ID)
			if !lookAgain(dir, sess, &row, anyway, "model switch", stdout, stderr) {
				return 1
			}
		}
	}
	var at time.Time
	if err == nil {
		var proven, refused bool
		isLaunchLine := false
		if line, rerr := os.ReadFile(filepath.Join(dir, "launch.txt")); rerr == nil && strings.TrimSpace(string(line)) != "" && strings.TrimSpace(string(line)) == strings.TrimSpace(msg) {
			isLaunchLine = true
		}
		if isLaunchLine {
			// The task's first line is NOT sent through the mailbox: the stop hook and TranscriptHasLine look for it directly.
			if meta.Tool == "antigravity" {
				row.Session = sess.ID
				if !anyway {
					if why := agyUnprovenLaunchRefusal(dir, row.File, sess); why != "" {
						refused = true
						row.Result = "refused: " + FoldLines(why)
						fmt.Fprintf(stderr, "horde: send %s\n", row.Result)
					}
				}
				if !refused {
					row.Result, proven = sendAgyLaunch(sess, msg)
				}
			} else if checkTr, checkErr := isClaudeOrKimiLaunch(dir, sess, meta); checkErr != nil {
				refused = true
				row.Result = "refused: " + FoldLines(checkErr.Error())
				fmt.Fprintf(stderr, "horde: send %s\n", row.Result)
			} else if checkTr {
				claudeID := sess.Claude
				if claudeID == "" {
					claudeID = meta.Claude
				}
				tr, known, trErr := LaunchTranscript(meta.TranscriptPath, claudeID)
				var statErr error
				if trErr == nil && known && tr != "" {
					_, statErr = os.Stat(tr)
				}
				mainDir, _ := repo.MainCheckout(dir)
				wtRemove := fmt.Sprintf("git -C %s worktree remove %s", repo.ShellWord(mainDir), repo.ShellWord(sess.Path))
				if os.Getenv("HORDE_BECK_REPO") != "" {
					wtRemove += " (a dispatcher cannot run this: ask the owner to run it)"
				}
				wayOut := fmt.Sprintf("look at it (horde status %s); if it stands at an empty prompt and nothing comes, stop and remove it (agent-deck -p %s session stop %s; agent-deck -p %s remove %s; %s) and launch again",
					repo.ShellWord(dir), sess.Profile, sess.ID, sess.Profile, sess.ID, wtRemove)
				switch {
				case trErr != nil:
					refused = true
					row.Result = "refused: transcript cannot be read: " + FoldLines(trErr.Error())
					fmt.Fprintf(stderr, "horde: send %s\n", row.Result)
				case !known:
					refused = true
					row.Result = "refused: transcript cannot be found: agent-deck names neither its transcript nor its Claude session id; " + wayOut
					fmt.Fprintf(stderr, "horde: send %s\n", row.Result)
				case tr == "":
					refused = true
					row.Result = "refused: transcript cannot be found: no transcript file exists yet for Claude session " + claudeID + "; " + wayOut
					fmt.Fprintf(stderr, "horde: send %s\n", row.Result)
				case statErr != nil:
					refused = true
					why := "read"
					extra := ""
					if errors.Is(statErr, os.ErrNotExist) {
						why = "found"
						extra = "; " + wayOut
					}
					row.Result = "refused: transcript cannot be " + why + ": " + FoldLines(statErr.Error()) + extra
					fmt.Fprintf(stderr, "horde: send %s\n", row.Result)
				default:
					has, readErr := TranscriptHasLine(tr, strings.TrimSpace(msg))
					if readErr != nil {
						refused = true
						row.Result = "refused: transcript cannot be read: " + FoldLines(readErr.Error())
						fmt.Fprintf(stderr, "horde: send %s\n", row.Result)
					} else if has {
						row.Result, proven = "delivered: the line stands in the transcript already", true
					} else {
						row.Result, row.SendID, at, proven = sendDirectQueuedAndProve(sess, msg)
					}
				}
			} else {
				row.Result, row.SendID, at, proven = sendDirectQueuedAndProve(sess, msg)
			}
		} else {
			opts := mail.SendOptions{}
			if meta.Tool == "antigravity" {
				opts.Direct = true
				if !pause {
					opts.LinePrefix = launchLinePrefix(dir)
				}
			}
			var busyCheck func(string, time.Time) bool
			if allowBusy && !pause {
				taskID := filepath.Base(dir)
				busyCheck = func(sendID string, ringAt time.Time) bool {
					if !mail.RungByHorde(sendID) {
						return false
					}
					if !sessionIsWorking(taskID, sess, ringAt) {
						return false
					}
					return mail.RungByHorde(sendID)
				}
			}
			row.Result, row.SendID, at, proven = sendAndProveOpts(sess, msg, opts, busyCheck)
		}
		to := "session " + sess.ID
		if row.SendID != "" {
			to += ", send_id " + row.SendID
		}
		if refused {
			// already printed above
		} else if proven {
			code = 0
			fmt.Fprintf(stdout, "send: %s (%s)\n", row.Result, to)
			// the task line, by its text (a copy sent by another path counts): horde launch kept records off until now.
			// Antigravity stays off: agent-deck reports it as waiting at once while it works, and horde watch covers it.
			if meta.Tool != "antigravity" && isLaunchLine {
				title := sess.Title
				if title == "" {
					title = filepath.Base(dir)
				}
				if err := deck.TransitionNotifyOn(sess.Profile, sess.ID, title); err != nil {
					fmt.Fprintf(stderr, "send: warning: %v\n", err)
				}
			}
		} else if row.Result == busyResult {
			code = 0
			fmt.Fprintf(stdout, "send: %s (%s)\n", row.Result, to)
		} else if mail.IsMailID(row.SendID) {
			fmt.Fprintf(stderr, "send: %s (%s); the letter waits in the mailbox, rerun `horde mail ring %s` to ring it again (it does nothing once read)\n", row.Result, to, row.SendID)
		} else {
			fmt.Fprintf(stderr, "send: %s (%s); delivery not proven, look before sending again\n", row.Result, to)
		}
	}
	if at.IsZero() {
		at = time.Now()
	}
	row.At = at.UTC().Format(time.RFC3339)
	if werr := AppendSendRow(dir, row); werr != nil {
		fmt.Fprintln(stderr, "horde: sends.jsonl not written:", werr)
		switch {
		case code == 0:
			what := "the message WAS delivered"
			if row.Result == busyResult {
				what = "the message WAS delivered to the mailbox"
			}
			fmt.Fprintf(stderr, "horde: %s, but its row is missing from sends.jsonl; do not send it again before looking at the session\n", what)
			code = 1
		case row.Result != "" && !strings.HasPrefix(row.Result, "refused") && !strings.HasPrefix(row.Result, "failed"):
			fmt.Fprintf(stderr, "horde: the message MAY have been delivered (%s), and its row is missing from sends.jsonl; do not send it again before looking at the session\n", row.Result)
		}
	}
	return code
}

// lookAgain checks the executor afresh after a slash command (during names it), which can take minutes: the session
// must still be live, a commit that landed meanwhile is a head the lead never saw (with anyway only a note, and row
// takes the new head), and the command can leave a picker or prompt open. False when the send is refused; the refusal
// is said and recorded.
func lookAgain(dir string, sess deck.DeckSession, row *SendRow, anyway bool, during string, stdout, stderr io.Writer) bool {
	v, err := freshStatus(dir)
	next := ""
	switch {
	case err != nil:
		showStatus(dir, v, row, stdout)
		row.StatusAt = ""
	case v.sess.ID != sess.ID || v.sess.Profile != sess.Profile:
		showStatus(dir, v, row, stdout)
		err = fmt.Errorf("the executor's session changed during the %s (%s -> %s)", during, sess.ID, v.sess.ID)
	case v.head == row.Head:
		if err = checkLive(sess, v.row); err == nil {
			if err = menuOpen(dir, sess, v.row); err == nil {
				return true
			}
		}
	case anyway && v.head != "unknown":
		old := row.Head
		showStatus(dir, v, row, stdout)
		if err = checkLive(sess, v.row); err == nil {
			if err = menuOpen(dir, sess, v.row); err == nil {
				if err = recordStatus(dir, v, row); err == nil {
					movedNote(stdout, old, v.head)
					return true
				}
			}
		}
	default:
		showStatus(dir, v, row, stdout)
		if err = recordStatus(dir, v, row); err == nil {
			err, next = errors.New("a commit landed during the "+during), movedNext
		}
	}
	refuseSend(dir, *row, err, next, stderr)
	return false
}

// checkLive checks that sess is live according to r, without rereading agent-deck (freshStatus already settled a live error).
func checkLive(sess deck.DeckSession, r StatusProfileRow) error {
	d := &deck.Deck{Profiles: map[string]deck.DeckProfile{sess.Profile: {Rows: map[string]deck.DeckRow{sess.ID: r.DeckRow}}}}
	live, err := d.Live(sess)
	switch {
	case err != nil:
		return fmt.Errorf("the executor's session %s cannot be shown to be live: %w", sess.ID, err)
	case !live:
		return fmt.Errorf("the executor's session %s is not live (status %s, source %s)", sess.ID, r.Status, r.StatusSource)
	}
	return nil
}

// movedNext is what a lead does about a fix round refused over a moved head.
const movedNext = "; the status above is fresh, read it and send again, or " + anywayFlag

func movedNote(stdout io.Writer, old, head string) {
	fmt.Fprintf(stdout, "send: note: the executor committed since your last look (%.7s -> %.7s)\n", old, head)
}

// refuseSend says and records that the send stops here; next is what to do about it.
func refuseSend(dir string, row SendRow, why error, next string, stderr io.Writer) {
	row.Result = "refused: " + FoldLines(why.Error())
	fmt.Fprintf(stderr, "horde: send %s%s\n", row.Result, next)
	row.At = time.Now().UTC().Format(time.RFC3339)
	if err := AppendSendRow(dir, row); err != nil {
		fmt.Fprintln(stderr, "horde: sends.jsonl not written:", err)
	}
}

func SendFileText(file string) (string, error) {
	text, err := os.ReadFile(file)
	if err == nil && len(bytes.TrimSpace(text)) == 0 {
		err = fmt.Errorf("%s is empty", file)
	}
	return string(text), err
}

// seenHeads are the branch heads the lead has seen: at the last look (status.json), then in the last accepted report
// (stop-check.json). A file that is missing, unreadable or names no head adds none.
func seenHeads(dir string) []string {
	var heads []string
	for _, name := range []string{"status.json", "stop-check.json"} {
		var seen struct {
			Head string `json:"head"`
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil && json.Unmarshal(data, &seen) == nil && seen.Head != "" && seen.Head != "unknown" {
			heads = append(heads, seen.Head)
		}
	}
	return heads
}

// SeenHead reports whether head is one the lead has seen, as a fix round's send asks.
func SeenHead(dir, head string) bool { return slices.Contains(seenHeads(dir), head) }

// RecordSeenHead makes head, a commit of the lead's own on branch, the lead's last look (status.json). The executor was
// not looked at, so its state is unknown.
func RecordSeenHead(dir, head, branch string) error {
	_, err := writeStatusRecord(dir, statusView{head: head, branch: branch, executorState: "unknown"})
	return err
}

// freshStatus collects the status as `horde status` does. An error means nothing may be sent on it.
func freshStatus(dir string) (statusView, error) {
	brief, briefErr := report.ParseBrief(filepath.Join(dir, "brief.md"))
	v := collectTaskStatus(dir, brief)
	if briefErr != nil { // only the commit list needs the brief: say why it is missing, and do not refuse
		v.commits = "unknown: " + briefErr.Error()
	}
	switch {
	case v.tree != "" && v.head == "unknown":
		return v, errors.New("the branch head is unknown")
	case v.sessErr != nil:
		return v, fmt.Errorf("the executor's session cannot be found: %w", v.sessErr)
	}
	return v, nil
}

// showStatus prints a fresh status and puts its head in the row.
func showStatus(dir string, v statusView, row *SendRow, stdout io.Writer) {
	fmt.Fprintf(stdout, "send: status of %s:\n", filepath.Base(dir))
	writeStatusOutput(stdout, v)
	row.Head = ""
	if v.head != "unknown" {
		row.Head = v.head
	}
}

// recordStatus makes v the lead's last look. Only a send that goes on to delivery, or is refused for a moved head, may
// call it: any other refusal must leave the baseline where it was.
func recordStatus(dir string, v statusView, row *SendRow) error {
	at, err := writeStatusRecord(dir, v)
	if err != nil {
		return fmt.Errorf("status.json not written: %w", err)
	}
	row.StatusAt = at
	return nil
}

// prepareSend returns the executor's session and its tool, or why nothing may be sent. A message needs a fresh status,
// and a live session, and a fix round without anyway also a branch head the lead has seen (or no seen head at all):
// its findings were written against that head. A pause needs only the session.
func prepareSend(dir string, row *SendRow, anyway bool, stdout io.Writer) (sess deck.DeckSession, meta StatusProfileRow, err error) {
	if row.Kind == "pause" {
		return preparePause(dir, row)
	}
	seen := seenHeads(dir) // before the fresh status overwrites status.json
	v, lookErr := freshStatus(dir)
	showStatus(dir, v, row, stdout)
	if lookErr != nil {
		return sess, meta, lookErr
	}
	row.StatusAt = time.Now().UTC().Format(time.RFC3339)
	moved := len(seen) > 0 && !slices.Contains(seen, v.head)
	if moved && !anyway && FixRoundFile.MatchString(filepath.Base(row.File)) {
		if err := recordStatus(dir, v, row); err != nil {
			return sess, meta, err
		}
		return sess, meta, fmt.Errorf("the executor committed since its last report and your last look (%.7s -> %.7s)"+movedNext, seen[0], v.head)
	}
	sess, r := v.sess, v.row
	if err := checkLive(sess, r); err != nil {
		return sess, meta, err
	}
	if err := menuOpen(dir, sess, r); err != nil {
		return sess, meta, err
	}
	if err := recordStatus(dir, v, row); err != nil {
		return sess, meta, err
	}
	if moved { // said only of a send that goes on
		movedNote(stdout, seen[0], v.head)
	}
	return sess, r, nil
}

func preparePause(dir string, row *SendRow) (sess deck.DeckSession, meta StatusProfileRow, err error) {
	var seen TaskStatusRecord
	if data, err := os.ReadFile(filepath.Join(dir, "status.json")); err == nil {
		_ = json.Unmarshal(data, &seen)
	}
	row.StatusAt = seen.At
	ex, exErr := findSendExecutor(dir)
	row.Head = ex.head
	notFound := func(err error) (deck.DeckSession, StatusProfileRow, error) {
		return deck.DeckSession{}, meta, fmt.Errorf("the executor's session cannot be found: %w", err)
	}
	if exErr != nil {
		return notFound(exErr)
	}
	sess, err = deck.ExecutorSession(ex.tree, ex.claude, filepath.Base(dir), ex.byBranch, "the executor's tree "+ex.tree)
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
	if err := menuOpen(dir, sess, r); err != nil { // text typed into an open menu can pick an option
		return sess, meta, err
	}
	return sess, r, nil
}

// menuOpen refuses a send while agent-deck reports a prompt or dialog open in the session (any tool): a queued
// message would wait behind it until SendPollLimit and never be proven. The refusal names horde menu, which shows it.
func menuOpen(dir string, sess deck.DeckSession, r StatusProfileRow) error {
	if r.Substate != "interactive-menu" {
		return nil
	}
	since, title := r.WaitingSince, sess.Title
	if since == "" {
		since = "an unknown time"
	}
	if title == "" {
		title = sess.ID
	}
	if r.Tool != "claude" { // horde menu answers Claude sessions only
		return fmt.Errorf("the executor waits on a prompt since %s in session %s: the owner must answer it (horde menu reads Claude sessions only); send again after it is answered", since, title)
	}
	return fmt.Errorf("the executor waits on a prompt since %s in session %s: read it: horde menu %s; send again after it is answered", since, title, repo.ShellWord(dir))
}

type sendExecutor struct {
	tree, head, claude string
	byBranch           bool // no stop check yet: the task branch's worktree names the tree
}

// findSendExecutor finds the executor's tree and branch head the way `horde status` does, so the two heads compare.
// An error means the tree is unknown; an unreadable head is only left empty, since a pause needs no head.
func findSendExecutor(dir string) (sendExecutor, error) {
	var ex sendExecutor
	var sc report.StopCheck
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
	common, err := repo.CommonDirBy(func(args ...string) (string, error) { return repo.DoneRun(".", "git", args...) }, dir)
	if err != nil {
		return ex, err
	}
	main := filepath.Dir(common)
	wts, err := deck.ListWorktrees(main)
	if err != nil {
		return ex, err
	}
	branch := ""
	if ex.byBranch {
		wt, err := deck.WorktreeByTask(wts, filepath.Base(dir))
		if err != nil {
			return ex, err
		}
		ex.tree, branch = wt.Path, wt.Branch
	} else {
		for _, wt := range wts {
			if repo.SamePath(wt.Path, ex.tree) {
				branch = wt.Branch
			}
		}
	}
	at, ref := ex.tree, "HEAD"
	if branch != "" {
		at, ref = main, "refs/heads/"+branch
	}
	if head, err := repo.DoneRun(at, "git", "rev-parse", ref); err == nil { // a failed rev-parse echoes its argument
		ex.head = head
	}
	return ex, nil
}

// sessionIsWorking reads the executor's state anew using horde status's own state rules (including Antigravity).
// For Antigravity it also waits past agyWorkingWindow (so working implies a write after the ring), refuses when
// antigravityLimitCheck reports an active limit or unreadable logs (the skipped-older-logs cap warning alone is
// harmless), and refuses when AntigravityActivityNote had to guess (non-empty note).
func sessionIsWorking(taskID string, sess deck.DeckSession, ringAt time.Time) bool {
	row, err := readStatusProfileRow(sess)
	if err != nil {
		return false
	}
	row = deck.SettleError(row, func() (StatusProfileRow, error) { return readStatusProfileRow(sess) })
	if row.Path == "" {
		row.Path = sess.Path
	}
	if row.Substate == "interactive-menu" {
		return false
	}
	if row.Tool == "antigravity" {
		if !time.Now().After(ringAt.Add(agyWorkingWindow)) {
			return false
		}
		if limit, _, unreadable := antigravityLimitCheck(row); limit != "" || unreadable {
			return false
		}
		_, state := sessionState(taskID, row, nil)
		if state != "working" {
			return false
		}
		_, lk, err := AntigravityActivityNote(taskID, row)
		return err == nil && lk.note == ""
	}
	_, state := sessionState(taskID, row, nil)
	return state == "running"
}

// sendAndProveOpts delivers msg through the mailbox and asks mail.Status about it until the answer is final.
func sendAndProveOpts(s deck.DeckSession, msg string, opts mail.SendOptions, busyCheck func(string, time.Time) bool) (result, sendID string, at time.Time, proven bool) {
	asked := time.Now().Truncate(time.Second) // a transcript may keep whole seconds
	sendID, err := mail.SendWithOptions(s, msg, "", opts)
	if err != nil {
		e := FoldLines(err.Error())
		if sendID != "" {
			if st, serr := mail.Status(s.Profile, sendID); serr == nil {
				switch st.State {
				case "landed":
					if landed, perr := time.Parse(time.RFC3339, st.LandedAt); perr == nil && !landed.Before(asked) {
						at = landed
					}
					return st.State, sendID, at, true
				case "uncertain":
					why := FoldLines(st.Reason)
					if why == "" {
						why = e
					}
					return strings.TrimSuffix("uncertain: "+why, ": "), sendID, at, false
				case "failed":
					why := FoldLines(st.Reason)
					if why == "" {
						why = e
					}
					return strings.TrimSuffix("failed: "+why, ": "), sendID, at, false
				}
			}
			return "uncertain: " + e, sendID, at, false
		}
		if strings.HasPrefix(e, "failed: ") {
			return e, sendID, at, false
		}
		return "failed: " + e, sendID, at, false
	}
	return pollStatus(s.Profile, sendID, asked, mail.Status, busyCheck)
}

// agyUnprovenLaunchRefusal returns a refusal when sends.jsonl cannot be read at all or already holds a launch.txt row
// for this same session id that may have arrived (not proven, neither refused nor failed). Rows of another session,
// rows without a session id, and unparseable lines do not count.
func agyUnprovenLaunchRefusal(dir, file string, sess deck.DeckSession) string {
	data, err := os.ReadFile(filepath.Join(dir, "sends.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		return fmt.Sprintf("sends.jsonl cannot be read: %v", err)
	}
	lastResult := ""
	for _, line := range strings.Split(string(data), "\n") {
		var r SendRow
		if strings.TrimSpace(line) == "" || json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		if (r.Kind != "" && r.Kind != "message") || r.File == "" || !repo.SamePath(r.File, file) {
			continue
		}
		if r.Session == "" || r.Session != sess.ID || r.Proven() {
			continue
		}
		if strings.HasPrefix(r.Result, "refused") || strings.HasPrefix(r.Result, "failed") {
			continue
		}
		lastResult = r.Result
	}
	if lastResult == "" {
		return ""
	}
	return fmt.Sprintf("an earlier send of the task line to this session is not proven (%s): look at the session (horde status %s); if the line is not there, run horde send --anyway %s launch.txt",
		lastResult, repo.ShellWord(dir), repo.ShellWord(dir))
}

// isClaudeOrKimiLaunch reports whether launch.txt must pass the Claude transcript check before sending.
// Empty tool names, Claude transcript fields, or a launch.json recording claude/kimi all count as Claude/Kimi so a
// degraded or aliased agent-deck row cannot bypass the duplicate-delivery guard. An unreadable or unparseable
// launch.json returns an error so the caller refuses rather than guessing.
func isClaudeOrKimiLaunch(dir string, sess deck.DeckSession, meta StatusProfileRow) (bool, error) {
	switch meta.Tool {
	case "antigravity":
		return false, nil
	case "claude", "kimi", "":
		return true, nil
	}
	if meta.TranscriptPath != "" || meta.Claude != "" || sess.Claude != "" {
		return true, nil
	}
	var rec struct {
		Harness string `json:"harness"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "launch.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot read launch.json to check executor harness: %w", err)
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return false, fmt.Errorf("cannot parse launch.json to check executor harness: %w", err)
	}
	return rec.Harness == "claude" || rec.Harness == "kimi", nil
}

// sendDirectQueuedAndProve queues msg (launch.txt, which does not go through the mailbox) through agent-deck directly.
func sendDirectQueuedAndProve(s deck.DeckSession, msg string) (result, sendID string, at time.Time, proven bool) {
	asked := time.Now().Truncate(time.Second)
	sendID, err := deck.SendQueued(s, msg)
	if err != nil {
		return "failed: " + FoldLines(err.Error()), "", at, false
	}
	return pollStatus(s.Profile, sendID, asked, deck.SendStatus, nil)
}

func pollStatus(profile, sendID string, asked time.Time, statusFn func(string, string) (deck.SendState, error), busyCheck func(string, time.Time) bool) (result, id string, at time.Time, proven bool) {
	var submitted, nextBusyCheck time.Time
	ringAt := time.Now()
	busyAt := ringAt.Add(SendBusyAfter)
	if !mail.IsMailID(sendID) {
		busyCheck = nil
	}
	for deadline := ringAt.Add(SendPollLimit); ; time.Sleep(SendPollEvery) {
		st, err := statusFn(profile, sendID)
		var exit *exec.ExitError
		now := time.Now()
		switch {
		case err == nil && st.State == "landed":
			if landed, perr := time.Parse(time.RFC3339, st.LandedAt); perr == nil && !landed.Before(asked) { // an earlier one is another message's
				at = landed
			}
			return st.State, sendID, at, true
		case err == nil && (st.State == "failed" || st.State == "uncertain" || st.Settled):
			if st.State == "submitted" {
				at = submitted
			}
			return strings.TrimSuffix(st.State+": "+FoldLines(st.Reason), ": "), sendID, at, false
		case sendID == "" || errors.As(err, &exit) && exit.ExitCode() == 2: // no answer will come
			return "uncertain: " + FoldLines(err.Error()), sendID, submitted, false
		case now.Before(deadline):
			if err == nil && st.State == "submitted" {
				if submitted.IsZero() {
					submitted = now
				}
				if busyCheck != nil && !st.Settled && !now.Before(busyAt) && (nextBusyCheck.IsZero() || !now.Before(nextBusyCheck)) {
					nextBusyCheck = now.Add(SendBusyCheckEvery)
					if busyCheck(sendID, ringAt) {
						return busyResult, sendID, submitted, false
					}
				}
			}
		case err != nil:
			return "uncertain: " + FoldLines(err.Error()), sendID, submitted, false
		default:
			return fmt.Sprintf("uncertain: still %s after %s, it may yet arrive", st.State, SendPollLimit), sendID, submitted, false
		}
	}
}

// launchLinePrefix is what stands before the ring line of a letter to an Antigravity executor: the task's launch.txt
// and agyContinueHeader, in one line; empty when launch.txt is absent, unreadable or blank. Antigravity starts a new
// conversation after a session restart, and the stop hook knows an executor only by its first user message.
func launchLinePrefix(dir string) string {
	data, _ := os.ReadFile(filepath.Join(dir, "launch.txt"))
	line := FoldLines(string(data))
	if line == "" {
		return ""
	}
	return line + " " + agyContinueHeader + " "
}

// FoldLines folds any text, such as another program's stderr, into one line.
func FoldLines(s string) string { return strings.Join(strings.Fields(s), " ") }

// AppendSendRow adds one line with a single O_APPEND write, so concurrent sends do not interleave. Like
// repo.AppendLine, a file that does not end in a newline gets one first in the same write. A symlinked sends.jsonl is
// refused (O_NOFOLLOW): horde send and horde menu run outside a beck's sandbox.
func AppendSendRow(dir string, row SendRow) error {
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	line := append(data, '\n')
	f, err := os.OpenFile(filepath.Join(dir, "sends.jsonl"), os.O_APPEND|os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if fi, serr := f.Stat(); serr == nil && fi.Size() > 0 {
		last := make([]byte, 1)
		if _, rerr := f.ReadAt(last, fi.Size()-1); rerr == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, err = f.Write(line)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

var (
	findingLine = regexp.MustCompile(`^\s*(?:(?:[-*]|[0-9]+\.)\s+\S|\[[a-z]+\])`) // a list item, or a bare label
	mergeLine   = regexp.MustCompile(`^\s*(?:(?:[-*]|[0-9]+\.)\s+)?\[merge\]`)
	ownerLine   = regexp.MustCompile(`^\s*(?:(?:[-*]|[0-9]+\.)\s+)?\[owner\]`)
)

// MergeOnly: the file has a [merge] line and no other finding, labelled or not: no other list item or label, and from
// the first [merge] line on nothing but [merge] lines and their indented continuations (a header may come before it).
// An unreadable file is not.
func MergeOnly(file string) bool { return onlyLabel(file, mergeLine) }

// OwnerOnly: the file has an [owner] line and no other finding, labelled or not: no other list item or label, and from
// the first [owner] line on nothing but [owner] lines and their indented continuations (a header may come before it).
// An unreadable file is not.
func OwnerOnly(file string) bool { return onlyLabel(file, ownerLine) }

func onlyLabel(file string, lineRe *regexp.Regexp) bool {
	data, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	return onlyLabelText(string(data), lineRe)
}

func onlyLabelText(text string, lineRe *regexp.Regexp) bool {
	n := 0
	for _, line := range strings.Split(text, "\n") {
		switch {
		case lineRe.MatchString(line):
			n++
		case findingLine.MatchString(line):
			return false
		case n > 0 && strings.TrimSpace(line) != "" && line[0] != ' ' && line[0] != '\t':
			return false
		}
	}
	return n > 0
}

// priorOwnerRounds counts distinct round numbers 1 <= k < before in dir whose fix-round file is OwnerOnly. If more
// than one file shares a number (e.g. fix-round-1.md and fix-round-01.md), every file for that number must be
// OwnerOnly for the round to be excluded. A missing dir counts as 0; any other read error is returned.
func priorOwnerRounds(dir string, before int) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("cannot read %s: %w", dir, err)
	}
	byRound := map[int]bool{}
	for _, e := range entries {
		m := FixRoundFile.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		k, err := strconv.Atoi(m[1])
		if err != nil || k < 1 || k >= before {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return 0, fmt.Errorf("cannot read %s: %w", path, err)
		}
		ok := onlyLabelText(string(data), ownerLine)
		if prev, seen := byRound[k]; seen {
			byRound[k] = prev && ok
		} else {
			byRound[k] = ok
		}
	}
	count := 0
	for _, ok := range byRound {
		if ok {
			count++
		}
	}
	return count, nil
}

// DecisionNote refuses a fix-round-N.md once it is the 3rd or later non-[owner] round unless the lead's
// decision-round-N.md exists and has text, or every finding of the file is [merge] (horde gate's merge-only round: the
// base moved, no label to decide on) or [owner] (owner feedback, which also does not count toward the round-3 rule).
func DecisionNote(dir, file string) error {
	m := FixRoundFile.FindStringSubmatch(filepath.Base(file))
	if m == nil {
		return nil
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return fmt.Errorf("%s: the round number is not readable; name the file fix-round-<N>.md with a small N", filepath.Base(file))
	}
	if n < 3 || MergeOnly(file) || OwnerOnly(file) {
		return nil
	}
	priorOwner, err := priorOwnerRounds(dir, n)
	if err != nil {
		return err
	}
	if n-priorOwner < 3 {
		return nil
	}
	round := strconv.Itoa(n) // fix-round-03.md is round 3
	note := filepath.Join(dir, "decision-round-"+round+".md")
	data, err := os.ReadFile(note)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot read %s: %w", note, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("round %s needs the lead's decision on the labels first: write %s (delegate skill step 6.4)", round, note)
	}
	return nil
}
