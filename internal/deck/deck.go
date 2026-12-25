// Package deck talks to agent-deck and tmux and finds a task's worktree and executor session.
package deck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

// Deck is one reading of agent-deck: every session of every profile, and each profile's statuses once asked for.
type Deck struct {
	All      []DeckSession
	Profiles map[string]DeckProfile
	// Reread: Live asks again about a live "error" status (SettleError) before believing it. ReadDeck sets it; horde
	// watch builds its own Deck without it, so its loop never waits: its next tick is the second reading.
	Reread bool
	// ErrorStands, when set (horde watch, which never waits), is told every live status it reads and answers whether an
	// "error" is to be believed: without it one is, once the rereads are spent.
	ErrorStands func(id string, isError bool) bool
}

type DeckProfile struct {
	Rows  map[string]DeckRow
	Err   error
	stood map[string]bool // in error in every reading of a spent reread: several such sessions cost one wait per profile
}

// DeckRow is one row of a profile's `agent-deck list --json`. status_source says how fresh status is: "live" was just
// refreshed, "cached" is the stored value, "stale" is the last observation because the pane capture timed out.
type DeckRow struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	StatusSource string `json:"status_source"`
	TmuxSession  string `json:"tmux_session"`
}

// LiveError is a row that says "error" as of now. One such reading is not believed: nested claude runs that inherited
// AGENTDECK_INSTANCE_ID wrote their end under the executor's id (2026-12-22).
func (r DeckRow) LiveError() bool { return r.StatusSource == "live" && r.Status == "error" }

// ErrorRereadWait is the pause before each new reading of a session in error; tests set it to zero.
var ErrorRereadWait = 3 * time.Second

const errorRereads = 3

// ErrorStatus is a row that says "error", however old the reading.
func (r DeckRow) ErrorStatus() bool { return r.Status == "error" }

// SettleError is row, or, while it is a live error, the first of up to errorRereads new readings whose status is not
// "error". A failed reading is no answer, and neither is a stored "error": both leave row as it was.
func SettleError[R interface {
	LiveError() bool
	ErrorStatus() bool
}](row R, read func() (R, error)) R {
	for i := 0; i < errorRereads && row.LiveError(); i++ {
		time.Sleep(ErrorRereadWait)
		if next, err := read(); err == nil && (next.LiveError() || !next.ErrorStatus()) {
			row = next
		}
	}
	return row
}

// CheckOwnRow refuses an answer of one profile's `list --json` (ids are its rows) that does not show the calling session
// although the session is of that profile. In a sandbox agent-deck prints [] and exits 0 (2026-12-22), which must not
// read as "no sessions". Without AGENTDECK_INSTANCE_ID nothing is checked.
func CheckOwnRow(profile string, ids []string) error {
	self := os.Getenv("AGENTDECK_INSTANCE_ID")
	if self == "" || slices.Contains(ids, self) {
		return nil
	}
	var all []DeckSession
	if err := ListAll(&all); err != nil { // refuses by itself when nothing shows the caller
		return err
	}
	if slices.ContainsFunc(all, func(s DeckSession) bool { return s.ID == self && s.Profile == profile }) {
		return selfNotListed(self)
	}
	return nil
}

func selfNotListed(self string) error {
	return fmt.Errorf("agent-deck list does not show this session itself (%s): a sandboxed command cannot read agent-deck, so run the horde command alone on its line, without a pipe, ; or a variable; only if it says this from there too was the session removed (then, for a cleanup from it: env -u AGENTDECK_INSTANCE_ID horde done <task dir>)", self)
}

func ReadDeck() (*Deck, error) {
	d := &Deck{Profiles: map[string]DeckProfile{}, Reread: true}
	if err := ListAll(&d.All); err != nil {
		return nil, err
	}
	return d, nil
}

// ListAll reads `agent-deck list --json -all` into v: every session of every profile, each row naming its own profile
// (probed 2026-12-13: the listing is the same whichever profile -p names). The call names agent-deck's default profile, or
// the first one profile list names, and runs without AGENTDECK_PROFILE, so no unchecked name reaches agent-deck.
// A row without a profile is in agent-deck's default one (its default_profile), which ListAll writes into it, so every
// later call about that session names it.
func ListAll(v any) error {
	p, def, err := listProfile()
	if err != nil {
		return fmt.Errorf("agent-deck list --json -all: %w", err)
	}
	out, err := Run(".", "-p", p, "list", "--json", "-all")
	if err != nil {
		return err
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return fmt.Errorf("agent-deck list --json -all: %w", err)
	}
	if self := os.Getenv("AGENTDECK_INSTANCE_ID"); self != "" && !slices.ContainsFunc(rows, func(r map[string]any) bool { return r["id"] == self }) {
		return selfNotListed(self)
	}
	for _, r := range rows {
		if s, _ := r["profile"].(string); s == "" {
			if def == "" {
				return fmt.Errorf("agent-deck list --json -all: session %v names no profile and agent-deck names no default profile", r["id"])
			}
			r["profile"] = def
		}
	}
	filled, err := json.Marshal(rows)
	if err == nil {
		err = json.Unmarshal(filled, v)
	}
	if err != nil {
		return fmt.Errorf("agent-deck list --json -all: %w", err)
	}
	return nil
}

