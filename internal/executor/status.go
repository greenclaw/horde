package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const statusUsage = "usage: horde status <task dir>"

var FixRoundRe = regexp.MustCompile(`^fix-round-([0-9]+)\.md$`)

type TaskStatusRecord struct {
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

func RunStatus(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, statusUsage)
		return 64
	}
	dir, err := report.ResolveTask(args[0])
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil { // the task id is the directory's name, not a link's
		dir = real
	}
	brief, err := report.ParseBrief(filepath.Join(dir, "brief.md"))
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}

	view := collectTaskStatus(dir, brief)
	writeStatusOutput(stdout, view)
	if view.agyLimitWarn != "" {
		fmt.Fprintln(stderr, "horde: warn:", view.agyLimitWarn)
	}
	if _, err := writeStatusRecord(dir, view); err != nil {
		fmt.Fprintln(stderr, "horde: status.json not written:", err)
	}
	return 0
}

// writeStatusRecord saves what the view saw as status.json and returns the time it is stamped with.
func writeStatusRecord(dir string, view statusView) (string, error) {
	rec := TaskStatusRecord{
		At:            time.Now().UTC().Format(time.RFC3339),
		Head:          view.head,
		ExecutorState: view.executorState,
		Branch:        view.branch,
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return "", err
	}
	return rec.At, repo.WriteAtomic(filepath.Join(dir, "status.json"), append(data, '\n'))
}

type statusView struct {
	session       string
	state         string
	agyLimit      string
	agyLimitWarn  string
	executorState string
	output        string
	commits       string
	dirty         string
	report        string
	fixRounds     string
	reviews       string
	context       string
	head          string
	branch        string

	// Not printed: what `horde send` acts on.
	tree    string
	sess    deck.DeckSession
	row     StatusProfileRow
	sessErr error // why the session was not found; nil when sess and row are set
}

func collectTaskStatus(dir string, brief report.BriefInfo) statusView {
	id := filepath.Base(dir)
	v := statusView{
		executorState: "unknown",
	}

	var sc report.StopCheck
	var tree string
	var treeErr error
	scData, scErr := os.ReadFile(filepath.Join(dir, "stop-check.json"))
	byBranch := errors.Is(scErr, os.ErrNotExist)
	var gaveUpErr error // why it is unknown whether the stop hook gave up
	if scErr == nil {
		if err := json.Unmarshal(scData, &sc); err != nil {
			sc = report.StopCheck{} // its tree, session and give-up are all unknown
			gaveUpErr = err
		}
		if !filepath.IsAbs(sc.Tree) {
			treeErr = errors.New("stop-check.json names no executor tree")
		} else {
			tree = sc.Tree
		}
	} else if !byBranch {
		treeErr, gaveUpErr = scErr, scErr
	}

	common, mainErr := repo.CommonDirBy(func(args ...string) (string, error) { return repo.DoneRun(".", "git", args...) }, dir)
	mainDir := ""
	var wts []deck.WorktreeEntry
	var wtErr error
	if mainErr == nil {
		mainDir = filepath.Dir(common)
		wts, wtErr = deck.ListWorktrees(mainDir)
	}

	if tree == "" && treeErr == nil {
		switch {
		case mainErr != nil:
			treeErr = mainErr
		case wtErr != nil:
			treeErr = wtErr
		default:
			wt, err := deck.WorktreeByTask(wts, id)
			if err != nil {
				treeErr = err
			} else {
				tree = wt.Path
				v.branch = wt.Branch
			}
		}
	} else if tree != "" && wtErr == nil {
		for _, wt := range wts {
			if repo.SamePath(wt.Path, tree) {
				v.branch = wt.Branch
				break
			}
		}
	}
	if v.branch == "" && tree != "" {
		if b, err := repo.DoneRun(tree, "git", "rev-parse", "--abbrev-ref", "HEAD"); err == nil && b != "" && b != "HEAD" {
			v.branch = b
		}
	}

	v.head = "unknown"
	if mainDir != "" && v.branch != "" {
		if h, err := repo.DoneRun(mainDir, "git", "rev-parse", "refs/heads/"+v.branch); err == nil {
			v.head = h
		}
	} else if tree != "" {
		if h, err := repo.DoneRun(tree, "git", "rev-parse", "HEAD"); err == nil {
			v.head = h
		}
	}

	var sess deck.DeckSession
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
		if rowErr == nil {
			row = deck.SettleError(row, func() (StatusProfileRow, error) { return readStatusProfileRow(sess) })
		}
		v.sess, v.row, sessErr = sess, row, rowErr
		if row.Path == "" {
			row.Path = tree
		}
		v.state, v.executorState = sessionState(id, row, rowErr)
		if rowErr == nil && row.Tool == "antigravity" {
			v.agyLimit, v.agyLimitWarn = AntigravityLimitNote(row)
		}
		v.output = sessionOutputTail(sess, 20)
		v.context = sessionContext(sess, row, rowErr)
	}

	v.tree, v.sessErr = tree, sessErr
	v.commits = branchCommits(mainDir, mainErr, brief.Base, v.branch)
	v.dirty = treeDirty(tree, treeErr)
	v.report = taskReportStatus(dir, sc, gaveUpErr)
	v.fixRounds = listFixRounds(dir)
	v.reviews = listReviewTraces(dir)
	return v
}

type StatusProfileRow struct {
	deck.DeckRow
	Tool           string `json:"tool"`
	Model          string `json:"model"`
	Command        string `json:"command"`
	Conversation   string `json:"conversation"`
	ConversationID string `json:"conversation_id"`
	TranscriptPath string `json:"transcript_path"`
	Claude         string `json:"claude_session_id"`
	Path           string `json:"path"`
	CreatedAt      string `json:"created_at"`    // RFC 3339, when the session started
	Substate       string `json:"substate"`      // "interactive-menu": a prompt or dialog is open (horde watch)
	WaitingSince   string `json:"waiting_since"` // RFC 3339, when the current wait began
}

func readStatusProfileRow(sess deck.DeckSession) (StatusProfileRow, error) {
	out, err := deck.Run(".", deck.DeckArgs(sess.Profile, "list", "--json")...)
	if err != nil {
		return StatusProfileRow{}, err
	}
	var rows []StatusProfileRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return StatusProfileRow{}, err
	}
	for _, r := range rows {
		if r.ID == sess.ID {
			return r, nil
		}
	}
	return StatusProfileRow{}, errors.New("session not listed in profile")
}

