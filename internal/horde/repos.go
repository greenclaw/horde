package horde

// The registry of repositories that use horde: `<data dir>/repos`, one main-checkout path per line.
// `horde init` adds its repository; `horde init --all` refreshes every one, the files of its dispatcher included.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
)

// register adds the main checkout of the repository that holds dir, unless it is already listed.
func register(dir string) error {
	common, err := repo.CommonDir(dir)
	if err != nil {
		return err
	}
	main := repo.Canon(filepath.Dir(common))
	repos, err := repo.ReadRepos()
	if err != nil {
		return err
	}
	for _, r := range repos {
		if repo.Canon(r) == main {
			return nil
		}
	}
	path, err := repo.ReposFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	line := main + "\n"
	last := make([]byte, 1)
	st, err := f.Stat()
	if err == nil && st.Size() > 0 {
		if _, err = f.ReadAt(last, st.Size()-1); err == nil && last[0] != '\n' {
			line = "\n" + line
		}
	}
	if err == nil { // an unread last byte could glue two paths
		_, err = f.WriteString(line)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func printActions(actions []string, stdout io.Writer) {
	if len(actions) == 0 {
		fmt.Fprintln(stdout, "up to date")
	}
	printDone(actions, stdout)
}

// printDone prints the actions a failed init completed before its error, without "up to date".
func printDone(actions []string, stdout io.Writer) {
	for _, a := range actions {
		fmt.Fprintln(stdout, a)
	}
}

// runInit handles `init [dir]` and `init --all`. For a single repository it registers the main checkout in
// <data dir>/repos; when stdin and stdout are terminals (isTerminal) it asks for each derived line in profile order.
// A run that creates profile.md ends with the next step: `agent-deck [-p <profile>] launch <main checkout> -c claude`
// (profile from deck.PrintedProfile: the caller's profile, literal `<profile>` with choices or error when unresolved,
// or no `-p` when agent-deck has no profile or is not installed), how to open the session and an example sentence.
func runInit(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "--all" {
		return initAll(stdout, stderr)
	}
	if len(args) > 1 {
		return 64
	}
	dir := "."
	if len(args) == 1 {
		dir = args[0]
	}
	var ask func(tmpl string, lines []derived) []derived
	if f, ok := stdout.(*os.File); ok && isTerminal(f) && isTerminal(os.Stdin) {
		ask = func(tmpl string, lines []derived) []derived { return askProfile(os.Stdin, stdout, tmpl, lines) }
	}
	common, err := repo.CommonDir(dir)
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	main := filepath.Dir(common)
	_, statErr := os.Lstat(filepath.Join(main, ".horde", "profile.md"))
	actions, err := initRepoAsk(dir, ask)
	if err != nil {
		printDone(actions, stdout)
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if err := register(dir); err != nil {
		fmt.Fprintln(stderr, "horde: warning: cannot record the repository in the registry:", err)
	}
	printActions(actions, stdout)
	if errors.Is(statErr, os.ErrNotExist) {
		// commands and keys: https://github.com/asheshgoplani/agent-deck#quick-start
		agentDeck := "agent-deck"
		profile, note := deck.PrintedProfile(main)
		if note != "" {
			agentDeck, note = "agent-deck -p "+profile, note+"\n"
		} else if profile != "" {
			agentDeck += " -p " + beckQuote(profile)
		}
		fmt.Fprintf(stdout, "\nnext: start a Claude Code session here in agent-deck (only there does it hear that an executor finished):\n"+
			"  %s launch %s -c claude\n%s"+
			"open it: run %s, pick the session, press Enter (Ctrl+Q detaches), and type, for example:\n"+
			"  delegate ticket 12\n", agentDeck, beckQuote(main), note, agentDeck)
	}
	return 0
}

// initAll refreshes every registered repository and its dispatcher's files (beckRefresh); a path that is gone or has no
// .horde/ is skipped and stays listed. What a dispatcher's files refuse never changes the exit code: one repository must not
// fail every ship.
func initAll(stdout, stderr io.Writer) int {
	repos, err := repo.ReadRepos()
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if len(repos) == 0 {
		fmt.Fprintln(stdout, "no repositories registered; run horde init in each one once")
		beckUnregistered(repos, stdout)
		return 0
	}
	code := 0
	for _, r := range repos {
		fmt.Fprintln(stdout, r)
		if st, err := os.Stat(filepath.Join(r, ".horde")); err != nil || !st.IsDir() {
			fmt.Fprintf(stdout, "skipped: %s: no .horde/ there\n", r)
			continue
		}
		common, err := repo.CommonDir(r)
		if err != nil {
			fmt.Fprintf(stderr, "horde: %s: %v\n", r, err) // exit code stays: one broken entry must not fail every ship
		}
		if err != nil || repo.Canon(filepath.Dir(common)) != repo.Canon(r) {
			fmt.Fprintf(stdout, "skipped: %s: not the main checkout of a git repository\n", r)
			continue
		}
		actions, err := initRepo(r)
		if err != nil {
			printDone(actions, stdout)
			fmt.Fprintf(stderr, "horde: %s: %v\n", r, err)
			code = 1
			continue
		}
		printActions(actions, stdout)
		beckRefresh(r, stdout, stderr)
	}
	beckUnregistered(repos, stdout)
	return code
}

// beckRefresh rewrites the settings and role files of the dispatcher of r's repository when this binary's start (horde
// spawn's: nothing classified, the profile not written) would write others, and names the running sessions to restart, never
// restarting one. Silent without a settings file, with the dispatcher off and with files that are current; every other
// reason not to write is one line, and the old files stay. The denies for Claude config directories come from the
// environment, here that of whoever runs the update: a directory the old file names keeps its place, and stays the
// dispatcher's (its settings closed and checked, the rest of it open) unless the old file closes it whole; one only the
// updater uses gets the same denies and check for its settings, and is opened no further (beckClosedWhole).
// Known gap: in a ship the files of horde's own dispatcher are made before its main checkout is pulled (scripts/ship), so
// what the pull changes there reaches them at the next update.
func beckRefresh(r string, stdout, stderr io.Writer) {
	for range 3 {
		if !beckRefreshOnce(r, stdout, stderr) {
			return
		}
	}
	fmt.Fprintln(stdout, "dispatcher settings not refreshed: changed meanwhile: run horde init --all again")
}

// beckRefreshOnce is one try of beckRefresh; changed, with nothing written or printed, when the profile or the settings
// file changed since it read them: a horde profile set, a start or --on made the files from newer lists than this plan.
func beckRefreshOnce(r string, stdout, stderr io.Writer) (changed bool) {
	not := func(format string, a ...any) {
		fmt.Fprintf(stdout, "dispatcher settings not refreshed: "+format+"\n", a...)
	}
	main, err := beckMain(r)
	if err != nil {
		not("%v", err)
		return false
	}
	dir, err := beckDir()
	if err != nil {
		not("%v", err)
		return false
	}
	path := filepath.Join(dir, beckID(main)+".json")
	oldText, old, err := beckReadSettings(path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	profile := filepath.Join(main, ".horde", "profile.md")
	data, perr := os.ReadFile(profile) // one that cannot be read is beckPlanFirst's refusal
	if perr == nil && !strings.EqualFold(profileField(string(data), beckKey(string(data))), "on") {
		return false
	}
	on := "horde dispatcher --on " + beckQuote(main)
	if err != nil {
		not("%v: the owner's %s makes the file anew", err, on)
		return false
	}
	dirs := beckDeniedConfigDirs(old, main)
	own := slices.DeleteFunc(slices.Clone(dirs), func(d string) bool { return beckClosedWhole(old, d) })
	for _, d := range beckConfigDirs() {
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	p, err := beckPlanFirst(main, beckMode{configDirs: dirs, ownDirs: own})
	var unsorted beckUnsorted
	if errors.As(err, &unsorted) {
		text := string(data)
		not("%s", beckUnsortedLine(main, profileField(text, "Code dirs"), profileField(text, "Open dirs"), unsorted, on))
		return false
	} else if err != nil {
		not("%v", err)
		return false
	}
	oldRole, err := os.ReadFile(p.role)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		not("%v", err)
		return false
	}
	sameRole := err == nil && bytes.Equal(oldRole, p.roleText)
	if sameRole && bytes.Equal(oldText, p.settingsText) {
		return false
	}
	var next map[string]any
	if err := json.Unmarshal(p.settingsText, &next); err != nil {
		not("%v", err)
		return false
	}
	// ponytail: a re-read, not a lock, as in beckWriteClassified; the window left is the read-to-rename of one write
	for path, was := range map[string][]byte{profile: data, path: oldText} {
		if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, was) {
			return true
		}
	}
	if err := p.writeSettings(); err != nil { // the settings file may be written already: the next update would not name the restart
		not("%v: the owner's %s makes both files anew", err, on)
		return false
	}
	const done = "dispatcher settings refreshed"
	restarts := ""
	if !sameRole || !reflect.DeepEqual(beckOwnLimits(old, main, dir), beckOwnLimits(next, main, dir)) {
		if profile, me, err := askingSession(stderr); err != nil { // who asks decides which sessions may be named
			restarts = fmt.Sprintf("%s: the calling session cannot be told (%v): a running dispatcher there takes the new settings for certain after a restart: the owner runs %s\n", done, err, on)
		} else {
			restarts = profileRestarts(done, main, profile, me)
		}
	}
	if restarts == "" {
		restarts = done + "\n"
	}
	fmt.Fprint(stdout, restarts)
	return false
}

// beckUnsortedLine formats beckRefreshOnce's single-line message for unsorted tracked top-level entries: err with line
// breaks escaped, then beckUnsortedHint.
func beckUnsortedLine(main, currentCode, currentOpen string, err beckUnsorted, on string) string {
	msg := strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(err.Error())
	return msg + ": " + beckUnsortedHint(main, currentCode, currentOpen, err.names, on)
}

// beckUnsortedHint builds the tail of beckRefreshOnce's line for unsorted tracked top-level entries: first a
// horde profile set "Code dirs" command ending in ";" (with --dir so it works from anywhere, or --value-file FILE when
// the value holds a backtick, quote or "$("), then the "Open dirs" full-list note and the owner's horde dispatcher --on
// fallback. When profile set would refuse the value, it names only the old way.
func beckUnsortedHint(main, currentCode, currentOpen string, names []string, on string) string {
	old := fmt.Sprintf("the owner's %s sorts them", on)
	all := append(profileList(currentCode), names...)
	if len(all) == 0 {
		return old
	}
	for _, n := range names {
		if !safeName(n) || strings.Trim(strings.TrimSpace(n), "`") != n {
			return old
		}
	}
	for _, e := range all {
		if err := beckEntryCheck(e); err != nil {
			return old
		}
	}
	val := listValue(all)
	if strings.ContainsAny(val, "\t\n\r"+joiners) || strings.ContainsFunc(val, hidden) || strings.HasPrefix(val, "TODO") || strings.EqualFold(val, "none") {
		return old
	}
	if strings.ContainsAny(main, "\t\n\r"+joiners) || strings.ContainsFunc(main, hidden) {
		return old
	}
	openNote := `"Open dirs" takes the full list (current + new) for no product code`
	openBase := []string{"docs", ".horde"}
	if currentOpen != "" {
		openBase = profileList(currentOpen)
	}
	openAll := append(openBase, names...)
	openOK := len(openAll) > 0
	for _, e := range openAll {
		if openOK && beckEntryCheck(e) != nil {
			openOK = false
		}
	}
	if openOK {
		openVal := listValue(openAll)
		openOK = !strings.ContainsAny(openVal, "\t\n\r"+joiners+"`'\"") && !strings.Contains(openVal, "$(") &&
			!strings.ContainsFunc(openVal, hidden) && !strings.HasPrefix(openVal, "TODO") && !strings.EqualFold(openVal, "none")
		if openOK {
			openNote = fmt.Sprintf(`"Open dirs" takes the full list, e.g. %s, for no product code`, beckQuote(openVal))
		}
	}
	if strings.ContainsAny(val, "`'\"") || strings.Contains(val, "$(") {
		return fmt.Sprintf("horde profile set \"Code dirs\" --value-file FILE --dir %s; put the current list plus the new names in FILE (under .horde/), opens the owner's window (%s); the owner's %s still sorts them", beckQuote(main), openNote, on)
	}
	return fmt.Sprintf("horde profile set \"Code dirs\" %s --dir %s; opens the owner's window (%s); the owner's %s still sorts them", beckQuote(val), beckQuote(main), openNote, on)
}

// beckDir is <data dir>/beck, symlinks resolved, as beckPlanFirst names it.
func beckDir() (string, error) {
	data, err := repo.DataDir()
	return repo.RealPath(filepath.Join(data, "beck")), err
}

// beckReadSettings reads a dispatcher's settings file; one that is no JSON object with something in it is an error.
func beckReadSettings(path string) (text []byte, s map[string]any, err error) {
	if text, err = os.ReadFile(path); err != nil {
		return nil, nil, err
	}
	if err = json.Unmarshal(text, &s); err == nil && len(s) == 0 {
		err = errors.New("it holds no settings")
	}
	if err != nil {
		err = fmt.Errorf("%s is broken: %v", path, err)
	}
	return text, s, err
}

// beckDeniedConfigDirs are the directories whose settings*.json the settings s of main's dispatcher deny, but those of
// main's own trees (and a Code dirs glob of that name), which beckSettings adds itself.
func beckDeniedConfigDirs(s map[string]any, main string) []string {
	var dirs []string
	denied, _ := repo.Nested(s, "sandbox", "filesystem", "denyWrite").([]any)
	trees := filepath.Join(main, ".worktrees", "*")
	for _, v := range denied {
		p, _ := v.(string)
		if d, ok := strings.CutSuffix(p, "/settings*.json"); ok && !slices.Contains([]string{main, trees, filepath.Join(main, ".claude"), filepath.Join(trees, ".claude")}, d) {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// beckClosedWhole tells whether the settings s close dir, or a directory holding it, whole to the file tools (beckOthers):
// then it is a config directory of an updater, not the dispatcher's own.
func beckClosedWhole(s map[string]any, dir string) bool {
	deny, _ := repo.Nested(s, "permissions", "deny").([]any)
	return slices.ContainsFunc(deny, func(v any) bool {
		rule, _ := v.(string)
		p, ok := strings.CutPrefix(rule, "Edit(/")
		closed, whole := strings.CutSuffix(p, "/**)")
		return ok && whole && beckContains(closed, dir)
	})
}

// beckOwnLimits is s without the file-tool denies for directories outside main (beckOthers): a new folder beside the main
// checkout changes those in every dispatcher's file, and is no reason to restart one. It changes s.
func beckOwnLimits(s map[string]any, main, beckDir string) map[string]any {
	if permissions, ok := s["permissions"].(map[string]any); ok {
		deny, _ := permissions["deny"].([]any)
		permissions["deny"] = slices.DeleteFunc(deny, func(v any) bool {
			rule, _ := v.(string)
			p, ok := strings.CutPrefix(rule, "Edit(/")
			return ok && !strings.HasPrefix(p, main+"/") && !strings.HasPrefix(p, beckDir+"/") && !strings.HasSuffix(p, "/settings*.json)")
		})
	}
	return s
}

// beckUnregistered prints a line for each dispatcher settings file no update reaches: its repository is none of repos, or
// is one under another path than the file names (moved, with a link left); and for each it cannot read, but a registered repository's (beckRefresh names that one).
func beckUnregistered(repos []string, stdout io.Writer) {
	dir, err := beckDir()
	var files []os.DirEntry
	if err == nil {
		files, err = os.ReadDir(dir)
	}
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stdout, "dispatcher settings not refreshed: %v\n", err)
		}
		return
	}
	ids := map[string]string{} // the name of each repository's own file
	for _, r := range repos {
		main, err := beckMain(r)
		if err != nil {
			main = repo.RealPath(r)
		}
		ids[beckID(main)+".json"] = main
	}
	for _, f := range files {
		if filepath.Ext(f.Name()) != ".json" {
			continue
		}
		path := filepath.Join(dir, f.Name())
		_, s, err := beckReadSettings(path)
		main, own := repo.Str(s, "env", beckRepoEnv), ids[f.Name()]
		switch {
		case own != "" && (main == "" || repo.SamePath(own, main)): // beckRefresh's
		case main != "" && slices.ContainsFunc(repos, func(r string) bool { return repo.SamePath(r, main) }):
			fmt.Fprintf(stdout, "dispatcher settings not refreshed: %s is an older path of a registered repository (%s): a dispatcher started from it takes the current settings with horde dispatcher --on\n", main, path)
		case main != "":
			fmt.Fprintf(stdout, "dispatcher settings not refreshed: %s is not in the registry (%s): run horde init there if it still exists\n", main, path)
		case err != nil:
			fmt.Fprintf(stdout, "dispatcher settings not refreshed: %v\n", err)
		default:
			fmt.Fprintf(stdout, "dispatcher settings not refreshed: %s names no repository\n", path)
		}
	}
}
