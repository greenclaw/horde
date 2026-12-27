package horde

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
)

const beckUsage = "usage: horde dispatcher [--name <part>] [--on|--off [--session <id> [--force]]|--settings-only|--profile <agent-deck profile>] [dir] [-- agent-deck launch flags]\n       --name <part> ([a-z0-9-]+) titles the dispatcher <repo>-<part>-dispatcher; with --on/--off it switches that dispatcher only (not with --session or --settings-only)\n       --session names a session whose title is not a dispatcher title of the repository only together with --force\n       horde beck is the old name of horde dispatcher"

// beckRenameNote is what horde beck, the old name of horde dispatcher, prints on stderr first.
const beckRenameNote = `horde: "horde beck" is now "horde dispatcher"; the old name will be removed later`

// ponytail: no leading dash, so "--name --on" never reads a flag as the part
var beckPartRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// beckGroupRe is what beckGroup compares two group names without.
var beckGroupRe = regexp.MustCompile(`[^\p{L}\p{M}\p{N}]+`)

// beckTitle is the agent-deck title of main's beck: <repo>-dispatcher, or <repo>-<part>-dispatcher with a part name. The
// user-facing name of the beck is dispatcher (owner, 2026-12-17); the code keeps beck. The name changes the title only:
// every beck of a repository has the same settings, role text and sandbox.
func beckTitle(main, part string) string {
	return beckTitleSuffix(main, part, "-dispatcher")
}

// beckOldTitle is the title a beck got before the rename (<repo>-beck, <repo>-<part>-beck); such sessions still run.
func beckOldTitle(main, part string) string {
	return beckTitleSuffix(main, part, "-beck")
}

func beckTitleSuffix(main, part, suffix string) string {
	if part == "" {
		return filepath.Base(main) + suffix
	}
	return filepath.Base(main) + "-" + part + suffix
}

// isBeckTitle tells whether title is one of main's beck titles, old (-beck) or new (-dispatcher).
func isBeckTitle(main, title string) bool {
	part, ok := strings.CutPrefix(title, filepath.Base(main)+"-")
	if !ok {
		return false
	}
	for _, suffix := range []string{"-dispatcher", "-beck"} {
		if part == suffix[1:] {
			return true
		}
		if p, ok := strings.CutSuffix(part, suffix); ok && beckPartRe.MatchString(p) {
			return true
		}
	}
	return false
}

// beckKey is the profile key that holds the beck's state: Dispatcher, or Beck in a profile with a Beck: line and no
// Dispatcher: line (written before the rename).
func beckKey(text string) string {
	if !profileHas(text, "Dispatcher") && profileHas(text, "Beck") {
		return "Beck"
	}
	return "Dispatcher"
}

// profileHas tells whether text has a column-0 "Key:" line.
func profileHas(text, key string) bool {
	for _, line := range strings.Split(text, "\n") {
		if k, _, ok := strings.Cut(line, ":"); ok && k == key {
			return true
		}
	}
	return false
}

// beckName reads the value of --name at args[i] ("--name <part>" or "--name=<part>"): the part, the index of its last word,
// and whether args[i] is the flag at all; a missing or bad part is "" with ok true.
func beckName(args []string, i int) (part string, next int, ok bool) {
	a := args[i]
	switch {
	case a == "--name" && i+1 < len(args):
		part, next = args[i+1], i+1
	case a == "--name":
		return "", i, true
	case strings.HasPrefix(a, "--name="):
		part, next = strings.TrimPrefix(a, "--name="), i
	default:
		return "", i, false
	}
	if !beckPartRe.MatchString(part) {
		return "", next, true
	}
	return part, next, true
}

// beckExcluded run outside the sandbox (they need the network, the keychain, agent-deck's state or, horde menu, the tmux socket). Every entry is an exact
// subcommand prefix: a generic "horde *", "agent-deck *" or "gh *" would let the beck switch its own restriction off, launch an
// unrestricted session or write code through gh. Never bare "git *": git apply, checkout and stash pop write tracked files.
// "horde beck" is not listed, so inside the sandbox it cannot write the profile or the settings; "horde profile" writes the
// profile, the keys that define or bypass the restriction only after the owner's yes in a window (profile_cmd.go).
// Claude Code matches an entry against the whole Bash call (permission-rule syntax; every command of a compound call must
// match; a redirect, a cd or $(...) keeps the call sandboxed, documented). Observed on 2.1.345 (BECK-SBX): a line with
// "git -C <dir>" never matches, not even an entry with the literal dir, and neither does a line holding a backtick or $(,
// quoted or escaped (double quotes, $name, |, ; and > inside single quotes do match); a subagent's Bash honours the same entries. So there is no "git -C" entry: the beck fetches and pushes in the
// tree itself (a sandboxed git -C fetch or push still reaches the remote through allowRead ~/.ssh), and a profile value with
// a backtick or $( goes through horde profile set --value-file, a feedback text through horde feedback --file.
// A new binary's beckExcluded entries (and an updated role text, including the Docker sentence from beckPlanFirst) reach
// the files of an existing dispatcher at its next start, at `horde dispatcher --on` and at `horde init --all`
// (beckRefresh), which horde's ship and the documented update run; a running session takes them for certain after a restart.
var beckExcluded = []string{
	"horde report *", "horde ship *", "horde close *", "horde done *", "horde adopt *", "horde tasks *", "horde status *",
	"horde send *", "horde take *", "horde feedback *", "horde remind *", "horde launch *", "horde spawn *", "horde allow *", "horde tell *", "horde mail *", "horde digest *", "horde version",
	"horde ask *", "horde answer *", "horde reject *", "horde withdraw *", "horde questions *", "horde questions",
	"horde gate *", "horde critique *", "horde review *", "horde model *", "horde profile *", "horde menu *", "horde sync *", "horde sync", "horde docker *",
	"agent-deck list *", "agent-deck session send *", "agent-deck session output *", "agent-deck session show *",
	"agent-deck session children *", "agent-deck session current *", "agent-deck inbox drain *",
	"gh pr create *", "gh pr view *", "gh pr list *", "gh pr checks *", "gh issue *", "gh run view *", "gh run list *",
	"git push *", "git fetch *",
}

var anyCommentRe = regexp.MustCompile(`\s*<!--.*?-->`)

// profileField is the value of a column-0 "Key:" line: comments cut, and the "TODO (default: X)" that syncProfile appends
// for a template key with a default read as X. "" when the key is missing.
func profileField(text, key string) string {
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok || k != key {
			continue
		}
		return profileFieldValue(v)
	}
	return ""
}

