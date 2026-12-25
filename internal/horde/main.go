// horde: installs the delegation contract into a working repository.
//
//	horde init [dir]            create or update .horde/ in the main checkout of the repo that holds dir, and register it
//	horde init --all            the same for every registered repository
//	horde report new|put|check  skeleton and validation of a task's report.json
//	horde ship <task> [<pr>]    push and open the PR when no number is given, run the project's ship command for accepted work and record the result;
//	                            `--keep` first skips the cleanup (run `horde done <task>` later)
//	horde commit <task dir> -m <message> [--from <dir>]  commit the lead's Post-accept paths edits in the task's tree, or the files of <dir> put there first (never pushes)
//	horde critique <task dir> <pgate-agy result.json | wf_ run id> [--stats <file>]  record the plan critique a brief claims
//	horde tasks [--all] [--lead <title>] [dir]   unfinished tasks and their state, one line each
//	horde close <task> <why>    end a task that will not ship
//	horde done <task>           remove the session, worktree and merged branch of a finished session-mode task
//	horde adopt [--profile <p>] <task> <session> make a fresh agent-deck Claude session the executor of a task
//	horde dispatcher [--name <part>] [--on|--off|--settings-only|--profile <p>] [dir]  launch the repository's dispatcher (coordinator that cannot write product code), or switch the experiment on or off; horde beck is its old name
//	horde launch <task> --harness claude|kimi|agy [--profile <p>]  launch a task's executor session (the only launch open to a dispatcher)
//	horde sync [dir]  fast-forward the main checkout to origin's default branch when that is safe (the dispatcher's way to update it)
//	horde docker list|stop|remove [<name>...]  the project's own containers, images, volumes and networks, by the profile's Docker patterns (open to a dispatcher)
//	horde profile set <key> <value...>|--value-file <file> [--dir <dir>]  set one profile key; one that widens what an agent may do asks the owner in a window
//	horde spawn <repo dir> --message-file <file> [--name <part>] [--profile <p>]  start the dispatcher of another repository with a first message
//	                            `--session <title>` instead starts a stopped session there that is no dispatcher again (owner's consent needed for both); `--restart` restarts a live idle one first
//	horde allow <repo dir>...   ask the owner in one window to let this session start dispatchers and stopped sessions there (`--sessions-only`: the repositories after it, stopped sessions only); `--revoke <repo dir>...` ends a consent, `--list` prints what counts
//	horde tell <title> -m <text> | [--profile <p>] --message-file <file under .horde/>  deliver a message to a live Claude session of the caller's own agent-deck profile, or of another one through the border checks (open to a dispatcher)
//	horde mail read <id> | list | ring <id>  read, list, or re-ring mailbox letters (open to a dispatcher)
//	horde review <task dir> <kind> <file>  record the lead's package review of a task
//	horde gate <task dir>       accept a claim, then send the opus risk list or run and record the package reviewers
//	horde status <task>         read-only view of a task's running executor, commits, report and context
//	horde send <task> <file> | -m <text>  show the executor's status and message it (a fix round not over a commit since the last look, unless `--anyway`); `--pause <task>` always sends
//	horde model <task dir> opus|sonnet|haiku|<agy model id> [reason...]  switch a running Claude or Antigravity executor's model
//	horde feedback <text...>    record what went wrong with horde (`-` reads stdin, `--file <file>` a file in the main checkout); `feedback list [--all]` reads it, `feedback show <id>` prints one event in full
//	horde remind <YYYY-MM-DD> <text...>  record a dated check; `--on-release <repo dir> [--task <task dir>] [--commit <sha>] <text...>` a check fired by the next release; `remind list [--all]` reads them
//	horde ask <text...>       record an open owner question (ask, answer, reject, withdraw; `questions` lists the open ones)
//	horde take <id>           claim an event for this agent-deck session; `--hold` keeps it 7 days, `--done` and `--release` end it
//	horde watch --repo <path> one tick: send new or unclaimed feedback, due reminders, and executor completion/stall
//	                          notices across registered repos; `--plist` prints its LaunchAgent, `--seed` (alone)
//	                          keeps the notes recorded so far from ever being offered
//	horde handover [dir]      read-only successor list from live sources (tasks, reminders, feedback, owner issues)
//	horde digest              ranked recurring problems of one side (work or personal), read-only
//	horde install [--dir <bin-dir>] [--claude-dir <claude-dir>] [--print-only]  install the binary and the delegate skill, write hooks into the Claude Code user settings (--print-only: print them), name missing programs
//	horde version             the commit (go install: the module version) this binary was built from
//	horde hook pre-tool|post-tool|stop|session-start   Claude Code hook handlers (event JSON on stdin)
package horde

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/greenclaw/horde/internal/digest"
	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/hooks"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
	"github.com/greenclaw/horde/internal/watch"
)