// listProfile is the existing profile a call that only needs one names: agent-deck's default_profile when profile list
// names it, else the first listed; def is the default_profile as listed ("" when profile list names none it lists).
func listProfile() (p, def string, err error) {
	names, def, err := profiles()
	if err != nil {
		return "", "", err
	}
	if !slices.Contains(names, def) {
		def = ""
	}
	switch {
	case def != "":
		return def, def, nil
	case len(names) > 0:
		return names[0], "", nil
	}
	return "", "", errors.New("agent-deck profile list names no profile")
}

// Run calls agent-deck with args, which must start with -p <profile>, without AGENTDECK_PROFILE in its environment:
// every horde call names its profile (owner's rule 2026-12-13), and agent-deck reads the variable when -p is absent.
func Run(dir string, args ...string) (string, error) {
	if len(args) < 2 || args[0] != "-p" || args[1] == "" {
		return "", fmt.Errorf("agent-deck %s: refused, the call names no profile", strings.Join(args, " "))
	}
	return repo.DoneRunEnv(unprofiledEnv(), dir, "agent-deck", args...)
}

// Env is the environment of an agent-deck process started by hand (exec.Cmd), as Run starts it.
func Env() []string { return unprofiledEnv() }

// CallerProfile is the agent-deck profile a horde command acts in, named on every call it makes with -p (owner's rule
// 2026-12-13: never agent-deck's default by silence): flag (a --profile value), else the profile agent-deck's database
// gives the calling session (session current --json), else AGENTDECK_PROFILE, else the one profile of the sessions in main,
// a tree under it or a worktree of it elsewhere (agent-deck list --json -all), else, with no session there, the only profile agent-deck lists, named
// in one line on stderr. Several such profiles, or none, is an error naming them, or the listed
// profiles, and --profile. AGENTDECK_PROFILE comes after session current: a live session of a group moved to another
// profile keeps the old value until it restarts (2026-12-05). With foreign (horde spawn: main is another repository) the
// repository's sessions come before the caller's own profile, which is only the fallback when main has no session.
// Whatever the source, a profile agent-deck does not hold is refused before any call names it: agent-deck creates every
// profile -p names that it does not know (probed 2026-12-13), and profiles are created only by the owner (2026-12-13).
func CallerProfile(flag, main string, foreign bool, stderr io.Writer) (string, error) {
	p, err := resolveProfile(flag, main, foreign, stderr)
	if err != nil {
		return "", err
	}
	return p, existingProfile(p)
}

// PrintedProfile is the -p argument for an agent-deck command horde prints for a person to run in main: the profile
// CallerProfile finds; "<profile>" with a line for the person when they must choose one, because CallerProfile finds none
// or the profiles cannot be read; "" while agent-deck is not installed or has no profile: its first launch makes the
// default one.
func PrintedProfile(main string) (profile, note string) {
	names, _, err := profiles()
	switch {
	case errors.Is(err, exec.ErrNotFound) || err == nil && len(names) == 0:
		return "", ""
	case err != nil:
		return "<profile>", "your agent-deck profiles could not be read: " + repo.OneLine(err.Error(), 200)
	}
	if p, err := CallerProfile("", main, false, io.Discard); err == nil {
		return p, ""
	}
	return "<profile>", "your agent-deck profiles: " + strings.Join(names, ", ")
}

