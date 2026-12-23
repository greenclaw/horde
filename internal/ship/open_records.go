package ship

// After a fix ships, notes elsewhere keep calling the problem open and a later session takes it up again
// (2026-12-14). The lead does not know where they are, so right after the ship horde names the lines; it writes nothing.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
)

var (
	// the brief header's Ticket when it begins with a numbered reference: t:# or pr:#, owner/repo#, or the URL of an
	// issue or a pull request, then the number
	openTicketRe = regexp.MustCompile(`(?im)^Ticket:[ \t]*(?:github[ \t]+)?(?:(t:#|pr:#)|([\w.-]+/[\w.-]+)#|https?://(?:www\.)?([^\s/]+/[^\s/]+/[^\s/]+)/(?:issues|pull)/)([0-9]+)`)
	openWordRe   = regexp.MustCompile(`(?i)\b(?:open|proposed|pending|planned|waiting|todo|unresolved|not\s+started)\b`)
)

const (
	openShown   = 20  // lines printed; the rest are counted
	openLineMax = 160 // characters of one line
)

// taskOpenRecords is openRecords for a task: its brief's Ticket and the pull request of its ship.json. Only a shipped
// or merged task has any: an ok ship.json, or proven, the caller's own proof of the merge.
func taskOpenRecords(task string, proven bool, stdout, stderr io.Writer) {
	warn := func(err error) { openWarning(stderr, err) }
	var rec ShipRecord
	data, err := os.ReadFile(filepath.Join(task, "ship.json"))
	if err == nil {
		err = json.Unmarshal(data, &rec)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		warn(fmt.Errorf("%s: %w", filepath.Join(task, "ship.json"), err))
	}
	if !proven && !rec.OK {
		return
	}
	common, err := repo.CommonDir(task)
	if err != nil {
		warn(err)
		return
	}
	brief, err := os.ReadFile(filepath.Join(task, "brief.md"))
	if err != nil {
		warn(err)
	}
	openRecords(filepath.Dir(common), brief, rec.PR, stdout, stderr)
}

func openWarning(stderr io.Writer, err error) {
	fmt.Fprintf(stderr, "horde: warning: open records: %v\n", err)
}

// openRecords prints the lines that name the pull request pr (0: none) or the Ticket of brief's header (nil: none) and
// still call it open, in the *.md files of the project's Claude memory directory and of <main>/.horde. A missing
// directory is silence; what cannot be read is one warning line each.
func openRecords(main string, brief []byte, pr int, stdout, stderr io.Writer) {
	header, _, _ := strings.Cut(string(brief), "\n## ")
	// an origin that names no HOST/OWNER/REPO leaves the t: and pr: forms only
	name, _, _ := leftover{main: main}.originGitHub()
	ref := openRef(header, name, pr)
	if ref == nil {
		return
	}
	var found []string
	more := 0
	search := func(dir string, skip ...string) {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil {
			openWarning(stderr, err) // what was listed before the error is still read
		}
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".md") || slices.Contains(skip, e.Name()) {
				continue
			}
			path := filepath.Join(dir, e.Name())
			data, err := readNote(path)
			if err != nil {
				openWarning(stderr, err)
				continue
			}
			for i, line := range strings.Split(string(data), "\n") {
				switch {
				case !ref.MatchString(line) || !openWordRe.MatchString(line):
				case len(found) == openShown:
					more++
				default:
					text := repo.FirstRunes(strings.TrimSpace(repo.CollapseSpace(line)), openLineMax)
					found = append(found, fmt.Sprintf("  %s:%d: %s", path, i+1, text))
				}
			}
		}
	}
	if config, err := repo.ClaudeConfigDir(); err != nil {
		openWarning(stderr, err)
	} else {
		search(filepath.Join(config, "projects", repo.ProjectDirName(repo.Canon(main)), "memory"))
	}
	search(filepath.Join(main, ".horde"), "HORDE.md", "brief-template.md", "profile.md")
	if len(found) == 0 {
		return
	}
	fmt.Fprintf(stdout, "done: still called open in:\n%s\n", strings.Join(found, "\n"))
	if more > 0 {
		fmt.Fprintf(stdout, "  ... and %d more\n", more)
	}
}

// readNote reads a regular file, a symlink to one included; a directory reads as empty. Opening a pipe would hang the
// ship, so anything else is refused.
func readNote(path string) ([]byte, error) {
	switch fi, err := os.Stat(path); {
	case err != nil:
		return nil, err
	case fi.IsDir():
		return nil, nil
	case !fi.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return os.ReadFile(path)
}

// openRef matches a line that names the pull request or the header's Ticket; nil when there is neither. name is this
// repository as originGitHub gives it (HOST/OWNER/REPO), "" when unknown: then no owner/repo#N or URL counts, in the
// header or in a line. A header Ticket of another repository is no ticket.
func openRef(header, name string, pr int) *regexp.Regexp {
	_, slug, _ := strings.Cut(name, "/")
	var alts, nums []string
	add := func(prefix, n string) { alts, nums = append(alts, prefix+n), append(nums, n) }
	if pr > 0 {
		add("pr:#", strconv.Itoa(pr))
	}
	if m := openTicketRe.FindStringSubmatch(header); m != nil {
		switch {
		case m[1] != "":
			add(m[1], m[4])
		case name != "" && (strings.EqualFold(m[2], slug) || strings.EqualFold(m[3], name)):
			add("t:#", m[4])
		}
	}
	if len(nums) == 0 {
		return nil
	}
	if name != "" {
		n := "(?:" + strings.Join(nums, "|") + ")"
		alts = append(alts, regexp.QuoteMeta(slug)+"#"+n, `https?://(?:www\.)?`+regexp.QuoteMeta(name)+"/(?:issues|pull)/"+n)
	}
	return regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_-])(?:` + strings.Join(alts, "|") + `)(?:[^0-9]|$)`)
}
