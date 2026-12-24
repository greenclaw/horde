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
	// briefLineRe is the launch form's "Brief: <path>/brief.md", the path perhaps wrapped in quotes, emphasis, angle brackets or a link.
	// A brief path anywhere else is a citation. A path with a space is read only from the root on.
	briefLineRe = regexp.MustCompile("\\bBrief:(?:[ \\t]*\\[[^\\]\\n]*\\]\\()?[ \\t\"'`*_(\\[]*(?:<?(/[^\\n]*?/brief\\.md)|([^\\s\"'`*()\\[\\]]*/brief\\.md))\\b")
	// quotedFormRe is the form itself quoted in a text: its whole directory is one placeholder. A placeholder inside a
	// longer path is a launch form filled in badly.
	quotedFormRe = regexp.MustCompile(`^(<[^<>/]*>|\.\.\.)/brief\.md$`)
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
// general-purpose) or its prompt has the launch form's "Brief: <path>/brief.md"; a prompt that only cites a brief (a
// review, a fact-check) is none. It starts no subprocess and calls no network; an error is what it cannot judge, and
// RunHook lets that call pass.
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
// "Brief:" lines every brief must be in order.
func agentRefusal(input map[string]any, cwd, main string, types []string) (string, error) {
	agent := repo.Str(input, "subagent_type")
	if agent == "" {
		agent = "general-purpose"
	}
	briefs := briefPaths(repo.Str(input, "prompt"), cwd, main)
	if len(briefs) == 0 && !slices.Contains(types, agent) {
		return "", nil
	}
	if strings.TrimSpace(repo.Str(input, "model")) == "" && !modelForced() && !modelPinned(agent, cwd) {
		return fmt.Sprintf("no model is given and agent type %q pins none, so it would run on this session's model. "+
			"Pass the model parameter (sonnet, opus, haiku), chosen by task class as the delegate skill says.", agent), nil
	}
	if len(briefs) == 0 {
		return fmt.Sprintf("the profile lists agent type %q as an executor and the prompt has no \"Brief: <path>\" line. Write %s with the delegate skill "+
			"and put \"Task <ID>: implement. Brief: <its absolute path>\" in the prompt.", agent, filepath.Join(main, ".horde", "tasks", "<ID>", "brief.md")), nil
	}
	for _, path := range briefs {
		if !exists(path) {
			return fmt.Sprintf("brief %s does not exist: write the absolute path of the task's brief.md after \"Brief:\" (~ and variables are not expanded).", path), nil
		}
		if why := EndedTask(filepath.Dir(path)); why != "" {
			return why + ".", nil
		}
		brief, err := report.ParseBrief(path)
		if err != nil {
			return "", err
		}
		if why := brief.Problem(); why != "" {
			return why + ". Fix " + path + ", then repeat the call.", nil
		}
	}
	return "", nil
}

// briefPaths are the paths behind each "Brief:" of a prompt. A relative one starts at the main checkout, else at cwd. A
// match that is no file is dropped when it may be a sentence that ends in another path (a space in it, the main checkout's
// own path aside) or is the quoted form alone ("<path>/brief.md", ".../brief.md").
func briefPaths(prompt, cwd, main string) []string {
	var paths []string
	for _, m := range briefLineRe.FindAllStringSubmatch(prompt, -1) {
		path := m[1] + m[2] // an absolute one or a relative one
		if (strings.ContainsAny(strings.TrimPrefix(path, main+"/"), " \t") || quotedFormRe.MatchString(path)) && !exists(path) {
			continue
		}
		if !filepath.IsAbs(path) {
			for _, dir := range []string{main, cwd} {
				if exists(filepath.Join(dir, path)) {
					path = filepath.Join(dir, path)
					break
				}
			}
		}
		paths = append(paths, path)
	}
	return paths
}

// exists is false only for a file proven missing: one that cannot be looked at is an error for its reader.
func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// modelForced: with CLAUDE_CODE_SUBAGENT_MODEL_FORCE on, Claude Code takes no model from an Agent call, so asking for one
// would refuse every executor (https://code.claude.com/docs/en/sub-agents, read 2026-12-24).
func modelForced() bool {
	v := strings.ToLower(os.Getenv("CLAUDE_CODE_SUBAGENT_MODEL_FORCE"))
	return v != "" && v != "0" && v != "false"
}

// modelPinned reports whether the definition of agent type name sets a model of its own. The closest definition counts:
// .claude/agents from cwd up to the repository root, then the user's. A plugin agent "<plugin>:<name>" is looked up in the
// plugin cache; which cached version is active is not read, so versions that disagree pin nothing. Definitions Claude Code
// gets another way (managed settings, --agents, --add-dir) are not seen: such a call needs the model parameter.
func modelPinned(name, cwd string) bool {
	claude, _ := repo.ClaudeConfigDir()
	var dirs []string
	plugin, _, isPlugin := strings.Cut(name, ":")
	if isPlugin {
		name = name[strings.LastIndex(name, ":")+1:]
		dirs, _ = filepath.Glob(filepath.Join(claude, "plugins", "cache", "*", plugin, "*", "agents"))
	} else {
		for d := filepath.Clean(cwd); ; d = filepath.Dir(d) {
			dirs = append(dirs, filepath.Join(d, ".claude", "agents"))
			if exists(filepath.Join(d, ".git")) || filepath.Dir(d) == d {
				break
			}
		}
		dirs = append(dirs, filepath.Join(claude, "agents"))
	}
	var models []string
	for _, dir := range dirs {
		if real, err := filepath.EvalSymlinks(dir); err == nil { // WalkDir does not follow a linked root
			dir = real
		}
		if model, ok := definedModel(dir, name); ok {
			models = append(models, model)
			if !isPlugin {
				break
			}
		}
	}
	models = slices.Compact(models)
	return len(models) == 1 && models[0] != "" && models[0] != "inherit"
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
