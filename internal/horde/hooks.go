package horde

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var stdin io.Reader = os.Stdin

const (
	maxCmdBytes = 4000
	maxBlocks   = 3 // identical refusals in a row before the stop hook gives up
)

var (
	exitRe   = regexp.MustCompile(`Exit code (\d+)`)
	launchRe = regexp.MustCompile(`^\s*(?:(?:\[agent-deck from:[^\]]*\]|<teammate-message\b(?:"[^"]*"|'[^']*'|[^>"'])*>)\s*)*Task ([A-Za-z0-9][A-Za-z0-9._-]*):`)
)

// exit1Meaning is the Bash tool's returnCodeInterpretation vocabulary for the grep family's exit 1, which
// Claude Code reports as a success (live capture, Claude Code 2.1.334): the message is the only trace of
// the real exit code. Robocopy's interpretation messages stay out: "No files copied (already in sync)" is exit 0.
var exit1Meaning = map[string]bool{
	"No matches found":                   true, // grep, rg, egrep, fgrep, git grep
	"Some directories were inaccessible": true, // find
	"Files differ":                       true, // diff, fc, git diff
	"Condition is false":                 true, // test, [
}

// runHook handles one hook event. It never fails and prints only a hook output/decision: whatever goes wrong ends in exit 0.
func runHook(name string, in io.Reader, out io.Writer) (code int) {
	defer func() { _ = recover() }()
	if _, set := os.LookupEnv("HORDE_WORKER"); set {
		return 0
	}
	data, err := io.ReadAll(in)
	if err != nil {
		return 0
	}
	var ev map[string]any
	if len(strings.TrimSpace(string(data))) == 0 && name == "session-start" {
		ev = map[string]any{}
	} else if json.Unmarshal(data, &ev) != nil {
		return 0
	}
	dumpEvent(name, ev, data)
	switch name {
	case "post-tool":
		postTool(ev)
	case "stop":
		if reply := stopHook(ev); reply != "" {
			fmt.Fprintln(out, reply)
		}
	case "session-start":
		if reply := sessionStartHook(ev); reply != "" {
			fmt.Fprintln(out, reply)
		}
	}
	return 0
}

type sessionStartOutput struct {
	HookSpecificOutput struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

func sessionStartHook(ev map[string]any) string {
	cwd := str(ev, "cwd")
	if cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return ""
		}
		cwd = wd
	}
	main, ok := MainCheckout(cwd)
	if !ok {
		return ""
	}
	contract := filepath.Join(main, ".horde", "HORDE.md")
	if fi, err := os.Stat(contract); err != nil || fi.IsDir() {
		return ""
	}
	var payload sessionStartOutput
	payload.HookSpecificOutput.HookEventName = "SessionStart"
	payload.HookSpecificOutput.AdditionalContext = "This repository uses horde, a delegation contract. Read " + contract + " at ticket take-up and before you hand work to another agent or session, and use the `delegate` skill."
	if keys := profileTodoKeys(filepath.Join(main, ".horde", "profile.md")); len(keys) > 0 {
		payload.HookSpecificOutput.AdditionalContext += " Its .horde/profile.md still has TODO: " + strings.Join(keys, ", ") + " — fill each or set none (delegate skill, step 1)."
	}
	out, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return string(out)
}

// profileTodoKeys lists, in file order and once each, the keys of a profile whose value is TODO
// (TODO alone or followed by a non-letter). The separator is the first ": " outside parentheses; a trailing
// balanced " (…)" is dropped from the key. Headings, lines in closed ``` fences (an unclosed one is ignored) and
// <!-- --> comments do not count, and a key must start with a letter (bullets and bold are not profile keys).
// An unreadable file yields nil.
func profileTodoKeys(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	inComment := false
	var fences []int
	for i, line := range lines {
		line, inComment = stripComments(line, inComment)
		lines[i] = line
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fences = append(fences, i)
		}
	}
	skip := map[int]bool{}
	for i := 0; i+1 < len(fences); i += 2 {
		for j := fences[i]; j <= fences[i+1]; j++ {
			skip[j] = true
		}
	}
	var keys []string
	seen := map[string]bool{}
	for i, line := range lines {
		if skip[i] || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		key, val, ok := cutOutsideParens(line)
		key = strings.TrimSpace(stripTrailingParen(strings.TrimSpace(key)))
		if !ok || !isTodoValue(val) || key == "" || !unicode.IsLetter([]rune(key)[0]) || seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	return keys
}

