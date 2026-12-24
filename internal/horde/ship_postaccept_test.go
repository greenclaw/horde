package horde

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func commitFiles(t *testing.T, dir string, files map[string]string, msg string) string {
	t.Helper()
	args := []string{"add", "--"}
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, p, content)
		args = append(args, rel)
	}
	testkit.Git(t, dir, args...)
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", msg)
	return testkit.Git(t, dir, "rev-parse", "HEAD")
}

func TestShipPostAcceptDocsOnlyShipsAndRecords(t *testing.T) {
	mainDir, taskDir, head := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	commitFiles(t, mainDir, map[string]string{"docs/guide.md": "hi\n"}, "docs 1")
	prH := commitFiles(t, mainDir, map[string]string{"docs/sub/api.md": "api\n"}, "docs 2")
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 0 {
		t.Fatalf("expected 0, got %d: %s", code, out)
	}
	m := readShip(t, filepath.Join(taskDir, "ship.json"))
	pa, ok := m["post_accept"].(map[string]any)
	if !ok {
		t.Fatalf("missing post_accept in ship.json: %v", m)
	}
	if pa["from"] != head || pa["to"] != prH {
		t.Errorf("post_accept from/to = %v/%v, want %s/%s", pa["from"], pa["to"], head, prH)
	}
	rawFiles, _ := pa["files"].([]any)
	var gotFiles []string
	for _, f := range rawFiles {
		gotFiles = append(gotFiles, f.(string))
	}
	wantFiles := []string{"docs/guide.md", "docs/sub/api.md"}
	if !slices.Equal(gotFiles, wantFiles) {
		t.Errorf("post_accept files = %v, want %v", gotFiles, wantFiles)
	}

	// When PR head == accepted head, post_accept is absent.
	_, taskDir2, _ := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	if code, out := horde(t, "ship", taskDir2, "8"); code != 0 {
		t.Fatalf("expected 0, got %d: %s", code, out)
	}
	m2 := readShip(t, filepath.Join(taskDir2, "ship.json"))
	if _, exists := m2["post_accept"]; exists {
		t.Errorf("expected post_accept to be absent when head unchanged, got %v", m2["post_accept"])
	}
}

func TestShipPostAcceptRefusesCodeFile(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	prH := commitFiles(t, mainDir, map[string]string{
		"docs/a.md":   "ok\n",
		"pkg/code.go": "package pkg\n",
	}, "docs and code")
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "pkg/code.go is outside Post-accept paths") {
		t.Errorf("got %d: %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err == nil {
		t.Error("ship.json written on refusal")
	}
}

func TestShipPostAcceptRefusesRebasedBranch(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	origBranch := testkit.Git(t, mainDir, "rev-parse", "--abbrev-ref", "HEAD")
	testkit.Git(t, mainDir, "checkout", "-b", "rebased")
	testkit.Git(t, mainDir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "--amend", "--allow-empty", "-qm", "rebased")
	prH := commitFiles(t, mainDir, map[string]string{"docs/a.md": "rebased\n"}, "rebased docs")
	testkit.Git(t, mainDir, "checkout", origBranch)
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "not a descendant") {
		t.Errorf("got %d: %s", code, out)
	}
}

func TestShipPostAcceptRefusesMergeCommit(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	testkit.Git(t, mainDir, "checkout", "-b", "side")
	commitFiles(t, mainDir, map[string]string{"docs/side.md": "side\n"}, "side docs")
	testkit.Git(t, mainDir, "checkout", "-")
	commitFiles(t, mainDir, map[string]string{"docs/main.md": "main\n"}, "main docs")
	testkit.Git(t, mainDir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "merge", "--no-ff", "side", "-m", "merge side")
	mergeSHA := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	setPRHead(t, mergeSHA, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "merge commit "+mergeSHA) {
		t.Errorf("got %d: %s", code, out)
	}
}

func TestShipPostAcceptNoneKeepsTodayMessageByteForByte(t *testing.T) {
	mainDir, taskDir, head := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: none")
	prH := commitFiles(t, mainDir, map[string]string{"docs/a.md": "hi\n"}, "docs")
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	want := "not accepted, nothing was run: the pull request head is " + prH + " but the accepted work is at " + head + "; the executor must claim completion again on the new head\n"
	if code != 1 || out != want {
		t.Errorf("got (%d, %q), want (1, %q)", code, out, want)
	}
}

func TestShipPostAcceptRootGlobDoesNotMatchSubdir(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: *.md")
	prH := commitFiles(t, mainDir, map[string]string{"docs/a.md": "nested\n"}, "nested md")
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "docs/a.md is outside Post-accept paths") {
		t.Errorf("got %d: %s", code, out)
	}

	// Root *.md file does match.
	mainDir2, taskDir2, _ := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: *.md")
	prH2 := commitFiles(t, mainDir2, map[string]string{"README.md": "root\n"}, "root md")
	setPRHead(t, prH2, nil)
	if code, out := horde(t, "ship", taskDir2, "8"); code != 0 {
		t.Errorf("root *.md should ship, got %d: %s", code, out)
	}
}

func TestShipPostAcceptRefusesMissingLocalPRHead(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	missing := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	setPRHead(t, missing, nil)

	code, out := horde(t, "ship", taskDir, "7")
	wantSub := "PR head " + missing + " not found locally; git fetch first"
	if code != 1 || !strings.Contains(out, wantSub) {
		t.Errorf("got %d: %s, want %q", code, out, wantSub)
	}
}

