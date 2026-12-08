package horde

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"horde/internal/repo"
)

// executablePath returns the path of the running binary; tests override it.
var executablePath = os.Executable

// profileKeyRe matches column-0 `<Key>:` lines in templates/profile.md (including keys with parentheticals/code spans).
var profileKeyRe = regexp.MustCompile("^[A-Za-z][A-Za-z0-9 ()/`;{}-]*:")

// syncProfile appends any required `<Key>:` lines from tmpl that are missing from existing.
// It leaves existing untouched when it has no `## ` heading and no `<Key>:` line.
func syncProfile(existing, tmpl string) (string, []string) {
	existingLines := strings.Split(existing, "\n")
	hasStructure := false
	present := map[string]bool{}
	for _, line := range existingLines {
		if strings.HasPrefix(line, "## ") {
			hasStructure = true
		}
		if profileKeyRe.MatchString(line) {
			hasStructure = true
			key := line[:strings.IndexByte(line, ':')]
			present[key] = true
		}
	}
	if !hasStructure {
		return existing, nil
	}
	var missingLines, addedKeys []string
	for _, line := range strings.Split(tmpl, "\n") {
		if !profileKeyRe.MatchString(line) {
			continue
		}
		idx := strings.IndexByte(line, ':')
		key := line[:idx]
		if key == "Other" || present[key] {
			continue
		}
		val := strings.TrimSpace(line[idx+1:])
		toAppend := line
		if !strings.HasPrefix(val, "TODO") {
			toAppend = fmt.Sprintf("%s: TODO (default: %s)", key, val)
		}
		missingLines = append(missingLines, toAppend)
		addedKeys = append(addedKeys, key)
	}
	if len(addedKeys) == 0 {
		return existing, nil
	}
	var sb strings.Builder
	sb.WriteString(existing)
	if existing != "" && !strings.HasSuffix(existing, "\n") {
		sb.WriteByte('\n')
	}
	for _, l := range missingLines {
		sb.WriteString(l)
		sb.WriteByte('\n')
	}
	return sb.String(), addedKeys
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func hasRuffConfig(repoRoot string) bool {
	if data, err := os.ReadFile(filepath.Join(repoRoot, "pyproject.toml")); err == nil {
		if strings.Contains(strings.ToLower(string(data)), "ruff") {
			return true
		}
	}
	wfDir := filepath.Join(repoRoot, ".github", "workflows")
	entries, err := os.ReadDir(wfDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(wfDir, e.Name())); err == nil {
			if strings.Contains(strings.ToLower(string(data)), "ruff") {
				return true
			}
		}
	}
	return false
}

// deriveProfile fills in Checks and Ship command lines of tmpl from project files in repoRoot.
// When none of the recognised project files exist, tmpl is returned verbatim.
func deriveProfile(repoRoot, tmpl string) string {
	hasGo := fileExists(filepath.Join(repoRoot, "go.mod"))
	hasPy := fileExists(filepath.Join(repoRoot, "pyproject.toml"))
	hasNode := fileExists(filepath.Join(repoRoot, "package.json"))
	hasShipWatch := fileExists(filepath.Join(repoRoot, ".claude", "scripts", "ship-watch.sh"))
	hasShipGo := fileExists(filepath.Join(repoRoot, "scripts", "ship", "main.go"))
	if !hasGo && !hasPy && !hasNode && !hasShipWatch && !hasShipGo {
		return tmpl
	}

	var tests, lint, migrations, shipCmd string
	switch {
	case hasGo:
		tests = "go test ./..."
		lint = "go vet ./..."
		migrations = "none"
	case hasPy:
		tests = "uv run pytest -q"
		if hasRuffConfig(repoRoot) {
			lint = "uv run ruff check ."
		}
	case hasNode:
		tests = "pnpm test"
		lint = "pnpm lint"
	}
	switch {
	case hasShipWatch:
		shipCmd = ".claude/scripts/ship-watch.sh {pr}"
	case hasShipGo:
		shipCmd = "make -s ship-bin && bin/horde-ship {pr}"
	}

	lines := strings.Split(tmpl, "\n")
	for i, line := range lines {
		switch {
		case tests != "" && strings.HasPrefix(line, "Tests:"):
			lines[i] = "Tests: " + tests
		case lint != "" && strings.HasPrefix(line, "Lint:"):
			lines[i] = "Lint: " + lint
		case migrations != "" && strings.HasPrefix(line, "Migrations:"):
			lines[i] = "Migrations: " + migrations
		case shipCmd != "" && strings.HasPrefix(line, "Ship command") && strings.Contains(line, ":"):
			idx := strings.IndexByte(line, ':')
			lines[i] = line[:idx+1] + " " + shipCmd
		}
	}
	return strings.Join(lines, "\n")
}

