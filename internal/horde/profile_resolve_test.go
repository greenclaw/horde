package horde

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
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

// everyCallNames fails unless every logged agent-deck call starts with -p profile, and some call is a launch. Only the
// resolver's own calls, made before the first call that names the profile, may name another profile: session current
// and list --json -all with -p <an existing profile>, and profile list --json without -p.
func everyCallNames(t *testing.T, f *beckFake, profile string) {
	t.Helper()
	launched, resolved := false, false
	for _, c := range f.rawCalls() {
		tail := c
		if len(c) > 1 && c[0] == "-p" {
			tail = c[2:]
		}
		j := strings.Join(tail, " ")
		resolved = resolved || len(c) > 1 && c[0] == "-p" && c[1] == profile && j != "session current --json" && j != "list --json -all"
		// after the resolution only the other-coordinator warning's deck read (deck.ReadDeck: profile list, then list --json -all
		// through agent-deck's default profile, the fake's "default") may name another profile
		if resolved && j == "list --json -all" && len(c) > 1 && c[1] == "default" || resolved && strings.Join(c, " ") == "profile list --json" {
			continue
		}
		if !resolved && (j == "list --json -all" && len(c) > len(tail) || strings.Join(c, " ") == "profile list --json" || j == "session current --json" && len(c) > len(tail)) {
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
		{"beck", "--profile", "--settings-only", main}, {"beck", "--profile=-x", main}, {"spawn", main, "--profile", "--name", "x"},
		{"adopt", "--profile", "--x", "t", "s"}, {"launch", "t", "--harness", "claude", "--profile", "--model"},
		{"spawn", main, "--message-file", "m", "--profile"}, {"adopt", "--profile", "", "t", "s"}, {"launch", "t", "--harness", "claude", "--profile="}} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 64 || !strings.Contains(errb.String(), "--profile") {
			t.Errorf("%q: exit %d: %s", args, code, errb.String())
		}
	}
}

