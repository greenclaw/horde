package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// BECK-ESCAPE (2026-12-14): an ignored .claude/ was writable to a beck, and the Ship command horde ship runs
// unsandboxed lived in it.

// escapeRepo is beckRepo with the given untracked files written in the main checkout.
func escapeRepo(t *testing.T, profile string, untracked ...string) string {
	t.Helper()
	main := beckRepo(t, profile)
	for _, f := range untracked {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(main, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(main, f), "x\n")
	}
	return main
}

// escapeDenies are the sandbox denyWrite entries and the Edit deny rules of main's beck settings.
func escapeDenies(t *testing.T, main string) (deny, edit []string) {
	t.Helper()
	p, err := beckPrepare(main, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Sandbox     struct{ Filesystem struct{ DenyWrite []string } }
		Permissions struct{ Deny []string }
	}
	readJSON(t, p.settings, &s)
	return s.Sandbox.Filesystem.DenyWrite, s.Permissions.Deny
}

func wantDenied(t *testing.T, deny, edit []string, main string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		for _, tree := range []string{main, filepath.Join(main, ".worktrees", "*")} {
			p := filepath.Join(tree, rel)
			if !slices.Contains(deny, p) {
				t.Errorf("denyWrite lacks %s: %q", p, deny)
			}
			if !slices.Contains(edit, "Edit(/"+p+")") || !slices.Contains(edit, "Edit(/"+p+"/**)") {
				t.Errorf("permissions.deny lacks Edit(/%s) and its /**: %q", p, edit)
			}
		}
	}
}

func wantOpen(t *testing.T, deny, edit []string, main string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		for _, tree := range []string{main, filepath.Join(main, ".worktrees", "*")} {
			p := filepath.Join(tree, rel)
			if slices.Contains(deny, p) || slices.Contains(edit, "Edit(/"+p+")") {
				t.Errorf("%s is denied: %q", p, deny)
			}
		}
	}
}

func TestBeckEscapeIgnoredShipScriptDenied(t *testing.T) {
	newBeckFake(t)
	main := escapeRepo(t, beckOn+"Ship command (the lead runs it): bash .claude/scripts/s.sh ship {pr}\n", ".claude/scripts/s.sh", ".gitignore")
	testkit.Write(t, filepath.Join(main, ".gitignore"), ".claude/\n")
	deny, edit := escapeDenies(t, main)
	wantDenied(t, deny, edit, main, ".claude")
}

func TestBeckEscapeOpenSubPathStaysWritable(t *testing.T) {
	newBeckFake(t)
	main := escapeRepo(t, "Beck: on\nCode dirs: backend, *.go\nOpen dirs: docs, .horde, .claude/sessions\n",
		".claude/sessions/log.md", ".claude/scripts/s.sh", ".claude/agents/a.md", ".claude/notes.md", ".worktrees/x/.claude/wt-only/y")
	deny, edit := escapeDenies(t, main)
	// a child only an executor's tree has is denied in every tree too
	wantDenied(t, deny, edit, main, ".claude/scripts", ".claude/agents", ".claude/notes.md", ".claude/wt-only")
	wantOpen(t, deny, edit, main, ".claude", ".claude/sessions")
}

func TestBeckEscapeDeeperOpenSubPath(t *testing.T) {
	newBeckFake(t)
	main := escapeRepo(t, "Beck: on\nCode dirs: backend, *.go, docs/gen\nOpen dirs: docs, .horde, .claude/a/b\n",
		".claude/a/b/x", ".claude/a/c/x", ".claude/z", "docs/gen/x")
	deny, edit := escapeDenies(t, main)
	// a Code sub-path inside an Open entry is denied as a Code entry is
	wantDenied(t, deny, edit, main, ".claude/a/c", ".claude/z", "docs/gen")
	wantOpen(t, deny, edit, main, ".claude", ".claude/a", ".claude/a/b", "docs")
}

