package horde

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
)

const tellUsage = "usage: horde tell <session title> -m <text> | [--profile <agent-deck profile>] --message-file <file under .horde/>\n       with --profile it " + timeoutHint

// tellWait is how long tell waits for agent-deck to prove the message landed: under the 2-minute Bash default.
var tellWait = 90 * time.Second

type tellRow struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Tool   string `json:"tool"`
	Status string `json:"status"`
	Source string `json:"status_source"`
	Tmux   string `json:"tmux_session"`
	Path   string `json:"path"`
	Claude string `json:"claude_session_id"`
}

// tellPlan is one message: who sends what to whom, from and to being the agent-deck profiles of the two sessions.
type tellPlan struct {
	caller, target tellRow
	from, to       string
	text           string // read once: what was checked and shown is what is sent
	crossing       bool   // from and to differ
	sendID         string // a crossing's earlier send of the same text that was not settled: asked about, never sent again
	maybeSent      bool   // a crossing's same text was handed to agent-deck before and may have arrived
}

// signed is the message as the receiver gets it.
func (p tellPlan) signed() string {
	if p.crossing {
		return "[horde tell from " + p.caller.Title + ", agent-deck profile " + p.from + ": another session, not the owner]\n" + p.text
	}
	return "[horde tell from " + p.caller.Title + "]\n" + p.text
}