// profileRawTODO says whether the column-0 "Key:" line's value, comments cut, starts with TODO (a "TODO (default: X)"
// included, which profileField reads as X).
func profileRawTODO(text, key string) bool {
	for _, line := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && k == key {
			return strings.HasPrefix(strings.TrimSpace(anyCommentRe.ReplaceAllString(v, "")), "TODO")
		}
	}
	return false
}

// profileFieldValue is a profile value as profileField reads it: comments cut, "TODO (default: X)" read as X.
func profileFieldValue(v string) string {
	v = strings.TrimSpace(anyCommentRe.ReplaceAllString(v, ""))
	if rest, ok := strings.CutPrefix(v, "TODO (default:"); ok {
		v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), ")"))
	}
	return v
}

// profileList splits a comma-separated profile value; TODO, none and empty give no entries.
func profileList(v string) []string {
	if strings.HasPrefix(v, "TODO") || strings.EqualFold(v, "none") {
		return nil
	}
	var out []string
	for _, e := range strings.Split(v, ",") {
		if e = strings.Trim(strings.TrimSpace(e), "`"); e != "" {
			out = append(out, e)
		}
	}
	return out
}

// setProfileKey rewrites the "Key:" line to "Key: value" (keeping its comments but horde init's derived marker) or appends it.
func setProfileKey(text, key, value string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if k, _, ok := strings.Cut(line, ":"); ok && k == key {
			lines[i] = key + ": " + value + keptComments(line)
			return strings.Join(lines, "\n")
		}
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text + key + ": " + value + "\n"
}

// beckPlan is what a launch needs from the profile and the tree, plus the classification the run writes to the profile
// (beckWriteClassified) once every other check has passed.
type beckPlan struct {
	main, id, settings, role string
	code                     []string
	profile, classified      string // classified: the profile text with the new entries, "" when none
	read                     string // the profile text the classification was made from
	addCode, addOpen         []string
	keyOn                    string    // the Dispatcher (or Beck) key a first start writes as on; "" when it does not
	key, keyValue            string    // the profile's Dispatcher (or Beck) key and its value before the run
	open, deny               []string  // deny: every entry the settings close (beckDenies)
	settingsText, roleText   []byte    // what writeSettings puts into settings and role
	fresh                    []derived // the profile lines horde init will write first; nil when the profile exists
	window, yes              bool      // made for a window of the owner's (beckMode.window); the owner said yes to it
}

// beckMode is what a run lets beckPlanFirst do.
type beckMode struct {
	forceOn  bool // skips the "Dispatcher: on" check (--on validates before it flips the key)
	classify bool // the owner's start, --on and horde allow, never horde spawn: sorts the tracked top-level entries neither list names into the lists (beckClassify) instead of refusing, a TODO Code dirs read as an empty list
	todoOn   bool // the owner's launching start only: reads a TODO Dispatcher key as on and plans its write as on
	// horde allow and horde profile set only: the plan is shown to the owner before anything is written, so a dispatcher may ask for one, and a
	// repository without a profile is planned with the one horde init would write
	window bool
	// horde profile set's window: the profile as it would be, planned instead of the file on disk; "" for the file
	text string
	// horde init --all only (beckRefresh): the Claude config directories whose settings are closed and checked, in this
	// order, and those of them that are the dispatcher's own, otherwise open to it; nil for beckConfigDirs, all its own
	configDirs, ownDirs []string
}

// beckCacheRoot is the directory the sandbox lets a dispatcher write (probed 2026-12-18); the same form on every platform.
const beckCacheRoot = "/private/tmp/claude"

func beckCacheDir(main string) string {
	return filepath.Join(beckCacheRoot, "horde-dispatcher-"+beckID(main))
}

// beckID names the repository's files in <data dir>/beck.
func beckID(main string) string {
	return strings.Trim(report.NonAlnumRe.ReplaceAllString(strings.ToLower(filepath.Base(main)), "-"), "-") + "-" + repo.Sum(main)[:6]
}

// beckMain finds the main checkout of dir's repository.
func beckMain(dir string) (string, error) {
	common, err := repo.CommonDir(dir)
	if err != nil {
		return "", err
	}
	return repo.RealPath(filepath.Dir(common)), nil
}

// beckPrepare checks the profile and the tree, then regenerates the settings and role files (beckMode has the flags); a
// classification is written by the caller, with beckWriteClassified.
func beckPrepare(main string, forceOn, classify bool) (beckPlan, error) {
	return beckPrepareFirst(main, beckMode{forceOn: forceOn, classify: classify})
}

// beckPrepareFirst is beckPlanFirst and the write of the settings and role files.
func beckPrepareFirst(main string, m beckMode) (beckPlan, error) {
	p, err := beckPlanFirst(main, m)
	if err != nil {
		return p, err
	}
	return p, p.writeSettings()
}