func resolveProfile(flag, main string, foreign bool, stderr io.Writer) (string, error) {
	if flag != "" {
		return flag, nil
	}
	if !foreign {
		if own, err := ownProfile(); err != nil || own != "" {
			return own, err
		}
	}
	var sessions []DeckSession
	if err := ListAll(&sessions); err != nil {
		return "", fmt.Errorf("cannot find the agent-deck profile of %s: %w", main, err)
	}
	root := repo.RealPath(main)
	var here, all []string
	for _, s := range sessions {
		p := s.Profile // never empty: ListAll fills agent-deck's default_profile
		all = append(all, p)
		if s.Path != "" && inRepo(repo.RealPath(s.Path), root) {
			here = append(here, p)
		}
	}
	slices.Sort(here)
	slices.Sort(all)
	here, all = slices.Compact(here), slices.Compact(all)
	if len(all) == 0 {
		all = []string{"none"}
	}
	switch len(here) {
	case 1:
		return here[0], nil
	case 0:
		if foreign {
			if own, err := ownProfile(); err != nil || own != "" {
				return own, err
			}
		}
		names, _, err := profiles()
		if err != nil {
			return "", fmt.Errorf("cannot list agent-deck profiles: %w", err)
		}
		if len(names) == 1 { // nothing to choose from, and said: never agent-deck's default by silence
			fmt.Fprintf(stderr, "agent-deck has one profile, %s: using it\n", names[0])
			return names[0], nil
		}
		return "", fmt.Errorf("no agent-deck session sits in %s, a tree under it or a worktree of it, so its profile is unknown: pass --profile <name> or set AGENTDECK_PROFILE (profiles with sessions: %s; all: agent-deck profile list)", main, strings.Join(all, ", "))
	}
	return "", fmt.Errorf("the agent-deck sessions of %s are in several profiles (%s): pass --profile <name>", main, strings.Join(here, ", "))
}

// inRepo says whether a session at path sits in the repository of root: in it or a tree under it, or in a git worktree of
// it elsewhere (files only, no git process per session). A path outside root that is gone is not.
func inRepo(path, root string) bool {
	if path == root || strings.HasPrefix(path, root+string(filepath.Separator)) {
		return true
	}
	// a relative root ("." from horde spawn) names no repository: it must not match by the current directory
	if _, err := os.Stat(path); err != nil || !filepath.IsAbs(root) {
		return false
	}
	at, _ := repo.MainCheckout(path) // false only says it has no .horde
	return at != "" && repo.SamePath(at, root)
}

// ownProfile is the calling session's profile (SessionProfile), else (outside a session) AGENTDECK_PROFILE, else "".
func ownProfile() (string, error) {
	p, err := SessionProfile()
	if err == nil && p == "" {
		return os.Getenv("AGENTDECK_PROFILE"), nil
	}
	return p, err
}

// SessionProfile is the profile agent-deck's database gives the calling session, "" outside a session. session current finds the caller through tmux whatever -p says (probed 2026-12-13); outside a session it exits 1
// with code NOT_FOUND. Any other failure, or an answer without id and profile, is an error: the stale AGENTDECK_PROFILE of
// a moved group's session is exactly what this call is there to overrule.
func SessionProfile() (string, error) {
	// session current ignores -p, so any existing profile does; AGENTDECK_PROFILE is unchecked and must never reach agent-deck
	p, _, err := listProfile()
	if err != nil {
		return "", fmt.Errorf("cannot tell the calling session's agent-deck profile: %v: pass --profile <name>", err)
	}
	out, err := Run(".", "-p", p, "session", "current", "--json")
	var s struct{ ID, Profile, Code string }
	jerr := json.Unmarshal([]byte(out), &s)
	switch {
	case err != nil && jerr == nil && s.Code == "NOT_FOUND":
		return "", nil
	case err != nil:
		return "", fmt.Errorf("cannot tell the calling session's agent-deck profile: %v: pass --profile <name>", err)
	case jerr != nil || s.ID == "" || s.Profile == "":
		return "", fmt.Errorf("agent-deck session current --json gave no session id and profile (%q): pass --profile <name>", repo.FirstRunes(out, 200))
	}
	return s.Profile, nil
}

// unprofiledEnv is this process's environment without AGENTDECK_PROFILE, for the resolver's calls that name no profile:
// agent-deck reads the variable when -p is absent, and its value is unchecked until existingProfile has run.
func unprofiledEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "AGENTDECK_PROFILE=") })
}

// existingProfile is nil when agent-deck profile list --json names p. That command only reads: agent-deck's ListProfiles
// lists the profiles/<name> directories holding state.db under the data root agent-deck itself picks (legacy ~/.agent-deck
// or the XDG one); probed 2026-12-13 against an empty HOME, it created nothing.
func existingProfile(p string) error {
	names, _, err := profiles()
	if err != nil {
		return fmt.Errorf("cannot list agent-deck profiles to check profile %s: %w", p, err)
	}
	if slices.Contains(names, p) {
		return nil
	}
	return fmt.Errorf("agent-deck profile %s does not exist (existing: %s); horde never names a profile agent-deck would create: pass --profile <existing name>", p, strings.Join(names, ", "))
}

