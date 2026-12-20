package horde

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestDeriveProfileEmptyDirDefaults(t *testing.T) {
	dir := t.TempDir()
	got := deriveProfile(dir, profileMD)
	for _, want := range []string{
		"\nSetup: none <!-- derived: no lock file found -->\n",
		"\nDispatcher: on <!-- derived: a new profile; the first dispatcher launch is still the owner's -->\n",
		"\nCode dirs: TODO\n",
		"\nOpen dirs: .horde <!-- derived: docs-like top-level entries and .horde -->\n",
		"pull request number): merge <!-- derived: no origin remote --> <!-- merge:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("profile missing %q:\n%s", want, got)
		}
	}
}

func TestDeriveProfileGoAndShipBin(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	testkit.Write(t, filepath.Join(mainDir, "go.mod"), "module example\n")
	if err := os.MkdirAll(filepath.Join(mainDir, "scripts", "ship"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(mainDir, "scripts", "ship", "main.go"), "package main\n")

	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	got := testkit.Read(t, filepath.Join(mainDir, ".horde", "profile.md"))
	for _, want := range []string{
		"\nTests: go test ./... <!-- derived: go.mod -->\n",
		"\nLint: go vet ./... <!-- derived: go.mod -->\n",
		"\nMigrations: none <!-- derived: no tracked migrations or alembic directory -->\n",
		"Ship command (the lead runs it through `horde ship`; `{pr}` is the pull request number): merge <!-- derived: no origin remote --> <!-- merge:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("profile.md missing %q:\n%s", want, got)
		}
	}
}

func TestDeriveProfilePythonAndRuff(t *testing.T) {
	t.Run("pyproject without ruff", func(t *testing.T) {
		dir := t.TempDir()
		testkit.Write(t, filepath.Join(dir, "pyproject.toml"), "[project]\nname = \"demo\"\n")
		got := deriveProfile(dir, profileMD)
		if !strings.Contains(got, "\nTests: uv run pytest -q <!-- derived: pyproject.toml -->\n") {
			t.Errorf("missing pytest:\n%s", got)
		}
		if !strings.Contains(got, "\nLint: TODO") {
			t.Errorf("lint should stay TODO without ruff:\n%s", got)
		}
	})

	t.Run("pyproject with ruff", func(t *testing.T) {
		dir := t.TempDir()
		testkit.Write(t, filepath.Join(dir, "pyproject.toml"), "[tool.ruff]\nline-length = 100\n")
		got := deriveProfile(dir, profileMD)
		if !strings.Contains(got, "\nTests: uv run pytest -q <!-- derived: pyproject.toml -->\n") {
			t.Errorf("missing pytest:\n%s", got)
		}
		if !strings.Contains(got, "\nLint: uvx ruff check . <!-- derived: ruff in pyproject.toml or CI, not a dependency -->\n") {
			t.Errorf("missing ruff lint:\n%s", got)
		}
	})

	t.Run("ruff in github workflows", func(t *testing.T) {
		dir := t.TempDir()
		testkit.Write(t, filepath.Join(dir, "pyproject.toml"), "[project]\nname = \"demo\"\n")
		wf := filepath.Join(dir, ".github", "workflows")
		if err := os.MkdirAll(wf, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(wf, "ci.yml"), "run: uv run ruff check .\n")
		got := deriveProfile(dir, profileMD)
		if !strings.Contains(got, "\nLint: uvx ruff check . <!-- derived: ruff in pyproject.toml or CI, not a dependency -->\n") {
			t.Errorf("missing ruff lint from workflow:\n%s", got)
		}
	})

	for name, c := range map[string]struct{ pyproject, want string }{
		"ruff-action only":                {"[tool.ruff]\n", "uvx ruff check . <!-- derived: ruff in pyproject.toml or CI, not a dependency -->"},
		"ruff outside a dependency table": {"[tool.ruff.lint.isort]\nknown-first-party = [\"ruff\"]\n[build-system]\nrequires = [\"ruff\"]\n", "uvx ruff check . <!-- derived: ruff in pyproject.toml or CI, not a dependency -->"},
		"multi-line project dependency":   {"[project]\nname = \"demo\"\ndependencies = [\n  \"httpx>=1\", # http\n  \"ruff>=0.5\",\n]\n", "uv run ruff check . <!-- derived: ruff dependency in pyproject.toml -->"},
		"uv dev-dependencies":             {"[tool.uv]\ndev-dependencies = [\"pytest\", \"ruff\"]\n", "uv run ruff check . <!-- derived: ruff dependency in pyproject.toml -->"},
		"optional dependency":             {"[project.optional-dependencies]\ndev = ['ruff']\n", "uvx ruff check . <!-- derived: ruff in pyproject.toml or CI, not a dependency -->"},
		"lint group":                      {"[dependency-groups]\ndev = [\"pytest\"]\nlint = [\n  \"ruff\",\n]\n", "uvx ruff check . <!-- derived: ruff in pyproject.toml or CI, not a dependency -->"},
		"ruff-lsp is not ruff":            {"[dependency-groups]\ndev = [\"ruff-lsp\"]\n", "uvx ruff check . <!-- derived: ruff in pyproject.toml or CI, not a dependency -->"},
		"group dependency":                {"[dependency-groups]\ndev = [\"ruff>=0.5\"]\n", "uv run ruff check . <!-- derived: ruff dependency in pyproject.toml -->"},
		"bare with marker":                {"[project]\ndependencies = [\n  \"ruff; python_version >= '3.9'\",\n]\n", "uv run ruff check . <!-- derived: ruff dependency in pyproject.toml -->"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			testkit.Write(t, filepath.Join(dir, "pyproject.toml"), c.pyproject)
			wf := filepath.Join(dir, ".github", "workflows")
			if err := os.MkdirAll(wf, 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(wf, "ci.yml"), "jobs:\n  lint:\n    steps:\n      - uses: astral-sh/ruff-action@v3\n")
			got := deriveProfile(dir, profileMD)
			if !strings.Contains(got, "\nLint: "+c.want+"\n") {
				t.Errorf("want Lint %q:\n%s", c.want, got)
			}
		})
	}
}

