package horde

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
)

const allowUsage = "usage: horde allow <repo dir>... [--sessions-only <repo dir>...]   ask the owner, in one window, to let this session start dispatchers and stopped sessions there (after --sessions-only: stopped sessions only); it " + timeoutHint + "\n       horde allow --revoke <repo dir>...\n       horde allow --list"

// The scopes of a consent; dispatcher includes sessions.
const (
	scopeDispatcher = "dispatcher"
	scopeSessions   = "sessions"
)

// One deadline (ownerWait): the checks, the owner's answer within allowDialog and the work after a late yes, for which
// allowReserve stays. horde profile set shares it.
var (
	allowLimit   = ownerWait + 60*time.Second
	allowDialog  = ownerWait
	allowReserve = 30 * time.Second
)

// consent is what the owner's rows for one repository in <data dir>/beck/log.jsonl add up to.
type consent struct {
	scope   string // "" for none
	date    string // of the last row that gave scope
	revoked bool   // the last word was a revoke
}

// beckConsents reads the consents: a launch or on row (the owner started or switched on a dispatcher there) and an allow row
// (the owner's yes in horde allow's window) give one, for exactly the path in the row; a revoke row ends all before it. The
// spawn, wake and restart rows of horde spawn give none: they rest on a consent.
func beckConsents() (map[string]consent, string, error) {
	data, err := repo.DataDir()
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(data, "beck", "log.jsonl")
	all := map[string]consent{}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return all, path, nil
	} else if err != nil {
		return nil, path, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var row struct{ Time, Repo, Event, Scope string }
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue
		}
		scope := ""
		switch {
		case row.Event == "revoke":
			all[row.Repo] = consent{revoked: true}
		case row.Event == "launch" || row.Event == "on":
			scope = scopeDispatcher
		case row.Event == "allow" && (row.Scope == scopeDispatcher || row.Scope == scopeSessions):
			scope = row.Scope
		}
		if scope != "" && (scope == scopeDispatcher || all[row.Repo].scope != scopeDispatcher) {
			all[row.Repo] = consent{scope: scope, date: row.Time}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, path, fmt.Errorf("%s: %v", path, err)
	}
	return all, path, nil
}

// beckConsent is the consent for main, and the log it was read from.
func beckConsent(main string) (consent, string, error) {
	all, path, err := beckConsents()
	return all[main], path, err
}

// allowLog appends an allow or revoke row for main; me is the asking session, empty outside one.
func allowLog(main, event, scope string, me tellRow) error {
	data, err := repo.DataDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(data, "beck")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	row, _ := json.Marshal(struct {
		Time    string `json:"time"`
		Repo    string `json:"repo"`
		Event   string `json:"event"`
		Scope   string `json:"scope,omitempty"`
		Session string `json:"session"`
		Title   string `json:"title"`
	}{time.Now().Format(time.RFC3339), main, event, scope, me.ID, me.Title})
	return beckAppend(dir, row)
}

// callingSession is the session this command runs in, its agent-deck profile and every session of that profile.
func callingSession(stderr io.Writer) (profile string, me tellRow, rows []tellRow, err error) {
	if profile, err = deck.CallerProfile("", ".", false, stderr); err != nil {
		return "", me, nil, err
	}
	cur, err := deck.Run(".", deck.DeckArgs(profile, "session", "current", "--json")...)
	var id struct{ ID string }
	if err != nil || json.Unmarshal([]byte(cur), &id) != nil || id.ID == "" {
		return "", me, nil, fmt.Errorf("not inside an agent-deck session (agent-deck session current: %v)", err)
	}
	if rows, err = tellList(profile); err != nil {
		return "", me, nil, fmt.Errorf("cannot list agent-deck sessions of profile %s: %v", profile, err)
	}
	i := slices.IndexFunc(rows, func(r tellRow) bool { return r.ID == id.ID })
	if i < 0 {
		return "", me, nil, fmt.Errorf("the calling session %s is not in profile %s", id.ID, profile)
	}
	return profile, rows[i], rows, nil
}

// askingSession is callingSession, with an empty me outside a session (a terminal). A session that cannot be told is an
// error, unless nothing in the environment says that there is one: agent-deck may not be installed or hold no profile.
func askingSession(stderr io.Writer) (profile string, me tellRow, err error) {
	switch own, err := deck.SessionProfile(); {
	case err != nil && (os.Getenv("AGENTDECK_INSTANCE_ID") != "" || os.Getenv(beckRepoEnv) != ""):
		return "", me, err
	case err != nil || own == "":
		return "", me, nil
	}
	profile, me, _, err = callingSession(stderr)
	return profile, me, err
}

