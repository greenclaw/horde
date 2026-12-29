package gate

// What a headless gate agent did, read from its own transcript: whether it read the change under review. The result
// JSON names the refused calls only; a run whose every call was refused could still answer from guesswork.

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
)

var (
	sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	// CSI sequences (SGR colours, erase-line, etc.) and BEL/ST-terminated OSC sequences (e.g. OSC 8 hyperlinks)
	ansiRe = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)
	// a git log --graph prefix before a patch header: "| " per active column, plus "  " when the commit's column ended
	// (never the 4-space commit-message indent); a Read shows "<n>\t" before each line
	graphPrefixRe = regexp.MustCompile(`^(?:\| )*(?:  )?`)
	readLineRe    = regexp.MustCompile(`^\s*\d+\t`)
)

const refusedHead = "Refused calls:"

// transcriptPath is where claude keeps the transcript of session id run in dir: <config dir>/projects/<dir with symlinks
// resolved, each character but a letter or a digit made '-'>/<id>.jsonl (seen on a real run, 2026-12-07), else the one
// <id>.jsonl under any project directory (claude hashes a name longer than 200 characters).
func transcriptPath(dir, id string) (string, error) {
	if !sessionIDRe.MatchString(id) {
		return "", fmt.Errorf("the result names no usable session_id (%q), so its transcript cannot be read", id)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	config, err := repo.ClaudeConfigDir()
	if err != nil {
		return "", err
	}
	p := filepath.Join(config, "projects", repo.ProjectDirName(real), id+".jsonl")
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) { // the directory name is claude's own, and hashed when long; the id alone is unique
		if m, _ := filepath.Glob(filepath.Join(config, "projects", "*", id+".jsonl")); len(m) == 1 {
			return m[0], nil
		}
	}
	return p, nil
}

// newSession is a fresh id (a version 4 uuid) for a claude run in dir and the transcript path that id gives, so that the
// run can be watched while it goes (claude 2.1.358 writes the file from the first seconds on, 2026-12-24). Both are ""
// when the path is not known before the run: an error, a relative CLAUDE_CONFIG_DIR (claude, started in dir, resolves it
// from there), or a directory name over 200 characters, which claude hashes.
func newSession(dir string) (id, path string) {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails: crypto/rand ends the program instead
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	id = fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
	path, err := transcriptPath(dir, id)
	if err != nil || !filepath.IsAbs(path) || len(filepath.Base(filepath.Dir(path))) > 200 {
		return "", ""
	}
	return id, path
}

// toolItem is one tool_use or tool_result entry of a transcript message.
type toolItem struct {
	Type, ID, Name string
	Input          struct {
		Command  string `json:"command"`
		FilePath string `json:"file_path"`
	}
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage // a tool_result's output: a string or text blocks
}

// resultText is the text of a tool_result's content.
func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct{ Text string }
	_ = json.Unmarshal(raw, &blocks) // neither form: no text, so no patch
	var b strings.Builder
	for _, x := range blocks {
		b.WriteString(x.Text)
	}
	return b.String()
}

