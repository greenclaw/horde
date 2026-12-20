package executor

// horde model <task dir> <model> [reason...]: switches a running Claude Code executor to another model in place and,
// only when agent-deck proves it, records a model row (with the reason) in sends.jsonl. An Antigravity executor takes an
// agy model id instead (agy_model.go). The brief is not edited: its
// Model line is the launch model, and horde digest reads the switches from sends.jsonl.

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/report"
)

const modelUsage = "usage: horde model <task dir> opus|sonnet|haiku|<agy model id> [reason...]"

func RunModel(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 || args[1] == "" || strings.HasPrefix(args[1], "-") {
		fmt.Fprintln(stderr, modelUsage)
		return 64
	}
	model, reason := args[1], strings.Join(args[2:], " ")
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: model refused: "+format+"\n", a...)
		return 1
	}
	dir, err := report.ResolveTask(args[0])
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil { // the task id is the directory's name, not a link's
		dir = real
	}
	ex, err := findSendExecutor(dir)
	if err != nil {
		return refuse("the executor's session cannot be found: %v", err)
	}
	sess, err := deck.ExecutorSession(ex.tree, ex.claude, filepath.Base(dir), ex.byBranch, "the executor's tree "+ex.tree)
	if err == nil && sess.ID == "" {
		err = fmt.Errorf("no agent-deck session uses %s", ex.tree)
	}
	if err != nil {
		return refuse("the executor's session cannot be found: %v", err)
	}
	shown, err := deck.Run(".", deck.DeckArgs(sess.Profile, "session", "show", sess.ID, "--json")...)
	var d struct {
		Tool    string `json:"tool"`
		Wrapper string `json:"wrapper"`
		Model   string `json:"model"`
	}
	if err == nil {
		if err = json.Unmarshal([]byte(shown), &d); err != nil {
			err = fmt.Errorf("agent-deck session show: %w", err)
		}
	}
	cur, source := "", ""
	if err == nil {
		cur, source, err = current(dir, d.Model)
	}
	switch {
	case err != nil:
		return refuse("session %s cannot be read: %v", sess.ID, err)
	case d.Tool == "antigravity":
		return runAgyModel(dir, sess, model, reason, stdout, stderr)
	case d.Tool != "claude":
		return refuse("session %s is not claude (tool %q)", sess.ID, d.Tool)
	case strings.Contains(d.Wrapper, "kimi-env") || strings.Contains(d.Wrapper, "kimi-k3-env"):
		return refuse("session %s runs through %s, which fixes the model", sess.ID, d.Wrapper)
	case !slices.Contains([]string{"opus", "sonnet", "haiku"}, model):
		return refuse("session %s is claude: opus, sonnet or haiku, not %q", sess.ID, model)
	case cur == model:
		return refuse("session %s already runs %s (%s)", sess.ID, model, source)
	}
	if why := switchModel(dir, sess, model, reason, stderr); why != "" {
		fmt.Fprintf(stderr, "horde: model switch to %s not proven: %s\n", model, why)
		return 1
	}
	fmt.Fprintf(stdout, "model: session %s switched to %s\n", sess.ID, model)
	return 0
}

// current is the executor's model and where that was read. agent-deck's shown model is the truth, except after a
// "set failed" row, when its field is known stale and that row's model is used.
func current(dir, shown string) (model, source string, err error) {
	r, err := lastSwitched(dir)
	if err != nil {
		return "", "", err
	}
	if r.Model != "" && strings.Contains(r.Result, "set failed") {
		return r.Model, "per sends.jsonl, set failed", nil
	}
	return modelFamily(shown), "per agent-deck", nil
}

// modelFamily maps an alias or a full id (claude-sonnet-5-5) to opus, sonnet or haiku; anything else comes back as is.
func modelFamily(m string) string {
	m, _, _ = strings.Cut(m, "[") // opus[1m]
	for _, f := range []string{"opus", "sonnet", "haiku"} {
		if m == f || strings.HasPrefix(m, "claude-"+f+"-") {
			return f
		}
	}
	return m
}
