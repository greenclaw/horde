package ship

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

func TestGithubURLRe(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:o/r.git":          "github.com/o/r o",
		"https://github.com/o/r":          "github.com/o/r o",
		"https://github.com/o/r.git/":     "github.com/o/r o",
		"ssh://git@github.com:22/o/r.git": "github.com/o/r o",
		"ssh://ghe.example.com/team/x":    "ghe.example.com/team/x team",
		"/tmp/origin.git":                 "",
		"https://github.com/o":            "",
	} {
		got := ""
		if m := githubURLRe.FindStringSubmatch(url); m != nil {
			got = m[1] + m[2] + "/" + m[3] + "/" + m[4] + " " + m[3]
		}
		if got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
	}
}

func TestOriginGitHubResolvesAnSSHAlias(t *testing.T) {
	old := sshHostname
	defer func() { sshHostname = old }()
	sshHostname = func(h string) string {
		switch h {
		case "github-work":
			return "github.com"
		case "github-443", "github.com":
			return "ssh.github.com"
		}
		return h
	}
	main := t.TempDir()
	for url, want := range map[string]string{
		"git@github-work:o/r.git":   "github.com/o/r",
		"https://github-work/o/r":   "github-work/o/r",
		"ssh://git@github-work/o/r": "github.com/o/r",
		"git@github-443:o/r.git":    "github.com/o/r",
		"git@github.com:o/r.git":    "github.com/o/r",
	} {
		if out, err := exec.Command("git", "init", "-q", main).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
		exec.Command("git", "-C", main, "remote", "remove", "origin").Run()
		if out, err := exec.Command("git", "-C", main, "remote", "add", "origin", url).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
		name, owner, err := leftover{main: main}.originGitHub()
		if err != nil || name != want || owner != "o" {
			t.Errorf("%s: %q %q %v, want %q", url, name, owner, err, want)
		}
	}
}

func fakeDoneTools(t *testing.T, ghScript string) {
	t.Helper()
	bin := t.TempDir()
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), "#!/bin/sh\nif [ \"$1 $2\" = \"profile list\" ]; then echo '"+testkit.DeckProfiles+"'; else echo '[]'; fi\n")
	testkit.Executable(t, filepath.Join(bin, "tmux"), "#!/bin/sh\nexit 0\n")
	testkit.Executable(t, filepath.Join(bin, "gh"), "#!/bin/sh\n"+ghScript)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMUX_TMPDIR", t.TempDir())
}

// In a single-branch clone tracking only main, horde done must still update refs/remotes/origin/<branch> when
// proving a merge via --into, and a missing remote branch must keep the same error wording.
func TestDoneSingleBranchFetchProvesIntoMerge(t *testing.T) {
	fakeDoneTools(t, "exit 1\n")
	main, wt := testkit.Repo(t)
	origin := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, main, "init", "-q", "--bare", "-b", "main", origin)
	testkit.Git(t, main, "remote", "add", "origin", origin)
	testkit.Git(t, main, "push", "-q", "origin", "main")
	base := testkit.Git(t, main, "rev-parse", "HEAD")

	// Create release on origin from a separate seed so refs/remotes/origin/release never exists in main.
	seed := filepath.Join(t.TempDir(), "seed")
	testkit.Git(t, main, "clone", "-q", origin, seed)
	testkit.Git(t, seed, "config", "user.name", "t")
	testkit.Git(t, seed, "config", "user.email", "t@t")
	testkit.Git(t, seed, "checkout", "-q", "-b", "release")
	testkit.Write(t, filepath.Join(seed, "rel.txt"), "rel\n")
	testkit.Git(t, seed, "add", "rel.txt")
	testkit.Git(t, seed, "commit", "-q", "-m", "rel start")
	testkit.Git(t, seed, "push", "-q", "origin", "release")
	testkit.Git(t, main, "config", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")

	testkit.Git(t, wt, "checkout", "-q", "-b", "feature/task/T-SB")
	testkit.Write(t, filepath.Join(wt, "task.txt"), "work\n")
	testkit.Git(t, wt, "add", "task.txt")
	testkit.Git(t, wt, "commit", "-q", "-m", "task work")
	head := testkit.Git(t, wt, "rev-parse", "HEAD")

	testkit.Git(t, seed, "fetch", "-q", wt, "feature/task/T-SB")
	testkit.Git(t, seed, "merge", "-q", "--no-ff", "-m", "merge into release", "FETCH_HEAD")
	testkit.Git(t, seed, "push", "-q", "origin", "release")

	taskDir := filepath.Join(main, ".horde", "tasks", "T-SB")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), "# Task T-SB: single branch\nBase: main @ "+base+"\nMode: session\n")
	testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), testkit.JsonLine(t, report.StopCheck{OK: true, Head: head, Tree: wt}))

	// A missing --into branch still reports "couldn't find remote ref missing" without "refs/heads/".
	var missOut, missErr bytes.Buffer
	if code := RunDone([]string{"--into", "missing", taskDir}, &missOut, &missErr); code == 0 || !strings.Contains(missOut.String(), "couldn't find remote ref missing") {
		t.Fatalf("missing --into: code=%d stdout=%q stderr=%q", code, missOut.String(), missErr.String())
	}

	var out, errOut bytes.Buffer
	if code := RunDone([]string{"--into", "release", taskDir}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "done: ok") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

