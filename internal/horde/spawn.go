package horde

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"horde/internal/repo"
)

const spawnUsage = "usage: horde spawn <repo dir> --message-file <file> [--name <part>] [--profile <agent-deck profile>]  (part: [a-z0-9-]+, title <repo>-<part>-dispatcher)"

// beckRepoEnv names the main checkout of the beck a command runs in; the beck's settings set it (beckSettings).
const beckRepoEnv = "HORDE_BECK_REPO"

// runSpawn starts the beck of ANOTHER repository with a first message: what horde beck <repo dir> -- -message-file <file>
// does, through the same code. A beck runs it outside its sandbox (beckExcluded), and the session it starts is a beck too.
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
	// beckStart refuses an existing session of the title (any state), naming agent-deck session send
	return beckStart(main, abs, beckTitle(main, part), profile, true, []string{"-message-file", msg}, false, stdout, stderr, fail)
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
