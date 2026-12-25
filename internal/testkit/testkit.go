// Package testkit holds the test helpers that tests of several packages share. Only _test.go files import it.
package testkit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// TestRoot holds what Setup and the helpers build once per process.
var TestRoot string

// exeDir holds the scripts of Executable; the child processes of Main share one.
var exeDir string

// RealEnv is the whole environment as Setup found it, before it isolated HOME, CLAUDE_CONFIG_DIR, the XDG dirs,
// git and HORDE_HOME. Only opt-in live tests (HORDE_LIVE_*), which drive the owner's real agent-deck, may use it.
var RealEnv []string

// Setup is the start of every TestMain: a temporary HORDE_HOME (no test may write the real data dir), a temporary
// HOME and CLAUDE_CONFIG_DIR (no test may read or write the real home or Claude config: on 2026-12-13 a test run
// linked the real ~/.claude/skills/delegate into a temp dir), hermetic git and the repository template Repo copies.
// The caller removes the returned root after m.Run. In a child process of Main the root is the directory its parent gave
// it, and the temporary files of the tests go there too: the parent removes them when it had to kill the child.
func Setup() (root string) {
	root = os.Getenv(childEnv)
	os.Unsetenv(childEnv)
	RealEnv = os.Environ()
	child := root != ""
	if !child {
		var err error
		if root, err = os.MkdirTemp("", "horde-test-"); err != nil {
			panic(err)
		}
	} else {
		tmp := filepath.Join(root, "tmp")
		if err := os.Mkdir(tmp, 0o700); err != nil {
			panic(err)
		}
		os.Setenv("TMPDIR", tmp)
	}
	home := filepath.Join(root, "home") // no test may write the real data dir
	if err := os.Mkdir(home, 0o700); err != nil {
		panic(err)
	}
	os.Setenv("HORDE_HOME", home)
	os.Setenv("HORDE_AWAKE", "1") // no test may start the real caffeinate
	isolateHome(filepath.Join(root, "userhome"))
	TestRoot = filepath.Join(root, "shared") // what is built once per process, outside the data dir tests read
	if exeDir = filepath.Join(TestRoot, "exe"); child {
		exeDir = filepath.Join(filepath.Dir(root), "exe")
	}
	hermeticGit(TestRoot)
	repoTemplate = buildRepo()
	return root
}

// isolateHome points HOME and CLAUDE_CONFIG_DIR at dir and dir/.claude. Go's own dirs default to paths under HOME
// (GOCACHE under os.UserCacheDir, GOPATH and so GOMODCACHE under ~/go, GOENV under os.UserConfigDir), so they are
// pinned first to what go reports now: a moved cache rebuilds every binary a test builds, a moved module cache may
// download offline, a moved GOENV drops the developer's go env -w settings.
func isolateHome(dir string) {
	out, err := exec.Command("go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOPATH", "GOENV").Output()
	if err != nil {
		panic(fmt.Sprintf("testkit: go env: %v", err))
	}
	var goEnv map[string]string
	if err := json.Unmarshal(out, &goEnv); err != nil {
		panic(fmt.Sprintf("testkit: go env: %v", err))
	}
	for k, v := range goEnv {
		if v != "" {
			os.Setenv(k, v)
		}
	}
	// On Linux these override the HOME-based user dirs (os.UserConfigDir, os.UserCacheDir, repo.DataDir, git's
	// config); with them unset every such dir falls under the new HOME.
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME",
		"HORDE_BECK_REPO",         // tests run from a beck must not take its refusals and notes
		"HORDE_HEADLESS",          // it would silence the session-start hook under test
		"AGENTDECK_INSTANCE_ID", // a fake agent-deck does not list the session the tests run in
		"CLAUDE_CODE_MESSAGING_SOCKET",
		"CLAUDE_CODE_MESSAGING_TOKEN"} { // inherited from a Claude session; would interfere with mailbox socket checks
		os.Unsetenv(k)
	}
	claude := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(claude, 0o700); err != nil {
		panic(err)
	}
	os.Setenv("HOME", dir)
	os.Setenv("CLAUDE_CONFIG_DIR", claude)
}

// hermeticGit keeps the developer's git setup out of the repositories tests create, as on a CI runner: no global or
// system config (a global hooksPath ran hooks on every test commit and push), no background maintenance and no
// guessed identity (useConfigOnly fails on a Mac as on a CI runner without one). On macOS it also puts the real git
// first on PATH: /usr/bin/git is an Xcode stub that doubles the cost of every spawn.
func hermeticGit(dir string) {
	config := filepath.Join(dir, "gitconfig")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(config, []byte("[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n[user]\n\tuseConfigOnly = true\n"), 0o644); err != nil {
		panic(err)
	}
	os.Setenv("GIT_CONFIG_GLOBAL", config)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if runtime.GOOS != "darwin" {
		return
	}
	if path, err := exec.LookPath("git"); err != nil || path != "/usr/bin/git" {
		return // the developer already chose another git
	}
	out, err := exec.Command("xcrun", "-f", "git").Output() // without developer tools it exits 1, as the stub would fail
	if err != nil {
		return
	}
	bin := filepath.Join(dir, "gitbin") // a dir of its own: nothing else from the toolchain joins PATH
	RealGit = filepath.Join(bin, "git")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		panic(err)
	}
	if err := os.Symlink(strings.TrimSpace(string(out)), RealGit); err != nil {
		panic(err)
	}
	os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// CatWithSelf is the shell command of a fake agent-deck's `list --json -all`: it prints file (a shell word, one JSON array
