package hooks

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
)

var (
	// briefPathRe is a path to a task's brief.md in a prompt. A space or a character that prose puts around a path ends it.
	briefPathRe  = regexp.MustCompile("(?:[^\\s\"'`<>()\\[\\]@*=:,;]*/)?\\.horde/tasks/([A-Za-z0-9][A-Za-z0-9._-]*)/brief\\.md\\b")
	agentTypeRe  = regexp.MustCompile(`^[\w:-]+$`)
	agentFrontRe = regexp.MustCompile(`(?s)\A---\r?\n(.*?)\n---`)
	agentKeyRe   = regexp.MustCompile(`(?m)^(name|model):[ \t]*["']?([^\s"'#]+)`)
)

type preToolOutput struct {
	HookSpecificOutput struct {
		HookEventName            string `json:"hookEventName"`
		PermissionDecision       string `json:"permissionDecision"`
		PermissionDecisionReason string `json:"permissionDecisionReason"`
	} `json:"hookSpecificOutput"`
}

// preTool returns the deny decision for an Agent call that starts an executor without a model or a brief in order, or ""
// to let the call pass. A call is an executor's when the profile lists its type in "Executor agent types" (no type is
// general-purpose) or its prompt names a brief under .horde/tasks/. It starts no subprocess and calls no network; an error
// is what it cannot judge, and RunHook lets that call pass.
func preTool(ev map[string]any) (string, error) {
	if repo.Str(ev, "hook_event_name") != "PreToolUse" || repo.Str(ev, "tool_name") != "Agent" {
		return "", nil
	}
	cwd := repo.Str(ev, "cwd")
	main, ok := repo.MainCheckout(cwd)
	if !ok {
		return "", nil
	}
	input, ok := ev["tool_input"].(map[string]any)
	if !ok {
		return "", errors.New("the event has no tool_input object")
	}
	profile, err := os.ReadFile(filepath.Join(main, ".horde", "profile.md"))
	if err != nil {
		return "", err
	}
	why, err := agentRefusal(input, cwd, main, executorTypes(profile))
	if err != nil || why == "" {
		return "", err
	}
	var d preToolOutput
	d.HookSpecificOutput.HookEventName = "PreToolUse"
	d.HookSpecificOutput.PermissionDecision = "deny"
	d.HookSpecificOutput.PermissionDecisionReason = "horde: this Agent call starts an executor and is refused: " + why
	out, err := json.Marshal(d)
	return string(out), err
}

// executorTypes are the agent types of the profile's "Executor agent types" line; "type (note)" counts as type, and
// none, TODO and prose name no type.
func executorTypes(profile []byte) []string {
	line, _ := repo.ProfileLine(profile, "Executor agent types")
	_, v, _ := strings.Cut(line, ":")
	var types []string
	for _, item := range strings.Split(repo.ProfileValue(v), ",") {
		item, _, _ = strings.Cut(strings.TrimSpace(item), " (")
		if t := strings.Trim(item, " \"'`*"); agentTypeRe.MatchString(t) && !strings.EqualFold(t, "none") {
			types = append(types, t)
		}
	}
	return types
}

// agentRefusal says what an executor call lacks, "" when nothing or when the call is not an executor's. With several
// briefs named, one in order is enough. A type the profile does not list may name a brief that is not there: it may be
// asked to write it.
func agentRefusal(input map[string]any, cwd, main string, types []string) (string, error) {
	agent := repo.Str(input, "subagent_type")
	if agent == "" {
		agent = "general-purpose"
	}
	prompt := repo.Str(input, "prompt")
	named := briefPathRe.FindAllStringSubmatch(prompt, -1)
	listed := slices.Contains(types, agent)
	if !listed && len(named) == 0 {
		return "", nil
	}
	if strings.TrimSpace(repo.Str(input, "model")) == "" && !modelForced() && !modelPinned(agent, cwd) {
		return fmt.Sprintf("no model is given and agent type %q pins none, so it would run on this session's model. "+
			"Pass the model parameter (sonnet, opus, haiku), chosen by task class as the delegate skill says.", agent), nil
	}
	first := ""
	for _, m := range named {
		path := findBrief(m[0], m[1], prompt, cwd, main)
		if path == "" {
			continue
		}
		why := EndedTask(filepath.Dir(path))
		if why == "" {
			brief, err := report.ParseBrief(path)
			if err != nil {
				return "", err
			}
			if why = brief.Problem(); why == "" {
				return "", nil
			}
			why += ". Fix " + path + ", then repeat the call"
		}
		if first == "" {
			first = why + "."
		}
	}
	if first != "" || !listed {
		return first, nil
	}
	how := fmt.Sprintf("Write %s with the delegate skill and name that path in the prompt.", filepath.Join(main, ".horde", "tasks", "<ID>", "brief.md"))
	if len(named) > 0 {
		return fmt.Sprintf("brief %s does not exist. %s", named[0][0], how), nil
	}
	return fmt.Sprintf("the profile lists agent type %q as an executor and the prompt names no brief. %s", agent, how), nil
}

