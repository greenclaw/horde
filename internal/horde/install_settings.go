package horde

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"horde/internal/repo"
)

// managedSettingsDir is the directory of Claude Code's managed-settings.json and managed-settings.d on this OS
// (https://code.claude.com/docs/en/managed-settings, read 2026-12-13); tests override it.
var managedSettingsDir = func() string {
	if runtime.GOOS == "darwin" {
		return "/Library/Application Support/ClaudeCode"
	}
	return "/etc/claude-code"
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

// hordeHooks is the hook set horde needs, in the snippet's form, for the binary at bin.
func hordeHooks(bin string) hooksSnippet {
	cmd := func(name string, timeout int) []hookCmd {
		return []hookCmd{{Type: "command", Command: bin + " hook " + name, Timeout: timeout}}
	}
	var s hooksSnippet
	s.Hooks.SessionStart = []hookMatcher{{Hooks: cmd("session-start", 10)}}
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

// planSettings reads path and merges the hooks of want into it. A file that does not parse as a JSON object, or
// whose hooks are not shaped as Claude Code reads them, is an error: install never writes it.
func planSettings(path string, want hooksSnippet) (settingsPlan, error) {
	p := settingsPlan{path: path, mode: 0o600}
	if real, err := filepath.EvalSymlinks(path); err == nil {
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
		if dec.More() {
			return p, errors.New("holds more than one JSON value")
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

// mergeHooks adds each hook of want to settings unless an entry already runs this binary's command; an entry running
// another path's "horde hook <name>" gets this binary's command instead. It reports whether settings changed.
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
			sub := strings.TrimPrefix(wc.Command[strings.LastIndex(wc.Command, " hook "):], " ")
			found := false
			for _, g := range groups {
				gm, _ := g.(map[string]any)
				list, _ := gm["hooks"].([]any)
				for _, h := range list {
					hm, _ := h.(map[string]any)
					c, _ := hm["command"].(string)
					switch {
					case c == wc.Command:
						found = true
					case c == "horde "+sub || strings.HasSuffix(c, "/horde "+sub):
						hm["command"] = wc.Command
						found, changed = true, true
					}
				}
			}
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
