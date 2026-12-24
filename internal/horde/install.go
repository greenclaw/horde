package horde

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

// executablePath returns the path of the running binary; tests override it.
var executablePath = os.Executable

// profileKeyRe matches column-0 `<Key>:` lines in templates/profile.md (including keys with parentheticals/code spans).
var profileKeyRe = regexp.MustCompile("^[A-Za-z][A-Za-z0-9 ()/`;{}-]*:")

// retiredProfileKeys are profile keys horde no longer reads; horde init removes them from existing profiles
// (owner 2026-12-07: an executor runs on opus unless sonnet is enough, decided per brief).
var retiredProfileKeys = map[string]bool{"Default executor model": true, "Use opus for": true}

// dropRetiredKeys removes every column-0 line of a retired key, with its indented continuation lines,
// and returns the removed text of each, continuation lines joined with spaces.
func dropRetiredKeys(existing string) (string, []string) {
	var kept, removed []string
	dropping := false
	for _, line := range strings.Split(existing, "\n") {
		if dropping && line != strings.TrimLeft(line, " \t") && strings.TrimSpace(line) != "" {
			removed[len(removed)-1] += " " + strings.TrimSpace(line)
			continue
		}
		dropping = false
		if i := strings.IndexByte(line, ':'); i > 0 && profileKeyRe.MatchString(line) && retiredProfileKeys[line[:i]] {
			removed = append(removed, strings.TrimSpace(line))
			dropping = true
			continue
		}
		kept = append(kept, line)
	}
	if len(removed) == 0 {
		return existing, nil
	}
	return strings.Join(kept, "\n"), removed
}

// renameBeckKey renames the column-0 "Beck:" line of a profile without a "Dispatcher:" line to "Dispatcher:", value and
// comment kept (the key's name before 2026-12-17), and the template's old heading and comment above it when unedited; a
// profile with both keys keeps both, and Dispatcher: wins (beckKey).
func renameBeckKey(existing string) (string, bool) {
	if beckKey(existing) != "Beck" {
		return existing, false
	}
	lines := strings.Split(existing, "\n")
	for i, line := range lines {
		if rest, ok := strings.CutPrefix(line, "Beck:"); ok {
			lines[i] = "Dispatcher:" + rest
		} else if line == "## Beck (experiment)" {
			lines[i] = "## Dispatcher (experiment)"
		} else if line == oldBeckComment {
			lines[i] = strings.ReplaceAll(line, "a beck may", "a dispatcher may")
		}
	}
	return strings.Join(lines, "\n"), true
}

// oldBeckComment is the comment under the Beck heading in profile templates before the rename.
const oldBeckComment = "<!-- Code dirs: comma-separated top-level names or globs (*.go), or sub-paths without a glob (.claude/scripts), a beck may not write; every tracked top-level entry goes in Code dirs or Open dirs, and an untracked or ignored entry Open dirs does not list is closed too. Open dirs: what a beck may write; a sub-path (.claude/sessions) opens only itself inside a closed entry. -->"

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

func hasRuffConfig(repoRoot string) bool {
	if data, err := os.ReadFile(filepath.Join(repoRoot, "pyproject.toml")); err == nil {
		if strings.Contains(strings.ToLower(string(data)), "ruff") {
			return true
		}
	}
	wfDir, ok := workflowsDir(repoRoot)
	if !ok {
		return false
	}
	entries, err := os.ReadDir(wfDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		full := filepath.Join(wfDir, e.Name())
		if st, err := os.Lstat(full); err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
			continue
		}
		if data, err := os.ReadFile(full); err == nil {
			if strings.Contains(strings.ToLower(string(data)), "ruff") {
				return true
			}
		}
	}
	return false
}

var tomlTableRe = regexp.MustCompile(`^\s*\[\[?\s*([^\[\]]+?)\s*\]\]?\s*(?:#.*)?$`)

var tomlKeyRe = regexp.MustCompile(`^\s*([A-Za-z0-9_.\-]+)\s*=`)

// ruffDepRe matches a quoted requirement naming ruff at the start of a line or array item of pyproject.toml.
var ruffDepRe = regexp.MustCompile(`(?im)(?:^|[\[,])[ \t]*(?:"ruff(?:[^\w.\-"\n][^"\n]*)?"|'ruff(?:[^\w.\-'\n][^'\n]*)?')`)

