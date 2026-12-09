package gate

// What a headless gate agent did, read from its own transcript: whether it read the change under review. The result
// JSON names the refused calls only; a run whose every call was refused could still answer from guesswork.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"horde/internal/repo"
)

var (
	sessionIDRe  = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	projectDirRe = regexp.MustCompile(`[^A-Za-z0-9]`)
	// a patch header at a line start (git log indents a commit message); a Read shows "<n>\t" before each line
	patchRe     = regexp.MustCompile(`(?m)^diff --git `)
	readPatchRe = regexp.MustCompile(`(?m)^\s*\d+\tdiff --git `)
)

const refusedHead = "Refused calls:"

// claudeConfigDir is CLAUDE_CONFIG_DIR, else ~/.claude.
func claudeConfigDir() (string, error) {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".claude"), err
}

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
	config, err := claudeConfigDir()
	if err != nil {
		return "", err
	}
	p := filepath.Join(config, "projects", projectDirRe.ReplaceAllString(real, "-"), id+".jsonl")
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) { // the directory name is claude's own, and hashed when long; the id alone is unique
		if m, _ := filepath.Glob(filepath.Join(config, "projects", "*", id+".jsonl")); len(m) == 1 {
			return m[0], nil
		}
	}
	return p, nil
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
// tree: git diff, show or log of a range ending at head (git show <head> too) whose output holds a patch, or a Read of a
// file the change touches. A large output is saved to a file and the agent sees a 2 KB preview, so such a call counts
// once a Read of that file shows a patch. A transcript that cannot be found or read is an error: the kind fails closed.
func readTheChange(tree, id, from, head string) error {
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
	calls, saved := map[string]toolItem{}, map[string]bool{}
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
			case c.Name == "Read" && slices.Contains(touched, relTo(real, c.Input.FilePath)),
				c.Name == "Read" && saved[filepath.Clean(c.Input.FilePath)] && readPatchRe.MatchString(resultText(it.Content)):
				return nil
			case c.Name == "Bash" && readsRange(c.Input.Command, trees, fromSHA, head):
				var out struct {
					Saved string `json:"persistedOutputPath"`
				}
				if json.Unmarshal(e.ToolUseResult, &out) == nil && out.Saved != "" { // the preview may end before the patch
					saved[filepath.Clean(out.Saved)] = true
				} else if patchRe.MatchString(resultText(it.Content)) {
					return nil
				}
			}
		}
	}
	return fmt.Errorf("the run did not read the change: no successful git diff, show or log of %.7s..%.7s that printed a patch (a saved large output counts once a Read of its file shows one) and no Read of a changed file", fromSHA, head)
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

// readsRange: cmd is one plain git diff, show or log (optionally git -C <tree>) of from..head; git show <head>, git diff
// <from> <head> and git diff <from> (the tree is clean) count. Whether it printed the change is the output's to say. HEAD is head: the tree is checked to be at head before and after the run.
func readsRange(cmd string, trees []string, from, head string) bool {
	cmd = strings.ReplaceAll(cmd, " 2>&1", "") // stderr joined to the output cuts nothing
	if strings.ContainsAny(cmd, "|;&<>`$\n") { // a pipe or a second command may cut the output
		return false
	}
	f := strings.Fields(cmd)
	for i := range f {
		f[i] = repo.Unquote(f[i])
	}
	if len(f) > 3 && f[0] == "git" && f[1] == "-C" && slices.Contains(trees, filepath.Clean(f[2])) {
		f = append([]string{"git"}, f[3:]...)
	}
	if len(f) < 3 || f[0] != "git" || !slices.Contains([]string{"diff", "show", "log"}, f[1]) {
		return false
	}
	isRev := func(s, sha string) bool { return len(s) >= 7 && strings.HasPrefix(sha, s) }
	isHead := func(s string) bool { return s == "HEAD" || isRev(s, head) }
	var revs []string // git diff's revisions given without ..
	for _, a := range f[2:] {
		if a == "--" {
			break
		}
		x, y, isRange := strings.Cut(a, "..")
		y = strings.TrimPrefix(y, ".") // a...b
		switch {
		case f[1] == "show" && isHead(a), isRange && isRev(x, from) && (y == "" || isHead(y)): // from.. is from..HEAD
			return true
		case f[1] == "diff" && !isRange && !strings.HasPrefix(a, "-"):
			revs = append(revs, a)
		}
	}
	return f[1] == "diff" && len(revs) > 0 && isRev(revs[0], from) && (len(revs) == 1 || len(revs) == 2 && isHead(revs[1]))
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