// With a failed ship.json (ok: false) whose PR is not merged, deleteBranch asks the other proofs (base, --into, own
// PR) and names both reasons if they fail too; with ok: true everything stays as before.
func TestDoneFailedPRFallsThroughToOtherProofs(t *testing.T) {
	setup := func(t *testing.T, ok, mergeToMain bool) (taskDir, head string) {
		t.Helper()
		fakeDoneTools(t, `if [ "$1 $2 $3" = "pr view 42" ]; then echo '{"state":"CLOSED"}'; exit 0; fi; exit 1`+"\n")
		main, wt := testkit.Repo(t)
		origin := filepath.Join(t.TempDir(), "origin.git")
		testkit.Git(t, main, "init", "-q", "--bare", "-b", "main", origin)
		testkit.Git(t, main, "remote", "add", "origin", origin)
		testkit.Git(t, main, "push", "-q", "origin", "main")
		base := testkit.Git(t, main, "rev-parse", "HEAD")

		testkit.Git(t, wt, "checkout", "-q", "-b", "feature/task/T-PR")
		testkit.Write(t, filepath.Join(wt, "work.txt"), "done\n")
		testkit.Git(t, wt, "add", "work.txt")
		testkit.Git(t, wt, "commit", "-q", "-m", "work")
		head = testkit.Git(t, wt, "rev-parse", "HEAD")
		if mergeToMain {
			testkit.Git(t, main, "merge", "-q", "--no-ff", "-m", "merge direct", head)
			testkit.Git(t, main, "push", "-q", "origin", "main")
		}
		taskDir = filepath.Join(main, ".horde", "tasks", "T-PR")
		if err := os.MkdirAll(taskDir, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(taskDir, "brief.md"), "# Task T-PR: failed PR\nBase: main @ "+base+"\nMode: session\n")
		testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), testkit.JsonLine(t, report.StopCheck{OK: true, Head: head, Tree: wt}))
		testkit.Write(t, filepath.Join(taskDir, "ship.json"), testkit.JsonLine(t, ShipRecord{
			PR: 42, Command: "echo fail", Exit: 1, LastLine: "failed", OK: ok, PRHead: head, Head: head,
		}))
		return taskDir, head
	}

	t.Run("failed record merged in base deletes branch", func(t *testing.T) {
		taskDir, _ := setup(t, false, true)
		var out, errOut bytes.Buffer
		if code := RunDone([]string{"--into", "main", taskDir}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "done: ok") || !strings.Contains(out.String(), `pull request pr:#42 is "CLOSED", not MERGED`) {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
		}
	})

	t.Run("failed record unmerged names both reasons", func(t *testing.T) {
		taskDir, head := setup(t, false, false)
		var out, errOut bytes.Buffer
		code := RunDone([]string{"--into", "main", taskDir}, &out, &errOut)
		got := out.String()
		if code != 1 || !strings.Contains(got, `pull request pr:#42 is "CLOSED", not MERGED`) || !strings.Contains(got, head+" is not proven to be in refs/remotes/origin/main") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, got, errOut.String())
		}
	})

	t.Run("ok record stays refused on closed PR", func(t *testing.T) {
		taskDir, _ := setup(t, true, true)
		var out, errOut bytes.Buffer
		code := RunDone([]string{"--into", "main", taskDir}, &out, &errOut)
		got := out.String()
		if code != 1 || !strings.Contains(got, `kept branch feature/task/T-PR: pull request pr:#42 is "CLOSED", not MERGED`+"\n") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, got, errOut.String())
		}
	})

	t.Run("negative pr still requires base proof", func(t *testing.T) {
		taskDir, head := setup(t, false, false)
		testkit.Write(t, filepath.Join(taskDir, "ship.json"), testkit.JsonLine(t, ShipRecord{
			PR: -1, Command: "echo fail", Exit: 1, LastLine: "failed", OK: false, PRHead: head, Head: head,
		}))
		var out, errOut bytes.Buffer
		code := RunDone([]string{"--into", "main", taskDir}, &out, &errOut)
		if code != 1 || !strings.Contains(out.String(), head+" is not proven to be in refs/remotes/origin/main") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
		}
	})
}

