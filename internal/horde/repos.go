package horde

// The registry of repositories that use horde: `<data dir>/repos`, one main-checkout path per line.
// `horde init` adds its repository; `horde init --all` refreshes every one.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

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

// initAll refreshes every registered repository; a path that is gone or has no .horde/ is skipped and stays listed.
func initAll(stdout, stderr io.Writer) int {
	repos, err := repo.ReadRepos()
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if len(repos) == 0 {
		fmt.Fprintln(stdout, "no repositories registered; run horde init in each one once")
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
	}
	return code
}