// runTell delivers a short text (-m, refused with --profile before anything else with exit 64, capped at 64 KiB with one
// trailing \n or \r\n trimmed) or a message file (--message-file, repo.ReadCheckedFile under the main checkout) to one live
// Claude session of the caller's own agent-deck profile or, with --profile, of another one: then every check of
// borderRefusal comes first and each attempt is a row in tell.jsonl. The message key hashes caller id, target id and text
// sha256. Untaken letters wait in the mailbox and rerunning the same command rings them again without sending twice;
// taken letters with the same key return delivered without ringing again. It waits up to tellWait for landed, printing
// `tell: delivered to <title>` or exit 1 with uncertain/failed. A dispatcher runs it outside its sandbox
// (beckExcluded), where agent-deck can write its state. Never a task executor: executors get messages through horde send,
// which keeps sends.jsonl and its checks.
func runTell(args []string, stdout, stderr io.Writer) int {
	deadline := time.Now().Add(crossLimit)
	var title, file, msg, profile string
	var hasFile, hasMsg bool
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-m" && i+1 < len(args):
			if hasMsg {
				fmt.Fprintln(stderr, tellUsage)
				return 64
			}
			hasMsg = true
			i++
			msg = args[i]
		case a == "--message-file" && i+1 < len(args):
			hasFile = true
			i++
			file = args[i]
		case strings.HasPrefix(a, "--message-file="):
			hasFile = true
			file = strings.TrimPrefix(a, "--message-file=")
		case a == "--profile" && i+1 < len(args) && args[i+1] != "" && !strings.HasPrefix(args[i+1], "-"):
			i++
			profile = args[i]
		case strings.HasPrefix(a, "--profile=") && a != "--profile=" && !strings.HasPrefix(a, "--profile=-"):
			profile = strings.TrimPrefix(a, "--profile=")
		case strings.HasPrefix(a, "-") || title != "":
			fmt.Fprintln(stderr, tellUsage)
			return 64
		default:
			title = a
		}
	}
	if hasMsg && profile != "" {
		fmt.Fprintln(stderr, "horde tell: -m cannot be used with --profile: a message to another profile goes from a file")
		return 64
	}
	if title == "" || hasMsg == hasFile || hasFile && file == "" {
		fmt.Fprintln(stderr, tellUsage)
		return 64
	}
	var p tellPlan
	var refused string
	if profile == "" {
		p, refused = tellPrepare(title, file, msg, hasMsg, "", deadline, func(tellPlan) {}, stderr)
	} else {
		type prepared struct {
			p       tellPlan
			refused string
		}
		done := make(chan prepared, 1)
		var mu sync.Mutex
		known := tellPlan{target: tellRow{Title: title}, to: profile, crossing: true} // for the row of a deadline
		go func() {
			p, refused := tellPrepare(title, file, msg, hasMsg, profile, deadline, func(p tellPlan) {
				mu.Lock()
				defer mu.Unlock()
				known = p
			}, stderr)
			done <- prepared{p, refused}
		}()
		var r prepared
		select {
		case r = <-done:
		case <-time.After(time.Until(deadline)): // the checks only read, and only this goroutine sends
			mu.Lock()
			r = prepared{known, fmt.Sprintf("the checks did not end within %s", crossLimit)}
			mu.Unlock()
			if !r.p.crossing { // the caller's own profile: no deadline, as without --profile
				r = <-done
			}
		}
		p, refused = r.p, r.refused
	}
	if p.crossing && refused == "" && p.sendID == "" {
		if err := tellLog(p, "sending"); err != nil {
			refused = fmt.Sprintf("tell.jsonl cannot be written, and no message crosses profiles without its row: %v", err)
		}
	}
	if refused != "" {
		if p.maybeSent {
			refused += "; an earlier attempt handed this same text to agent-deck, so it may have arrived or still arrive: this refusal does not recall it"
		}
		fmt.Fprintf(stdout, "tell: refused: %s\n", refused)
		if p.crossing {
			tellWarn(tellLog(p, "refused: "+refused), stderr)
		}
		return 1
	}

	key := "horde-tell-" + repo.Sum(p.caller.ID + "\x00" + p.target.ID + "\x00" + repo.Sum(p.text))[:24]
	// one bound for the send and its status checks, each of which may run up to repo.DoneTimeout: past it tell answers
	// uncertain and writes its row before the 2-minute Bash default kills it (a hung agent-deck child is left to its timeout)
	const grace = 5 * time.Second
	limit := tellWait + grace
	if p.crossing {
		limit = min(limit, time.Until(deadline))
	}
	done := make(chan string, 1)
	sent := make(chan string, 1) // the send_id, once agent-deck gave one
	go func() {
		sendID := p.sendID
		if sendID != "" && mail.IsMailID(sendID) {
			// Crossing rerun for an existing mailbox letter: if still untaken, ring it again without asking the owner again.
			if st, serr := mail.Status(p.to, sendID); serr == nil && st.State == "landed" {
				sent <- sendID
				done <- "delivered"
				return
			}
			if _, rerr := mail.Ring(sendID); rerr != nil {
				sent <- sendID
				if st, serr := mail.Status(p.to, sendID); serr == nil && st.State == "landed" {
					done <- "delivered"
					return
				} else if serr == nil && st.State == "failed" {
					done <- "failed: " + repo.OneLine(rerr.Error(), 200)
					return
				}
				done <- "uncertain (" + repo.OneLine(rerr.Error(), 200) + ")"
				return
			}
		} else if sendID == "" {
			var err error
			opts := mail.SendOptions{Sender: p.caller.Title, SenderID: p.caller.ID, SenderProfile: p.from}
			sendID, err = mail.SendWithOptions(deck.DeckSession{ID: p.target.ID, Title: p.target.Title, Tool: p.target.Tool, Profile: p.to}, p.text, key, opts)
			if err != nil {
				if sendID != "" {
					sent <- sendID
					// Check the letter state: a stop hook may have delivered it, or the last ring may be uncertain or failed.
					if st, serr := mail.Status(p.to, sendID); serr == nil && st.State == "landed" {
						done <- "delivered"
						return
					} else if serr == nil && st.State == "uncertain" {
						why := st.Reason
						if why == "" {
							why = err.Error()
						}
						done <- "uncertain (" + repo.OneLine(why, 200) + ")"
						return
					} else if serr == nil && st.State == "failed" {
						done <- "failed: " + repo.OneLine(err.Error(), 200)
						return
					}
					done <- "uncertain (" + repo.OneLine(err.Error(), 200) + ")"
					return
				}
				// mailbox could not store the letter: a rerun tries again safely
				done <- "uncertain (mail send: " + repo.OneLine(err.Error(), 200) + ")"
				return
			}
		}
		sent <- sendID
		wait := tellWait
		if p.crossing {
			wait = min(wait, time.Until(deadline)-grace)
		}
		done <- tellSettle(p.to, sendID, wait)
	}()
	var result string
	select {
	case result = <-done:
	case <-time.After(limit):
		result = "uncertain (agent-deck did not answer in time)"
	}
	if p.crossing {
		select {
		case p.sendID = <-sent:
		default:
		}
		// agent-deck's error may name a path of the other side or quote the text: only a plain state or reason is told
		if result != "delivered" && !tellPlainRe.MatchString(result) {
			if strings.HasPrefix(result, "failed") {
				result = "failed: agent-deck's reason is not shown across profiles"
			} else {
				result = "uncertain (agent-deck's answer is not shown across profiles)"
			}
		}
	}
	tellWarn(tellLog(p, result), stderr)
	switch {
	case result == "delivered":
		fmt.Fprintf(stdout, "tell: delivered to %s\n", title)
		return 0
	case strings.HasPrefix(result, "failed") && (p.sendID == "" || mail.IsMailID(p.sendID)):
		fmt.Fprintf(stdout, "tell: %s; the letter waits in the mailbox, rerun the same command to ring it again, it will not send twice\n", result)
	case strings.HasPrefix(result, "failed"):
		fmt.Fprintf(stdout, "tell: %s; the same text to this session replays this failure for 7 days (the send's key): change the text to retry\n", result)
	case strings.HasPrefix(result, "uncertain (mail send:"):
		fmt.Fprintf(stdout, "tell: %s; no letter was stored in the mailbox, rerun the same command to try again\n", result)
	case p.crossing && p.sendID == "":
		fmt.Fprintf(stdout, "tell: %s; the message may have been stored: rerun the same command to check, it will not send twice, but it runs every check again and, where a Yes is needed, asks the owner again; a No then does not recall this send\n", result)
	default:
		fmt.Fprintf(stdout, "tell: %s; the letter waits in the mailbox, rerun the same command to ring it again, it will not send twice\n", result)
	}
	return 1
}

