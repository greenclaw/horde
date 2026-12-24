package digest

// Denied calls: the two other ways a session is stopped besides a hook, a permission rule and the sandbox. A result
// does not always name its tool and never its command, so the group key is made from the call's own tool_use row,
// read once the duplicates are gone.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

const (
	eventDenied = "denied"
	// what a denied event's key holds until its call is read
	deniedPermission = "permission denied"
	deniedSandbox    = "sandbox"
)

// the sandbox's words, as programs print them
const sandboxWords = `(?:(?i:operation not permitted)|attempt to write a readonly database)`

var (
	// The harness's own answer to a call a rule denies, behind the same wrappers as a hook's refusal. The tool it
	// names there is the second capture. The last form is a shell command's write to a path a rule denies.
	permissionRe = regexp.MustCompile(refusedPrefix + `(?:Permission to (?:use ([\w-]+)|edit )(?s:.*)has been denied|` +
		`File is in a directory that is denied by your permission settings\.(?:</tool_use_error>)?\s*\z|` +
		`(?:Output redirection|[\w./-]+) to '[^\n]*' was blocked by a deny rule\.)`)

	// A line shaped like a program's own error: not indented; the words end it, but for a path, a code or Node's
	// ", <call> '<path>'" printed after them, behind "<program>: ", a path and a colon, sqlite3's "error near line N: "
	// or a chain of two ": " (a wrapped error, whose first part is prose); or zsh's words-then-path, whose path may
	// hold spaces; or they are in parentheses at its end; or a JSON answer's "error" or "message" member that ends in
	// them, indented or not. The same words in other output (a log's prose, a test's indented log, a search's match)
	// are passed on.
	sandboxLineRe = regexp.MustCompile(`^(?:(?:(?:[^\s:]+(?::\d+)?:|[^\s:][^:]*/[^\s:]*:) (?:.*: )?(?:\[Errno \d+\] )?|` +
		`\S.*: .*: |(?:Runtime |Parse )?[Ee]rror near line \d+: )` + sandboxWords +
		`(?:: (?:'[^']*'|\S+)| \(\d+\)|, \w+ '[^']*'(?: -> '[^']*')?)?|` +
		`(?:\(eval\)|zsh):\d+: ` + sandboxWords + `: .+|\S.*\((?:errno=)?` + sandboxWords + `\)|` +
		`\s*"(?:error|message)"\s*:\s*".*` + sandboxWords + `(?: \(\d+\))?",?)\s*$`)
	// a search's or a compiler's "file:line:" match, which a shell's "zsh:1:" is not
	fileLineRe  = regexp.MustCompile(`^[^\s:]+(?::\d+[:-]|\.\w+-\d+-)`)
	shellLineRe = regexp.MustCompile(`^(?:\(eval\)|(?:\S*/)?-?(?:zsh|bash|sh)):\d+: `)
)

// a redirection with its target, or one word (first capture) with its quoted parts kept whole, or what ends a simple
// command (second capture)
const shellWord = `(?:'[^']*'|"(?:\\.|[^"\\])*"|\\.|[^\s;&|()<>'"\\])+`

