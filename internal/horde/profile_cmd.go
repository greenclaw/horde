package horde

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/ship"
)

const profileUsage = "usage: horde profile set <key> <value...>|--value-file <file> [--dir <dir>]\n       a key that needs the owner's yes " + timeoutHint

// profileGuarded are the keys no agent sets on its own word: the owner's yes in a window does (profileAsk), whoever calls.
// opens is what the window says of the key. Ship command none or merge and Regenerable none run no command (pr-merge merges on GitHub, so it asks),
// Post-accept paths none and Docker none only narrow: these need no window in the caller's own repository.
// Dispatcher and Beck are no such keys: horde dispatcher and horde allow set them.
var profileGuarded = []struct{ key, opens string }{
	{"Docker", "The names a dispatcher of this repository may stop and remove in Docker: containers and images, and the volumes and networks of task trees. Under any pattern a removed container takes its unnamed volumes with it, for good. Docker is shared by every project on this machine, and a removed volume cannot be brought back."},
	{"Post-accept paths", "Changes to these paths made after acceptance ship without a review."},
	{"Regenerable", "horde gate runs this command outside the dispatcher's sandbox and commits the file it rebuilds."},
	{"Ship command", "horde ship runs this command outside the dispatcher's sandbox to ship accepted work. The value pr-merge is no command: horde itself waits for the checks and merges the accepted pull request on GitHub."},
	{"Code dirs", "The entries a dispatcher may not write. What is taken out of this list can become open to it."},
	{"Open dirs", "The entries a dispatcher may write, without an executor or a review."},
}

// profileMarkRe is the indent and the list markers before a key (repo.ProfileLine skips one marker; every one is cut here,
// so "- - Ship command" is still refused).
var profileMarkRe = regexp.MustCompile(`^\s*(?:[-*+]\s+)*`)

// profileNorm is the key a profile line is matched by: indent and list marker cut as repo.ProfileLine does, trimmed, cut
// at its " (" label, lower case.
func profileNorm(key string) string {
	key, _, _ = strings.Cut(strings.TrimSpace(profileMarkRe.ReplaceAllString(key, "")), " (")
	return strings.ToLower(strings.TrimSpace(key))
}

// profileSetRefusal says why key may not be set to value, "" when it may; guarded is the key's name in profileGuarded, ""
// for another key, and ask tells that the value needs the owner's yes.
func profileSetRefusal(key, value string) (why, guarded string, ask bool) {
	switch {
	case profileKey(key) == "" || strings.ContainsAny(key, ":\n\r") || strings.Contains(key, "<!--"):
		return "a key must be non-empty without a newline, \":\" or \"<!--\"", "", false
	case strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\n\r"):
		return "a value must be one non-empty line, without a line break character", "", false
	}
	n := profileNorm(key)
	if strings.HasPrefix(n, "dispatcher") || strings.HasPrefix(n, "beck") {
		return key + " switches the dispatcher's own restriction: the owner runs horde dispatcher --on|--off <repo dir>, or a session of another repository asks them with horde allow <repo dir>", "", false
	}
	for _, g := range profileGuarded {
		switch name := strings.ToLower(g.key); {
		case n == name:
			free := n == "ship command" && (value == "none" || value == "merge") || value == "none" && n != "code dirs" && n != "open dirs"
			return "", g.key, !free
		case strings.HasPrefix(n, name): // some readers would take such a line for the key itself
			return fmt.Sprintf("%s is not a key of the profile: write %s", key, g.key), "", false
		}
	}
	return "", "", false
}

// profileLineKey is a line's key: the text before its first ":" outside parentheses, so a label may hold ":".
func profileLineKey(body string) (string, bool) {
	depth := 0
	for i, c := range body {
		switch {
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case c == ':' && depth == 0:
			return body[:i], true
		}
	}
	return "", false
}

// keptComments are the HTML comments of a profile line a rewrite keeps: all but horde init's derived marker, since
// the new value is a person's decision.
func keptComments(line string) string {
	var kept []string
	for _, c := range anyCommentRe.FindAllString(line, -1) {
		if !strings.HasPrefix(strings.TrimSpace(c), "<!-- derived:") {
			kept = append(kept, c)
		}
	}
	return strings.Join(kept, "")
}

