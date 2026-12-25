package horde

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

// managedSettingsDir is the directory of Claude Code's managed-settings.json and managed-settings.d on this OS
// (https://code.claude.com/docs/en/managed-settings, read 2026-12-13); tests override it.
var managedSettingsDir = func() string {
	if runtime.GOOS == "darwin" {
		return "/Library/Application Support/ClaudeCode"
	}
	return "/etc/claude-code"
}

// managedPlists are the macOS configuration-profile copies of the com.anthropic.claudecode domain (the domain is in the
// Claude Code docs; the /Library/Managed Preferences paths are macOS's own, not named there); tests override it.
var managedPlists = func() []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	ps := []string{"/Library/Managed Preferences/com.anthropic.claudecode.plist"}
	if u, err := user.Current(); err == nil {
		ps = append(ps, filepath.Join("/Library/Managed Preferences", u.Username, "com.anthropic.claudecode.plist"))
	}
	return ps
}

// plistHooksOnly returns the first existing plist whose allowManagedHooksOnly is true (read with macOS plutil), plus
// every existing one plutil cannot read. A plist without the key is not unreadable.
func plistHooksOnly(paths []string) (string, []string) {
	var unreadable []string
	for _, p := range paths {
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			continue
		}
		out, err := exec.Command("plutil", "-extract", "allowManagedHooksOnly", "raw", "-o", "-", p).Output()
		v := strings.TrimSpace(string(out))
		switch {
		case err == nil && v == "true":
			return p, unreadable
		case err == nil:
		default:
			if exec.Command("plutil", "-lint", "-s", p).Run() != nil {
				unreadable = append(unreadable, p)
			}
		}
	}
	return "", unreadable
}

// managedHooksOnly reads managed-settings.json, then every *.json in managed-settings.d in name order (Claude Code's
// merge order: a later file's value replaces an earlier one) and returns the file whose allowManagedHooksOnly is the
// effective true, or "", plus every file that exists but cannot be read or parsed.
func managedHooksOnly(dir string) (string, []string) {
	files := []string{filepath.Join(dir, "managed-settings.json")}
	var unreadable []string
	dropDir := filepath.Join(dir, "managed-settings.d")
	if entries, err := os.ReadDir(dropDir); err == nil {
		var names []string
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".json") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			files = append(files, filepath.Join(dropDir, n))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		unreadable = append(unreadable, dropDir)
	}
	setBy, on := "", false
	for _, f := range files {
		data, err := os.ReadFile(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var s struct {
			AllowManagedHooksOnly *bool `json:"allowManagedHooksOnly"`
		}
		if err != nil || json.Unmarshal(data, &s) != nil {
			unreadable = append(unreadable, f)
			continue
		}
		if s.AllowManagedHooksOnly != nil {
			setBy, on = f, *s.AllowManagedHooksOnly
		}
	}
	if !on {
		setBy = ""
	}
	return setBy, unreadable
}

// hordeHooks is the hook set horde needs, in the snippet's form, for the binary at bin (timeouts: 10 s, Stop and
// SubagentStop 60 s). A binary path containing any character outside [A-Za-z0-9/._+-] is single-quoted.
func hordeHooks(bin string) hooksSnippet {
	if strings.ContainsFunc(bin, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+", r))
	}) {
		bin = "'" + strings.ReplaceAll(bin, "'", `'\''`) + "'" // the command runs through a shell
	}
	cmd := func(name string, timeout int) []hookCmd {
		return []hookCmd{{Type: "command", Command: bin + " hook " + name, Timeout: timeout}}
	}
	var s hooksSnippet
	s.Hooks.SessionStart = []hookMatcher{{Hooks: cmd("session-start", 10)}}
	s.Hooks.PreToolUse = []hookMatcher{{Matcher: "Agent", Hooks: cmd("pre-tool", 10)}}
	s.Hooks.PostToolUse = []hookMatcher{{Matcher: "Bash", Hooks: cmd("post-tool", 10)}}
	s.Hooks.PostToolUseFailure = []hookMatcher{{Matcher: "Bash", Hooks: cmd("post-tool", 10)}}
	s.Hooks.Stop = []hookMatcher{{Hooks: cmd("stop", 60)}}
	s.Hooks.SubagentStop = []hookMatcher{{Hooks: cmd("stop", 60)}}
	return s
}

// settingsPlan is the merge of horde's hooks into one settings.json, computed before install writes anything.
type settingsPlan struct {
	path   string // the file written (a symlink resolved)
	exists bool
	mode   os.FileMode
	orig   []byte
	data   []byte // nil: nothing to change
}

// planSettings reads path (writing through a symlink; a dangling symlink is refused) and merges the hooks of want into
// it. A file that does not parse as a JSON object, or whose hooks are not shaped as Claude Code reads them, is an error:
// install never writes it.
func planSettings(path string, want hooksSnippet) (settingsPlan, error) {
	p := settingsPlan{path: path, mode: 0o600}
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return p, fmt.Errorf("is a symlink whose target cannot be resolved (%v)", err)
		}
		p.path = real
	}
	data, err := os.ReadFile(p.path)
	settings := map[string]any{}
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return p, err
	default:
		fi, err := os.Stat(p.path)
		if err != nil {
			return p, err
		}
		p.exists, p.mode, p.orig = true, fi.Mode().Perm(), data
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber() // numbers kept as written
		var v any
		if err := dec.Decode(&v); err != nil {
			return p, fmt.Errorf("does not parse as JSON: %v", err)
		}
		if _, err := dec.Token(); err != io.EOF {
			return p, errors.New("has text after its first JSON value")
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return p, errors.New("is not a JSON object")
		}
		settings = obj
	}
	changed, err := mergeHooks(settings, want)
	if err != nil || !changed {
		return p, err
	}
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return p, err
	}
	p.data = append(out, '\n')
	return p, nil
}

