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

const tellUsage = "usage: horde tell <session title> --message-file <file under .horde/>"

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

// runTell delivers a message file to one live Claude session of the caller's own agent-deck profile. A dispatcher runs it
// outside its sandbox (beckExcluded), where agent-deck can write its state. Never another profile (work/personal
// boundary) and never a task executor: executors get messages through horde send, which keeps sends.jsonl and its checks.
func runTell(args []string, stdout, stderr io.Writer) int {
	var title, file string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--message-file" && i+1 < len(args):
			i++
			file = args[i]
		case strings.HasPrefix(a, "--message-file="):
			file = strings.TrimPrefix(a, "--message-file=")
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
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stdout, "tell: refused: "+format+"\n", a...)
		return 1
	}
	main, err := beckMain(".")
	if err != nil {
		return fail("not in a repository: %v", err)
	}
	text, err := repo.ReadCheckedFile(main, file, "--message-file")
	if err != nil {
		return fail("%v", err)
	}
	if strings.TrimSpace(text) == "" {
		return fail("message file %s is empty", file)
	}
	profile, err := deck.CallerProfile("", main, false, stderr)
	if err != nil {
		return fail("%v", err)
	}
	cur, err := deck.Run(".", deck.DeckArgs(profile, "session", "current", "--json")...)
	var me struct{ ID string }
	if err != nil || json.Unmarshal([]byte(cur), &me) != nil || me.ID == "" {
		return fail("not inside an agent-deck session (agent-deck session current: %v)", err)
	}
	list, err := deck.Run(".", deck.DeckArgs(profile, "list", "--json")...)
	var rows []tellRow
	if err == nil {
		err = json.Unmarshal([]byte(list), &rows)
	}
	if err != nil {
		return fail("cannot list agent-deck sessions of profile %s: %v", profile, err)
	}
	var caller tellRow
	var found []tellRow
	for _, r := range rows {
		if r.ID == me.ID {
			caller = r
		}
		if r.Title == title {
			found = append(found, r)
		}
	}
	switch {
	case caller.ID == "":
		return fail("the calling session %s is not in profile %s", me.ID, profile)
	case len(found) == 0:
		return fail("no session titled %q: not in profile %s", title, profile)
	case len(found) > 1:
		return fail("%d sessions titled %q in profile %s", len(found), title, profile)
	}
	t := found[0]
	switch {
	case t.ID == caller.ID:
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

	msg := "[horde tell from " + caller.Title + "]\n" + text
	sum := repo.Sum(text)
	key := "horde-tell-" + repo.Sum(caller.ID + "\x00" + t.ID + "\x00" + sum)[:24]
	// one bound for the send and its status checks, each of which may run up to repo.DoneTimeout: past it tell answers
	// uncertain and writes its row before the 2-minute Bash default kills it (a hung agent-deck child is left to its timeout)
	done := make(chan string, 1)
	go func() {
		sendID, err := deck.SendQueuedKey(deck.DeckSession{ID: t.ID, Title: t.Title, Tool: t.Tool, Profile: profile}, msg, key)
		if err != nil {
			// agent-deck may or may not have stored the key: a rerun replays the stored send or sends anew, either way once
			done <- "uncertain (agent-deck session send: " + repo.OneLine(err.Error(), 200) + ")"
			return
		}
		done <- tellSettle(profile, sendID)
	}()
	var result string
	select {
	case result = <-done:
	case <-time.After(tellWait + 5*time.Second):
		result = "uncertain (agent-deck did not answer in time)"
	}
	tellLog(caller, t, profile, sum, result, stderr)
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

// tellSettle waits up to tellWait for send-status to say landed or failed.
func tellSettle(profile, sendID string) string {
	if sendID == "" { // nothing to ask about; a rerun with the same key gets the send_id
		return "uncertain (agent-deck gave no send_id)"
	}
	deadline := time.Now().Add(tellWait)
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

func tellLog(caller, t tellRow, profile, sum, result string, stderr io.Writer) {
	dir, err := repo.DataDir()
	if err == nil {
		var line []byte
		line, err = json.Marshal(map[string]string{"ts": time.Now().UTC().Format(time.RFC3339), "caller": caller.Title,
			"caller_id": caller.ID, "target": t.Title, "target_id": t.ID, "profile": profile, "file_sha256": sum, "result": result})
		if err == nil {
			if err = os.MkdirAll(dir, 0o700); err == nil {
				err = repo.AppendLine(filepath.Join(dir, "tell.jsonl"), line)
			}
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "tell: warning: tell.jsonl not written: %v\n", err)
	}
}