// profileSetText rewrites the value of the first line whose normalised key equals key's (after the indent and list
// markers), keeping that prefix, its label and its comments except horde init's derived marker, or appends "key: value". It returns the new text, the old
// value, the written line and the key a reader finds it by (the line's key without its label).
func profileSetText(text, key, value string) (out, old, line, readKey string) {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		pre := profileMarkRe.FindString(l)
		body := l[len(pre):]
		k, ok := profileLineKey(body)
		if !ok || profileNorm(k) != profileNorm(key) {
			continue
		}
		lines[i] = pre + k + ": " + value + keptComments(body)
		readKey, _, _ = strings.Cut(strings.TrimSpace(k), " (")
		return strings.Join(lines, "\n"), profileFieldValue(body[len(k)+1:]), lines[i], readKey
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	line = profileKey(key) + ": " + value
	readKey, _, _ = strings.Cut(profileKey(key), " (")
	return text + line + "\n", "", line, readKey
}

// profileKey is key as written: indent and list marker cut, trimmed.
func profileKey(key string) string {
	return strings.TrimSpace(profileMarkRe.ReplaceAllString(key, ""))
}

// runProfile handles `horde profile set <key> <value...>|--value-file <file> [--dir <dir>]`. It rewrites one key of the
// main checkout's .horde/profile.md (preserving label and comments except `<!-- derived: ... -->`, or appending a
// missing key), reading --value-file via repo.ReadCheckedFile (from the caller's own repo when targeting another repo)
// so values holding backticks or `$(` avoid staying sandboxed. Open to a dispatcher for its own repository only;
// another repository while HORDE_BECK_REPO is set accepts guarded keys only and always opens the owner's window, even
// for `none`. Dispatcher and Beck are refused, naming `horde dispatcher --on|--off` and `horde allow`. Each change logs
// a profile-set row via profileLog when the repository has a dispatcher settings file.
func runProfile(args []string, stdout, stderr io.Writer) int {
	// --dir is read only at the end, where the usage puts it, so a value may hold the word
	dir, rest := ".", args
	switch n := len(args); {
	case n >= 2 && args[n-2] == "--dir":
		dir, rest = args[n-1], args[:n-2]
	case n >= 1 && strings.HasPrefix(args[n-1], "--dir="):
		dir, rest = strings.TrimPrefix(args[n-1], "--dir="), args[:n-1]
	case n >= 1 && args[n-1] == "--dir":
		rest = nil
	}
	if len(rest) < 3 || rest[0] != "set" || rest[2] == "--value-file" && len(rest) != 4 {
		fmt.Fprintln(stderr, profileUsage)
		return 64
	}
	key, value := rest[1], strings.Join(rest[2:], " ")
	valueFile := rest[2] == "--value-file"
	why, guarded, ask := profileSetRefusal(key, value)
	if why != "" && !valueFile {
		fmt.Fprintf(stdout, "profile: refused %s\n", why)
		return 1
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		fmt.Fprintln(stdout, "profile: refused", err)
		return 1
	}
	main, err := beckMain(abs)
	if err != nil {
		fmt.Fprintln(stdout, "profile: refused", err)
		return 1
	}
	// horde profile runs outside the dispatcher's sandbox: without this it would rewrite another repository's profile. A
	// guarded key goes there too, but only through the owner's window, whatever the value.
	own := os.Getenv(beckRepoEnv)
	foreign := own != "" && !repo.SamePath(own, main)
	if foreign && guarded == "" && why == "" {
		fmt.Fprintf(stdout, "profile: refused %s is not your repository (%s is %s): its own dispatcher or the owner sets its profile\n", main, beckRepoEnv, own)
		return 1
	}
	if valueFile {
		from := main
		if foreign { // the caller's file, not one of the other repository
			from = own
		}
		if value, err = repo.ReadCheckedFile(from, rest[3], "--value-file"); err != nil {
			fmt.Fprintln(stdout, "profile: refused", err)
			return 1
		}
		if why, guarded, ask = profileSetRefusal(key, value); why != "" {
			fmt.Fprintf(stdout, "profile: refused %s\n", why)
			return 1
		}
	}
	path := filepath.Join(main, ".horde", "profile.md")
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stdout, "profile: refused no %s: run horde init first\n", path)
		return 1
	}
	if ask || foreign {
		return profileAsk(profileChange{main: main, path: path, key: guarded, value: strings.TrimSpace(value), before: string(data), foreign: foreign}, stdout, stderr)
	}
	text, old, line, readKey := profileSetText(string(data), key, value)
	// the readers take the first line starting with the key (repo.ProfileLine): a set they would not see is refused
	if got, ok := repo.ProfileLine([]byte(text), readKey); !ok || got != profileReadForm(line) {
		fmt.Fprintf(stdout, "profile: refused the readers would read %q for %s, not the written %q: edit %s by hand\n", got, readKey, line, path)
		return 1
	}
	if err := repo.WriteAtomic(path, []byte(text)); err != nil {
		fmt.Fprintln(stdout, "profile: refused", err)
		return 1
	}
	fmt.Fprintf(stdout, "profile: %s: %s -> %s\n", profileKey(key), old, value)
	if err := profileLog(main, profileKey(key), old, value, tellRow{}); err != nil {
		fmt.Fprintln(stdout, "profile: written, but the dispatcher log row failed:", err)
		return 1
	}
	return 0
}

