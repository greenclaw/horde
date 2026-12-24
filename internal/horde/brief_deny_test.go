package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

const denyLine = ": warning: Write paths a project deny rule closes: docs/d.md (Edit(/docs/**) in .claude/settings.json)\n"

// denySettings commits .claude/settings.json with the deny rules and returns the new short HEAD.
func denySettings(t *testing.T, main, rules string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(main, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, ".claude", "settings.json"), `{"permissions":{"deny":[`+rules+`]}}`)
	testkit.Git(t, main, "add", "-f", ".claude/settings.json")
	testkit.Git(t, main, "commit", "-q", "-m", "settings")
	return testkit.Git(t, main, "rev-parse", "--short", "HEAD")
}

func TestLaunchNamesClosedWritePaths(t *testing.T) {
	f, main, task := launchRepo(t)
	old := testkit.Git(t, main, "rev-parse", "--short", "HEAD~1")
	base := denySettings(t, main, `"Edit(/docs/**)"`)
	brief := strings.Replace(testkit.Read(t, filepath.Join(task, "brief.md")), old, base, 1)
	testkit.Write(t, filepath.Join(task, "brief.md"), brief+scopeOf("docs/d.md, new/x.go"))
	r := run2(t, "", "launch", task, "--harness", "claude")
	if r.code != 0 || len(f.changes()) != 1 {
		t.Fatalf("exit %d, calls %q: %s%s", r.code, f.changes(), r.out, r.errOut)
	}
	if strings.Count(r.errOut, "launch"+denyLine) != 1 {
		t.Errorf("stderr %q, want the line %q", r.errOut, "launch"+denyLine)
	}
}