// a profile from AGENTDECK_PROFILE, the session current answer or the repository's sessions that agent-deck does not
// hold is refused like a --profile typo, and no call ever names it (Lead note 2, owner 2026-12-13)
func TestBeckRefusesAProfileThatDoesNotExist(t *testing.T) {
	for _, c := range []struct{ name, env, current, session string }{
		{"AGENTDECK_PROFILE", "ghost", "", "personal"},
		{"session current", "personal", "ghost", "personal"},
		{"the repository's sessions", "", "", "ghost"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newBeckFake(t)
			main := beckRepo(t, beckOn)
			repoSessions(t, f, main, c.session)
			t.Setenv("AGENTDECK_PROFILE", c.env)
			if c.current != "" {
				testkit.Write(t, filepath.Join(f.dir, "current.json"), fmt.Sprintf(`{"id":"me-1","profile":%q}`, c.current))
			}
			var out, errb bytes.Buffer
			if code := run([]string{"beck", main}, &out, &errb); code != 1 || !strings.Contains(out.String(), "agent-deck profile ghost does not exist (existing: default, personal") {
				t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
			}
			for _, call := range f.rawCalls() {
				if slices.Contains(call, "ghost") {
					t.Errorf("a call named ghost: %q", call)
				}
			}
			// nor did any call get it through AGENTDECK_PROFILE, which agent-deck reads when -p is absent
			envlog, _ := os.ReadFile(filepath.Join(f.dir, "envlog"))
			for _, line := range strings.Split(strings.TrimSpace(string(envlog)), "\n") {
				if strings.HasPrefix(line, "ghost ") {
					t.Errorf("a call saw AGENTDECK_PROFILE=ghost: %q", line)
				}
			}
		})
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

// spawn starts another repository's beck in the profile of that repository's sessions, not in AGENTDECK_PROFILE; the calling
// session's profile is the fallback only when the repository has no session (another one refuses: TestSpawnRefusesAcrossProfiles)
func TestSpawnTakesTheTargetRepositorysProfile(t *testing.T) {
	for _, c := range []struct {
		name     string
		sessions []string
		current  string // the calling session, "" outside one
		want     string
	}{
		{"target sessions", []string{"personal"}, "", "personal"},
		{"target sessions, the caller's profile", []string{"caller"}, `{"id":"caller-beck","profile":"caller"}`, "caller"},
		{"no target session", nil, `{"id":"caller-beck","profile":"caller"}`, "caller"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, main, msg := spawnRepo(t, beckOn)
			repoSessions(t, f, main, c.sessions...)
			t.Setenv("AGENTDECK_PROFILE", "stale")
			if c.current != "" {
				testkit.Write(t, filepath.Join(f.dir, "current.json"), c.current)
			}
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
			if err := os.Remove(filepath.Join(f.dir, "current.json")); err != nil { // outside a session: NOT_FOUND
				t.Fatal(err)
			}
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
	if err := os.Remove(filepath.Join(f.dir, "current.json")); err != nil {
		t.Fatal(err)
	}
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
		if line != "profile list --json" && !strings.HasPrefix(line, "-p personal ") { // the check of the --profile value
			t.Errorf("call without -p personal: %q", line)
		}
	}
}

// adopt never crosses profiles (ADOPT-1: cross-profile parents do not work): a target outside the lead's profile is
// refused, and so is a --profile other than the lead's, before any session changes
func TestAdoptStaysInTheLeadsProfile(t *testing.T) {
	r := newAdoptRig(t)
	r.session("ad-1", "claude", "work")
	t.Setenv("FAKE_CURRENT", `{"id":"lead-1","profile":"personal"}`)
	t.Setenv("AGENTDECK_PROFILE", "personal")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"adopt", r.task, "worker"}, "in another agent-deck profile (work, not the lead's personal): cross-profile parents do not work"},
		{[]string{"adopt", "--profile", "work", r.task, "worker"}, "--profile work is not the lead's agent-deck profile personal"},
	} {
		if code, out := horde(t, c.args...); code != 1 || !strings.Contains(out, c.want) || strings.Contains(out, "pass --profile") {
			t.Errorf("%q: exit %d:\n%s", c.args, code, out)
		}
		r.untouched()
	}
}

// a session current that fails for any reason but NOT_FOUND, or answers without a profile, refuses: falling back to
// AGENTDECK_PROFILE there would launch in the stale profile of a moved group's session
func TestBeckRefusesAnUnreadableSessionCurrent(t *testing.T) {
	for _, c := range []struct{ name, current, broken string }{
		{"failed", "", "1"},
		{"no profile", `{"id":"me-1"}`, ""},
		{"not JSON", "oops", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newBeckFake(t)
			main := beckRepo(t, beckOn)
			repoSessions(t, f, main, "personal")
			t.Setenv("FAKE_CURRENT_BROKEN", c.broken)
			if c.current != "" {
				testkit.Write(t, filepath.Join(f.dir, "current.json"), c.current)
			}
			var out, errb bytes.Buffer
			if code := run([]string{"beck", main}, &out, &errb); code != 1 || !strings.Contains(out.String(), "pass --profile") || len(f.changes()) != 0 {
				t.Errorf("exit %d, launches %q: %s%s", code, f.changes(), out.String(), errb.String())
			}
		})
	}
}

// a --profile agent-deck does not know is refused before any call names it (agent-deck would create it; Lead note 2)
func TestBeckRefusesAnUnknownProfileFlag(t *testing.T) {
	f := newBeckFake(t)
	main := beckRepo(t, beckOn)
	var out, errb bytes.Buffer
	if code := run([]string{"beck", "--profile", "persnal", main}, &out, &errb); code != 1 ||
		!strings.Contains(out.String(), "agent-deck profile persnal does not exist (existing: default, personal, work, mine, moved, caller)") {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	for _, c := range f.rawCalls() {
		if c[0] == "-p" {
			t.Errorf("a call named a profile: %q", c)
		}
	}
}