// otherProfile tells whether a session of main (in its main checkout or a worktree of it, which may lie elsewhere) belongs to
// another agent-deck profile than profile. Nothing of that profile may be named.
func otherProfile(main, profile string, all []deck.DeckSession) bool {
	return slices.ContainsFunc(all, func(s deck.DeckSession) bool {
		if s.Path == "" || s.Profile == profile {
			return false
		}
		p := repo.RealPath(s.Path)
		at, _ := repo.MainCheckout(p)
		return p == main || strings.HasPrefix(p, main+string(filepath.Separator)) || at != "" && repo.SamePath(at, main)
	})
}

// runAllow asks the owner once, in a window outside the terminal, whether the calling session may start dispatchers and
// stopped sessions in a list of repositories, and sets those repositories up as the window showed. The window is the
// consent: a dispatcher may run this (beckExcluded), since nothing is written before the owner's click. Threat model as
// for the border window: a careless agent, not a cheating one.
func runAllow(args []string, stdout, stderr io.Writer) int {
	deadline := time.Now().Add(allowLimit)
	usage := func() int {
		fmt.Fprintln(stderr, allowUsage)
		return 64
	}
	if len(args) == 1 && args[0] == "--list" {
		return allowList(stdout)
	}
	revoke := len(args) > 0 && args[0] == "--revoke"
	if revoke {
		args = args[1:]
	}
	var repos []allowRepo
	scope, last := scopeDispatcher, ""
	for _, a := range args {
		switch {
		case a == "--sessions-only" && !revoke && scope == scopeDispatcher:
			scope = scopeSessions
		case a == "" || strings.HasPrefix(a, "-"):
			return usage()
		default:
			repos = append(repos, allowRepo{arg: a, scope: scope})
		}
		last = a
	}
	if len(repos) == 0 || last == "--sessions-only" {
		return usage()
	}
	if revoke {
		return allowRevoke(repos, stdout)
	}
	return allowAsk(repos, deadline, stdout, stderr)
}

// allowList prints path, scope, and date of every consent that currently counts.
func allowList(stdout io.Writer) int {
	all, _, err := beckConsents()
	if err != nil {
		fmt.Fprintf(stdout, "allow: %v\n", err)
		return 1
	}
	var lines []string
	for main, c := range all {
		if c.scope != "" {
			lines = append(lines, fmt.Sprintf("%s  %s  %s", main, c.scope, c.date))
		}
	}
	slices.Sort(lines)
	if len(lines) == 0 {
		lines = []string{"allow: no consent counts now"}
	}
	fmt.Fprintln(stdout, strings.Join(lines, "\n"))
	return 0
}

// allowRevoke ends the consent of each repository, by its main checkout and by the path as given, with its links resolved
// too: one that is gone, or a link by now, can still be revoked.
func allowRevoke(repos []allowRepo, stdout io.Writer) int {
	code := 0
	for _, r := range repos {
		var paths []string
		if abs, err := filepath.Abs(r.arg); err == nil {
			paths = append(paths, abs)
			if real := repo.RealPath(abs); real != abs { // the rows hold the resolved path
				paths = append(paths, real)
			}
			if main, err := beckMain(abs); err == nil && !slices.Contains(paths, main) {
				paths = append(paths, main)
			}
		}
		all, _, err := beckConsents()
		found := false
		for _, p := range paths {
			if err == nil && all[p].scope != "" {
				if found = true; allowLog(p, "revoke", "", tellRow{}) != nil {
					err = errors.New("the revoke row was not written")
					break
				}
				fmt.Fprintf(stdout, "allow: %s: revoked\n", p)
			}
		}
		if err == nil && !found {
			err = errors.New("no consent counts for it now (horde allow --list)")
		}
		if err != nil {
			fmt.Fprintf(stdout, "allow: %s: not revoked: %v\n", r.arg, err)
			code = 1
		}
	}
	return code
}

// allowRepo is one repository of a horde allow call.
type allowRepo struct {
	arg, main, scope string
	block            string // what the window says of it
	closedToo        string // the window's last line on it: what the settings close beyond Code dirs; "" for none
	seen             string // its profile and tracked entries, unseen in the window
	plan             beckPlan
	keyOn, set       bool      // the key goes on; the profile and the settings are written at all
	stays            bool      // scope sessions, and dispatchers are allowed already
	restrict         []beckRow // dispatcher sessions without the dispatcher settings
}

