package report

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestDocsCommandMatching(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	rule := func(docs string) docsRule {
		t.Helper()
		testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), "Post-accept paths: docs/**\nDocs: "+docs+"\n")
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
	mainDir, wt := testkit.Repo(t)
	os.Mkdir(filepath.Join(mainDir, ".horde"), 0o755)
	outside := filepath.Join(t.TempDir(), "o.txt")
	testkit.Write(t, outside, "o")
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
	testkit.Write(t, filepath.Join(wt, "docs", "x.md"), "x")
	link := filepath.Join(wt, "link.go")
	os.Symlink("docs/x.md", link)
	if _, name, _, err := newestOutside(wt, []string{link}, "", globs); err != nil || name == "" {
		t.Errorf("an absolute code symlink into docs must count: %q %v", name, err)
	}
	if _, name, _, err := newestOutside(wt, []string{filepath.Join(wt, "docs", "x.md")}, "", globs); err != nil || name != "" {
		t.Errorf("an absolute docs path is docs: %q %v", name, err)
	}
}

func TestDocsRuleWithoutMainCheckout(t *testing.T) {
	bare := t.TempDir()
	if _, err := readDocsRule(bare, bare); err == nil || err.Error() != "main checkout not found; checks cannot be dated against the profile" {
		t.Errorf("no main checkout: %v", err)
	}
	_, wt := testkit.Repo(t) // a checkout without .horde has no profile: silent
	if r, err := readDocsRule(bare, wt); err != nil || len(r.globs) != 0 {
		t.Errorf("no profile: %+v %v", r, err)
	}
}

// TestProfileLinesWithIndentOrListMarker: the ship command half is horde's TestShipCommandAtColumnZeroOnly.
func TestProfileLinesWithIndentOrListMarker(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	profile := filepath.Join(mainDir, ".horde", "profile.md")
	for _, prefix := range []string{"- ", "  ", "  * "} {
		testkit.Write(t, profile, prefix+"Post-accept paths: docs/**\n"+prefix+"Docs: make docs\n")
		r, err := readDocsRule(taskDir, mainDir)
		if err != nil || len(r.globs) != 1 || !r.readsDocs("make docs") {
			t.Errorf("%q: %+v %v", prefix, r, err)
		}
	}
}
