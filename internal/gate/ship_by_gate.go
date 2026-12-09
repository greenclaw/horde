package gate

// Ship by gate: with the profile's "Ship by gate: on", a clean gate on a session-mode task runs `horde ship <task dir>`
// itself, which runs every acceptance check, pushes the branch, opens or finds the pull request and ships.

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"horde/internal/repo"
)

// HordePath is the horde binary a clean gate runs; tests point it at a fake, since the test binary is not horde.
var HordePath = os.Executable

var shipPRRe = regexp.MustCompile(`(?m)^pull request #([0-9]+)$`) // shipOpen's line

const cleanLine = "gate: clean, ready for the lead's ship"

func (g *gateRun) shipByGate() int {
	profile, _ := os.ReadFile(filepath.Join(g.dir, "..", "..", "profile.md")) // missing or unreadable: the key is off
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
	var out bytes.Buffer
	w := io.MultiWriter(g.stdout, &out) // one writer for both streams: exec writes it from one goroutine at a time
	cmd := exec.Command(exe, "ship", g.dir)
	cmd.Dir, cmd.Stdout, cmd.Stderr = filepath.Join(g.dir, "..", "..", ".."), w, w
	err = cmd.Run()
	last := lastLine(out.String())
	switch {
	case err == nil && last == "DONE":
		pr := "unknown"
		if m := shipPRRe.FindStringSubmatch(out.String()); m != nil {
			pr = m[1]
		}
		fmt.Fprintf(g.stdout, "gate: shipped (PR %s)\n", pr)
		return 0
	case last == "" && err != nil:
		last = err.Error() + ", no output"
	case last == "":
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