func newHooklessDoneRig(t *testing.T) (mainDir, wt, taskDir, fake string) {
	t.Helper()
	mainDir, wt = testkit.Repo(t)
	base := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	testkit.Write(t, filepath.Join(mainDir, ".git", "info", "exclude"), ".horde/\n.worktrees/\n")
	origin := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, mainDir, "init", "-q", "--bare", "-b", "main", origin)
	testkit.Git(t, mainDir, "remote", "add", "origin", origin)
	testkit.Git(t, mainDir, "push", "-q", "origin", "main")

	testkit.Git(t, wt, "checkout", "-q", "-b", "feature/task/HC-1")
	testkit.Write(t, filepath.Join(wt, "work.txt"), "ok\n")
	testkit.Git(t, wt, "add", "work.txt")
	testkit.Git(t, wt, "commit", "-q", "-m", "feat: work")
	tip := testkit.Git(t, wt, "rev-parse", "HEAD")
	testkit.Git(t, mainDir, "merge", "-q", "--no-ff", "-m", "Merge feature/task/HC-1", tip)
	testkit.Git(t, mainDir, "push", "-q", "origin", "main")

	taskDir = filepath.Join(mainDir, ".horde", "tasks", "HC-1")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(taskDir, "brief.md"),
		"# Task HC-1: hookless\nBase: main @ "+base+"\n\n## Run config\nMode: session\n")

	fake = t.TempDir()
	bin := t.TempDir()
	row := `[{"id":"sess-agy-1","title":"HC-1","path":"` + wt + `","tool":"antigravity","status":"waiting","status_source":"live","profile":"personal"}]`
	testkit.Write(t, filepath.Join(fake, "sessions.json"), row)
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), "#!/bin/sh\n"+
		"if [ \"$1\" = \"-p\" ]; then shift 2; fi\n"+
		"case \"$1 $2\" in\n"+
		testkit.DeckProfileCase+
		"\"list --json\") cat \"$FAKE/sessions.json\" ;;\n"+
		"\"session stop\") exit 0 ;;\n"+
		"\"remove sess-agy-1\") echo '[]' > \"$FAKE/sessions.json\"; exit 0 ;;\n"+
		"*) echo \"unexpected agent-deck $*\" >&2; exit 1 ;;\n"+
		"esac\n")
	testkit.Executable(t, filepath.Join(bin, "tmux"), "#!/bin/sh\n"+
		"if [ \"$1 $2\" = \"-u list-panes\" ]; then exit 0; fi\n"+
		"echo \"unexpected tmux $*\" >&2; exit 1\n")
	testkit.Executable(t, filepath.Join(bin, "gh"), "#!/bin/sh\necho \"unexpected gh $*\" >&2; exit 1\n")
	t.Setenv("FAKE", fake)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	t.Setenv("HORDE_HOME", t.TempDir())
	return mainDir, wt, taskDir, fake
}

