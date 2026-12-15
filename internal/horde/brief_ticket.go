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
	// none - <text> or none (<text>): the only values starting with none that pass
	ticketReasonRe = regexp.MustCompile(`(?i)^none(?: - (.+)| \((.+)\))$`)
	// #12, #12 <text>, #12, (#12): a number that says neither which board nor whether it is a pull request
	ticketBareRe = regexp.MustCompile(`^\(?#([0-9]+)(?:[^0-9]|$)`)
)

// ticketPlaceholders are the brief template's Ticket placeholders, old and current.
var ticketPlaceholders = []string{"<board link or none>", "<board link, or none; with a Board in the profile: none - <why>>",
	"<board link or t:#N, or none; with a Board in the profile: none - <why>>"}

// ticketRefusal is launch's and adopt's ticket check: a header Ticket that is a bare #N is refused (owner 2026-12-15:
// t:#N, pr:#N or owner/repo#N); with a Board in the main checkout's profile, a brief whose header Ticket is empty,
// none or the template placeholder is refused too; "none - <why>" and any other value pass.
func ticketRefusal(main string, brief []byte) string {
	if m := ticketBareRe.FindStringSubmatch(ticketValue(brief)); m != nil {
		n := m[1]
		return fmt.Sprintf("brief Ticket is a bare #%s: write t:#%s (the project's board), pr:#%s or owner/repo#%s, or a link", n, n, n, n)
	}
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

// ticketValue is the header's Ticket value, trimmed; "" without one.
func ticketValue(brief []byte) string {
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
	return strings.TrimSpace(v)
}

func ticketless(brief []byte) bool {
	v := ticketValue(brief)
	if v == "" {
		return true
	}
	if len(v) >= 4 && strings.EqualFold(v[:4], "none") {
		m := ticketReasonRe.FindStringSubmatch(v)
		if m == nil {
			return true
		}
		why := strings.TrimSpace(m[1] + m[2])
		return why == "" || why == "<why>" // the placeholder's own <why> is no reason
	}
	for _, p := range ticketPlaceholders {
		if v == p {
			return true
		}
	}
	return false
}
