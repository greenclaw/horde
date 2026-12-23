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
	// the brief header's Ticket value, up to the next field of its line
	openTicketRe = regexp.MustCompile(`(?im)^Ticket:[ \t]*(.*?)(?:[ \t]+Lead session:.*)?$`)
	// one numbered reference of that value: the URL of an issue or a pull request, t:#N or pr:#N, or owner/repo#N
	openHeaderRefRe = regexp.MustCompile(`(?i)^(?:https?://(?:www\.)?([^\s/()<>\[\]]+/[^\s/]+/[^\s/]+)/(issues|pull)/([0-9]+)(?:[?#][^\s,;)\]>]*)?|(t:#|pr:#)([0-9]+)|([\w.-]+/[\w.-]+)#([0-9]+))`)
	// what may stand between two references of the value's list: punctuation, a Markdown link's own syntax and target,
	// "and", "GitHub"; anything else, an opening parenthesis included, ends the list
	openHeaderSepRe = regexp.MustCompile(`(?i)^(?:\]\(|[\s,;&+/\[\]<>)]|and\b|github\b|https?://[^\s)\]>]*)`)
	// Markdown's emphasis underscores; one between two letters or digits is part of a name
	openEmphasisRe = regexp.MustCompile(`\b_+|_+\b`)
	openWordRe     = regexp.MustCompile(`(?i)\b(?:open|proposed|pending|planned|waiting|todo|unresolved|not\s+started)\b`)
)

const (
	openShown   = 20  // lines printed; the rest are counted
	openLineMax = 160 // characters of one line
	// Claude Code hashes a longer directory name of a project, which horde does not follow
	projectDirMax = 200
)

// taskOpenRecords is openRecords for a task: its brief's Ticket and the pull request of its ship.json. Only a shipped
// or merged task has any: proven is the caller's proof (a ship that ended DONE, or horde done's cleanup), else the
// record must be one horde done wrote after its own proof; an ok record of a ship alone is not one.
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
	if !proven && !(rec.OK && rec.Command == "horde done") {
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
	name, err := originName(main)
	if err != nil {
		openWarning(stderr, fmt.Errorf("origin: %w", err))
	}
	ref := openRef(header, name, pr)
	if ref == nil {
		return
	}
	noise := openNoise(name)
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
				plain := openEmphasisRe.ReplaceAllString(line, "")
				switch {
				case !ref.MatchString(plain) || !openWordRe.MatchString(noise.ReplaceAllString(plain, " ")):
				case len(found) == openShown:
					more++
				default:
					text := repo.FirstRunes(strings.TrimSpace(repo.CollapseSpace(line)), openLineMax)
					found = append(found, fmt.Sprintf("  %s:%d: %s", path, i+1, text))
				}
			}
		}
	}
	project := repo.ProjectDirName(repo.Canon(main))
	switch config, err := repo.ClaudeConfigDir(); {
	case err != nil:
		openWarning(stderr, err)
	case len(project) > projectDirMax:
		openWarning(stderr, fmt.Errorf("the main checkout's path is over %d characters: Claude Code hashes its memory directory's name, so memory notes are not searched", projectDirMax))
	default:
		search(filepath.Join(config, "projects", project, "memory"))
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

// originName is this repository as HOST/OWNER/REPO, "" without an origin that names one. A host without a dot may be an
// insteadOf shorthand (gh:owner/repo), so git is asked for the URL it would use before that host is taken.
func originName(main string) (string, error) {
	var dotless string
	name, err := repo.FromOrigin(main, func(url string) (string, error) {
		name, _, err := parseOrigin(url)
		if err != nil {
			return "", nil // no shape of a repository is no trouble: a remote may be a plain directory
		}
		if host, _, _ := strings.Cut(name, "/"); !strings.Contains(host, ".") {
			dotless = name
			return "", nil
		}
		return name, nil
	})
	if name == "" {
		name = dotless
	}
	return name, err
}

// ticketRefs are the references the Ticket value lists, as openHeaderRefRe's submatches: what comes after prose or a
// parenthesis is only mentioned there ("t:#26 (follow-up of t:#12)"), not shipped.
func ticketRefs(value string) (refs [][]string) {
	for value != "" {
		if m := openHeaderRefRe.FindStringSubmatch(value); m != nil {
			refs, value = append(refs, m), value[len(m[0]):]
		} else if sep := openHeaderSepRe.FindString(value); sep != "" {
			value = value[len(sep):]
		} else {
			break
		}
	}
	return refs
}

// openRef matches a line that names the pull request or a reference of the header's Ticket; nil when there is neither.
// name is this repository (HOST/OWNER/REPO), "" when unknown. t:#N stands for the brief's ticket however the header
// writes it, but a pull request's URL is pr:#N, and only this repository's. owner/repo#N and URLs in a line are this
// repository's, for the pull request and for each header reference that does not name another repository.
func openRef(header, name string, pr int) *regexp.Regexp {
	_, slug, _ := strings.Cut(name, "/")
	var alts, nums []string // nums: what owner/repo#N and URLs of this repository are searched for
	add := func(prefix, n string, ours bool) {
		alts = append(alts, prefix+n)
		if ours && name != "" {
			nums = append(nums, n)
		}
	}
	if pr > 0 {
		add("pr:#", strconv.Itoa(pr), true)
	}
	var value string
	if m := openTicketRe.FindStringSubmatch(header); m != nil {
		value = strings.NewReplacer("*", "", "`", "").Replace(m[1]) // Markdown around a reference is not prose
		value = openEmphasisRe.ReplaceAllString(strings.TrimSpace(value), "")
	}
	for _, m := range ticketRefs(value) { // "none - after t:#26" is prose from its first word: no ticket
		switch {
		case m[3] != "":
			ours := strings.EqualFold(m[1], name)
			switch {
			case !strings.EqualFold(m[2], "pull"):
				add("t:#", m[3], ours)
			case ours:
				add("pr:#", m[3], true)
			}
		case m[5] != "":
			add(m[4], m[5], true)
		default:
			add("t:#", m[7], strings.EqualFold(m[6], slug))
		}
	}
	if len(alts) == 0 {
		return nil
	}
	if len(nums) > 0 {
		n := "(?:" + strings.Join(nums, "|") + ")"
		alts = append(alts, regexp.QuoteMeta(slug)+"#"+n, `https?://(?:www\.)?`+regexp.QuoteMeta(name)+"/(?:issues|pull)/"+n)
	}
	return regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_-])(?:` + strings.Join(alts, "|") + `)(?:[^0-9]|$)`)
}

// openNoise is what a line's state word is not looked for in: links, owner/repo#N and this repository's own name, each
// of which can hold such a word (acme/open).
func openNoise(name string) *regexp.Regexp {
	// a link ends at a space or what surrounds one: a bracket, a table's pipe, a quote, a comma
	alts := "https?://[^\\s<>()\\[\\]|,;\"'`]+" + `|[\w.-]+/[\w.-]+#[0-9]+`
	if _, slug, ok := strings.Cut(name, "/"); ok {
		alts += `|\b` + regexp.QuoteMeta(slug) + `\b`
	}
	return regexp.MustCompile("(?i)" + alts)
}
