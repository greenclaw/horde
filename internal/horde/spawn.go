package horde

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"horde/internal/deck"
	"horde/internal/repo"
)

const spawnUsage = "usage: horde spawn <repo dir> --message-file <file> [--name <part>] [--profile <agent-deck profile>]  (part: [a-z0-9-]+, title <repo>-<part>-dispatcher)"

// beckRepoEnv names the main checkout of the beck a command runs in; the beck's settings set it (beckSettings).
const beckRepoEnv = "HORDE_BECK_REPO"

// runSpawn starts the beck of ANOTHER repository with a first message: what horde beck <repo dir> -- -message-file <file>
// does, through the same code; a beck whose session stopped is woken with the message instead (spawnExisting). A beck runs it outside its sandbox (beckExcluded), and the session it starts is a beck too.
// The target must be a repository whose beck the owner launched before (beckConsented). It takes no agent-deck flags: from a sandboxed beck, a second -c, -cmd, -wrapper or -extra-arg --settings would start an
// unrestricted session. The own-repository check holds because the sandbox exemption matches only a command line that
// starts with horde spawn: a prefix that unsets or overrides HORDE_BECK_REPO runs sandboxed, where agent-deck fails.
func runSpawn(args []string, stdout, stderr io.Writer) int {
	var dir, msg, part, profile string
	for i := 0; i < len(args); i++ {
		if p, next, ok := beckName(args, i); ok {
			if p == "" || part != "" {
				fmt.Fprintln(stderr, spawnUsage)
				return 64
			}
			part, i = p, next
			continue
		}
		switch a := args[i]; {
		case a == "--message-file" && i+1 < len(args):
			i++
			msg = args[i]
		case strings.HasPrefix(a, "--message-file="):
			msg = strings.TrimPrefix(a, "--message-file=")
		case a == "--profile" && i+1 < len(args) && args[i+1] != "" && !strings.HasPrefix(args[i+1], "-"):
			i++
			profile = args[i]
		case strings.HasPrefix(a, "--profile=") && a != "--profile=" && !strings.HasPrefix(a, "--profile=-"):
			profile = strings.TrimPrefix(a, "--profile=")
		case strings.HasPrefix(a, "-") || dir != "":
			fmt.Fprintln(stderr, spawnUsage)
			return 64
		default:
			dir = a
		}
	}
	if dir == "" || msg == "" {
		fmt.Fprintln(stderr, spawnUsage)
		return 64
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stdout, "spawn: refused "+format+"\n", a...)
		return 1
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return fail("%v", err)
	}
	main, err := beckMain(abs)
	if err != nil {
		return fail("%v", err)
	}
	if own := os.Getenv(beckRepoEnv); own != "" && repo.SamePath(own, main) {
		return fail("%s is your own repository (%s): hand the work to an executor with horde launch", main, beckRepoEnv)
	}
	if cwd, err := beckMain("."); err == nil && repo.SamePath(cwd, main) { // run from a tree of that repository
		return fail("%s is your own repository (the current directory): hand the work to an executor with horde launch", main)
	}
	if msg, err = filepath.Abs(msg); err != nil {
		return fail("%v", err)
	}
	switch data, err := os.ReadFile(msg); {
	case err != nil:
		return fail("message file: %v", err)
	case strings.TrimSpace(string(data)) == "":
		return fail("message file %s is empty", msg)
	}
	if err := beckConsented(main); err != nil {
		return fail("%v", err)
	}
	// beckStart hands an existing session of the title to spawnExisting
	return beckStart(main, abs, beckTitle(main, part), profile, true, []string{"-message-file", msg}, false, stdout, stderr, fail)
}