// tellPlainRe is a result without a path or a quoted answer: an error text holds a colon or a slash.
var tellPlainRe = regexp.MustCompile(`^(uncertain \(|failed: )[\w ,.-]*\)?$`)

// tellPrepare finds the two sessions, reads the message and runs every check; it sends and logs nothing. It refuses a
// missing or ambiguous title in the target profile (without naming other profiles), the caller itself, non-Claude tools,
// non-live sessions (confirming a non-live status_source via tmux), and task executors (tellExecutor). A refusal is the
// second answer, "" when the message may go. profile is the --profile value, "" for the caller's own; known gets the plan
// each time more of it is known.
func tellPrepare(title, file, msg string, hasMsg bool, profile string, deadline time.Time, known func(tellPlan), stderr io.Writer) (p tellPlan, refused string) {
	p = tellPlan{target: tellRow{Title: title}, to: profile, crossing: profile != ""}
	fail := func(format string, a ...any) (tellPlan, string) { return p, fmt.Sprintf(format, a...) }
	main, err := beckMain(".")
	if err != nil {
		return fail("not in a repository: %v", err)
	}
	if profile != "" { // first, so that a refusal below knows whether it is one of a crossing
		if p.from, err = deck.CallerProfile("", main, false, stderr); err != nil {
			return fail("%v", err)
		}
		p.crossing = p.from != p.to
		known(p)
	}
	if hasMsg {
		if len(msg) > repo.CheckedFileMax {
			return fail("-m text is over 64 KiB")
		}
		p.text = strings.TrimSuffix(strings.TrimSuffix(msg, "\n"), "\r")
		if strings.TrimSpace(p.text) == "" {
			return fail("message is empty")
		}
	} else {
		if p.text, err = repo.ReadCheckedFile(main, file, "--message-file"); err != nil {
			return fail("%v", err)
		}
		if strings.TrimSpace(p.text) == "" {
			return fail("message file %s is empty", file)
		}
	}
	if profile == "" {
		if p.from, err = deck.CallerProfile("", main, false, stderr); err != nil {
			return fail("%v", err)
		}
		p.to = p.from
	}
	known(p)
	cur, err := deck.Run(".", deck.DeckArgs(p.from, "session", "current", "--json")...)
	var me struct{ ID string }
	if err != nil || json.Unmarshal([]byte(cur), &me) != nil || me.ID == "" {
		return fail("not inside an agent-deck session (agent-deck session current: %v)", err)
	}
	rows, err := tellList(p.from)
	if err != nil {
		return fail("cannot list agent-deck sessions of profile %s: %v", p.from, err)
	}
	for _, r := range rows {
		if r.ID == me.ID {
			p.caller = r
		}
	}
	if p.caller.ID == "" {
		return fail("the calling session %s is not in profile %s", me.ID, p.from)
	}
	known(p)
	if p.crossing {
		if _, err := deck.CallerProfile(p.to, main, false, stderr); err != nil { // agent-deck creates a profile it does not know
			return fail("%v", err)
		}
		if rows, err = tellList(p.to); err != nil { // no error text: it may name a path of the other side
			return fail("cannot list agent-deck sessions of profile %s", p.to)
		}
	}
	var found []tellRow
	for _, r := range rows {
		if r.Title == title {
			found = append(found, r)
		}
	}
	switch {
	case len(found) == 0:
		return fail("no session titled %q: not in profile %s", title, p.to)
	case len(found) > 1:
		return fail("%d sessions titled %q in profile %s", len(found), title, p.to)
	}
	p.target = found[0]
	sendID := ""
	if p.crossing {
		sendID, p.maybeSent = tellUnsettled(p)
	}
	known(p)
	t := p.target
	switch {
	case t.ID == p.caller.ID:
		return fail("%s is the calling session", title)
	case t.Tool != "claude":
		return fail("%s is not claude (tool %s)", title, t.Tool)
	case t.Status != "running" && t.Status != "waiting" && t.Status != "idle":
		return fail("%s is not live (status %s)", title, t.Status)
	}
	if t.Source != "live" { // a cached or stale status proves nothing: tmux says whether the session exists (deck.Live)
		if up, err := deck.TmuxHasSession(t.Tmux); err != nil || !up {
			if p.crossing {
				return fail("%s is not live (status %s from a %q reading)", title, t.Status, t.Source)
			}
			return fail("%s is not live (status %s from a %q reading, its tmux session %q not found: %v)", title, t.Status, t.Source, t.Tmux, err)
		}
	}
	if why, err := tellExecutor(t, main); err != nil {
		// no error text: it may name a path of another side's repository (work/personal)
		return fail("cannot rule out a task executor: a registered repository's task list or worktrees could not be read")
	} else if why != "" {
		return fail("%s is a task executor (%s): message it with horde send <task dir> <file>", title, why)
	}
	if p.crossing {
		if p.sendID = sendID; sendID != "" {
			return p, "" // checked and, where needed, allowed by the owner at that send
		}
		if why := borderRefusal(p, deadline, stderr); why != "" {
			return fail("%s", why)
		}
	}
	return p, ""
}

