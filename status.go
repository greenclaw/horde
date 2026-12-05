package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const statusUsage = "usage: horde status <task dir>"

var fixRoundRe = regexp.MustCompile(`^fix-round-([0-9]+)\.md$`)

type taskStatusRecord struct {
	At            string `json:"at"`
	Head          string `json:"head"`
	ExecutorState string `json:"executor_state"`
	Branch        string `json:"branch"`
}

type assistantUsage struct {
	Input      int `json:"input_tokens"`
	CacheWrite int `json:"cache_creation_input_tokens"`
	CacheRead  int `json:"cache_read_input_tokens"`
}

func runStatus(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, statusUsage)
		return 64
	}
	dir, err := resolveTask(args[0])
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	brief, err := parseBrief(filepath.Join(dir, "brief.md"))
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}

	view := collectTaskStatus(dir, brief)
	writeStatusOutput(stdout, view)

	rec := taskStatusRecord{
		At:            time.Now().UTC().Format(time.RFC3339),
		Head:          view.head,
		ExecutorState: view.executorState,
		Branch:        view.branch,
	}
	if data, err := json.MarshalIndent(rec, "", "  "); err == nil {
		_ = writeAtomic(filepath.Join(dir, "status.json"), append(data, '\n'))
	}
	return 0
}

type statusView struct {
	session       string
	state         string
	executorState string
	output        string
	commits       string
	dirty         string
	report        string
	fixRounds     string
	context       string
	head          string
	branch        string
}

func collectTaskStatus(dir string, brief briefInfo) statusView {
	id := filepath.Base(dir)
	v := statusView{
		executorState: "unknown",
	}

	var sc stopCheck
	var tree string
	var treeErr error
	scData, scErr := os.ReadFile(filepath.Join(dir, "stop-check.json"))
	byBranch := errors.Is(scErr, os.ErrNotExist)
	if scErr == nil {
		if json.Unmarshal(scData, &sc) != nil || !filepath.IsAbs(sc.Tree) {
			treeErr = errors.New("stop-check.json names no executor tree")
		} else {
			tree = sc.Tree
		}
	} else if !byBranch {
		treeErr = scErr
	}

	common, mainErr := commonDirBy(func(args ...string) (string, error) { return doneRun(".", "git", args...) }, dir)
	mainDir := ""
	var wts []worktreeEntry
	var wtErr error
	if mainErr == nil {
		mainDir = filepath.Dir(common)
		wts, wtErr = listWorktrees(mainDir)
	}

	if tree == "" && treeErr == nil {
		switch {
		case mainErr != nil:
			treeErr = mainErr
		case wtErr != nil:
			treeErr = wtErr
		default:
			wt, err := worktreeByTask(wts, id)
			if err != nil {
				treeErr = err
			} else {
				tree = wt.path
				v.branch = wt.branch
			}
		}
	} else if tree != "" && wtErr == nil {
		for _, wt := range wts {
			if samePath(wt.path, tree) {
				v.branch = wt.branch
				break
			}
		}
	}
	if v.branch == "" && tree != "" {
		if b, err := doneRun(tree, "git", "rev-parse", "--abbrev-ref", "HEAD"); err == nil && b != "" && b != "HEAD" {
			v.branch = b
		}
	}

	v.head = "unknown"
	if mainDir != "" && v.branch != "" {
		if h, err := doneRun(mainDir, "git", "rev-parse", "refs/heads/"+v.branch); err == nil {
			v.head = h
		}
	} else if tree != "" {
		if h, err := doneRun(tree, "git", "rev-parse", "HEAD"); err == nil {
			v.head = h
		}
	}

	var sess deckSession
	var sessErr error
	sessGone := false
	if tree == "" {
		sessErr = treeErr
		if sessErr == nil {
			sessErr = errors.New("executor tree is unknown")
		}
	} else {
		sess, sessErr = executorSessionForTree(tree, v.branch, sc.Session, id, byBranch)
		if sessErr == nil && sess.ID == "" {
			sessGone = true
			sessErr = fmt.Errorf("no agent-deck session for %s", tree)
		}
	}

	if sessErr != nil {
		v.session = "unknown: " + sessErr.Error()
		v.state = "unknown: " + sessErr.Error()
		if sessGone {
			v.executorState = "gone"
		} else {
			v.executorState = "unknown"
		}
		v.output = "unknown: " + sessErr.Error()
		v.context = "unknown: " + sessErr.Error()
	} else {
		v.session = fmt.Sprintf("%s (title=%s, profile=%s)", sess.ID, sess.Title, sess.Profile)
		row, rowErr := readStatusProfileRow(sess)
		v.state, v.executorState = sessionState(id, row, rowErr)
		v.output = sessionOutputTail(sess, 20)
		v.context = sessionContext(sess, row, rowErr)
	}

	v.commits = branchCommits(mainDir, mainErr, brief.base, v.branch)
	v.dirty = treeDirty(tree, treeErr)
	v.report = taskReportStatus(dir)
	v.fixRounds = listFixRounds(dir)
	return v
}