var (
	shellTokenRe = regexp.MustCompile(`\d*(?:&>>?|>>?[&|]?|<<<|<<-?|<[&>]?)[ \t]*(?:` + shellWord + `)?|(` + shellWord + `)|([;&|\n()])`)
	commentRe    = regexp.MustCompile(`(?m)^\s*#.*$`)
	assignRe     = regexp.MustCompile(`^\w+\+?=`)
	unquoter     = strings.NewReplacer(`'`, "", `"`, "", `\`, "")
)

// the programs named with their subcommand, each with its global flags that take the next word as a value
var globalFlags = map[string][]string{
	"git":        {"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env"},
	"gh":         {"-R", "--repo"},
	"horde":      nil,
	"agent-deck": {"-p", "--profile", "-g", "--group", "--select"},
}

// deniedClass is how the text of a call's error result says the call was stopped, "" when it does not, and the tool
// the text or its wrapper names, "" when neither does.
func deniedClass(text string) (class, tool string) {
	if m := permissionRe.FindStringSubmatch(text); m != nil {
		return deniedPermission, cmp.Or(m[2], m[1])
	}
	for _, line := range strings.Split(text, "\n") {
		if sandboxLineRe.MatchString(line) && (!fileLineRe.MatchString(line) || shellLineRe.MatchString(line)) {
			return deniedSandbox, ""
		}
	}
	return "", ""
}

// dropSubstitutions replaces every $(...) and backtick pair with a placeholder: it is a part of the word around it,
// not a command of its own.
func dropSubstitutions(command string) string {
	var b strings.Builder
	depth, tick := 0, false
	for i := 0; i < len(command); i++ {
		switch c := command[i]; {
		case depth > 0 && c == '(':
			depth++
		case depth > 0 && c == ')':
			depth--
		case depth > 0:
		case tick:
			tick = c != '`'
		case c == '`':
			tick = true
			b.WriteString("$…")
		case strings.HasPrefix(command[i:], "$("):
			depth, i = 1, i+1
			b.WriteString("$…")
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

const wordLen = 80 // of a command's name or subcommand in a group key

// firstWords names a shell command in a group key: the first word of its first simple command, and for git, gh, horde
// and agent-deck the subcommand after their global flags.
func firstWords(command string) string {
	prefix, word := commandWords(command)
	return prefix + repo.FirstRunes(word, wordLen)
}

// commandWords is firstWords before the cut: word is the part that gets cut.
func commandWords(command string) (prefix, word string) {
	command = dropSubstitutions(commentRe.ReplaceAllString(command, ""))
	var words []string
	for _, m := range shellTokenRe.FindAllStringSubmatch(strings.ReplaceAll(command, "\\\n", " "), -1) {
		word, end := m[1], m[2]
		if end != "" && len(words) > 0 {
			break
		}
		// before the program: assignments, and the words that only group or negate
		if word == "" || len(words) == 0 && (assignRe.MatchString(word) || word == "{" || word == "}" || word == "!") {
			continue
		}
		words = append(words, unquoter.Replace(word))
	}
	if len(words) == 0 {
		return "", ""
	}
	name := filepath.Base(words[0])
	flags, known := globalFlags[name]
	if !known {
		return "", repo.CollapseSpace(words[0]) // a path stays whole, so that it can be hidden
	}
	for i := 1; i < len(words); i++ {
		switch w := words[i]; {
		case slices.Contains(flags, w):
			i++ // its value
		case !strings.HasPrefix(w, "-"):
			return name + " ", repo.CollapseSpace(w)
		}
	}
	return "", name
}

// deniedKey is the group of a denied call, "" when the call shows that its result is no denial: the sandbox stops
// what a shell runs, and the same words from another tool are text it passed on.
func deniedKey(class, tool, command string) string {
	if class == deniedSandbox && tool != "Bash" {
		return ""
	}
	key := tool + ": " + class
	if words := firstWords(command); tool == "Bash" && words != "" {
		key += ": " + words
	}
	return key
}

// keyDenied gives every denied event from from on its group key. One whose call is not in its file is keyed by the
// tool its result names, so it has no sample; one that names none is dropped with a note. Earlier and later events
// are dropped unread.
func (d *digest) keyDenied(events map[eventID]occurrence, from time.Time, buf []byte) {
	wanted := map[string]map[string]occurrence{} // file -> tool_use id of a denied call
	for id, o := range events {
		if id.event != eventDenied {
			continue
		}
		delete(events, id)
		if o.at.Before(from) || !o.at.Before(d.Until) {
			continue
		}
		if wanted[o.file] == nil {
			wanted[o.file] = map[string]occurrence{}
		}
		wanted[o.file][id.id] = o
	}
	missing := 0
	key := func(id string, o occurrence, tool, command string) {
		class := o.key
		if o.key = deniedKey(class, tool, command); o.key != "" {
			o.label = o.key
			if prefix, word := commandWords(command); tool == "Bash" && word != "" {
				o.label = keyLabel(d.hide, tool+": "+class+": "+prefix, word, wordLen)
			}
			events[eventID{eventDenied, id}] = o
		}
	}
	for file, ids := range wanted {
		d.readCalls(file, buf, ids, func(id string, o occurrence, tool string, input json.RawMessage) {
			key(id, o, tool, commandOf(input))
		})
		for id, o := range ids { // what is left has no call
			if o.tool == "" {
				if !o.at.Before(d.Since) { // the note is about the window, not the one before it
					missing++
				}
				continue
			}
			key(id, o, o.tool, "")
		}
	}
	if missing > 0 {
		d.unkeyed = fmt.Sprintf("skipped %d denied results whose call is not in their transcript", missing)
		d.note("%s", d.unkeyed)
	}
}
