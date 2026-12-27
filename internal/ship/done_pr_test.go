package ship

import (
	"bytes"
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
