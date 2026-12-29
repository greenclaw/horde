package repo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// DoneTimeout bounds one subprocess: ship waits for the cleanup before it prints DONE.
const DoneTimeout = 2 * time.Minute

// DoneRun starts every program of the cleanup, found on PATH. It returns stdout; the error carries stderr.
func DoneRun(dir, name string, args ...string) (string, error) {
	return DoneRunEnv(nil, dir, name, args...)
}

// DoneRunEnv is DoneRun with the program's environment replaced; nil inherits this process's.
func DoneRunEnv(env []string, dir, name string, args ...string) (string, error) {
	return DoneRunFor(DoneTimeout, env, dir, name, args...)
}

// DoneRunFor is DoneRunEnv under its own timeout; an expired one reads "timed out after <timeout>", not "signal: killed".
func DoneRunFor(timeout time.Duration, env []string, dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- every caller passes a literal program name; no shell
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, 5*time.Second
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if ctx.Err() != nil {
			err = fmt.Errorf("timed out after %s", timeout)
		} else if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		err = fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return strings.TrimRight(string(out), "\n"), err
}

// ShellWord quotes s for a copyable shell command line when it is empty or holds anything but plain path characters.
// '=' is quoted so values like a=b cannot look like assignments or zsh =cmd lookups (and matches isHordeHook).
func ShellWord(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+@:,") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// SamePath reports whether two paths name the same place; a path that no longer exists is resolved through its parent.
func SamePath(a, b string) bool {
	x, errA := os.Stat(a)
	y, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(x, y)
	}
	return RealPath(a) == RealPath(b)
}

// Within tells whether p is dir or lies under it, compared by file identity where both exist.
func Within(dir, p string) bool {
	for p = RealPath(p); ; p = filepath.Dir(p) {
		if SamePath(dir, p) {
			return true
		}
		if p == filepath.Dir(p) {
			return false
		}
	}
}

func RealPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if parent := filepath.Dir(p); parent != p {
		return filepath.Join(RealPath(parent), filepath.Base(p))
	}
	return p
}

// ClaudeResult is the JSON a claude -p run prints.
type ClaudeResult struct {
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"` // the answer of a --json-schema run; absent when it did not meet the schema
	Subtype          string          `json:"subtype"`
	IsError          bool            `json:"is_error"`
	RawUsage         struct {
		In          int `json:"input_tokens"`
		Out         int `json:"output_tokens"`
		CacheCreate int `json:"cache_creation_input_tokens"`
		CacheRead   int `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

// StdoutReason is the cause a failed claude -p left on stdout: from exactly one error JSON its subtype and result
// (a non-error result is the model's answer, not a cause); from anything else the last non-empty line.
func StdoutReason(b []byte) string {
	var out ClaudeResult
	dec := json.NewDecoder(bytes.NewReader(b))
	if dec.Decode(&out) == nil && !dec.More() {
		reason := out.Result
		if out.Subtype != "" {
			reason = out.Subtype + ": " + reason
		}
		if !out.IsError {
			if out.Result == "" {
				return ""
			}
			reason = "result (is_error=false): " + out.Result
		}
		return OneLine(reason, 200)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return OneLine(lines[len(lines)-1], 200)
}

// headlessEnv is what ClaudeEnv sets: COGSCRIBE_DISABLE=1 silences cogscribe's (engram before its rename) ambient hooks, so headless runs neither receive
// recalled notes nor crowd the curation queue (2026-12-20); CLAUDE_CODE_DISABLE_AUTO_MEMORY=1 keeps out the project's
// MEMORY.md and HORDE_HEADLESS=1 the pointer of horde hook session-start, text for sessions that write code (2026-12-21).
// Never PONYTAIL_DEFAULT_MODE=off: it deletes the plugin's state file, which every open session shares (2026-12-21).
var headlessEnv = []string{"COGSCRIBE_DISABLE=1", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "HORDE_HEADLESS=1"}

// ClaudeEnv is this process's environment without AGENTDECK_ variables and with headlessEnv (replacing any caller
// value), for every claude -p horde starts: with the caller's AGENTDECK_INSTANCE_ID the run's hooks report as the
// caller's session and its Stop hook drains that session's inbox (2026-12-13).
func ClaudeEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(v string) bool {
		return strings.HasPrefix(v, "AGENTDECK_") || slices.ContainsFunc(headlessEnv, func(h string) bool {
			key, _, _ := strings.Cut(h, "=")
			return strings.HasPrefix(v, key+"=")
		})
	})
	return append(env, headlessEnv...)
}
