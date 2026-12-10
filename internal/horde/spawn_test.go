package horde

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"horde/internal/testkit"
)

// spawnRepo is another repository with a beck profile, a message file outside it, and a cwd in no repository.
func spawnRepo(t *testing.T, profile string) (f *beckFake, main, msg string) {
	t.Helper()
	f = newBeckFake(t)
	main = beckRepo(t, profile)
	msg = filepath.Join(t.TempDir(), "handover.md")
	testkit.Write(t, msg, "update the docs\n")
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
	if len(calls) != 2 || !reflect.DeepEqual(calls[0], calls[1]) || !strings.Contains(strings.Join(calls[1], " "), " -message-file "+msg+" "+main) {
		t.Errorf("calls = %q", calls)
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
		{"beck off", "Beck: off\nCode dirs: backend, *.go\nOpen dirs: docs, .horde\n", func(t *testing.T, main, msg string) []string {
			return []string{main, "--message-file", msg}
		}, "Beck is off"},
		{"no profile", "", func(t *testing.T, _, msg string) []string {
			other, _ := testkit.Repo(t)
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
			if ch := f.calls(); len(ch) != 0 {
				t.Errorf("agent-deck called: %q", ch)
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
