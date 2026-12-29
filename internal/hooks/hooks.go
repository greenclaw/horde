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

const maxBlocks = 3 // identical refusals in a row before the stop hook gives up

var (
	LaunchRe      = regexp.MustCompile(`^\s*(?:(?:\[agent-deck from:[^\]]*\]|<teammate-message\b(?:"[^"]*"|'[^']*'|[^>"'])*>)\s*)*Task ([A-Za-z0-9][A-Za-z0-9._-]*):`)
	mailReadRe    = regexp.MustCompile(`(?:^|[\s;&|(/])horde\s+mail\s+read\s+(?:'(hm-[0-9a-f]{12})'|"(hm-[0-9a-f]{12})"|(hm-[0-9a-f]{12})\b)`)
	agyDurationRe = regexp.MustCompile(`^Duration:\s+([0-9]+(?:\.[0-9]+)?(?:ns|us|µs|ms|s|m|h)(?:[0-9]+(?:\.[0-9]+)?(?:ns|us|µs|ms|s|m|h))*)$`)
	agyExitRe     = regexp.MustCompile(`^Command exited with code (-?\d+)\.$`)
	// claimRe is the line that claims completion; it never crosses a line end, and a path must end in /report.json. Tried on
	// 313 accepted claims (312 match, the last has the done sentinel) and on 31 refused turns that only waited (30 do not
	// match), 2026-12-25.
	claimRe = regexp.MustCompile(`(?i)\breport[*_]*[ \t]*:[ \t*_\x60\[(<]*(?:(?:/|~/|\.horde/)[^\n]*?/)?report\.json`)
)

const (
	agyTruncPrefix  = "The tool's output was truncated due to being too long."
	agyTruncPreview = "Here is a preview with the middle of the output truncated:"
)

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

// postTool marks a mailbox letter as taken when a command that read it succeeded: a sandboxed `horde mail read` cannot do it
// itself. An interrupted or background call, one with an unknown exit, and an Antigravity one without exit 0 mark nothing.
func postTool(ev map[string]any) {
	if repo.Str(ev, "tool_name") != "Bash" || repo.Str(ev, "hook_event_name") != "PostToolUse" {
		return
	}
	resp, isObj := ev["tool_response"].(map[string]any)
	unknown, _ := ev["exit_unknown"].(bool)
	bg, _ := repo.Nested(ev, "tool_input", "run_in_background").(bool)
	self := os.Getenv("AGENTDECK_INSTANCE_ID")
	if !isObj || resp["interrupted"] == true || unknown || bg || backgroundMarked(resp) || self == "" {
		return
	}
	outText := repo.Str(resp, "stdout")
	if isAgyRunCommand(ev) {
		outText = repo.Str(ev, "result")
		if !agyExitZero(outText) {
			return
		}
	}
	for _, id := range mailReadIDs(repo.Str(ev, "tool_input", "command")) {
		if strings.Contains(outText, "[horde mail "+id+" from ") {
			mail.MarkTakenFromHook(self, id, repo.Str(ev, "session_id"))
		}
	}
}

