package digest

// Samples: the commands behind a refusal or denial group, chosen so that a triage reader can tell a false positive.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/greenclaw/horde/internal/repo"
)

const (
	sampleLen  = 160
	maxSamples = 5
	lineLen    = 120 // a line shown because it holds the trigger
)

// sampleCand is one refused call's command, with the stratum it is sampled in.
type sampleCand struct {
	stratum     int // 0 has a heredoc line, 1 single line, 2 other
	at          time.Time
	id, command string
	trigger     string
}

var (
	heredocRe    = regexp.MustCompile(`(?:^|[^<])<<(?:[^<]|$)`) // "<<", not "<<<"
	startsWordRe = regexp.MustCompile(`^\w`)
	endsWordRe   = regexp.MustCompile(`\w$`)
	// the heredoc rules of the cd hook (claude-managed-settings hooks/block-cd.py): "<<" or "<<-" with the whole token
	// after it, and the only tokens understood: WORD, 'WORD', "WORD", \WORD
	heredocOpenRe = regexp.MustCompile(`^<<-?\s*((?:'[^']*'|"[^"]*"|[^\s;&|<>()])+)`)
	delimiterRe   = regexp.MustCompile(`^(?:'([\p{L}\p{N}_.-]+)'|"([\p{L}\p{N}_.-]+)"|\\?([\p{L}\p{N}_.-]+))$`)
)

// triggerOf is what a refusal is about: in the clause of its raw reason before the first ". " (later ones may quote
// what to use instead), the first backtick span, else the first word.
func triggerOf(reason string) string {
	reason, _, _ = strings.Cut(reason, ". ")
	if m := backtickRe.FindStringSubmatch(reason); m != nil && m[1] != "" {
		return m[1]
	}
	words := strings.Fields(reason)
	if len(words) == 0 {
		return ""
	}
	return strings.TrimRight(words[0], ".,:;")
}

// around cuts a line to lineLen characters that include the match m (byte offsets).
func around(line string, m []int) string {
	r := []rune(line)
	if len(r) <= lineLen || utf8.RuneCountInString(line[:m[1]]) <= lineLen {
		return repo.FirstRunes(line, lineLen)
	}
	from := max(0, utf8.RuneCountInString(line[:m[0]])-lineLen/3)
	return "…" + string(r[from:min(len(r), from+lineLen-1)])
}

// heredocDelimiter is the delimiter of the heredoc a line opens, "" when it opens none that is understood. Only the
// first opener of a line counts; "<<<" is a here-string.
func heredocDelimiter(line string) string {
	for from := 0; ; {
		k := strings.Index(line[from:], "<<")
		if k < 0 {
			return ""
		}
		at := from + k
		from = at + 1
		if at > 0 && line[at-1] == '<' || at+2 < len(line) && line[at+2] == '<' {
			continue
		}
		if open := heredocOpenRe.FindStringSubmatch(line[at:]); open != nil {
			if word := delimiterRe.FindStringSubmatch(open[1]); word != nil {
				return word[1] + word[2] + word[3]
			}
			return ""
		}
	}
}

// heredocBodies marks the lines that are a heredoc body: those between an opener and a later line that is its
// delimiter. Without such a line nothing is a body.
func heredocBodies(lines []string) []bool {
	ends := map[string][]int{} // stripped line -> its indices, ascending
	for i, line := range lines {
		s := strings.TrimSpace(line)
		ends[s] = append(ends[s], i)
	}
	body := make([]bool, len(lines))
	for i := 0; i < len(lines); i++ {
		word := heredocDelimiter(lines[i])
		if word == "" {
			continue
		}
		at, _ := slices.BinarySearch(ends[word], i+1)
		if at == len(ends[word]) {
			continue
		}
		for end := ends[word][at]; i+1 < end; i++ {
			body[i+1] = true
		}
		i++ // the terminator
	}
	return body
}

