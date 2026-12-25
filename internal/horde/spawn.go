package horde

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
)

const spawnUsage = "usage: horde spawn <repo dir> --message-file <file> [--name <part>] [--profile <agent-deck profile>]  (part: [a-z0-9-]+, title <repo>-<part>-dispatcher)\n       horde spawn <repo dir> --session <title> --message-file <file under .horde/>  start a stopped session that is no dispatcher again and give it the message\n       --restart with either form: a live session restarts first, when it is idle, and a dispatcher takes its settings made anew"

// beckRepoEnv names the main checkout of the beck a command runs in; the beck's settings set it (beckSettings).
const beckRepoEnv = "HORDE_BECK_REPO"

// runSpawn starts the beck of ANOTHER repository with a first message: what horde beck <repo dir> -- -message-file <file>
// does, through the same code; a beck whose session stopped is woken with the message instead, and with --restart a live
// idle one restarts under its settings made anew (spawnExisting). A beck runs it outside its sandbox (beckExcluded), and the session it starts is a beck too.
// The target must be a repository whose beck the owner launched before (beckConsented). It takes no agent-deck flags: from a sandboxed beck, a second -c, -cmd, -wrapper or -extra-arg --settings would start an
// unrestricted session. The own-repository check holds because the sandbox exemption matches only a command line that
// starts with horde spawn: a prefix that unsets or overrides HORDE_BECK_REPO runs sandboxed, where agent-deck fails.
func runSpawn(args []string, stdout, stderr io.Writer) int {
	var dir, msg, part, profile, session string
	restart := false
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
		case a == "--session" && i+1 < len(args) && args[i+1] != "" && session == "":
			i++
			session = args[i]
		case strings.HasPrefix(a, "--session=") && a != "--session=" && session == "":
			session = strings.TrimPrefix(a, "--session=")
		case a == "--profile" && i+1 < len(args) && args[i+1] != "" && !strings.HasPrefix(args[i+1], "-"):
			i++
			profile = args[i]
		case strings.HasPrefix(a, "--profile=") && a != "--profile=" && !strings.HasPrefix(a, "--profile=-"):
			profile = strings.TrimPrefix(a, "--profile=")
		case a == "--restart":
			restart = true
		case strings.HasPrefix(a, "-") || dir != "":
			fmt.Fprintln(stderr, spawnUsage)
			return 64
		default:
			dir = a
		}
	}
	if dir == "" || msg == "" || session != "" && (part != "" || profile != "") {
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
	if why := spawnOwn(main); why != "" {
		return fail("%s is your own repository (%s): hand the work to an executor with horde launch", main, why)
	}
	if session != "" {
		return spawnSession(main, session, msg, restart, stdout, stderr, fail)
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
	return beckStart(main, abs, beckTitle(main, part), profile, true, restart, []string{"-message-file", msg}, false, stdout, stderr, fail)
}

// spawnOwn says by what main is the caller's own repository, "" when it is another one.
func spawnOwn(main string) string {
	if own := os.Getenv(beckRepoEnv); own != "" && repo.SamePath(own, main) {
		return beckRepoEnv
	}
	if cwd, err := beckMain("."); err == nil && repo.SamePath(cwd, main) { // run from a tree of that repository
		return "the current directory"
	}
	return ""
}

// spawnSession is horde spawn --session: it starts the stopped session of main titled title, no dispatcher and no task
// executor, and gives it the message in file with horde tell's first line. agent-deck session start keeps the session's
// settings and conversation (probed 2026-12-22, v1.16.46: conversation, model, effort, wrapper, extra args and a worktree
// path; the queued message landed). Only sessions of the caller's own agent-deck profile are looked at, and no refusal
// names where another one sits. A live one is restarted first with restart, else refused.
func spawnSession(main, title, file string, restart bool, stdout, stderr io.Writer, fail func(string, ...any) int) int {
	if c, _, err := beckConsent(main); err != nil {
		return fail("%v", err)
	} else if c.scope == "" {
		return fail("the owner has not allowed starting sessions in %s: horde allow --sessions-only %s asks", main, beckQuote(main))
	}
	if isBeckTitle(main, title) {
		return fail("%s is a dispatcher title: horde spawn %s --message-file %s, without --session", title, beckQuote(main), beckQuote(file))
	}
	own, err := beckMain(".")
	if err != nil {
		return fail("not in a repository: %v", err)
	}
	text, err := repo.ReadCheckedFile(own, file, "--message-file")
	if err != nil {
		return fail("%v", err)
	}
	if strings.TrimSpace(text) == "" {
		return fail("message file %s is empty", file)
	}
	profile, me, rows, err := callingSession(stderr)
	if err != nil {
		return fail("%v", err)
	}
	rows = slices.DeleteFunc(rows, func(r tellRow) bool { return r.Title != title })
	switch {
	case len(rows) == 0:
		return fail("no session titled %q in this session's agent-deck profile", title)
	case len(rows) > 1:
		return fail("%d sessions titled %q in this session's agent-deck profile", len(rows), title)
	}
	t := rows[0]
	fi, err := os.Stat(t.Path)
	if at, _ := repo.MainCheckout(repo.RealPath(t.Path)); err != nil || !fi.IsDir() || at == "" || !repo.SamePath(at, main) {
		return fail("session %s does not sit in %s or a worktree of it, or its directory is gone", title, main)
	}
	if t.Tool != "claude" {
		return fail("session %s is not claude (tool %s)", title, t.Tool)
	}
	if why, err := tellExecutor(t, main); err != nil {
		return fail("cannot rule out that %s is a task executor: a registered repository's task list or worktrees could not be read", title)
	} else if why != "" {
		return fail("session %s is a task executor (%s): its lead messages it with horde send", title, why)
	}
	s := beckRow{ID: t.ID, Title: t.Title, Path: t.Path, Tool: t.Tool, Status: t.Status, profile: profile}
	live, err := s.live()
	if err != nil {
		return fail("cannot tell whether session %s is live: %v", title, err)
	}
	if live && !restart {
		return fail("session %s is live (state %s): horde tell %s --message-file %s, or add --restart to this command to restart it first%s", title, t.Status, beckQuote(title), beckQuote(file), spawnWoke(s))
	}
	if live {
		if why := spawnBusy(s, me); why != "" {
			return fail("%s", why)
		}
	}
	return spawnWake(main, s, live, tellPlan{caller: me, text: text}.signed(), "", "its own settings and conversation", stdout, stderr, fail)
}

// spawnBusy says why the live session s may not be restarted now (the calling session itself, an open menu, or a running
// session), "" when agent-deck may try: its last word is restart --if-idle, which looks again under its send lock. me is
// the calling session, empty outside one.
func spawnBusy(s beckRow, me tellRow) string {
	if s.ID == me.ID {
		return fmt.Sprintf("session %s is the calling session itself: another session or the owner restarts it", s.Title)
	}
	rows, err := beckRows(s.profile)
	if err != nil {
		return err.Error()
	}
	i := slices.IndexFunc(rows, func(r beckRow) bool { return r.ID == s.ID })
	switch {
	case i < 0:
		return fmt.Sprintf("session %s (%s) is gone", s.Title, s.ID)
	case rows[i].Substate == "interactive-menu":
		return fmt.Sprintf("session %s has an open menu, which a restart would drop: once it is answered, run this again", s.Title)
	case rows[i].Status == "running":
		return fmt.Sprintf("session %s is running, a restart would lose its turn: run this again once it is idle%s", s.Title, spawnWoke(s))
	}
	return ""
}

// spawnWoke warns that horde spawn woke or restarted s a moment ago: horde tell has a key of its own, so the same order would arrive twice.
func spawnWoke(s beckRow) string {
	at := spawnWokeAt(s.ID)
	if at == "" {
		return ""
	}
	return fmt.Sprintf("; horde spawn woke it at %s, so this order may have reached it already: read agent-deck -p %s session output %s first", at, s.profile, s.ID)
}

// spawnExisting is horde spawn where the beck's session exists already. Two matching sessions are refused. A live one is
// refused without restart (naming horde tell, --profile when crossing, or the owner outside a session of its profile,
// plus a spawnWoke hint within 30 minutes), or with restart restarted, for which the checks below hold too; one that is
// not live is started and gets the message in file. It must be started under this repository's beck settings, or it would
// run unrestricted: its path, tool, extra args and instructions file are checked first, and anything else refuses.
// agent-deck session start keeps them and resumes the conversation, after a stop and after its tmux session was killed
// (probed 2026-12-20, v1.16.46). The message goes through the send queue, whose landed state is the proof: the answer of
// session start --message-file says nothing about it.
// crossing: the calling session is in another agent-deck profile than s, so nothing is started and nothing sent.
func spawnExisting(p beckPlan, found []beckRow, file string, crossing, restart bool, stdout, stderr io.Writer, fail func(string, ...any) int) int {
	if len(found) > 1 {
		return fail("two sessions could be the dispatcher of %s: %s (%s, state %s) and %s (%s, state %s): remove one", p.main,
			found[0].Title, found[0].ID, found[0].Status, found[1].Title, found[1].ID, found[1].Status)
	}
	s := found[0]
	live, err := s.live()
	if err != nil {
		return fail("cannot tell whether session %s is live: %v", s.Title, err)
	}
	if live && (!restart || crossing) {
		woke := spawnWoke(s)
		if crossing && restart {
			return fail("session %s is live in agent-deck profile %s, another one than this session's: the owner restarts it with horde dispatcher --on %s", s.Title, s.profile, beckQuote(p.main))
		}
		if crossing {
			return fail("session %s is live (state %s) in agent-deck profile %s, another one than this session's: %s%s", s.Title, s.Status, s.profile, crossTell(s.Title, s.profile, file), woke)
		}
		// "." and not main: outside a session the target's own profile must not pass for the caller's
		if own, err := deck.CallerProfile("", ".", false, io.Discard); err != nil || own != s.profile {
			return fail("session %s is live (state %s) in agent-deck profile %s, which horde tell does not reach from here: the owner must deliver the message%s", s.Title, s.Status, s.profile, woke)
		}
		return fail("session %s is live (state %s): horde tell %s --message-file %s, or add --restart to this command to restart it first%s", s.Title, s.Status, beckQuote(s.Title), beckQuote(file), woke)
	}
	if crossing {
		return spawnCrossing(s.Title, s.profile, file, fail)
	}
	if live {
		_, me, err := askingSession(stderr)
		if err != nil {
			return fail("%v", err)
		}
		if why := spawnBusy(s, me); why != "" {
			return fail("%s", why)
		}
	}
	if why := spawnUnrestricted(p, s); why != "" {
		return fail("session %s (%s, state %s) cannot be %s: %s; the owner sets it right with horde dispatcher --on %s, or removes it", s.Title, s.ID, s.Status, map[bool]string{false: "woken", true: "restarted"}[live], why, beckQuote(p.main))
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return fail("message file: %v", err)
	}
	beckWarnLeads(p.main, s.profile, stdout)
	return spawnWake(p.main, s, live, string(text), file, p.settings, stdout, stderr, fail)
}

// spawnWake starts s, a session of main that is not live, or restarts a live one (--if-idle, never --force), and sends
// it text with a fresh idempotency key. file holds exactly text, "" when no file does; with says what the session runs
// with. When agent-deck gets another text than file holds (deck.QueuedText), the repeat command names a copy of it under
// <data dir>/beck/<key>.txt (removed on delivery or a failed/skipped restart). It prints the repeat command before
// waiting and exits 0 only on delivered; queued starts (nothing sent), skips, and unsettled sends exit 1.
func spawnWake(main string, s beckRow, live bool, text, file, with string, stdout, stderr io.Writer, fail func(string, ...any) int) int {
	// a key of this wake's own: agent-deck replays a key for 7 days, and the same text may be a new order tomorrow
	key := fmt.Sprintf("horde-wake-%s-%d", s.ID, time.Now().UnixNano())
	repeatFile := file
	sess := s.session()
	sess.Tool = s.Tool
	queued := deck.QueuedText(sess, text) // once: the file and the send must hold the same text
	if queued != text || file == "" {
		data, err := repo.DataDir()
		if err == nil {
			dir := filepath.Join(data, "beck")
			if err = os.MkdirAll(dir, 0o700); err == nil {
				repeatFile = filepath.Join(dir, key+".txt")
				err = os.WriteFile(repeatFile, []byte(queued), 0o600)
			}
		}
		if err != nil {
			return fail("cannot write the wake message for a repeat: %v", err)
		}
	}
	verb, event, args := "started", "wake", []string{"session", "start", s.ID, "--json"}
	if live { // --if-idle looks again under agent-deck's send lock; never --force
		verb, event, args = "restarted", "restart", []string{"session", "restart", "--if-idle", "--json", s.ID}
	}
	out, err := deck.Run(".", deck.DeckArgs(s.profile, args...)...)
	why := "" // no restart
	if live {
		why = restartSkipped(out, err)
	}
	if (err != nil || why != "") && repeatFile != file {
		_ = os.Remove(repeatFile)
	}
	if why != "" {
		if isBeckTitle(main, s.Title) {
			why += "; its new settings count from its next start"
		}
		return fail("session %s (%s): no message was sent: %s%s", s.Title, s.ID, why, spawnWoke(s))
	}
	if err != nil {
		return fail("session %s (%s) did not start, no message was sent: %v; if its tmux session still runs, the owner decides on agent-deck -p %s session restart %s", s.Title, s.ID, err, s.profile, s.ID)
	}
	if err := beckLog(main, event, s.ID, s.Title); err != nil {
		fmt.Fprintln(stderr, "horde spawn: log:", err)
	}
	repeat := func() string {
		sender := "" // agent-deck's sender row is part of the text its key check compares: the same one from any terminal
		if id := os.Getenv("AGENTDECK_INSTANCE_ID"); id != "" {
			sender = "AGENTDECK_INSTANCE_ID=" + beckQuote(id) + " "
		}
		return fmt.Sprintf("%sagent-deck -p %s session send --queue --json --idempotency-key %s --message-file %s %s", sender, s.profile, key, beckQuote(repeatFile), s.ID)
	}
	var st struct{ Status string }
	_ = json.Unmarshal([]byte(out), &st) // the send below is the proof; only a queued start needs this answer
	if st.Status == "queued" {
		fmt.Fprintf(stdout, "spawn: session %s (%s) is queued to start: its group is at its session cap; the message was not sent and is not proven delivered; once the session runs, this command sends it, never twice%s: %s\n",
			s.Title, s.ID, ownerNote(), repeat())
		return 1
	}
	fmt.Fprintf(stdout, "spawn: %s session %s (%s) with %s\n", verb, s.Title, s.ID, with)
	// before the wait: a caller killed in it still has the key
	fmt.Fprintf(stdout, "spawn: sending the message, its result follows; only if no result line comes, repeat it with this command (horde tell would send it twice)%s: %s\n", ownerNote(), repeat())
	// one bound for the send and its status checks, as in runTell: each call may run up to repo.DoneTimeout
	done := make(chan [2]string, 1)
	go func() {
		id, err := deck.SendQueuedText(sess, queued, key)
		if err != nil {
			done <- [2]string{"uncertain (agent-deck session send: " + repo.OneLine(err.Error(), 200) + ")"}
			return
		}
		// agent-deck may refuse a repeat (its key check compares the text, sender row included), so the state is named too
		done <- [2]string{tellSettle(s.profile, id, tellWait), fmt.Sprintf("; its state: agent-deck -p %s session send-status %s --json", s.profile, id)}
	}()
	var result [2]string
	select {
	case result = <-done:
	case <-time.After(tellWait + 5*time.Second):
		result[0] = "uncertain (agent-deck did not answer in time)"
	}
	if result[0] == "delivered" {
		if repeatFile != file {
			_ = os.Remove(repeatFile)
		}
		fmt.Fprintf(stdout, "spawn: %s %s, message delivered\n", map[bool]string{false: "woke", true: "restarted"}[live], s.Title)
		return 0
	}
	if strings.HasPrefix(result[0], "failed") {
		key += "-2" // the first key replays the failure
	}
	fmt.Fprintf(stdout, "spawn: the session was %s, but the message is not proven delivered: %s; this command repeats it and never sends it twice%s: %s%s\n",
		verb, result[0], ownerNote(), repeat(), result[1])
	return 1
}

// restartSkipped says why agent-deck did not restart, "" when it did. A skipped restart exits 0 with "skipped": true
// (probed 2026-12-22, v1.16.46: a running session, and any session started under a minute before).
func restartSkipped(out string, err error) string {
	var st struct {
		Success, Skipped bool
		Reason           string
	}
	jerr := json.Unmarshal([]byte(out), &st)
	reason, _, _ := strings.Cut(st.Reason, "; use --force") // agent-deck's hint past the check
	switch {
	case err != nil:
		return "it did not restart: " + repo.OneLine(err.Error(), 200)
	case jerr == nil && st.Skipped:
		return "agent-deck skipped the restart: " + reason
	case jerr != nil || !st.Success:
		return fmt.Sprintf("agent-deck gave no clear answer whether it restarted (%q)", repo.FirstRunes(out, 200))
	}
	return ""
}

// spawnCrossing refuses a spawn whose dispatcher, not running, belongs to another agent-deck profile than the calling
// session: the launch and the printed repeat command would send the caller's file raw, past the checks of borderRefusal.
func spawnCrossing(title, profile, file string, fail func(string, ...any) int) int {
	return fail("%s is not running and belongs to agent-deck profile %s, another one than this session's: the owner starts it with horde dispatcher, then: %s", title, profile, crossTell(title, profile, file))
}

// crossTell is the command that takes a message to session title of another profile.
func crossTell(title, profile, file string) string {
	return fmt.Sprintf("horde tell %s --profile %s --message-file %s", beckQuote(title), beckQuote(profile), beckQuote(file))
}

// spawnWokeAt is when horde spawn last woke or restarted session id, "" when that was over 30 minutes ago (agent-deck's deadline for a
// queued send: past it the message has landed or failed) or never.
func spawnWokeAt(id string) string {
	data, err := repo.DataDir()
	if err != nil {
		return ""
	}
	log, _ := os.ReadFile(filepath.Join(data, "beck", "log.jsonl")) // beckConsented has just read it
	at := ""
	for _, l := range strings.Split(string(log), "\n") {
		var row struct{ Time, Event, Session string }
		if json.Unmarshal([]byte(l), &row) != nil || row.Event != "wake" && row.Event != "restart" || row.Session != id {
			continue
		}
		if t, err := time.Parse(time.RFC3339, row.Time); err == nil && time.Since(t) < 30*time.Minute {
			at = row.Time
		}
	}
	return at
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
	files, err := s.instructions()
	if err != nil {
		return err.Error()
	}
	if !slices.Equal(files, []string{p.role}) {
		return fmt.Sprintf("its instructions files are %q, not the one instructions file %s", files, p.role)
	}
	return ""
}

// instructions are the paths of the session's instructions files.
func (r beckRow) instructions() ([]string, error) {
	out, err := deck.Run(".", deck.DeckArgs(r.profile, "session", "show", r.ID, "--json")...)
	var show struct {
		ID           string `json:"id"`
		Instructions []struct {
			Path string `json:"path"`
		} `json:"instructions_files"`
	}
	if err == nil {
		err = json.Unmarshal([]byte(out), &show)
	}
	if err != nil || show.ID != r.ID {
		return nil, fmt.Errorf("agent-deck session show gave no readable answer for it (id %q, error %v)", show.ID, err)
	}
	var files []string
	for _, f := range show.Instructions {
		files = append(files, f.Path)
	}
	return files, nil
}

// beckConsented is nil when the owner's consent for dispatchers in main counts now (beckConsent). Only horde outside a
// beck's sandbox writes its rows (the beck settings deny it), and spawn writes its own launch row only after this check, so
// a repository a beck made itself (git init plus a profile saying Dispatcher: on) never passes: its profile is the beck's
// word, not the owner's.
func beckConsented(main string) error {
	c, path, err := beckConsent(main)
	ask := fmt.Sprintf("the owner starts a dispatcher with horde dispatcher %s, or says yes to horde allow %s", beckQuote(main), beckQuote(main))
	switch {
	case err != nil:
		return err
	case c.scope == "dispatcher":
		return nil
	case c.scope != "":
		return fmt.Errorf("the owner allowed only stopped sessions in %s (horde spawn --session), no dispatcher: %s", main, ask)
	case c.revoked:
		return fmt.Errorf("the consent for %s was revoked: %s", main, ask)
	}
	return fmt.Errorf("the owner never launched a dispatcher in %s (no launch, on or allow row in %s): %s", main, path, ask)
}
