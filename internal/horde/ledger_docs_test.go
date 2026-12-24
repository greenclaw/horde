package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
	"github.com/greenclaw/horde/internal/testkit"
)

func TestFreshnessIgnoresPostAcceptDocs(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	writeReport(t, taskDir, goodReport())
	start := time.Now().Add(-time.Hour)
	passed := start.Add(10 * time.Minute)
	later := start.Add(20 * time.Minute)
	put := func(rel, content string, at time.Time) {
		t.Helper()
		p := filepath.Join(mainDir, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		testkit.Write(t, p, content)
		os.Chtimes(p, at, at)
	}
	profile := filepath.Join(mainDir, ".horde", "profile.md")
	setProfile := func(globs, docs string) {
		t.Helper()
		testkit.Write(t, profile, "Post-accept paths: "+globs+" <!-- c -->\nDocs: "+docs+"\n")
	}
	put("main.go", "package main\n", start)
	put("docs/x.md", "x\n", start)
	testkit.Git(t, mainDir, "add", "-A")
	testkit.Git(t, mainDir, "commit", "-q", "-m", "files")
	run := func() (int, string) {
		l := ledgerFile(t, ledgerLine(t, passed, true, "go test ./..."))
		return horde(t, "report", "check", taskDir, "--ledger", l, "--fresh", mainDir)
	}
	voided := func(label, name string) {
		t.Helper()
		if code, out := run(); code != 1 || !strings.Contains(out, name+" changed at") {
			t.Errorf("%s: want a refusal naming %s: %d %s", label, name, code, out)
		}
	}
	fresh := func(label string) {
		t.Helper()
		if code, out := run(); code != 0 {
			t.Errorf("%s: want fresh: %d %s", label, code, out)
		}
	}
	put("docs/x.md", "changed\n", later)
	voided("no profile", "docs/x.md")
	setProfile("none", "none")
	voided("globs none", "docs/x.md")
	setProfile("docs/**", "none")
	fresh("docs change")
	setProfile("docs/**", "`go test ./...`")
	voided("the check is the Docs command", "docs/x.md")
	setProfile("docs/**", "make html && go test ./...")
	voided("the check is part of a chained Docs command", "docs/x.md")
	setProfile("docs/**", "make docs")
	fresh("another Docs command")

	// A symlink outside the globs is not docs because it points there.
	os.Symlink("docs/x.md", filepath.Join(mainDir, "link.go"))
	testkit.Git(t, mainDir, "add", "link.go")
	voided("code symlink into docs", "docs/x.md")
	testkit.Git(t, mainDir, "rm", "-q", "-f", "link.go")

	put("main.go", "package main // 2\n", later.Add(time.Minute))
	voided("code change", "main.go")
	testkit.Git(t, mainDir, "checkout", "-q", "main.go")
	os.Chtimes(filepath.Join(mainDir, "main.go"), start, start)

	// A code file that is gone switches the exemption off.
	testkit.Git(t, mainDir, "mv", "main.go", "docs/main.md")
	voided("a docs change next to a moved code file", "docs/x.md")
	if _, out := run(); !strings.Contains(out, "(docs exemption off: main.go is gone)") {
		t.Errorf("the refusal must say why a docs file counts: %s", out)
	}
	testkit.Git(t, mainDir, "checkout", "-q", "HEAD", "--", "docs/x.md")
	os.Chtimes(filepath.Join(mainDir, "docs/x.md"), start, start)
	// Known limitation, as before this rule: git mv keeps the modification time and a deleted path has none,
	// so a pure rename after the check is not noticed.
	fresh("pure rename")
	put("docs/main.md", "package main // edited\n", later)
	voided("moved code file edited", "docs/main.md")
	testkit.Git(t, mainDir, "mv", "-f", "docs/main.md", "main.go")
	put("docs/x.md", "changed\n", later)

	os.Remove(profile)
	os.Mkdir(profile, 0o755)
	if code, out := run(); code != 1 || !strings.Contains(out, "profile.md") || !strings.Contains(out, "docs/x.md changed at") {
		t.Errorf("unreadable profile: %d %s", code, out)
	}
}

// TestShipCommandAtColumnZeroOnly is the ship half of report's TestProfileLinesWithIndentOrListMarker.
func TestShipCommandAtColumnZeroOnly(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	profile := filepath.Join(mainDir, ".horde", "profile.md")
	// What ship runs through sh -c is read at column 0 only.
	testkit.Write(t, profile, "  Ship command: echo x\n- Ship command: echo y\nShip command: make ship\n")
	if got := ship.ShipCommand(profile); got != "make ship" {
		t.Errorf("ship command %q", got)
	}
}

func TestAcceptRefusesWhenChangedFilesCannotBeDated(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	writeReport(t, taskDir, goodReport())
	sc := report.StopCheck{OK: true, CheckedAt: time.Now().Format(time.RFC3339Nano), ReportSHA256: report.FileSum(filepath.Join(taskDir, "report.json")), Tree: t.TempDir()}
	if err := repo.WriteJSON(filepath.Join(taskDir, "stop-check.json"), sc); err != nil {
		t.Fatal(err)
	}
	if code, out := horde(t, "report", "check", "--accept", taskDir); code != 1 || !strings.Contains(out, "stop-check.json: cannot date the changed files: ") || !strings.Contains(out, "; claim completion again from the task's tree") {
		t.Errorf("%d %s", code, out)
	}
}

// horde ship runs what stands after the key: no cut at a parenthesis, no lost quotes; a trailing comment and
// one pair of quotes around the whole value go.
func TestShipCommandIsTheWholeValue(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile.md")
	for line, want := range map[string]string{
		"Ship command: (cd x && make ship); echo DONE":                    "(cd x && make ship); echo DONE",
		"Ship command: make (x): sh docs/y":                               "make (x): sh docs/y",
		"Ship command: \"echo\" a && echo \"b\" <!-- c -->":               "\"echo\" a && echo \"b\"",
		"Ship command: \"a b/ship\"":                                      "a b/ship",
		"Ship command: 'make ship {pr}'":                                  "make ship {pr}",
		"Ship command (the lead (x: y); `{pr}`): sh s.sh $(x): 'z'":       "sh s.sh $(x): 'z'",
		"Ship command (label): none":                                      "",
		"Ship command: \"none\"":                                          "",
		"Ship command: `merge`":                                           "merge",
		"Ship command: `make ship {pr}` <!-- c -->":                       "make ship {pr}",
		"Ship command: `a` && `b`":                                        "`a` && `b`",
		"Ship command (x (y)): TODO, or none":                             "",
		"Ship command: ":                                                  "",
		"Ship command (the lead): make ship <!-- the (old) one: none -->": "make ship",
	} {
		testkit.Write(t, profile, line+"\n")
		if got := ship.ShipCommand(profile); got != want {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
}