// profileChange is a guarded key's new value on its way through the owner's window.
type profileChange struct {
	main, path, key, value string
	before                 string // the profile text the window is made from
	foreign                bool   // main is not the calling dispatcher's repository
	after, old             string // the profile text to write, the value it replaces
}

// check makes the text to write and reads the new value back with the code that later uses it (dockerPatterns,
// repo.ParsePostAcceptPaths with path.Match, repo.ParseRegenerable, beckEntryCheck, checkShip). It refuses TODO,
// non-lowercase none, comments (<!--), reader spelling mismatches, and surrounding quotes on command or path keys.
// With the repository's dispatcher on, beckPlanFirst must pass on that text too: a yes must not leave it refusing.
// It writes nothing.
func (c *profileChange) check() (plan *beckPlan, err error) {
	switch {
	case strings.HasPrefix(c.value, "TODO") || strings.EqualFold(c.value, "none") && c.value != "none":
		return nil, fmt.Errorf("%s: %q is no value: write none to close it", c.key, c.value)
	case strings.Contains(c.value, "<!--"):
		return nil, fmt.Errorf("%s: a value holds no comment (<!--): the readers cut it off", c.key)
	}
	var line string
	c.after, c.old, line, _ = profileSetText(c.before, c.key, c.value)
	got, _ := repo.ProfileLine([]byte(c.after), c.key) // by the readers' spelling, not by the line's own
	seen := got == profileReadForm(line)
	switch c.key { // these are read by their exact line
	case "Docker", "Code dirs", "Open dirs":
		seen = profileField(c.after, c.key) == c.value
	}
	if !seen {
		return nil, fmt.Errorf("the readers would not read %q for %s: another line of %s or its form is in the way, edit it by hand", c.value, c.key, c.path)
	}
	switch c.key {
	case "Ship command", "Regenerable", "Post-accept paths": // what runs or matches must be what the window shows
		if repo.Unquote(c.value) != c.value {
			return nil, fmt.Errorf("%s: the readers drop quotes around the whole value: write it without them", c.key)
		}
	}
	switch c.key {
	case "Ship command":
		err = c.checkShip()
	case "Docker":
		if c.value != "none" {
			_, err = dockerPatterns(c.after)
		}
	case "Post-accept paths":
		globs := repo.ParsePostAcceptPaths([]byte(c.after))
		if len(globs) == 0 && c.value != "none" {
			err = fmt.Errorf("Post-accept paths: %q names no path", c.value)
		}
		for _, g := range globs {
			if g = strings.TrimSuffix(g, "/**"); err == nil {
				if _, bad := path.Match(g, ""); bad != nil {
					err = fmt.Errorf("Post-accept paths: %q is no valid pattern: %v", g, bad)
				}
			}
		}
	case "Regenerable":
		_, err = repo.ParseRegenerable([]byte(c.after))
	case "Code dirs", "Open dirs":
		entries := profileList(c.value)
		if len(entries) == 0 && c.value != "none" {
			err = fmt.Errorf("%s: %q holds no entry", c.key, c.value)
		}
		for _, e := range entries {
			if err == nil {
				err = beckEntryCheck(e)
			}
		}
	}
	if err != nil || !strings.EqualFold(profileField(c.after, beckKey(c.after)), "on") {
		return nil, err
	}
	p, err := beckPlanFirst(c.main, beckMode{window: true, text: c.after})
	return &p, err
}