// allowAsk checks the repositories concurrently (within the time before allowDialog and allowReserve), shows the window
// and, after a Yes, does for each what the window said. A repository whose look fails is named and left out while the
// others proceed (exit 1).
func allowAsk(repos []allowRepo, deadline time.Time, stdout, stderr io.Writer) int {
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stdout, "allow: refused: "+format+"; nothing was asked or written\n", a...)
		return 1
	}
	type prepared struct {
		profile string
		me      tellRow
		repos   []allowRepo // those that can be asked about
		failed  []string
		err     error
	}
	ready := make(chan prepared, 1)
	go func() { // it only reads
		var r prepared
		r.profile, r.me, r.err = allowResolve(repos, stderr)
		if r.err == nil {
			errs := make([]error, len(repos))
			var wg sync.WaitGroup
			for i := range repos { // side by side: a long list one by one would use up the time for asking
				wg.Add(1)
				go func() {
					defer wg.Done()
					errs[i] = repos[i].look(r.profile)
				}()
			}
			wg.Wait()
			for i, err := range errs {
				if err != nil {
					r.failed = append(r.failed, fmt.Sprintf("allow: %s: left out: %v", repos[i].arg, err))
				} else {
					r.repos = append(r.repos, repos[i])
				}
			}
		}
		ready <- r
	}()
	var got prepared
	select {
	case got = <-ready:
	case <-time.After(time.Until(deadline) - allowDialog - allowReserve):
		return refuse("the checks left too little time to ask")
	}
	if got.err != nil {
		return refuse("%v", got.err)
	}
	repos = got.repos
	code := 0
	for _, f := range got.failed {
		fmt.Fprintln(stdout, f)
		code = 1
	}
	if len(repos) == 0 {
		return refuse("no repository is left to ask about")
	}
	var blocks []string
	for _, r := range repos {
		blocks = append(blocks, r.block+r.closedToo)
	}
	text := strings.Join(blocks, "\n\n")
	caption := fmt.Sprintf("Asked by session %s (agent-deck profile %s).\nRepositories: %d, %d lines: scroll to read all of it.",
		got.me.Title, got.profile, len(repos), 1+strings.Count(text, "\n"))
	if err := askOwner(stderr, "session "+got.me.Title, "May this session start sessions in these repositories?", caption, text, allowDialog, allowReserve, deadline); err != nil {
		fmt.Fprintf(stdout, "allow: refused: the owner did not say yes: %v; nothing was written\n", err)
		return 1
	}
	for _, r := range repos {
		if !time.Now().Before(deadline) {
			fmt.Fprintf(stdout, "allow: %s: not touched: no time left, run horde allow again for it\n", r.main)
			code = 1
			continue
		}
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			var out bytes.Buffer
			err := r.apply(got.profile, got.me, &out)
			done <- result{out.String(), err}
		}()
		select {
		case x := <-done:
			fmt.Fprint(stdout, x.out)
			if x.err != nil {
				fmt.Fprintf(stdout, "allow: %s: not allowed: %v\n", r.main, x.err)
				code = 1
				continue
			}
			scope := r.scope
			if r.stays {
				scope += "; dispatchers stay allowed, horde allow --revoke ends both"
			}
			fmt.Fprintf(stdout, "allow: %s: allowed (%s)\n", r.main, scope)
		case <-time.After(time.Until(deadline)): // a hung git or agent-deck
			fmt.Fprintf(stdout, "allow: %s: not finished in time: horde allow --list tells whether it is allowed\n", r.main)
			code = 1
		}
	}
	return code
}