func TestDeriveProfileNodeAndShipWatch(t *testing.T) {
	dir := t.TempDir()
	testkit.Write(t, filepath.Join(dir, "package.json"), "{}\n")
	if err := os.MkdirAll(filepath.Join(dir, ".claude", "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, ".claude", "scripts", "ship-watch.sh"), "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(dir, ".claude", "scripts", "ship-watch.sh"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := deriveProfile(dir, profileMD)
	for _, want := range []string{
		"\nTests: pnpm test <!-- derived: package.json -->\n",
		"\nLint: pnpm lint <!-- derived: package.json -->\n",
		"): merge <!-- derived: no origin remote; candidates to confirm: .claude/scripts/ship-watch.sh --> <!-- merge:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("profile missing %q:\n%s", want, got)
		}
	}
}

func TestInstallBinarySkillAndHooksJSON(t *testing.T) {
	mainDir, worktree := testkit.Repo(t)
	skillDir := filepath.Join(mainDir, "skills", "delegate")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(skillDir, "SKILL.md"), "# delegate\n")

	fakeBin := filepath.Join(t.TempDir(), "fake-horde")
	testkit.Write(t, fakeBin, "#!/bin/sh\necho fake\n")
	origExe := executablePath
	executablePath = func() (string, error) { return fakeBin, nil }
	defer func() { executablePath = origExe }()

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWD)
	if err := os.Chdir(worktree); err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	claudeDir := filepath.Join(tmp, "claude")

	var out, errb strings.Builder
	code := run([]string{"install", "--print-only", "--dir", binDir, "--claude-dir", claudeDir}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d, stderr=%q, stdout=%q", code, errb.String(), out.String())
	}

	// Binary copied atomically with 0755.
	binDst := filepath.Join(binDir, "horde")
	fi, err := os.Stat(binDst)
	if err != nil {
		t.Fatalf("installed binary missing: %v", err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Errorf("binary mode = %o, want 0755", fi.Mode().Perm())
	}
	if got := testkit.Read(t, binDst); got != "#!/bin/sh\necho fake\n" {
		t.Errorf("binary content = %q", got)
	}
	entries, _ := os.ReadDir(binDir)
	if len(entries) != 1 {
		t.Errorf("unexpected files in binDir: %v", entries)
	}

	// Skill symlink points to main checkout's skills/delegate even when run from worktree.
	skillDst := filepath.Join(claudeDir, "skills", "delegate")
	target, err := os.Readlink(skillDst)
	if err != nil {
		t.Fatalf("skill symlink missing: %v", err)
	}
	if target != skillDir {
		t.Errorf("symlink target = %q, want %q", target, skillDir)
	}

	// Output contains paths and valid hooks JSON snippet.
	stdout := out.String()
	if !strings.Contains(stdout, binDst) || !strings.Contains(stdout, skillDst) {
		t.Errorf("stdout missing installed paths:\n%s", stdout)
	}
	jsonStart := strings.IndexByte(stdout, '{')
	if jsonStart < 0 {
		t.Fatalf("stdout missing JSON snippet:\n%s", stdout)
	}
	var parsed hooksSnippet
	if err := json.Unmarshal([]byte(stdout[jsonStart:]), &parsed); err != nil {
		t.Fatalf("invalid hooks JSON: %v\n%s", err, stdout[jsonStart:])
	}
	if got := parsed.Hooks.SessionStart[0].Hooks[0].Command; got != binDst+" hook session-start" {
		t.Errorf("SessionStart command = %q", got)
	}
	if got := parsed.Hooks.PostToolUse[0].Matcher; got != "Bash" {
		t.Errorf("PostToolUse matcher = %q", got)
	}
	if got := parsed.Hooks.PostToolUse[0].Hooks[0].Command; got != binDst+" hook post-tool" {
		t.Errorf("PostToolUse command = %q", got)
	}
	if got := parsed.Hooks.PostToolUseFailure[0].Matcher; got != "Bash" {
		t.Errorf("PostToolUseFailure matcher = %q", got)
	}
	if got := parsed.Hooks.Stop[0].Hooks[0].Command; got != binDst+" hook stop" {
		t.Errorf("Stop command = %q", got)
	}
	if got := parsed.Hooks.SubagentStop[0].Hooks[0].Command; got != binDst+" hook stop" {
		t.Errorf("SubagentStop command = %q", got)
	}

	// Re-running install updates an existing symlink cleanly.
	out.Reset()
	errb.Reset()
	if code := run([]string{"install", "--dir=" + binDir, "--claude-dir=" + claudeDir}, &out, &errb); code != 0 {
		t.Fatalf("second install exit %d, stderr=%q", code, errb.String())
	}
}

func TestInstallRejectsBadArgsAndMissingSkill(t *testing.T) {
	cases := [][]string{
		{"install", "--unknown"},
		{"install", "--dir"},
		{"install", "--dir", ""},
		{"install", "--dir="},
		{"install", "--claude-dir"},
		{"install", "--claude-dir", ""},
		{"install", "--claude-dir="},
		{"install", "extra"},
	}
	for _, args := range cases {
		var out, errb strings.Builder
		code := run(args, &out, &errb)
		if code != 64 {
			t.Errorf("%v: exit %d, want 64", args, code)
		}
		if !strings.Contains(errb.String(), "usage: horde init [dir]") {
			t.Errorf("%v: stderr = %q, want usage", args, errb.String())
		}
	}

	fakeBin := filepath.Join(t.TempDir(), "fake-horde")
	testkit.Write(t, fakeBin, "bin")
	origExe := executablePath
	executablePath = func() (string, error) { return fakeBin, nil }
	defer func() { executablePath = origExe }()

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWD)

	t.Run("missing skill leaves bin untouched", func(t *testing.T) {
		noSkillRepo, _ := testkit.Repo(t)
		if err := os.Chdir(noSkillRepo); err != nil {
			t.Fatal(err)
		}
		tmp := t.TempDir()
		binDir := filepath.Join(tmp, "bin")
		var out, errb strings.Builder
		code := run([]string{"install", "--dir", binDir, "--claude-dir", filepath.Join(tmp, "claude")}, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), "SKILL.md") {
			t.Errorf("missing skill: exit %d, stderr=%q", code, errb.String())
		}
		if _, err := os.Stat(filepath.Join(binDir, "horde")); !os.IsNotExist(err) {
			t.Errorf("failed install must not write binary, stat err = %v", err)
		}
	})

	t.Run("non-symlink skill dir refused without writing bin", func(t *testing.T) {
		mainDir, _ := testkit.Repo(t)
		skillDir := filepath.Join(mainDir, "skills", "delegate")
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(skillDir, "SKILL.md"), "# delegate\n")
		if err := os.Chdir(mainDir); err != nil {
			t.Fatal(err)
		}

		tmp := t.TempDir()
		binDir := filepath.Join(tmp, "bin")
		claudeDir := filepath.Join(tmp, "claude")
		if err := os.MkdirAll(filepath.Join(claudeDir, "skills", "delegate"), 0o755); err != nil {
			t.Fatal(err)
		}

		var out, errb strings.Builder
		code := run([]string{"install", "--dir", binDir, "--claude-dir", claudeDir}, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), "not a symlink") {
			t.Errorf("non-symlink dir: exit %d, stderr=%q", code, errb.String())
		}
		if _, err := os.Stat(filepath.Join(binDir, "horde")); !os.IsNotExist(err) {
			t.Errorf("refused install must not write binary, stat err = %v", err)
		}
	})

	t.Run("relative dir resolves to absolute path in hooks JSON", func(t *testing.T) {
		mainDir, _ := testkit.Repo(t)
		skillDir := filepath.Join(mainDir, "skills", "delegate")
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(skillDir, "SKILL.md"), "# delegate\n")
		if err := os.Chdir(mainDir); err != nil {
			t.Fatal(err)
		}

		var out, errb strings.Builder
		code := run([]string{"install", "--print-only", "--dir", "rel-bin", "--claude-dir", "rel-claude"}, &out, &errb)
		if code != 0 {
			t.Fatalf("exit %d, stderr=%q", code, errb.String())
		}
		stdout := out.String()
		jsonStart := strings.IndexByte(stdout, '{')
		if jsonStart < 0 {
			t.Fatalf("missing JSON in stdout:\n%s", stdout)
		}
		var parsed hooksSnippet
		if err := json.Unmarshal([]byte(stdout[jsonStart:]), &parsed); err != nil {
			t.Fatalf("invalid hooks JSON: %v", err)
		}
		wantCmd := filepath.Join(mainDir, "rel-bin", "horde") + " hook session-start"
		if got := parsed.Hooks.SessionStart[0].Hooks[0].Command; got != wantCmd {
			t.Errorf("SessionStart command = %q, want %q", got, wantCmd)
		}
	})
}