// checkShip reads the new Ship command as horde ship does (it reads a file) and refuses a value it would read differently.
func (c *profileChange) checkShip() error {
	dir, err := os.MkdirTemp("", "horde-profile-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "profile.md")
	if err := os.WriteFile(file, []byte(c.after), 0o600); err != nil {
		return err
	}
	if got := ship.ShipCommand(file); got != c.value && c.value != "none" {
		return fmt.Errorf("Ship command: horde ship would read %q, not %q: put the command in a script", got, c.value)
	}
	return nil
}

// profileChecks counts the checks still running, one left behind by the time limit too: the command never waits for it, a
// test does before its directories go.
var profileChecks sync.WaitGroup

// profileAsk sets a guarded key after the owner's click in a window (askOwner), whoever proposes it: a dispatcher, a
// session or a terminal. Before the yes nothing is written; after it only if the profile is still the one the window was
// made from. Threat model as for horde allow: a careless agent, not a cheating one.
func profileAsk(c profileChange, stdout, stderr io.Writer) int {
	deadline := time.Now().Add(allowLimit)
	refuse := func(err error) int {
		fmt.Fprintf(stdout, "profile: refused %v; nothing was asked or written\n", err)
		return 1
	}
	type prepared struct {
		c            profileChange
		profile      string
		me           tellRow
		who, caption string
		window       string
		err          error
	}
	ready := make(chan prepared, 1)
	profileChecks.Add(1)
	go func() { // it only reads
		defer profileChecks.Done()
		r := prepared{c: c}
		r.profile, r.me, r.who, r.caption, r.window, r.err = r.c.prepare(stderr)
		ready <- r
	}()
	var r prepared
	select {
	case r = <-ready:
	case <-time.After(time.Until(deadline) - allowDialog - allowReserve):
		return refuse(errors.New("the checks left too little time to ask"))
	}
	if r.err != nil {
		return refuse(r.err)
	}
	c = r.c
	if err := askOwner(stderr, r.who, "May this key be set in the repository's horde profile?", r.caption, r.window, allowDialog, allowReserve, deadline); err != nil {
		fmt.Fprintf(stdout, "profile: refused %s: the owner did not say yes: %v; nothing was written\n", c.key, err)
		return 1
	}
	type result struct {
		out     string
		code    int
		restart bool
	}
	done := make(chan result, 1)
	go func() {
		var out bytes.Buffer
		code, restart := c.apply(r.me, &out)
		done <- result{out.String(), code, restart}
	}()
	var x result
	select {
	case x = <-done:
		fmt.Fprint(stdout, x.out)
	case <-time.After(time.Until(deadline)): // a hung git
		fmt.Fprintf(stdout, "profile: not finished in time: read %s in %s to tell whether it was written\n", c.key, c.path)
		return 1
	}
	if x.restart {
		told := make(chan string, 1)
		go func() { told <- profileRestarts("profile", c.main, r.profile, r.me) }()
		select {
		case s := <-told:
			fmt.Fprint(stdout, s)
		case <-time.After(time.Until(deadline)):
			fmt.Fprintln(stdout, "profile: the sessions could not be listed in time: a running dispatcher there needs a restart")
		}
	}
	return x.code
}

// prepare finds who asks (refusing a non-sessionOwn repository that has a session in another agent-deck profile via
// otherProfile), refuses hidden characters, tabs or joiners, checks the change, and builds the window text showing the
// caller, path, key, old/new values, key description, and restart note when the dispatcher is on.
func (c *profileChange) prepare(stderr io.Writer) (profile string, me tellRow, who, caption, window string, err error) {
	fail := func(err error) (string, tellRow, string, string, string, error) { return "", me, "", "", "", err }
	if profile, me, err = askingSession(stderr); err != nil {
		return fail(err)
	}
	who = "a terminal"
	if me.ID != "" {
		if !plainTitle(me.Title) {
			return fail(errors.New("the calling session's title is over 200 characters or holds a control character"))
		}
		who = fmt.Sprintf("session %s (agent-deck profile %s)", me.Title, profile)
	}
	if c.foreign && me.ID == "" {
		return fail(fmt.Errorf("%s is not your repository, and the calling session cannot be told", c.main))
	}
	if me.ID != "" && !sessionOwn(c.main, me) { // a plain session too: no window from one agent-deck profile into another
		var all []deck.DeckSession
		if err := deck.ListAll(&all); err != nil {
			return fail(errors.New("the agent-deck sessions cannot be listed"))
		}
		if otherProfile(c.main, profile, all) {
			return fail(fmt.Errorf("%s belongs to another agent-deck profile than this session's", c.main))
		}
	}
	for _, s := range []string{c.main, c.value} { // a tab would pass for spaces; neither a path nor a value needs an emoji's joiners
		if strings.ContainsAny(s, "\t\n\r"+joiners) || strings.ContainsFunc(s, hidden) {
			return fail(fmt.Errorf("%+q holds a character the window would not show", s))
		}
	}
	plan, err := c.check()
	if err != nil {
		return fail(err)
	}
	old := c.old
	if old == "" {
		old = "not set"
	} else if strings.ContainsAny(old, "\t\r"+joiners) || strings.ContainsFunc(old, hidden) {
		old = fmt.Sprintf("%+q", old)
	}
	opens := ""
	for _, g := range profileGuarded {
		if g.key == c.key {
			opens = g.opens
		}
	}
	window = fmt.Sprintf("Repository: %s\nKey: %s\n\nOld value: %s\nNew value: %s\n\n%s", c.main, c.key, old, c.value, opens)
	if plan != nil {
		window += "\n\nThe settings of its dispatcher are made anew; a running one takes them at its next start."
	}
	caption = fmt.Sprintf("Asked by %s.\nThe new value has %d characters, the text %d lines: scroll to read all of it.", who, utf8.RuneCountInString(c.value), 1+strings.Count(window, "\n"))
	return profile, me, who, caption, window, nil
}

// apply re-runs check and requires unchanged profile bytes after the owner's yes, writes the key, then writeSettings
// for a dispatcher that is on (a failure there prints that the key was written and exits 1). restart is true for keys
// that go into those files (all except Post-accept paths and Regenerable), so live dispatchers need a restart.
func (c profileChange) apply(me tellRow, stdout io.Writer) (code int, restart bool) {
	stop := func(format string, a ...any) (int, bool) {
		fmt.Fprintf(stdout, "profile: refused "+format+"; nothing was written\n", a...)
		return 1, false
	}
	if main, err := beckMain(c.main); err != nil || main != c.main {
		return stop("%s is no longer the repository the window showed", c.main)
	}
	plan, err := c.check() // the tree may have changed too: the settings are made from what is there now
	if err != nil {
		return stop("it changed since the window: %v", err)
	}
	if now, err := os.ReadFile(c.path); err != nil || string(now) != c.before {
		return stop("%s changed since the window: run the command again", c.path)
	}
	if err := repo.WriteAtomic(c.path, []byte(c.after)); err != nil {
		return stop("%v", err)
	}
	old := c.old
	if plan != nil {
		// by the key, not by what the files held: they may be newer already than a dispatcher that still runs
		restart = c.key != "Post-accept paths" && c.key != "Regenerable"
		plan.yes = true
		if err := plan.writeSettings(); err != nil {
			fmt.Fprintf(stdout, "profile: %s was written (%s -> %s), but the dispatcher's settings and role files were not: %v; its next start makes them anew\n", c.key, old, c.value, err)
			code, restart = 1, false
		}
	}
	if code == 0 {
		fmt.Fprintf(stdout, "profile: %s: %s -> %s\n", c.key, old, c.value)
	}
	if err := profileLog(c.main, c.key, old, c.value, me); err != nil {
		fmt.Fprintln(stdout, "profile: written, but the dispatcher log row failed:", err)
		code = 1
	}
	return code, restart
}

// sessionOwn tells whether main is the calling session's own repository: the one HORDE_BECK_REPO names, else the one it sits
// in. Never by the current directory, as spawnOwn does: that one refuses, this one permits, and a cd must not.
func sessionOwn(main string, me tellRow) bool {
	if own := os.Getenv(beckRepoEnv); own != "" {
		return repo.SamePath(own, main)
	}
	at, _ := repo.MainCheckout(repo.RealPath(me.Path))
	return me.Path != "" && at != "" && repo.SamePath(at, main)
}

// profileRestarts names the live dispatchers of main, which run with the settings from before the change, and who restarts
// them: horde spawn --restart refuses the caller's own repository and another agent-deck profile. me is empty for a terminal.
// Each line starts with prefix. "For certain": whether a live session reads a changed --settings file by itself is not checked.
func profileRestarts(prefix, main, profile string, me tellRow) string {
	owner := "the owner runs horde dispatcher --on " + beckQuote(main)
	d, sessions, err := beckSessions(main, "", "", false)
	if err != nil {
		return fmt.Sprintf("%s: the sessions could not be listed: a running dispatcher there takes the new settings for certain after a restart: %s\n", prefix, owner)
	}
	own := spawnOwn(main) != "" || sessionOwn(main, me)
	var out strings.Builder
	elsewhere := false
	for _, s := range sessions {
		if live, err := d.Live(s); err == nil && !live {
			continue
		}
		if me.ID != "" && s.Profile != profile { // nothing of another profile is named
			elsewhere = true
			continue
		}
		part := ""
		p := s.Title
		if trimmed, ok := strings.CutSuffix(p, "-dispatcher"); ok {
			p = trimmed
		} else {
			p = strings.TrimSuffix(p, "-beck")
		}
		if p != filepath.Base(main) {
			part = " --name " + strings.TrimPrefix(p, filepath.Base(main)+"-")
		}
		how := fmt.Sprintf("horde spawn %s%s --restart --message-file <file>", beckQuote(main), part)
		if own {
			how = fmt.Sprintf("a coordinator of another repository runs %s, or %s", how, owner)
		}
		fmt.Fprintf(&out, "%s: dispatcher session %s (%s) takes the new settings for certain after a restart: %s\n", prefix, s.Title, s.ID, how)
	}
	if elsewhere {
		fmt.Fprintf(&out, "%s: a dispatcher there in another agent-deck profile takes the new settings for certain after a restart: %s\n", prefix, owner)
	}
	return out.String()
}

// profileReadForm is line as repo.ProfileLine returns it.
func profileReadForm(line string) string {
	got, _ := repo.ProfileLine([]byte(line), "")
	return got
}

// profileLog appends a profile-set row to <data dir>/beck/log.jsonl when the repository has a beck (its settings file); me is
// the session that asked for the owner's yes, empty for a terminal and for a value that needed none.
func profileLog(main, key, old, value string, me tellRow) error {
	data, err := repo.DataDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(data, "beck")
	if _, err := os.Stat(filepath.Join(dir, beckID(main)+".json")); os.IsNotExist(err) {
		return nil // no beck settings, no beck to audit
	} else if err != nil {
		return err
	}
	fields := map[string]string{"time": time.Now().Format(time.RFC3339), "repo": main, "event": "profile-set",
		"key": key, "old": old, "new": value}
	if me.ID != "" {
		fields["session"], fields["title"] = me.ID, me.Title
	}
	row, _ := json.Marshal(fields)
	return beckAppend(dir, row)
}
