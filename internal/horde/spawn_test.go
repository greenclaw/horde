package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

// spawnRepo is another repository with a beck profile, a message file outside it, and a cwd in no repository.
func spawnRepo(t *testing.T, profile string) (f *beckFake, main, msg string) {
	t.Helper()
	f = newBeckFake(t)
	main = beckRepo(t, profile)
	msg = filepath.Join(t.TempDir(), "handover.md")
	testkit.Write(t, msg, "update the docs\n")
	if err := beckLog(main, "launch", "owner-1", ""); err != nil { // the owner launched this repository's beck once
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	t.Setenv("HORDE_BECK_REPO", "")
	return f, main, msg
}

func TestSpawnLaunchesTheBeckArgv(t *testing.T) {
	f, main, msg := spawnRepo(t, beckOn)
	var out, errb bytes.Buffer
	if code := run([]string{"beck", main, "--", "-message-file", msg}, &out, &errb); code != 0 {
		t.Fatalf("beck: exit %d: %s%s", code, out.String(), errb.String())
	}
	t.Setenv("HORDE_BECK_REPO", t.TempDir()) // called from the beck of another repository
	out.Reset()
	if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 0 {
		t.Fatalf("spawn: exit %d: %s%s", code, out.String(), errb.String())
	}
	calls := f.changes()
	if len(calls) != 2 || !reflect.DeepEqual(calls[0], calls[1]) || !reflect.DeepEqual(calls[1][len(calls[1])-3:], []string{"-message-file", msg, main}) {
		t.Errorf("calls = %q", calls)
	}
}

// a relative message file reaches the launch as an absolute path (agent-deck, run by spawn outside the sandbox, reads it)
func TestSpawnMessageFileIsAbsolute(t *testing.T) {
	f, main, msg := spawnRepo(t, beckOn)
	t.Chdir(filepath.Dir(msg))
	var out, errb bytes.Buffer
	if code := run([]string{"spawn", main, "--message-file", "handover.md"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	calls := f.changes()
	if len(calls) != 1 || !filepath.IsAbs(calls[0][len(calls[0])-2]) || !repo.SamePath(calls[0][len(calls[0])-2], msg) {
		t.Errorf("calls = %q", calls)
	}
}

// a second spawn for the same repository, once its beck is listed in any state, is refused, never dropped by agent-deck
func TestSpawnTwiceRefusesTheSecond(t *testing.T) {
	f, main, msg := spawnRepo(t, beckOn)
	var out, errb bytes.Buffer
	if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	// live: horde tell is named; stopped without the dispatcher settings (no extra args): never started
	for state, want := range map[string]string{"running": "horde tell " + filepath.Base(main) + "-beck", "stopped": "cannot be woken"} {
		testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"new-1","title":"`+filepath.Base(main)+`-beck","status":"`+state+`","status_source":"live"}]`)
		out.Reset()
		code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb)
		if code != 1 || !strings.Contains(out.String(), "spawn: refused session "+filepath.Base(main)+"-beck") || !strings.Contains(out.String(), want) {
			t.Errorf("%s: exit %d: %s", state, code, out.String())
		}
	}
	if calls := f.changes(); len(calls) != 1 {
		t.Errorf("launches = %q", calls)
	}
}

func TestSpawnRefusals(t *testing.T) {
	cases := []struct {
		name    string
		profile string
		prep    func(t *testing.T, main, msg string) []string
		want    string
	}{
		{"own repository by the variable", beckOn, func(t *testing.T, main, msg string) []string {
			t.Setenv("HORDE_BECK_REPO", main)
			return []string{filepath.Join(main, "docs"), "--message-file", msg}
		}, "own repository"},
		{"own repository by cwd", beckOn, func(t *testing.T, main, msg string) []string {
			t.Chdir(filepath.Join(main, "docs"))
			return []string{main, "--message-file", msg}
		}, "own repository"},
		{"own repository by a symlinked cwd", beckOn, func(t *testing.T, main, msg string) []string {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(filepath.Join(main, "docs"), link); err != nil {
				t.Fatal(err)
			}
			t.Chdir(link)
			return []string{main, "--message-file", msg}
		}, "own repository"},
		{"sessions cannot be listed", beckOn, func(t *testing.T, main, msg string) []string {
			testkit.Write(t, filepath.Join(os.Getenv("FAKE"), "rows.json"), "not json")
			return []string{main, "--message-file", msg}
		}, "cannot list agent-deck sessions"},
		{"a repository the caller made: no beck launched by the owner", beckOn, func(t *testing.T, _, msg string) []string {
			made := beckRepo(t, beckOn) // Beck: on in a profile the caller wrote
			return []string{made, "--message-file", msg}
		}, "the owner never launched a dispatcher in"},
		{"only a profile-set row", beckOn, func(t *testing.T, main, msg string) []string {
			log := filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl")
			testkit.Write(t, log, `{"repo":"`+main+`","event":"profile-set"}`+"\n"+`{"repo":"`+main+`x","event":"launch"}`+"\n")
			return []string{main, "--message-file", msg}
		}, "the owner never launched a dispatcher in"},
		{"beck off", "Beck: off\nCode dirs: backend, *.go\nOpen dirs: docs, .horde\n", func(t *testing.T, main, msg string) []string {
			return []string{main, "--message-file", msg}
		}, "Beck is off"},
		{"no profile", "", func(t *testing.T, _, msg string) []string {
			other, _ := testkit.Repo(t)
			if err := beckLog(repo.RealPath(other), "on", "owner-2", ""); err != nil {
				t.Fatal(err)
			}
			return []string{other, "--message-file", msg}
		}, "run horde init first"},
		{"missing message file", beckOn, func(t *testing.T, main, msg string) []string {
			return []string{main, "--message-file", msg + ".gone"}
		}, "message file"},
		{"empty message file", beckOn, func(t *testing.T, main, msg string) []string {
			testkit.Write(t, msg, " \n")
			return []string{main, "--message-file", msg}
		}, "is empty"},
		{"not a repository", beckOn, func(t *testing.T, _, msg string) []string {
			return []string{t.TempDir(), "--message-file", msg}
		}, "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, main, msg := spawnRepo(t, c.profile)
			args := c.prep(t, main, msg)
			var out, errb bytes.Buffer
			code := run(append([]string{"spawn"}, args...), &out, &errb)
			if code != 1 || !strings.Contains(out.String()+errb.String(), "spawn: refused") || !strings.Contains(out.String()+errb.String(), c.want) {
				t.Errorf("exit %d: %q %q", code, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
		})
	}
}

// spawn never switches anything and passes no agent-deck flags: from a sandboxed beck, a second -c, -cmd, -wrapper or
// -extra-arg --settings would start an unrestricted session
func TestSpawnUsage(t *testing.T) {
	f, main, msg := spawnRepo(t, beckOn)
	for _, args := range [][]string{nil, {main}, {main, "--message-file"}, {main, main, "--message-file", msg},
		{main, "--message-file", msg, "--", "-c", "codex"}, {main, "--message-file", msg, "--on"}, {"--off", main, "--message-file", msg},
		{main, "--message-file", msg, "--settings-only"}, {main, "--message-file", msg, "--session", "x", "--force"}} {
		var out, errb bytes.Buffer
		if code := run(append([]string{"spawn"}, args...), &out, &errb); code != 64 || !strings.Contains(errb.String(), "usage: horde spawn") {
			t.Errorf("%q: exit %d: %s%s", args, code, out.String(), errb.String())
		}
	}
	if ch := f.calls(); len(ch) != 0 {
		t.Errorf("agent-deck called: %q", ch)
	}
}

func TestSpawnStripsAgentDeckProfileEnv(t *testing.T) {
	f, main, msg := spawnRepo(t, beckOn)
	repoSessions(t, f, main, "personal")
	t.Setenv("AGENTDECK_PROFILE", "ghost")
	var out, errb bytes.Buffer
	if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	assertNoProfileEnv(t, filepath.Join(f.dir, "envlog"),
		"-p personal list --json",
		"-p personal launch ",
	)
}