// beckPlanFirst runs every check on the profile and the tree, on the lists as a classification leaves them, and writes
// nothing (a profile that is not on disk like that yet passes through a temporary file, since internal/ship reads files).
// A classifying run treats a TODO Code dirs as empty, keeps .horde first when rewriting a TODO Open dirs, and (with
// todoOn) reads a TODO Dispatcher/Beck key as on. Explicit none Code dirs refuses in every run, empty or TODO Code dirs
// only in a run that does not classify (or when classification leaves nothing closed), and Dispatcher: off only without
// forceOn. Writes are refused when HORDE_BECK_REPO is set unless window is true. The role text adds
// `gh pr create --head <branch>` only when Ship command is an explicit none, the wait only when it is pr-merge, and picks its Docker sentence from
// dockerPatterns.
func beckPlanFirst(main string, m beckMode) (beckPlan, error) {
	p := beckPlan{main: main, id: beckID(main), window: m.window}
	profile := filepath.Join(main, ".horde", "profile.md")
	p.profile = profile
	shipFile := profile
	data, err := os.ReadFile(profile)
	planned := m.text != ""
	switch {
	case planned:
		data = []byte(m.text)
	case m.window && errors.Is(err, os.ErrNotExist):
		p.fresh = deriveLines(main)
		data, planned = []byte(applyDerived(profileMD, p.fresh)), true
	}
	if planned {
		dir, terr := os.MkdirTemp("", "horde-plan-")
		if terr != nil {
			return p, terr
		}
		defer os.RemoveAll(dir)
		shipFile = filepath.Join(dir, "profile.md")
		err = os.WriteFile(shipFile, data, 0o600)
	}
	if err != nil {
		return p, fmt.Errorf("no %s: run horde init first", profile)
	}
	text := string(data)
	key := beckKey(text)
	p.key, p.keyValue = key, profileField(text, key)
	if m.todoOn && profileRawTODO(text, key) {
		p.keyOn = key
	} else if !m.forceOn && !strings.EqualFold(p.keyValue, "on") {
		return p, fmt.Errorf("%s is off in %s: run horde dispatcher --on", key, profile)
	}
	nothing := fmt.Errorf("Code dirs is TODO or empty in %s: a dispatcher with nothing closed is the old coordinator", profile)
	// a classifying run reads a TODO Code dirs (its "(default: x)" too) as empty: every tracked entry is classified
	if !m.classify || !profileRawTODO(text, "Code dirs") {
		p.code = profileList(profileField(text, "Code dirs"))
	}
	// an explicit none is the owner's word, not a first setup: it refuses in every run
	if (!m.classify || strings.EqualFold(profileField(text, "Code dirs"), "none")) && len(p.code) == 0 {
		return p, nothing
	}
	open := []string{"docs", ".horde"}
	if v := profileField(text, "Open dirs"); v != "" {
		open = profileList(v)
	}
	if p.addCode, p.addOpen, err = beckClassify(main, profile, p.code, open, m); err != nil {
		return p, err
	}
	p.code, open = append(p.code, p.addCode...), append(open, p.addOpen...)
	if len(p.code) == 0 {
		return p, nothing
	}
	if len(p.addCode)+len(p.addOpen) > 0 || p.keyOn != "" {
		// refused before the settings files are written: a dispatcher never rewrites them for a profile it may not write
		if os.Getenv("HORDE_BECK_REPO") != "" && !m.window {
			return p, fmt.Errorf("HORDE_BECK_REPO is set, so the caller is a dispatcher, which never writes %s: the owner runs horde dispatcher", profile)
		}
		p.read, p.classified = text, text
		if len(p.addCode) > 0 {
			p.classified = setProfileKey(p.classified, "Code dirs", listValue(p.code))
		}
		// an empty list is not written: "Open dirs:" with no value would read as docs, .horde next time
		if openTODO := profileRawTODO(text, "Open dirs"); len(p.addOpen) > 0 || openTODO && len(open) > 0 {
			if i := slices.Index(open, ".horde"); openTODO && i > 0 { // as horde init writes it: .horde first
				open = append([]string{".horde"}, slices.Delete(open, i, i+1)...)
			}
			p.classified = setProfileKey(p.classified, "Open dirs", listValue(open))
		}
		if p.keyOn != "" {
			p.classified = setProfileKey(p.classified, p.keyOn, "on")
		}
	}
	p.open = open
	deny, err := beckDenies(main, profile, p.code, open)
	if err != nil {
		return p, err
	}
	p.deny = deny
	if err := beckCommandCheck(main, profile, ship.ShipCommand(shipFile), data, deny); err != nil {
		return p, err
	}
	configDirs, ownDirs, read := m.configDirs, m.ownDirs, m.configDirs
	if configDirs == nil {
		configDirs = beckConfigDirs()
		ownDirs = configDirs
		read = configDirs[max(0, len(configDirs)-1):] // the one Claude Code reads
	}
	if err := beckProjectSettings(main, read); err != nil {
		return p, err
	}
	data2, err := repo.DataDir()
	if err != nil {
		return p, err
	}
	dir := repo.RealPath(filepath.Join(data2, "beck"))
	p.settings, p.role = filepath.Join(dir, p.id+".json"), filepath.Join(dir, p.id+".md")
	if strings.ContainsAny(p.settings, " \t") {
		return p, fmt.Errorf("settings path %s has whitespace: agent-deck stores --settings as a split string", p.settings)
	}
	others, err := beckOthers(main, ownDirs)
	if err != nil {
		return p, err
	}
	out, err := json.MarshalIndent(beckSettings(main, dir, deny, others, configDirs), "", "  ")
	if err != nil {
		return p, err
	}
	p.settingsText = append(out, '\n')
	shipNone := ""
	if ship.ShipCommandNone(shipFile) {
		shipNone = "With Ship command none, push the task branch in its own tree and open the pull request with gh pr create --head <branch>; the project's own ship script runs sandboxed and may fail on git files of other worktrees.\n"
	}
	if ship.ShipCommand(shipFile) == "pr-merge" {
		shipNone = "With Ship command pr-merge, horde ship itself waits for the checks, up to an hour, and merges the pull request at the accepted head: run it in the background, and horde gate too when Ship by gate is on.\n"
	}
	docker := "Docker is closed to you here: give the clean-up of containers and images to an executor, or propose this project's name patterns with horde profile set Docker \"clean-up <pattern>\" (the owner answers in a window); do not ask the owner to type docker commands.\n"
	if _, err := dockerPatterns(text); err == nil {
		docker = "What your executors left in Docker you clean up yourself with horde docker list, horde docker stop <container>... and horde docker remove <container, image name:tag, volume or network>... (this project's names only, volumes and networks only of task trees, a removed volume is gone for good, and a removed container takes its unnamed volumes with it; one bare command per line; raw docker runs sandboxed and fails); do not ask the owner to type docker commands.\n"
	}
	p.roleText = fmt.Appendf(nil, "You are the dispatcher of %s (%s), launched by horde dispatcher.\n"+
		"Product code is closed to you in every tree of this repository (%s, and every untracked entry Open dirs does not list; one created after this start is not covered): the session's sandbox and permission rules refuse any write there, so do not try. To have an untracked or ignored directory opened, run horde profile set \"Open dirs\" \"<current list>, <dir>\" (the current list stands in .horde/profile.md): it asks the owner in a window.\n"+
		"Hand code changes to executors: write the brief with the delegate skill, then run horde launch <task dir> --harness claude|kimi|agy. No other way of launching an executor is open to you.\n"+
		"Work for another repository goes to that repository's dispatcher: when none runs, start it (or wake a stopped one) with horde spawn <repo dir> --message-file <handover file>; the files of other repositories are closed to you. Where the owner has not allowed it yet, horde allow <repo dir>... [--sessions-only <repo dir>...] asks the owner once, in a window; a stopped session that is no dispatcher starts again with horde spawn <repo dir> --session <title> --message-file <file under .horde/>. A live one that must take new settings restarts with --restart added to either command (refused while it is busy).\n"+
		"A profile key only the owner may set (Docker, Post-accept paths, Regenerable, Ship command, Code dirs, Open dirs) you propose with horde profile set <key> <value> [--dir <repo dir>]: it asks the owner in a window; do not ask them to edit the file. Every command that opens such a window (horde allow, horde profile set, horde tell --profile) waits up to 5 minutes for the click: run it with a Bash timeout of 420000 ms.\n"+
		"A message to another live Claude session of your own agent-deck profile goes as horde tell <title> -m <text> (short, no backtick, $(, # or ;) or --message-file <file under .horde/> (raw agent-deck send runs sandboxed and fails), of another profile with --profile <p> and a file; an executor gets messages only through horde send <task dir> -m <text> (same limits) or <file>.\n"+
		"Commands run outside the sandbox only when the command line starts with them: run horde gate, critique, review, model and ship bare, with an absolute task path, never inside a cd subshell, after a variable assignment or with &.\n"+
		"Ship through horde ship <task dir> (it pushes the branch, opens the PR and runs the profile's Ship command outside the sandbox); the project's ship script started any other way runs sandboxed and fails.\n"+shipNone+docker+
		"A line holding git -C, a backtick or $( stays sandboxed: run git fetch and git push in the tree itself, and give a profile value with a backtick or $( as horde profile set <key> --value-file <file under .horde/>, and a feedback text with a backtick or $(, or a long one, as horde feedback --file <file under .horde/>.\n"+
		"Never run git merge, pull, checkout, reset or rebase in any tree (the permission rules refuse them): horde sync updates the main checkout.\n"+
		"A change to a user-level skill (~/.claude/skills), a hook or managed settings goes to the claude-policy session with horde tell; a skill a repository owns (delegate: horde) goes to that repository's dispatcher; never to another peer session.\n"+
		"An owner question goes to horde ask <text> (horde ask --file <file under .horde/> for a backtick, $( or #) before you put it to the owner; the owner's answer goes to horde answer <id> <text> or horde reject <id> <option> - <reason>, and the memory line it prints you write yourself.\n"+
		"The owner switches this experiment off with horde dispatcher --off (every dispatcher of this repository; one dispatcher with --name <part>).\n", filepath.Base(main), main, strings.Join(p.code, ", "))
	return p, nil
}