// isTodoValue reports whether v is TODO alone or TODO followed by a non-letter.
func isTodoValue(v string) bool {
	rest, ok := strings.CutPrefix(strings.TrimSpace(v), "TODO")
	if !ok {
		return false
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLetter(r)
}

// stripTrailingParen removes a trailing balanced " (…)" from s, nested parentheses included.
func stripTrailingParen(s string) string {
	if !strings.HasSuffix(s, ")") {
		return s
	}
	depth := 0
	for i := len(s) - 1; i >= 0; i-- {
		switch s[i] {
		case ')':
			depth++
		case '(':
			depth--
			if depth == 0 {
				if i > 0 && s[i-1] == ' ' {
					return s[:i-1]
				}
				return s
			}
		}
	}
	return s
}

// stripComments removes every <!-- --> span from line; an unclosed one drops the rest and stays open for the next line.
func stripComments(line string, in bool) (string, bool) {
	var b strings.Builder
	for {
		if in {
			i := strings.Index(line, "-->")
			if i < 0 {
				return b.String(), true
			}
			line, in = line[i+3:], false
			continue
		}
		i := strings.Index(line, "<!--")
		if i < 0 {
			b.WriteString(line)
			return b.String(), false
		}
		b.WriteString(line[:i])
		line, in = line[i+4:], true
	}
}

// cutOutsideParens splits at the first ": " that is not inside parentheses.
func cutOutsideParens(s string) (string, string, bool) {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ':':
			if depth == 0 && i+1 < len(s) && s[i+1] == ' ' {
				return s[:i], s[i+2:], true
			}
		}
	}
	return "", "", false
}

// str reads a nested string field; anything else yields "".
func str(m map[string]any, path ...string) string {
	s, _ := nested(m, path...).(string)
	return s
}

func nested(m map[string]any, path ...string) any {
	var v any = m
	for _, k := range path {
		mm, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = mm[k]
	}
	return v
}

