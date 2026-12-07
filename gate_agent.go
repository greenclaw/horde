package main

// The agents of horde gate: one headless read-only claude -p run, and the reading of a reviewer's answer.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"text/template" // nosemgrep: go.lang.security.audit.xss.import-text-template.import-text-template -- renders prompts for headless agents, never HTML
	"time"
)

var (
	verdictRe  = regexp.MustCompile(`(?mi)^[ \t>*_-]*Verdict:[ \t*_]*(ship|fix first)\b`)
	severityRe = regexp.MustCompile(`(?i)\bseverity\b[ \t:=(*_\x{2013}\x{2014}-]*(important|minor)(?:[^|a-z]|$)`) // "important|minor" is the echoed format line
	findingRe  = regexp.MustCompile("^\\s*(?:[-*]\\s+|[0-9]+\\.\\s+)?[*_`]*[\\w./-]+\\.\\w+:[0-9]+")              // a line that starts with file:line
	noneFound  = regexp.MustCompile(`(?i)\bno findings\b`)
)

// userInstructions is the owner's own CLAUDE.md, which a run without user settings does not load; "" when there is none.
func userInstructions() string {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".claude")
	}
	p := filepath.Join(dir, "CLAUDE.md")
	if fi, err := os.Stat(p); err != nil || fi.IsDir() {
		return ""
	}
	return p
}

// gateVerdict is the answer's last Verdict line, "" when it has none.
func gateVerdict(answer string) string {
	m := verdictRe.FindAllStringSubmatch(answer, -1)
	if m == nil {
		return ""
	}
	return "Verdict: " + strings.ToLower(m[len(m)-1][1])
}

// gateCounts counts the findings by the word after "severity". It is unknown, never zero, when no line parses and the
// answer does not say "no findings", or when a line that starts with file:line has no readable severity.
func gateCounts(answer string) string {
	if at := verdictRe.FindStringIndex(answer); at != nil { // findings come first; a "verified" line after the verdict is no finding
		answer = answer[:at[0]]
	}
	n := map[string]int{}
	unread := false
	for _, line := range strings.Split(answer, "\n") {
		if m := severityRe.FindStringSubmatch(line); m != nil {
			n[strings.ToLower(m[1])]++
		} else if findingRe.MatchString(line) {
			unread = true
		}
	}
	if unread || len(n) == 0 && !noneFound.MatchString(answer) {
		return "(unknown important, unknown minor)"
	}
	return fmt.Sprintf("(%d important, %d minor)", n["important"], n["minor"])
}

func render(text string, data any) (string, error) {
	t, err := template.New("").Option("missingkey=error").Parse(text)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	err = t.Execute(&b, data)
	return b.String(), err
}

// toolRules are what a headless run may do without a prompt (in dontAsk mode everything else is refused): read, search,
// read-only git and exactly the profile's check commands (one real run, 2026-12-07: a write, a redirect, git commit and git -C were
// refused). git's --output writes a file, so it is denied.
// A profile command with * is refused: in an allow rule it is a wildcard.
func toolRules(profile []byte) (allow, deny, checks []string, err error) {
	allow = []string{"Read", "Grep", "Glob"}
	for _, c := range gitReads {
		allow = append(allow, "Bash(git "+c+":*)")
		deny = append(deny, "Bash(git "+c+"*--output*)")
	}
	for _, key := range []string{"Tests:", "Lint:", "Docs:"} {
		line, _ := profileLine(profile, key)
		for _, cmd := range strings.Split(profileValue(strings.TrimPrefix(line, key)), "&&") {
			cmd = strings.TrimSpace(cmd)
			if m := spanRe.FindStringSubmatch(cmd); m != nil { // `go vet ./...` (as CI runs it)
				cmd = m[1]
			}
			switch cmd = unquote(strings.TrimSpace(cmd)); {
			case cmd == "" || noneRe.MatchString(strings.ToLower(cmd)):
			case strings.Contains(cmd, "*"):
				return nil, nil, nil, fmt.Errorf("the profile's %s command %q contains *, which an allow rule reads as a wildcard; write it without *", strings.TrimSuffix(key, ":"), cmd)
			default:
				allow, checks = append(allow, "Bash("+cmd+")"), append(checks, cmd)
			}
		}
	}
	return allow, deny, checks, nil
}

