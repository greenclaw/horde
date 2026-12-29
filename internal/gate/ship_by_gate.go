package gate

// Ship by gate: with the profile's "Ship by gate: on", a clean gate on a session-mode task runs `horde ship <task dir>`
// itself, which runs every acceptance check, pushes the branch, opens or finds the pull request and ships.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

// HordePath is the horde binary a clean gate runs; tests point it at a fake, since the test binary is not horde.
var HordePath = os.Executable

// shipWaitDelay is how long horde ship's pipes may stay open after it exits, or after the SIGTERM of an interrupt,
// before they are closed and the process killed; a variable so that a test can shorten it.
var shipWaitDelay = 10 * time.Second

var shipPRRe = regexp.MustCompile(`(?m)^pull request (?:pr:)?#([0-9]+)\r?$`) // shipOpen's line, printed before the ship command runs (pr:#N; #N from a binary built before 2026-12-15)

var shipMergedRe = regexp.MustCompile(`(?m)^merged [0-9a-f]+ into (\S+)\r?$`) // shipMerge's line (Ship command: merge)

const cleanLine = "gate: clean, ready for the lead's ship"

// shipByGate is the clean verdict. With the key off, or when the profile cannot be read, it prints today's line: the key
// is read only here, and a failure to read it changes nothing.
func (g *gateRun) shipByGate() int {
	main, profile, on := g.shipKey()
	if !on {
		g.cleanNotes(profile)
		fmt.Fprintln(g.stdout, cleanLine)
		return 0
	}
	if g.mode != "session" || profileKey(profile, "Ship command") == "" {
		g.cleanNotes(profile)
		fmt.Fprintln(g.stdout, cleanLine+" (Ship by gate needs Mode: session and a Ship command)")
		return 0
	}
	// The reviews checked the tree when they were recorded; the executor may have moved it since.
	if err := treeAt(g.tree, g.head); err != nil {
		return g.lead("tree: " + repo.OneLine(err.Error(), 200))
	}
	exe, err := HordePath()
	if err != nil {
		return g.lead("ship: " + repo.OneLine(err.Error(), 200))
	}
	g.cleanNotes(profile)
	fmt.Fprintf(g.stdout, "gate: clean, running horde ship %s\n", repo.ShellWord(g.dir))
	out, errOut := &headTail{}, &headTail{}               // the output streams to the lead; only its ends are kept
	cmd := exec.CommandContext(g.ctx, exe, "ship", g.dir) // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- exe is this binary's own path (os.Executable, or a test's fake); fixed arguments; no shell
	cmd.Dir, cmd.Stdout, cmd.Stderr = main, io.MultiWriter(g.stdout, out), io.MultiWriter(g.stderr, errOut)
	// A group of its own, so that a signal to the gate also stops the ship command horde ship runs; a terminal's
	// Ctrl-C reaches the gate, which forwards it as SIGTERM to the whole group, and SIGKILL once the wait is over.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = shipWaitDelay
	err = cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) { // it exited 0; a child of the ship command held a pipe open
		err = nil
	}
	last, lastErr := lastLine(out.tail), lastLine(errOut.tail)
	m, merged := shipPRRe.FindSubmatch(out.head), shipMergedRe.FindSubmatch(out.head)
	switch {
	case err == nil && last == "DONE" && m != nil: // DONE is horde ship's last stdout line; stderr may say more
		fmt.Fprintf(g.stdout, "gate: shipped (pr:#%s)\n", m[1])
		return 0
	case err == nil && last == "DONE" && merged != nil:
		fmt.Fprintf(g.stdout, "gate: shipped (merged into %s)\n", merged[1])
		return 0
	case g.ctx.Err() != nil:
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // a ship command that ignored SIGTERM; ESRCH when none is left
		}
		return g.lead("ship: interrupted; it may have pushed, opened or merged the pull request: check it")
	case err == nil && last == "DONE":
		return g.lead("ship: DONE, but no \"pull request pr:#N\" or \"merged <tip> into <base>\" line before it; check what shipped")
	}
	// The cause may be on either stream (not accepted: stdout; horde: ...: stderr), so both last lines are named.
	var why []string
	if last != "" {
		why = append(why, repo.OneLine(last, 200))
	}
	if lastErr != "" {
		why = append(why, "stderr: "+repo.OneLine(lastErr, 200))
	}
	switch {
	case len(why) == 0 && err != nil:
		why = append(why, err.Error()+", no output")
	case len(why) == 0:
		why = append(why, "no output")
	}
	return g.lead("ship: " + strings.Join(why, "; "))
}

// shipKey is the main checkout, its profile and whether the profile's Ship by gate is on; a main checkout or profile
// that cannot be read leaves the key off.
func (g *gateRun) shipKey() (main string, profile []byte, on bool) {
	// The main checkout through git, not by counting "..": a task dir given through a symlink names another place.
	common, err := repo.CommonDir(g.dir)
	if err != nil {
		return "", nil, false
	}
	main = filepath.Dir(common)
	profile, _ = os.ReadFile(filepath.Join(main, ".horde", "profile.md")) // unreadable: the key is off
	return main, profile, strings.EqualFold(profileKey(profile, "Ship by gate"), "on")
}

// headTail keeps the first and the last bytes written to it.
type headTail struct{ head, tail []byte }

const headTailMax = 8 << 10

func (w *headTail) Write(p []byte) (int, error) {
	if n := min(len(p), headTailMax-len(w.head)); n > 0 {
		w.head = append(w.head, p[:n]...)
	}
	w.tail = append(w.tail, p...)
	if len(w.tail) > headTailMax {
		w.tail = append(w.tail[:0:0], w.tail[len(w.tail)-headTailMax:]...)
	}
	return len(p), nil
}

// profileKey is the value of the profile's key line (a parenthesised label after the key allowed); none and TODO
// read as "".
func profileKey(profile []byte, key string) string {
	line, ok := repo.ProfileLine(profile, key)
	if !ok {
		return ""
	}
	if i := strings.Index(line, "):"); i >= 0 && strings.HasPrefix(line, key+" (") {
		line = line[i+1:]
	}
	_, v, _ := strings.Cut(line, ":")
	return repo.ProfileValue(v)
}

func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
