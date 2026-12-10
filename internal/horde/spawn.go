package horde

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"horde/internal/repo"
)

const spawnUsage = "usage: horde spawn <repo dir> --message-file <file>"

// beckRepoEnv names the main checkout of the beck a command runs in; the beck's settings set it (beckSettings).
const beckRepoEnv = "HORDE_BECK_REPO"

// runSpawn starts the beck of ANOTHER repository with a first message: what horde beck <repo dir> -- -message-file <file>
// does, through the same code. A beck runs it outside its sandbox (beckExcluded), and the session it starts is a beck too.
// It takes no agent-deck flags: from a sandboxed beck, a second -c, -cmd, -wrapper or -extra-arg --settings would start an
// unrestricted session. The own-repository check holds because the sandbox exemption matches only a command line that
// starts with horde spawn: a prefix that unsets or overrides HORDE_BECK_REPO runs sandboxed, where agent-deck fails.
func runSpawn(args []string, stdout, stderr io.Writer) int {
	var dir, msg string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--message-file" && i+1 < len(args):
			i++
			msg = args[i]
		case strings.HasPrefix(a, "--message-file="):
			msg = strings.TrimPrefix(a, "--message-file=")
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
	// agent-deck silently drops a launch whose title exists (any state): the handover would be lost behind exit 0
	title := filepath.Base(main) + "-beck"
	if m := existingSession(title); m != "" {
		return fail("%s; to hand work to a running beck, agent-deck session send %s instead", m, title)
	}
	return beckStart(main, abs, []string{"-message-file", msg}, false, stdout, stderr, fail)
}
