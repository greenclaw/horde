package horde

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

// neededPrograms are the programs every horde task runs, with the install command of each program's own documentation
// (read 2026-12-20): https://git-scm.com/install, https://github.com/cli/cli/tree/trunk/docs,
// https://code.claude.com/docs/en/setup, https://github.com/asheshgoplani/agent-deck#install,
// https://github.com/tmux/tmux/wiki/Installing; an empty linux means the darwin command serves both. sqlite3 is left out:
// only Antigravity executors need it, for horde status and for the proof that the task line arrived; without it horde
// types no task line and says why, and macOS ships it.
var neededPrograms = []struct{ name, use, darwin, linux string }{
	{"git", "worktrees, branches, merges", "xcode-select --install",
		"sudo apt-get install git (Debian, Ubuntu) or sudo dnf install git (Fedora)"},
	// gh's docs call the gh package of Debian and Ubuntu themselves broken; theirs takes a block of commands
	{"gh", "pull requests", "brew install gh, then gh auth login",
		"sudo dnf install gh (Fedora) or the commands at https://github.com/cli/cli/blob/trunk/docs/install_linux.md#debian (Debian, Ubuntu), then gh auth login"},
	{"claude", "the lead, the executors, the reviewers", "curl -fsSL https://claude.ai/install.sh | bash", ""},
	{"agent-deck", "starting executor sessions and sending them messages",
		"curl -fsSL https://raw.githubusercontent.com/asheshgoplani/agent-deck/main/install.sh | bash", ""},
	{"tmux", "agent-deck runs its sessions in it", "brew install tmux",
		"sudo apt install tmux (Debian, Ubuntu) or sudo dnf install tmux (Fedora)"},
}

// checkPrograms prints one line per program horde needs and does not find, one when gh auth status fails, and the next
// step. Nothing here is an error: the programs may come later.
func checkPrograms(stdout io.Writer) {
	works := func(name string, args ...string) bool {
		_, err := repo.DoneRunFor(10*time.Second, nil, ".", name, args...)
		return err == nil
	}
	for _, p := range neededPrograms {
		_, err := exec.LookPath(p.name)
		if err != nil || p.name == "git" && !works("git", "--version") { // macOS ships a git that only asks for the Xcode tools
			how := p.darwin
			if runtime.GOOS != "darwin" && p.linux != "" {
				how = p.linux
			}
			fmt.Fprintf(stdout, "missing: %s (%s): %s\n", p.name, p.use, how)
		} else if p.name == "gh" && !works("gh", "auth", "status") {
			fmt.Fprintln(stdout, "gh auth status fails; horde opens pull requests through gh, so unless you are offline or only an unused account is stale: gh auth login")
		}
	}
	fmt.Fprintln(stdout, "next: cd <your project> && horde init")
}

// onPath reports whether dir is one of PATH's absolute directories.
func onPath(dir string) bool {
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(d) && repo.SamePath(d, dir) {
			return true
		}
	}
	return false
}

// pathNote says when the shell would not run the binary at bin as "horde", "" when it would.
func pathNote(bin string) string {
	switch found, err := exec.LookPath("horde"); {
	case err != nil:
		return fmt.Sprintf("%s is not on your PATH, so the shell does not find horde: add it in your shell's startup file", filepath.Dir(bin))
	case !repo.SamePath(found, bin):
		return fmt.Sprintf("horde in your shell runs %s, not %s: remove one of them", found, bin)
	}
	return ""
}