// hasRuffDependency reports ruff in what `uv run` installs by default: project dependencies and the dev
// group. Another group, an extra or a "ruff" string elsewhere leaves it missing from the project env.
// ponytail: line scan, not a TOML parser (stdlib has none); a form it misses gets uvx, which still runs.
func hasRuffDependency(repoRoot string) bool {
	data, err := os.ReadFile(filepath.Join(repoRoot, "pyproject.toml"))
	if err != nil {
		return false
	}
	table, key := "", ""
	for _, line := range strings.Split(string(data), "\n") {
		if m := tomlTableRe.FindStringSubmatch(line); m != nil {
			table, key = m[1], ""
			continue
		}
		if m := tomlKeyRe.FindStringSubmatch(line); m != nil {
			key = m[1]
		}
		deps := table == "dependency-groups" && key == "dev" ||
			table == "project" && key == "dependencies" || table == "tool.uv" && key == "dev-dependencies"
		if deps && ruffDepRe.MatchString(line) {
			return true
		}
	}
	return false
}

// derived is one profile line horde init fills from the repository: key is the template key's prefix; confirmed is
// a person's answer at the terminal, written without the derived marker.
type derived struct {
	key, value, why string
	confirmed       bool
}

// deriveLines derives every profile line init can fill from the files in repoRoot, each with its reason. Tests and
// Lint prefer matching GitHub Actions jobs (deriveCIChecks), falling back to go.mod, pyproject.toml, package.json, or
// TODO with the omitted marker when no fallback exists. Setup comes from the lock file, Ship command is none with an
// origin remote and merge otherwise (pr-merge and executable ship scripts are only candidates in the marker), Repository size class
// splits at 2000 tracked files, Migrations takes the first tracked migrations/alembic dir, Dispatcher defaults to on,
// and Code dirs / Open dirs split tracked top-level entries (docs-like open, the rest closed).
func deriveLines(repoRoot string) []derived {
	has := func(p ...string) bool { return repo.FileExists(filepath.Join(append([]string{repoRoot}, p...)...)) }
	var out []derived
	add := func(key, value, why string) { out = append(out, derived{key: key, value: value, why: why}) }
	var fbTests, fbLint derived
	switch {
	case has("go.mod"):
		fbTests = derived{key: "Tests", value: "go test ./...", why: "go.mod"}
		fbLint = derived{key: "Lint", value: "go vet ./...", why: "go.mod"}
	case has("pyproject.toml"):
		fbTests = derived{key: "Tests", value: "uv run pytest -q", why: "pyproject.toml"}
		// uv run finds ruff only when the project env installs it; CI may run it through an action instead.
		switch {
		case hasRuffDependency(repoRoot):
			fbLint = derived{key: "Lint", value: "uv run ruff check .", why: "ruff dependency in pyproject.toml"}
		case hasRuffConfig(repoRoot):
			fbLint = derived{key: "Lint", value: "uvx ruff check .", why: "ruff in pyproject.toml or CI, not a dependency"}
		}
	case has("package.json"):
		fbTests = derived{key: "Tests", value: "pnpm test", why: "package.json"}
		fbLint = derived{key: "Lint", value: "pnpm lint", why: "package.json"}
	}
	ciTests, ciLint := deriveCIChecks(repoRoot)
	addCheck := func(key string, ci ciCheck, fb derived) {
		switch {
		case ci.cmd != "":
			add(key, ci.cmd, ci.why)
		case fb.value != "":
			why := fb.why
			if ci.omitted != "" {
				why += "; " + ci.omitted
			}
			add(key, fb.value, why)
		case ci.omitted != "":
			add(key, "TODO", ci.omitted)
		}
	}
	addCheck("Tests", ciTests, fbTests)
	addCheck("Lint", ciLint, fbLint)
	switch {
	case has("uv.lock"):
		add("Setup", "uv sync", "uv.lock")
	case has("pnpm-lock.yaml"):
		add("Setup", "pnpm install", "pnpm-lock.yaml")
	case has("package-lock.json"):
		add("Setup", "npm ci", "package-lock.json")
	case has("go.mod"):
		add("Setup", "none", "go.mod alone: go fetches modules itself")
	default:
		add("Setup", "none", "no lock file found")
	}
	tracked := trackedFiles(repoRoot)
	if len(tracked) > 2000 {
		add("Repository size class", "large", fmt.Sprintf("%d tracked files, above 2000", len(tracked)))
	} else {
		add("Repository size class", "small", fmt.Sprintf("%d tracked files, 2000 or fewer", len(tracked)))
	}
	if dirs := migrationDirs(tracked); len(dirs) > 0 {
		add("Migrations", dirs[0], fmt.Sprintf("first of %d tracked migrations or alembic directories", len(dirs)))
	} else {
		add("Migrations", "none", "no tracked migrations or alembic directory")
	}
	add("Docs", "none", "no docs check found")
	add("Smoke skill or command", "none", "no smoke found")
	add("Executor agent types", "none", "no default")
	candidates, hasOrigin := shipCandidates(repoRoot)
	ship, why := "merge", "no origin remote"
	if hasOrigin { // pr-merge is only named: a derived value works before anyone has confirmed it
		ship, why, candidates = "none", "origin remote", append([]string{"pr-merge"}, candidates...)
	}
	if len(candidates) > 0 {
		why += "; candidates to confirm: " + strings.Join(candidates, ", ")
	}
	add("Ship command", ship, why)
	code, open := topLevelSplit(repoRoot)
	add("Dispatcher", "on", "a new profile; the first dispatcher launch is still the owner's")
	if len(code) > 0 {
		add("Code dirs", listValue(code), "every top-level entry that is not docs-like (fail closed)")
	}
	add("Open dirs", listValue(open), "docs-like top-level entries and .horde")
	if std := reviewerStandard(repoRoot); std != "none" {
		add("Reviewer standard", std, "first of .claude/*guide*.md, CLAUDE.md")
	} else {
		add("Reviewer standard", std, "no .claude/*guide*.md or CLAUDE.md")
	}
	add("Shared files only the lead edits", "none", "no default")
	return out
}