// readTheChange is nil when the transcript of session id shows a successful call that read the change from..head in
// tree: git diff, show or log of a range ending at head (git show <head> too) whose output holds a patch, a git diff
// of any revision to head whose output holds the patch header of a file the change touches, or a Read of a file the
// change touches. A large output is saved to a file and the agent sees a 2 KB preview, so such a call counts once a
// Read of that file shows a patch (a touched file's patch header for the wider diff). A transcript that cannot be
// found or read is an error: the kind fails closed.
//
// Each of merges, the merges the prompt names, must be read too: a git show --remerge-diff of it without a path that
// printed a patch.
func readTheChange(tree, id, from, head string, merges []string) error {
	path, err := transcriptPath(tree, id)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("the run's transcript is unreadable: %w", err)
	}
	defer f.Close()
	fromSHA, err := repo.GitOut("-C", tree, "rev-parse", "--verify", from+"^{commit}")
	if err != nil {
		return err
	}
	names, err := repo.GitOut("-C", tree, "diff", "--name-only", "-z", from+".."+head) // -z: a name is never quoted
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(tree)
	if err != nil {
		return err
	}
	trees := []string{filepath.Clean(tree), real}
	touched := slices.DeleteFunc(strings.Split(names, "\x00"), func(s string) bool { return s == "" }) // "" is relTo's outside
	// the ends of the touched files' patch header lines, as git prints them: the new side's name (--name-only lists a
	// renamed file by it)
	headers := []string{}
	for _, p := range touched {
		headers = append(headers, " b/"+p, ` "b/`+gitQuote(p)+`"`)
	}
	calls := map[string]toolItem{}
	saved := map[string]savedRead{} // saved: the file of a large output, and how its patch headers should be matched
	change, unread := false, slices.Clone(merges)
	seen := func(merge string) (all bool) { // "": the change from..head
		if merge == "" {
			change = true
		} else {
			unread = slices.DeleteFunc(unread, func(m string) bool { return m == merge })
		}
		return change && len(unread) == 0
	}
	for dec := json.NewDecoder(f); ; {
		var e struct {
			Type          string
			Message       struct{ Content json.RawMessage }
			ToolUseResult json.RawMessage `json:"toolUseResult"`
		}
		if err := dec.Decode(&e); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("the run's transcript %s is unreadable: %w", path, err)
		}
		var items []toolItem
		if json.Unmarshal(e.Message.Content, &items) != nil { // the prompt is a string; other entries carry no message
			continue
		}
		for _, it := range items {
			switch c := calls[it.ToolUseID]; {
			case e.Type == "assistant" && it.Type == "tool_use":
				calls[it.ID] = it
			case e.Type != "user" || it.Type != "tool_result" || it.IsError:
			case c.Name == "Read" && slices.Contains(touched, relTo(real, c.Input.FilePath)):
				if seen("") {
					return nil
				}
			case c.Name == "Read" && readsSaved(saved, c.Input.FilePath, resultText(it.Content), headers):
				if seen(saved[filepath.Clean(c.Input.FilePath)].merge) {
					return nil
				}
			case c.Name == "Bash":
				exact, wide := readsRange(c.Input.Command, trees, fromSHA, head)
				merge := remergeOf(c.Input.Command, trees, head, merges)
				if !exact && !wide && merge == "" {
					continue
				}
				exact = exact || merge != ""
				var out struct {
					Saved string `json:"persistedOutputPath"`
				}
				text := resultText(it.Content)
				graph := exact && isGraphLog(c.Input.Command)
				if json.Unmarshal(e.ToolUseResult, &out) == nil && out.Saved != "" { // the preview may end before the patch
					saved[filepath.Clean(out.Saved)] = savedRead{wide: !exact, graph: graph, merge: merge}
				} else if (exact && hasPatch(text, false, graph) || !exact && patchOf(text, headers, false)) && seen(merge) {
					return nil
				}
			}
		}
	}
	if change {
		return fmt.Errorf("the run did not read what a merge dropped: no successful git show --remerge-diff %.7s, without a path, that printed a patch", unread[0])
	}
	return fmt.Errorf("the run did not read the change: no successful git diff, show or log of %.7s..%.7s that printed a patch (a saved large output counts once a Read of its file shows one) and no Read of a changed file", fromSHA, head)
}

type savedRead struct {
	wide, graph bool
	merge       string // remergeOf the command
}

// readsSaved: the file a Read shows is a saved large output of a reading call, and the Read shows a patch: any for
// the exact range, a touched file's for the wider diff.
func readsSaved(saved map[string]savedRead, path, text string, headers []string) bool {
	s, ok := saved[filepath.Clean(path)]
	return ok && (!s.wide && hasPatch(text, true, s.graph) || s.wide && patchOf(text, headers, true))
}

// isGraphLog reports whether a command accepted by readsRange is git log with --graph before --.
func isGraphLog(cmd string) bool {
	f := shellWords(cmd)
	if len(f) > 3 && f[0] == "git" && f[1] == "-C" {
		f = append([]string{"git"}, f[3:]...)
	}
	if len(f) < 3 || f[0] != "git" || f[1] != "log" {
		return false
	}
	graph := false
	for _, a := range f[2:] {
		if a == "--" {
			break
		}
		switch a {
		case "--graph":
			graph = true
		case "--no-graph":
			graph = false
		}
	}
	return graph
}