// findBrief is the file a brief path in a prompt means, "" when there is none: ~ is the home directory, a relative path
// starts at the main checkout, else at cwd, and main's own brief written out in full counts whatever its path holds
// (a space cuts the match short).
func findBrief(path, id, prompt, cwd, main string) string {
	candidates := []string{path}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, _ := os.UserHomeDir()
		candidates = []string{filepath.Join(home, rest)}
	} else if !filepath.IsAbs(path) {
		candidates = []string{filepath.Join(main, path), filepath.Join(cwd, path)}
	}
	if own := filepath.Join(main, ".horde", "tasks", id, "brief.md"); strings.Contains(prompt, own) {
		candidates = append(candidates, own)
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); !errors.Is(err, fs.ErrNotExist) {
			return c
		}
	}
	return ""
}

// modelForced: with CLAUDE_CODE_SUBAGENT_MODEL_FORCE on, Claude Code takes no model from an Agent call, so asking for one
// would refuse every executor (https://code.claude.com/docs/en/sub-agents, read 2026-12-24).
func modelForced() bool {
	v := strings.ToLower(os.Getenv("CLAUDE_CODE_SUBAGENT_MODEL_FORCE"))
	return v != "" && v != "0" && v != "false"
}

// modelPinned reports whether the definition of agent type name sets a model of its own. The closest definition counts:
// .claude/agents from cwd up to the repository root, then the user's; a plugin agent "<plugin>:<name>" is looked up in the
// plugin cache. Definitions Claude Code gets another way (managed settings, --agents, --add-dir) are not seen: such a call
// needs the model parameter.
func modelPinned(name, cwd string) bool {
	claude, _ := repo.ClaudeConfigDir()
	var dirs []string
	if plugin, _, ok := strings.Cut(name, ":"); ok {
		name = name[strings.LastIndex(name, ":")+1:]
		dirs, _ = filepath.Glob(filepath.Join(claude, "plugins", "cache", "*", plugin, "*", "agents"))
	} else {
		for d := filepath.Clean(cwd); ; d = filepath.Dir(d) {
			dirs = append(dirs, filepath.Join(d, ".claude", "agents"))
			if repo.FileExists(filepath.Join(d, ".git")) || filepath.Dir(d) == d {
				break
			}
		}
		dirs = append(dirs, filepath.Join(claude, "agents"))
	}
	for _, dir := range dirs {
		if real, err := filepath.EvalSymlinks(dir); err == nil { // WalkDir does not follow a linked root
			dir = real
		}
		if model, ok := definedModel(dir, name); ok {
			return model != "" && model != "inherit"
		}
	}
	return false
}

// definedModel is the model of the definition named name anywhere under dir; ok is false when there is none. The
// frontmatter's name identifies an agent, never the file name.
func definedModel(dir, name string) (model string, ok bool) {
	_ = filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil || filepath.Ext(path) != ".md" {
			return nil
		}
		data, _ := os.ReadFile(path)
		front := agentFrontRe.FindSubmatch(data)
		if front == nil {
			return nil
		}
		keys := map[string]string{}
		for _, m := range agentKeyRe.FindAllSubmatch(front[1], -1) {
			keys[string(m[1])] = string(m[2])
		}
		if keys["name"] != name {
			return nil
		}
		model, ok = keys["model"], true
		return fs.SkipAll
	})
	return model, ok
}

// EndedTask is the refusal text for a task dir whose task already ended (closed, or shipped with ok true), else "".
// A failed ship is not ended. Shared by the pre-tool hook, launch and adopt.
func EndedTask(dir string) string {
	state, detail, file, finished := ship.TaskState(dir)
	if !finished {
		return ""
	}
	if detail != "" {
		state += " " + detail
	}
	return fmt.Sprintf("task %s already ended (%s, %s); write the new brief under a new task id", filepath.Base(dir), state, file)
}