// profiles are the names agent-deck profile list --json gives and its default_profile.
func profiles() ([]string, string, error) {
	out, err := repo.DoneRunEnv(unprofiledEnv(), ".", "agent-deck", "profile", "list", "--json")
	var l struct {
		Default  string `json:"default_profile"`
		Profiles []struct{ Name string }
	}
	if err == nil {
		err = json.Unmarshal([]byte(out), &l)
	}
	if err != nil {
		return nil, "", err
	}
	var names []string
	for _, x := range l.Profiles {
		names = append(names, x.Name)
	}
	return names, l.Default, nil
}

// DeckArgs puts the profile in front of an agent-deck command.
func DeckArgs(profile string, args ...string) []string {
	if profile == "" {
		return args
	}
	return append([]string{"-p", profile}, args...)
}

// Live reports whether s is running. A live status other than stopped or error says so; a cached or stale status
// proves nothing, so tmux is asked whether the session exists. Only a session that `-all` listed may be asked about:
// `agent-deck -p <unknown profile> list` creates the profile.
func (d *Deck) Live(s DeckSession) (bool, error) {
	p, ok := d.Profiles[s.Profile]
	if !ok {
		p = readProfile(s.Profile)
		d.Profiles[s.Profile] = p
	}
	if p.Err != nil {
		return false, fmt.Errorf("statuses of profile %s: %w", s.Profile, p.Err)
	}
	r, listed := p.Rows[s.ID]
	if listed && r.LiveError() && d.Reread && !p.stood[s.ID] {
		errored := liveErrors(p.Rows)
		r = SettleError(r, func() (DeckRow, error) {
			next := readProfile(s.Profile)
			row, ok := next.Rows[s.ID]
			if !ok {
				return row, errors.Join(next.Err, errors.New("session not listed in profile"))
			}
			now := liveErrors(next.Rows)
			recovered := func(id string, _ bool) bool { return !now[id] }
			maps.DeleteFunc(errored, recovered)
			maps.DeleteFunc(p.stood, recovered)
			next.stood = p.stood
			p = next
			return row, nil
		})
		if r.LiveError() {
			p.stood = errored
		}
		d.Profiles[s.Profile] = p
	}
	switch {
	case !listed:
		return false, nil
	case r.StatusSource == "live":
		stands := d.ErrorStands == nil || d.ErrorStands(s.ID, r.Status == "error")
		return r.Status != "stopped" && (r.Status != "error" || !stands), nil
	}
	return TmuxHasSession(r.TmuxSession)
}

func liveErrors(rows map[string]DeckRow) map[string]bool {
	ids := map[string]bool{}
	for id, r := range rows {
		if r.LiveError() {
			ids[id] = true
		}
	}
	return ids
}

func readProfile(profile string) DeckProfile {
	out, err := Run(".", DeckArgs(profile, "list", "--json")...)
	if err != nil {
		return DeckProfile{Err: err}
	}
	var rows []DeckRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return DeckProfile{Err: err}
	}
	byID := map[string]DeckRow{}
	var ids []string
	for _, r := range rows {
		byID[r.ID] = r
		ids = append(ids, r.ID)
	}
	if err := CheckOwnRow(profile, ids); err != nil {
		return DeckProfile{Err: err}
	}
	return DeckProfile{Rows: byID}
}

// TmuxHasSession asks the tmux server agent-deck uses (not the one this process may run inside) for this exact name.
func TmuxHasSession(name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	_, err := repo.DoneRunEnv(tmuxEnv(), ".", "tmux", "-u", "has-session", "-t", "="+name)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, exec.ErrNotFound): // no tmux to ask is not an answer
		return false, err
	case NoTmux(err) || strings.Contains(err.Error(), "can't find session"):
		return false, nil
	}
	return false, err
}

// tmuxEnv is this process's environment without TMUX, so tmux asks the server agent-deck uses.
func tmuxEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "TMUX=") })
}

// TmuxCapture returns the visible text of the session's active pane (tmux capture-pane -p) on agent-deck's server.
func TmuxCapture(name string) (string, error) {
	return repo.DoneRunEnv(tmuxEnv(), ".", "tmux", "-u", "capture-pane", "-p", "-t", "="+name+":")
}

// TmuxSendKey sends exactly one key (a tmux key name such as 2 or Escape) to the session's active pane.
func TmuxSendKey(name, key string) error {
	_, err := repo.DoneRunEnv(tmuxEnv(), ".", "tmux", "-u", "send-keys", "-t", "="+name+":", key)
	return err
}