func TestShipPostAcceptRefusesRenameFromCodeIntoDocs(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	head := commitFiles(t, mainDir, map[string]string{"pkg/x.go": "package pkg\n"}, "add code")
	stopCheckWith(t, taskDir, `"head": "`+head+`", "dirty": false`)

	if err := os.MkdirAll(filepath.Join(mainDir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, mainDir, "mv", "pkg/x.go", "docs/x.md")
	testkit.Git(t, mainDir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "move to docs")
	prH := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "pkg/x.go is outside Post-accept paths") {
		t.Errorf("got %d: %s", code, out)
	}
}

func TestShipPostAcceptNonASCIIPathShips(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	testkit.Git(t, mainDir, "config", "core.quotePath", "true")
	prH := commitFiles(t, mainDir, map[string]string{"docs/é.md": "café\n"}, "non-ascii docs")
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 0 {
		t.Fatalf("expected 0, got %d: %s", code, out)
	}
	m := readShip(t, filepath.Join(taskDir, "ship.json"))
	pa, ok := m["post_accept"].(map[string]any)
	if !ok {
		t.Fatalf("missing post_accept: %v", m)
	}
	rawFiles, _ := pa["files"].([]any)
	if len(rawFiles) != 1 || rawFiles[0] != "docs/é.md" {
		t.Errorf("post_accept files = %v, want [docs/é.md]", rawFiles)
	}
}

func TestShipPostAcceptRefusesMissingAcceptedHeadWithGitFailed(t *testing.T) {
	_, taskDir, head := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	stopCheckWith(t, taskDir, `"head": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "dirty": false`)
	setPRHead(t, head, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "git failed:") {
		t.Errorf("got %d: %s", code, out)
	}
}

func TestShipPostAcceptRefusesLeadingSpaceFilename(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	prH := commitFiles(t, mainDir, map[string]string{" docs/x": "tricky\n"}, "leading space")
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, " docs/x is outside Post-accept paths") {
		t.Errorf("got %d: %s", code, out)
	}
}

func TestShipPostAcceptRefusesSubmoduleBumpWithIgnoreSubmodulesAll(t *testing.T) {
	mainDir, taskDir, head := shipFixture(t, shipLabel+"echo DONE\nPost-accept paths: docs/**")
	testkit.Git(t, mainDir, "config", "diff.ignoreSubmodules", "all")
	testkit.Git(t, mainDir, "update-index", "--add", "--cacheinfo", "160000,"+head+",sub")
	testkit.Git(t, mainDir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "add submodule")
	accepted := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	stopCheckWith(t, taskDir, `"head": "`+accepted+`", "dirty": false`)

	testkit.Git(t, mainDir, "update-index", "--cacheinfo", "160000,"+accepted+",sub")
	testkit.Git(t, mainDir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "bump submodule")
	prH := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	setPRHead(t, prH, nil)

	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "sub is outside Post-accept paths") {
		t.Errorf("got %d: %s", code, out)
	}
}

// A stop-check head is executor-written text: only a commit id may reach git.
func TestStopCheckHeadThatIsNotACommitIDIsRefused(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), shipLabel+"echo DONE\nPost-accept paths: docs/**\n")
	log := filepath.Join(t.TempDir(), "git.log")
	bin := t.TempDir()
	testkit.Write(t, filepath.Join(bin, "git"), "#!/bin/sh\necho \"$*\" >> '"+log+"'\nexec '"+testkit.RealGit+"' \"$@\"\n")
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	evil := filepath.Join(t.TempDir(), "x")
	stopCheckWith(t, taskDir, `"head": "--output=`+evil+`", "dirty": false`)
	for _, args := range [][]string{{"report", "check", "--accept", "--no-ledger", taskDir}, {"ship", taskDir, "7"}} {
		code, out := horde(t, args...)
		if code != 1 || !strings.Contains(out, "stop-check.json head is not a commit id") {
			t.Errorf("%v: %d %s", args, code, out)
		}
	}
	if data, _ := os.ReadFile(log); strings.Contains(string(data), "--output") {
		t.Errorf("git received the head:\n%s", data)
	}
}

func TestStopCheckHeadAcceptsOnlyFullObjectIDs(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	for head, ok := range map[string]bool{
		strings.Repeat("a", 40): true, strings.Repeat("a", 64): true, // SHA-1 and SHA-256 repositories
		strings.Repeat("a", 39): false, strings.Repeat("a", 41): false, strings.Repeat("a", 63): false,
		strings.Repeat("a", 65): false, strings.Repeat("A", 40): false,
	} {
		stopCheckWith(t, taskDir, `"checked_at": "2020-01-01T00:00:00Z", "head": "`+head+`"`)
		code, out := horde(t, "report", "check", "--accept", "--no-ledger", taskDir)
		if refused := strings.Contains(out, "head is not a commit id"); refused == ok || ok && code != 0 {
			t.Errorf("head of %d x %q: %d %s", len(head), head[:1], code, out)
		}
	}
}

func TestShipRecordIsOwnerOnly(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	for _, args := range [][]string{{"ship", taskDir, "7"}, {"ship", "--no-task", "8"}} {
		t.Chdir(mainDir)
		if code, out := horde(t, args...); code != 0 {
			t.Fatalf("%v: %d %s", args, code, out)
		}
	}
	wantMode(t, filepath.Join(taskDir, "ship.json"), 0o600)
	wantMode(t, filepath.Join(mainDir, ".horde", "ships"), 0o700)
	wantMode(t, filepath.Join(mainDir, ".horde", "ships", "8.json"), 0o600)
}
