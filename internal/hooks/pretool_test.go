package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

const goodBrief = "# Task T1: x\n\n## Run config\nMode: subagent\nMethodology: dev\nModel: sonnet | opus          Effort: low | high\n" +
	"Setup: `a | b`\n\n## Stage owners\nImplement:  executor   <!-- executor | lead -->\n\n## Done when\n- `go test ./...` passes\n"

// preToolDeny runs one PreToolUse event of an Agent call and returns the deny reason, "" when the call passes.
func preToolDeny(t *testing.T, cwd string, input map[string]any) string {
	t.Helper()
	code, out := hookRun(t, "pre-tool", testkit.Event(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Agent", "cwd": cwd, "tool_input": input}))
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if out == "" {
		return ""
	}
	var d struct {
		HookSpecificOutput struct{ HookEventName, PermissionDecision, PermissionDecisionReason string }
	}
	if err := json.Unmarshal([]byte(out), &d); err != nil || d.HookSpecificOutput.HookEventName != "PreToolUse" || d.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatalf("not a deny decision (%v): %q", err, out)
	}
	return d.HookSpecificOutput.PermissionDecisionReason
}

// preToolRepo is a horde repository whose profile lists types, with goodBrief (changed by replace pairs) as task T1.
func preToolRepo(t *testing.T, types string, replace ...string) (mainDir, brief string) {
	t.Helper()
	mainDir, taskDir := testkit.TaskFixture(t)
	testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), "Executor agent types (an Agent call with one of these needs a brief): "+types+"\n")
	brief = filepath.Join(taskDir, "brief.md")
	testkit.Write(t, brief, strings.NewReplacer(replace...).Replace(goodBrief))
	return mainDir, brief
}