// SessionLive is Live for a session known by id alone; a session agent-deck no longer lists is not live.
func (d *Deck) SessionLive(id string) (bool, error) {
	i := slices.IndexFunc(d.All, func(s DeckSession) bool { return s.ID == id })
	if i < 0 {
		return false, nil
	}
	return d.Live(d.All[i])
}

// LeadSessions are the live sessions sitting in the main checkout or one of its worktrees, minus executors: those in
// a worktree on a task branch whose task directory exists.
func LeadSessions(main string, d *Deck, warn func(string, ...any)) ([]DeckSession, error) {
	return LeadSessionsIn(main, "", d, warn)
}

// LeadSessionsIn is LeadSessions of one agent-deck profile ("" for every profile); another profile's statuses are not read.
func LeadSessionsIn(main, profile string, d *Deck, warn func(string, ...any)) ([]DeckSession, error) {
	wts, err := ListWorktrees(main)
	if err != nil {
		return nil, err
	}
	var leads []DeckSession
	for _, s := range d.All {
		if profile != "" && s.Profile != profile {
			continue
		}
		i := slices.IndexFunc(wts, func(wt WorktreeEntry) bool { return s.Path != "" && repo.SamePath(s.Path, wt.Path) })
		if i < 0 || executorBranch(main, wts[i].Branch) {
			continue
		}
		live, err := d.Live(s)
		if err != nil {
			warn("skipped %s: %v", s.ID, err)
		}
		if live {
			leads = append(leads, s)
		}
	}
	return leads, nil
}

func executorBranch(main, branch string) bool {
	id, ok := strings.CutPrefix(strings.TrimPrefix(branch, "feature/"), "task/")
	if !ok || id == "" {
		return false
	}
	fi, err := os.Stat(filepath.Join(main, ".horde", "tasks", id))
	return err == nil && fi.IsDir()
}

// SendQueued hands msg to agent-deck's send queue on stdin, so neither its length nor its text meets a command line,
// and returns the id to ask about its delivery.
func SendQueued(s DeckSession, msg string) (string, error) { return SendQueuedKey(s, msg, "") }

// SendQueuedKey is SendQueued with agent-deck's --idempotency-key when key is not empty: a repeat with the same key
// and text returns the first send_id and types nothing (for 7 days after that send ends, a failed one included).
// The text goes as QueuedText gives it; any caller-computed idempotency key stays unchanged.
func SendQueuedKey(s DeckSession, msg, key string) (string, error) {
	return SendQueuedText(s, QueuedText(s, msg), key)
}

// SendQueuedText is SendQueuedKey for a text QueuedText already gave: it goes byte for byte, so what the caller kept of
// it stays what the key stands for (a second QueuedText asks agent-deck again and may get another answer).
func SendQueuedText(s DeckSession, msg, key string) (string, error) {
	if s.Profile == "" {
		return "", fmt.Errorf("agent-deck session %s: refused, its row names no profile", s.ID)
	}
	args := DeckArgs(s.Profile, "session", "send", "--queue", "--json", "--message-file", "-")
	if key != "" {
		args = append(args, "--idempotency-key", key)
	}
	args = append(args, s.ID)
	ctx, cancel := context.WithTimeout(context.Background(), repo.DoneTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agent-deck", args...)
	cmd.Env = unprofiledEnv()
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = strings.NewReader(msg), &out, &errOut, 5*time.Second
	// ErrWaitDelay: it exited 0 and something it started still holds an output pipe.
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()+errOut.String()))
	}
	var r struct {
		SendID string `json:"send_id"`
	}
	_ = json.Unmarshal(out.Bytes(), &r) // queued all the same: without an id its status check gives up and counts it
	return r.SendID, nil
}

// QueuedText is msg as SendQueuedKey hands it to agent-deck for s: unchanged unless s is a Claude session. For Claude,
// literal pasted_content tags are escaped as Claude Code stores them in its transcript, so agent-deck's transcript match
// succeeds, and an empty line keeps the first row in the input box from standing right above a short one, which
// agent-deck 1.16.47 can take for a menu and then withhold the Enter (2026-12-25). Where that line goes depends on
// agent-deck's own first row "[agent-deck from:<id>]": before msg when the row will be there, else under msg's first
// line. Never before msg without that row: agent-deck then does not know its own text in the box, and a numbered list
// is refused on every screen. Not cured without that row: a first line that wraps in a narrow pane with a short tail.
func QueuedText(s DeckSession, msg string) string {
	if s.Tool != "claude" {
		return msg
	}
	msg = EscapePastedContentTag(msg)
	first, rest, _ := strings.Cut(msg, "\n")
	if strings.TrimSpace(first) == "" || slashCommandRe.MatchString(first) { // a slash command stays one
		return msg
	}
	if senderRow(s) {
		return "\n" + msg
	}
	if second, _, _ := strings.Cut(rest, "\n"); strings.TrimSpace(second) == "" {
		return msg
	}
	return first + "\n\n" + rest
}