func TestSyncProfileAddsPostAcceptPaths(t *testing.T) {
	existing := "# Horde profile for this repository\n\n## Ship\nShip command (the lead runs it through `horde ship`; `{pr}` is the pull request number): none\n"
	updated, added := syncProfile(existing, profileMD)
	if !strings.Contains(updated, "\nPost-accept paths: TODO (default: none ") {
		t.Errorf("Post-accept paths not appended:\n%s", updated)
	}
	found := false
	for _, k := range added {
		if k == "Post-accept paths" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("Post-accept paths missing from addedKeys: %v", added)
	}
}

func TestDropRetiredKeysLineEndings(t *testing.T) {
	cases := []struct{ in, want, removed string }{
		{"a\r\nUse opus for: x\r\nb\r\n", "a\r\nb\r\n", "Use opus for: x"},                              // CRLF kept on the other lines
		{"a\nDefault executor model: sonnet", "a", "Default executor model: sonnet"},                    // last line, no trailing newline
		{"## Ship\nUse opus for: x\n  more\n\n  kept\n", "## Ship\n\n  kept\n", "Use opus for: x more"}, // any section; a blank line ends the continuation
	}
	for _, c := range cases {
		got, removed := dropRetiredKeys(c.in)
		if got != c.want || len(removed) != 1 || removed[0] != c.removed {
			t.Errorf("dropRetiredKeys(%q) = %q, %q; want %q, [%q]", c.in, got, removed, c.want, c.removed)
		}
	}
}