func TestDoneRecordNotWrittenRemovesNothing(t *testing.T) {
	mainDir, wt, taskDir, fake := newHooklessDoneRig(t)
	if err := os.Chmod(taskDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(taskDir, 0o755) })

	var out1, err1 bytes.Buffer
	code1 := RunDone([]string{taskDir}, &out1, &err1)
	if code1 != 1 || !strings.Contains(out1.String(), "done: record not written: ") {
		t.Fatalf("first run code=%d stdout=%q stderr=%q", code1, out1.String(), err1.String())
	}
	if !strings.Contains(testkit.Read(t, filepath.Join(fake, "sessions.json")), "sess-agy-1") {
		t.Fatalf("session was removed without ship.json; first run stdout:\n%s", out1.String())
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("worktree was removed without ship.json: %v\nstdout:\n%s", err, out1.String())
	}
	if tip := testkit.Git(t, mainDir, "branch", "--list", "feature/task/HC-1"); tip == "" {
		t.Fatalf("branch was removed without ship.json\nstdout:\n%s", out1.String())
	}

	if err := os.Chmod(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var out2, err2 bytes.Buffer
	code2 := RunDone([]string{taskDir}, &out2, &err2)
	if code2 != 0 || !strings.Contains(out2.String(), "done: ok") {
		t.Fatalf("second run failed (code=%d): %s\nstderr:\n%s", code2, out2.String(), err2.String())
	}
	if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err != nil {
		t.Fatalf("ship.json missing after second run: %v", err)
	}
}

func TestCleanupIfMergedRetriesWhenRecordNotWritten(t *testing.T) {
	_, wt, taskDir, fake := newHooklessDoneRig(t)
	if err := os.Chmod(taskDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(taskDir, 0o755) })

	var out1 bytes.Buffer
	recorded, clean := CleanupIfMerged(taskDir, &out1)
	if recorded || clean || !strings.Contains(out1.String(), "done: record not written: ") {
		t.Fatalf("first CleanupIfMerged = (%v, %v), want (false, false); out:\n%s", recorded, clean, out1.String())
	}
	if !strings.Contains(testkit.Read(t, filepath.Join(fake, "sessions.json")), "sess-agy-1") {
		t.Fatalf("session removed when ship.json not written:\n%s", out1.String())
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("worktree removed when ship.json not written: %v", err)
	}

	if err := os.Chmod(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var out2 bytes.Buffer
	recorded, clean = CleanupIfMerged(taskDir, &out2)
	if !recorded || !clean {
		t.Fatalf("second CleanupIfMerged = (%v, %v), want (true, true); out:\n%s", recorded, clean, out2.String())
	}
	if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err != nil {
		t.Fatalf("ship.json missing after retry: %v", err)
	}
}