// writeSettings writes the plan's settings and role files, those of a plan made for the owner's window only after the yes.
func (p beckPlan) writeSettings() error {
	if p.window && !p.yes {
		return errors.New("the owner has not said yes: nothing written")
	}
	if err := os.MkdirAll(filepath.Dir(p.settings), 0o700); err != nil {
		return err
	}
	if err := repo.WriteAtomic(p.settings, p.settingsText); err != nil {
		return err
	}
	return repo.WriteAtomic(p.role, p.roleText)
}

// beckConfigDirs are the Claude Code user-scope directories whose settings the beck must not write or inherit: the default
// ~/.claude and, when set, $CLAUDE_CONFIG_DIR (the one Claude Code actually reads).
func beckConfigDirs() []string {
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".claude"))
	}
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" && (len(dirs) == 0 || filepath.Clean(d) != dirs[0]) {
		dirs = append(dirs, filepath.Clean(d))
	}
	return dirs
}

// beckProjectSettings refuses a start whose settings already reopen what the beck's settings close: settings arrays merge
// across scopes, so sandbox.excludedCommands there frees a command from the sandbox, and an Edit, Write or NotebookEdit
// allow rule is the permission side of the same thing. It reads the user-scope settings.json of each of configDirs (at a
// start the one Claude Code reads, $CLAUDE_CONFIG_DIR, else ~/.claude; at a refresh every one the file names), the main
// tree's .claude/settings*.json and those one level under .worktrees/ (the depth the deny globs cover). A file it cannot
// read or parse refuses the start: an unchecked file would fail open.
func beckProjectSettings(main string, configDirs []string) error {
	var files []string
	for _, pattern := range []string{filepath.Join(main, ".claude", "settings*.json"), filepath.Join(main, ".worktrees", "*", ".claude", "settings*.json")} {
		got, err := filepath.Glob(pattern)
		if err != nil {
			return fmt.Errorf("cannot list %s: %v", pattern, err)
		}
		files = append(files, got...)
	}
	for _, dir := range configDirs {
		user := filepath.Join(dir, "settings.json")
		if _, err := os.Stat(user); !errors.Is(err, os.ErrNotExist) { // any other outcome, a permission error included, goes to the read below
			files = append(files, user)
		}
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("cannot read %s: %v: the dispatcher cannot tell what it allows", f, err)
		}
		var s struct {
			Sandbox struct {
				ExcludedCommands []any `json:"excludedCommands"`
			}
			Permissions struct {
				Allow []string `json:"allow"`
			}
		}
		if err := json.Unmarshal(data, &s); err != nil {
			return fmt.Errorf("%s is not valid JSON (%v): the dispatcher cannot tell what it allows", f, err)
		}
		if len(s.Sandbox.ExcludedCommands) > 0 {
			return fmt.Errorf("%s sets sandbox.excludedCommands: those commands would run outside the dispatcher's sandbox; remove the key", f)
		}
		for _, a := range s.Permissions.Allow {
			if strings.HasPrefix(a, "Edit") || strings.HasPrefix(a, "Write") || strings.HasPrefix(a, "NotebookEdit") {
				return fmt.Errorf("%s allows %q in permissions.allow: remove the entry", f, a)
			}
		}
	}
	return nil
}

func beckMatches(entries []string, name string) bool {
	for _, e := range entries {
		if ok, _ := filepath.Match(e, name); ok || e == name {
			return true
		}
	}
	return false
}

