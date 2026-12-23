package digest

// Denied calls: the two other ways a session is stopped besides a hook, a permission rule and the sandbox. A result
// does not always name its tool and never its command, so the group key is made from the call's own tool_use row,
// read once the duplicates are gone.

import (
	"encoding/json"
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

var (
	// The harness's own answer to a call a rule denies, behind the same wrappers as a hook's refusal.
	permissionRe = regexp.MustCompile(refusedPrefix + `(?:Permission to (?:use [\w-]+|edit )(?s:.*)has been denied|` +
		`File is in a directory that is denied by your permission settings\.(?:</tool_use_error>)?\s*\z)`)
	// what a shell prints when the sandbox stops a write
	sandboxRe = regexp.MustCompile(`(?i:operation not permitted)|attempt to write a readonly database`)

	// one word of a command, its quoted parts kept whole, or what ends a simple command
	shellWordRe = regexp.MustCompile(`(?:'[^']*'|"(?:\\.|[^"\\])*"|\\.|[^\s;&|()<>'"\\])+|[;&|\n]`)
	commentRe   = regexp.MustCompile(`(?m)^\s*#.*$`)
	assignRe    = regexp.MustCompile(`^\w+\+?=`)
)

// deniedClass is how the text of a call's error result says the call was stopped, "" when it does not.
func deniedClass(text string) string {
	switch {
	case permissionRe.MatchString(text):
		return deniedPermission
	case sandboxRe.MatchString(text):
		return deniedSandbox
	}
	return ""
}

// firstWords names a shell command in a group key: the first word of its first simple command, and for git, gh, horde
// and agent-deck the subcommand after their global flags.
func firstWords(command string) string {
	command = strings.ReplaceAll(commentRe.ReplaceAllString(command, ""), "\\\n", " ")
	var words []string
	for _, w := range shellWordRe.FindAllString(command, -1) {
		if len(w) == 1 && strings.Contains(";&|\n", w) {
			if len(words) > 0 {
				break
			}
		} else if len(words) > 0 || !assignRe.MatchString(w) {
			words = append(words, w)
		}
	}
	if len(words) == 0 {
		return ""
	}
	name := filepath.Base(words[0])
	if !slices.Contains([]string{"git", "gh", "horde", "agent-deck"}, name) {
		return repo.FirstRunes(repo.CollapseSpace(words[0]), 80) // a path stays whole, so that shown can hide it
	}
	for i := 1; i < len(words); i++ {
		switch w := words[i]; {
		case slices.Contains([]string{"-C", "-c", "-p", "-R", "--profile", "--repo", "--git-dir", "--work-tree"}, w):
			i++ // its value
		case !strings.HasPrefix(w, "-"):
			return name + " " + repo.FirstRunes(repo.CollapseSpace(w), 80)
		}
	}
	return name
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

// keyDenied gives every denied event from from on its group key. One whose call is not in its file cannot be keyed:
// it is dropped with a note. Earlier and later ones are dropped unread.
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
	for file, ids := range wanted {
		missing += len(ids)
		d.readCalls(file, buf, ids, func(id string, o occurrence, tool string, input json.RawMessage) {
			missing--
			if o.key = deniedKey(o.key, tool, commandOf(input)); o.key != "" {
				events[eventID{eventDenied, id}] = o
			}
		})
	}
	if missing > 0 {
		d.note("skipped %d denied results whose call is not in their transcript", missing)
	}
}