// slashCommandRe is a first line Claude Code runs as a command; a path ("/tmp/x.md") is text.
var slashCommandRe = regexp.MustCompile(`^\s*/[\w:-]+(\s|$)`)

// senderRow says whether agent-deck will put its "[agent-deck from:<id>]" row on a send of this process to s, a Claude
// session: the profile of s lists the caller as a claude or pi session, and s is another one. agent-deck also counts a
// custom tool its config calls Claude-compatible; horde does not read that config, so such a caller gets no line for the
// row. The environment's AGENTDECK_PROFILE says nothing: it is stale after a group moved. A listing that cannot tell
// (it failed, or lacks s itself, as the empty one of a dispatcher's sandbox) counts as no row and is named on stderr,
// without agent-deck's own words: they may name a path of another profile's side.
func senderRow(s DeckSession) bool {
	id := os.Getenv("AGENTDECK_INSTANCE_ID")
	if id == "" || id == s.ID || s.Profile == "" { // no profile: the send refuses
		return false
	}
	out, err := Run(".", DeckArgs(s.Profile, "list", "--json")...)
	var rows []DeckSession
	why := ""
	switch {
	case err != nil:
		why = "the call failed"
	case json.Unmarshal([]byte(out), &rows) != nil:
		why = "its answer is not readable"
	case !slices.ContainsFunc(rows, func(r DeckSession) bool { return r.ID == s.ID }):
		why = "its answer does not hold the target"
	default:
		return slices.ContainsFunc(rows, func(r DeckSession) bool { return r.ID == id && (r.Tool == "claude" || r.Tool == "pi") })
	}
	fmt.Fprintf(os.Stderr, "horde: agent-deck -p %s list --json: %s, so the message to session %s is laid out as if agent-deck adds no sender row; if it stays in the input box, or agent-deck refuses its repeat as a different send, this is why\n", s.Profile, why, s.ID)
	return false
}

const pastedContentTag = "pasted_content"

// EscapePastedContentTag escapes literal pasted_content tags the way Claude Code does when storing a user message in
// its transcript (probed 2026-12-21, Claude Code 2.1.353): any '<' not already followed by '\', followed by zero or
// more non-[A-Za-z0-9_<>-] bytes and ASCII case-insensitive "pasted_content" not followed by [A-Za-z0-9_-], gets a '\'
// immediately after '<'. Already-escaped tags and messages without the tag are returned byte for byte unchanged.
func EscapePastedContentTag(msg string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(msg); i++ {
		if msg[i] != '<' {
			continue
		}
		j := i + 1
		if j < len(msg) && msg[j] == '\\' {
			continue
		}
		for j < len(msg) && msg[j] != '<' && msg[j] != '>' && !isTagIdentByte(msg[j]) {
			j++
		}
		end := j + len(pastedContentTag)
		if end > len(msg) || !strings.EqualFold(msg[j:end], pastedContentTag) {
			continue
		}
		if end < len(msg) && isTagIdentByte(msg[end]) {
			continue
		}
		if b.Len() == 0 {
			b.Grow(len(msg) + 4)
		}
		b.WriteString(msg[last : i+1])
		b.WriteByte('\\')
		last = i + 1
	}
	if last == 0 {
		return msg
	}
	b.WriteString(msg[last:])
	return b.String()
}

func isTagIdentByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// DeckSession is one row of `agent-deck list --json -all`, which names the profile and gives no status.
type DeckSession struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Path    string `json:"path"`
	Claude  string `json:"claude_session_id"`
	Tool    string `json:"tool"`
	Profile string `json:"profile"`
}

// Run calls agent-deck in the session's own profile.
func (s DeckSession) Run(dir string, args ...string) error {
	_, err := Run(dir, DeckArgs(s.Profile, args...)...)
	return err
}

// TransitionNotifyOn switches the session's transition records to its parent on. horde launch starts every executor
// with -no-transition-notify, so its start puts no record in the lead's inbox (probed 2026-12-18, v1.16.45: the flag
// keeps the record out of the inbox, and a transition after the switch-on gets through); a proven delivery of the task
// line switches them on. On an already-on session it is harmless. The error is the caller's warning text.
func TransitionNotifyOn(profile, session, title string) error {
	if _, err := Run(".", DeckArgs(profile, "session", "set-transition-notify", session, "on")...); err != nil {
		return fmt.Errorf("transition records stay off for %s: %s; run agent-deck -p %s session set-transition-notify %s on",
			title, strings.Join(strings.Fields(err.Error()), " "), profile, session)
	}
	return nil
}