// triggerLines are up to two lines of the command that hold the trigger as a whole word where the sample's head
// does not show it, each marked when it is a heredoc body line. "Whole word" binds only at an end of the trigger
// that is a word character.
func triggerLines(command, trigger string, shown func(string) string) []string {
	if trigger == "" {
		return nil
	}
	expr := regexp.QuoteMeta(trigger)
	if startsWordRe.MatchString(trigger) {
		expr = `\b` + expr
	}
	if endsWordRe.MatchString(trigger) {
		expr += `\b`
	}
	re := regexp.MustCompile(expr)
	var out []string
	before := 0 // characters of the command before this line
	lines := strings.Split(command, "\n")
	body := heredocBodies(lines)
	for i, line := range lines {
		if m := re.FindStringIndex(line); m != nil && before+utf8.RuneCountInString(line[:m[1]]) > sampleLen {
			text := shown(line) // asked of the whole line: the cut below can start in the middle of a path
			if text == line {
				text = around(line, m)
			}
			if body[i] {
				text += " (inside a heredoc body)"
			}
			if out = append(out, fmt.Sprintf("line %d: %s", i+1, text)); len(out) == 2 {
				break
			}
		}
		before += utf8.RuneCountInString(line) + 1
	}
	return out
}

func rawObject(data []byte) (m map[string]json.RawMessage) {
	_ = json.Unmarshal(data, &m) // not an object: nil
	return m
}

func rawString(data json.RawMessage) (s string) {
	_ = json.Unmarshal(data, &s) // not a string: ""
	return s
}

