package gate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

// critique.go: `horde critique` records the plan critique a brief claims (`Plan critique: lead-done (...)`)
// and `horde launch`, `horde adopt` and `horde ship` refuse a lead-done brief whose task dir holds no such record.

const critiqueUsage = "usage: horde critique <task dir> <pgate-agy result.json | workflow run id wf_...> [--stats <file>]"

var workflowRunRe = regexp.MustCompile("^wf_[A-Za-z0-9-]+$")

type critiqueRecord struct {
	Task    string `json:"task"` // base name of the task dir: a record is not reusable across tasks
	TS      string `json:"ts"`
	Kind    string `json:"kind"` // workflow | pgate-agy
	Run     string `json:"run"`  // workflow run id, or the Antigravity conversation id
	Verdict string `json:"verdict"`
	Source  string `json:"source"`
	SHA256  string `json:"sha256"`
	Proven  bool   `json:"proven"`
}

func RunCritique(args []string, stdout, stderr io.Writer) int {
	var pos []string
	stats := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--stats" {
			if i+1 == len(args) {
				fmt.Fprintln(stderr, critiqueUsage)
				return 64
			}
			stats = args[i+1]
			i++
		} else {
			pos = append(pos, args[i])
		}
	}
	if len(pos) != 2 || (stats != "" && workflowRunRe.MatchString(pos[1])) {
		fmt.Fprintln(stderr, critiqueUsage)
		return 64
	}
	taskDir, err := report.ResolveTask(pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "horde: %v\n", err)
		return 1
	}
	var rec critiqueRecord
	if workflowRunRe.MatchString(pos[1]) {
		rec, err = workflowCritique(pos[1])
	} else if _, serr := os.Stat(pos[1]); strings.HasPrefix(pos[1], "wf_") && serr != nil {
		err = fmt.Errorf("%q is not a file and not a well-formed workflow run id (wf_ plus letters, digits, dashes)", pos[1])
	} else {
		rec, err = pgateCritique(pos[1], stats)
	}
	if err != nil {
		fmt.Fprintf(stderr, "horde: %v\n", err)
		return 1
	}
	rec.TS = time.Now().Format(time.RFC3339)
	rec.Task = filepath.Base(taskDir)
	if err := repo.WriteJSON(filepath.Join(taskDir, "plan-critique.json"), rec); err != nil {
		fmt.Fprintf(stderr, "horde: cannot write plan-critique.json: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "recorded %s run %s, verdict %s\n", rec.Kind, rec.Run, rec.Verdict)
	return 0
}

// validVerdict: the only verdicts a finished plan-review-gate run has (254 real completed runs), case-sensitive.
func validVerdict(v string) bool { return v == "proceed" || v == "revise" }

func finishedVerdict(result map[string]any) (string, error) {
	v, _ := result["verdict"].(string)
	if !validVerdict(v) {
		return "", fmt.Errorf("the critique has no finished verdict (%q; proceed or revise expected)", v)
	}
	return v, nil
}

// escapeGlob makes a path literal inside a filepath.Glob pattern.
func escapeGlob(s string) string {
	return strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[").Replace(s)
}

func fileSHA(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// workflowCritique looks the run up in Claude Code's persisted runs: ~/.claude/projects/<dir>/<session>/workflows/<run>.json
// (worktree sessions have their own project dir, so every project dir is searched).
func workflowCritique(run string) (critiqueRecord, error) {
	var rec critiqueRecord
	home, err := os.UserHomeDir()
	if err != nil {
		return rec, err
	}
	root := os.Getenv("CLAUDE_CONFIG_DIR")
	if root == "" {
		root = filepath.Join(home, ".claude")
	}
	var path, sum0 string
	for _, pat := range []string{"*/*/workflows/" + run + ".json", "*/workflows/" + run + ".json"} {
		m, err := filepath.Glob(filepath.Join(escapeGlob(root), "projects", pat))
		if err != nil {
			return rec, fmt.Errorf("bad lookup pattern under %s: %v", root, err)
		}
		for _, p := range m {
			s, err := fileSHA(p)
			if err != nil {
				return rec, err
			}
			if path != "" && s != sum0 {
				return rec, fmt.Errorf("run %s persisted twice with different content (%s, %s)", run, path, p)
			}
			path, sum0 = p, s
		}
	}
	if path == "" {
		return rec, fmt.Errorf("no persisted workflow run %s under %s", run, filepath.Join(root, "projects"))
	}
	var w struct {
		WorkflowName string         `json:"workflowName"`
		Status       string         `json:"status"`
		Result       map[string]any `json:"result"`
	}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &w)
	}
	if err != nil {
		return rec, fmt.Errorf("cannot read %s: %v", path, err)
	}
	if w.WorkflowName != "plan-review-gate" || w.Status != "completed" {
		return rec, fmt.Errorf("%s is workflow %q with status %q, not a completed plan-review-gate", path, w.WorkflowName, w.Status)
	}
	verdict, err := finishedVerdict(w.Result)
	if err != nil {
		return rec, fmt.Errorf("%s: %v", path, err)
	}
	sum := sum0
	return critiqueRecord{Kind: "workflow", Run: run, Verdict: verdict, Source: path, SHA256: sum, Proven: true}, nil
}

// pgateCritique reads a pgate-agy result and its stats file (--stats, else stats.json or <stem>.stats.json beside it).
func pgateCritique(result, stats string) (critiqueRecord, error) {
	var rec critiqueRecord
	var res map[string]any
	data, err := os.ReadFile(result)
	if err == nil {
		err = json.Unmarshal(data, &res)
	}
	if err != nil {
		return rec, fmt.Errorf("cannot read the result %s: %v", result, err)
	}
	verdict, err := finishedVerdict(res)
	if err != nil {
		return rec, fmt.Errorf("%s: %v", result, err)
	}
	if stats == "" {
		dir, stem := filepath.Split(strings.TrimSuffix(result, filepath.Ext(result)))
		for _, c := range []string{dir + stem + ".stats.json", dir + "stats.json"} {
			if _, err := os.Stat(c); err == nil {
				stats = c
				break
			} else if !errors.Is(err, fs.ErrNotExist) {
				return rec, err
			}
		}
		if stats == "" {
			return rec, fmt.Errorf("no stats file next to %s (stats.json or %s.stats.json); pass --stats", result, stem)
		}
	}
	var st struct {
		Status         string `json:"status"`
		Verdict        string `json:"verdict"`
		ConversationID string `json:"conversation_id"`
	}
	sdata, err := os.ReadFile(stats)
	if err == nil {
		err = json.Unmarshal(sdata, &st)
	}
	if err != nil {
		return rec, fmt.Errorf("cannot read the stats %s: %v", stats, err)
	}
	if st.Status != "SUCCESS" || st.ConversationID == "" {
		return rec, fmt.Errorf("%s: status %q, conversation_id %q: the run is not proven finished", stats, st.Status, st.ConversationID)
	}
	if st.Verdict != "" && st.Verdict != verdict {
		return rec, fmt.Errorf("%s says verdict %q but %s says %q: it belongs to another result; pass --stats", stats, st.Verdict, result, verdict)
	}
	sum, err := fileSHA(result)
	if err != nil {
		return rec, err
	}
	return critiqueRecord{Kind: "pgate-agy", Run: st.ConversationID, Verdict: verdict, Source: result, SHA256: sum, Proven: true}, nil
}

// containsToken: run appears in s as a whole id, not inside a longer one.
func containsToken(s, run string) bool {
	id := func(b byte) bool {
		return b == '-' || b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
	}
	for off := 0; ; {
		i := strings.Index(s[off:], run)
		if i < 0 {
			return false
		}
		a, b := off+i, off+i+len(run)
		if (a == 0 || !id(s[a-1])) && (b == len(s) || !id(s[b])) {
			return true
		}
		off = a + 1
	}
}

// CritiqueRefusal is the one check of launch, adopt and ship: "" when the brief needs no recorded critique or the record matches its
// `Plan critique:` line, else the refusal reason.
func CritiqueRefusal(taskDir string) string {
	data, err := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	if err != nil {
		return "the brief cannot be read (" + err.Error() + "), so its Plan critique line cannot be checked"
	}
	line, section := "", ""
	for _, l := range strings.Split(string(data), "\n") {
		if h, ok := strings.CutPrefix(l, "## "); ok {
			section = strings.TrimSpace(h)
			continue
		}
		if section != "Stage owners" { // the same section rule as report.ParseBrief: a Context bullet naming the label is not the line
			continue
		}
		l = strings.ReplaceAll(strings.TrimLeft(strings.TrimSpace(l), "-*>| "), "**", "") // a list, bold, quote or table wrapper does not hide the line
		if len(l) < 13 || !strings.EqualFold(l[:13], "plan critique") {
			continue
		}
		rest := l[13:]
		if rest != "" && (rest[0] >= '0' && rest[0] <= '9' || rest[0] >= 'a' && rest[0] <= 'z' || rest[0] >= 'A' && rest[0] <= 'Z') {
			continue // "Plan critiques..." is another label
		}
		if v := strings.TrimLeft(rest, " \t:|*"); strings.HasPrefix(strings.ToLower(v), "lead-done") {
			line = v
			break
		}
	}
	if line == "" {
		return ""
	}
	hint := "; record it with horde critique " + repo.ShellWord(taskDir) + " <run>"
	path := filepath.Join(taskDir, "plan-critique.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "the brief says the plan critique is lead-done but " + path + " is missing" + hint
	} else if err != nil {
		return "cannot read " + path + ": " + err.Error() + hint
	}
	var rec critiqueRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return path + " does not parse: " + err.Error() + hint
	}
	switch {
	case rec.Run == "":
		return path + " has no run id" + hint
	case !validVerdict(rec.Verdict):
		return fmt.Sprintf("%s holds no finished verdict (%q)%s", path, rec.Verdict, hint)
	case rec.Kind != "workflow" && rec.Kind != "pgate-agy" || !rec.Proven:
		return fmt.Sprintf("%s is not a proven critique record (kind %q, proven %v)%s", path, rec.Kind, rec.Proven, hint)
	case rec.Task != filepath.Base(taskDir):
		return fmt.Sprintf("%s was recorded for task %q, not %q%s", path, rec.Task, filepath.Base(taskDir), hint)
	case !containsToken(line, rec.Run):
		return fmt.Sprintf("the run %s in %s is not named in the brief's Plan critique line%s", rec.Run, path, hint)
	}
	return ""
}