// that starts its line with "[") with a row for the calling session added when it lacks one, since horde requires to see
// itself. The row's profile is one no list is asked for, so a profile's own listing need not hold it.
func CatWithSelf(file string) string {
	const row = `{\"id\":\"$AGENTDECK_INSTANCE_ID\",\"profile\":\"elsewhere\"}`
	return `if [ -z "$AGENTDECK_INSTANCE_ID" ] || grep -q "\"id\":\"$AGENTDECK_INSTANCE_ID\"" ` + file + `; then cat ` + file +
		`; else sed -e "s/^\[\]\$/[` + row + `]/" -e t -e "s/^\[/[` + row + `,/" ` + file + `; fi`
}

// RealGit is resolved before any rig puts the logging wrapper first on PATH; a second rig must not wrap the wrapper.
var RealGit, _ = exec.LookPath("git")

func Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// repoTemplate is built once in Setup, before any test changes the environment, and copied by every Repo call:
// the same four git commands per test cost more than the rest of many tests.
var repoTemplate string

// Repo returns a main checkout with one commit and a worktree of it.
func Repo(t *testing.T) (mainDir, worktree string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(base, os.DirFS(repoTemplate)); err != nil {
		t.Fatal(err)
	}
	mainDir, worktree = filepath.Join(base, "main"), filepath.Join(base, "wt")
	// A linked worktree and its main checkout name each other by absolute path.
	for _, link := range []string{filepath.Join(worktree, ".git"), filepath.Join(mainDir, ".git", "worktrees", "wt", "gitdir")} {
		Write(t, link, strings.ReplaceAll(Read(t, link), repoTemplate, base))
	}
	// The copies have new inodes and times: plumbing that does not refresh (diff-files, diff-index) would see every
	// tracked file as changed until the index is refreshed.
	for _, dir := range []string{mainDir, worktree} {
		Git(t, dir, "update-index", "-q", "--refresh")
	}
	return mainDir, worktree
}

// buildRepo makes the template under TestRoot: a main checkout with one commit and a worktree of it.
func buildRepo() string {
	base, err := filepath.EvalSymlinks(TestRoot)
	if err != nil {
		panic(err)
	}
	base = filepath.Join(base, "repo")
	mainDir := filepath.Join(base, "main")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		panic(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-q", "-m", "init"},
		{"worktree", "add", "-q", filepath.Join(base, "wt"), "-b", "wt"}} {
		cmd := exec.Command("git", append([]string{"-C", mainDir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			panic(fmt.Sprintf("git %v: %v\n%s", args, err, out))
		}
	}
	return base
}

func Write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func Read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const SampleBrief = `# Task T1: x
## Stage owners
Spec:               lead (below)
Spec-vs-code check: executor
Implement:          executor
Checks:             executor (every "Done when" line)
Package review:     lead (fresh reviewer)
Fix rounds:         executor (same one)
Live smoke:         lead after integration

## Done when
- §go test ./...§ passes
- Behaviour: the thing works
- Smoke: none

## If blocked
x
`

// TaskFixture is a main checkout with .horde/tasks/T1/brief.md.
func TaskFixture(t *testing.T) (mainDir, taskDir string) {
	t.Helper()
	mainDir, _ = Repo(t)
	taskDir = filepath.Join(mainDir, ".horde", "tasks", "T1")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	Write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(SampleBrief, "§", "`"))
	return mainDir, taskDir
}

// CheckFixture is TaskFixture run from the main checkout: a plain report check dates the files of the tree it
// runs in, which must be the fixture's, not the checkout running go test.
func CheckFixture(t *testing.T) (mainDir, taskDir string) {
	t.Helper()
	mainDir, taskDir = TaskFixture(t)
	t.Chdir(mainDir)
	return mainDir, taskDir
}

func ReadLedger(t *testing.T, path string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(Read(t, path)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("bad ledger line %q: %v", l, err)
		}
		out = append(out, m)
	}
	return out
}

// Hook events, transcripts and feedback rows, shared by the hooks and horde tests.

// JsonLine is v as one JSON line, HTML characters not escaped.
func JsonLine(t *testing.T, v any) string {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func Jsonl(lines ...any) string {
	var sb strings.Builder
	for _, l := range lines {
		b, _ := json.Marshal(l)
		sb.Write(b)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func UserLine(content any) map[string]any {
	return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}}
}

func LaunchText(mainDir, id string) string {
	return "Task " + id + ": do it. Brief: " + filepath.Join(mainDir, ".horde", "tasks", id, "brief.md")
}

func Transcript(t *testing.T, lines ...any) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "t.jsonl")
	Write(t, p, Jsonl(lines...))
	return p
}

func Event(m map[string]any) string {
	b, _ := json.Marshal(m)
	return string(b)
}