// allowResolve finds the main checkout of every repository and the calling session. What it refuses refuses the whole
// call: a non-git directory, a repeated repository, the caller's own (HORDE_BECK_REPO, cwd, or session path), a caller
// outside a session, or a repository with a session in another agent-deck profile (otherProfile; only the path as given
// is named).
func allowResolve(repos []allowRepo, stderr io.Writer) (profile string, me tellRow, err error) {
	for i := range repos {
		r := &repos[i]
		abs, err := filepath.Abs(r.arg)
		if err == nil {
			r.main, err = beckMain(abs)
		}
		if err != nil {
			return "", me, fmt.Errorf("%s: %v", r.arg, err)
		}
		if strings.ContainsAny(r.main, "\n\r\t") || strings.ContainsFunc(r.main, hidden) {
			return "", me, fmt.Errorf("%q holds a character the window would not show", r.main)
		}
		if why := spawnOwn(r.main); why != "" {
			return "", me, fmt.Errorf("%s is your own repository (%s)", r.arg, why)
		}
		for _, o := range repos[:i] {
			if repo.SamePath(o.main, r.main) {
				return "", me, fmt.Errorf("%s and %s are the same repository", o.arg, r.arg)
			}
		}
	}
	profile, me, _, err = callingSession(stderr)
	if err != nil {
		return "", me, err
	}
	if !plainTitle(me.Title) {
		return "", me, errors.New("the calling session's title is over 200 characters or holds a control character")
	}
	mine, _ := repo.MainCheckout(repo.RealPath(me.Path))
	var all []deck.DeckSession
	if err := deck.ListAll(&all); err != nil {
		return "", me, errors.New("the agent-deck sessions cannot be listed")
	}
	for _, r := range repos {
		if mine != "" && repo.SamePath(mine, r.main) {
			return "", me, fmt.Errorf("%s is your own repository (the calling session sits there)", r.arg)
		}
		if otherProfile(r.main, profile, all) {
			return "", me, fmt.Errorf("%s belongs to another agent-deck profile than this session's", r.arg)
		}
	}
	return profile, me, nil
}

