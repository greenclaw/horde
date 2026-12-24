package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBriefRuns(t *testing.T) {
	head := "# T\n\n## Done when\n"
	for brief, want := range map[string]bool{
		head + "- `go test ./...` passes\n":                                                                                 true,
		head + "- Tests: `go test ./...`\n":                                                                                 true,
		head + "- `go vet ./...` and `go test ./...`\n":                                                                     true,
		head + "- `go vet ./... && go test ./...`\n":                                                                        true,
		head + "- `go test ./internal/gate/` passes\n":                                                                      false,
		head + "- Behaviour: `go test ./...` runs\n":                                                                        false, // a label then prose: no leading span
		head + "- `go vet ./...` passes; `go test ./...` too\n":                                                             false, // not joined: prose after the spans
		head + "- `go test ./... | tee log`\n":                                                                              false, // a pipe: a behaviour check
		head + "- `go test ./...; true`\n":                                                                                  false,
		head + "- `go test ./...` exits 1\n":                                                                                false,
		head + "- `go test ./...` exits 1 (quotes `x`)\n":                                                                   false,
		head + "- `go test ./...` exits 0 (quotes `x`)\n":                                                                   true,
		head + "- `go test ./...` exits 0\n":                                                                                true,
		head + "- `cd sub && go test ./...`\n":                                                                              false,
		head + "- `go vet ./... && cd x && go test ./...`\n":                                                                false,
		head + "- Run it: `go test ./...`\n":                                                                                true,
		head + "- the tests: see `go test ./...`\n":                                                                         false, // prose, not a label
		head + "- `cd sub` && `go test ./...`\n":                                                                            false,
		head + "- `cd web && npm test` and `go test ./...` pass\n":                                                          true,
		head + "- `cd sub` then `go test ./...`\n":                                                                          false,
		"# T\n\n## Stage owners\nLive smoke: lead after integration\n\n## Done when\n- Smoke: `go test ./...`\n":            false,
		"# T\n\n## Stage owners\nLive smoke: executor\n\n## Done when\n- Smoke: `go test ./...`\n":                          true,
		head + "- `go test ./...` <!-- the full command --> exits 1\n":                                                      false,
		head + "- `go vet ./...` <!-- c --> and `go test ./...` pass\n":                                                     true,
		head + "- <!-- c --> `go test ./...` passes <!-- open\n":                                                            true,
		head + "- <!-- `go test ./...` -->\n":                                                                               false,
		"# T\n\n## Stage owners\nLive smoke: lead after integration\n\n## Done when\n- <!-- c --> Smoke: `go test ./...`\n": false,
		"# T\n\n## Context\n- `go test ./...`\n\n## Done when\n- none\n":                                                    false,
	} {
		if got := briefRuns([]byte(brief), "go test ./..."); got != want {
			t.Errorf("%q: %v, want %v", brief, got, want)
		}
	}
}

func TestBriefRunsQuotedPipe(t *testing.T) {
	cmd := "go test -run 'A|B' ./..."
	if !briefRuns([]byte("## Done when\n- `"+cmd+"` passes\n"), cmd) {
		t.Error("a quoted | is not a pipe")
	}
	for _, s := range []string{"a | b", "a; b", "a \"x\" | b", "a \\'|b"} {
		if !unquotedPipe(s) {
			t.Errorf("%q: no pipe found", s)
		}
	}
	for _, s := range []string{"a 'x|y'", "a \"x;y\"", "a \\|b"} {
		if unquotedPipe(s) {
			t.Errorf("%q: pipe found", s)
		}
	}
}

func TestCleanNotes(t *testing.T) {
	dir := t.TempDir()
	note := func(profile string) string {
		var out strings.Builder
		g := &gateRun{dir: dir, head: "0123456789abcdef", stdout: &out}
		g.cleanNotes([]byte(profile))
		return out.String()
	}
	// no brief: nothing for the Tests note; none and TODO: no note at all
	if got := note("Tests: go test ./...\nPost-accept paths: none\n"); got != "" {
		t.Fatalf("unreadable brief: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte("## Done when\n- `go test ./x`\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Tests: none\n", "Tests: TODO, e.g. uv run pytest <path> -q\n", "Tests:\n", ""} {
		if got := note(p); got != "" {
			t.Errorf("%q: %q", p, got)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte("## Done when\n- Tests: `go test ./...` passes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := note("Tests: go test ./...\n"); got != "" {
		t.Errorf("full Tests: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte("## Done when\n- `go test ./x`\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	(&gateRun{dir: link, stdout: &out}).cleanNotes([]byte("Post-accept paths: docs/**\n"))
	if real, _ := filepath.EvalSymlinks(dir); out.String() != "gate: note: docs edits after acceptance (docs/**) go in with horde commit "+real+" -m <message> --from <dir> (<dir>: the edited copies, laid out as the repository)\n" {
		t.Errorf("symlinked dir: %q", out.String())
	}
	out.Reset()
	t.Setenv("HORDE_BECK_REPO", "/x")
	(&gateRun{dir: link, stdout: &out}).cleanNotes([]byte("Post-accept paths: docs/**\n"))
	if out.String() != "gate: note: docs edits after acceptance (docs/**) go to the executor as a fix round with a - [docs] line (horde commit is refused in a dispatcher)\n" {
		t.Errorf("in a beck: %q", out.String())
	}
	t.Setenv("HORDE_BECK_REPO", "")
	out.Reset()
	(&gateRun{dir: link, stdout: &out}).cleanNotes([]byte("Ship command: merge\nPost-accept paths: docs/**\n"))
	if out.String() != "" {
		t.Errorf("Ship command merge: %q", out.String())
	}
	want := "gate: note: the brief narrows Tests; the profile's full command (go test ./...) did not run on 0123456\n"
	if got := note("Tests: go test ./... <!-- c -->\n"); got != want {
		t.Errorf("narrowed: %q", got)
	}
}