type WorktreeEntry struct {
	Path, Branch string
}

func ListWorktrees(mainDir string) ([]WorktreeEntry, error) {
	list, err := repo.DoneRun(mainDir, "git", "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var out []WorktreeEntry
	for _, block := range strings.Split(list, "\n\n") {
		lines := strings.Split(block, "\n")
		path, ok := strings.CutPrefix(lines[0], "worktree ")
		if !ok {
			continue
		}
		var branch string
		for _, line := range lines[1:] {
			if b, ok := strings.CutPrefix(line, "branch refs/heads/"); ok {
				branch = b
			}
		}
		out = append(out, WorktreeEntry{Path: path, Branch: branch})
	}
	return out, nil
}

// ErrNoWorktree: git lists no worktree on a task branch. The tree may still exist, detached or on another branch.
var ErrNoWorktree = errors.New("no worktree")

func WorktreeByTask(wts []WorktreeEntry, id string) (WorktreeEntry, error) {
	var matches []WorktreeEntry
	for _, wt := range wts {
		if wt.Branch == "feature/task/"+id || wt.Branch == "task/"+id {
			matches = append(matches, wt)
		}
	}
	switch len(matches) {
	case 0:
		return WorktreeEntry{}, fmt.Errorf("the executor's tree is unknown: %w for branch feature/task/%s or task/%s", ErrNoWorktree, id, id)
	case 1:
		return matches[0], nil
	default:
		return WorktreeEntry{}, fmt.Errorf("multiple worktrees match task %s: %s and %s", id, matches[0].Path, matches[1].Path)
	}
}

// ExecutorSession finds the agent-deck session of the executor, in any profile: by its Claude session id, else the one
// session in the tree titled with the task id. On the branch fallback, the path alone identifies the session.
// The zero value means no session uses the tree.
func ExecutorSession(tree, claude, id string, byBranch bool, treeDesc string) (DeckSession, error) {
	var none DeckSession
	var all, found []DeckSession
	if err := ListAll(&all); err != nil {
		return none, err
	}
	for _, s := range all {
		if claude != "" && s.Claude == claude {
			found = append(found, s)
		}
	}
	if len(found) == 0 {
		for _, s := range all {
			if repo.SamePath(s.Path, tree) && (byBranch || s.Title == id) {
				found = append(found, s)
			}
		}
	}
	if len(found) > 1 {
		return none, fmt.Errorf("agent-deck sessions %s and %s both match the executor", found[0].ID, found[1].ID)
	}
	if len(found) == 1 {
		none = found[0]
		if none.ID == os.Getenv("AGENTDECK_INSTANCE_ID") {
			return none, fmt.Errorf("agent-deck session %s is this session", none.ID)
		}
		if !repo.SamePath(none.Path, tree) { // remove would delete that session's tree, which nobody checked
			return none, fmt.Errorf("agent-deck session %s is in %s, not in %s", none.ID, none.Path, treeDesc)
		}
	}
	for _, s := range all {
		if s.ID != none.ID && repo.SamePath(s.Path, tree) {
			return none, fmt.Errorf("agent-deck session %s (%s) also uses %s", s.ID, s.Title, tree)
		}
	}
	return none, nil
}

// TreeInUse is the error that names a session other than own, not stopped, whose directory is tree or below it: it
// loses that directory when horde done removes the tree. One in error counts, and so does one whose state cannot be read.
func TreeInUse(tree, own string) error {
	var all []DeckSession
	if err := ListAll(&all); err != nil {
		return err
	}
	d := &Deck{All: all, Profiles: map[string]DeckProfile{}, ErrorStands: func(string, bool) bool { return false }}
	for _, s := range all {
		if s.ID == own || !filepath.IsAbs(s.Path) || !repo.Within(tree, s.Path) {
			continue
		}
		live, err := d.Live(s)
		if err != nil {
			return fmt.Errorf("agent-deck session %s (%s) is in %s, and whether it is stopped is unknown: %w", s.ID, s.Title, s.Path, err)
		}
		if live {
			return fmt.Errorf("agent-deck session %s (%s) also uses %s: it is in %s", s.ID, s.Title, tree, s.Path)
		}
		if _, listed := d.Profiles[s.Profile].Rows[s.ID]; !listed { // Live takes such a session for a dead one
			return fmt.Errorf("agent-deck session %s (%s) is in %s, and whether it is stopped is unknown: profile %s does not list it", s.ID, s.Title, s.Path, s.Profile)
		}
	}
	return nil
}

// TmuxPaneInTree returns a session with a pane at or below tree, including panes agent-deck no longer lists.
func TmuxPaneInTree(tree string) (string, error) {
	// Without TMUX, tmux asks the server agent-deck uses ($TMUX_TMPDIR or the default socket), not the one done runs inside.
	env := slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "TMUX=") })
	out, err := repo.DoneRunEnv(env, ".", "tmux", "-u", "list-panes", "-a", "-F", "#{pane_dead}\t#{session_name}\t#{pane_current_path}")
	if err != nil {
		return "", err
	}
	if out == "" {
		return "", nil
	}
	root := repo.RealPath(tree)
	for _, line := range strings.Split(out, "\n") {
		dead, rest, _ := strings.Cut(line, "\t")
		if dead == "1" { // remain-on-exit keeps an exited pane, with an empty path
			continue
		}
		session, pane, ok := strings.Cut(rest, "\t")
		if dead != "0" || !ok || session == "" || pane == "" {
			return "", fmt.Errorf("cannot parse tmux pane line %q", line)
		}
		pane = repo.RealPath(pane)
		if pane == root || strings.HasPrefix(pane, root+string(filepath.Separator)) {
			return session, nil
		}
	}
	return "", nil
}