// mergeHooks makes each hook of want run exactly once in a group of its matcher ("" and "*" alike): the first entry
// there that is horde's own (isHordeHook) is kept, later ones removed (a group left empty with them dropped), none adds
// a group. A horde entry under any matcher that runs another path gets this binary's command and, without one, the
// timeout, so no stale path fails on every event; in a group of another matcher it stays and adds nothing (the hooks
// are idempotent: post-tool marks a letter that is already taken no second time). It reports whether settings changed.
func mergeHooks(settings map[string]any, want hooksSnippet) (bool, error) {
	hooks := map[string]any{}
	if h, ok := settings["hooks"]; ok {
		if hooks, ok = h.(map[string]any); !ok {
			return false, errors.New("has a \"hooks\" value that is not an object")
		}
	}
	events := []struct {
		name   string
		groups []hookMatcher
	}{
		{"SessionStart", want.Hooks.SessionStart},
		{"PreToolUse", want.Hooks.PreToolUse},
		{"PostToolUse", want.Hooks.PostToolUse},
		{"PostToolUseFailure", want.Hooks.PostToolUseFailure},
		{"Stop", want.Hooks.Stop},
		{"SubagentStop", want.Hooks.SubagentStop},
	}
	changed := false
	for _, ev := range events {
		var groups []any
		if g, ok := hooks[ev.name]; ok {
			if groups, ok = g.([]any); !ok {
				return false, fmt.Errorf("has a hooks.%s value that is not an array", ev.name)
			}
		}
		for _, wg := range ev.groups {
			wc := wg.Hooks[0]
			sub := wc.Command[strings.LastIndex(wc.Command, " hook ")+1:] // "hook <name>"
			found := false
			var kept []any
			for _, g := range groups {
				gm, _ := g.(map[string]any)
				list, isList := gm["hooks"].([]any)
				if gm == nil || !isList {
					kept = append(kept, g)
					continue
				}
				m, _ := gm["matcher"].(string)
				same := m == wg.Matcher || (m == "*" || m == "") && wg.Matcher == ""
				var keep []any
				for _, h := range list {
					hm, _ := h.(map[string]any)
					c, _ := hm["command"].(string)
					ours := c == wc.Command || isHordeHook(c, sub)
					if ours && c != wc.Command {
						hm["command"] = wc.Command
						if _, ok := hm["timeout"]; !ok {
							hm["timeout"] = wc.Timeout
						}
						changed = true
					}
					switch {
					case !ours || !same:
						keep = append(keep, h)
					case found: // a second run of the same hook
						changed = true
					default:
						found = true
						keep = append(keep, h)
					}
				}
				if len(keep) == 0 {
					continue // only duplicates of our hook were in it
				}
				gm["hooks"] = keep
				kept = append(kept, g)
			}
			groups = kept
			if !found {
				entry := map[string]any{"type": wc.Type, "command": wc.Command, "timeout": wc.Timeout}
				group := map[string]any{"hooks": []any{entry}}
				if wg.Matcher != "" {
					group["matcher"] = wg.Matcher
				}
				groups = append(groups, group)
				changed = true
			}
		}
		hooks[ev.name] = groups
	}
	if changed {
		settings["hooks"] = hooks
	}
	return changed, nil
}

// isHordeHook reports whether command c is exactly one horde binary path, bare or single-quoted (as hordeHooks
// quotes it, '\” for an apostrophe), and then sub ("hook <name>"): "/old/horde hook stop" and
// "$HOME/.local/bin/horde hook stop" are, "timeout 5 /old/horde hook stop" or "X=1 /old/horde hook stop" is not.
func isHordeHook(c, sub string) bool {
	path, ok := strings.CutSuffix(c, " "+sub)
	if !ok {
		return false
	}
	if len(path) >= 2 && path[0] == '\'' && path[len(path)-1] == '\'' {
		inner := path[1 : len(path)-1]
		if strings.Contains(strings.ReplaceAll(inner, `'\''`, ""), "'") {
			return false
		}
		path = strings.ReplaceAll(inner, `'\''`, "'")
	} else {
		for _, home := range []string{"$HOME/", "${HOME}/"} {
			if rest, ok := strings.CutPrefix(path, home); ok {
				path = "/" + rest
				break
			}
		}
		if strings.ContainsAny(path, " \t\n;&|$`\"'<>()=\\") {
			return false
		}
	}
	return path == "horde" || strings.HasSuffix(path, "/horde")
}

// write backs the file up next to itself (settings.json.horde-backup-<UTC time>, same mode), then replaces it
// atomically with the merged settings, mode kept. It returns the backup path ("" for a new file).
func (p settingsPlan) write(now time.Time) (string, error) {
	if err := os.MkdirAll(filepath.Dir(p.path), 0o755); err != nil {
		return "", err
	}
	backup := ""
	if p.exists {
		backup = p.path + ".horde-backup-" + now.UTC().Format("20060102T150405Z")
		f, err := os.OpenFile(backup, os.O_CREATE|os.O_EXCL|os.O_WRONLY, p.mode)
		if err != nil {
			return "", err
		}
		if _, err := f.Write(p.orig); err != nil {
			f.Close()
			return "", err
		}
		if err := f.Close(); err != nil {
			return "", err
		}
	}
	if err := repo.WriteAtomicMode(p.path, p.data, p.mode); err != nil {
		return backup, err
	}
	return backup, os.Chmod(p.path, p.mode)
}