type statusProfileRow struct {
	deckRow
	Tool           string `json:"tool"`
	Model          string `json:"model"`
	Command        string `json:"command"`
	Conversation   string `json:"conversation"`
	ConversationID string `json:"conversation_id"`
	TranscriptPath string `json:"transcript_path"`
}

func readStatusProfileRow(sess deckSession) (statusProfileRow, error) {
	out, err := doneRun(".", "agent-deck", deckArgs(sess.Profile, "list", "--json")...)
	if err != nil {
		return statusProfileRow{}, err
	}
	var rows []statusProfileRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return statusProfileRow{}, err
	}
	for _, r := range rows {
		if r.ID == sess.ID {
			return r, nil
		}
	}
	return statusProfileRow{}, errors.New("session not listed in profile")
}

func sessionState(taskID string, r statusProfileRow, rowErr error) (display, record string) {
	if rowErr != nil {
		return fmt.Sprintf("unknown: %v", rowErr), "unknown"
	}
	if r.StatusSource == "live" {
		if r.Tool == "antigravity" && r.Status != "stopped" && r.Status != "error" {
			return antigravityState(taskID, r)
		}
		return r.Status, r.Status
	}
	alive, err := tmuxHasSession(r.TmuxSession)
	if err != nil {
		return fmt.Sprintf("%s (%s, tmux check failed: %v)", r.Status, r.StatusSource, err), "unknown"
	}
	if !alive {
		return fmt.Sprintf("stopped (%s: %s, tmux session gone)", r.StatusSource, r.Status), "stopped"
	}
	if r.Tool == "antigravity" {
		return antigravityState(taskID, r)
	}
	return fmt.Sprintf("alive (%s: %s, tmux alive)", r.StatusSource, r.Status), "alive"
}

func executorSessionForTree(tree, branch, claude, id string, byBranch bool) (deckSession, error) {
	treeDesc := fmt.Sprintf("the recorded tree %s", tree)
	if byBranch && branch != "" {
		treeDesc = fmt.Sprintf("the tree on branch %s", branch)
	}
	return executorSession(tree, claude, id, byBranch, treeDesc)
}

// taskExecutorLookup finds a task's executor session the same way horde status does.
// Returns (sess, found, err): found=false with err=nil means no worktree or no session uses it.
func taskExecutorLookup(id string, sc stopCheck, hasSC bool, wts []worktreeEntry) (deckSession, bool, error) {
	var tree, branch string
	byBranch := !hasSC
	if hasSC {
		if !filepath.IsAbs(sc.Tree) {
			return deckSession{}, false, errors.New("stop-check.json names no executor tree")
		}
		tree = sc.Tree
	} else {
		wt, err := worktreeByTask(wts, id)
		if err != nil {
			if strings.Contains(err.Error(), "multiple worktrees") {
				return deckSession{}, false, err
			}
			return deckSession{}, false, nil
		}
		tree, branch, byBranch = wt.path, wt.branch, true
	}
	sess, err := executorSessionForTree(tree, branch, sc.Session, id, byBranch)
	if err != nil {
		return deckSession{}, false, err
	}
	if sess.ID == "" {
		return deckSession{}, false, nil
	}
	return sess, true, nil
}

func antigravityActivity(taskID string, r statusProfileRow) (time.Time, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return time.Time{}, errors.New("home directory is unknown")
	}
	convDir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	convID, err := findAgyConversation(taskID, convDir, r)
	if err != nil {
		return time.Time{}, err
	}
	return agyActivityTime(convDir, convID)
}

func antigravityState(taskID string, r statusProfileRow) (display, record string) {
	mtime, err := antigravityActivity(taskID, r)
	if err != nil {
		return fmt.Sprintf("unknown: %v", err), "unknown"
	}
	age := time.Since(mtime)
	if age < 0 {
		age = 0
	}
	state := "idle"
	if age <= 2*time.Minute {
		state = "working"
	}
	return fmt.Sprintf("%s (activity %s, %s ago)", state, mtime.Format(time.RFC3339), age.Round(time.Second)), state
}