// NoTmux reports whether the error proves there is no tmux server to hold a pane; any other failure proves nothing.
func NoTmux(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return errors.Is(err, exec.ErrNotFound) || strings.Contains(msg, "no server running") ||
		strings.Contains(msg, "error connecting to") && strings.Contains(msg, "No such file or directory")
}

type SendState struct {
	State   string `json:"state"` // queued, typing, typed, uncertain, submitted, landed or failed
	Reason  string `json:"reason"`
	Settled bool   `json:"settled"` // typed or submitted will not change any more
	// LandedAt is the time of the transcript row a landed message became. sent_at is not read: agent-deck v1.16.46 writes
	// it before the process that types starts, so it can be long before the message is in the session.
	LandedAt string `json:"landed_at"`
}

func SendStatus(profile, sendID string) (SendState, error) {
	var st SendState
	if sendID == "" {
		return st, errors.New("agent-deck gave no send_id")
	}
	out, err := Run(".", DeckArgs(profile, "session", "send-status", sendID, "--json")...)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil || st.State == "" {
		return st, fmt.Errorf("agent-deck session send-status: no state in %q", out)
	}
	return st, nil
}

// TmuxSession returns the tmux_session name agent-deck lists for session id in profile ("" when not listed).
func TmuxSession(profile, id string) (string, error) {
	if profile == "" || id == "" {
		return "", nil
	}
	p := readProfile(profile)
	if p.Err != nil {
		return "", p.Err
	}
	return p.Rows[id].TmuxSession, nil
}

// SendDirect sends msg to a session whose composer agent-deck does not detect (Antigravity): --no-wait, no send_id,
// and the delivery verdict of the reply is the proof. Only a verdict starting with "delivered" counts.
func SendDirect(s DeckSession, msg string) (result string, proven bool) {
	fold := func(in string) string { return strings.Join(strings.Fields(in), " ") }
	ctx, cancel := context.WithTimeout(context.Background(), repo.DoneTimeout)
	defer cancel()
	if s.Profile == "" {
		return fmt.Sprintf("refused: agent-deck session %s names no profile", s.ID), false
	}
	cmd := exec.CommandContext(ctx, "agent-deck", DeckArgs(s.Profile, "session", "send", "--no-wait", "--json", "--message-file", "-", s.ID)...)
	cmd.Env = Env()
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = strings.NewReader(msg), &out, &errOut, 5*time.Second
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) { // it exited 0 and something it started still holds an output pipe
		err = nil
	}
	var r struct {
		Delivery string `json:"delivery"`
		Error    string `json:"error"`
	}
	_ = json.Unmarshal(out.Bytes(), &r) // no readable verdict is a failure below
	verdict := fold(strings.TrimSuffix(r.Delivery+": "+r.Error, ": "))
	switch {
	case err == nil && strings.HasPrefix(r.Delivery, "delivered"):
		return verdict, true
	case r.Delivery != "":
		return verdict, false
	}
	why := r.Error
	if why == "" {
		why = out.String() + errOut.String()
	}
	if err != nil {
		why = err.Error() + ": " + why
	}
	return "failed: no delivery verdict: " + fold(why), false
}
