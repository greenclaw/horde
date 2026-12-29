package horde

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// installFixture prepares a repository with the delegate skill as cwd, a fake binary and an empty managed settings
// directory; it returns the bin dir and the claude dir to pass.
func installFixture(t *testing.T) (binDir, claudeDir, managed string) {
	t.Helper()
	mainDir, _, _ := hordeClone(t)
	fakeBin := filepath.Join(t.TempDir(), "fake-horde")
	testkit.Write(t, fakeBin, "bin")
	origExe := executablePath
	executablePath = func() (string, error) { return fakeBin, nil }
	t.Cleanup(func() { executablePath = origExe })
	managed = t.TempDir()
	origManaged := managedSettingsDir
	managedSettingsDir = func() string { return managed }
	t.Cleanup(func() { managedSettingsDir = origManaged })
	origPlists := managedPlists
	managedPlists = func() []string { return nil }
	t.Cleanup(func() { managedPlists = origPlists })
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(oldWD) })
	if err := os.Chdir(mainDir); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	return filepath.Join(tmp, "bin"), filepath.Join(tmp, "claude"), managed
}

func runInstallT(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb strings.Builder
	code := run(append([]string{"install"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

// hookCommands lists event -> "matcher|command|timeout" for every command hook in settings.
func hookCommands(t *testing.T, path string) map[string][]string {
	t.Helper()
	var s struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string  `json:"command"`
				Timeout float64 `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(testkit.Read(t, path)), &s); err != nil {
		t.Fatalf("settings.json does not parse: %v", err)
	}
	got := map[string][]string{}
	for ev, groups := range s.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				got[ev] = append(got[ev], fmt.Sprintf("%s|%s|%v", g.Matcher, h.Command, h.Timeout))
			}
		}
	}
	return got
}

func backups(t *testing.T, claudeDir string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(claudeDir, "settings.json.horde-backup-*"))
	return m
}

func TestInstallWritesHooksOnce(t *testing.T) {
	binDir, claudeDir, _ := installFixture(t)
	code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
	if code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	bin := filepath.Join(binDir, "horde")
	settings := filepath.Join(claudeDir, "settings.json")
	got := hookCommands(t, settings)
	want := map[string][]string{
		"SessionStart":       {"|" + bin + " hook session-start|10"},
		"PreToolUse":         {"Agent|" + bin + " hook pre-tool|10"},
		"PostToolUse":        {"Bash|" + bin + " hook post-tool|10"},
		"PostToolUseFailure": {"Bash|" + bin + " hook post-tool|10"},
		"Stop":               {"|" + bin + " hook stop|60"},
		"SubagentStop":       {"|" + bin + " hook stop|60"},
	}
	for ev, w := range want {
		if strings.Join(got[ev], ",") != strings.Join(w, ",") {
			t.Errorf("%s = %v, want %v", ev, got[ev], w)
		}
	}
	if !strings.Contains(out, settings) {
		t.Errorf("stdout does not name %s:\n%s", settings, out)
	}
	before := testkit.Read(t, settings)
	fi, _ := os.Stat(settings)
	code, out, errb = runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
	if code != 0 {
		t.Fatalf("second exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	if after := testkit.Read(t, settings); after != before {
		t.Errorf("second install changed settings.json:\n%s\n---\n%s", before, after)
	}
	if fi2, _ := os.Stat(settings); !fi2.ModTime().Equal(fi.ModTime()) {
		t.Errorf("second install rewrote settings.json")
	}
	if b := backups(t, claudeDir); len(b) != 0 {
		t.Errorf("backups after install into no file: %v", b)
	}
}

func TestInstallKeepsOtherSettings(t *testing.T) {
	binDir, claudeDir, _ := installFixture(t)
	settings := filepath.Join(claudeDir, "settings.json")
	orig := `{
  "model": "opus",
  "env": {"A": "1"},
  "permissions": {"allow": ["Bash(ls:*)"]},
  "hooks": {
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "/x/guard.py", "timeout": 5}]}],
    "Stop": [{"hooks": [{"type": "command", "command": "/x/notify"}, {"type": "command", "command": "/old/place/horde hook stop", "timeout": 60}]}]
  }
}
`
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
	if code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	bin := filepath.Join(binDir, "horde")
	got := hookCommands(t, settings)
	if strings.Join(got["PreToolUse"], ",") != "Bash|/x/guard.py|5,Agent|"+bin+" hook pre-tool|10" {
		t.Errorf("PreToolUse = %v", got["PreToolUse"])
	}
	if strings.Join(got["Stop"], ",") != "|/x/notify|0,|"+bin+" hook stop|60" {
		t.Errorf("Stop = %v (old horde entry must be replaced in place, other kept)", got["Stop"])
	}
	if len(got["SessionStart"]) != 1 || len(got["SubagentStop"]) != 1 {
		t.Errorf("missing added hooks: %v", got)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, settings)), &m); err != nil {
		t.Fatal(err)
	}
	if m["model"] != "opus" || m["env"].(map[string]any)["A"] != "1" || m["permissions"].(map[string]any)["allow"].([]any)[0] != "Bash(ls:*)" {
		t.Errorf("other keys lost: %v", m)
	}
	if fi, _ := os.Stat(settings); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 0600 kept", fi.Mode().Perm())
	}
	b := backups(t, claudeDir)
	if len(b) != 1 || testkit.Read(t, b[0]) != orig {
		t.Errorf("backup = %v, want one copy of the original", b)
	}
}

func TestInstallManagedHooksOnly(t *testing.T) {
	binDir, claudeDir, managed := installFixture(t)
	testkit.Write(t, filepath.Join(managed, "managed-settings.json"), `{"allowManagedHooksOnly": false}`)
	if err := os.MkdirAll(filepath.Join(managed, "managed-settings.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	dropIn := filepath.Join(managed, "managed-settings.d", "20-hooks.json")
	testkit.Write(t, dropIn, `{"allowManagedHooksOnly": true}`)
	code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
	if code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "settings.json")); !os.IsNotExist(err) {
		t.Errorf("settings.json written under allowManagedHooksOnly: %v", err)
	}
	if !strings.Contains(out, dropIn) || !strings.Contains(out, "hook session-start") {
		t.Errorf("stdout must name %s and print the snippet:\n%s", dropIn, out)
	}
}

func TestInstallUnreadableManagedStillWrites(t *testing.T) {
	binDir, claudeDir, managed := installFixture(t)
	bad := filepath.Join(managed, "managed-settings.json")
	testkit.Write(t, bad, `{not json`)
	code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
	if code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	if !strings.Contains(out+errb, bad) {
		t.Errorf("output must name the unreadable %s:\n%s%s", bad, out, errb)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "settings.json")); err != nil {
		t.Errorf("settings.json not written: %v", err)
	}
}

func TestInstallRefusesNonObjectSettings(t *testing.T) {
	for _, body := range []string{"[1]", "{bad", `{"hooks": []}`, `{"hooks": {"Stop": {}}}`, `{"model":"x"}},"permissions":{"deny":["Read(.env)"]}}`, `{"model":"x"}]`, `{"a":1} {"b":2}`} {
		binDir, claudeDir, _ := installFixture(t)
		settings := filepath.Join(claudeDir, "settings.json")
		if err := os.MkdirAll(claudeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, settings, body)
		code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
		if code != 1 {
			t.Errorf("%s: exit %d, want 1", body, code)
		}
		if testkit.Read(t, settings) != body {
			t.Errorf("%s: settings.json changed", body)
		}
		if !strings.Contains(out, "hook session-start") || !strings.Contains(errb, settings) {
			t.Errorf("%s: want snippet on stdout and the reason naming the file on stderr:\n%s\n%s", body, out, errb)
		}
		if _, err := os.Stat(filepath.Join(binDir, "horde")); !os.IsNotExist(err) {
			t.Errorf("%s: binary written before the refusal", body)
		}
	}
}

func TestInstallPrintOnly(t *testing.T) {
	binDir, claudeDir, _ := installFixture(t)
	code, out, errb := runInstallT(t, "--print-only", "--dir", binDir, "--claude-dir", claudeDir)
	if code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "settings.json")); !os.IsNotExist(err) {
		t.Errorf("--print-only wrote settings.json")
	}
	if !strings.Contains(out, "hook session-start") {
		t.Errorf("--print-only printed no snippet:\n%s", out)
	}
}

func TestInstallClaudeConfigDirDefault(t *testing.T) {
	binDir, _, _ := installFixture(t)
	cfg := filepath.Join(t.TempDir(), "cfg")
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	code, out, errb := runInstallT(t, "--dir", binDir)
	if code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	if _, err := os.Stat(filepath.Join(cfg, "settings.json")); err != nil {
		t.Errorf("settings.json not in CLAUDE_CONFIG_DIR: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg, "skills", "delegate")); err != nil {
		t.Errorf("skill not linked under CLAUDE_CONFIG_DIR: %v", err)
	}
}

func writeSettings(t *testing.T, claudeDir, body string) string {
	t.Helper()
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(claudeDir, "settings.json")
	testkit.Write(t, p, body)
	return p
}

func TestInstallHookUnderOtherMatcherStillAdded(t *testing.T) {
	binDir, claudeDir, _ := installFixture(t)
	bin := filepath.Join(binDir, "horde")
	settings := writeSettings(t, claudeDir, `{"hooks": {"PostToolUse": [{"matcher": "Edit", "hooks": [{"type": "command", "command": "`+bin+` hook post-tool"}]}]}}`)
	if code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir); code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	got := strings.Join(hookCommands(t, settings)["PostToolUse"], ",")
	if want := "Edit|" + bin + " hook post-tool|0,Bash|" + bin + " hook post-tool|10"; got != want {
		t.Errorf("PostToolUse = %s, want %s", got, want)
	}
}

func TestInstallDeduplicatesAndTimesReplaced(t *testing.T) {
	binDir, claudeDir, _ := installFixture(t)
	bin := filepath.Join(binDir, "horde")
	settings := writeSettings(t, claudeDir, `{"hooks": {
  "Stop": [{"hooks": [{"type": "command", "command": "`+bin+` hook stop", "timeout": 60}]}, {"hooks": [{"type": "command", "command": "/old/horde hook stop"}, {"type": "command", "command": "/x/n"}]}],
  "SubagentStop": [{"hooks": [{"type": "command", "command": "/old/horde hook stop"}]}, {"hooks": [{"type": "command", "command": "/older/horde hook stop"}]}]
}}`)
	if code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir); code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	got := hookCommands(t, settings)
	if s := strings.Join(got["Stop"], ","); s != "|"+bin+" hook stop|60,|/x/n|0" {
		t.Errorf("Stop = %s", s)
	}
	if s := strings.Join(got["SubagentStop"], ","); s != "|"+bin+" hook stop|60" {
		t.Errorf("SubagentStop = %s (replaced entry needs the timeout, duplicate removed)", s)
	}
}

func TestInstallQuotesBinaryPath(t *testing.T) {
	_, claudeDir, _ := installFixture(t)
	binDir := filepath.Join(t.TempDir(), "my bin")
	code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
	if code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	settings := filepath.Join(claudeDir, "settings.json")
	want := "|'" + filepath.Join(binDir, "horde") + "' hook stop|60"
	if s := strings.Join(hookCommands(t, settings)["Stop"], ","); s != want {
		t.Errorf("Stop = %s, want %s", s, want)
	}
	before := testkit.Read(t, settings)
	if code, _, _ := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir); code != 0 || testkit.Read(t, settings) != before {
		t.Errorf("second install with a quoted path changed settings.json")
	}
}

func TestInstallRefusesDanglingSymlink(t *testing.T) {
	binDir, claudeDir, _ := installFixture(t)
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(claudeDir, "settings.json")
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone", "settings.json"), settings); err != nil {
		t.Fatal(err)
	}
	code, _, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
	if code != 1 || !strings.Contains(errb, "symlink") {
		t.Errorf("exit %d, stderr=%q; want a refusal naming the symlink", code, errb)
	}
	if fi, err := os.Lstat(settings); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("symlink replaced: %v", err)
	}
}

func TestInstallManagedPlist(t *testing.T) {
	if _, err := exec.LookPath("plutil"); err != nil {
		t.Skip("plutil (macOS) not found")
	}
	binDir, claudeDir, _ := installFixture(t)
	plist := filepath.Join(t.TempDir(), "com.anthropic.claudecode.plist")
	testkit.Write(t, plist, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>allowManagedHooksOnly</key><true/></dict></plist>
`)
	managedPlists = func() []string { return []string{plist} }
	code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir)
	if code != 0 || !strings.Contains(out, plist) {
		t.Fatalf("exit %d, stdout=%q stderr=%q; want the plist named", code, out, errb)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "settings.json")); !os.IsNotExist(err) {
		t.Errorf("settings.json written under a managed plist with allowManagedHooksOnly")
	}
}