// hasPatch: a line of text is a patch header, after stripping ANSI escape codes and, when graph is true, any git log
// --graph prefix (git log indents a commit message by 4 spaces); numbered is a Read's output, "<n>\t" before each line.
func hasPatch(text string, numbered, graph bool) bool {
	for _, line := range strings.Split(text, "\n") {
		if line, ok := stripPatchPrefix(line, numbered, graph); ok && strings.HasPrefix(line, "diff --git ") {
			return true
		}
	}
	return false
}

// patchOf: a line of text is a patch header (after stripping ANSI escape codes) that ends with one of ends;
// numbered is a Read's output, "<n>\t" before each line.
func patchOf(text string, ends []string, numbered bool) bool {
	for _, line := range strings.Split(text, "\n") {
		if line, ok := stripPatchPrefix(line, numbered, false); ok && strings.HasPrefix(line, "diff --git ") &&
			slices.ContainsFunc(ends, func(e string) bool { return strings.HasSuffix(line, e) }) {
			return true
		}
	}
	return false
}

func stripPatchPrefix(line string, numbered, graph bool) (string, bool) {
	if numbered {
		n := readLineRe.FindStringIndex(line)
		if n == nil {
			return "", false
		}
		line = line[n[1]:]
	}
	line = ansiRe.ReplaceAllString(line, "")
	if graph {
		if n := graphPrefixRe.FindStringIndex(line); n != nil {
			line = line[n[1]:]
		}
	}
	return line, true
}

// gitQuote is p as git quotes a path with core.quotePath on (its default) inside the quotes: a backslash before " and
// \, C escapes for \a to \r, octal escapes for the other bytes outside printable ASCII.
func gitQuote(p string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c >= '\a' && c <= '\r':
			b.WriteByte('\\')
			b.WriteByte("abtnvfr"[c-'\a'])
		case c < 0x20 || c >= 0x7f:
			fmt.Fprintf(&b, `\%03o`, c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// relTo is p relative to the resolved tree real, "" when it is outside.
func relTo(real, p string) string {
	if rp, err := filepath.EvalSymlinks(p); err == nil {
		p = rp
	}
	if rel, err := filepath.Rel(real, p); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return rel
	}
	return ""
}

// readQuoted reads one '...' or "..." segment starting at cmd[*i] (inside double quotes only \" and \\ are unescaped).
func readQuoted(cmd string, i *int) (string, bool) {
	if cmd[*i] == '\'' {
		*i++
		start := *i
		end := strings.IndexByte(cmd[start:], '\'')
		if end < 0 {
			return "", false
		}
		*i = start + end + 1
		return cmd[start : start+end], true
	}
	*i++
	var b strings.Builder
	for *i < len(cmd) {
		switch cmd[*i] {
		case '\\':
			if *i+1 >= len(cmd) || cmd[*i+1] != '"' && cmd[*i+1] != '\\' {
				return "", false
			}
			b.WriteByte(cmd[*i+1])
			*i += 2
		case '"':
			*i++
			return b.String(), true
		default:
			b.WriteByte(cmd[*i])
			*i++
		}
	}
	return "", false
}

// allowedMixedPrefix reports whether a bare prefix before a quoted segment is a git long option value
// (--name=[sub:]<quoted>) or short option value (-S<quoted>).
func allowedMixedPrefix(p string) bool {
	if strings.HasPrefix(p, "--") {
		name, _, ok := strings.Cut(p[2:], "=")
		return ok && name != ""
	}
	return len(p) == 2 && p[0] == '-' && (p[1] >= 'A' && p[1] <= 'Z' || p[1] >= 'a' && p[1] <= 'z')
}

// shellWords splits cmd on ASCII whitespace, keeping a single whole-word '...' or "..." segment together (inside
// double quotes only \" and \\ are unescaped; single-quoted segments may chain POSIX escaped apostrophes), accepting
// --flag=[sub:]<quoted> and -X<quoted> before --, and allowing bare/quoted segments in pathspecs after --. It returns
// nil on an unclosed quote, a backslash outside quotes or before any other byte inside double quotes, or any other word
// mixing quoted and bare parts.
func shellWords(cmd string) []string {
	isSpace := func(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }
	var words []string
	afterDashDash := false
	for i := 0; i < len(cmd); {
		for i < len(cmd) && isSpace(cmd[i]) {
			i++
		}
		if i == len(cmd) {
			break
		}
		if afterDashDash {
			var b strings.Builder
			for i < len(cmd) && !isSpace(cmd[i]) {
				switch cmd[i] {
				case '\\':
					return nil
				case '\'', '"':
					q, ok := readQuoted(cmd, &i)
					if !ok {
						return nil
					}
					b.WriteString(q)
				default:
					b.WriteByte(cmd[i])
					i++
				}
			}
			words = append(words, b.String())
			continue
		}
		start := i
		for i < len(cmd) && !isSpace(cmd[i]) && cmd[i] != '\'' && cmd[i] != '"' && cmd[i] != '\\' {
			i++
		}
		if i < len(cmd) && cmd[i] == '\\' {
			return nil
		}
		prefix := cmd[start:i]
		if i == len(cmd) || isSpace(cmd[i]) {
			if prefix == "--" {
				afterDashDash = true
			}
			words = append(words, prefix)
			continue
		}
		if prefix != "" && !allowedMixedPrefix(prefix) {
			return nil
		}
		wasSingle := cmd[i] == '\''
		quoted, ok := readQuoted(cmd, &i)
		if !ok {
			return nil
		}
		var b strings.Builder
		b.WriteString(prefix)
		b.WriteString(quoted)
		for wasSingle && strings.HasPrefix(cmd[i:], "\\''") {
			b.WriteByte('\'')
			i += 2
			quoted, ok = readQuoted(cmd, &i)
			if !ok {
				return nil
			}
			b.WriteString(quoted)
		}
		if i < len(cmd) && !isSpace(cmd[i]) {
			return nil
		}
		words = append(words, b.String())
	}
	return words
}

// hasShellMeta reports whether cmd contains a shell separator, redirect, command substitution, or line break
// outside quotes (or command substitution/line breaks inside double quotes, or line breaks anywhere).
func hasShellMeta(cmd string) bool {
	inSingle, inDouble := false, false
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case c == '\r' || c == '\n':
			return true
		case inSingle:
			if c == '\'' {
				if strings.HasPrefix(cmd[i:], "'\\''") {
					i += 3
					continue
				}
				inSingle = false
			}
		case inDouble:
			switch c {
			case '\\':
				i++ // skip escaped byte; shellWords validates the escape
			case '"':
				inDouble = false
			case '`', '$':
				return true
			}
		default:
			switch c {
			case '\'':
				inSingle = true
			case '"':
				inDouble = true
			case '|', ';', '&', '<', '>', '`', '$':
				return true
			}
		}
	}
	return false
}