func TestBeckEscapeOpenDirHoldingShipScriptRefuses(t *testing.T) {
	newBeckFake(t)
	main := escapeRepo(t, "Beck: on\nCode dirs: backend, *.go\nOpen dirs: docs, .horde, .claude\nShip command (the lead runs it): bash '.claude/scripts/s.sh' ship {pr}\n",
		".claude/scripts/s.sh")
	var out, errb bytes.Buffer
	if code := run([]string{"beck", "--settings-only", main}, &out, &errb); code != 1 ||
		!strings.Contains(out.String(), ".claude/scripts/s.sh") || !strings.Contains(out.String(), "Ship command") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

func TestBeckEscapeCommandChecks(t *testing.T) {
	cases := []struct{ name, profile, want string }{
		// the file is closed, its directory is not: a sibling it sources stays writable
		{"directory open", "Beck: on\nCode dirs: backend, *.go, .claude/scripts/s.sh\nOpen dirs: docs, .horde, .claude\nShip command (x): .claude/scripts/s.sh {pr}\n", "Ship command"},
		{"regenerable", "Beck: on\nCode dirs: backend, *.go\nOpen dirs: docs, .horde, .claude\nRegenerable: go.sum -> sh .claude/scripts/s.sh\n", "Regenerable"},
		{"symlink into open", "Beck: on\nCode dirs: backend, *.go\nOpen dirs: docs, .horde, .claude\nShip command (x): backend/link {pr}\n", "Ship command"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			newBeckFake(t)
			main := escapeRepo(t, c.profile, ".claude/scripts/s.sh")
			if err := os.Symlink(filepath.Join(main, ".claude", "scripts", "s.sh"), filepath.Join(main, "backend", "link")); err != nil {
				t.Fatal(err)
			}
			if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), ".claude/scripts/s.sh") {
				t.Fatalf("err = %v, want %q and the path", err, c.want)
			}
		})
	}
}

// A name that only begins with two dots (..ship.sh, ..tools/) lies inside the repository; ../ship.sh does not.
func TestBeckEscapeDotDotPrefixedShipScriptRefuses(t *testing.T) {
	newBeckFake(t)
	main := escapeRepo(t, "", "..ship.sh", "..tools/s.sh")
	for _, script := range []string{"..ship.sh", "..tools/s.sh"} {
		entry, _, _ := strings.Cut(script, "/")
		testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), "Beck: on\nCode dirs: backend, *.go\nOpen dirs: docs, .horde, "+entry+"\nShip command: ./"+script+"\n")
		if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), "Ship command names") || !strings.Contains(err.Error(), script) {
			t.Errorf("a writable Ship command %s: err = %v, want a refusal that names it", script, err)
		}
	}
	testkit.Write(t, filepath.Join(filepath.Dir(main), "ship.sh"), "x\n")
	testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), beckOn+"Ship command: ../ship.sh\n")
	if _, err := beckPrepare(main, false, false); err != nil {
		t.Errorf("a Ship command outside the repository: %v", err)
	}
}

// The main checkout named in another letter case is still the main checkout where the file system says so (macOS).
func TestBeckEscapeOtherLetterCaseShipScriptRefuses(t *testing.T) {
	newBeckFake(t)
	main := escapeRepo(t, "", "docs/ship.sh")
	other := filepath.Join(filepath.Dir(main), strings.ToUpper(filepath.Base(main)))
	testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), beckOn+"Ship command: "+other+"/docs/ship.sh\n")
	_, serr := os.Stat(other)
	if _, err := beckPrepare(main, false, false); (serr == nil) != (err != nil && strings.Contains(err.Error(), "Ship command names")) {
		t.Errorf("%s is the main checkout: %v; err = %v", other, serr == nil, err)
	}
}

