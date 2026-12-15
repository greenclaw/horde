package horde

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"horde/internal/repo"
)

var (
	ticketLineRe = regexp.MustCompile(`(?m)^Ticket:(.*)$`)
	ticketEndRe  = regexp.MustCompile(` {2,}Lead session:`)
	// none with an empty reason (none -, none ()) or the placeholder's own <why>
	ticketEmptyRe = regexp.MustCompile(`(?i)^none\s*(-\s*(<why>)?|\(\s*(<why>)?\s*\))?$`)
)

// ticketPlaceholders are the brief template's Ticket placeholders, old and current.
var ticketPlaceholders = []string{"<board link or none>", "<board link, or none; with a Board in the profile: none - <why>>"}

// ticketRefusal is launch's and adopt's board check: with a Board in the main checkout's profile, a brief whose
// header Ticket is empty, none or the template placeholder is refused; "none - <why>" and any other value pass.
func ticketRefusal(main string, brief []byte) string {
	data, err := os.ReadFile(filepath.Join(main, ".horde", "profile.md"))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		return fmt.Sprintf("cannot read .horde/profile.md for its Board line: %v", err)
	}
	line, _ := repo.ProfileLine(data, "Board:")
	_, v, _ := strings.Cut(line, ":")
	board := repo.ProfileValue(v)
	if board == "" || !ticketless(brief) {
		return ""
	}
	return fmt.Sprintf("brief Ticket is none but .horde/profile.md names a board (%s): give the ticket, or write Ticket: none - <why>", board)
}

func ticketless(brief []byte) bool {
	var v string
	if i := bytes.Index(brief, []byte("\n## ")); i >= 0 { // the header: a Ticket line in the body is not it
		brief = brief[:i]
	}
	if m := ticketLineRe.FindSubmatch(brief); m != nil {
		v = string(m[1])
		if loc := ticketEndRe.FindStringIndex(v); loc != nil {
			v = v[:loc[0]]
		}
	}
	v = strings.TrimSpace(v)
	if v == "" || ticketEmptyRe.MatchString(v) {
		return true
	}
	for _, p := range ticketPlaceholders {
		if v == p {
			return true
		}
	}
	return false
}