func agyTitleMatches(title, taskID string) bool {
	return title == "Implement Task "+taskID || strings.HasPrefix(title, "Task "+taskID+":")
}

func newestAgyConv(convDir string, ids []string) (string, bool) {
	bestID := ""
	var bestTime time.Time
	for _, id := range ids {
		mt, err := agyActivityTime(convDir, id)
		if err != nil {
			continue
		}
		if bestID == "" || mt.After(bestTime) {
			bestID, bestTime = id, mt
		}
	}
	return bestID, bestID != ""
}

func findAgyConversation(taskID, convDir string, r statusProfileRow) (string, error) {
	if r.Conversation != "" {
		return r.Conversation, nil
	}
	if r.ConversationID != "" {
		return r.ConversationID, nil
	}
	fields := strings.Fields(r.Command)
	for i, f := range fields {
		if f == "--conversation" && i+1 < len(fields) {
			return fields[i+1], nil
		}
		if id, ok := strings.CutPrefix(f, "--conversation="); ok && id != "" {
			return id, nil
		}
	}

	out, listErr := doneRun(".", "agy", "conversations", "list", "--limit", "0", "--sort", "age")
	if listErr != nil {
		return "", fmt.Errorf("agy conversations list: %w", listErr)
	}
	var titleMatches []string
	for _, line := range strings.Split(out, "\n") {
		id, title, ok := parseAgyConvLine(line)
		if !ok {
			continue
		}
		if agyTitleMatches(title, taskID) {
			titleMatches = append(titleMatches, id)
		}
	}
	if best, ok := newestAgyConv(convDir, titleMatches); ok {
		return best, nil
	}
	return "", fmt.Errorf("no antigravity conversation titled for task %s", taskID)
}

func parseAgyConvLine(line string) (id, title string, ok bool) {
	fields := strings.Fields(line)
	if len(fields) < 6 {
		return "", "", false
	}
	id = fields[0]
	if id == "ID" || strings.ContainsAny(id, ":") || len(id) < 8 {
		return "", "", false
	}
	rest := line
	for i := 0; i < 6; i++ {
		idx := strings.Index(rest, fields[i])
		if idx < 0 {
			return "", "", false
		}
		rest = rest[idx+len(fields[i]):]
	}
	return id, strings.TrimSpace(rest), true
}

func agyActivityTime(convDir, convID string) (time.Time, error) {
	var newest time.Time
	found := false
	for _, ext := range []string{".db", ".db-wal"} {
		fi, err := os.Stat(filepath.Join(convDir, convID+ext))
		if err != nil {
			continue
		}
		if !found || fi.ModTime().After(newest) {
			newest = fi.ModTime()
			found = true
		}
	}
	if !found {
		return time.Time{}, fmt.Errorf("conversation %s db not found", convID)
	}
	return newest, nil
}

