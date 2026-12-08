package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFreshnessIgnoresPostAcceptDocs(t *testing.T) {
	mainDir, taskDir := taskFixture(t)
	writeReport(t, taskDir, goodReport())
	start := time.Now().Add(-time.Hour)
	passed := start.Add(10 * time.Minute)
	later := start.Add(20 * time.Minute)
	put := func(rel, content string, at time.Time) {
		t.Helper()
		p := filepath.Join(mainDir, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		write(t, p, content)
		os.Chtimes(p, at, at)
	}
	profile := filepath.Join(mainDir, ".horde", "profile.md")
	setProfile := func(globs, docs string) {
		t.Helper()
		write(t, profile, "Post-accept paths: "+globs+" <!-- c -->\nDocs: "+docs+"\n")
	}
	put("main.go", "package main\n", start)
	put("docs/x.md", "x\n", start)
	git(t, mainDir, "add", "-A")
	git(t, mainDir, "commit", "-q", "-m", "files")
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
	git(t, mainDir, "add", "link.go")
	voided("code symlink into docs", "docs/x.md")
	git(t, mainDir, "rm", "-q", "-f", "link.go")

	put("main.go", "package main // 2\n", later.Add(time.Minute))
	voided("code change", "main.go")
	git(t, mainDir, "checkout", "-q", "main.go")
	os.Chtimes(filepath.Join(mainDir, "main.go"), start, start)

	// A code file that is gone switches the exemption off.
	git(t, mainDir, "mv", "main.go", "docs/main.md")
	voided("a docs change next to a moved code file", "docs/x.md")
	if _, out := run(); !strings.Contains(out, "(docs exemption off: main.go is gone)") {
		t.Errorf("the refusal must say why a docs file counts: %s", out)
	}
	git(t, mainDir, "checkout", "-q", "HEAD", "--", "docs/x.md")
	os.Chtimes(filepath.Join(mainDir, "docs/x.md"), start, start)
	// Known limitation, as before this rule: git mv keeps the modification time and a deleted path has none,
	// so a pure rename after the check is not noticed.
	fresh("pure rename")
	put("docs/main.md", "package main // edited\n", later)
	voided("moved code file edited", "docs/main.md")
	git(t, mainDir, "mv", "-f", "docs/main.md", "main.go")
	put("docs/x.md", "changed\n", later)

	os.Remove(profile)
	os.Mkdir(profile, 0o755)
	if code, out := run(); code != 1 || !strings.Contains(out, "profile.md") || !strings.Contains(out, "docs/x.md changed at") {
		t.Errorf("unreadable profile: %d %s", code, out)
	}
}

func TestDocsCommandMatching(t *testing.T) {
	mainDir, taskDir := taskFixture(t)
	rule := func(docs string) docsRule {
		t.Helper()
		write(t, filepath.Join(mainDir, ".horde", "profile.md"), "Post-accept paths: docs/**\nDocs: "+docs+"\n")
		r, err := readDocsRule(taskDir, mainDir)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, c := range []struct {
		docs, check string
		want        bool
	}{
		{"make docs", "make docs > out", true},
		{"make docs", "make docs 2>&1", true},
		{"make docs", "make docs | tee log", true},
		{"make docs > out", "make docs", true},
		{"make docs", "make test", false},
		{"cd docs && make html", "make html", true},
		{"cd docs && make html", "cd docs", false},
		{"cd docs && make html", "cd docs && go test ./...", false},
	} {
		if got := rule(c.docs).readsDocs(c.check); got != c.want {
			t.Errorf("Docs %q, check %q: readsDocs = %v", c.docs, c.check, got)
		}
	}
}

func TestDocsExemptionWithAbsoluteAndHordePaths(t *testing.T) {
	mainDir, wt := repo(t)
	os.Mkdir(filepath.Join(mainDir, ".horde"), 0o755)
	outside := filepath.Join(t.TempDir(), "o.txt")
	write(t, outside, "o")
	globs := []string{"docs/**"}
	for _, c := range []struct {
		changed string
		want    bool
	}{
		{outside, false},
		{outside + " (note)", false},
		{filepath.Join(wt, "a.txt"), false},
		{".horde/tasks/T1/gone", false},
		{filepath.Join(mainDir, ".horde", "tasks", "T1", "gone"), false},
		{filepath.Join(wt, ".horde", "gone"), false},
		{filepath.Join(wt, "docs", "gone.md"), false},
		{filepath.Join(wt, "gone.go"), true},
		{"gone.go (removed)", true},
	} {
		if got := codeGone(wt, nil, []string{c.changed}, globs) != ""; got != c.want {
			t.Errorf("%q: codeGone = %v", c.changed, got)
		}
	}

	os.Mkdir(filepath.Join(wt, "docs"), 0o755)
	write(t, filepath.Join(wt, "docs", "x.md"), "x")
	link := filepath.Join(wt, "link.go")
	os.Symlink("docs/x.md", link)
	if _, name, _, err := newestOutside(wt, []string{link}, "", globs); err != nil || name == "" {
		t.Errorf("an absolute code symlink into docs must count: %q %v", name, err)
	}
	if _, name, _, err := newestOutside(wt, []string{filepath.Join(wt, "docs", "x.md")}, "", globs); err != nil || name != "" {
		t.Errorf("an absolute docs path is docs: %q %v", name, err)
	}
}

func TestProfileLinesWithIndentOrListMarker(t *testing.T) {
	mainDir, taskDir := taskFixture(t)
	profile := filepath.Join(mainDir, ".horde", "profile.md")
	for _, prefix := range []string{"- ", "  ", "  * "} {
		write(t, profile, prefix+"Post-accept paths: docs/**\n"+prefix+"Docs: make docs\n")
		r, err := readDocsRule(taskDir, mainDir)
		if err != nil || len(r.globs) != 1 || !r.readsDocs("make docs") {
			t.Errorf("%q: %+v %v", prefix, r, err)
		}
	}
	// What ship runs through sh -c is read at column 0 only.
	write(t, profile, "  Ship command: echo x\n- Ship command: echo y\nShip command: make ship\n")
	if got := shipCommand(profile); got != "make ship" {
		t.Errorf("ship command %q", got)
	}
}

func TestDocsRuleWithoutMainCheckout(t *testing.T) {
	bare := t.TempDir()
	if _, err := readDocsRule(bare, bare); err == nil || err.Error() != "main checkout not found; checks cannot be dated against the profile" {
		t.Errorf("no main checkout: %v", err)
	}
	_, wt := repo(t) // a checkout without .horde has no profile: silent
	if r, err := readDocsRule(bare, wt); err != nil || len(r.globs) != 0 {
		t.Errorf("no profile: %+v %v", r, err)
	}
}

func TestAcceptRefusesWhenChangedFilesCannotBeDated(t *testing.T) {
	_, taskDir := taskFixture(t)
	writeReport(t, taskDir, goodReport())
	sc := stopCheck{OK: true, CheckedAt: time.Now().Format(time.RFC3339Nano), ReportSHA256: fileSum(filepath.Join(taskDir, "report.json")), Tree: t.TempDir()}
	if err := writeJSON(filepath.Join(taskDir, "stop-check.json"), sc); err != nil {
		t.Fatal(err)
	}
	if code, out := horde(t, "report", "check", "--accept", taskDir); code != 1 || !strings.Contains(out, "stop-check.json: cannot date the changed files: ") || !strings.Contains(out, "; claim completion again from the task's tree") {
		t.Errorf("%d %s", code, out)
	}
}