//go:embed templates/HORDE.md
var hordeMD string

//go:embed templates/profile.md
var profileMD string

//go:embed templates/brief.md
var briefMD string

// managed files are replaced by a newer template unless they were edited after the last install or the installed
// copy has a higher horde-version than this binary's.
var managed = []struct{ name, content string }{
	{"HORDE.md", hordeMD},
	{"brief-template.md", briefMD},
}

const (
	recordName  = "installed.json" // file name -> sha256 of what init last wrote
	excludeLine = ".horde/"
)

// stdin is the CLI's input; tests replace it.
var stdin io.Reader = os.Stdin

func Main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

const cliUsage = "usage: horde init [dir] | --all\n       horde install [--dir <bin-dir>] [--claude-dir <claude-dir>] [--print-only]\n       horde report new|put|check <task> ...\n       horde ship [--keep] <task> [<pr>] | --check <task> | [--keep] --tasks <task> <task>... [<pr> --review <file> --head <sha>] | --no-task <pr>\n       horde commit <task dir> -m <message> [--from <dir>]\n       horde critique <task dir> <pgate-agy result.json | wf_ run id> [--stats <file>]\n       horde tasks [--all] [--lead <title>] [dir]\n       horde close <task dir> <reason...>\n       horde done [--into <branch>] <task dir>\n       horde adopt [--profile <p>] <task dir> <session id or title>\n       horde dispatcher [--name <part>] [--on|--off|--settings-only|--profile <p>] [dir] [-- agent-deck launch flags]  (old name: horde beck)\n       horde sync [dir]\n       horde profile set <key> <value...>|--value-file <file> [--dir <dir>]\n       horde docker list | stop <container>... | remove <container, image name:tag, volume or network>...\n       horde launch <task dir> --harness claude|kimi|agy [--model m] [--effort e] [--profile <p>]\n       horde spawn <repo dir> --message-file <file> [--name <part>] [--profile <p>] | --session <title> --message-file <file under .horde/>  (--restart: restart a live one first)\n       horde allow <repo dir>... [--sessions-only <repo dir>...] | --revoke <repo dir>... | --list\n       (horde allow, horde tell --profile, and horde profile set of a key that needs the owner's yes: each " + timeoutHint + ")\n       horde tell <session title> -m <text> | [--profile <p>] --message-file <file under .horde/>\n       horde mail read <id> | list | ring <id>\n       horde review <task dir> <kind> <file>\n       horde gate [--reviewer-model sonnet|opus] <task dir> | --risk-delivered <task dir> | --record <check> <task dir> pass|fail <file> --started <sha>\n       horde status <task dir>\n       horde send [--keep-model] [--anyway] <task dir> <file> | <task dir> -m <text> | --pause <task dir>\n       horde menu <task dir> [--pick <0-9> | --escape]\n       horde model <task dir> opus|sonnet|haiku|<agy model id> [reason...]\n       horde feedback <text...> | - | --file <file> | list [--all] | show <id>\n       horde remind <YYYY-MM-DD> <text...> | --on-release <repo dir> [--task <task dir>] [--commit <sha>] <text...> | list [--all]\n       horde ask [--repo <dir>] [--task <task dir>] [--issue owner/repo/N] [--] <text...> | --file <file>\n       horde answer <id> <text...> | --file <file>\n       horde reject <id> <option> - <reason>\n       horde withdraw <id> <reason...>\n       horde questions [--open] [--all] [--repo <dir>]\n       horde take <id> | --hold <id> | --done <id> | --release <id>\n       horde watch [--plist] --repo <main checkout> | --seed\n       horde handover [dir]\n       horde digest [--side work|personal] [--since T] [--until T] [--all] [--json] [--prompt]\n       horde digest --triage | --plist\n       horde version\n       horde hook pre-tool|post-tool|stop|session-start"