func tellList(profile string) ([]tellRow, error) {
	list, err := deck.Run(".", deck.DeckArgs(profile, "list", "--json")...)
	var rows []tellRow
	if err == nil {
		err = json.Unmarshal([]byte(list), &rows)
	}
	if err == nil {
		var ids []string
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		err = deck.CheckOwnRow(profile, ids)
	}
	return rows, err
}

// tellSettle waits up to wait for mail.Status (or agent-deck for legacy ids) to say landed or failed.
func tellSettle(profile, sendID string, wait time.Duration) string {
	if sendID == "" { // nothing to ask about; a rerun with the same key gets the send_id
		return "uncertain (agent-deck gave no send_id)"
	}
	deadline := time.Now().Add(wait)
	for {
		st, err := mail.Status(profile, sendID)
		switch {
		case err == nil && st.State == "landed":
			return "delivered"
		case err == nil && st.State == "failed":
			return "failed: " + st.Reason
		case err == nil && st.State == "uncertain" && st.Reason == "agent-deck gave no send_id":
			return "uncertain (" + st.Reason + ")"
		}
		if !time.Now().Before(deadline) {
			if err != nil {
				return "uncertain (" + repo.OneLine(err.Error(), 200) + ")"
			}
			return "uncertain (" + st.State + ")"
		}
		time.Sleep(2 * time.Second)
	}
}

// tellExecutor names why t is a task executor of a registered repository: its title is a task id (the title horde launch
// gives it), it sits in a worktree on a task's branch (deck.LeadSessionsIn's rule, true before any claim), or a task's stop
// check names its Claude session or its tree (deck.ExecutorSession's rules).
func tellExecutor(t tellRow, own string) (string, error) {
	repos, err := repo.ReadRepos()
	if err != nil {
		return "", err
	}
	repos = append(repos, own) // a repository horde init never registered still has executors
	for _, main := range repos {
		dirs, err := os.ReadDir(filepath.Join(main, ".horde", "tasks"))
		if os.IsNotExist(err) {
			continue
		} else if err != nil {
			return "", err
		}
		wts, err := deck.ListWorktrees(main)
		if err != nil {
			return "", err
		}
		for _, wt := range wts {
			id, onTask := strings.CutPrefix(strings.TrimPrefix(wt.Branch, "feature/"), "task/")
			fi, err := os.Stat(filepath.Join(main, ".horde", "tasks", id))
			if onTask && err == nil && fi.IsDir() && t.Path != "" && !tellSubagent(main, id) &&
				(repo.SamePath(wt.Path, t.Path) || strings.HasPrefix(repo.RealPath(t.Path), repo.RealPath(wt.Path)+string(filepath.Separator))) {
				return "task " + id + ", in its worktree", nil
			}
		}
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			if d.Name() == t.Title {
				return "task " + d.Name(), nil // no repository path: it may be the other side's
			}
			if ship.Ended(filepath.Join(main, ".horde", "tasks", d.Name())) {
				continue // a finished task has no executor
			}
			if tellSubagent(main, d.Name()) {
				continue // a subagent runs in its lead's session and tree: the stop check names the lead, never an agent-deck executor
			}
			var sc struct{ Session, Tree string }
			data, err := os.ReadFile(filepath.Join(main, ".horde", "tasks", d.Name(), "stop-check.json"))
			if err != nil || json.Unmarshal(data, &sc) != nil {
				continue // no claim yet: the title rule above is the one that holds
			}
			if t.Claude != "" && sc.Session == t.Claude || t.Path != "" && sc.Tree != "" && !repo.SamePath(sc.Tree, main) && repo.SamePath(sc.Tree, t.Path) {
				return "task " + d.Name(), nil // no repository path: it may be the other side's
			}
		}
	}
	return "", nil
}