var gitReads = []string{"diff", "log", "show", "status", "blame", "ls-files"} // no git grep: -O runs a pager

// allowedText tells an agent what will run, so that it does not try a call that is refused.
func (g *gateRun) allowedText() string {
	s := "the Read, Grep and Glob tools; git " + strings.Join(gitReads, ", ") + " (never --output)"
	if len(g.checks) > 0 {
		s += "; and exactly these commands: " + strings.Join(g.checks, ", ")
	}
	return s
}

// claude is one headless read-only run in the executor's tree. No user, project or local settings load, so no allow
// rule of theirs widens the list (managed settings still apply); there is no tool that edits files or starts agents.
// A Stop hook can make the run answer twice: the JSON result is the last answer. A refused call fails the run.
var errInterrupted = errors.New("interrupted")

func (g *gateRun) claude(model, effort string, timeout time.Duration, prompt string) (string, error) {
	allow, deny := g.allow, g.deny
	args := []string{"-p", "--model", model, "--effort", effort, "--output-format", "json",
		"--setting-sources", "", "--strict-mcp-config", "--permission-mode", "dontAsk", "--tools", "Read,Grep,Glob,Bash"}
	args = append(append(args, "--allowedTools"), allow...)
	args = append(append(args, "--disallowedTools"), deny...)
	ctx, cancel := context.WithTimeout(g.ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", args...)
	// with the lead's AGENTDECK_ variables the run's hooks would report as the lead's session
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "AGENTDECK_") })
	var stdout, stderr bytes.Buffer
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = g.tree, strings.NewReader(prompt), &stdout, &stderr, 5*time.Second
	// A group of its own: a timeout, or the end of the run, also stops the checks it started, which write in the tree.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	err := cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // ESRCH when nothing is left
	}
	switch {
	case g.ctx.Err() != nil:
		return "", errInterrupted
	case ctx.Err() != nil:
		return "", fmt.Errorf("claude -p timed out after %s", timeout)
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		return "", fmt.Errorf("claude -p failed: %v: %s %s", err, stdoutReason(stdout.Bytes()), oneLine(stderr.String(), 200))
	}
	var res struct {
		Result  string `json:"result"`
		Subtype string `json:"subtype"`
		IsError bool   `json:"is_error"`
		Denials []struct {
			Tool  string         `json:"tool_name"`
			Input map[string]any `json:"tool_input"`
		} `json:"permission_denials"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		return "", fmt.Errorf("claude -p output is not JSON: %w", err)
	}
	switch {
	case res.IsError:
		return "", fmt.Errorf("claude -p reported an error: %s", oneLine(res.Result, 200))
	case res.Subtype != "" && res.Subtype != "success":
		return "", fmt.Errorf("claude -p ended with %s", res.Subtype)
	case len(res.Denials) > 0: // in dontAsk mode a refused call is no error: the answer may rest on guesswork
		var calls []string
		for _, d := range res.Denials {
			what := d.Tool
			for _, k := range []string{"command", "file_path", "path", "pattern"} {
				if v, ok := d.Input[k].(string); ok {
					what += " " + v
					break
				}
			}
			calls = append(calls, what)
		}
		return "", fmt.Errorf("%d tool call(s) refused: %s", len(calls), oneLine(strings.Join(calls, "; "), 300))
	}
	if answer := strings.TrimSpace(res.Result); answer != "" {
		return answer, nil
	}
	return "", errors.New("claude -p returned an empty answer")
}