func TestPreToolWhichCallsAreExecutors(t *testing.T) {
	for _, c := range []struct {
		types, agent, prompt string
		want                 string // in the reason; "" passes
	}{
		{"none <!-- derived: no default -->", "Explore", "find x", ""},
		{"none", "", "find x", ""},
		{"none yet", "none", "find x", ""},
		{"none", "Explore", "Task T1: go. Brief: BRIEF", "no model"},
		{"none", "Explore", "Task T1: go. **Brief:** `BRIEF`", "no model"},
		{"none", "Explore", "Review the diff. Brief (the spec): BRIEF", ""},
		{"none", "Explore", "Check BRIEF against the code", ""},
		{"none", "Explore", "Brief: read docs/a.md, then BRIEF", ""},
		{"none", "Explore", "Brief: /docs/a.md, then BRIEF", ""},
		{"none", "Explore", "Is the form `Brief: <path>/brief.md` documented?", ""},
		{"none", "Explore", "Quote the line Brief: .../brief.md", ""},
		{"none", "Explore", "Task T1: go. Brief: <BRIEF>", "no model"},
		{"implementer", "implementer", "Brief: <path>/brief.md", "no model"},
		{"TODO, e.g. implementer", "implementer", "go", ""},
		{"implementer", "implementer", "go", "no model"},
		{"`other`, implementer (small fixes)", "implementer", "go", "no model"},
		{"`implementer`, `other`", "implementer", "go", "no model"},
		{"plug:impl", "plug:impl", "go", "no model"},
		{"implementer", "Explore", "go", ""},
		{"general-purpose", "", "go", "no model"},
	} {
		mainDir, brief := preToolRepo(t, c.types)
		in := map[string]any{"prompt": strings.ReplaceAll(c.prompt, "BRIEF", brief)}
		if c.agent != "" {
			in["subagent_type"] = c.agent
		}
		if got := preToolDeny(t, mainDir, in); (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

func TestPreToolBrief(t *testing.T) {
	for name, c := range map[string]struct {
		prompt  string
		replace []string
		want    string
	}{
		"complete":           {"Task T1: go. Brief: BRIEF", nil, ""},
		"no space, bold":     {"Task T1: go. Brief:**BRIEF**.", nil, ""},
		"link":               {"Brief: [brief](BRIEF)", nil, ""},
		"relative":           {"Brief: .horde/tasks/T1/brief.md", nil, ""},
		"other as context":   {"Task T1: go. Brief: BRIEF. Context: .horde/tasks/T3/brief.md", nil, ""},
		"every line counts":  {"Brief: BRIEF\nBrief: .horde/tasks/T3/brief.md", nil, "Methodology"},
		"no brief":           {"go", nil, "no \"Brief: <path>\" line"},
		"only cited":         {"go, see BRIEF", nil, "no \"Brief: <path>\" line"},
		"only a placeholder": {"Brief: <path>/brief.md", nil, "no \"Brief: <path>\" line"},
		"angle brackets":     {"Brief: <BRIEF>", nil, ""},
		"missing file":       {"Brief: .horde/tasks/T9/brief.md", nil, ".horde/tasks/T9/brief.md does not exist"},
		"shell variable":     {"Brief: $MAIN/.horde/tasks/T1/brief.md", nil, "$MAIN/.horde/tasks/T1/brief.md does not exist"},
		"home directory":     {"Brief: ~/.horde/tasks/T1/brief.md", nil, "does not exist"},
		"setup with a pipe":  {"Brief: BRIEF", []string{"Setup: `a | b`", "Setup: a | tee log"}, ""},
		"pipe in a note":     {"Brief: BRIEF", []string{"executor   <!--", "executor (every lead | none line)   <!--"}, ""},
		"pipe in a sentence": {"Brief: BRIEF", []string{"executor   <!--", "executor, checks a | b lines   <!--"}, ""},
		"methodology":        {"Brief: BRIEF", []string{"Methodology: dev", "Methodology: dev | research"}, "Methodology"},
		"stage owners":       {"Brief: BRIEF", []string{"## Stage owners", "## Owners"}, "Stage owners"},
		"done when":          {"Brief: BRIEF", []string{"## Done when", "## Checks"}, "Done when"},
		"alternative": {"Brief: BRIEF", []string{"Mode: subagent", "Mode: session | subagent", "executor   <!--", "lead | executor   <!--"},
			"alternatives for Mode, Implement"},
	} {
		mainDir, brief := preToolRepo(t, "implementer", c.replace...)
		for id, text := range map[string]string{"T3": "# Task T3: a draft\n"} {
			if err := os.MkdirAll(filepath.Join(mainDir, ".horde", "tasks", id), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(mainDir, ".horde", "tasks", id, "brief.md"), text)
		}
		in := map[string]any{"subagent_type": "implementer", "model": "sonnet", "prompt": strings.ReplaceAll(c.prompt, "BRIEF", brief)}
		if got := preToolDeny(t, mainDir, in); (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A launch form with a wrong path would start the executor blind, whatever its type.
func TestPreToolUnlistedTypeWithAMissingBrief(t *testing.T) {
	mainDir, _ := preToolRepo(t, "none")
	for _, path := range []string{"/no/such/brief.md", "<main>/.horde/tasks/T9/brief.md", "/no/.horde/tasks/<ID>/brief.md", ".../tasks/T9/brief.md"} {
		if got := preToolDeny(t, mainDir, map[string]any{"model": "opus", "prompt": "Task T9: go. Brief: " + path}); !strings.Contains(got, path+" does not exist") {
			t.Errorf("%s: %q", path, got)
		}
	}
	if got := preToolDeny(t, mainDir, map[string]any{"model": "opus", "prompt": "write .horde/tasks/T9/brief.md"}); got != "" {
		t.Error(got)
	}
}

func TestPreToolPathWithASpace(t *testing.T) {
	mainDir, _ := preToolRepo(t, "implementer")
	spaced := filepath.Join(filepath.Dir(mainDir), "my main")
	if err := os.Rename(mainDir, spaced); err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"subagent_type": "implementer", "model": "sonnet", "prompt": "Brief: " + filepath.Join(spaced, ".horde", "tasks", "T1", "brief.md")}
	if got := preToolDeny(t, spaced, in); got != "" {
		t.Error(got)
	}
	testkit.Write(t, filepath.Join(spaced, ".horde", "profile.md"), "Executor agent types: none\n")
	missing := filepath.Join(spaced, ".horde", "tasks", "T9", "brief.md")
	if got := preToolDeny(t, spaced, map[string]any{"model": "opus", "prompt": "Task T9: go. Brief: " + missing}); !strings.Contains(got, missing+" does not exist") {
		t.Errorf("missing brief: %q", got)
	}
	if got := preToolDeny(t, spaced, map[string]any{"prompt": "Brief: " + spaced + "/docs/a.md, then " + missing}); got != "" {
		t.Errorf("a sentence: %q", got)
	}
}

func TestPreToolEndedTask(t *testing.T) {
	for file, c := range map[string]struct{ body, want string }{
		"closed.json": {`{"reason":"superseded"}`, "already ended (closed superseded"},
		"ship.json":   {`{"ok":true,"pr":7}`, "already ended (shipped pr:#7"},
		"other":       {"", ""},
	} {
		mainDir, brief := preToolRepo(t, "none")
		testkit.Write(t, filepath.Join(filepath.Dir(brief), file), c.body)
		got := preToolDeny(t, mainDir, map[string]any{"model": "opus", "prompt": "Brief: " + brief})
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", file, got)
		}
		if got := preToolDeny(t, mainDir, map[string]any{"prompt": "Review the diff against " + brief}); got != "" {
			t.Errorf("%s: a citation is refused: %q", file, got)
		}
	}
}

func TestPreToolModelPinnedByTheDefinition(t *testing.T) {
	claude := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	mainDir, brief := preToolRepo(t, "none")
	put := func(content string, parts ...string) {
		t.Helper()
		path := filepath.Join(parts...)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, path, content)
	}
	def := func(name, model string) string { return "---\nname: " + name + "\nmodel: " + model + "\n---\nbody\n" }
	put(def("pinned", "\"sonnet\""), mainDir, ".claude", "agents", "sub", "file.md")
	put(def("inherits", "inherit"), mainDir, ".claude", "agents", "inherits.md")
	put(def("inherits", "opus"), claude, "agents", "inherits.md") // the project's own definition wins
	put(def("user", "haiku"), claude, "agents", "user.md")
	put("---\nname: bare\n---\nmodel: opus\n", claude, "agents", "bare.md")
	above := filepath.Dir(mainDir) // outside the repository: neither pins a model nor hides the user's definition
	put(def("above", "opus"), above, ".claude", "agents", "above.md")
	put(def("user", "inherit"), above, ".claude", "agents", "user.md")
	put(def("impl", "opus"), claude, "plugins", "cache", "market", "plug", "1.0", "agents", "impl.md")
	put(def("linked", "opus"), claude, "shared", "linked.md")
	if err := os.MkdirAll(filepath.Join(mainDir, "sub", ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(claude, "shared"), filepath.Join(mainDir, "sub", ".claude", "agents")); err != nil {
		t.Fatal(err)
	}
	if got := preToolDeny(t, filepath.Join(mainDir, "sub"), map[string]any{"subagent_type": "linked", "prompt": "Brief: " + brief}); got != "" {
		t.Errorf("linked agents directory: %q", got)
	}
	put(def("two", "opus"), claude, "plugins", "cache", "market", "plug", "1.0", "agents", "two.md")
	put("---\nname: two\n---\n", claude, "plugins", "cache", "market", "plug", "2.0", "agents", "two.md")
	for agent, pass := range map[string]bool{"plug:two": false, "pinned": true, "file": false, "inherits": false, "user": true, "bare": false, "above": false, "plug:impl": true, "impl": false, "unknown": false} {
		got := preToolDeny(t, mainDir, map[string]any{"subagent_type": agent, "prompt": "Brief: " + brief})
		if pass != (got == "") || !pass && !strings.Contains(got, "no model") {
			t.Errorf("%s: %q", agent, got)
		}
	}
	t.Setenv("CLAUDE_CODE_SUBAGENT_MODEL_FORCE", "1") // Claude Code then takes no model from a call at all
	if got := preToolDeny(t, mainDir, map[string]any{"subagent_type": "unknown", "prompt": "Brief: " + brief}); got != "" {
		t.Error(got)
	}
}

func TestPreToolLeavesOtherCallsAlone(t *testing.T) {
	mainDir, brief := preToolRepo(t, "general-purpose")
	if got := preToolDeny(t, t.TempDir(), map[string]any{"prompt": "Brief: " + brief}); got != "" {
		t.Errorf("outside a horde repository: %q", got)
	}
	for _, ev := range []map[string]any{
		{"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": mainDir, "tool_input": map[string]any{"command": brief}},
		{"hook_event_name": "PostToolUse", "tool_name": "Agent", "cwd": mainDir, "tool_input": map[string]any{"prompt": brief}},
	} {
		if code, out := hookRun(t, "pre-tool", testkit.Event(ev)); code != 0 || out != "" {
			t.Errorf("%v: %d %q", ev, code, out)
		}
	}
}