func StopEvent(mainDir, tr, last string, extra map[string]any) string {
	m := map[string]any{"session_id": "S1", "transcript_path": tr, "cwd": mainDir, "hook_event_name": "Stop", "last_assistant_message": last}
	for k, v := range extra {
		m[k] = v
	}
	return Event(m)
}

func ExecTranscript(t *testing.T, mainDir string) string {
	return Transcript(t, UserLine(LaunchText(mainDir, "T1")), map[string]any{"type": "assistant"})
}

const Claim = "All done. Report: /x/.horde/tasks/T1/report.json"

func FbHome(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("HORDE_HOME", d)
	return d
}

// FbRows reads the rows of <dir>/feedback.jsonl as R (feedback.FeedbackRow); generic so testkit imports no horde
// package and in-package tests of repo or buildinfo can still import it.
func FbRows[R any](t *testing.T, dir string) []R {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "feedback.jsonl"))
	if err != nil {
		return nil
	}
	var rows []R
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r R
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("bad row %q: %v", l, err)
		}
		rows = append(rows, r)
	}
	return rows
}

// AgySummariesDB builds a WAL-mode conversation_summaries.db like agy's (full columns, no -shm left
// behind), with one row per [id, nesting_depth, workspace uri, title].
func AgySummariesDB(t *testing.T, cli string, rows [][4]string) {
	t.Helper()
	sql := "pragma journal_mode=wal; create table conversation_summaries (conversation_id text, title text, workspace_uris text, nesting_depth integer not null default 0);"
	for _, r := range rows {
		sql += fmt.Sprintf("insert into conversation_summaries values ('%s','%s','[\"%s\"]',%s);", r[0], r[3], r[2], r[1])
	}
	db := filepath.Join(cli, "conversation_summaries.db")
	if out, err := exec.Command("sqlite3", db, sql).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	_ = os.Remove(db + "-shm")
}

// SetPackageReview rewrites the fixture brief's Package review line.
func SetPackageReview(t *testing.T, taskDir, value string) {
	t.Helper()
	p := filepath.Join(taskDir, "brief.md")
	var out []string
	for _, l := range strings.Split(Read(t, p), "\n") {
		if strings.HasPrefix(l, "Package review:") {
			l = "Package review:     " + value
		}
		out = append(out, l)
	}
	Write(t, p, strings.Join(out, "\n"))
}

// ReviewFile writes text to a review file of its own and returns its path.
func ReviewFile(t *testing.T, text string) string {
	p := filepath.Join(t.TempDir(), "r.md")
	Write(t, p, text)
	return p
}

// PkgSpecS is a Package review value naming a fresh reviewer and the silent-failure specialist.
const PkgSpecS = "lead (fresh reviewer + the matching specialist: silent-failure) <!-- note -->"

// GateClean is a clean review answer in the strict format of horde gate.
const GateClean = "No findings.\nVerdict: ship\nVerified: the change"

// Executable puts a script at path. The first run of a newly written executable costs about 90 ms on macOS (the system
// assesses each new file), a hard link to a file that already ran costs nothing extra, so every text is written once
// per test run in exeDir and linked from there. The shared copy is read-only: a test that rewrote a fake in place
// would change it for every later test, so such a rewrite fails instead; call Executable again to replace a fake.
func Executable(t *testing.T, path, text string) {
	t.Helper()
	h := sha256.Sum256([]byte(text))
	shared := filepath.Join(exeDir, hex.EncodeToString(h[:]))
	if _, err := os.Stat(shared); err != nil {
		if err := os.MkdirAll(filepath.Dir(shared), 0o755); err != nil {
			t.Fatal(err)
		}
		tmp := fmt.Sprintf("%s.%d", shared, os.Getpid()) // another process may write the same text now
		if err := os.WriteFile(tmp, []byte(text), 0o555); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, shared); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Link(shared, path); err != nil { // another file system: a plain copy
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

var (
	binOnce sync.Once
	binPath string
	binErr  string
)

// Binary builds horde once per test run, under TestRoot.
func Binary(t *testing.T) string {
	t.Helper()
	if TestRoot == "" {
		t.Fatal("testkit.Binary: TestMain did not call testkit.Setup")
	}
	binOnce.Do(func() {
		dir := filepath.Join(TestRoot, "bin")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			binErr = err.Error()
			return
		}
		binPath = filepath.Join(dir, "horde")
		if out, err := exec.Command("go", "build", "-o", binPath, "github.com/greenclaw/horde/cmd/horde").CombinedOutput(); err != nil {
			binErr = "go build: " + err.Error() + "\n" + string(out)
		}
	})
	if binErr != "" {
		t.Fatal(binErr)
	}
	return binPath
}

// DeckProfiles is a fake agent-deck's answer to `profile list --json`: profiles default, personal and work.
const DeckProfiles = `{"default_profile":"default","profiles":[{"name":"default"},{"name":"personal"},{"name":"work"}]}`

// DeckProfileCase is the case arm a fake agent-deck script answers `profile list` with.
const DeckProfileCase = "\"profile list\") echo '" + DeckProfiles + "' ;;\n"