// beckSettings is the --settings file: the closed entries (beckDenies) are denied in the main checkout and in every
// worktree under .worktrees/ (the sandbox covers Bash and what it starts, the Edit deny rules cover Edit, Write and
// NotebookEdit), and so are the main checkout's git hooks and config and the restriction's own inputs: the profile and
// <data dir>/beck. others (beckOthers) are closed to the file tools only: the sandbox's write list already refuses a shell
// write there. The settings files of configDirs are denied to both. It reopens only ~/.ssh (allowRead), premise-check.json (allowWrite), and enables
// enableWeakerNetworkIsolation (macOS trust service for gh); env sets HORDE_BECK_REPO, UV_CACHE_DIR and GOCACHE.
func beckSettings(main, beckDir string, closed, others, configDirs []string) map[string]any {
	var deny, edit []string
	for _, tree := range []string{main, filepath.Join(main, ".worktrees", "*")} {
		for _, e := range closed {
			// both forms for every entry: a file, a directory, a glob and a path that does not exist yet (a worktree's go.mod)
			// cannot be told apart from the main tree, and a rule that matches nothing fails open
			p := filepath.Join(tree, e)
			deny = append(deny, p)
			edit = append(edit, "Edit(/"+p+")", "Edit(/"+filepath.Join(p, "**")+")")
		}
		// project settings merge with the --settings file: a beck that could write one could add an excluded command
		s := filepath.Join(tree, ".claude", "settings*.json")
		deny, edit = append(deny, s), append(edit, "Edit(/"+s+")")
	}
	for _, dir := range configDirs {
		s := filepath.Join(dir, "settings*.json")
		deny, edit = append(deny, s), append(edit, "Edit(/"+s+")")
	}
	for _, g := range beckGitDenies {
		p := filepath.Join(main, g)
		deny, edit = append(deny, p), append(edit, "Edit(/"+p+")", "Edit(/"+filepath.Join(p, "**")+")")
	}
	profile := filepath.Join(main, ".horde", "profile.md")
	deny = append(deny, profile, beckDir)
	edit = append(edit, "Edit(/"+profile+")", "Edit(/"+filepath.Join(beckDir, "**")+")")
	for _, d := range others {
		edit = append(edit, "Edit(/"+d+")")
	}
	fs := map[string]any{"denyWrite": deny}
	// Claude Code hides credential files from sandboxed commands; only ~/.ssh is reopened (owner, 2026-12-11), so a sandboxed
	// git over ssh finds its keys and config. The other credential directories stay hidden: never credentials preset none.
	if home, err := os.UserHomeDir(); err == nil {
		fs["allowRead"] = []string{filepath.Join(home, ".ssh")}
		// the premise check's record (claude-managed-settings' SessionStart hook asks until it exists; BECK-PREMISE,
		// 2026-12-13): that one file, never its directory, which also holds pipe-guard.jsonl. A single-file entry also
		// lets the write create the file (probed on Claude Code 2.1.346).
		fs["allowWrite"] = []string{beckPremise(home)}
	}
	return map[string]any{
		"sandbox": map[string]any{
			"enabled": true, "failIfUnavailable": true, "allowUnsandboxedCommands": false,
			"filesystem":       fs,
			"excludedCommands": beckExcluded,
			"network":          map[string]any{"allowLocalBinding": true},
			// the macOS trust service (com.apple.trustd.agent): without it a sandboxed Go program such as gh fails every TLS
			// check with x509 OSStatus -26276. Claude Code documents it as a possible exfiltration path; the excluded gh
			// subcommands already reach GitHub outside the sandbox, so it adds a channel, not a capability.
			"enableWeakerNetworkIsolation": true,
		},
		"permissions": map[string]any{"deny": append(edit, beckGitDeny()...)},
		// horde spawn refuses the beck's own repository by it
		// private caches the sandbox lets it write: uv and go fail on their default ones (2026-12-18); no executor builds from them
		"env": map[string]any{beckRepoEnv: main,
			"UV_CACHE_DIR": filepath.Join(beckCacheDir(main), "uv"),
			"GOCACHE":      filepath.Join(beckCacheDir(main), "go-build")},
	}
}

// beckPremise is the one file under home the sandbox lets a dispatcher write.
func beckPremise(home string) string {
	return filepath.Join(home, ".local", "share", "claude-managed-settings", "premise-check.json")
}

// beckGitSubs are the git subcommands that write a work tree (or its index or HEAD); a dispatcher never runs them
// (2026-12-17: a sandboxed git merge --ff-only wrote the open entries, was refused on the closed ones and left the main
// checkout half-updated). horde sync is its way to update the main checkout.
var beckGitSubs = []string{"merge", "pull", "checkout", "switch", "reset", "rebase", "restore", "stash", "cherry-pick", "revert",
	"am", "clean", "apply", "rm", "mv", "read-tree", "checkout-index", "worktree", "sparse-checkout", "bisect", "submodule"}

// beckGitDeny are the permissions.deny rules for beckGitSubs: git <sub> (a trailing " *" also matches the bare command),
// git -C <dir> <sub> with and without arguments (a rule with a middle wildcard matches no bare command). Best effort: a
// deny rule matches the command text, so git -c k=v <sub> and sh -c '...' pass (probed on Claude Code 2.1.351, 2026-12-17:
// env git, /usr/bin/git, VAR=x git, timeout, command and compound lines were refused). The space after <sub> keeps git merge-base and
// git merge-tree allowed; git -C <dir> <other> ... <sub> ... (a word equal to <sub> later on the line) is refused too.
//
// git fetch and git push run outside the sandbox (beckExcluded), so their options that name a program to run are denied
// too (observed 2026-12-20: git fetch --upload-pack='<command>' . ran it). Each prefix is the shortest abbreviation git
// 2.54.0 accepts, so the longer spellings and --opt=value match as well. No git -C form: such a line stays sandboxed.
// Claude Code 2.1.353 also refused a double-quoted --upload-pack= and one split by a backslash (probed 2026-12-21).
func beckGitDeny() []string {
	var out []string
	for _, s := range beckGitSubs {
		out = append(out, "Bash(git "+s+" *)", "Bash(git -C * "+s+" *)", "Bash(git -C * "+s+")")
	}
	for _, o := range []string{"fetch --upl", "push --rece", "push --e"} {
		sub, opt, _ := strings.Cut(o, " ")
		out = append(out, "Bash(git "+sub+" "+opt+"*)", "Bash(git "+sub+" * "+opt+"*)")
	}
	return out
}

// beckWriteClassified writes the entries beckPrepare classified into the profile (atomically; nothing when none), one
// stdout line per entry and one naming the file, and a classify row in <data dir>/beck/log.jsonl. A failed write
// refuses, naming the profile and the lines it would have held.
func beckWriteClassified(p beckPlan, stdout io.Writer) error {
	if p.classified == "" {
		return nil
	}
	if p.window && !p.yes {
		return errors.New("the owner has not said yes: nothing written")
	}
	if os.Getenv("HORDE_BECK_REPO") != "" && !p.yes {
		return fmt.Errorf("HORDE_BECK_REPO is set, so the caller is a dispatcher, which never writes %s: the owner runs horde dispatcher", p.profile)
	}
	var lines []string
	for _, key := range []string{"Code dirs", "Open dirs", p.keyOn} {
		if key != "" {
			lines = append(lines, key+": "+profileField(p.classified, key))
		}
	}
	// ponytail: a re-read, not a lock; the window left is the read-to-rename of one write
	if now, err := os.ReadFile(p.profile); err != nil {
		return fmt.Errorf("cannot read %s again before the write: %v: nothing written; add these lines by hand: %s", p.profile, err, strings.Join(lines, "; "))
	} else if string(now) != p.read {
		return fmt.Errorf("%s changed during this run: nothing written; run horde dispatcher again", p.profile)
	}
	if err := repo.WriteAtomic(p.profile, []byte(p.classified)); err != nil {
		return fmt.Errorf("cannot write %s: %v; add these lines by hand: %s", p.profile, err, strings.Join(lines, "; "))
	}
	for _, n := range p.addCode {
		fmt.Fprintf(stdout, "dispatcher: %s -> closed (Code dirs)\n", n)
	}
	for _, n := range p.addOpen {
		fmt.Fprintf(stdout, "dispatcher: %s -> open (Open dirs)\n", n)
	}
	if p.keyOn != "" {
		fmt.Fprintf(stdout, "dispatcher: %s -> on\n", p.keyOn)
	}
	fmt.Fprintf(stdout, "dispatcher: wrote %s\n", p.profile)
	if len(p.addCode)+len(p.addOpen) == 0 { // only the key went on: no classify row, as before
		return nil
	}
	data, err := repo.DataDir()
	if err == nil {
		row, _ := json.Marshal(struct {
			Time  string   `json:"time"`
			Repo  string   `json:"repo"`
			Event string   `json:"event"`
			Code  []string `json:"code"`
			Open  []string `json:"open"`
		}{time.Now().Format(time.RFC3339), p.main, "classify", p.addCode, p.addOpen})
		err = beckAppend(filepath.Join(data, "beck"), row)
	}
	if err != nil {
		fmt.Fprintf(stdout, "dispatcher: classify log row not written: %v\n", err)
	}
	return nil
}