// look reads the repository and plans what a yes does there (beckMode.window; a missing profile is planned from
// deriveLines), running the checks of horde spawn, so that a yes never leaves it refusing; it writes nothing. block is all
// of the plan the owner sees; closedToo lists untracked entries closed beyond Code dirs, and --sessions-only notes when
// dispatcher consent already stands.
func (r *allowRepo) look(profile string) error {
	text, err := os.ReadFile(filepath.Join(r.main, ".horde", "profile.md"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	names, isFile, isDir, err := beckUnclassified(r.main, nil, nil) // every tracked top-level entry
	if err != nil {
		return err
	}
	r.seen = fmt.Sprintf("%q %q %v %v", text, names, isFile, isDir)
	lines := []string{r.main}
	add := func(format string, a ...any) { lines = append(lines, "  "+fmt.Sprintf(format, a...)) }
	if r.scope == scopeSessions {
		c, _, err := beckConsent(r.main)
		if err != nil {
			return err
		}
		if r.stays = c.scope == scopeDispatcher; r.stays {
			add("allow: start stopped sessions; dispatchers are allowed there since %s and stay allowed (horde allow --revoke ends both)", c.date)
		} else {
			add("allow: start stopped sessions only")
		}
		r.block = strings.Join(lines, "\n")
		return nil
	}
	add("allow: start dispatchers and stopped sessions")
	if r.plan, err = beckPlanFirst(r.main, beckMode{forceOn: true, classify: true, window: true}); err != nil {
		return err
	}
	p := r.plan
	hasSession, err := r.sessions(profile)
	if err != nil {
		return err
	}
	r.keyOn = !strings.EqualFold(p.keyValue, "on")
	r.set = !hasSession || p.fresh != nil || p.classified != "" || r.keyOn || len(r.restrict) > 0
	if !r.set {
		add("nothing else changes there")
	} else {
		if p.fresh != nil {
			add("horde init runs there: it has no .horde/profile.md; besides the lists below it gets")
			for _, d := range p.fresh {
				if d.key != p.key && d.key != "Code dirs" && d.key != "Open dirs" {
					add("  %s: %s", d.key, d.value)
				}
			}
		}
		was := p.keyValue
		if p.fresh != nil || was == "" {
			was = "not set"
		}
		add("%s: %s -> on", p.key, was)
		add("closed to a dispatcher (Code dirs): %s", listValue(p.code))
		add("open to a dispatcher (Open dirs): %s", listValue(p.open))
		if len(p.addCode) > 0 {
			add("new in Code dirs: %s", listValue(p.addCode))
		}
		if len(p.addOpen) > 0 {
			add("new in Open dirs: %s", listValue(p.addOpen))
		}
		for _, s := range r.restrict {
			add("session %s (%s) lacks the dispatcher settings: it gets them at its next start, nothing is restarted", s.Title, s.ID)
		}
	}
	r.block, r.closedToo = strings.Join(lines, "\n"), ""
	if r.set {
		var more []string
		for _, e := range p.deny {
			if !slices.Contains(p.code, e) {
				if strings.ContainsAny(e, "\n\r\t\"") || strings.ContainsFunc(e, hidden) { // a name on disk, not to pass for a line
					e = fmt.Sprintf("%+q", e)
				}
				more = append(more, e)
			}
		}
		if len(more) > 0 {
			r.closedToo = "\n  closed too, not named in Code dirs: " + strings.Join(more, ", ")
		}
	}
	if line, c := hiddenAt(r.block); line > 0 {
		return fmt.Errorf("its profile or a session title holds a character the window would not show (U+%04X)", c)
	}
	return nil
}

// sessions tells whether the repository has a dispatcher session and collects those that would start without the
// dispatcher settings. What horde spawn could not wake even with them is an error.
func (r *allowRepo) sessions(profile string) (has bool, err error) {
	rows, err := beckRows(profile)
	if err != nil {
		return false, err
	}
	r.restrict = nil
	plain := 0
	for _, s := range rows {
		isPlain := s.Title == beckTitle(r.main, "") || s.Title == beckOldTitle(r.main, "")
		inMain := repo.SamePath(s.Path, r.main)
		if !isPlain && (!isBeckTitle(r.main, s.Title) || !inMain || s.Tool != "claude") {
			continue // a dispatcher of a part that only horde spawn --name would meet
		}
		if isPlain {
			plain++
		}
		switch {
		case plain > 1:
			return false, fmt.Errorf("two sessions could be its dispatcher (%s and %s): horde spawn refuses until one is removed", beckTitle(r.main, ""), beckOldTitle(r.main, ""))
		case !inMain || s.Tool != "claude":
			return false, fmt.Errorf("session %s has the title of its dispatcher, but is no Claude session in its main checkout: horde spawn refuses", s.Title)
		}
		has = true
		files, err := s.instructions()
		if err != nil {
			return false, fmt.Errorf("session %s: %v", s.Title, err)
		}
		if !slices.Equal(s.ExtraArgs, []string{"--settings", r.plan.settings}) || !slices.Equal(files, []string{r.plan.role}) {
			r.restrict = append(r.restrict, s)
		}
	}
	return has, nil
}

// apply does, after the owner's yes, what the window said of the repository (initRepoAsk if the profile was missing,
// settings/classified/keyOn, and beckRestrict without restarting sessions), and writes the allow row last; one that is
// not as the window showed it is not touched. The plan carried out is the one shown: an untracked entry that came up
// since stays open until the next start, as one that comes up after a start does.
func (r allowRepo) apply(profile string, me tellRow, stdout io.Writer) error {
	now := allowRepo{arg: r.arg, main: r.main, scope: r.scope}
	if main, err := beckMain(r.main); err != nil || main != r.main {
		return errors.New("not touched: it is no longer the repository the window showed")
	}
	if err := now.look(profile); err != nil {
		return fmt.Errorf("not touched: it changed since the window: %v", err)
	}
	if now.block != r.block || now.seen != r.seen {
		return errors.New("not touched: its profile, tracked entries or dispatcher sessions changed since the window: run horde allow again")
	}
	p := r.plan
	p.yes = true
	if p.fresh != nil {
		actions, err := initRepoAsk(r.main, func(string, []derived) []derived { return p.fresh })
		printDone(actions, stdout)
		if err != nil {
			return fmt.Errorf("horde init: %v", err)
		}
		if err := register(r.main); err != nil {
			fmt.Fprintf(stdout, "horde: warning: cannot record the repository in the registry: %v\n", err)
		}
	}
	if now.set {
		if err := p.writeSettings(); err != nil {
			return err
		}
		if err := beckWriteClassified(p, stdout); err != nil {
			return err
		}
		if now.keyOn {
			if _, err := beckSetKey(r.main, "on", stdout); err != nil {
				return err
			}
		}
	}
	for _, s := range now.restrict {
		if err := beckRestrict(s.session(), p); err != nil {
			return fmt.Errorf("session %s did not get the dispatcher settings: %v", s.Title, err)
		}
		fmt.Fprintf(stdout, "dispatcher: session %s (%s) gets the dispatcher settings at its next start\n", s.ID, s.Title)
	}
	if err := allowLog(r.main, "allow", r.scope, me); err != nil {
		return fmt.Errorf("the consent row was not written: %v", err)
	}
	return nil
}