// run is main without the process globals; it returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	const usage = cliUsage
	isHelp := func(a string) bool { return a == "-h" || a == "--help" }
	// digest, feedback and remind handle -h/--help themselves with subcommand-specific usage.
	hasOwnHelp := func(a string) bool { return a == "digest" || a == "feedback" || a == "remind" }
	if len(args) > 0 && isHelp(args[0]) || len(args) >= 2 && !hasOwnHelp(args[0]) && isHelp(args[1]) {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	if len(args) > 0 && args[0] == "report" {
		return report.RunReport(args[1:], stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "tasks" {
		return ship.RunTasks(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "close" {
		return ship.RunClose(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "done" {
		return ship.RunDone(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "adopt" {
		return runAdopt(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "dispatcher" {
		return runBeck(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "beck" { // the old name, an alias until it is removed
		fmt.Fprintln(stderr, beckRenameNote)
		return runBeck(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "sync" {
		return runSync(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "profile" {
		return runProfile(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "docker" {
		return runDocker(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "launch" {
		return runLaunch(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "spawn" {
		return runSpawn(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "allow" {
		return runAllow(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "tell" {
		return runTell(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "mail" {
		return mail.RunMail(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "status" {
		return executor.RunStatus(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "model" {
		return executor.RunModel(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "send" {
		return executor.RunSendAllowBusy(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "menu" {
		return executor.RunMenu(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "feedback" {
		return watch.RunFeedback(args[1:], stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "remind" {
		return watch.RunRemind(args[1:], stdout, stderr)
	}
	if len(args) > 0 && (args[0] == "ask" || args[0] == "answer" || args[0] == "reject" || args[0] == "withdraw" || args[0] == "questions") {
		return watch.RunQuestions(args[0], args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "take" {
		return watch.RunTake(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "watch" {
		return watch.RunWatch(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "handover" {
		return watch.RunHandover(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "gate" {
		return gate.RunGate(args[1:], stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "review" {
		return gate.RunReview(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "ship" {
		return ship.RunShip(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "commit" {
		return runCommit(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "critique" {
		return gate.RunCritique(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "digest" {
		return digest.RunDigest(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "install" {
		return runInstall(args[1:], stdout, stderr)
	}
	if len(args) == 1 && args[0] == "version" {
		fmt.Fprintln(stdout, ship.VersionString())
		return 0
	}
	if len(args) > 0 && args[0] == "hook" {
		if len(args) != 2 || args[1] != "pre-tool" && args[1] != "post-tool" && args[1] != "stop" && args[1] != "session-start" {
			fmt.Fprintln(stderr, usage)
			return 64
		}
		return hooks.RunHook(args[1], stdin, stdout)
	}
	if len(args) < 1 || args[0] != "init" {
		fmt.Fprintln(stderr, usage)
		return 64
	}
	code := runInit(args[1:], stdout, stderr)
	if code == 64 {
		fmt.Fprintln(stderr, usage)
	}
	return code
}

// initRepo creates or updates .horde/ in the main checkout and returns one line per change it made or skipped.
// initRepo installs .horde/ without asking: a new profile gets the derived defaults, marked for confirmation.
func initRepo(dir string) ([]string, error) { return initRepoAsk(dir, nil) }

// initRepoAsk is initRepo; a non-nil ask chooses the values of a new profile's derived lines (a person at a terminal).
// It creates or updates .horde/ in the main checkout (found through the git common dir, so it works from a worktree),
// excludes .horde/ through .git/info/exclude, and never touches CLAUDE.md or .gitignore. A new profile.md gets lines
// from deriveLines marked with `<!-- derived: <why> -->` until confirmed; while any marker remains it prints one line
// naming Setup, Smoke skill or command, Ship command and Reviewer standard to confirm, and before them Tests and Lint
// when a CI file gave their command: it is repository text that agents will run. On an existing profile.md it
// removes retired keys (dropRetiredKeys), renames Beck: to Dispatcher: in place (renameBeckKey), and appends missing
// keys (syncProfile), printing one line per changed key.
func initRepoAsk(dir string, ask func(tmpl string, lines []derived) []derived) ([]string, error) {
	common, err := repo.CommonDir(dir)
	if err != nil {
		return nil, err
	}
	horde := filepath.Join(filepath.Dir(common), ".horde")
	if err := os.MkdirAll(filepath.Join(horde, "tasks"), 0o755); err != nil {
		return nil, err
	}
	record, err := loadRecord(horde)
	if err != nil {
		return nil, err
	}
	var actions []string
	dirty := false
	for _, f := range managed {
		path := filepath.Join(horde, f.name)
		current, err := os.ReadFile(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			actions = append(actions, "created "+path)
		case err != nil:
			return nil, err
		case string(current) == f.content:
			if record[f.name] != repo.Sum(f.content) {
				record[f.name], dirty = repo.Sum(f.content), true
			}
			continue
		case versionOf(string(current)) > versionOf(f.content):
			actions = append(actions, fmt.Sprintf("kept %s: installed version %d is newer than this binary's %d", path, versionOf(string(current)), versionOf(f.content)))
			continue
		case record[f.name] == repo.Sum(string(current)):
			actions = append(actions, "updated "+path)
		default:
			actions = append(actions, "kept "+path+": edited locally, remove the edit to receive updates")
			continue
		}
		if err := repo.WriteAtomic(path, []byte(f.content)); err != nil {
			return nil, err
		}
		record[f.name], dirty = repo.Sum(f.content), true
	}
	profile := filepath.Join(horde, "profile.md")
	switch current, err := os.ReadFile(profile); {
	case errors.Is(err, os.ErrNotExist):
		lines := deriveLines(filepath.Dir(common))
		if ask != nil {
			lines = ask(profileMD, lines)
		}
		content := applyDerived(profileMD, lines)
		if err := repo.WriteAtomic(profile, []byte(content)); err != nil {
			return nil, err
		}
		created := "created " + profile
		if todoLineRe.MatchString(content) {
			created += ": fill in the TODO lines"
		}
		actions = append(actions, created)
		if strings.Contains(content, "<!-- derived:") {
			actions = append(actions, "confirm the derived lines "+ciCheckKeys(lines)+"Setup, Smoke skill or command, Ship command and Reviewer standard of "+profile+" with the owner (horde profile set)")
		}
	case err != nil:
		return nil, err
	default:
		pruned, removed := dropRetiredKeys(string(current))
		pruned, renamed := renameBeckKey(pruned)
		if updated, addedKeys := syncProfile(pruned, profileMD); len(addedKeys) > 0 || len(removed) > 0 || renamed {
			if err := repo.WriteAtomic(profile, []byte(updated)); err != nil {
				return nil, err
			}
			for _, text := range removed {
				actions = append(actions, fmt.Sprintf("updated %s: removed retired key %s", profile, text))
			}
			if renamed {
				actions = append(actions, fmt.Sprintf("updated %s: renamed key Beck to Dispatcher", profile))
			}
			for _, key := range addedKeys {
				actions = append(actions, fmt.Sprintf("updated %s: added missing key %s", profile, key))
			}
		}
	}
	if dirty {
		if err := saveRecord(horde, record); err != nil {
			return actions, err // the files above are written: say what changed (a removed retired key is shown nowhere else)
		}
	}
	added, err := exclude(common)
	if err != nil {
		return actions, err
	}
	if added {
		actions = append(actions, "excluded .horde/ from git in "+filepath.Join(common, "info", "exclude"))
	}
	return actions, nil
}

// ciCheckKeys names the unconfirmed Tests and Lint lines whose command came from a CI file, each with ", " after it.
func ciCheckKeys(lines []derived) string {
	names := ""
	for _, d := range lines {
		if (d.key == "Tests" || d.key == "Lint") && !d.confirmed && d.value != "TODO" && strings.HasPrefix(d.why, ".github/workflows/") {
			names += d.key + ", "
		}
	}
	return names
}

// exclude keeps .horde/ out of git through the local exclude file, so no tracked file changes.
func exclude(common string) (bool, error) {
	path := filepath.Join(common, "info", "exclude")
	if real, err := filepath.EvalSymlinks(path); err == nil { // write through a symlinked exclude file
		path = real
	}
	current, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	for _, line := range strings.Split(string(current), "\n") {
		if strings.TrimSpace(line) == excludeLine {
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	text := string(current)
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return true, repo.WriteAtomic(path, []byte(text+excludeLine+"\n"))
}

func loadRecord(horde string) (map[string]string, error) {
	record := map[string]string{}
	path := filepath.Join(horde, recordName)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return record, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return record, nil
}

func saveRecord(horde string, record map[string]string) error {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	return repo.WriteAtomic(filepath.Join(horde, recordName), append(data, '\n'))
}

var versionRe = regexp.MustCompile(`^<!--\s*horde-version:\s*(\d+)\s*-->`)

// versionOf reads the `<!-- horde-version: N -->` marker on the first line; no marker means 0.
func versionOf(content string) int {
	m := versionRe.FindStringSubmatch(content)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}
