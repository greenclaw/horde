package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
)

// commitPaths commits one file per path; a trailing / makes a directory holding x.txt.
func commitPaths(t *testing.T, dir string, paths ...string) {
	t.Helper()
	files := map[string]string{}
	for _, p := range paths {
		if strings.HasSuffix(p, "/") {
			p += "x.txt"
		}
		files[p] = "x\n"
	}
	commitFiles(t, dir, files, "files")
}

func wantLines(t *testing.T, got string, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains(got, "\n"+l+"\n") {
			t.Errorf("profile missing line %q:\n%s", l, got)
		}
	}
}

func TestInitFillsProfileUvNoRemote(t *testing.T) {
	mainDir, _ := testkit.Repo(t) // a.txt is the unknown root file
	commitPaths(t, mainDir, "uv.lock", "docs/", "README.md", "src/")
	actions, err := initRepo(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(mainDir, ".horde", "profile.md")
	got := testkit.Read(t, profile)
	wantLines(t, got,
		"Setup: uv sync <!-- derived: uv.lock -->",
		"Beck: on <!-- derived: a new profile; the first beck launch is still the owner's -->",
		"Code dirs: a.txt, src, uv.lock <!-- derived: every top-level entry that is not docs-like (fail closed) -->",
		"Open dirs: README.md, docs, .horde <!-- derived: docs-like top-level entries and .horde -->",
		"Smoke skill or command: none <!-- derived: no smoke found -->",
		"Reviewer standard (what counts as a defect here): none <!-- derived: no .claude/*guide*.md or CLAUDE.md -->",
		"Migrations: none <!-- derived: no tracked migrations or alembic directory -->",
		"Shared files only the lead edits: none <!-- derived: no default -->",
	)
	if !strings.Contains(got, "pull request number): merge <!-- derived: no origin remote --> <!-- merge:") {
		t.Errorf("Ship command must be merge without a remote:\n%s", got)
	}
	if strings.Contains(got, "\nOther:") {
		t.Errorf("Other line must be deleted:\n%s", got)
	}
	if _, err := beckPrepare(mainDir, false); err != nil {
		t.Errorf("horde beck checks refuse the derived profile: %v", err)
	}
	want := "confirm the derived lines Setup, Smoke, Ship command and Reviewer standard of " + profile + " with the owner (horde profile set)"
	if !strings.Contains(strings.Join(actions, "\n"), want) {
		t.Errorf("actions = %q, want %q", actions, want)
	}
}

func TestInitFillsProfileGoWithOrigin(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	commitPaths(t, mainDir, "go.mod", "CLAUDE.md", ".claude/review-guide.md", "app/migrations/0001.py", "LICENSE")
	testkit.Git(t, mainDir, "remote", "add", "origin", filepath.Join(t.TempDir(), "remote.git"))
	if err := os.MkdirAll(filepath.Join(mainDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, "scripts", "ship.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	got := testkit.Read(t, filepath.Join(mainDir, ".horde", "profile.md"))
	wantLines(t, got,
		"Setup: none <!-- derived: go.mod alone: go fetches modules itself -->",
		"Migrations: app/migrations <!-- derived: first of 1 tracked migrations or alembic directories -->",
		"Reviewer standard (what counts as a defect here): .claude/review-guide.md <!-- derived: first of .claude/*guide*.md, CLAUDE.md -->",
		"Open dirs: .claude, CLAUDE.md, LICENSE, .horde <!-- derived: docs-like top-level entries and .horde -->",
		"Code dirs: a.txt, app, go.mod <!-- derived: every top-level entry that is not docs-like (fail closed) -->",
	)
	if !strings.Contains(got, "pull request number): none <!-- derived: origin remote; candidates to confirm: scripts/ship.sh --> <!-- merge:") {
		t.Errorf("Ship command must be none with origin, the script only named in the comment:\n%s", got)
	}
}

func TestInitKeepsExistingProfile(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	commitPaths(t, mainDir, "uv.lock")
	profile := filepath.Join(mainDir, ".horde", "profile.md")
	if err := os.MkdirAll(filepath.Dir(profile), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, profile, "my own notes\n")
	actions, err := initRepo(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := testkit.Read(t, profile); got != "my own notes\n" {
		t.Errorf("existing profile changed:\n%s", got)
	}
	if strings.Contains(strings.Join(actions, "\n"), "confirm the derived lines") {
		t.Errorf("no confirm line for an existing profile: %q", actions)
	}
}

func TestInitNoTerminalPrintsConfirmLine(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	var out, errb strings.Builder
	if code := run([]string{"init", mainDir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "confirm the derived lines Setup, Smoke, Ship command and Reviewer standard of ") {
		t.Errorf("no confirm line:\n%s", out.String())
	}
}

func TestAskProfileKeepsAndReplaces(t *testing.T) {
	lines := []derived{{"Setup", "uv sync", "uv.lock"}, {"Repository size class", "small", "5 files"}, {"Beck", "on", "new"}}
	var out strings.Builder
	// size class is asked first (template order): Enter keeps it; Setup gets new text; input ends before Beck.
	answers := askProfile(strings.NewReader("\nmake setup\n"), &out, profileMD, lines)
	for _, want := range []string{"Repository size class [small] (5 files): ", "Setup [uv sync] (uv.lock): ", "Beck [on] (new): "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("prompts missing %q:\n%s", want, out.String())
		}
	}
	got := applyDerived(profileMD, answers, false)
	wantLines(t, got, "Setup: make setup", "Beck: on")
	if !strings.Contains(got, "\nRepository size class: small   <!-- large:") || strings.Contains(got, "derived:") {
		t.Errorf("answers not applied as confirmed values:\n%s", got)
	}
}

func TestInitAskWritesAnswers(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	commitPaths(t, mainDir, "uv.lock")
	ask := func(tmpl string, lines []derived) []derived {
		return askProfile(strings.NewReader("\n\nuv sync --frozen\n"), &strings.Builder{}, tmpl, lines)
	}
	actions, err := initRepoAsk(mainDir, ask)
	if err != nil {
		t.Fatal(err)
	}
	got := testkit.Read(t, filepath.Join(mainDir, ".horde", "profile.md"))
	wantLines(t, got, "Setup: uv sync --frozen", "Beck: on")
	if strings.Contains(got, "derived:") || strings.Contains(strings.Join(actions, "\n"), "confirm the derived lines") {
		t.Errorf("answered lines must not stay marked:\n%s\n%q", got, actions)
	}
}

func TestShipCandidatesListExecutableScripts(t *testing.T) {
	dir := t.TempDir()
	write := func(rel string, mode os.FileMode) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("scripts/ship.md", 0o644)
	write("scripts/ship-lib.sh", 0o644)
	write("scripts/ship/main.go", 0o644)
	if got, _ := shipCandidates(dir); len(got) != 0 {
		t.Errorf("non-executable files and directories listed: %q", got)
	}
	write("scripts/ship.sh", 0o755)
	write(".claude/scripts/ship-watch.sh", 0o755)
	if got, origin := shipCandidates(dir); strings.Join(got, ",") != ".claude/scripts/ship-watch.sh,scripts/ship.sh" || origin {
		t.Errorf("candidates %q origin %v", got, origin)
	}
	got := deriveProfile(dir, profileMD)
	if !strings.Contains(got, "pull request number): merge <!-- derived: no origin remote; candidates to confirm: .claude/scripts/ship-watch.sh, scripts/ship.sh --> <!-- merge:") {
		t.Errorf("a candidate must never be the value:\n%s", got)
	}
}

func TestTopLevelSplitBeforeFirstCommitSkipsIgnored(t *testing.T) {
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	for _, p := range []string{".gitignore", "node_modules/m.js", "src/a.go", "README.md"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(dir, p), "node_modules/\n")
	}
	code, open := topLevelSplit(dir)
	if strings.Join(code, ",") != ".gitignore,src" || strings.Join(open, ",") != "README.md,.horde" {
		t.Errorf("code %q open %q", code, open)
	}
}

func TestAskProfileKeepsPartialLastLine(t *testing.T) {
	lines := []derived{{"Setup", "uv sync", "uv.lock"}, {"Beck", "on", "new"}}
	answers := askProfile(strings.NewReader("make setup"), &strings.Builder{}, profileMD, lines)
	if answers[0].value != "make setup" || answers[1].value != "on" {
		t.Errorf("answers = %v", answers)
	}
}