// A script that does not exist yet, under a closed link to an open directory: the dispatcher could create it.
func TestBeckEscapeMissingShipScriptUnderLinkRefuses(t *testing.T) {
	newBeckFake(t)
	main := escapeRepo(t, beckOn+"Ship command: backend/link/new.sh\n")
	if err := os.Symlink(filepath.Join(main, "docs"), filepath.Join(main, "backend", "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), "docs/new.sh") {
		t.Errorf("err = %v, want a refusal that names docs/new.sh", err)
	}
}

// Every link on the way to the program counts: an open one could be pointed elsewhere, a missing target created.
func TestBeckEscapeLinkChainShipScript(t *testing.T) {
	for _, c := range []struct{ name, link, target, link2, target2, ship, want string }{
		{"open link in the middle", "backend/ship.sh", "../docs/run", "docs/run", "../backend/a.py", "backend/ship.sh", "docs/run"},
		{"dangling file link", "backend/ship.sh", "../docs/new.sh", "", "", "backend/ship.sh", "docs/new.sh"},
		{"dangling directory link", "backend/link", "../docs/new", "", "", "backend/link/ship.sh", "docs/new/ship.sh"},
		{"parent of a link", "backend/link", "../docs/sub", "", "", "backend/link/../d.md", "docs/d.md"},
		{"file where a directory is needed", "backend/link", "../docs/sub/x", "", "", "backend/link/ship.sh", "docs/sub/x/ship.sh"},
		{"loop of links", "backend/link", "../docs/loop", "docs/loop", "loop", "backend/link/ship.sh", "docs/loop"},
		{"parent of a file", "", "", "", "", "docs/sub/x/../run.sh", "docs/sub/run.sh"},
		{"closed all the way", "backend/ship.sh", "run", "backend/run", "a.py", "backend/ship.sh", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			newBeckFake(t)
			main := escapeRepo(t, beckOn+"Ship command: "+c.ship+"\n", "docs/sub/x")
			for link, target := range map[string]string{c.link: c.target, c.link2: c.target2} {
				if link == "" {
					continue
				}
				if err := os.Symlink(target, filepath.Join(main, link)); err != nil {
					t.Fatal(err)
				}
			}
			_, err := beckPrepare(main, false, false)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), "("+c.want+")")) {
				t.Errorf("err = %v, want a refusal that names %q (none when empty)", err, c.want)
			}
		})
	}
}