func sessionState(taskID string, r StatusProfileRow, rowErr error) (display, record string) {
	if rowErr != nil {
		return fmt.Sprintf("unknown: %v", rowErr), "unknown"
	}
	if r.StatusSource == "live" {
		if r.Tool == "antigravity" && r.Status != "stopped" && r.Status != "error" {
			return antigravityState(taskID, r)
		}
		return r.Status, r.Status
	}
	alive, err := deck.TmuxHasSession(r.TmuxSession)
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

func executorSessionForTree(tree, branch, claude, id string, byBranch bool) (deck.DeckSession, error) {
	treeDesc := fmt.Sprintf("the recorded tree %s", tree)
	if byBranch && branch != "" {
		treeDesc = fmt.Sprintf("the tree on branch %s", branch)
	}
	return deck.ExecutorSession(tree, claude, id, byBranch, treeDesc)
}

// TaskExecutorLookup finds a task's executor session the same way horde status does.
// Returns (sess, found, err): found=false with err=nil means no worktree or no session uses it.
func TaskExecutorLookup(id string, sc report.StopCheck, hasSC bool, wts []deck.WorktreeEntry) (deck.DeckSession, bool, error) {
	var tree, branch string
	byBranch := !hasSC
	if hasSC {
		if !filepath.IsAbs(sc.Tree) {
			return deck.DeckSession{}, false, errors.New("stop-check.json names no executor tree")
		}
		tree = sc.Tree
	} else {
		wt, err := deck.WorktreeByTask(wts, id)
		if err != nil {
			if strings.Contains(err.Error(), "multiple worktrees") {
				return deck.DeckSession{}, false, err
			}
			return deck.DeckSession{}, false, nil
		}
		tree, branch, byBranch = wt.Path, wt.Branch, true
	}
	sess, err := executorSessionForTree(tree, branch, sc.Session, id, byBranch)
	if err != nil {
		return deck.DeckSession{}, false, err
	}
	if sess.ID == "" {
		return deck.DeckSession{}, false, nil
	}
	return sess, true, nil
}

// agyLookup is the conversation found for a task and what the caller should say about how: note is
// shown in the state, WsErr is set when the workspace route failed (the title route answered).
type agyLookup struct {
	id    string
	note  string
	WsErr error
}

func AntigravityActivityNote(taskID string, r StatusProfileRow) (time.Time, agyLookup, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return time.Time{}, agyLookup{}, errors.New("home directory is unknown")
	}
	convDir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	lk, err := findAgyConversation(taskID, convDir, r)
	if err != nil {
		return time.Time{}, agyLookup{}, err
	}
	t, err := agyActivityTime(convDir, lk.id)
	return t, lk, err
}

// agyWorkingWindow is how long after a conversation db/wal write Antigravity counts as working in horde status
// (and how long after a ring horde send waits before trusting that working means activity after the ring).
var agyWorkingWindow = 2 * time.Minute

func antigravityState(taskID string, r StatusProfileRow) (display, record string) {
	mtime, lk, err := AntigravityActivityNote(taskID, r)
	if err != nil {
		return fmt.Sprintf("unknown: %v", err), "unknown"
	}
	age := time.Since(mtime)
	if age < 0 {
		age = 0
	}
	state := "idle"
	if age <= agyWorkingWindow {
		state = "working"
	}
	return fmt.Sprintf("%s (activity %s, %s ago%s)", state, mtime.Format(time.RFC3339), age.Round(time.Second), lk.note), state
}

// agyTitleMatches: the task id as a whole token, so PARSER-12 does not match PARSER-123.
func agyTitleMatches(title, taskID string) bool {
	isTok := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_'
	}
	for from := 0; from < len(title); {
		i := strings.Index(title[from:], taskID)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(taskID)
		before, _ := utf8.DecodeLastRuneInString(title[:i])
		after, _ := utf8.DecodeRuneInString(title[end:])
		if (i == 0 || !isTok(before)) && (end == len(title) || !isTok(after)) {
			return true
		}
		from = i + 1
	}
	return false
}

type agyConv struct{ id, title string }

// agyWorkspaceConvs lists top-level conversations whose recorded workspace is tree, read from
// conversation_summaries.db (next to the conversations dir) through the sqlite3 CLI. The live
// database is WAL-mode and agy owns it, so a snapshot (db + wal) is queried in a temp dir: nothing
// is written next to agy's files, and no -shm is needed there. The two copies are not atomic: a
// checkpoint between them gives an error here, and the caller falls back to the title with a note.
func agyWorkspaceConvs(convDir, tree string) ([]agyConv, error) {
	return agyWorkspaceConvsRead(convDir, tree, false)
}

