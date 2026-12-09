package gate

// Ship by gate: with the profile's "Ship by gate: on", a clean gate on a session-mode task runs `horde ship <task dir>`
// itself, which runs every acceptance check, pushes the branch, opens or finds the pull request and ships.

import (
	"bytes"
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

	"horde/internal/repo"
)

// HordePath is the horde binary a clean gate runs; tests point it at a fake, since the test binary is not horde.
var HordePath = os.Executable

var shipPRRe = regexp.MustCompile(`(?m)^pull request #([0-9]+)\r?$`) // shipOpen's line, printed before the ship command runs

const cleanLine = "gate: clean, ready for the lead's ship"

func (g *gateRun) shipByGate() int {
	// The main checkout through git, not by counting "..": a task dir given through a symlink names another place.
	common, err := repo.CommonDir(g.dir)
	if err != nil {
		return g.lead("profile: the main checkout of " + g.dir + " is unknown: " + repo.OneLine(err.Error(), 200))
	}
	main := filepath.Dir(common)
	profile, err := os.ReadFile(filepath.Join(main, ".horde", "profile.md"))
	if err != nil && !errors.Is(err, os.ErrNotExist) { // a missing profile has the key off
		return g.lead("profile: " + repo.OneLine(err.Error(), 200))
	}
	if profileKey(profile, "Ship by gate") != "on" {
		fmt.Fprintln(g.stdout, cleanLine)
		return 0
	}
	if g.mode != "session" || profileKey(profile, "Ship command") == "" {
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
	fmt.Fprintf(g.stdout, "gate: clean, running horde ship %s\n", g.dir)
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(g.ctx, exe, "ship", g.dir)
	cmd.Dir, cmd.Stdout, cmd.Stderr = main, io.MultiWriter(g.stdout, &out), io.MultiWriter(g.stderr, &errOut)
	// A group of its own, so that a signal to the gate also stops the ship command horde ship runs; a terminal's
	// Ctrl-C reaches the gate, which forwards it as SIGTERM to the whole group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	err = cmd.Run()
	last, lastErr := lastLine(out.String()), lastLine(errOut.String())
	m := shipPRRe.FindStringSubmatch(out.String())
	switch {
	case g.ctx.Err() != nil:
		return g.lead("ship: interrupted; it may have pushed, opened or merged the pull request: check it")
	case err == nil && last == "DONE" && m != nil: // DONE is horde ship's last stdout line; stderr may say more
		fmt.Fprintf(g.stdout, "gate: shipped (PR %s)\n", m[1])
		return 0
	case err == nil && last == "DONE":
		return g.lead("ship: DONE, but no \"pull request #N\" line before it; check what shipped")
	case err != nil && lastErr != "", last == "":
		last = lastErr
	}
	if last == "" && err != nil {
		last = err.Error() + ", no output"
	} else if last == "" {
		last = "no output"
	}
	return g.lead("ship: " + repo.OneLine(last, 200))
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

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