// mailReadIDs returns every mailbox id passed as the argument to `horde mail read` in cmd (bare, single-quoted, or
// double-quoted). Bare ids keep `\b` (so `bash -c '... && horde mail read hm-...'` and backtick forms still match);
// quoted ids also refuse a byte that continues the word (a letter, digit, `_`, `-`, or the same quote) without
// consuming the delimiter, so `'hm-...'c` is rejected while adjacent `;`/`&&` chains and wrapped commands still match.
func mailReadIDs(cmd string) []string {
	var ids []string
	for _, idx := range mailReadRe.FindAllStringSubmatchIndex(cmd, -1) {
		var id string
		var quote byte
		switch {
		case idx[2] >= 0:
			id, quote = cmd[idx[2]:idx[3]], '\''
		case idx[4] >= 0:
			id, quote = cmd[idx[4]:idx[5]], '"'
		case idx[6] >= 0:
			id = cmd[idx[6]:idx[7]]
		}
		if quote != 0 && idx[1] < len(cmd) && continuesQuotedWord(cmd[idx[1]], quote) {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

func continuesQuotedWord(b, quote byte) bool {
	return b == quote || b == '_' || b == '-' ||
		b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

// isAgyRunCommand reports whether ev came from Antigravity's run_command PostToolUse hook.
func isAgyRunCommand(ev map[string]any) bool {
	return repo.Str(ev, "hookEventName") == "PostToolUse" && repo.Str(ev, "toolCall", "name") == "run_command"
}

// agyExitZero reads the header of Antigravity's run_command result (before any command output): an optional truncation
// wrapper, an optional "Duration: <go duration>" line (background runs), then "Command exited with code <N>.".
func agyExitZero(result string) bool {
	lines := strings.Split(strings.ReplaceAll(result, "\r\n", "\n"), "\n")
	i := 0
	if strings.HasPrefix(lines[0], agyTruncPrefix) {
		i = 1
		for i < len(lines) && lines[i] == "" {
			i++
		}
		if i >= len(lines) || !strings.HasPrefix(lines[i], agyTruncPreview) {
			return false
		}
		i++
	}
	if i < len(lines) && agyDurationRe.MatchString(lines[i]) {
		i++
	}
	if i >= len(lines) {
		return false
	}
	m := agyExitRe.FindStringSubmatch(lines[i])
	if m == nil {
		return false
	}
	code, err := strconv.Atoi(m[1])
	return err == nil && code == 0
}

// backgroundMarked fails safe: any key naming "background", at any depth of tool_response, whose value is true, a
// non-empty string or a non-zero number marks the call as backgrounded (Claude Code 2.1.340 sends a top-level
// backgroundTaskId; testdata).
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

// launchTask checks the launch form. The brief path may be wrapped in quotes, backticks, angle brackets or emphasis, may
// start with ~, and may be relative to the main checkout; the agent is an executor only when it names that checkout's
// own brief. Spaces inside a path are matched only from "/" or "~/" on, within one line and one "Brief:" span.
func launchTask(text, main string) (string, bool) {
	m := LaunchRe.FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	re := regexp.MustCompile("Brief:(?:\\s*\\[[^\\]]*\\]\\()?[\\s\"'`*_(<\\[]*((?:(?:/|~/)[^\\n]*?/|[^\\s\"'`*<>()\\[\\]]*/)?\\.horde/tasks/" + regexp.QuoteMeta(m[1]) + "/brief\\.md)")
	linkRe := regexp.MustCompile(`^Brief:\s*\[[^\]]*\]\(`)
	for rest := text; ; {
		i := strings.Index(rest, "Brief:")
		if i < 0 {
			return "", false
		}
		seg := rest[i:]
		skip := len("Brief:")
		if loc := linkRe.FindStringIndex(seg); loc != nil {
			skip = loc[1]
		}
		rest = seg[skip:]
		if next := strings.Index(rest, "Brief:"); next >= 0 {
			seg = seg[:skip+next]
		}
		b := re.FindStringSubmatch(seg)
		if b == nil {
			continue
		}
		path := b[1]
		if r, ok := strings.CutPrefix(path, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", false
			}
			path = filepath.Join(home, r)
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(main, path)
		}
		dir, ok := ownTask(filepath.Clean(path), main, m[1])
		// Stop on a match Base would also have made (no character excluded by Base's path class); continue past any
		// rejected match containing one so a later Brief: line is still read.
		if ok || !strings.ContainsAny(b[1], " \t\r\f\n\"'`*<>()[]") {
			return dir, ok
		}
	}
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

// completionClaim: a stop is a claim of completion only when the last message holds the line `Report: <path>/report.json`
// (claimRe) or carries the agent-deck done sentinel. Every other stop (a question, a wait, a partial status, a mention of
// report.json in passing) is not checked. It is the only reader that decides this from the words of a message.
func completionClaim(last string) bool {
	return claimRe.MatchString(last) ||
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
	problems := report.ReportProblems(taskDir)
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
		files, err := report.Uncommitted(cwd)
		sc.Dirty = err != nil || len(files) > 0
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
	q := repo.ShellWord(taskDir)
	reason := fmt.Sprintf("Stop refused: %s is missing or invalid.\n- %s\n`horde report new %s` creates the skeleton; fill it, then re-check with `horde report check %s` before you finish.",
		filepath.Join(taskDir, "report.json"), strings.Join(problems, "\n- "), q, q)
	if uncommitted { // the report is valid: the report advice above would send the executor in a circle
		reason = "Stop refused: " + problems[0]
	}
	feedback.RecordRefusal(main, sessionID, repo.Str(ev, "agent_id"), taskDir, problems, false)
	out, _ := json.Marshal(map[string]string{"decision": "block", "reason": reason})
	return string(out)
}

// nothingCommitted refuses a session-mode claim whose head has no commit of its own while the tree is not clean: the work is
// only in the tree (often untracked), and the gate and ship act on the recorded head. A clean tree passes: its work may lie
// elsewhere (another checkout, a stash), and so does read-only work (Methodology research or review). A git status that
// fails is no refusal here: the stop check records the tree as dirty, which the gate refuses. A brief that cannot be read is
// one: nothing else would say that the rule was not asked.
func nothingCommitted(taskDir, cwd, head string) []string {
	brief, err := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	if err != nil {
		return []string{"brief.md: " + err.Error()}
	}
	if head == "" {
		return nil
	}
	if m := report.ModeRe.FindSubmatch(brief); m == nil || string(m[1]) != "session" {
		return nil
	}
	info, err := report.ParseBrief(filepath.Join(taskDir, "brief.md"))
	if method, _, _ := strings.Cut(info.Methodology, " "); err != nil || method == "research" || method == "review" {
		return nil
	}
	header, _, _ := bytes.Cut(brief, []byte("\n## ")) // only the header names Base and its branch, as in gate, ship and done
	m := report.BaseRe.FindSubmatch(header)
	if m == nil {
		return nil
	}
	base := string(m[1])
	// Nothing of its own: head is Base (a prefix match needs no lookup, so an abbreviation that became ambiguous still
	// matches; a Base object that is missing cannot be head), or head is already in the Base branch, as after a
	// fast-forward merge of it.
	own := !strings.HasPrefix(head, base)
	if b := report.BaseBranchRe.FindSubmatch(header); own && b != nil && len(b[1]) > 0 {
		branch := strings.TrimPrefix(string(b[1]), "origin/")
		for _, ref := range []string{"refs/remotes/origin/" + branch, "refs/heads/" + branch} {
			if _, err := repo.GitOut("-C", cwd, "merge-base", "--is-ancestor", head, ref); err == nil {
				own = false
				break
			}
		}
	}
	if own {
		return nil
	}
	if st, err := repo.GitOut("-C", cwd, "status", "--porcelain", "--untracked-files=normal"); err != nil || st == "" {
		return nil
	}
	return []string{fmt.Sprintf("nothing committed: head %.7s has no commit beyond Base %s; commit your work on the task branch and claim again (move scratch files to %s or delete them)", head, base, taskDir)}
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