func TestInstallRewritesStalePathUnderAnyMatcher(t *testing.T) {
	binDir, claudeDir, _ := installFixture(t)
	bin := filepath.Join(binDir, "horde")
	settings := writeSettings(t, claudeDir, `{"hooks": {
  "Stop": [{"matcher": "*", "hooks": [{"type": "command", "command": "/old/horde hook stop"}]}],
  "SessionStart": [{"matcher": "startup", "hooks": [{"type": "command", "command": "/old/horde hook session-start", "timeout": 5}]}]
}}`)
	if code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir); code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	got := hookCommands(t, settings)
	if s := strings.Join(got["Stop"], ","); s != "*|"+bin+" hook stop|60" {
		t.Errorf("Stop = %s, want the * group rewritten and no group added (* is no matcher)", s)
	}
	if s := strings.Join(got["SessionStart"], ","); s != "startup|"+bin+" hook session-start|5,|"+bin+" hook session-start|10" {
		t.Errorf("SessionStart = %s, want the stale path rewritten and the unmatched group added", s)
	}
}

func TestInstallKeepsCompoundCommands(t *testing.T) {
	binDir, claudeDir, _ := installFixture(t)
	bin := filepath.Join(binDir, "horde")
	compound := []string{"HORDE_HOME=/x /usr/local/bin/horde hook stop", "timeout 5 /old/horde hook stop", "/x/audit.sh && /old/horde hook stop"}
	var entries []string
	for _, c := range compound {
		entries = append(entries, `{"type": "command", "command": "`+c+`"}`)
	}
	settings := writeSettings(t, claudeDir, `{"hooks": {"Stop": [{"hooks": [`+strings.Join(entries, ",")+`]}]}}`)
	if code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir); code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	want := "|" + strings.Join(compound, "|0,|") + "|0,|" + bin + " hook stop|60"
	if s := strings.Join(hookCommands(t, settings)["Stop"], ","); s != want {
		t.Errorf("Stop = %s\nwant  %s", s, want)
	}
}

