package horde

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
)

// rawCalls are the beck fake's logged agent-deck calls as given, a leading "-p <profile>" kept.
func (f *beckFake) rawCalls() [][]string {
	var out [][]string
	data, _ := os.ReadFile(filepath.Join(f.dir, "log"))
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line != "" {
			out = append(out, strings.Split(strings.TrimSuffix(line, "\x1f"), "\x1f"))
		}
	}
	return out
}

// everyCallNames fails unless every logged agent-deck call starts with -p profile, and some call is a launch. The
// resolver's own calls before it knows a profile (session current, list --json -all) are the ones without it.
func everyCallNames(t *testing.T, f *beckFake, profile string) {
	t.Helper()
	launched := false
	for _, c := range f.rawCalls() {
		if j := strings.Join(c, " "); j == "list --json -all" || j == "session current --json" ||
			j == "-p "+os.Getenv("AGENTDECK_PROFILE")+" session current --json" {
			continue
		}
		if len(c) < 3 || c[0] != "-p" || c[1] != profile {
			t.Errorf("call without -p %s: %q", profile, c)
			continue
		}
		launched = launched || c[2] == "launch"
	}
	if !launched {
		t.Errorf("no launch: %q", f.rawCalls())
	}
}

// repoSessions writes sessions.json: one session per profile given, in main's tree (a worktree for odd ones), and one
// session of another repository in profile "elsewhere".
func repoSessions(t *testing.T, f *beckFake, main string, profiles ...string) {
	t.Helper()
	rows := []string{`{"id":"far","title":"far","path":"/nowhere/else","profile":"elsewhere"}`}
	for i, p := range profiles {
		path := main
		if i%2 == 1 {
			path = filepath.Join(main, ".worktrees", "x")
		}
		rows = append(rows, fmt.Sprintf(`{"id":"s%d","title":"t%d","path":%q,"profile":%q}`, i, i, path, p))
	}
	if err := os.WriteFile(filepath.Join(f.dir, "sessions.json"), []byte("["+strings.Join(rows, ",")+"]"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBeckProfileResolution(t *testing.T) {
	cases := []struct {
		name, env string
		current   string // the profile session current answers with; "" fails it
		args      []string
		sessions  []string
		want      string   // the profile every call names; "" means refused
		refusal   []string // words the refusal holds
	}{
		{"AGENTDECK_PROFILE", "work", "", nil, []string{"personal"}, "work", nil},
		{"session current beats a stale AGENTDECK_PROFILE", "work", "moved", nil, []string{"personal"}, "moved", nil},
		{"session current without AGENTDECK_PROFILE", "", "moved", nil, []string{"personal", "work"}, "moved", nil},
		{"the repository's sessions", "", "", nil, []string{"personal", "personal"}, "personal", nil},
		{"--profile wins", "work", "moved", []string{"--profile", "mine"}, []string{"personal"}, "mine", nil},
		{"--profile= wins", "", "", []string{"--profile=mine"}, []string{"personal", "work"}, "mine", nil},
		{"mixed", "", "", nil, []string{"personal", "work"}, "", []string{"personal", "work", "--profile"}},
		{"none", "", "", nil, nil, "", []string{"elsewhere", "--profile", "AGENTDECK_PROFILE"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newBeckFake(t)
			main := beckRepo(t, beckOn)
			repoSessions(t, f, main, c.sessions...)
			t.Setenv("AGENTDECK_PROFILE", c.env)
			if c.current != "" {
				testkit.Write(t, filepath.Join(f.dir, "current.json"), fmt.Sprintf(`{"id":"me-1","profile":%q}`, c.current))
			}
			var out, errb bytes.Buffer
			code := run(append(append([]string{"beck"}, c.args...), main), &out, &errb)
			if c.want != "" {
				if code != 0 {
					t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
				}
				everyCallNames(t, f, c.want)
				return
			}
			if code != 1 || len(f.changes()) != 0 {
				t.Fatalf("exit %d, launches %q: %s%s", code, f.changes(), out.String(), errb.String())
			}
			for _, w := range c.refusal {
				if !strings.Contains(out.String(), w) {
					t.Errorf("refusal %q lacks %q", out.String(), w)
				}
			}
		})
	}
}

// the switch forms act on known sessions in their own profiles: --profile has no meaning there
func TestBeckProfileOnlyForAStart(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	for _, mode := range []string{"--on", "--off", "--settings-only"} {
		var out, errb bytes.Buffer
		if code := run([]string{"beck", mode, "--profile", "x", main}, &out, &errb); code != 64 {
			t.Errorf("%s --profile: exit %d", mode, code)
		}
	}
	// a --profile without a value is a usage error, as a --session or --message-file without one is
	for _, args := range [][]string{{"beck", main, "--profile"}, {"beck", "--profile", "", main}, {"beck", "--profile=", main},
		{"spawn", main, "--message-file", "m", "--profile"}, {"adopt", "--profile", "", "t", "s"}, {"launch", "t", "--harness", "claude", "--profile="}} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 64 || !strings.Contains(errb.String(), "--profile") {
			t.Errorf("%q: exit %d: %s", args, code, errb.String())
		}
	}
}

func TestSpawnNamesTheProfile(t *testing.T) {
	f, main, msg := spawnRepo(t, beckOn)
	repoSessions(t, f, main, "personal")
	t.Setenv("AGENTDECK_PROFILE", "work") // the caller's own profile loses to --profile
	var out, errb bytes.Buffer
	if code := run([]string{"spawn", main, "--message-file", msg, "--profile", "personal"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	everyCallNames(t, f, "personal")
}

// spawn starts another repository's beck in the profile of that repository's sessions, not in the calling beck's own
// profile; the caller's profile is the fallback only when the repository has no session
func TestSpawnTakesTheTargetRepositorysProfile(t *testing.T) {
	for _, c := range []struct {
		name     string
		sessions []string
		want     string
	}{
		{"target sessions", []string{"personal"}, "personal"},
		{"no target session", nil, "caller"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, main, msg := spawnRepo(t, beckOn)
			repoSessions(t, f, main, c.sessions...)
			t.Setenv("AGENTDECK_PROFILE", "stale")
			testkit.Write(t, filepath.Join(f.dir, "current.json"), `{"id":"caller-beck","profile":"caller"}`)
			var out, errb bytes.Buffer
			if code := run([]string{"spawn", main, "--message-file", msg}, &out, &errb); code != 0 {
				t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
			}
			everyCallNames(t, f, c.want)
		})
	}
}

func TestLaunchNamesTheProfile(t *testing.T) {
	for _, c := range []struct{ name, env, flag, want string }{
		{"AGENTDECK_PROFILE", "work", "", "work"},
		{"the repository's sessions", "", "", "personal"},
		{"--profile wins", "work", "mine", "mine"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, main, task := launchRepo(t)
			repoSessions(t, f, main, "personal")
			t.Setenv("AGENTDECK_PROFILE", c.env)
			args := []string{"launch", task, "--harness", "claude"}
			if c.flag != "" {
				args = append(args, "--profile", c.flag)
			}
			var out, errb bytes.Buffer
			if code := run(args, &out, &errb); code != 0 {
				t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
			}
			everyCallNames(t, f, c.want)
		})
	}
}

func TestLaunchRefusesAnUnknownProfile(t *testing.T) {
	f, main, task := launchRepo(t)
	repoSessions(t, f, main, "personal", "work")
	t.Setenv("AGENTDECK_PROFILE", "")
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 ||
		!strings.Contains(errb.String(), "personal") || !strings.Contains(errb.String(), "work") || len(f.changes()) != 0 {
		t.Errorf("exit %d, launches %q: %s%s", code, f.changes(), out.String(), errb.String())
	}
}

// adopt names the resolved profile on its own calls and the target's profile on the calls about the target
func TestAdoptNamesTheProfile(t *testing.T) {
	r := newAdoptRig(t)
	r.session("ad-1", "claude", "personal")
	t.Setenv("FAKE_CURRENT", `{"id":"lead-1","profile":"personal"}`)
	t.Setenv("AGENTDECK_PROFILE", "personal")
	code, out := horde(t, "adopt", "--profile", "personal", r.task, "worker")
	if code != 0 || lastOf(out) != "adopt: ok" {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, line := range strings.Split(strings.TrimSpace(r.log()), "\n") {
		if !strings.HasPrefix(line, "-p personal ") {
			t.Errorf("call without -p personal: %q", line)
		}
	}
}