// readCalls reads the tool_use items of the wanted ids from the file their event was counted in and hands each to
// found. Only the levels it needs are decoded, so an odd field elsewhere does not drop a row and the input keeps its
// key order. It takes each found id
// out of wanted and stops at the last one, so it counts no skipped rows. A file that is gone holds no call.
func (d *digest) readCalls(path string, buf []byte, wanted map[string]occurrence, found func(id string, o occurrence, tool string, input json.RawMessage)) {
	err := repo.EachLine(path, buf, func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"tool_use"`)) {
			return true
		}
		var content []json.RawMessage
		_ = json.Unmarshal(rawObject(rawObject(line)["message"])["content"], &content)
		for _, c := range content {
			item := rawObject(c)
			id := rawString(item["id"])
			if o, ok := wanted[id]; ok && rawString(item["type"]) == "tool_use" {
				found(id, o, rawString(item["name"]), item["input"])
				delete(wanted, id)
			}
		}
		return len(wanted) > 0
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		d.cannotRead("cannot read %s: %v", path, err)
	}
}

var (
	// a value given to a name that says it is secret (NAME=value, "name": "value", --flag value, "Bearer value"); a
	// $ reference is not one
	secretRe = regexp.MustCompile(`(?i)((?:token|secret|passw(?:or)?d|apikey|api-key|_key|credential)[\w-]*\\?["']?\s*[=:]\s*|` +
		`--[\w-]*(?:token|secret|password|api-?key)\s+|\b(?:bearer|basic|password\s+(?:is|was))\s+|[?&][\w-]*sig(?:nature)?=)` +
		`(?:"[^"]*"|'[^']*'|\\"(?:[^"\\]|\\[^"])*\\"|[^\s"',;&|()<>{}$\\][^\s"',;&|()<>{}\\]*)`)
	// key shapes that need no name (the last one: a Telegram bot token), and the password of a URL
	tokenRe     = regexp.MustCompile(`\b(?:sk-[\w-]{20,}|gh[pousr]_\w{30,}|github_pat_\w{30,}|xox[abprs]-[\w-]{10,}|AKIA[0-9A-Z]{16}|eyJ[\w-]{8,}\.[\w-]+\.[\w-]+)|[0-9]{8,10}:[\w-]{35}`)
	urlPassRe   = regexp.MustCompile(`(://[^/\s:@'"]+:)[^/\s@'"]+@`)
	plainWordRe = regexp.MustCompile(`^[A-Za-z]+$`)
)

// maskSecrets hides what reads as a secret in a command or a text: all go to stdout, a model and feedback rows.
// ponytail: known shapes only; a secret under another name or in prose stays.
func maskSecrets(s string) string {
	return maskNamed(s, func(string, string, string) bool { return false })
}

// maskLabel is maskSecrets for the reason in a group's name: a word of letters after "name: " that leads into a
// backtick span, as in "token: bare `==`", is the reason's wording and stays.
func maskLabel(s string) string {
	return maskNamed(s, func(name, value, rest string) bool {
		return strings.HasSuffix(strings.TrimRight(name, " \t"), ":") && plainWordRe.MatchString(value) &&
			strings.HasPrefix(rest, " `")
	})
}

func maskNamed(s string, keep func(name, value, rest string) bool) string {
	var b strings.Builder
	at := 0
	for m := secretRe.FindStringSubmatchIndex(s); m != nil; m = secretRe.FindStringSubmatchIndex(s[at:]) {
		value, end := at+m[3], at+m[1]
		b.WriteString(s[at:value])
		switch {
		case endsQuoted(s, value): // a search for the name: go on right behind the quote
			end = value + 1
			b.WriteString(s[value:end])
		case keep(s[at+m[2]:value], s[value:end], s[end:]):
			b.WriteString(s[value:end])
		default:
			b.WriteString("…")
		}
		at = end
	}
	s = tokenRe.ReplaceAllString(b.String()+s[at:], "…")
	return urlPassRe.ReplaceAllString(s, "${1}…@")
}

// endsQuoted says that the quote at s[i] opens no value but ends the text around it, as in grep 'token:' file, or is
// the last character of that text. The quoting is read from the start of the line, so an apostrophe in prose can
// mislead it: what follows the quote must agree, and in doubt the text is masked.
func endsQuoted(s string, i int) bool {
	if s[i] != '"' && s[i] != '\'' || i+1 == len(s) {
		return false
	}
	var open byte
	for j := strings.LastIndexByte(s[:i], '\n') + 1; j < i; j++ {
		switch c := s[j]; {
		case c == '\\' && open != '\'':
			j++
		case open == 0 && (c == '"' || c == '\''):
			open = c
		case c == open:
			open = 0
		}
	}
	next := s[i+1]
	return open == s[i] && strings.IndexByte(" \t\r\n;&|()<>,]}", next) >= 0 || open != 0 && open != s[i] && next == open
}

func newSample(o occurrence, id, command string, hide *regexp.Regexp) sampleCand {
	command = maskHiding(maskSecrets, hide, command)
	s := sampleCand{stratum: 2, at: o.at, id: id, command: command, trigger: o.trigger}
	switch {
	case slices.ContainsFunc(strings.Split(command, "\n"), heredocRe.MatchString):
		s.stratum = 0
	case !strings.Contains(strings.TrimRight(command, "\n"), "\n"):
		s.stratum = 1
	}
	return s
}

// commandOf is input.command, else a script's input.code, else the whole input as compact JSON; "" for an input
// that holds nothing.
func commandOf(input json.RawMessage) string {
	fields := rawObject(input)
	for _, name := range []string{"command", "code"} {
		var command *string
		if json.Unmarshal(fields[name], &command) == nil && command != nil {
			return *command
		}
	}
	var b bytes.Buffer
	if json.Compact(&b, input) != nil || b.String() == "{}" || b.String() == "null" {
		return ""
	}
	return b.String()
}

// pickSamples takes up to two heredoc commands, then single-line ones, then other multi-line ones, five in all,
// the latest first inside each stratum. A sample is the head of the command, then its trigger lines.
func pickSamples(c []sampleCand, d *digest) []string {
	sort.Slice(c, func(i, j int) bool {
		a, b := c[i], c[j]
		if a.stratum != b.stratum {
			return a.stratum < b.stratum
		}
		if !a.at.Equal(b.at) {
			return a.at.After(b.at)
		}
		return a.id < b.id
	})
	var out []string
	heredocs := 0
	for _, s := range c {
		if s.stratum == 0 {
			if heredocs == 2 {
				continue
			}
			heredocs++
		}
		lines := append([]string{clip(d.hide, s.command, sampleLen)}, triggerLines(s.command, s.trigger, d.shown)...)
		if out = append(out, strings.Join(lines, "\n")); len(out) == maxSamples {
			break
		}
	}
	return out
}