// A relative link in a partly closed directory, closed itself and at its target: the start is not refused.
func TestBeckEscapeClosedRelativeLinkStarts(t *testing.T) {
	const profile = "Beck: on\nCode dirs: backend, *.go, tools\nOpen dirs: docs, .horde, .claude/sessions\n"
	for _, c := range []struct{ name, link, target, ship, hooks string }{
		{"Ship command", ".claude/scripts/s.sh", "../../tools/ship.sh", "Ship command: .claude/scripts/s.sh\n", ""},
		{"core.hooksPath", ".git/hooks", "../tools/hooks", "", ".git/hooks"},
	} {
		t.Run(c.name, func(t *testing.T) {
			newBeckFake(t)
			main := escapeRepo(t, profile+c.ship, "tools/ship.sh", "tools/hooks/pre-push", ".claude/scripts/x", ".claude/sessions/x")
			link := filepath.Join(main, c.link)
			if err := os.RemoveAll(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(c.target, link); err != nil {
				t.Fatal(err)
			}
			if c.hooks != "" {
				testkit.Git(t, main, "config", "core.hooksPath", c.hooks)
			}
			if _, err := beckPrepare(main, false, false); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestBeckEscapeImplicitAndWorktreeTokens(t *testing.T) {
	newBeckFake(t)
	// make reads the Makefile without naming it: an Open Makefile refuses
	main := escapeRepo(t, "Beck: on\nCode dirs: backend, *.go\nOpen dirs: docs, .horde, Makefile\nShip command (x): make -s ship\n", "Makefile")
	if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), "Makefile") {
		t.Fatalf("err = %v", err)
	}
	main = escapeRepo(t, "Beck: on\nCode dirs: backend, *.go, Makefile\nOpen dirs: docs, .horde\nShip command (x): make -s ship\n", "Makefile")
	if _, err := beckPrepare(main, false, false); err != nil { // a closed Makefile passes, also on a case-insensitive file system
		t.Fatal(err)
	}
	// a path in an executor's tree is closed by the .worktrees/* form of the same entry
	main = escapeRepo(t, beckOn+"Ship command (x): .worktrees/x/backend/s.sh {pr}\n", ".worktrees/x/backend/s.sh")
	if _, err := beckPrepare(main, false, false); err != nil {
		t.Fatal(err)
	}
	main = escapeRepo(t, beckOn+"Ship command (x): .worktrees/x/docs/s.sh {pr}\n", ".worktrees/x/docs/s.sh")
	if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), "docs/s.sh") {
		t.Fatalf("an open path in a worktree: err = %v", err)
	}
}

func TestBeckEscapeHooksPath(t *testing.T) {
	newBeckFake(t)
	main := escapeRepo(t, "Beck: on\nCode dirs: backend, *.go\nOpen dirs: docs, .horde, hooks\n", "hooks/pre-push")
	testkit.Git(t, main, "config", "core.hooksPath", "hooks")
	if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), "core.hooksPath") {
		t.Fatalf("err = %v", err)
	}
	// the default hooks dir, relative or absolute: beckGitDenies closes it, .git itself stays open
	for _, hooks := range []string{".git/hooks", filepath.Join(main, ".git", "hooks")} {
		testkit.Git(t, main, "config", "core.hooksPath", hooks)
		if _, err := beckPrepare(main, false, false); err != nil {
			t.Fatalf("core.hooksPath %s: %v", hooks, err)
		}
	}
	// absent at start: the beck could create it before git push runs it
	testkit.Git(t, main, "config", "core.hooksPath", ".githooks")
	if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), ".githooks") {
		t.Fatalf("an absent hooks dir: err = %v", err)
	}
	escapeShip := "Beck: on\nCode dirs: backend, *.go\nOpen dirs: docs, .horde, hooks\nShip command (x): docs/ship.sh {pr} https://example.org/x\n"
	testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), escapeShip)
	testkit.Git(t, main, "config", "--unset", "core.hooksPath")
	if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), "docs/ship.sh") {
		t.Fatalf("an absent Ship command file in an open dir: err = %v", err)
	}
	testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), "Beck: on\nCode dirs: backend, *.go, .githooks\nOpen dirs: docs, .horde, hooks\n")
	if _, err := beckPrepare(main, false, false); err != nil { // listed, absent: denied by name
		t.Fatal(err)
	}
	testkit.Git(t, main, "config", "core.hooksPath", ".githooks") // untracked, unlisted: closed by default
	if err := os.MkdirAll(filepath.Join(main, ".githooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, ".githooks", "pre-push"), "x\n")
	deny, edit := escapeDenies(t, main)
	wantDenied(t, deny, edit, main, ".githooks")
}

func TestBeckEscapeUntrackedUnlistedDenied(t *testing.T) {
	newBeckFake(t)
	main := escapeRepo(t, beckOn, "sp/x", "bin/tool")
	deny, edit := escapeDenies(t, main) // never a refusal: caches come and go
	wantDenied(t, deny, edit, main, "sp", "bin")
	wantOpen(t, deny, edit, main, ".horde", ".git", ".worktrees")
}

func TestBeckEscapeTrackedUnlistedRefuses(t *testing.T) {
	newBeckFake(t)
	main := escapeRepo(t, "Beck: on\nCode dirs: backend/app, *.go\nOpen dirs: docs, .horde\n")
	// a sub-path does not classify its tracked top-level entry
	if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), "backend") {
		t.Fatalf("err = %v", err)
	}
}

func TestBeckEscapeBadEntries(t *testing.T) {
	for _, e := range []string{"../x", "/abs", "a//b", "a/", ".claude/*", "a/../b", "."} {
		t.Run(e, func(t *testing.T) {
			newBeckFake(t)
			main := escapeRepo(t, "Beck: on\nCode dirs: backend, *.go\nOpen dirs: docs, .horde, "+e+"\n")
			if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), e) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	newBeckFake(t)
	main := escapeRepo(t, "Beck: on\nCode dirs: backend, *.go, .cl*\nOpen dirs: docs, .horde, .claude/sessions\n", ".claude/x")
	if _, err := beckPrepare(main, false, false); err == nil || !strings.Contains(err.Error(), ".cl*") {
		t.Fatalf("an Open sub-path under a Code glob: err = %v", err)
	}
}