func TestAdoptNamesClosedWritePaths(t *testing.T) {
	r := newAdoptRig(t)
	main := filepath.Dir(filepath.Dir(filepath.Dir(r.task)))
	base := denySettings(t, main, `"Edit(/docs/**)"`)
	testkit.Write(t, filepath.Join(r.task, "brief.md"), "# Task T1: x\nBase: main @ "+base+"\n"+strings.TrimPrefix(adoptBrief, "# Task T1: x\n")+scopeOf("docs/d.md, new/x.go"))
	testkit.Git(t, main, "worktree", "add", "-q", "--detach", r.targetPath)
	code, out := horde(t, "adopt", r.task, "worker")
	if code != 0 || lastOf(out) != "adopt: ok" || strings.Count(out, "adopt"+denyLine) != 1 {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestDenyRuleCovers(t *testing.T) {
	for _, c := range []struct {
		rule, write string
		want        bool
	}{
		{"Edit(/docs/**)", "docs/d.md", true},
		{"Edit(docs/**)", "docs/a/b.md", true},
		{"Edit(./docs/**)", "docs/", true},
		{"Edit(/docs/*)", "docs/a/b.md", true},
		{"Edit(/docs/**/*)", "docs/d.md", true},
		{"Edit(/docs/)", "docs/d.md", true},
		{"Edit(/docs)", "docs/d.md", true},
		{"Read(/docs/**)", "docs/d.md", true},
		{"Edit(/docs/*.md)", "docs/*.md", true},
		{"Edit(/docs/**)", "docs/{a,b}.md", true},
		{"Edit(/docs/*.md)", "docs/d.md", true},
		{"Edit(/docs/*/**)", "docs/a/b.md", true},
		{"Edit(/docs/*/**)", "docs/a/", true},
		{"Edit(**)", "docs/d.md", true},
		{"Edit(//abs/x/**)", "/abs/x/y", true},
		{"Edit(~/x/**)", "~/x/y", true},
		{"Edit(~/x/**)", "/home/x/y", true},
		{"Edit(//tree/docs/**)", "docs/d.md", true},

		{"Edit(/docs/d.md)", "docs/", false}, // a part of the Write path
		{"Edit(/docs/*.md)", "docs/", false},
		{"Edit(/docs/d.md)", "docs/*.md", false},
		{"Edit(/docs/a?.md)", "docs/a*.md", false},
		{"Edit(/docs/*/x.md)", "docs/**/x.md", false},
		{"Edit(/docs/*/**)", "docs/d.md", false},
		{"Edit(/cmd/tool/**)", "cmd/tool/", true},
		{"Edit(/cmd/tool/**)", "cmd/tool", false}, // a file as far as the path says
		{"Edit(/docs/*/*)", "docs/d.md", false},
		{"Edit(/docs/**)", "docs-2/d.md", false},
		{"Edit(/docs/**)", "internal/docs/d.md", false}, // anchored: not a deeper directory of the same name
		{"Edit(/docs/**)", "/main/docs/d.md", false},    // another tree
		{"Edit(//docs/**)", "docs/d.md", false},
		{"Edit(/docs/*/)", "docs/d.md", false}, // the forms not known
		{"Edit(/docs/**/)", "docs/d.md", false},
		{"Edit(**/docs/**)", "docs/d.md", false},
		{"Edit(!docs/**)", "docs/d.md", false},
		{"Edit(../docs/**)", "docs/d.md", false},
		{"Edit(/)", "docs/d.md", false},
		{"Edit()", "docs/d.md", false},
		{"Edit(/docs/**", "docs/d.md", false},
		{"Edit(/docs/[)", "docs/[", true}, // a broken pattern still equals itself
		{"Edit(/docs/[)", "docs/d.md", false},
		{"Edit(/docs/[!a]*)", "docs/abc.md", false}, // ! negates in gitignore, not in path.Match
		{"Edit(/docs/[^a]*)", "docs/abc.md", false},
		{"Edit(/docs/[^a]*)", "docs/d.md", true},
		{"Edit", "docs/d.md", false},
		{"Write(/docs/**)", "docs/d.md", false},
		{"Bash(rm docs/**)", "docs/d.md", false},
	} {
		r, ok := parseDenyRule(c.rule, "/tree", "/home")
		abs := filepath.Join("/tree", c.write)
		if rel, home := strings.CutPrefix(c.write, "~/"); home {
			abs = filepath.Join("/home", rel)
		} else if filepath.IsAbs(c.write) {
			abs = c.write
		}
		if got := ok && r.covers(abs, strings.HasSuffix(c.write, "/")); got != c.want {
			t.Errorf("%s covers %s = %v, want %v", c.rule, c.write, got, c.want)
		}
	}
}

func TestReportDeniedReadsBothFiles(t *testing.T) {
	const notRead = "launch: warning: Write paths not compared with the deny rules of "
	for _, c := range []struct{ name, shared, local, write, want string }{
		{"no files", "", "", "docs/d.md", ""},
		{"no Write path", "{", "{", "none", ""},
		{"no deny rules", "{}", `{"permissions":{"allow":["Edit(/docs/**)"]}}`, "docs/d.md", ""},
		{"both, one line, a path once", `{"permissions":{"deny":["Edit(/docs/**)","Read(docs/**)"]}}`, `{"permissions":{"deny":["Edit(/docs/**)","Read(/lab/**)"]}}`, "docs/d.md, lab/x, main.go, docs/d.md",
			"launch: warning: Write paths a project deny rule closes: docs/d.md (Edit(/docs/**) in .claude/settings.json), lab/x (Read(/lab/**) in .claude/settings.local.json)\n"},
		{"a later ! rule may reopen a relative one", `{"permissions":{"deny":["Edit(docs/*)","Edit(/lab/*)","Edit(!docs/d.md)"]}}`, "", "docs/d.md, lab/x",
			"launch: warning: Write paths a project deny rule closes: lab/x (Edit(/lab/*) in .claude/settings.json)\n"},
		{"an entry that is no string", `{"permissions":{"deny":[7,"Edit(/docs/**)",{"a":1}]}}`, "", "docs/d.md",
			"launch: warning: Write paths a project deny rule closes: docs/d.md (Edit(/docs/**) in .claude/settings.json)\n"},
		{"a directory written without a slash, a file and an absent path", `{"permissions":{"deny":["Edit(/x/dir/**)","Edit(/x/file/**)","Edit(/x/new/**)"]}}`, "", "x/dir, x/file, x/new",
			"launch: warning: Write paths a project deny rule closes: x/dir (Edit(/x/dir/**) in .claude/settings.json)\n"},
		{"broken shared, local still read", "{", `{"permissions":{"deny":["Edit(/docs/**)"]}}`, "docs/d.md",
			notRead + ".claude/settings.json: unexpected end of JSON input\nlaunch: warning: Write paths a project deny rule closes: docs/d.md (Edit(/docs/**) in .claude/settings.local.json)\n"},
		{"empty local", "", " ", "docs/d.md", notRead + ".claude/settings.local.json: unexpected end of JSON input\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			main, _ := testkit.Repo(t)
			if err := os.MkdirAll(filepath.Join(main, ".claude"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(main, "x", "dir"), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(main, "x", "file"), "x")
			if c.shared != "" {
				testkit.Write(t, filepath.Join(main, ".claude", "settings.json"), c.shared)
				testkit.Git(t, main, "add", "-f", ".claude/settings.json")
				testkit.Git(t, main, "commit", "-q", "-m", "settings")
				testkit.Write(t, filepath.Join(main, ".claude", "settings.json"), "not the copy at Base")
			}
			if c.local != "" {
				testkit.Write(t, filepath.Join(main, ".claude", "settings.local.json"), c.local)
			}
			var out bytes.Buffer
			reportDenied("launch", main, filepath.Join(main, ".worktrees", "t"), testkit.Git(t, main, "rev-parse", "HEAD"), []byte(scopeOf(c.write)), &out)
			if out.String() != c.want {
				t.Errorf("got %q, want %q", out.String(), c.want)
			}
		})
	}
}

func TestReportDeniedWithoutABase(t *testing.T) {
	main, _ := testkit.Repo(t)
	for base, want := range map[string]string{"": "brief has no Base commit", "deadbeef": "fatal: "} {
		var out bytes.Buffer
		reportDenied("adopt", main, main, base, []byte(scopeOf("docs/d.md")), &out)
		if s := out.String(); strings.Count(s, "\n") != 1 || !strings.HasPrefix(s, "adopt: warning: Write paths not compared with the deny rules of .claude/settings.json: ") || !strings.Contains(s, want) {
			t.Errorf("Base %q: got %q", base, s)
		}
	}
}

// agy does not read Claude Code's settings.
func TestLaunchOfAgyNamesNoDenyRule(t *testing.T) {
	_, main, task, _ := agyRepo(t, "")
	if err := os.MkdirAll(filepath.Join(main, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, ".claude", "settings.local.json"), `{"permissions":{"deny":["Edit(/docs/**)"]}}`)
	testkit.Write(t, filepath.Join(task, "brief.md"), testkit.Read(t, filepath.Join(task, "brief.md"))+scopeOf("docs/d.md"))
	_, out := horde(t, "launch", task, "--harness", "agy")
	if strings.Contains(out, "deny rule") || !strings.Contains(out, "launch: ok (agy") {
		t.Errorf("out:\n%s", out)
	}
}

// A session outside this repository does not run under its rules, and where its relative paths land is not known.
func TestAdoptOfASessionElsewhereNamesNoDenyRule(t *testing.T) {
	other, otherTree := testkit.Repo(t)
	for name, dir := range map[string]string{"no path": "", "another repository": other, "its worktree": otherTree, "no repository": t.TempDir()} {
		t.Run(name, func(t *testing.T) {
			r := newAdoptRig(t)
			main := filepath.Dir(filepath.Dir(filepath.Dir(r.task)))
			base := denySettings(t, main, `"Edit(/docs/**)"`)
			testkit.Write(t, filepath.Join(r.task, "brief.md"), "# Task T1: x\nBase: main @ "+base+"\n"+strings.TrimPrefix(adoptBrief, "# Task T1: x\n")+scopeOf("docs/d.md"))
			r.targetPath = dir
			r.session("ad-1", "claude", "default")
			if code, out := horde(t, "adopt", r.task, "worker"); code != 0 || strings.Contains(out, "deny rule") {
				t.Errorf("exit %d:\n%s", code, out)
			}
		})
	}
}