// mainCheckout finds the main checkout from a working directory with file operations only (no git process).
// It returns the checkout only when it holds a .horde/ directory.
func MainCheckout(cwd string) (string, bool) {
	if !filepath.IsAbs(cwd) {
		return "", false
	}
	for d := filepath.Clean(cwd); ; d = filepath.Dir(d) {
		if main, found := CheckoutAt(d); found {
			fi, err := os.Stat(filepath.Join(main, ".horde"))
			return main, err == nil && fi.IsDir()
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

// checkoutAt resolves the .git entry of d: a directory is a main checkout; a file points at a worktree's git dir,
// whose commondir leads to the shared git dir; a file without commondir (a submodule) is its own main checkout.
func CheckoutAt(d string) (string, bool) {
	git := filepath.Join(d, ".git")
	fi, err := os.Lstat(git)
	if err != nil {
		return "", false
	}
	if fi.IsDir() {
		return d, true
	}
	data, err := os.ReadFile(git)
	if err != nil {
		return "", false
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return "", false
	}
	gitdir = strings.TrimSpace(gitdir)
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(d, gitdir)
	}
	common, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return d, true
	}
	c := strings.TrimSpace(string(common))
	if !filepath.IsAbs(c) {
		c = filepath.Join(gitdir, c)
	}
	return filepath.Dir(filepath.Clean(c)), true
}

const maxDebugEvents = 500

// dumpEvent is a diagnosis aid: when <main checkout>/.horde/debug-events exists, keep the raw event there, up to
// maxDebugEvents files. It never creates the directory and ignores every error.
func dumpEvent(name string, ev map[string]any, data []byte) {
	main, ok := MainCheckout(str(ev, "cwd"))
	if !ok {
		return
	}
	dir := filepath.Join(main, ".horde", "debug-events")
	files, err := os.ReadDir(dir)
	if err != nil || len(files) >= maxDebugEvents {
		return
	}
	file := fmt.Sprintf("%d-%s-%s.json", time.Now().UnixNano(), name, Sanitize(str(ev, "hook_event_name")))
	_ = os.WriteFile(filepath.Join(dir, file), data, 0o600)
}

func postTool(ev map[string]any) {
	hook := str(ev, "hook_event_name")
	if str(ev, "tool_name") != "Bash" || hook != "PostToolUse" && hook != "PostToolUseFailure" {
		return
	}
	main, ok := MainCheckout(str(ev, "cwd"))
	session := Sanitize(str(ev, "session_id"))
	if !ok || session == "" {
		return
	}
	e := Entry{TS: time.Now(), Agent: str(ev, "agent_id"), Cmd: truncate(str(ev, "tool_input", "command"), maxCmdBytes), ID: str(ev, "tool_use_id"), Tree: TreeRoot(str(ev, "cwd"))}
	e.BG, _ = nested(ev, "tool_input", "run_in_background").(bool)
	// A failing command sends PostToolUseFailure and also a PostToolUse whose tool_response is a string.
	// Only an object response that was not interrupted is a success.
	text := str(ev, "error")
	if hook == "PostToolUse" {
		text = ""
		if resp, isObj := ev["tool_response"].(map[string]any); isObj {
			e.OK = resp["interrupted"] != true
			if exit1Meaning[str(resp, "returnCodeInterpretation")] {
				n := 1
				e.Exit = &n
			}
		} else {
			text, _ = ev["tool_response"].(string)
		}
	}
	first, _, _ := strings.Cut(text, "\n")
	if m := exitRe.FindStringSubmatch(first); m != nil {
		n, _ := strconv.Atoi(m[1])
		e.Exit = &n
	}
	_ = AppendLedger(filepath.Join(main, ".horde", "ledger", session+".jsonl"), e)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// executorTask says whether the transcript belongs to an executor launched with a brief, and returns its task directory.
// Only the first user message counts: after an optional agent-deck envelope it must start with "Task <ID>:" and
// contain "Brief: <path>/.horde/tasks/<ID>/brief.md" with the same ID.
func executorTask(transcript, main string) (string, bool) {
	f, err := os.Open(transcript)
	if err != nil {
		return "", false
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		var d struct {
			Type    string
			IsMeta  bool
			Message struct{ Content any }
		}
		if json.Unmarshal(line, &d) == nil && d.Type == "user" && !d.IsMeta {
			return launchTask(messageText(d.Message.Content), main)
		}
		if err != nil {
			return "", false
		}
	}
}

func messageText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	var parts []string
	blocks, _ := content.([]any)
	for _, b := range blocks {
		if m, ok := b.(map[string]any); ok {
			if t, ok := m["text"].(string); ok {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// launchTask checks the launch form. The brief path may be wrapped in quotes, backticks or emphasis, may start with
// ~, and may be relative to the main checkout; the agent is an executor only when it names that checkout's own brief.
func launchTask(text, main string) (string, bool) {
	m := launchRe.FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	b := regexp.MustCompile("Brief:(?:\\s*\\[[^\\]]*\\]\\()?[\\s\"'`*_(<\\[]*((?:[^\\s\"'`*<>()\\[\\]]*/)?\\.horde/tasks/" + regexp.QuoteMeta(m[1]) + `/brief\.md)`).FindStringSubmatch(text)
	if b == nil {
		return "", false
	}
	path := b[1]
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		path = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(main, path)
	}
	return ownTask(filepath.Clean(path), main, m[1])
}

// ownTask returns main's task directory for id when brief is that task's brief.md, however the path is spelled
// (symlinks, letter case). The stop hook writes only into the directory returned here, never into another repository.
func ownTask(brief, main, id string) (string, bool) {
	own := filepath.Join(main, ".horde", "tasks", id, "brief.md")
	got, err := os.Stat(brief)
	want, wantErr := os.Stat(own)
	if err != nil || wantErr != nil || want.IsDir() || !os.SameFile(got, want) {
		return "", false
	}
	return filepath.Dir(own), true
}

// completionClaim: a stop is a claim of completion only when the last message names the report or carries the
// agent-deck done sentinel. Every other stop (a question, a wait, a partial status) is not checked.
func completionClaim(last string) bool {
	return strings.Contains(last, "report.json") ||
		strings.Contains(last, "===AGENTDECK_DONE===") && strings.Contains(last, "status=ok")
}

type guard struct {
	Hash  string `json:"hash"`
	Count int    `json:"count"`
	Gave  bool   `json:"gave,omitempty"` // the give-up row has been recorded
}

type StopCheck struct {
	OK           bool     `json:"ok"`
	GaveUp       bool     `json:"gave_up,omitempty"`
	Problems     []string `json:"problems,omitempty"`
	CheckedAt    string   `json:"checked_at"`
	ReportSHA256 string   `json:"report_sha256,omitempty"`
	Tree         string   `json:"tree,omitempty"`
	Head         string   `json:"head,omitempty"` // HEAD of the checked tree; empty in a file written by an older binary
	Dirty        bool     `json:"dirty"`          // tracked files of that tree had uncommitted changes
	Key          string   `json:"key"`
	Session      string   `json:"session"`
}

// stopHook returns the JSON decision to print, or "" to let the stop pass.
func stopHook(ev map[string]any) string {
	name := str(ev, "hook_event_name")
	if (name != "Stop" && name != "SubagentStop") || !completionClaim(str(ev, "last_assistant_message")) {
		return ""
	}
	cwd := str(ev, "cwd")
	main, ok := MainCheckout(cwd)
	if !ok {
		return ""
	}
	sessionID := str(ev, "session_id")
	key, tr := Sanitize(sessionID), str(ev, "transcript_path")
	if name == "SubagentStop" {
		key, tr = Sanitize(str(ev, "agent_id")), str(ev, "agent_transcript_path")
	}
	if key == "" {
		return ""
	}
	sessions := filepath.Join(main, ".horde", "sessions")
	taskDir := cachedTask(sessions, key, tr, main)
	if taskDir == "" {
		return ""
	}
	ledger := filepath.Join(main, ".horde", "ledger", Sanitize(sessionID)+".jsonl")
	problems := ReportProblems(taskDir, []string{ledger}, false, cwd)
	sc := StopCheck{CheckedAt: time.Now().Format(time.RFC3339Nano), Key: key, Session: sessionID}
	guardPath := filepath.Join(sessions, key+".guard.json")
	if len(problems) == 0 {
		sc.OK, sc.ReportSHA256 = true, FileSum(filepath.Join(taskDir, "report.json"))
		sc.Tree, _ = GitOut("-C", cwd, "rev-parse", "--show-toplevel")
		sc.Head, _ = GitOut("-C", cwd, "rev-parse", "HEAD")
		st, err := GitOut("-C", cwd, "status", "--porcelain", "--untracked-files=no")
		sc.Dirty = err != nil || st != ""
		_ = writeJSONMode(filepath.Join(taskDir, "stop-check.json"), sc, 0o600)
		_ = os.Remove(guardPath)
		return ""
	}
	h := sha256.Sum256([]byte(strings.Join(problems, "\n")))
	g := guard{Hash: hex.EncodeToString(h[:])}
	var old guard
	if data, err := os.ReadFile(guardPath); err == nil && json.Unmarshal(data, &old) == nil && old.Hash == g.Hash {
		g.Count, g.Gave = old.Count, old.Gave
	}
	if g.Count >= maxBlocks {
		sc.GaveUp, sc.Problems = true, problems
		_ = writeJSONMode(filepath.Join(taskDir, "stop-check.json"), sc, 0o600)
		if !g.Gave { // one row at the moment of giving up, none for later stops
			g.Gave = true
			_ = writeJSONMode(guardPath, g, 0o600)
			recordRefusal(main, sessionID, str(ev, "agent_id"), taskDir, problems, true)
		}
		return ""
	}
	g.Count++
	_ = os.MkdirAll(sessions, 0o700)
	_ = writeJSONMode(guardPath, g, 0o600)
	reason := fmt.Sprintf("Stop refused: %s is missing or invalid.\n- %s\n`horde report new %s` creates the skeleton; fill it, run each Done-when command as its own command without a pipe after your last change, then re-check with `horde report check %s --session %s --fresh %s` before you finish.",
		filepath.Join(taskDir, "report.json"), strings.Join(problems, "\n- "), taskDir, taskDir, sessionID, cwd)
	recordRefusal(main, sessionID, str(ev, "agent_id"), taskDir, problems, false)
	out, _ := json.Marshal(map[string]string{"decision": "block", "reason": reason})
	return string(out)
}

// cachedTask answers "which task is this key an executor of" from the cache, or from the transcript the first time.
// An unreadable transcript is not cached.
func cachedTask(sessions, key, transcript, main string) string {
	path := filepath.Join(sessions, key)
	if data, err := os.ReadFile(path); err == nil {
		// Only this checkout's own task is an answer. Anything else (a directory that is gone, another repository's task
		// cached by an older binary, its "none") is not trusted: read the transcript again.
		s := strings.TrimSpace(string(data))
		if dir, ok := ownTask(filepath.Join(s, "brief.md"), main, filepath.Base(s)); ok {
			return dir
		}
	}
	if _, err := os.Stat(transcript); err != nil {
		return ""
	}
	dir, ok := executorTask(transcript, main)
	if ok && os.MkdirAll(sessions, 0o700) == nil {
		_ = WriteAtomicMode(path, []byte(dir+"\n"), 0o600)
	}
	return dir
}

func writeJSON(path string, v any) error { return writeJSONMode(path, v, 0o644) }

// writeJSONMode takes 0o600 for records that can quote commands or their output.
func writeJSONMode(path string, v any, mode os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteAtomicMode(path, append(data, '\n'), mode)
}
