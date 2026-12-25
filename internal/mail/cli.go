package mail

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const mailUsage = "usage: horde mail read <id> | list | ring <id>"

// RunMail handles `horde mail read <id> | list | ring <id>`.
func RunMail(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, mailUsage)
		return 64
	}
	switch args[0] {
	case "read":
		if len(args) != 2 {
			fmt.Fprintln(stderr, mailUsage)
			return 64
		}
		return runRead(args[1], stdout, stderr)
	case "list":
		if len(args) != 1 {
			fmt.Fprintln(stderr, mailUsage)
			return 64
		}
		return runList(stdout, stderr)
	case "ring":
		if len(args) != 2 {
			fmt.Fprintln(stderr, mailUsage)
			return 64
		}
		return runRing(args[1], stdout, stderr)
	default:
		fmt.Fprintln(stderr, mailUsage)
		return 64
	}
}

func runRead(id string, stdout, stderr io.Writer) int {
	self := os.Getenv("AGENTDECK_INSTANCE_ID")
	if self == "" {
		fmt.Fprintln(stderr, "horde mail: AGENTDECK_INSTANCE_ID is not set")
		return 1
	}
	path, err := letterPath(self, id)
	if err != nil {
		fmt.Fprintf(stderr, "horde mail: %v\n", err)
		return 1
	}
	l, err := loadLetter(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "horde mail: letter %s not found for session %s\n", id, self)
		} else {
			fmt.Fprintf(stderr, "horde mail: %v\n", err)
		}
		return 1
	}
	if l.Taken != "" {
		fmt.Fprintf(stdout, "already read at %s: do it only if you have not\n%s", l.Taken, l.Text)
		return 0
	}
	mark := true
	if sockEnv := os.Getenv("CLAUDE_CODE_MESSAGING_SOCKET"); sockEnv != "" && l.Tool == "claude" {
		rec, ok := FindClaudeRecord(l.Profile, l.TargetID)
		mark = ok && rec.MessagingSocketPath == sockEnv
		if ok && !mark { // without a record (a dispatcher's sandbox lets it ask neither agent-deck nor ps) the hook marks
			fmt.Fprintln(stderr, "horde mail: not marking read: CLAUDE_CODE_MESSAGING_SOCKET does not match this session's record")
		}
	}
	if mark {
		already := ""
		// When the mark cannot be written (e.g. a dispatcher's sandbox), still print the text and exit 0;
		// horde hook post-tool runs outside the sandbox and sets the mark.
		if updated, uerr := updateLetter(self, id, func(disk *Letter) bool {
			if disk.Taken != "" {
				already = disk.Taken
				return false
			}
			disk.Taken = Now().UTC().Format(time.RFC3339)
			return true
		}); uerr == nil {
			l = updated
			if already != "" {
				fmt.Fprintf(stdout, "already read at %s: do it only if you have not\n%s", already, l.Text)
				return 0
			}
		}
	}
	fmt.Fprintf(stdout, "%s\n%s", readHeader(l), l.Text)
	return 0
}

func runList(stdout, stderr io.Writer) int {
	self := os.Getenv("AGENTDECK_INSTANCE_ID")
	if self == "" {
		fmt.Fprintln(stderr, "horde mail: AGENTDECK_INSTANCE_ID is not set")
		return 1
	}
	if !validSessionID(self) {
		fmt.Fprintf(stderr, "horde mail: invalid session id %q\n", self)
		return 1
	}
	root, err := mailRoot()
	if err != nil {
		fmt.Fprintf(stderr, "horde mail: %v\n", err)
		return 1
	}
	sd := filepath.Join(root, self)
	files, err := os.ReadDir(sd)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "horde mail: %v\n", err)
		return 1
	}
	var untaken []Letter
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		l, err := loadLetter(filepath.Join(sd, f.Name()))
		if err != nil || l.Taken != "" {
			continue
		}
		untaken = append(untaken, l)
	}
	sort.SliceStable(untaken, func(i, j int) bool {
		if untaken[i].Created != untaken[j].Created {
			return untaken[i].Created < untaken[j].Created
		}
		return untaken[i].ID < untaken[j].ID
	})
	for _, l := range untaken {
		sender := l.Sender
		if sender == "" {
			sender = "horde"
		}
		fmt.Fprintf(stdout, "%s %s from %s\n", l.ID, l.Created, sender)
	}
	return 0
}

func runRing(id string, stdout, stderr io.Writer) int {
	l, _, err := findLetter(id)
	if err != nil {
		fmt.Fprintf(stderr, "horde mail: %s: %v\n", id, err)
		return 1
	}
	if l.Taken != "" {
		fmt.Fprintf(stdout, "mail: %s already read at %s\n", l.ID, l.Taken)
		return 0
	}
	by, err := Ring(l.ID)
	if err != nil {
		if st, serr := Status(l.Profile, l.ID); serr == nil && st.State == "uncertain" {
			fmt.Fprintf(stdout, "mail: %s uncertain (%s)\n", l.ID, err)
			return 1
		}
		fmt.Fprintf(stdout, "mail: %s failed (%s)\n", l.ID, err)
		return 1
	}
	fmt.Fprintf(stdout, "mail: %s rung (%s)\n", l.ID, by)
	return 0
}