// beckLog appends one row to <data dir>/beck/log.jsonl: when the restriction was launched, switched on or off.
func beckLog(main, event, session, title string) error {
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
		Session string `json:"session"`
		Title   string `json:"title"`
	}{time.Now().Format(time.RFC3339), main, event, session, title})
	return beckAppend(dir, row)
}

// beckAppend appends one JSON row to <dir>/log.jsonl.
func beckAppend(dir string, row []byte) error {
	return repo.AppendLine(filepath.Join(dir, "log.jsonl"), append(row, '\n'))
}

// beckSessions are the repository's dispatcher sessions: every dispatcher title (<repo>-dispatcher and each
// <repo>-<part>-dispatcher, plus old -beck titles), or with part only that dispatcher's titles, or with id that session;
// with a path in the main checkout or under it.
func beckSessions(main, id, part string, force bool) (*deck.Deck, []deck.DeckSession, error) {
	d, err := deck.ReadDeck()
	if err != nil {
		return nil, nil, err
	}
	var out []deck.DeckSession
	for _, s := range d.All {
		p := repo.RealPath(s.Path)
		byTitle := part == "" && isBeckTitle(main, s.Title) || part != "" && (s.Title == beckTitle(main, part) || s.Title == beckOldTitle(main, part))
		if (id == "" && byTitle || id != "" && s.ID == id) && (p == main || strings.HasPrefix(p, main+string(filepath.Separator))) {
			if id != "" && !force && !isBeckTitle(main, s.Title) { // an executor's id must not be switched by mistake
				return nil, nil, fmt.Errorf("session %s is titled %q, not a dispatcher title of %s: pass --force to switch it anyway", s.ID, s.Title, filepath.Base(main))
			}
			out = append(out, s)
		}
	}
	return d, out, nil
}

var beckSafeRe = regexp.MustCompile(`^[A-Za-z0-9/._+-]+$`)

// beckQuote single-quotes s for a command line the owner copies, unless every character is shell-safe.
func beckQuote(s string) string {
	if beckSafeRe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// runBeck handles `horde dispatcher [--name <part>] [--on|--off [--session <id> [--force]]|--settings-only|--profile <p>]
// [dir] [-- agent-deck launch flags]`. Old alias `horde beck` calls this after printing beckRenameNote on stderr;
// internal names keep beck. It launches a coordinator restricted by beckSettings (title <repo>-dispatcher or
// <repo>-<part>-dispatcher) or switches existing dispatcher sessions on/off via beckSwitch. Only a launch (not --on,
// --off, or --settings-only) calls beckWarnLeads.
func runBeck(args []string, stdout, stderr io.Writer) int {
	var mode, dir string
	var pass []string
	for i, a := range args {
		if a == "--" {
			pass, args = args[i+1:], args[:i]
			break
		}
	}
	var session, part, profile string
	var force bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		if p, next, ok := beckName(args, i); ok {
			if p == "" || part != "" {
				fmt.Fprintln(stderr, beckUsage)
				return 64
			}
			part, i = p, next
			continue
		}
		switch {
		case a == "--session" && i+1 < len(args) && args[i+1] != "":
			i++
			session = args[i]
		case strings.HasPrefix(a, "--session=") && a != "--session=": // an empty id would read as no --session: --on would flip as a first beck
			session = strings.TrimPrefix(a, "--session=")
		case a == "--profile" && i+1 < len(args) && args[i+1] != "" && !strings.HasPrefix(args[i+1], "-"):
			i++
			profile = args[i]
		case strings.HasPrefix(a, "--profile=") && a != "--profile=" && !strings.HasPrefix(a, "--profile=-"):
			profile = strings.TrimPrefix(a, "--profile=")
		case a == "--force":
			force = true
		case a == "--on" || a == "--off" || a == "--settings-only":
			if mode != "" {
				fmt.Fprintln(stderr, beckUsage)
				return 64
			}
			mode = a
		case strings.HasPrefix(a, "-") || dir != "":
			fmt.Fprintln(stderr, beckUsage)
			return 64
		default:
			dir = a
		}
	}
	if dir == "" {
		dir = "."
	}
	if (session != "" || force) && (mode != "--on" && mode != "--off" || session == "") || part != "" && (session != "" || mode == "--settings-only") || profile != "" && mode != "" {
		fmt.Fprintln(stderr, beckUsage)
		return 64
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		fmt.Fprintln(stderr, "horde dispatcher:", err)
		return 1
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stdout, "dispatcher: refused "+format+"\n", a...)
		return 1
	}
	main, err := beckMain(abs)
	if err != nil {
		return fail("%v", err)
	}
	switch mode {
	case "--off":
		return beckSwitch(main, false, session, part, force, stdout, fail)
	case "--on":
		return beckSwitch(main, true, session, part, force, stdout, fail)
	}
	return beckStart(main, abs, beckTitle(main, part), profile, false, false, pass, mode == "--settings-only", stdout, stderr, fail)
}