// writeAtomicExec writes data to path atomically with mode 0o755.
func writeAtomicExec(path string, data []byte) error {
	return repo.WriteAtomicMode(path, data, 0o755)
}

// findDelegateSkill locates <main>/skills/delegate from cwd by walking up to the git checkout's main root.
func findDelegateSkill(cwd string) (string, bool) {
	if !filepath.IsAbs(cwd) {
		return "", false
	}
	for d := filepath.Clean(cwd); ; d = filepath.Dir(d) {
		if main, found := repo.CheckoutAt(d); found {
			skillDir := filepath.Join(main, "skills", "delegate")
			if fileExists(filepath.Join(skillDir, "SKILL.md")) {
				return skillDir, true
			}
			return "", false
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

type hookCmd struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

type hookMatcher struct {
	Matcher string    `json:"matcher,omitempty"`
	Hooks   []hookCmd `json:"hooks"`
}

type hooksSnippet struct {
	Hooks struct {
		SessionStart       []hookMatcher `json:"SessionStart"`
		PostToolUse        []hookMatcher `json:"PostToolUse"`
		PostToolUseFailure []hookMatcher `json:"PostToolUseFailure"`
		Stop               []hookMatcher `json:"Stop"`
		SubagentStop       []hookMatcher `json:"SubagentStop"`
	} `json:"hooks"`
}

func runInstall(args []string, stdout, stderr io.Writer) int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	binDir := filepath.Join(home, ".local", "bin")
	claudeDir := filepath.Join(home, ".claude")

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--dir":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, cliUsage)
				return 64
			}
			i++
			binDir = args[i]
		case strings.HasPrefix(a, "--dir="):
			binDir = strings.TrimPrefix(a, "--dir=")
		case a == "--claude-dir":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, cliUsage)
				return 64
			}
			i++
			claudeDir = args[i]
		case strings.HasPrefix(a, "--claude-dir="):
			claudeDir = strings.TrimPrefix(a, "--claude-dir=")
		default:
			fmt.Fprintln(stderr, cliUsage)
			return 64
		}
	}
	if binDir == "" || claudeDir == "" {
		fmt.Fprintln(stderr, cliUsage)
		return 64
	}
	if binDir, err = filepath.Abs(binDir); err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if claudeDir, err = filepath.Abs(claudeDir); err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}

	// Validate skill source and destination before writing the binary so a failed install leaves no partial state.
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	skillSrc, ok := findDelegateSkill(cwd)
	if !ok {
		fmt.Fprintf(stderr, "horde: skills/delegate/SKILL.md not found from %s; run horde install inside the horde repository\n", cwd)
		return 1
	}
	skillDst := filepath.Join(claudeDir, "skills", "delegate")
	skillExisted := false
	if fi, err := os.Lstat(skillDst); err == nil {
		if fi.Mode()&os.ModeSymlink == 0 {
			fmt.Fprintf(stderr, "horde: %s already exists and is not a symlink\n", skillDst)
			return 1
		}
		skillExisted = true
	} else if !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}

	exe, err := executablePath()
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	binData, err := os.ReadFile(exe)
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	binDst := filepath.Join(binDir, "horde")
	if err := writeAtomicExec(binDst, binData); err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}

	if err := os.MkdirAll(filepath.Dir(skillDst), 0o755); err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if skillExisted {
		if err := os.Remove(skillDst); err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
	}
	if err := os.Symlink(skillSrc, skillDst); err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}

	var snippet hooksSnippet
	snippet.Hooks.SessionStart = []hookMatcher{{Hooks: []hookCmd{{Type: "command", Command: binDst + " hook session-start"}}}}
	snippet.Hooks.PostToolUse = []hookMatcher{{Matcher: "Bash", Hooks: []hookCmd{{Type: "command", Command: binDst + " hook post-tool"}}}}
	snippet.Hooks.PostToolUseFailure = []hookMatcher{{Matcher: "Bash", Hooks: []hookCmd{{Type: "command", Command: binDst + " hook post-tool"}}}}
	snippet.Hooks.Stop = []hookMatcher{{Hooks: []hookCmd{{Type: "command", Command: binDst + " hook stop"}}}}
	snippet.Hooks.SubagentStop = []hookMatcher{{Hooks: []hookCmd{{Type: "command", Command: binDst + " hook stop"}}}}
	snippetJSON, err := json.MarshalIndent(snippet, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}

	fmt.Fprintf(stdout, "installed binary: %s\n", binDst)
	fmt.Fprintf(stdout, "installed skill:  %s -> %s\n", skillDst, skillSrc)
	fmt.Fprintf(stdout, "\nAdd these hooks to your Claude Code settings:\n%s\n", snippetJSON)
	return 0
}