func agyWorkspaceConvsRead(convDir, tree string, strict bool) ([]agyConv, error) {
	src := filepath.Join(filepath.Dir(convDir), "conversation_summaries.db")
	tmp, err := os.MkdirTemp("", "horde-agy-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(src + suffix)
		if err != nil {
			if suffix != "" && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("conversation_summaries.db: %w", err)
		}
		if err := os.WriteFile(filepath.Join(tmp, "s.db"+suffix), data, 0o600); err != nil {
			return nil, err
		}
	}
	out, err := repo.DoneRun(".", "sqlite3", "-json", filepath.Join(tmp, "s.db"),
		"select conversation_id, title, workspace_uris from conversation_summaries where nesting_depth = 0")
	if err != nil {
		return nil, fmt.Errorf("conversation_summaries.db: %w", err)
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil
	}
	var rows []struct {
		ID    string `json:"conversation_id"`
		Title string `json:"title"`
		URIs  string `json:"workspace_uris"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("conversation_summaries.db: unexpected sqlite3 output: %w", err)
	}
	var found []agyConv
	parsed := 0
	var skipped []string
	for _, row := range rows {
		if row.ID != "" && strings.TrimSpace(row.URIs) == "" { // ordinary agy row with no workspace
			parsed++
			continue
		}
		var list []string
		if row.ID == "" || json.Unmarshal([]byte(row.URIs), &list) != nil {
			id := row.ID
			if id == "" {
				id = "<empty id>"
			}
			skipped = append(skipped, id)
			continue
		}
		parsed++
		for _, raw := range list {
			u, err := url.Parse(raw)
			if err != nil {
				skipped = append(skipped, row.ID)
				continue
			}
			if u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") {
				continue
			}
			if repo.SamePath(u.Path, tree) {
				found = append(found, agyConv{row.ID, row.Title})
				break
			}
		}
	}
	if len(rows) > 0 && parsed == 0 {
		return nil, fmt.Errorf("conversation_summaries.db: %d rows, none with readable workspace_uris (format changed?)", len(rows))
	}
	if strict && len(skipped) > 0 {
		return found, fmt.Errorf("conversation_summaries.db: %d row(s) or URI(s) cannot be read (%s; format changed?)", len(skipped), strings.Join(skipped, ", "))
	}
	return found, nil
}

// newestAgyConv: the candidate with the newest activity. An empty list is ("", nil); candidates that
// all fail to give an activity time are an error naming the last failure.
func newestAgyConv(convDir string, ids []string) (string, error) {
	bestID := ""
	var bestTime time.Time
	var lastErr error
	for _, id := range ids {
		mt, err := agyActivityTime(convDir, id)
		if err != nil {
			lastErr = err
			continue
		}
		if bestID == "" || mt.After(bestTime) {
			bestID, bestTime = id, mt
		}
	}
	if bestID == "" && lastErr != nil {
		return "", fmt.Errorf("no activity time for %d conversations, last: %w", len(ids), lastErr)
	}
	return bestID, nil
}

func findAgyConversation(taskID, convDir string, r StatusProfileRow) (agyLookup, error) {
	if r.Conversation != "" {
		return agyLookup{id: r.Conversation}, nil
	}
	if r.ConversationID != "" {
		return agyLookup{id: r.ConversationID}, nil
	}
	fields := strings.Fields(r.Command)
	for i, f := range fields {
		if f == "--conversation" && i+1 < len(fields) {
			return agyLookup{id: fields[i+1]}, nil
		}
		if id, ok := strings.CutPrefix(f, "--conversation="); ok && id != "" {
			return agyLookup{id: id}, nil
		}
	}

	// Workspace route: among the tree's conversations, those titled for the task win (newest of them);
	// reviewers and other agy sessions in the same tree are untitled or titled otherwise.
	var wsErr error
	if r.Path != "" {
		var ws []agyConv
		if ws, wsErr = agyWorkspaceConvs(convDir, r.Path); wsErr == nil && len(ws) > 0 {
			var titled, all []string
			for _, c := range ws {
				all = append(all, c.id)
				if agyTitleMatches(c.title, taskID) {
					titled = append(titled, c.id)
				}
			}
			ids, note := titled, ""
			if len(titled) == 0 {
				ids = all
				note = fmt.Sprintf("; %d conversations in this workspace, none titled for %s; newest taken", len(all), taskID)
			}
			best, err := newestAgyConv(convDir, ids)
			if err == nil && best != "" {
				return agyLookup{id: best, note: note}, nil
			}
			wsErr = err
		}
	}

	out, listErr := repo.DoneRun(".", "agy", "conversations", "list", "--limit", "0", "--sort", "age")
	if listErr != nil {
		if wsErr != nil {
			return agyLookup{}, fmt.Errorf("agy conversations list: %w; workspace lookup also failed: %v", listErr, wsErr)
		}
		return agyLookup{}, fmt.Errorf("agy conversations list: %w", listErr)
	}
	var titleMatches []string
	for _, line := range strings.Split(out, "\n") {
		id, title, ok := parseAgyConvLine(line)
		if ok && agyTitleMatches(title, taskID) {
			titleMatches = append(titleMatches, id)
		}
	}
	best, err := newestAgyConv(convDir, titleMatches)
	if err != nil {
		wsErr = errors.Join(wsErr, err)
	} else if best != "" {
		lk := agyLookup{id: best, WsErr: wsErr}
		if wsErr != nil {
			lk.note = fmt.Sprintf("; workspace lookup failed (%v), matched by title", wsErr)
		}
		return lk, nil
	}
	if wsErr != nil {
		return agyLookup{}, fmt.Errorf("no antigravity conversation titled for task %s (%v)", taskID, wsErr)
	}
	return agyLookup{}, fmt.Errorf("no antigravity conversation titled for task %s", taskID)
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

// AgyLaunchProofLimit and agyLaunchProofEvery: how long and how often agy's records are read for the launch line.
var (
	AgyLaunchProofLimit = 60 * time.Second
	agyLaunchProofEvery = time.Second
)

// agySessionStart returns the current session's start time from launch.json (when it matches sessionID) or createdAt.
// An unreadable or unparseable launch.json returns an error so the caller does not guess across sessions.
func agySessionStart(dir, sessionID, createdAt string) (time.Time, error) {
	data, err := os.ReadFile(filepath.Join(dir, "launch.json"))
	if err == nil {
		var rec struct {
			Session string `json:"session"`
			TS      string `json:"ts"`
		}
		if jerr := json.Unmarshal(data, &rec); jerr != nil {
			return time.Time{}, fmt.Errorf("launch.json cannot be read: %w", jerr)
		}
		if rec.Session == "" || sessionID == "" || rec.Session == sessionID {
			if rec.TS == "" {
				return time.Time{}, nil
			}
			ts, perr := time.Parse(time.RFC3339Nano, rec.TS)
			if perr != nil {
				return time.Time{}, fmt.Errorf("launch.json has an unreadable ts: %w", perr)
			}
			return ts, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return time.Time{}, fmt.Errorf("launch.json cannot be read: %w", err)
	}
	if createdAt != "" {
		if ts, perr := time.Parse(time.RFC3339Nano, createdAt); perr == nil {
			return ts, nil
		}
	}
	return time.Time{}, nil
}

// unprovenAgyLaunchSince returns a cutoff time when sends.jsonl already holds an unproven submitted or uncertain row
// for file belonging to the current session, the zero time when it holds none, or an error when launch.json,
// sends.jsonl, or (when no matching row carries a readable timestamp) file cannot be read. Rows from another session
// (by Session ID or recorded before sessionStart) are skipped, and file's mtime is used only when no matching row has
// a readable timestamp; the returned cutoff is never before sessionStart.
func unprovenAgyLaunchSince(dir, file, sessionID, createdAt string) (time.Time, error) {
	data, err := os.ReadFile(filepath.Join(dir, "sends.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("sends.jsonl cannot be read: %w", err)
	}
	var candidates []SendRow
	for i, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var r SendRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return time.Time{}, fmt.Errorf("sends.jsonl line %d cannot be read: %w", i+1, err)
		}
		if (r.Kind != "" && r.Kind != "message") || r.File == "" || !repo.SamePath(r.File, file) || r.Proven() {
			continue
		}
		if r.Session != "" && sessionID != "" && r.Session != sessionID {
			continue
		}
		if !strings.HasPrefix(r.Result, "not proven: submitted") && !strings.HasPrefix(r.Result, "not proven: uncertain") &&
			!strings.HasPrefix(r.Result, "submitted") && !strings.HasPrefix(r.Result, "uncertain") {
			continue
		}
		candidates = append(candidates, r)
	}
	if len(candidates) == 0 {
		return time.Time{}, nil
	}
	sessionStart, err := agySessionStart(dir, sessionID, createdAt)
	if err != nil {
		return time.Time{}, err
	}
	found := false
	var since time.Time
	attemptSpan := deck.AgyTiming.Lock + deck.AgyTiming.Wait + 2*deck.AgyTiming.Render + max(AgyLaunchProofLimit, 60*time.Second)
	for _, r := range candidates {
		attemptAt, perr := time.Parse(time.RFC3339Nano, r.At)
		if perr == nil {
			if !sessionStart.IsZero() && attemptAt.Before(sessionStart) {
				continue
			}
			found = true
			start := attemptAt.Add(-attemptSpan)
			if !sessionStart.IsZero() && start.Before(sessionStart) {
				start = sessionStart
			}
			if since.IsZero() || start.Before(since) {
				since = start
			}
		} else {
			found = true
		}
	}
	if !found {
		return time.Time{}, nil
	}
	if since.IsZero() {
		if fi, err := os.Stat(file); err == nil {
			since = fi.ModTime()
		} else if !sessionStart.IsZero() {
			since = sessionStart
		} else {
			return time.Time{}, fmt.Errorf("cannot stat %s: %w", file, err)
		}
	}
	since = since.Add(-time.Second).Truncate(time.Second)
	if !sessionStart.IsZero() {
		floor := sessionStart.Truncate(time.Second)
		if since.Before(floor) {
			since = floor
		}
	}
	return since, nil
}

// sendAgyLaunch types the launch line into an Antigravity session and proves it by agy's own record: a user message
// that holds the line, in a conversation of the session's tree, newer than anything noted there before the typing.
// When retrySince is non-zero (a prior attempt of launch.txt for this session was submitted or uncertain and not
// proven), it first checks agy's records strictly at or after retrySince and refuses to type if any record could not
// be read.
func sendAgyLaunch(s deck.DeckSession, msg string, retrySince time.Time) (result string, proven bool) {
	line := FoldLines(msg)
	started := time.Now().Truncate(time.Second) // agy records whole seconds
	if !retrySince.IsZero() {
		id, err := agyConvHoldingRead(s.Path, line, nil, retrySince, true)
		if id != "" {
			return "delivered: agy already recorded it in conversation " + id, true
		}
		if err != nil {
			return "failed: nothing typed, agy's records cannot all be read, so the earlier attempt cannot be checked: " + FoldLines(err.Error()), false
		}
	}
	seen, err := agyLastUserSteps(s.Path)
	if err != nil {
		return "failed: nothing typed, agy's conversations cannot be read, so nothing could prove the launch line: " + FoldLines(err.Error()), false
	}
	state, why := deck.SendAgy(s, line)
	if state == "failed" {
		return "failed: " + why, false
	}
	state = strings.TrimSuffix(state+": "+why, ": ") // an uncertain line may have arrived: the record says it
	for deadline := time.Now().Add(AgyLaunchProofLimit); ; time.Sleep(agyLaunchProofEvery) {
		id, err := agyConvHolding(s.Path, line, seen, started)
		if id != "" {
			return "delivered: agy recorded it in conversation " + id, true
		}
		if !time.Now().Before(deadline) {
			if err != nil { // the line may stand where horde could not read
				return fmt.Sprintf("not proven: %s, but agy's records cannot all be read, and no other shows the launch line after %s: %s", state, AgyLaunchProofLimit, FoldLines(err.Error())), false
			}
			return fmt.Sprintf("not proven: %s, but agy recorded no new user message with the launch line within %s", state, AgyLaunchProofLimit), false
		}
	}
}

// agyUserMsg is a user message of an agy transcript; step grows within a conversation.
type agyUserMsg struct {
	step int
	at   time.Time
	text string
}

// agyLastUserSteps: the last user message's step of every conversation of tree, -1 for one without any. No index yet
// (agy's first run) means no conversation; agyConvHolding, which reads after the typing, calls it an error.
func agyLastUserSteps(tree string) (map[string]int, error) {
	cli, convs, err := agyTreeConvs(tree)
	if err != nil {
		if _, serr := os.Stat(filepath.Join(cli, "conversation_summaries.db")); cli != "" && errors.Is(serr, os.ErrNotExist) {
			return map[string]int{}, nil
		}
		return nil, err
	}
	last := map[string]int{}
	for _, c := range convs {
		msgs, err := agyUserMsgs(cli, c.id)
		last[c.id] = -1
		if err != nil && len(msgs) == 0 { // its old messages would look new later: it proves nothing
			last[c.id] = math.MaxInt
		}
		for _, m := range msgs {
			last[c.id] = max(last[c.id], m.step)
		}
	}
	return last, nil
}

// agyConvHolding is the conversation of tree with a user message that holds line, is after the step seen names for it
// and not older than since. An unreadable conversation does not hide another one.
func agyConvHolding(tree, line string, seen map[string]int, since time.Time) (string, error) {
	return agyConvHoldingRead(tree, line, seen, since, false)
}

func agyConvHoldingRead(tree, line string, seen map[string]int, since time.Time, strict bool) (string, error) {
	cli, convs, err := agyTreeConvsRead(tree, strict)
	for _, c := range convs {
		msgs, merr := agyUserMsgsRead(cli, c.id, strict)
		if merr != nil {
			err = errors.Join(err, merr)
		}
		last, old := seen[c.id]
		for _, m := range msgs {
			if (!old || m.step > last) && !m.at.Before(since) && strings.Contains(FoldLines(m.text), line) {
				return c.id, nil
			}
		}
	}
	return "", err
}

// agyTreeConvs is agyWorkspaceConvs under the home directory's agy, whose directory is cli.
func agyTreeConvs(tree string) (cli string, convs []agyConv, err error) {
	return agyTreeConvsRead(tree, false)
}

func agyTreeConvsRead(tree string, strict bool) (cli string, convs []agyConv, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", nil, err
	}
	if tree == "" {
		return "", nil, errors.New("the session names no directory")
	}
	cli = filepath.Join(home, ".gemini", "antigravity-cli")
	convs, err = agyWorkspaceConvsRead(filepath.Join(cli, "conversations"), tree, strict)
	return cli, convs, err
}

var agyUserReqRe = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)

// agyUserMsgs reads the user messages of a conversation's transcript, which agy keeps in full and in a shortened form
// (the agy hook adapter reads them the same way). A conversation without a transcript has none.
// A user row it cannot read is an error beside the messages it can; the last line may be half written and is none.
func agyUserMsgs(cli, conv string) ([]agyUserMsg, error) {
	return agyUserMsgsRead(cli, conv, false)
}

func agyUserMsgsRead(cli, conv string, strict bool) ([]agyUserMsg, error) {
	logs := filepath.Join(cli, "brain", conv, ".system_generated", "logs")
	data, err := os.ReadFile(filepath.Join(logs, "transcript_full.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		data, err = os.ReadFile(filepath.Join(logs, "transcript.jsonl"))
	}
	if errors.Is(err, os.ErrNotExist) {
		if strict {
			return nil, fmt.Errorf("conversation %s: transcript file not found", conv)
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []agyUserMsg
	bad := 0
	lines := strings.Split(string(data), "\n")
	for i, l := range lines {
		var row struct {
			Step    int       `json:"step_index"`
			Type    string    `json:"type"`
			At      time.Time `json:"created_at"`
			Content string    `json:"content"`
		}
		if !strings.Contains(l, `"USER_INPUT"`) {
			continue
		}
		if err := json.Unmarshal([]byte(l), &row); err != nil || row.Type == "USER_INPUT" && row.At.IsZero() {
			if strict || i < len(lines)-1 {
				bad++
			}
			continue
		}
		if row.Type != "USER_INPUT" {
			continue
		}
		if m := agyUserReqRe.FindStringSubmatch(row.Content); m != nil {
			row.Content = m[1]
		}
		out = append(out, agyUserMsg{row.Step, row.At, row.Content})
	}
	if bad > 0 {
		return out, fmt.Errorf("conversation %s: %d of %d user messages cannot be read (format changed?)", conv, bad, bad+len(out))
	}
	return out, nil
}

const (
	agyLimitHint      = "a Gemini model id avoids third-party limits: horde model <task dir> <id>"
	agyLogStartGrace  = time.Minute
	agyFallbackWindow = 6 * time.Hour
	agyLimitMaxRunes  = 300
)

var (
	agyMaxLogFiles   = 200
	agyLogFileDateRe = regexp.MustCompile(`^cli-(\d{4})(\d{2})(\d{2})_(\d{2})(\d{2})(\d{2})`)
	agyGlogTSRe      = regexp.MustCompile(`^[IWEF](\d{2})(\d{2}) (\d{2}):(\d{2}):(\d{2})(?:\.\d+)?\s+`)
	agyResetsInRe    = regexp.MustCompile(`(?i)\bresets?\s+in\s+([0-9]+(?:\.[0-9]+)?[hms](?:\s*[0-9]+(?:\.[0-9]+)?[ms])*)`)
	agyResetsAtRe    = regexp.MustCompile(`(?i)\bresets?\s+at\s+(\S+)`)
)

type agyLimitHit struct {
	msg       string
	at        time.Time
	fileMtime time.Time
	resetsIn  time.Duration
	resetsAt  string
}

// AntigravityLimitNote reads ~/.gemini/antigravity-cli/log (read-only) for the newest active
// RESOURCE_EXHAUSTED / usage-limit line written since the session started. A missing or unreadable
// log directory returns one warn line and never fails the caller. Logs are matched by time window
// and workspace path; when a log cannot be attributed to this workspace, the note says
// "an agy session on this machine hit ...".
func AntigravityLimitNote(r StatusProfileRow) (note, warn string) {
	note, warn, _ = antigravityLimitCheck(r)
	return note, warn
}

// antigravityLimitCheck is AntigravityLimitNote with unreadable set when home is unknown, the log dir cannot be read,
// or any log entry could not be read (the skipped-older-logs cap warning alone leaves unreadable false).
func antigravityLimitCheck(r StatusProfileRow) (note, warn string, unreadable bool) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", "antigravity log check skipped: home directory is unknown", true
	}
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
	var since time.Time
	var warnParts []string
	if r.CreatedAt != "" {
		t, err := time.Parse(time.RFC3339Nano, r.CreatedAt)
		if err != nil {
			warnParts = append(warnParts, fmt.Sprintf("antigravity created_at %q: %v", r.CreatedAt, err))
		} else {
			since = t.Add(-agyLogStartGrace)
		}
	}
	if since.IsZero() {
		since = time.Now().Add(-agyFallbackWindow)
	}
	note, dirWarn, unreadable := antigravityLimitFromDir(logDir, r.Path, since)
	if dirWarn != "" {
		warnParts = append(warnParts, dirWarn)
	}
	return note, strings.Join(warnParts, "; "), unreadable
}

func antigravityLimitFromDir(logDir, tree string, since time.Time) (note, warn string, unreadable bool) {
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return "", fmt.Sprintf("antigravity log dir %s: %v", logDir, err), true
	}
	type logCand struct {
		name    string
		path    string
		modTime time.Time
	}
	var cands []logCand
	var firstErr error
	errCount := 0
	recordErr := func(err error) {
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return
		}
		if firstErr == nil {
			firstErr = err
		}
		errCount++
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			recordErr(err)
			continue
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		if !since.IsZero() && fi.ModTime().Before(since) {
			continue
		}
		cands = append(cands, logCand{name: e.Name(), path: filepath.Join(logDir, e.Name()), modTime: fi.ModTime()})
	}
	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].modTime.Equal(cands[j].modTime) {
			return cands[i].modTime.After(cands[j].modTime)
		}
		return cands[i].name > cands[j].name
	})
	skipped := 0
	if len(cands) > agyMaxLogFiles {
		skipped = len(cands) - agyMaxLogFiles
		cands = cands[:agyMaxLogFiles]
	}

	type wsGenLog struct {
		start   time.Time
		lastGen time.Time
	}
	buf := make([]byte, 64<<10)
	matchedWorkspace := false
	var wsHit, anyHit *agyLimitHit
	var wsGens []wsGenLog
	for _, c := range cands {
		workspaces, hit, logStart, lastGen, err := scanAgyLimitLog(c.path, c.name, c.modTime, since, buf)
		if err != nil {
			recordErr(err)
			continue
		}
		wsMatches := false
		if tree != "" {
			for _, ws := range workspaces {
				if repo.SamePath(ws, tree) {
					wsMatches = true
					break
				}
			}
		}
		if wsMatches {
			matchedWorkspace = true
			if !logStart.IsZero() && !lastGen.IsZero() {
				wsGens = append(wsGens, wsGenLog{start: logStart, lastGen: lastGen})
			}
			if hit != nil && agyHitNewer(hit, wsHit) {
				wsHit = hit
			}
			continue
		}
		if tree != "" && len(workspaces) > 0 {
			continue
		}
		if hit != nil && agyHitNewer(hit, anyHit) {
			anyHit = hit
		}
	}
	// Clear across logs only from a restarted session (a log started after the hit) so an older or
	// parallel Gemini session sharing the worktree (e.g. a reviewer) cannot mask an executor's 429.
	if wsHit != nil && !wsHit.at.IsZero() {
		for _, g := range wsGens {
			if g.start.After(wsHit.at) && g.lastGen.Sub(wsHit.at) >= 5*time.Second {
				wsHit = nil
				break
			}
		}
	}
	var warnParts []string
	if skipped > 0 {
		warnParts = append(warnParts, fmt.Sprintf("antigravity log dir %s: skipped %d older log(s) beyond %d-file cap", logDir, skipped, agyMaxLogFiles))
	}
	if firstErr != nil {
		unreadable = true
		if errCount > 1 {
			warnParts = append(warnParts, fmt.Sprintf("antigravity log dir %s: %d unreadable entries (first: %v)", logDir, errCount, firstErr))
		} else {
			warnParts = append(warnParts, fmt.Sprintf("antigravity log dir %s: %v", logDir, firstErr))
		}
	}
	warn = strings.Join(warnParts, "; ")
	if wsHit != nil {
		return formatAgyLimitHit(wsHit, false), warn, unreadable
	}
	if !matchedWorkspace && anyHit != nil {
		return formatAgyLimitHit(anyHit, true), warn, unreadable
	}
	return "", warn, unreadable
}

func scanAgyLimitLog(path, name string, modTime, since time.Time, buf []byte) ([]string, *agyLimitHit, time.Time, time.Time, error) {
	fileYear, fileMonth := 0, 0
	var logStart time.Time
	if m := agyLogFileDateRe.FindStringSubmatch(name); m != nil {
		fileYear, _ = strconv.Atoi(m[1])
		fileMonth, _ = strconv.Atoi(m[2])
		fileDay, _ := strconv.Atoi(m[3])
		fileHr, _ := strconv.Atoi(m[4])
		fileMin, _ := strconv.Atoi(m[5])
		fileSec, _ := strconv.Atoi(m[6])
		if fileMonth >= 1 && fileMonth <= 12 && fileDay >= 1 && fileDay <= 31 && fileHr <= 23 && fileMin <= 59 && fileSec <= 59 {
			logStart = time.Date(fileYear, time.Month(fileMonth), fileDay, fileHr, fileMin, fileSec, 0, time.Local)
		}
	}
	var workspaces []string
	var hit *agyLimitHit
	var lastGen time.Time
	sawInputAfterHit := false
	err := repo.EachLine(path, buf, func(raw []byte) bool {
		if logStart.IsZero() && len(raw) >= 14 {
			if t := parseAgyLogTime(string(raw), fileYear, fileMonth, modTime); !t.IsZero() {
				logStart = t
			}
		}
		if bytes.Contains(raw, []byte("workspaceDirs=[")) || bytes.Contains(raw, []byte("Initializing CLI store manager for workspace ")) {
			workspaces = append(workspaces, parseAgyWorkspaces(string(raw))...)
		}
		if bytes.Contains(raw, []byte("HandleUserInput called with text:")) {
			if hit != nil {
				sawInputAfterHit = true
			}
			return true
		}
		if bytes.Contains(raw, []byte("streamGenerateContent")) && bytes.Contains(raw, []byte("ResponseID:")) {
			lt := parseAgyLogTime(string(raw), fileYear, fileMonth, modTime)
			if lt.After(lastGen) {
				lastGen = lt
			}
			if hit != nil && (sawInputAfterHit || hit.at.IsZero() || lt.IsZero() || lt.Sub(hit.at) >= 5*time.Second) {
				hit = nil
				sawInputAfterHit = false
			}
			return true
		}
		if !isAgyLimitLine(raw) {
			return true
		}
		line := string(raw)
		at := parseAgyLogTime(line, fileYear, fileMonth, modTime)
		if !since.IsZero() && !at.IsZero() && at.Before(since) {
			return true
		}
		msg, dur, resetsAt := parseAgyLimitLine(line)
		if msg == "" {
			return true
		}
		hit = &agyLimitHit{msg: msg, at: at, fileMtime: modTime, resetsIn: dur, resetsAt: resetsAt}
		sawInputAfterHit = false
		return true
	})
	return workspaces, hit, logStart, lastGen, err
}

func parseAgyWorkspaces(line string) []string {
	if _, after, ok := strings.Cut(line, "Initializing CLI store manager for workspace "); ok {
		if ws := strings.TrimSpace(after); ws != "" {
			return []string{ws}
		}
	}
	if _, after, ok := strings.Cut(line, "workspaceDirs=["); ok {
		if inner, _, ok := strings.Cut(after, "]"); ok {
			inner = strings.TrimSpace(inner)
			if inner == "" {
				return nil
			}
			out := []string{inner}
			if strings.Contains(inner, " /") {
				parts := strings.Split(inner, " /")
				for i, p := range parts {
					if i > 0 {
						p = "/" + p
					}
					if p = strings.TrimSpace(p); p != "" && p != inner {
						out = append(out, p)
					}
				}
			}
			return out
		}
	}
	return nil
}

func isGlogErrorOrWarn(raw []byte) bool {
	return len(raw) >= 5 && (raw[0] == 'E' || raw[0] == 'W') &&
		raw[1] >= '0' && raw[1] <= '9' && raw[2] >= '0' && raw[2] <= '9' &&
		raw[3] >= '0' && raw[3] <= '9' && raw[4] >= '0' && raw[4] <= '9'
}

func isAgyLimitLine(raw []byte) bool {
	if bytes.Contains(raw, []byte("RESOURCE_EXHAUSTED")) || bytes.Contains(raw, []byte("ResourceExhausted")) {
		return true
	}
	lower := strings.ToLower(string(raw))
	if !strings.Contains(lower, "usage limit") && !strings.Contains(lower, "quota reached") {
		return false
	}
	return isGlogErrorOrWarn(raw) || bytes.Contains(raw, []byte("errorreport.go")) ||
		strings.Contains(lower, "http 429") || strings.Contains(lower, "code 429") || strings.Contains(lower, "status 429")
}

func parseAgyLogTime(line string, fileYear, fileMonth int, modTime time.Time) time.Time {
	m := agyGlogTSRe.FindStringSubmatch(line)
	if m == nil {
		return time.Time{}
	}
	mon, _ := strconv.Atoi(m[1])
	day, _ := strconv.Atoi(m[2])
	hr, _ := strconv.Atoi(m[3])
	min, _ := strconv.Atoi(m[4])
	sec, _ := strconv.Atoi(m[5])
	if mon < 1 || mon > 12 || day < 1 || day > 31 || hr > 23 || min > 59 || sec > 59 {
		return time.Time{}
	}
	if fileYear > 0 {
		year := fileYear
		if fileMonth > 0 && mon < fileMonth {
			year++
		}
		return time.Date(year, time.Month(mon), day, hr, min, sec, 0, time.Local)
	}
	year := modTime.Year()
	t := time.Date(year, time.Month(mon), day, hr, min, sec, 0, time.Local)
	if t.After(modTime.Add(24 * time.Hour)) {
		t = time.Date(year-1, time.Month(mon), day, hr, min, sec, 0, time.Local)
	}
	return t
}

func parseAgyLimitLine(line string) (msg string, dur time.Duration, resetsAt string) {
	body := line
	if idx := strings.Index(line, "RESOURCE_EXHAUSTED"); idx >= 0 {
		body = line[idx:]
	} else if _, after, ok := strings.Cut(line, "] "); ok {
		body = after
	}
	body = strings.TrimSpace(repo.CollapseSpace(body))
	if m := agyResetsInRe.FindStringSubmatch(body); m != nil {
		rawDur := strings.ReplaceAll(m[1], " ", "")
		if d, err := time.ParseDuration(rawDur); err == nil && d > 0 {
			dur = d
		}
	} else if m := agyResetsAtRe.FindStringSubmatch(body); m != nil {
		resetsAt = strings.TrimRight(m[1], ".,;)")
	}
	if utf8.RuneCountInString(body) > agyLimitMaxRunes {
		body = repo.FirstRunes(body, agyLimitMaxRunes) + "..."
	}
	return body, dur, resetsAt
}

func agyHitNewer(a, b *agyLimitHit) bool {
	if b == nil {
		return true
	}
	ta, tb := a.at, b.at
	if ta.IsZero() {
		ta = a.fileMtime
	}
	if tb.IsZero() {
		tb = b.fileMtime
	}
	return ta.After(tb)
}

func formatAgyLimitHit(h *agyLimitHit, ambiguous bool) string {
	var meta []string
	if !h.at.IsZero() {
		meta = append(meta, "at "+h.at.Format(time.RFC3339))
		if h.resetsIn > 0 {
			meta = append(meta, "resets "+h.at.Add(h.resetsIn).Format(time.RFC3339))
		}
	} else if h.resetsIn > 0 && !strings.Contains(strings.ToLower(h.msg), "resets in") {
		meta = append(meta, "resets in "+h.resetsIn.String())
	}
	if h.resetsIn == 0 && h.resetsAt != "" {
		meta = append(meta, "resets "+h.resetsAt)
	}
	thirdParty := strings.Contains(strings.ToLower(h.msg), "third-party")
	var detail string
	switch {
	case len(meta) > 0 && thirdParty:
		detail = strings.Join(meta, ", ") + "; " + agyLimitHint
	case len(meta) > 0:
		detail = strings.Join(meta, ", ")
	case thirdParty:
		detail = agyLimitHint
	}
	prefix := ""
	if ambiguous {
		prefix = "an agy session on this machine hit "
	}
	if detail == "" {
		return prefix + h.msg
	}
	return fmt.Sprintf("%s%s (%s)", prefix, h.msg, detail)
}

func sessionOutputTail(sess deck.DeckSession, maxLines int) string {
	out, err := deck.Run(".", deck.DeckArgs(sess.Profile, "session", "output", sess.ID)...)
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
	out, err := repo.DoneRun(mainDir, "git", "log", "--oneline", base+".."+branch)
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
	out, err := repo.DoneRun(tree, "git", "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return fmt.Sprintf("unknown: %v", err)
	}
	if out == "" {
		return "clean"
	}
	lines := strings.Split(out, "\n")
	return fmt.Sprintf("dirty (%d)\n%s", len(lines), out)
}

// taskReportStatus is the report's status and whether its form is valid, or that the stop hook gave up on it. With gaveUpErr
// (a stop check that cannot be read) the give-up is unknown, so a valid form is no pass.
func taskReportStatus(dir string, sc report.StopCheck, gaveUpErr error) string {
	data, err := os.ReadFile(filepath.Join(dir, "report.json"))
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
	if sc.GaveUp {
		why := ""
		if len(sc.Problems) > 0 {
			why = ": " + report.FirstLine(sc.Problems[0])
		}
		return fmt.Sprintf("status=%s, check=fail (stop hook gave up%s)", status, why)
	}
	if problems := report.ReportProblems(dir); len(problems) > 0 {
		return fmt.Sprintf("status=%s, check=fail (%s)", status, report.FirstLine(problems[0]))
	}
	if gaveUpErr != nil {
		var pe *os.PathError
		if errors.As(gaveUpErr, &pe) {
			gaveUpErr = pe.Err
		}
		return fmt.Sprintf("status=%s, check=unknown (stop-check.json: %v)", status, gaveUpErr)
	}
	return fmt.Sprintf("status=%s, check=pass", status)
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
		if m := FixRoundRe.FindStringSubmatch(e.Name()); m != nil {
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

// listReviewTraces names the gate's risk list and the latest review of each kind with the transcript of the run that
// wrote it (risk.json, reviews.jsonl), so the owner can audit what a reviewer read; none for a lead's own record.
func listReviewTraces(dir string) string {
	type trace struct {
		Kind       string `json:"kind"`
		Head       string `json:"head"`
		File       string `json:"file"`
		Transcript string `json:"transcript"`
	}
	line := func(kind, file, transcript string) string {
		if transcript == "" {
			transcript = "none"
		}
		return fmt.Sprintf("%s: %s transcript=%s", kind, file, transcript)
	}
	var lines []string
	if data, err := os.ReadFile(filepath.Join(dir, "risk.json")); err == nil {
		var r trace
		if err := json.Unmarshal(data, &r); err != nil {
			lines = append(lines, "risk: unknown: risk.json: "+err.Error())
		} else {
			list := filepath.Join(dir, "risk-check.md")
			if _, err := os.Stat(list); err != nil { // the run's list was never written, or was removed for a new run
				list += " (missing: " + err.Error() + ")"
			}
			lines = append(lines, line(fmt.Sprintf("risk (head %.7s)", r.Head), list, r.Transcript))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		lines = append(lines, "risk: unknown: "+err.Error())
	}
	data, err := os.ReadFile(filepath.Join(dir, "reviews.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		lines = append(lines, "reviews: unknown: "+err.Error())
	}
	var kinds []string
	latest := map[string]trace{}
	for i, l := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		var r trace
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			lines = append(lines, fmt.Sprintf("reviews: unknown: reviews.jsonl line %d: %v", i+1, err))
			continue
		}
		if _, ok := latest[r.Kind]; !ok {
			kinds = append(kinds, r.Kind)
		}
		latest[r.Kind] = r
	}
	for _, k := range kinds {
		file := "unknown (the row names no file)"
		if latest[k].File != "" {
			file = filepath.Join(dir, "reviews", filepath.Base(latest[k].File))
		}
		lines = append(lines, line(fmt.Sprintf("%s (head %.7s)", k, latest[k].Head), file, latest[k].Transcript))
	}
	if len(lines) == 0 {
		return "none"
	}
	return strings.Join(lines, "\n")
}

func sessionContext(sess deck.DeckSession, meta StatusProfileRow, rowErr error) string {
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
	c, err := readSessionContext(sess, meta)
	if err != nil {
		return fmt.Sprintf("unknown: %v", err)
	}
	total, known := c.tokens()
	switch {
	case c.compacted && !known:
		return "unknown: compacted since the last call, size not recorded"
	case c.compacted:
		return fmt.Sprintf("%d (after a compaction)", total)
	case !known:
		return "unknown: no assistant usage in transcript"
	}
	return fmt.Sprintf("%d (input=%d cache_read=%d cache_write=%d)", total, c.usage.Input, c.usage.CacheRead, c.usage.CacheWrite)
}

// transcriptContext is what a Claude transcript says about the context of its main chain.
type transcriptContext struct {
	usage      *assistantUsage // of the last call
	compacted  bool            // a compaction came after that call, so usage is stale
	boundaries int             // compactions so far
	postTokens *int            // context after the last compaction; nil when its row does not say
	trigger    string          // of the last compaction: manual or auto
}

// tokens is the context now; false when unknown.
func (c transcriptContext) tokens() (int, bool) {
	switch {
	case c.compacted && c.postTokens != nil:
		return *c.postTokens, true
	case c.compacted || c.usage == nil:
		return 0, false
	}
	return c.usage.Input + c.usage.CacheRead + c.usage.CacheWrite, true
}

func readSessionContext(sess deck.DeckSession, meta StatusProfileRow) (transcriptContext, error) {
	claudeID := sess.Claude
	if claudeID == "" {
		claudeID = meta.Claude
	}
	trPath, known, err := LaunchTranscript(meta.TranscriptPath, claudeID)
	if err != nil {
		return transcriptContext{}, err
	}
	if trPath == "" && known && os.Getenv("CLAUDE_CONFIG_DIR") != "" {
		if home, herr := os.UserHomeDir(); herr == nil {
			homeClaude := filepath.Join(home, ".claude")
			if cfg, cerr := repo.ClaudeConfigDir(); cerr != nil || !repo.SamePath(cfg, homeClaude) {
				matches, gerr := filepath.Glob(filepath.Join(homeClaude, "projects", "*", claudeID+".jsonl"))
				if gerr != nil || len(matches) > 1 {
					return transcriptContext{}, fmt.Errorf("transcript of Claude session %s: %d files (%v)", claudeID, len(matches), gerr)
				}
				if len(matches) == 1 {
					trPath = matches[0]
				}
			}
		}
	}
	if trPath == "" {
		return transcriptContext{}, errors.New("transcript path is unknown")
	}
	var c transcriptContext
	boundaryAt := ""
	err = repo.EachLine(trPath, make([]byte, 1<<20), func(line []byte) bool {
		call := bytes.Contains(line, []byte(`"assistant"`)) && bytes.Contains(line, []byte(`"usage"`))
		if !call && !bytes.Contains(line, []byte(`"compact_boundary"`)) {
			return true
		}
		var row struct {
			Type        string `json:"type"`
			Subtype     string `json:"subtype"`
			Timestamp   string `json:"timestamp"` // UTC, one fixed form: it sorts as text
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				Model string          `json:"model"`
				Usage *assistantUsage `json:"usage"`
			} `json:"message"`
			Compact struct {
				PostTokens *int   `json:"postTokens"`
				Trigger    string `json:"trigger"`
			} `json:"compactMetadata"`
		}
		if json.Unmarshal(line, &row) != nil || row.IsSidechain {
			return true
		}
		switch {
		case row.Type == "system" && row.Subtype == "compact_boundary":
			c.compacted, c.postTokens, c.trigger = true, row.Compact.PostTokens, row.Compact.Trigger
			boundaryAt = row.Timestamp
			c.boundaries++
		case row.Timestamp < boundaryAt: // a message the compaction kept, written again with its old time and no real usage
		case row.Type == "assistant" && row.Message.Usage != nil && row.Message.Model != "<synthetic>":
			c.usage, c.compacted = row.Message.Usage, false
		}
		return true
	})
	return c, err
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
	if v.agyLimit != "" {
		printField("limit", v.agyLimit)
	}
	printField("output", v.output)
	printField("commits", v.commits)
	printField("dirty", v.dirty)
	printField("report", v.report)
	printField("fix-rounds", v.fixRounds)
	if v.reviews != "none" { // no gate run and no review yet: the summary stays as before
		printField("reviews", v.reviews)
	}
	printField("context", v.context)
}