// deriveProfile fills tmpl with deriveLines: each line gets its value and a derived reason comment, the template's
// comment kept; the Other line is deleted.
func deriveProfile(repoRoot, tmpl string) string {
	return applyDerived(tmpl, deriveLines(repoRoot))
}

// applyDerived writes lines into tmpl; an unconfirmed line gets the "derived: <why>" comment a lead confirms later.
func applyDerived(tmpl string, lines []derived) string {
	var out []string
	for _, line := range strings.Split(tmpl, "\n") {
		if strings.HasPrefix(line, "Other:") {
			continue
		}
		if d, ok := derivedFor(line, lines); ok {
			comment := repo.CommentRe.FindString(line)
			line = line[:strings.IndexByte(line, ':')] + ": " + d.value
			if !d.confirmed {
				line += " <!-- derived: " + d.why + " -->"
			}
			line += comment
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// writeAtomicExec writes data to path atomically with mode 0o755.
func writeAtomicExec(path string, data []byte) error {
	return repo.WriteAtomicMode(path, data, 0o755)
}

type hookCmd struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
}

type hookMatcher struct {
	Matcher string    `json:"matcher,omitempty"`
	Hooks   []hookCmd `json:"hooks"`
}

type hooksSnippet struct {
	Hooks struct {
		SessionStart       []hookMatcher `json:"SessionStart"`
		PreToolUse         []hookMatcher `json:"PreToolUse"`
		PostToolUse        []hookMatcher `json:"PostToolUse"`
		PostToolUseFailure []hookMatcher `json:"PostToolUseFailure"`
		Stop               []hookMatcher `json:"Stop"`
		SubagentStop       []hookMatcher `json:"SubagentStop"`
	} `json:"hooks"`
}

// remoteNotChecked names the managed source install cannot read: server-managed settings, cached at a path the docs
// do not name.
const remoteNotChecked = "not checked: settings an organisation pushes from the claude.ai admin console; if they set allowManagedHooksOnly, these hooks never run"

// runInstall handles `horde install [--dir <bin-dir>] [--claude-dir <claude-dir>] [--print-only]` from any directory.
// It copies the running binary into --dir (default ~/.local/bin), or without --dir leaves a `horde` already on PATH
// (such as go install) in place and points the hooks there; installs the delegate skill (planSkill); and merges
// horde's six hooks (hordeHooks: 10 s timeout, 60 s for stop) into <claude dir>/settings.json (--claude-dir, else
// repo.ClaudeConfigDir). A settings file that is not a JSON object or has invalid hooks fails with the snippet printed
// and exit 1 before the binary is copied. When managed settings or a macOS configuration-profile plist sets
// allowManagedHooksOnly true, it writes no settings and prints the snippet for the administrator (exit 0); an
// unreadable managed file is named and hooks are written anyway. --print-only still installs the binary and skill,
// writing no settings. Every exit 0 run ends with pathNote (when needed), checkPrograms lines, and the next command.
func runInstall(args []string, stdout, stderr io.Writer) int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	binDir := filepath.Join(home, ".local", "bin")
	claudeDir, err := repo.ClaudeConfigDir()
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	printOnly, dirGiven := false, false

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--dir":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, cliUsage)
				return 64
			}
			i++
			binDir, dirGiven = args[i], true
		case strings.HasPrefix(a, "--dir="):
			binDir, dirGiven = strings.TrimPrefix(a, "--dir="), true
		case a == "--claude-dir":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, cliUsage)
				return 64
			}
			i++
			claudeDir = args[i]
		case strings.HasPrefix(a, "--claude-dir="):
			claudeDir = strings.TrimPrefix(a, "--claude-dir=")
		case a == "--print-only":
			printOnly = true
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
	skill, err := planSkill(cwd, filepath.Join(claudeDir, "skills", "delegate"))
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}

	exe, err := executablePath()
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	binDst := filepath.Join(binDir, "horde")
	// after go install the binary already sits where the shell finds it: a second copy would only go stale
	stays := !dirGiven && filepath.Base(exe) == "horde" && onPath(filepath.Dir(exe))
	if stays {
		binDst = filepath.Clean(exe)
	}
	snippet := hordeHooks(binDst)
	snippetJSON, err := json.MarshalIndent(snippet, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	settingsPath := filepath.Join(claudeDir, "settings.json")
	managedBy, unreadable := "", []string(nil)
	var plan settingsPlan
	if !printOnly {
		managedBy, unreadable = managedHooksOnly(managedSettingsDir())
		if managedBy == "" {
			var bad []string
			managedBy, bad = plistHooksOnly(managedPlists())
			unreadable = append(unreadable, bad...)
		}
		if managedBy == "" {
			if plan, err = planSettings(settingsPath, snippet); err != nil {
				fmt.Fprintf(stderr, "horde: %s %v; nothing installed, add the hooks below yourself\n", settingsPath, err)
				fmt.Fprintf(stdout, "%s\n", snippetJSON)
				return 1
			}
		}
	}

	if stays {
		fmt.Fprintf(stdout, "binary stays at:  %s\n", binDst)
	} else {
		binData, err := os.ReadFile(exe)
		if err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		if err := writeAtomicExec(binDst, binData); err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		fmt.Fprintf(stdout, "installed binary: %s\n", binDst)
	}
	if err := skill.write(stdout); err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	for _, f := range unreadable {
		fmt.Fprintf(stdout, "managed settings %s cannot be read, so whether it allows user hooks is unknown\n", f)
	}
	switch {
	case printOnly:
		fmt.Fprintf(stdout, "\nAdd these hooks to your Claude Code settings:\n%s\n", snippetJSON)
	case managedBy != "":
		fmt.Fprintf(stdout, "\n%s sets allowManagedHooksOnly, so user hooks never run; %s not written.\nAsk the administrator to add these hooks to the managed settings:\n%s\n", managedBy, settingsPath, snippetJSON)
	case plan.data == nil:
		fmt.Fprintf(stdout, "hooks already in: %s\n", plan.path)
		fmt.Fprintln(stdout, remoteNotChecked)
	default:
		backup, err := plan.write(time.Now())
		if err != nil {
			fmt.Fprintf(stderr, "horde: %s: %v\n", plan.path, err)
			return 1
		}
		fmt.Fprintf(stdout, "hooks written:    %s\n", plan.path)
		if backup != "" {
			fmt.Fprintf(stdout, "backup:           %s\n", backup)
		}
		fmt.Fprintln(stdout, remoteNotChecked)
	}
	fmt.Fprintln(stdout)
	if note := pathNote(binDst); note != "" {
		fmt.Fprintln(stdout, note)
	}
	checkPrograms(stdout)
	return 0
}