func sessionOutputTail(sess deckSession, maxLines int) string {
	out, err := doneRun(".", "agent-deck", deckArgs(sess.Profile, "session", "output", sess.ID)...)
	if err != nil {
		return fmt.Sprintf("unknown: %v", err)
	}
	if strings.TrimSpace(out) == "" {
		return "(empty)"
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

func branchCommits(mainDir string, mainErr error, base, branch string) string {
	switch {
	case base == "":
		return "unknown: brief has no Base commit"
	case branch == "":
		return "unknown: branch is unknown"
	case mainErr != nil:
		return fmt.Sprintf("unknown: %v", mainErr)
	}
	out, err := doneRun(mainDir, "git", "log", "--oneline", base+".."+branch)
	if err != nil {
		return fmt.Sprintf("unknown: %v", err)
	}
	if strings.TrimSpace(out) == "" {
		return "(none)"
	}
	return out
}

func treeDirty(tree string, treeErr error) string {
	if tree == "" {
		if treeErr != nil {
			return fmt.Sprintf("unknown: %v", treeErr)
		}
		return "unknown: tree is unknown"
	}
	if _, err := os.Stat(tree); err != nil {
		return fmt.Sprintf("unknown: %v", err)
	}
	out, err := doneRun(tree, "git", "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return fmt.Sprintf("unknown: %v", err)
	}
	if out == "" {
		return "clean"
	}
	lines := strings.Split(out, "\n")
	return fmt.Sprintf("dirty (%d)\n%s", len(lines), out)
}

func taskReportStatus(dir string) string {
	path := filepath.Join(dir, "report.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "missing"
	}
	if err != nil {
		return fmt.Sprintf("unknown: %v", err)
	}
	var r struct {
		Status string `json:"status"`
	}
	status := "unknown"
	if json.Unmarshal(data, &r) == nil && r.Status != "" {
		status = r.Status
	}
	var outBuf, errBuf bytes.Buffer
	code := runReport([]string{"check", dir}, &outBuf, &errBuf)
	if code == 0 {
		return fmt.Sprintf("status=%s, check=pass", status)
	}
	msg := strings.TrimSpace(outBuf.String())
	if msg == "" {
		msg = strings.TrimSpace(errBuf.String())
	}
	firstLine, _, _ := strings.Cut(msg, "\n")
	if firstLine == "" {
		return fmt.Sprintf("status=%s, check=fail", status)
	}
	return fmt.Sprintf("status=%s, check=fail (%s)", status, firstLine)
}

func listFixRounds(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Sprintf("unknown: %v", err)
	}
	type roundFile struct {
		n    int
		name string
	}
	var rounds []roundFile
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if m := fixRoundRe.FindStringSubmatch(e.Name()); m != nil {
			n, err := strconv.Atoi(m[1])
			if err == nil {
				rounds = append(rounds, roundFile{n: n, name: e.Name()})
			}
		}
	}
	if len(rounds) == 0 {
		return "none"
	}
	sort.Slice(rounds, func(i, j int) bool {
		if rounds[i].n != rounds[j].n {
			return rounds[i].n < rounds[j].n
		}
		return rounds[i].name < rounds[j].name
	})
	names := make([]string, len(rounds))
	for i, r := range rounds {
		names[i] = r.name
	}
	return strings.Join(names, ", ")
}

func sessionContext(sess deckSession, meta statusProfileRow, rowErr error) string {
	if rowErr != nil {
		return fmt.Sprintf("unknown: %v", rowErr)
	}
	if meta.Tool == "antigravity" {
		return "n/a"
	}
	if meta.Tool != "claude" && sess.Claude == "" {
		if meta.Tool != "" {
			return fmt.Sprintf("unknown: unsupported tool %s", meta.Tool)
		}
		return "unknown: tool is unknown"
	}
	trPath := meta.TranscriptPath
	if trPath == "" && sess.Claude != "" {
		home, _ := os.UserHomeDir()
		if home != "" {
			matches, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", sess.Claude+".jsonl"))
			if len(matches) > 0 {
				trPath = matches[0]
			}
		}
	}
	if trPath == "" {
		return "unknown: transcript path is unknown"
	}
	usage, found, err := lastAssistantUsage(trPath)
	if err != nil {
		return fmt.Sprintf("unknown: %v", err)
	}
	if !found {
		return "unknown: no assistant usage in transcript"
	}
	total := usage.Input + usage.CacheRead + usage.CacheWrite
	return fmt.Sprintf("%d (input=%d cache_read=%d cache_write=%d)", total, usage.Input, usage.CacheRead, usage.CacheWrite)
}

func lastAssistantUsage(path string) (assistantUsage, bool, error) {
	var last assistantUsage
	found := false
	buf := make([]byte, 1<<20)
	err := eachLine(path, buf, func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"assistant"`)) || !bytes.Contains(line, []byte(`"usage"`)) {
			return true
		}
		var row struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				Model string          `json:"model"`
				Usage *assistantUsage `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &row) != nil || row.Type != "assistant" || row.IsSidechain || row.Message.Usage == nil || row.Message.Model == "<synthetic>" {
			return true
		}
		last = *row.Message.Usage
		found = true
		return true
	})
	return last, found, err
}

func writeStatusOutput(w io.Writer, v statusView) {
	printField := func(label, val string) {
		if strings.Contains(val, "\n") {
			fmt.Fprintf(w, "%s:\n", label)
			for _, line := range strings.Split(val, "\n") {
				fmt.Fprintf(w, "  %s\n", line)
			}
			return
		}
		fmt.Fprintf(w, "%s: %s\n", label, val)
	}
	printField("session", v.session)
	printField("state", v.state)
	printField("output", v.output)
	printField("commits", v.commits)
	printField("dirty", v.dirty)
	printField("report", v.report)
	printField("fix-rounds", v.fixRounds)
	printField("context", v.context)
}
