// Package hooks holds the Claude Code hook handlers (`horde hook pre-tool|post-tool|stop|session-start`).
package hooks

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/greenclaw/horde/internal/feedback"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const (
	maxCmdBytes = 4000
	maxBlocks   = 3 // identical refusals in a row before the stop hook gives up
)

var (
	exitRe        = regexp.MustCompile(`Exit code (-?\d+)`)
	LaunchRe      = regexp.MustCompile(`^\s*(?:(?:\[agent-deck from:[^\]]*\]|<teammate-message\b(?:"[^"]*"|'[^']*'|[^>"'])*>)\s*)*Task ([A-Za-z0-9][A-Za-z0-9._-]*):`)
	mailReadRe    = regexp.MustCompile(`(?:^|[\s;&|(/])horde\s+mail\s+read\s+(hm-[0-9a-f]{12})\b`)
	agyDurationRe = regexp.MustCompile(`^Duration:\s+([0-9]+(?:\.[0-9]+)?(?:ns|us|µs|ms|s|m|h)(?:[0-9]+(?:\.[0-9]+)?(?:ns|us|µs|ms|s|m|h))*)$`)
	agyExitRe     = regexp.MustCompile(`^Command exited with code (-?\d+)\.$`)
)

const (
	agyTruncPrefix  = "The tool's output was truncated due to being too long."
	agyTruncPreview = "Here is a preview with the middle of the output truncated:"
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

// RunHook handles one hook event. It never fails and prints only a hook output/decision: whatever goes wrong ends in exit 0,
// for pre-tool with one line on stderr, since the call it could not judge passes.
func RunHook(name string, in io.Reader, out io.Writer) (code int) {
	unjudged := func(why any) {
		if name == "pre-tool" {
			fmt.Fprintf(os.Stderr, "horde hook pre-tool: the call passes unchecked: %s\n", repo.OneLine(fmt.Sprint(why), 300))
		}
	}
	defer func() {
		if r := recover(); r != nil {
			unjudged(r)
		}
	}()
	if _, set := os.LookupEnv("HORDE_WORKER"); set {
		return 0
	}
	data, err := io.ReadAll(in)
	if err != nil {
		unjudged(err)
		return 0
	}
	var ev map[string]any
	if len(strings.TrimSpace(string(data))) == 0 && name == "session-start" {
		ev = map[string]any{}
	} else if err := json.Unmarshal(data, &ev); err != nil {
		unjudged(err)
		return 0
	}
	dumpEvent(name, ev, data)
	switch name {
	case "pre-tool":
		reply, err := preTool(ev)
		if err != nil {
			unjudged(err)
		} else if reply != "" {
			fmt.Fprintln(out, reply)
		}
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
	if os.Getenv("HORDE_HEADLESS") == "1" { // a claude -p horde started (repo.ClaudeEnv): it does no ticket work
		return ""
	}
	cwd := repo.Str(ev, "cwd")
	if cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return ""
		}
		cwd = wd
	}
	main, ok := repo.MainCheckout(cwd)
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
	if src := repo.Str(ev, "source"); src == "compact" || src == "resume" {
		if block := taskBlock(cwd, main); block != "" {
			payload.HookSpecificOutput.AdditionalContext += "\n\n" + block
		}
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

const maxDebugEvents = 500

// dumpEvent is a diagnosis aid: when <main checkout>/.horde/debug-events exists, keep the raw event there, up to
// maxDebugEvents files. It never creates the directory and ignores every error.
func dumpEvent(name string, ev map[string]any, data []byte) {
	main, ok := repo.MainCheckout(repo.Str(ev, "cwd"))
	if !ok {
		return
	}
	dir := filepath.Join(main, ".horde", "debug-events")
	files, err := os.ReadDir(dir)
	if err != nil || len(files) >= maxDebugEvents {
		return
	}
	file := fmt.Sprintf("%d-%s-%s.json", time.Now().UnixNano(), name, report.Sanitize(repo.Str(ev, "hook_event_name")))
	_ = os.WriteFile(filepath.Join(dir, file), data, 0o600)
}

func postTool(ev map[string]any) {
	hook := repo.Str(ev, "hook_event_name")
	if repo.Str(ev, "tool_name") != "Bash" || hook != "PostToolUse" && hook != "PostToolUseFailure" {
		return
	}
	if hook == "PostToolUse" {
		if resp, isObj := ev["tool_response"].(map[string]any); isObj && resp["interrupted"] != true && !backgroundMarked(resp) {
			if unknown, _ := ev["exit_unknown"].(bool); !unknown {
				if bg, _ := repo.Nested(ev, "tool_input", "run_in_background").(bool); !bg {
					agyOK := true
					outText := repo.Str(resp, "stdout")
					if isAgyRunCommand(ev) {
						outText = repo.Str(ev, "result")
						code, hasExit, _, _ := parseAgyResult(outText)
						agyOK = hasExit && code == 0
					}
					if agyOK {
						if self := os.Getenv("AGENTDECK_INSTANCE_ID"); self != "" {
							for _, m := range mailReadRe.FindAllStringSubmatch(repo.Str(ev, "tool_input", "command"), -1) {
								if strings.Contains(outText, "[horde mail "+m[1]+" from ") {
									mail.MarkTakenFromHook(self, m[1], repo.Str(ev, "session_id"))
								}
							}
						}
					}
				}
			}
		}
	}
	main, ok := repo.MainCheckout(repo.Str(ev, "cwd"))
	session := report.Sanitize(repo.Str(ev, "session_id"))
	if !ok || session == "" {
		return
	}
	e := report.Entry{TS: time.Now(), Agent: repo.Str(ev, "agent_id"), Cmd: truncate(repo.Str(ev, "tool_input", "command"), maxCmdBytes), ID: repo.Str(ev, "tool_use_id"), Tree: report.TreeRoot(repo.Str(ev, "cwd"))}
	e.BG, _ = repo.Nested(ev, "tool_input", "run_in_background").(bool)
	// A failing command sends PostToolUseFailure and also a PostToolUse whose tool_response is a string.
	// Only an object response that was not interrupted is a success.
	text := repo.Str(ev, "error")
	if hook == "PostToolUse" {
		text = ""
		if resp, isObj := ev["tool_response"].(map[string]any); isObj {
			e.OK = resp["interrupted"] != true
			if exit1Meaning[repo.Str(resp, "returnCodeInterpretation")] {
				n := 1
				e.Exit = &n
			}
			if backgroundMarked(resp) { // moved to the background after its timeout: no exit code yet, never a pass
				e.BG = true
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
	if unknown, _ := ev["exit_unknown"].(bool); unknown {
		e.OK = false
		e.Exit = nil
		e.ExitUnknown = true
	}
	if isAgyRunCommand(ev) {
		code, hasExit, dur, hasDur := parseAgyResult(repo.Str(ev, "result"))
		if hasDur && dur > 0 {
			e.TS = e.TS.Add(-dur) // a background agy run fires at completion; date it from its start
		}
		// Never promote an already-failed, interrupted, or exit_unknown event to ok.
		if hook == "PostToolUse" && e.OK && !e.ExitUnknown {
			if hasExit {
				if code != 0 {
					e.OK = false
					e.Exit = &code
				}
			} else {
				e.OK = false
				e.Exit = nil
				e.ExitUnknown = true
			}
		}
	}
	if d, ok := callDuration(ev); e.BG && ok { // no hook event fires at its end: report check reads it from the transcript (report/ledger_bg.go)
		e.Transcript = repo.Str(ev, "transcript_path")
		e.TS = e.TS.Add(-d) // a bg run dates from the call's start; without a known start it never proves a check
	}
	_ = report.AppendLedger(filepath.Join(main, ".horde", "ledger", session+".jsonl"), e)
}

// isAgyRunCommand reports whether ev came from Antigravity's run_command PostToolUse hook.
func isAgyRunCommand(ev map[string]any) bool {
	return repo.Str(ev, "hookEventName") == "PostToolUse" && repo.Str(ev, "toolCall", "name") == "run_command"
}

// parseAgyResult parses the header lines of Antigravity's run_command result string (before any command output):
// optional truncation wrapper, optional "Duration: <go duration>" line (background runs), and
// "Command exited with code <N>.".
func parseAgyResult(result string) (code int, hasExit bool, dur time.Duration, hasDur bool) {
	if result == "" {
		return 0, false, 0, false
	}
	lines := strings.Split(strings.ReplaceAll(result, "\r\n", "\n"), "\n")
	i := 0
	if strings.HasPrefix(lines[0], agyTruncPrefix) {
		i = 1
		for i < len(lines) && lines[i] == "" {
			i++
		}
		if i >= len(lines) || !strings.HasPrefix(lines[i], agyTruncPreview) {
			return 0, false, 0, false
		}
		i++
	}
	if i < len(lines) {
		if dm := agyDurationRe.FindStringSubmatch(lines[i]); dm != nil {
			if d, err := time.ParseDuration(dm[1]); err == nil && d >= 0 {
				dur, hasDur = d, true
			}
			i++
		}
	}
	if i < len(lines) {
		if em := agyExitRe.FindStringSubmatch(lines[i]); em != nil {
			if n, err := strconv.Atoi(em[1]); err == nil {
				return n, true, dur, hasDur
			}
		}
	}
	return 0, false, dur, hasDur
}

// callDuration is how long the call ran before this event: duration_ms, else the timeout after which it moved to the
// background (tool_response.timedOutAfterMs); false when the event has neither.
func callDuration(ev map[string]any) (time.Duration, bool) {
	for _, v := range []any{ev["duration_ms"], repo.Nested(ev, "tool_response", "timedOutAfterMs")} {
		if ms, ok := v.(float64); ok && ms >= 0 {
			return time.Duration(ms * float64(time.Millisecond)), true
		}
	}
	return 0, false
}

// backgroundMarked fails safe: any key naming "background", at any depth of tool_response, whose value is true, a
// non-empty string or a non-zero number marks the call as backgrounded (Claude Code 2.1.340 sends a top-level
// backgroundTaskId; testdata). OK stays as for run_in_background: a bg row proves a check only through a completion
// with exit code 0 in its transcript (report/ledger_bg.go).
func backgroundMarked(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if strings.Contains(strings.ToLower(k), "background") && truthy(x) {
				return true
			}
			if backgroundMarked(x) {
				return true
			}
		}
	case []any:
		for _, x := range v {
			if backgroundMarked(x) {
				return true
			}
		}
	}
	return false
}

// truthy: a decoded JSON true, non-empty string or non-zero number.
func truthy(x any) bool {
	switch x := x.(type) {
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	}
	return false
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
	m := LaunchRe.FindStringSubmatch(text)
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

// stopHook returns the JSON decision to print, or "" to let the stop pass.
// A stop that claims completion is judged first (stop-check.json written, a refusal wins);
// only a stop that would pass (event Stop, never SubagentStop) is then blocked for an untaken mailbox letter.
func stopHook(ev map[string]any) string {
	name := repo.Str(ev, "hook_event_name")
	if name != "Stop" && name != "SubagentStop" {
		return ""
	}
	if completionClaim(repo.Str(ev, "last_assistant_message")) {
		if block := stopCompletionCheck(ev, name); block != "" {
			return block
		}
	}
	if name == "Stop" {
		return offerMailStop(ev)
	}
	return ""
}

func offerMailStop(ev map[string]any) string {
	self := os.Getenv("AGENTDECK_INSTANCE_ID")
	if self == "" {
		return ""
	}
	line := mail.OfferNext(self, repo.Str(ev, "session_id"))
	if line == "" {
		return ""
	}
	out, err := json.Marshal(map[string]string{"decision": "block", "reason": line})
	if err != nil {
		return ""
	}
	return string(out)
}

func stopCompletionCheck(ev map[string]any, name string) string {
	cwd := repo.Str(ev, "cwd")
	main, ok := repo.MainCheckout(cwd)
	if !ok {
		return ""
	}
	sessionID := repo.Str(ev, "session_id")
	key, tr := report.Sanitize(sessionID), repo.Str(ev, "transcript_path")
	if name == "SubagentStop" {
		key, tr = report.Sanitize(repo.Str(ev, "agent_id")), repo.Str(ev, "agent_transcript_path")
	}
	if key == "" {
		return ""
	}
	sessions := filepath.Join(main, ".horde", "sessions")
	taskDir := cachedTask(sessions, key, tr, main)
	if taskDir == "" {
		return ""
	}
	ledger := filepath.Join(main, ".horde", "ledger", report.Sanitize(sessionID)+".jsonl")
	problems := report.ReportProblems(taskDir, []string{ledger}, false, cwd)
	sc := report.StopCheck{CheckedAt: time.Now().Format(time.RFC3339Nano), Key: key, Session: sessionID}
	head, _ := repo.GitOut("-C", cwd, "rev-parse", "HEAD")
	uncommitted := false // the report is valid; the work is not committed
	if len(problems) == 0 {
		problems = nothingCommitted(taskDir, cwd, head)
		uncommitted = len(problems) > 0
	}
	guardPath := filepath.Join(sessions, key+".guard.json")
	if len(problems) == 0 {
		sc.OK, sc.ReportSHA256, sc.Head = true, report.FileSum(filepath.Join(taskDir, "report.json")), head
		sc.Tree, _ = repo.GitOut("-C", cwd, "rev-parse", "--show-toplevel")
		// Untracked files count (ignored ones do not): a new file never added is work the head does not hold.
		st, err := repo.GitOut("-C", cwd, "status", "--porcelain", "--untracked-files=normal")
		sc.Dirty = err != nil || st != ""
		_ = repo.WriteJSONMode(filepath.Join(taskDir, "stop-check.json"), sc, 0o600)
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
		sc.Tree, _ = repo.GitOut("-C", cwd, "rev-parse", "--show-toplevel")
		_ = repo.WriteJSONMode(filepath.Join(taskDir, "stop-check.json"), sc, 0o600)
		if !g.Gave { // one row at the moment of giving up, none for later stops
			g.Gave = true
			_ = repo.WriteJSONMode(guardPath, g, 0o600)
			feedback.RecordRefusal(main, sessionID, repo.Str(ev, "agent_id"), taskDir, problems, true)
		}
		return ""
	}
	g.Count++
	_ = os.MkdirAll(sessions, 0o700)
	_ = repo.WriteJSONMode(guardPath, g, 0o600)
	reason := fmt.Sprintf("Stop refused: %s is missing or invalid.\n- %s\n`horde report new %s` creates the skeleton; fill it, run each Done-when command as its own command without a pipe after your last change, then re-check with `horde report check %s --session %s --fresh %s` before you finish.",
		filepath.Join(taskDir, "report.json"), strings.Join(problems, "\n- "), taskDir, taskDir, sessionID, cwd)
	if uncommitted { // the report and the checks passed: the report advice above would send the executor in a circle
		reason = "Stop refused: " + problems[0]
	}
	feedback.RecordRefusal(main, sessionID, repo.Str(ev, "agent_id"), taskDir, problems, false)
	out, _ := json.Marshal(map[string]string{"decision": "block", "reason": reason})
	return string(out)
}

// nothingCommitted refuses a session-mode claim whose head is still the brief's Base while the report lists changed
// files: the work is only in the tree (often untracked), and the gate and ship act on the recorded head.
func nothingCommitted(taskDir, cwd, head string) []string {
	brief, err := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	if err != nil || head == "" {
		return nil
	}
	if m := report.ModeRe.FindSubmatch(brief); m == nil || string(m[1]) != "session" {
		return nil
	}
	m := report.BaseRe.FindSubmatch(brief)
	if m == nil {
		return nil
	}
	base := string(m[1])
	// Nothing of its own: head is Base (a prefix match needs no lookup, so an abbreviation that became ambiguous still
	// matches; a Base object that is missing cannot be head), or head is already in the Base branch, as after a
	// fast-forward merge of it.
	own := !strings.HasPrefix(head, base)
	header, _, _ := bytes.Cut(brief, []byte("\n## ")) // only the header names the branch, as in gate, ship and done
	if b := report.BaseBranchRe.FindSubmatch(header); own && b != nil && len(b[1]) > 0 {
		for _, ref := range []string{"refs/remotes/origin/" + string(b[1]), "refs/heads/" + string(b[1])} {
			if _, err := repo.GitOut("-C", cwd, "merge-base", "--is-ancestor", head, ref); err == nil {
				own = false
				break
			}
		}
	}
	if own {
		return nil
	}
	var r struct {
		ChangedFiles []any `json:"changed_files"`
	}
	if data, err := os.ReadFile(filepath.Join(taskDir, "report.json")); err != nil || json.Unmarshal(data, &r) != nil {
		return nil
	}
	// .horde/ is never committed, so files there ask for no commit; taskDir is <main>/.horde/tasks/<ID>
	horde := repo.Canon(filepath.Dir(filepath.Dir(taskDir)))
	if !slices.ContainsFunc(r.ChangedFiles, func(e any) bool { return !underHorde(e, horde) }) {
		return nil
	}
	return []string{fmt.Sprintf("nothing committed: head %.7s has no commit beyond Base %s but the report lists changed files; commit your work on the task branch and claim again (move scratch files to %s or delete them)", head, base, taskDir)}
}

// underHorde reports whether a changed_files entry names a file under .horde/: relative, or absolute under the main
// checkout's (horde). An entry of another shape does not.
func underHorde(entry any, horde string) bool {
	s, ok := entry.(string)
	if !ok {
		return false
	}
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, " ("); i > 0 && strings.HasSuffix(s, ")") {
		s = s[:i] // a note after the name: "x.py (log)"
	}
	p := filepath.Clean(s)
	var rel string
	if filepath.IsAbs(p) {
		// the deepest part that exists is resolved: the file may be gone
		for dir, tail := p, ""; dir != filepath.Dir(dir); dir, tail = filepath.Dir(dir), filepath.Join(filepath.Base(dir), tail) {
			if r, err := filepath.EvalSymlinks(dir); err == nil {
				p = filepath.Join(r, tail)
				break
			}
		}
		var err error
		if rel, err = filepath.Rel(horde, p); err != nil || rel == "." || !filepath.IsLocal(rel) {
			return false
		}
	} else {
		var under bool
		if rel, under = strings.CutPrefix(p, ".horde"+string(filepath.Separator)); !under {
			return false
		}
	}
	return !strings.ContainsAny(rel, " \t\n,;") // one string may name several files: that counts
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
		_ = repo.WriteAtomicMode(path, []byte(dir+"\n"), 0o600)
	}
	return dir
}