// gitWords are the words of cmd, one plain git command (git -C <tree> made plain git); nil for a pipe, a second
// command, or quoting shellWords rejects.
func gitWords(cmd string, trees []string) []string {
	cmd = strings.ReplaceAll(cmd, " 2>&1", "") // stderr joined to the output cuts nothing
	if hasShellMeta(cmd) {
		return nil
	}
	f := shellWords(cmd)
	if len(f) > 3 && f[0] == "git" && f[1] == "-C" && slices.Contains(trees, filepath.Clean(f[2])) {
		f = append([]string{"git"}, f[3:]...)
	}
	return f
}

// isRev: s abbreviates the commit id sha.
func isRev(s, sha string) bool { return len(s) >= 7 && strings.HasPrefix(sha, s) }

// remergeOf is the one of merges that cmd, a plain git show --remerge-diff of it alone and without a path, prints; ""
// for any other command. HEAD is head.
func remergeOf(cmd string, trees []string, head string, merges []string) string {
	f := gitWords(cmd, trees)
	if len(f) < 4 || f[0] != "git" || f[1] != "show" || !slices.Contains(f, "--remerge-diff") {
		return ""
	}
	pos := slices.DeleteFunc(slices.Clone(f[2:]), func(a string) bool { return a != "--" && strings.HasPrefix(a, "-") })
	if len(pos) == 2 && pos[1] == "--" { // no path follows
		pos = pos[:1]
	}
	if len(pos) != 1 {
		return ""
	}
	i := slices.IndexFunc(merges, func(m string) bool { return isRev(pos[0], m) || pos[0] == "HEAD" && m == head })
	if i < 0 {
		return ""
	}
	return merges[i]
}