// beckStart checks the tree and the profile, writes the settings and launches the beck of main titled title in abs with the
// extra agent-deck flags pass (or only prints the settings path), in the agent-deck profile deck.CallerProfile resolves
// from profileFlag (foreign: main is another repository, horde spawn; restart: its --restart). Shared by horde beck and horde spawn.
// For a non-foreign start, an existing session titled <repo>[-<part>]-dispatcher or -beck (any state) is
// refused with the stop/remove/restart hint, naming horde tell --profile (never raw agent-deck session send) when the
// caller is in another profile; a message flag (beckMessage) across profiles is also refused. Before launching, it prints
// beckWarnLeads warnings for other live non-executor coordinators in the repository. The session starts in beckGroup's
// agent-deck group, unless pass names another (agent-deck takes the last -g).
func beckStart(main, abs, title, profileFlag string, foreign, restart bool, pass []string, settingsOnly bool, stdout, stderr io.Writer, fail func(string, ...any) int) int {
	abs = repo.RealPath(abs)
	if abs != main && !strings.HasPrefix(abs, filepath.Join(main, ".worktrees")+string(filepath.Separator)) {
		return fail("a dispatcher runs in the main checkout or a tree under %s/.worktrees, not in %s", main, abs)
	}
	p, err := beckPrepareFirst(main, beckMode{classify: !foreign, todoOn: !foreign && !settingsOnly})
	if err != nil {
		return fail("%v", err)
	}
	if settingsOnly {
		if err := beckWriteClassified(p, stdout); err != nil {
			return fail("%v", err)
		}
		fmt.Fprintln(stdout, p.settings)
		return 0
	}
	profile, err := deck.CallerProfile(profileFlag, main, foreign, stderr)
	if err != nil {
		return fail("%v", err)
	}
	crossing := false // the calling session is in another profile: a message to there goes only through horde tell
	if foreign || beckMessage(pass) {
		own, err := deck.SessionProfile()
		if err != nil {
			return fail("%v", err)
		}
		crossing = own != "" && own != profile
	}
	if crossing && !foreign {
		return fail("a message for a dispatcher in agent-deck profile %s, another one than this session's: start it without the message, then: %s", profile, crossTell(title, profile, "<file under .horde/>"))
	}
	// agent-deck silently drops a launch whose title exists (any state): a handover would be lost behind exit 0; a beck
	// started before the rename still runs under its old title, and a second coordinator must not join it
	old := strings.TrimSuffix(title, "-dispatcher") + "-beck"
	rows, err := beckRows(profile)
	if err != nil {
		return fail("%v", err)
	}
	group := beckGroup(main, rows)
	found := slices.DeleteFunc(rows, func(r beckRow) bool { return r.Title != title && r.Title != old })
	if foreign && len(found) > 0 { // horde spawn: pass is -message-file <file>
		return spawnExisting(p, found, pass[1], crossing, restart, stdout, stderr, fail)
	}
	if crossing {
		return spawnCrossing(title, profile, pass[1], fail)
	}
	for _, s := range found {
		restart := ""
		if live, err := s.live(); err == nil && !live {
			restart = fmt.Sprintf("; to start it again, agent-deck -p %s session restart %s", profile, beckQuote(s.Title))
		}
		send := fmt.Sprintf("agent-deck -p %s session send %s", profile, s.Title)
		// from a session of another profile, or of one that cannot be read, never the raw send: it passes no border check
		if own, err := deck.SessionProfile(); err != nil || own != "" && own != profile {
			send = crossTell(s.Title, profile, "<file under .horde/>")
		}
		return fail("session %s exists (state %s): agent-deck -p %s session stop %s; agent-deck -p %s remove %s; to hand work to a running dispatcher, %s instead%s",
			s.Title, s.Status, profile, s.Title, profile, s.Title, send, restart)
	}
	if err := beckWriteClassified(p, stdout); err != nil {
		return fail("%v", err)
	}
	beckWarnLeads(main, profile, stdout)
	launch := append([]string{"launch", "-c", "claude", "-t", title, "-g", group,
		"-model", "opus", "-effort", "high", "-no-parent", "-json", "-extra-arg", "--settings", "-extra-arg", p.settings,
		"-instructions-file", p.role}, pass...)
	out, err := deck.Run(".", deck.DeckArgs(profile, append(launch, abs)...)...)
	if err != nil {
		return fail("%v", err)
	}
	fmt.Fprintln(stdout, out)
	var row struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(out), &row)
	event := "launch"
	if foreign { // horde spawn: no consent of its own, or it would undo a revoke that came during the launch (beckConsents)
		event = "spawn"
	}
	if err := beckLog(main, event, row.ID, title); err != nil {
		fmt.Fprintln(stderr, "horde dispatcher: log:", err)
	}
	fmt.Fprintf(stdout, "dispatcher: launched with %s\n", p.settings)
	return 0
}

// beckMessage tells whether agent-deck launch flags carry a first message.
// ponytail: agent-deck's own message flags; a prompt hidden in -c, -cmd or -extra-arg needs a cheating caller.
func beckMessage(flags []string) bool {
	return slices.ContainsFunc(flags, func(f string) bool {
		name, _, _ := strings.Cut(f, "=")
		return strings.HasPrefix(name, "-") && slices.Contains([]string{"m", "message", "message-file", "startup-query"}, strings.TrimLeft(name, "-"))
	})
}

// beckRow is a session as agent-deck -p <profile> list --json gives it.
type beckRow struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Path      string   `json:"path"`
	Group     string   `json:"group"`
	Tool      string   `json:"tool"`
	Status    string   `json:"status"`
	Substate  string   `json:"substate"`
	ExtraArgs []string `json:"extra_args"`
	profile   string
}

func (r beckRow) session() deck.DeckSession {
	return deck.DeckSession{ID: r.ID, Title: r.Title, Path: r.Path, Profile: r.profile}
}

// live asks deck.Live, which reads the profile's statuses itself.
func (r beckRow) live() (bool, error) {
	return (&deck.Deck{Profiles: map[string]deck.DeckProfile{}, Reread: true}).Live(r.session())
}

// beckGroup is the agent-deck group a dispatcher of main starts in: the one all of main's sessions in rows share (path in
// the main checkout or a tree under it, any state; a repository nested there is another one), else the directory name. A
// group agent-deck gives by default says nothing about the repository: for a path the parent folder's name, for a tree in
// the hidden .worktrees its own name (extractGroupPath in agent-deck's source, read 2026-12-24); an executor inherits its
// lead's, so main's default counts for a tree too. my-sessions holds the sessions without a group (DefaultGroupPath).
// Compared by letters and digits of any script, without case: agent-deck keeps the folder's spelling in a default group, but writes "-" for a
// space, a slash or a dot in one it creates by name (sanitizeGroupName, CreateGroup).
func beckGroup(main string, rows []beckRow) string {
	group, own := "", filepath.Base(main)
	plain := func(s string) string { return beckGroupRe.ReplaceAllString(strings.ToLower(s), "-") }
	for _, r := range rows {
		p := repo.RealPath(r.Path)
		if p != main && !strings.HasPrefix(p, main+string(filepath.Separator)) {
			continue
		}
		if at, _ := repo.MainCheckout(p); !repo.SamePath(at, main) {
			continue
		}
		parent := filepath.Dir(r.Path)
		defaults := []string{"my-sessions", plain(filepath.Base(filepath.Dir(main))), plain(filepath.Base(parent))}
		if filepath.Base(parent) == ".worktrees" {
			defaults = append(defaults, plain(filepath.Base(r.Path)))
		}
		if r.Group == "" || group != "" && r.Group != group || slices.Contains(defaults, plain(r.Group)) {
			return own
		}
		group = r.Group
	}
	if group == "" {
		return own
	}
	return group
}

