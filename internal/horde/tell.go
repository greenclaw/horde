package horde

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const tellUsage = "usage: horde tell <session title> [--profile <agent-deck profile>] --message-file <file under .horde/>"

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
}

// runTell delivers a message file to one live Claude session, of the caller's own agent-deck profile or, with --profile, of
// another one: then every check of borderRefusal comes first and each attempt is a row in tell.jsonl. A dispatcher runs it
// outside its sandbox (beckExcluded), where agent-deck can write its state. Never a task executor: executors get messages
// through horde send, which keeps sends.jsonl and its checks.
func runTell(args []string, stdout, stderr io.Writer) int {
	deadline := time.Now().Add(crossLimit)
	var title, file, profile string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--message-file" && i+1 < len(args):
			i++
			file = args[i]
		case strings.HasPrefix(a, "--message-file="):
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
	if title == "" || file == "" {
		fmt.Fprintln(stderr, tellUsage)
		return 64
	}
	var p tellPlan
	var refused string
	if profile == "" {
		p, refused = tellPrepare(title, file, "", deadline, stderr)
	} else {
		type prepared struct {
			p       tellPlan
			refused string
		}
		done := make(chan prepared, 1)
		go func() {
			p, refused := tellPrepare(title, file, profile, deadline, stderr)
			done <- prepared{p, refused}
		}()
		select {
		case r := <-done:
			p, refused = r.p, r.refused
		case <-time.After(time.Until(deadline)): // the checks only read, and only this goroutine sends
			p = tellPlan{target: tellRow{Title: title}, to: profile, crossing: true}
			refused = fmt.Sprintf("the checks did not end within %s", crossLimit)
		}
	}
	if p.crossing && refused == "" {
		if err := tellLog(p, "sending"); err != nil {
			refused = fmt.Sprintf("tell.jsonl cannot be written, and no message crosses profiles without its row: %v", err)
		}
	}
	if refused != "" {
		fmt.Fprintf(stdout, "tell: refused: %s\n", refused)
		if p.crossing {
			tellWarn(tellLog(p, "refused: "+refused), stderr)
		}
		return 1
	}

	msg := "[horde tell from " + p.caller.Title + "]\n" + p.text
	if p.crossing {
		msg = "[horde tell from " + repo.OneLine(p.caller.Title, 200) + ", agent-deck profile " + p.from + ": another session, not the owner]\n" + p.text
	}
	key := "horde-tell-" + repo.Sum(p.caller.ID + "\x00" + p.target.ID + "\x00" + repo.Sum(p.text))[:24]
	// one bound for the send and its status checks, each of which may run up to repo.DoneTimeout: past it tell answers
	// uncertain and writes its row before the 2-minute Bash default kills it (a hung agent-deck child is left to its timeout)
	const grace = 5 * time.Second
	limit := tellWait + grace
	if p.crossing {
		limit = time.Until(deadline)
	}
	done := make(chan string, 1)
	go func() {
		sendID, err := deck.SendQueuedKey(deck.DeckSession{ID: p.target.ID, Title: p.target.Title, Tool: p.target.Tool, Profile: p.to}, msg, key)
		if err != nil {
			// agent-deck may or may not have stored the key: a rerun replays the stored send or sends anew, either way once
			done <- "uncertain (agent-deck session send: " + repo.OneLine(err.Error(), 200) + ")"
			return
		}
		wait := tellWait
		if p.crossing {
			wait = time.Until(deadline) - grace
		}
		done <- tellSettle(p.to, sendID, wait)
	}()
	var result string
	select {
	case result = <-done:
	case <-time.After(limit):
		result = "uncertain (agent-deck did not answer in time)"
	}
	tellWarn(tellLog(p, result), stderr)
	switch {
	case result == "delivered":
		fmt.Fprintf(stdout, "tell: delivered to %s\n", title)
		return 0
	case strings.HasPrefix(result, "failed"):
		fmt.Fprintf(stdout, "tell: %s; the same text to this session replays this failure for 7 days (the send's key): change the text to retry\n", result)
	default:
		fmt.Fprintf(stdout, "tell: %s; rerun the same command to check, it will not send twice\n", result)
	}
	return 1
}

// tellPrepare finds the two sessions, reads the message and runs every check; it sends and logs nothing. A refusal is the
// second answer, "" when the message may go. profile is the --profile value, "" for the caller's own.
func tellPrepare(title, file, profile string, deadline time.Time, stderr io.Writer) (p tellPlan, refused string) {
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
	}
	if p.text, err = repo.ReadCheckedFile(main, file, "--message-file"); err != nil {
		return fail("%v", err)
	}
	if strings.TrimSpace(p.text) == "" {
		return fail("message file %s is empty", file)
	}
	if profile == "" {
		if p.from, err = deck.CallerProfile("", main, false, stderr); err != nil {
			return fail("%v", err)
		}
		p.to = p.from
	}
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
		if why := borderRefusal(p, deadline); why != "" {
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
	return rows, err
}

// tellSettle waits up to wait for send-status to say landed or failed.
func tellSettle(profile, sendID string, wait time.Duration) string {
	if sendID == "" { // nothing to ask about; a rerun with the same key gets the send_id
		return "uncertain (agent-deck gave no send_id)"
	}
	deadline := time.Now().Add(wait)
	for {
		st, err := deck.SendStatus(profile, sendID)
		switch {
		case err == nil && st.State == "landed":
			return "delivered"
		case err == nil && st.State == "failed":
			return "failed: " + st.Reason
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
// gives it), it sits in a worktree on a task's branch (deck.LeadSessions' rule, true before any claim), or a task's stop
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
			if repo.FileExists(filepath.Join(main, ".horde", "tasks", d.Name(), "ship.json")) ||
				repo.FileExists(filepath.Join(main, ".horde", "tasks", d.Name(), "closed.json")) {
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

// tellLog appends p's row to tell.jsonl: profile is the target's; a crossing also names caller_profile. Never the text.
func tellLog(p tellPlan, result string) error {
	sum := ""
	if p.text != "" {
		sum = repo.Sum(p.text)
	}
	row := map[string]string{"ts": time.Now().UTC().Format(time.RFC3339), "caller": p.caller.Title,
		"caller_id": p.caller.ID, "target": p.target.Title, "target_id": p.target.ID, "profile": p.to, "file_sha256": sum, "result": result}
	if p.crossing {
		row["caller_profile"] = p.from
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