func TestInstallRewritesHomeAndApostrophePaths(t *testing.T) {
	binDir, claudeDir, _ := installFixture(t)
	bin := filepath.Join(binDir, "horde")
	doc := map[string]any{"hooks": map[string]any{
		"Stop":         []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": `'/x/o'\''b/horde' hook stop`}}}},
		"SubagentStop": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "$HOME/.local/bin/horde hook stop"}}}},
		"SessionStart": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "${HOME}/bin/horde hook session-start"}}}},
	}}
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	settings := writeSettings(t, claudeDir, string(body))
	if code, out, errb := runInstallT(t, "--dir", binDir, "--claude-dir", claudeDir); code != 0 {
		t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errb)
	}
	got := hookCommands(t, settings)
	for ev, want := range map[string]string{
		"Stop":         "|" + bin + " hook stop|60",
		"SubagentStop": "|" + bin + " hook stop|60",
		"SessionStart": "|" + bin + " hook session-start|10",
	} {
		if s := strings.Join(got[ev], ","); s != want {
			t.Errorf("%s = %s, want %s", ev, s, want)
		}
	}
	for _, c := range []string{"$(evil)/horde hook stop", "$HOME/x;y/horde hook stop", `'/a'b'/horde' hook stop`} {
		if isHordeHook(c, "hook stop") {
			t.Errorf("isHordeHook(%q) = true", c)
		}
	}
	eq := hordeHooks("/opt/a=b/horde").Hooks.Stop[0].Hooks[0].Command
	if eq != "'/opt/a=b/horde' hook stop" || !isHordeHook(eq, "hook stop") {
		t.Errorf("hordeHooks(/opt/a=b/horde) = %q, want quoted and accepted by isHordeHook", eq)
	}
}