func TestDoneWithExistingRecordOrClosedProceeds(t *testing.T) {
	t.Run("existing ship.json", func(t *testing.T) {
		mainDir, wt, taskDir, _ := newHooklessDoneRig(t)
		tip := testkit.Git(t, wt, "rev-parse", "HEAD")
		testkit.Write(t, filepath.Join(taskDir, "ship.json"), testkit.JsonLine(t, ShipRecord{
			Command: "horde done", OK: true, Head: tip, Proof: "origin/main",
		}))
		var out, errOut bytes.Buffer
		code := RunDone([]string{taskDir}, &out, &errOut)
		if code != 0 || !strings.Contains(out.String(), "done: ok") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
		}
		if _, err := os.Stat(wt); err == nil {
			t.Fatalf("worktree should be removed")
		}
		if br := testkit.Git(t, mainDir, "branch", "--list", "feature/task/HC-1"); br != "" {
			t.Fatalf("branch should be removed, got %q", br)
		}
	})

	t.Run("closed.json", func(t *testing.T) {
		mainDir, wt, taskDir, fake := newHooklessDoneRig(t)
		testkit.Write(t, filepath.Join(taskDir, "closed.json"), `{"reason":"superseded"}`)
		var out, errOut bytes.Buffer
		code := RunDone([]string{taskDir}, &out, &errOut)
		if code != 1 || !strings.Contains(out.String(), "kept branch feature/task/HC-1: the task was closed, not shipped") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
		}
		if strings.Contains(testkit.Read(t, filepath.Join(fake, "sessions.json")), "sess-agy-1") {
			t.Fatalf("session should be removed for closed task")
		}
		if _, err := os.Stat(wt); err == nil {
			t.Fatalf("worktree should be removed for closed task")
		}
		if br := testkit.Git(t, mainDir, "branch", "--list", "feature/task/HC-1"); br == "" {
			t.Fatalf("branch should be kept for closed task")
		}
	})
}

// A ship.json or closed.json created while recordMerged proves the merge must never be overwritten or ignored.
func TestRecordMergedPreservesConcurrentShipOrClosed(t *testing.T) {
	for _, tc := range []struct {
		name, file, body string
		wantShip         bool
	}{
		{"ship.json", "ship.json", `{"pr":42,"command":"echo DONE","ok":true}`, true},
		{"closed.json", "closed.json", `{"reason":"abandoned"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mainDir, _, taskDir, _ := newHooklessDoneRig(t)
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			base := testkit.Git(t, mainDir, "rev-parse", "main~1")
			bin := t.TempDir()
			t.Setenv("REAL_GIT", realGit)
			t.Setenv("CONCURRENT_FILE", filepath.Join(taskDir, tc.file))
			t.Setenv("CONCURRENT_BODY", tc.body)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			testkit.Executable(t, filepath.Join(bin, "git"), "#!/bin/sh\n"+
				"for a in \"$@\"; do\n"+
				"  if [ \"$a\" = \"fetch\" ] && [ ! -e \"$CONCURRENT_FILE\" ]; then\n"+
				"    printf '%s\\n' \"$CONCURRENT_BODY\" > \"$CONCURRENT_FILE\"\n"+
				"    break\n"+
				"  fi\n"+
				"done\n"+
				"exec \"$REAL_GIT\" \"$@\"\n")

			var out bytes.Buffer
			if wrote, blocked := recordMerged(taskDir, base, "main", "", &out); !wrote || blocked != nil {
				t.Fatalf("recordMerged = (%v, %v); out=%s", wrote, blocked, out.String())
			}
			shipPath := filepath.Join(taskDir, "ship.json")
			if !tc.wantShip {
				if _, err := os.Stat(shipPath); err == nil {
					t.Fatalf("recordMerged wrote ship.json after closed.json appeared: %s", testkit.Read(t, shipPath))
				}
				return
			}
			var rec ShipRecord
			if err := json.Unmarshal([]byte(testkit.Read(t, shipPath)), &rec); err != nil {
				t.Fatal(err)
			}
			if rec.PR != 42 || rec.Command != "echo DONE" {
				t.Fatalf("ship.json overwritten (got pr=%d command=%q proof=%q, want pr=42 command=%q)",
					rec.PR, rec.Command, rec.Proof, "echo DONE")
			}
			if strings.Contains(out.String(), "done: recorded as merged") {
				t.Fatalf("recordMerged claimed it wrote ship.json when one already existed:\n%s", out.String())
			}
		})
	}
}