// beckRows are the sessions of profile, in any state.
func beckRows(profile string) ([]beckRow, error) {
	out, err := deck.Run(".", deck.DeckArgs(profile, "list", "--json")...)
	var rows []beckRow
	if err == nil {
		err = json.Unmarshal([]byte(out), &rows)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot list agent-deck sessions: %v", err)
	}
	var ids []string
	for i := range rows {
		rows[i].profile = profile
		ids = append(ids, rows[i].ID)
	}
	if err := deck.CheckOwnRow(profile, ids); err != nil {
		return nil, err
	}
	return rows, nil
}

// beckWarnLeads prints one warning line per other live coordinator session of main's repository (executors excepted) in
// profile, the repository's own dispatchers excepted: two coordinators could brief and integrate the same code. A warning only; a failed read is one line too.
func beckWarnLeads(main, profile string, stdout io.Writer) {
	d, err := deck.ReadDeck()
	var leads []deck.DeckSession
	if err == nil {
		leads, err = deck.LeadSessionsIn(main, profile, d, func(f string, a ...any) {
			fmt.Fprintf(stdout, "dispatcher: warning: %s\n", fmt.Sprintf(f, a...))
		})
	}
	if err != nil {
		fmt.Fprintf(stdout, "dispatcher: warning: could not list the repository's sessions: %v\n", err)
		return
	}
	for _, s := range leads {
		if isBeckTitle(main, s.Title) { // several dispatchers of one repository (--name) are a supported setup
			continue
		}
		own := ""
		if s.ID == os.Getenv("AGENTDECK_INSTANCE_ID") {
			own = " (this session)"
		}
		fmt.Fprintf(stdout, "dispatcher: warning: another coordinator session is live in this repository: %s%s (%s, profile %s); retire it (agent-deck -p %s session stop %s) or hand its work over to the dispatcher\n",
			s.Title, own, s.ID, s.Profile, s.Profile, s.Title)
	}
}

// beckSetKey sets the profile's Dispatcher (or Beck) key to value and returns its name.
func beckSetKey(main, value string, stdout io.Writer) (string, error) {
	profile := filepath.Join(main, ".horde", "profile.md")
	data, err := os.ReadFile(profile)
	if err != nil {
		return "", fmt.Errorf("no %s: run horde init first", profile)
	}
	key := beckKey(string(data))
	if err := repo.WriteAtomic(profile, []byte(setProfileKey(string(data), key, value))); err != nil {
		return "", err
	}
	fmt.Fprintf(stdout, "dispatcher: %s: %s in %s\n", key, value, profile)
	return key, nil
}

// beckRestrict gives session s the settings and role text of p; they take effect at its next start.
func beckRestrict(s deck.DeckSession, p beckPlan) error {
	return errors.Join(s.Run(".", "session", "set", s.ID, "extra-args", "--", "--settings", p.settings),
		s.Run(".", "session", "set", s.ID, "instructions-file", p.role))
}

// beckSwitch flips Dispatcher (or Beck when no Dispatcher: line exists; not with --name, which leaves the repository-wide
// key alone) in the profile and moves the repository's dispatcher sessions (old -beck titles included, or the one named
// by --name or --session): on sets --settings and the role text, off clears both (agent-deck session set), then a live
// session force-restarts and its conversation continues. It exits 1 without flipping when no session matches, except --on
// without --session and --name while no dispatcher session exists, which flips the key on, writes an on log row with an
// empty session, notes that no session was restricted, and names `horde dispatcher <dir>`. A session that could not be
// set or restarted is named, the others are still switched, the profile stays flipped, and the exit code is 1.
func beckSwitch(main string, on bool, id, part string, force bool, stdout io.Writer, fail func(string, ...any) int) int {
	event, value := "off", "off"
	var p beckPlan
	if on {
		event, value = "on", "on"
		var err error
		if p, err = beckPrepare(main, true, true); err != nil {
			return fail("%v", err)
		}
	}
	// find the sessions first: a switch that reaches none must not flip the profile, or the owner believes a session is restricted
	d, sessions, err := beckSessions(main, id, part, force)
	if err != nil {
		return fail("dispatcher sessions: %v", err)
	}
	// --on with no session yet is the first beck's way in: the flip restricts nothing, and the output says so
	firstOn := len(sessions) == 0 && on && id == "" && part == ""
	if len(sessions) == 0 && !firstOn {
		fmt.Fprintf(stdout, "dispatcher: no dispatcher session matched %s in %s; pass a session id: horde dispatcher --%s --session <id>\n", beckTitle(main, part), main, event)
		return 1
	}
	if err := beckWriteClassified(p, stdout); err != nil {
		return fail("%v", err)
	}
	// Beck: is repository-wide: one named beck switched off must not refuse every later start, so --name leaves it as it is
	key := "Dispatcher"
	if part == "" {
		if key, err = beckSetKey(main, value, stdout); err != nil {
			return fail("%v", err)
		}
	}
	if on {
		beckIgnoredLine(p, stdout)
	}
	if firstOn {
		if err := beckLog(main, event, "", ""); err != nil {
			fmt.Fprintf(stdout, "dispatcher: log row not written: %v\n", err)
		}
		fmt.Fprintf(stdout, "dispatcher: %s is on; no dispatcher session was restricted (no dispatcher session titled %s or %s-<part>-dispatcher in %s); start one: horde dispatcher %s\n", key, beckTitle(main, ""), filepath.Base(main), main, beckQuote(main))
		return 0
	}
	code := 0
	for _, s := range sessions {
		live, lerr := d.Live(s)
		var err error
		if on {
			err = errors.Join(beckRestrict(s, p), lerr)
		} else {
			err = errors.Join(s.Run(".", "session", "set", s.ID, "extra-args", ""), s.Run(".", "session", "set", s.ID, "instructions-file", ""), lerr)
		}
		if err == nil && live {
			err = s.Run(".", "session", "restart", "--force", s.ID)
		}
		if err != nil {
			fmt.Fprintf(stdout, "dispatcher: session %s (%s): %v; set extra-args and instructions-file and restart it by hand\n", s.ID, s.Title, err)
			code = 1
			continue
		}
		if err := beckLog(main, event, s.ID, s.Title); err != nil { // the on row is the owner's consent for horde spawn
			fmt.Fprintf(stdout, "dispatcher: log row not written: %v\n", err)
		}
		fmt.Fprintf(stdout, "dispatcher: session %s (%s) %s", s.ID, s.Title, map[bool]string{true: "restricted", false: "unrestricted"}[on])
		fmt.Fprintln(stdout, map[bool]string{true: ", restarted", false: ", not running: takes effect at its next start"}[live])
	}
	return code
}