// spawnExisting is horde spawn where the beck's session exists already. A live one is refused (horde tell is the way to
// it); one that is not live is started and gets the message in file. It must be started under this repository's beck
// settings, or it would run unrestricted: its path, tool, extra args and instructions file are checked first, and anything
// else refuses. agent-deck session start keeps them and resumes the conversation, after a stop and after its tmux session
// was killed (probed 2026-12-20, v1.16.46). The message goes through the send queue, whose landed state is the proof: the
// answer of session start --message-file says nothing about it.
func spawnExisting(p beckPlan, found []beckRow, file string, stdout, stderr io.Writer, fail func(string, ...any) int) int {
	if len(found) > 1 {
		return fail("two sessions could be the dispatcher of %s: %s (%s, state %s) and %s (%s, state %s): remove one", p.main,
			found[0].Title, found[0].ID, found[0].Status, found[1].Title, found[1].ID, found[1].Status)
	}
	s := found[0]
	live, err := s.live()
	if err != nil {
		return fail("cannot tell whether session %s is live: %v", s.Title, err)
	}
	if live {
		// "." and not main: outside a session the target's own profile must not pass for the caller's
		if own, err := deck.CallerProfile("", ".", false); err != nil || own != s.profile {
			return fail("session %s is live (state %s) in agent-deck profile %s, which horde tell does not reach from here: the owner must deliver the message", s.Title, s.Status, s.profile)
		}
		return fail("session %s is live (state %s): horde tell %s --message-file %s", s.Title, s.Status, beckQuote(s.Title), beckQuote(file))
	}
	if why := spawnUnrestricted(p, s); why != "" {
		return fail("session %s (%s, state %s) cannot be woken: %s; the owner sets it right with horde dispatcher --on %s, or removes it", s.Title, s.ID, s.Status, why, beckQuote(p.main))
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return fail("message file: %v", err)
	}
	beckWarnLeads(p.main, s.profile, stdout)
	out, err := deck.Run(".", deck.DeckArgs(s.profile, "session", "start", s.ID, "--json")...)
	if err != nil {
		return fail("session %s (%s) did not start, no message was sent: %v", s.Title, s.ID, err)
	}
	if err := beckLog(p.main, "wake", s.ID, s.Title); err != nil {
		fmt.Fprintln(stderr, "horde spawn: log:", err)
	}
	fmt.Fprintf(stdout, "spawn: started session %s (%s) with %s\n", s.Title, s.ID, p.settings)
	// a key of this wake's own: agent-deck replays a key for 7 days, and the same text may be a new order tomorrow
	key := fmt.Sprintf("horde-wake-%s-%d", s.ID, time.Now().UnixNano())
	var st struct{ Status string }
	_ = json.Unmarshal([]byte(out), &st) // the send below is the proof; only a queued start needs this answer
	result, check := "queued: its group is at its session cap, so the message was not sent", ""
	if st.Status != "queued" {
		if id, err := deck.SendQueuedKey(s.session(), string(text), key); err != nil {
			result = "uncertain (agent-deck session send: " + repo.OneLine(err.Error(), 200) + ")"
		} else {
			result = tellSettle(s.profile, id)
			// from another session agent-deck refuses the repeat (its sender tag changes the text), so the state is named too
			check = fmt.Sprintf("; its state: agent-deck -p %s session send-status %s --json", s.profile, id)
		}
	}
	if result == "delivered" {
		fmt.Fprintf(stdout, "spawn: woke %s, message delivered\n", s.Title)
		return 0
	}
	if strings.HasPrefix(result, "failed") {
		key += "-2" // the first key replays the failure
	}
	fmt.Fprintf(stdout, "spawn: the session was started, but the message is not proven delivered: %s; this command repeats it and never sends it twice%s: agent-deck -p %s session send --queue --json --idempotency-key %s --message-file %s %s%s\n",
		result, ownerNote(), s.profile, key, beckQuote(file), s.ID, check)
	return 1
}

// spawnUnrestricted says why a start of s would not run under p's settings and role text, "" when it would. The list row
// holds the extra args and session show the instructions files; no single agent-deck command gives both.
func spawnUnrestricted(p beckPlan, s beckRow) string {
	switch {
	case !repo.SamePath(s.Path, p.main):
		return fmt.Sprintf("it sits in %s, not in the main checkout %s", s.Path, p.main)
	case s.Tool != "claude":
		return "its tool is not claude (tool " + s.Tool + ")"
	case !slices.Equal(s.ExtraArgs, []string{"--settings", p.settings}):
		return fmt.Sprintf("its extra args are %q, not --settings %s", s.ExtraArgs, p.settings)
	}
	out, err := deck.Run(".", deck.DeckArgs(s.profile, "session", "show", s.ID, "--json")...)
	var show struct {
		ID           string `json:"id"`
		Instructions []struct {
			Path string `json:"path"`
		} `json:"instructions_files"`
	}
	if err == nil {
		err = json.Unmarshal([]byte(out), &show)
	}
	if err != nil || show.ID != s.ID {
		return fmt.Sprintf("agent-deck session show gave no readable answer for it (id %q, error %v)", show.ID, err)
	}
	if len(show.Instructions) != 1 || show.Instructions[0].Path != p.role {
		return fmt.Sprintf("its instructions files are %+v, not the one instructions file %s", show.Instructions, p.role)
	}
	return ""
}

// beckConsented is nil when the owner launched a beck in main or switched one on there before: a "launch" or "on" row for
// main in <data dir>/beck/log.jsonl. Only horde outside a beck's sandbox writes that file (the beck settings deny it), and
// spawn writes its own launch row only after this check, so a repository a beck made itself (git init plus a profile saying
// Beck: on) never passes: its profile is the beck's word, not the owner's.
func beckConsented(main string) error {
	data, err := repo.DataDir()
	if err != nil {
		return err
	}
	path := filepath.Join(data, "beck", "log.jsonl")
	f, err := os.Open(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			var row struct{ Repo, Event string }
			if json.Unmarshal(sc.Bytes(), &row) == nil && (row.Event == "launch" || row.Event == "on") && row.Repo == main {
				return nil
			}
		}
		if err := sc.Err(); err != nil {
			return fmt.Errorf("%s: %v", path, err)
		}
	}
	return fmt.Errorf("the owner never launched a dispatcher in %s (no launch or on row in %s): the owner starts its first dispatcher with horde dispatcher %s", main, path, main)
}