// tellSubagent: the task's brief says Mode: subagent, read as every other ModeRe caller reads it (exactly). An unreadable
// brief or one without a Mode line is no subagent: the executor checks apply.
func tellSubagent(main, id string) bool {
	bd, err := os.ReadFile(filepath.Join(main, ".horde", "tasks", id, "brief.md"))
	if err != nil {
		return false
	}
	m := report.ModeRe.FindSubmatch(bd)
	return m != nil && string(m[1]) == "subagent"
}

// tellUnsettled looks up what became of p's text sent before from and to the same sessions, unless it was delivered or
// failed: the send_id to ask about, "" when agent-deck gave none, and whether that text was handed to agent-deck at all.
// Both count for 7 days (agent-deck forgets a send then) from the send, not from a rerun that only asked about it.
func tellUnsettled(p tellPlan) (id string, maybeSent bool) {
	dir, err := repo.DataDir()
	if err != nil {
		return "", false
	}
	data, _ := os.ReadFile(filepath.Join(dir, "tell.jsonl")) // unreadable: a full attempt, whose own row then refuses
	var idAt, sentAt time.Time                               // of the first row with id, of the last send
	for _, l := range strings.Split(string(data), "\n") {
		var r map[string]string
		if json.Unmarshal([]byte(l), &r) != nil || r["caller_id"] != p.caller.ID || r["target_id"] != p.target.ID || r["file_sha256"] != repo.Sum(p.text) ||
			r["caller_profile"] != p.from || r["profile"] != p.to {
			continue
		}
		at, _ := time.Parse(time.RFC3339, r["ts"]) // unreadable: long ago
		switch {
		case r["result"] == "delivered":
			id, sentAt = "", time.Time{}
		case strings.HasPrefix(r["result"], "failed"):
			cand := id
			if cand == "" {
				cand = r["send_id"]
			}
			// Keep an hm- send_id across a failed row (taken or untaken): reruns either return delivered or ring it without asking again.
			if mail.IsMailID(cand) {
				if id != cand {
					id, idAt = cand, at
				}
				break
			}
			id, sentAt = "", time.Time{}
		case r["result"] == "sending":
			sentAt = at
		case r["send_id"] != "" && r["send_id"] != id:
			id, idAt = r["send_id"], at
		}
	}
	const kept = 7 * 24 * time.Hour
	if time.Since(idAt) >= kept {
		id = ""
	}
	return id, time.Since(sentAt) < kept
}

// tellLog appends p's row to tell.jsonl: profile is the target's; a crossing also names caller_profile and, once sent, the
// send_id. Never the text.
func tellLog(p tellPlan, result string) error {
	sum := ""
	if p.text != "" {
		sum = repo.Sum(p.text)
	}
	row := map[string]string{"ts": time.Now().UTC().Format(time.RFC3339), "caller": p.caller.Title,
		"caller_id": p.caller.ID, "target": p.target.Title, "target_id": p.target.ID, "profile": p.to, "file_sha256": sum, "result": result}
	if p.crossing {
		row["caller_profile"] = p.from
		if p.sendID != "" {
			row["send_id"] = p.sendID
		}
	}
	dir, err := repo.DataDir()
	if err != nil {
		return err
	}
	line, err := json.Marshal(row)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return repo.AppendLine(filepath.Join(dir, "tell.jsonl"), line)
}

func tellWarn(err error, stderr io.Writer) {
	if err != nil {
		fmt.Fprintf(stderr, "tell: warning: tell.jsonl not written: %v\n", err)
	}
}