// readsRange: exact when cmd is one plain git diff, show or log (optionally git -C <tree>) of from..head; git show
// <head>, git diff <from> <head> and git diff <from> (the tree is clean) count. wide when it is instead a plain git diff
// of any revision to head (<any> <head>, <any>..<head>, <any>...<head>, then paths with or without --) without
// --no-index or --output; the left side is not resolved. Whether it printed
// the change is the output's to say. HEAD is head: the tree is checked to be at head before and after the run.
func readsRange(cmd string, trees []string, from, head string) (exact, wide bool) {
	f := gitWords(cmd, trees)
	if len(f) < 3 || f[0] != "git" || !slices.Contains([]string{"diff", "show", "log"}, f[1]) {
		return false, false
	}
	isHead := func(s string) bool { return s == "HEAD" || isRev(s, head) }
	if f[1] == "show" && slices.Contains(f, "--remerge-diff") {
		return false, false // what a merge's author decided (remergeOf), not the range
	}
	var revs, pos []string // git diff's revisions given without .., and every revision, range or path in order
	other := false         // an option that reads no revisions or writes the patch elsewhere
	for _, a := range f[2:] {
		if a == "--" {
			break
		}
		x, y, isRange := strings.Cut(a, "..")
		y = strings.TrimPrefix(y, ".") // a...b
		switch {
		case f[1] == "show" && isHead(a), isRange && isRev(x, from) && (y == "" || isHead(y)): // from.. is from..HEAD
			return true, false
		case f[1] == "diff" && strings.HasPrefix(a, "-"):
			other = other || a == "--no-index" || strings.HasPrefix(a, "--output")
		case f[1] == "diff":
			pos = append(pos, a)
			if !isRange {
				revs = append(revs, a)
			}
		}
	}
	if f[1] != "diff" {
		return false, false
	}
	if len(revs) > 0 && isRev(revs[0], from) && (len(revs) == 1 || len(revs) == 2 && isHead(revs[1])) {
		return true, false
	}
	// wide: <any>..<head> or <any> <head> first, then only paths (no -- needed)
	if other || len(pos) == 0 || slices.ContainsFunc(pos[1:], func(s string) bool { return strings.Contains(s, "..") }) {
		return false, false
	}
	if x, y, isRange := strings.Cut(pos[0], ".."); isRange {
		return false, x != "" && (strings.TrimPrefix(y, ".") == "" || isHead(strings.TrimPrefix(y, ".")))
	}
	return false, len(pos) >= 2 && isHead(pos[1])
}

// withRefused adds the section "Refused calls" to a reviewer's answer, before it is written and recorded: the recorded
// copy is checked by its sha256 on every later run and at ship. An answer with a section of its own gets gate's after
// it, "(none)" when nothing was refused, so the last section, which the summary reads, is always gate's.
func withRefused(answer string, refused []string, err error) (string, error) {
	if err != nil || len(refused) == 0 && !strings.Contains("\n"+answer+"\n", "\n"+refusedHead+"\n") {
		return answer, err
	}
	answer += "\n\n" + refusedHead
	for _, r := range refused {
		answer += "\n- " + repo.OneLine(r, 120)
	}
	if len(refused) == 0 {
		answer += "\n(none)"
	}
	return answer, nil
}

// refusedNote is the summary's " (<n> refused: <first call>)" read back from a report's section, "" without one.
func refusedNote(report string) string {
	head := "\n" + refusedHead + "\n"
	i := strings.LastIndex(report, head) // gate's own section is the last one: an answer may quote the line
	if i < 0 {
		return ""
	}
	var calls []string
	for _, line := range strings.Split(report[i+len(head):], "\n") {
		if c, ok := strings.CutPrefix(line, "- "); ok {
			calls = append(calls, c)
		} else if strings.TrimSpace(line) != "" {
			break
		}
	}
	return refusedCount(calls)
}

func refusedCount(calls []string) string {
	if len(calls) == 0 {
		return ""
	}
	return fmt.Sprintf(" (%d refused: %s)", len(calls), repo.OneLine(calls[0], 80))
}
