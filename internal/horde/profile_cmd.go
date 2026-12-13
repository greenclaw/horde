package horde

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"horde/internal/repo"
)

const profileUsage = "usage: horde profile set <key> <value...>|--value-file <file> [--dir <dir>]"

// profileRefused are the normalised keys a beck must not set: the restriction's own inputs, Ship command, which horde
// ship runs unsandboxed through sh -c, Post-accept paths, whose globs let commits after acceptance ship without review,
// and Regenerable, whose command horde gate runs unsandboxed. Ship command none or merge and Regenerable none run no
// command and are let through.
// A key is refused when its normalised form starts with one of them.
var profileRefused = []string{"beck", "code dirs", "open dirs", "ship command", "post-accept paths", "regenerable"}

// profileMarkRe is the indent and the list markers before a key (repo.ProfileLine skips one marker; every one is cut here,
// so "- - Ship command" is still refused).
var profileMarkRe = regexp.MustCompile(`^\s*(?:[-*+]\s+)*`)

// profileNorm is the key a profile line is matched by: indent and list marker cut as repo.ProfileLine does, trimmed, cut
// at its " (" label, lower case.
func profileNorm(key string) string {
	key, _, _ = strings.Cut(strings.TrimSpace(profileMarkRe.ReplaceAllString(key, "")), " (")
	return strings.ToLower(strings.TrimSpace(key))
}

// profileSetRefusal says why key may not be set to value, "" when it may.
func profileSetRefusal(key, value string) string {
	switch {
	case profileKey(key) == "" || strings.ContainsAny(key, ":\n\r") || strings.Contains(key, "<!--"):
		return "a key must be non-empty without a newline, \":\" or \"<!--\""
	case strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\n\r"):
		return "a value must be non-empty without a newline"
	}
	n := profileNorm(key)
	if n == "ship command" && (value == "none" || value == "merge") || n == "regenerable" && value == "none" {
		return ""
	}
	for _, r := range profileRefused {
		if strings.HasPrefix(n, r) {
			switch r {
			case "ship command":
				return "Ship command takes only none or merge here: horde ship runs it outside the sandbox"
			case "post-accept paths":
				return "Post-accept paths: widening it lets commits made after acceptance ship without review; the owner sets it"
			case "regenerable":
				return "Regenerable: horde gate runs its command outside the sandbox; the owner sets it"
			}
			return key + " defines the beck's own restriction: the owner sets it"
		}
	}
	return ""
}

// profileLineKey is a line's key: the text before its first ":" outside parentheses, so a label may hold ":".
func profileLineKey(body string) (string, bool) {
	depth := 0
	for i, c := range body {
		switch {
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case c == ':' && depth == 0:
			return body[:i], true
		}
	}
	return "", false
}

// keptComments are the HTML comments of a profile line a rewrite keeps: all but horde init's derived marker, since
// the new value is a person's decision.
func keptComments(line string) string {
	var kept []string
	for _, c := range anyCommentRe.FindAllString(line, -1) {
		if !strings.HasPrefix(strings.TrimSpace(c), "<!-- derived:") {
			kept = append(kept, c)
		}
	}
	return strings.Join(kept, "")
}

// profileSetText rewrites the value of the first line whose normalised key equals key's (after the indent and list
// markers), keeping that prefix, its label and its comments except horde init's derived marker, or appends "key: value". It returns the new text, the old
// value, the written line and the key a reader finds it by (the line's key without its label).
func profileSetText(text, key, value string) (out, old, line, readKey string) {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		pre := profileMarkRe.FindString(l)
		body := l[len(pre):]
		k, ok := profileLineKey(body)
		if !ok || profileNorm(k) != profileNorm(key) {
			continue
		}
		lines[i] = pre + k + ": " + value + keptComments(body)
		readKey, _, _ = strings.Cut(strings.TrimSpace(k), " (")
		return strings.Join(lines, "\n"), profileFieldValue(body[len(k)+1:]), lines[i], readKey
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	line = profileKey(key) + ": " + value
	readKey, _, _ = strings.Cut(profileKey(key), " (")
	return text + line + "\n", "", line, readKey
}

// profileKey is key as written: indent and list marker cut, trimmed.
func profileKey(key string) string {
	return strings.TrimSpace(profileMarkRe.ReplaceAllString(key, ""))
}

func runProfile(args []string, stdout, stderr io.Writer) int {
	// --dir is read only at the end, where the usage puts it, so a value may hold the word
	dir, rest := ".", args
	switch n := len(args); {
	case n >= 2 && args[n-2] == "--dir":
		dir, rest = args[n-1], args[:n-2]
	case n >= 1 && strings.HasPrefix(args[n-1], "--dir="):
		dir, rest = strings.TrimPrefix(args[n-1], "--dir="), args[:n-1]
	case n >= 1 && args[n-1] == "--dir":
		rest = nil
	}
	if len(rest) < 3 || rest[0] != "set" || rest[2] == "--value-file" && len(rest) != 4 {
		fmt.Fprintln(stderr, profileUsage)
		return 64
	}
	key, value := rest[1], strings.Join(rest[2:], " ")
	valueFile := rest[2] == "--value-file"
	if why := profileSetRefusal(key, value); why != "" && !valueFile {
		fmt.Fprintf(stdout, "profile: refused %s\n", why)
		return 1
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		fmt.Fprintln(stdout, "profile: refused", err)
		return 1
	}
	main, err := beckMain(abs)
	if err != nil {
		fmt.Fprintln(stdout, "profile: refused", err)
		return 1
	}
	if valueFile {
		if value, err = profileValueFile(main, rest[3]); err != nil {
			fmt.Fprintln(stdout, "profile: refused", err)
			return 1
		}
		if why := profileSetRefusal(key, value); why != "" {
			fmt.Fprintf(stdout, "profile: refused %s\n", why)
			return 1
		}
	}
	path := filepath.Join(main, ".horde", "profile.md")
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stdout, "profile: refused no %s: run horde init first\n", path)
		return 1
	}
	text, old, line, readKey := profileSetText(string(data), key, value)
	// the readers take the first line starting with the key (repo.ProfileLine): a set they would not see is refused
	if got, ok := repo.ProfileLine([]byte(text), readKey); !ok || got != profileReadForm(line) {
		fmt.Fprintf(stdout, "profile: refused the readers would read %q for %s, not the written %q: edit %s by hand\n", got, readKey, line, path)
		return 1
	}
	if err := repo.WriteAtomic(path, []byte(text)); err != nil {
		fmt.Fprintln(stdout, "profile: refused", err)
		return 1
	}
	fmt.Fprintf(stdout, "profile: %s: %s -> %s\n", profileKey(key), old, value)
	if err := profileLog(main, profileKey(key), old, value); err != nil {
		fmt.Fprintln(stdout, "profile: written, but the beck log row failed:", err)
		return 1
	}
	return 0
}

// profileValueFile is the value a --value-file holds: its text with one trailing newline cut. A backtick or $( anywhere in
// a beck's command line keeps it sandboxed, where the profile is read-only (beckExcluded), so such a value comes from a file.
// horde profile itself runs outside the sandbox, which hides credential files: only a regular file inside the main
// checkout with a single link is read, symlinks resolved, so the beck cannot copy a hidden file into the profile. A
// relative path is read from the cwd, like every file argument.
// ponytail: a directory of the path swapped for a symlink between the check and the open is still followed; only the
// final component is held by O_NOFOLLOW. That needs a cheating coordinator, which the threat model excludes.
func profileValueFile(main, path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(real, main+string(filepath.Separator)) {
		return "", fmt.Errorf("--value-file %s is outside the main checkout %s: write the value file under it, e.g. in .horde/", path, main)
	}
	f, err := profileOpen(real, path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<16+1))
	if err != nil {
		return "", err
	}
	if len(data) > 1<<16 {
		return "", fmt.Errorf("--value-file %s is over 64 KiB", path)
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"), nil
}

// profileOpen opens the checked path real (named path in errors) without following a final symlink swapped in after the
// check, and without waiting for a FIFO's writer, then holds the opened file to one regular file with one link.
func profileOpen(real, path string) (*os.File, error) {
	f, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("--value-file %s: %v", path, err)
	}
	st, err := f.Stat()
	switch {
	case err != nil:
	case !st.Mode().IsRegular():
		err = fmt.Errorf("--value-file %s is not a regular file", path)
	default:
		if s, ok := st.Sys().(*syscall.Stat_t); !ok || s.Nlink != 1 {
			err = fmt.Errorf("--value-file %s has more than one hard link: write a fresh file", path)
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// profileReadForm is line as repo.ProfileLine returns it.
func profileReadForm(line string) string {
	got, _ := repo.ProfileLine([]byte(line), "")
	return got
}

// profileLog appends a profile-set row to <data dir>/beck/log.jsonl when the repository has a beck (its settings file).
func profileLog(main, key, old, value string) error {
	data, err := repo.DataDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(data, "beck")
	if _, err := os.Stat(filepath.Join(dir, beckID(main)+".json")); os.IsNotExist(err) {
		return nil // no beck settings, no beck to audit
	} else if err != nil {
		return err
	}
	row, _ := json.Marshal(map[string]string{"time": time.Now().Format(time.RFC3339), "repo": main, "event": "profile-set",
		"key": key, "old": old, "new": value})
	return beckAppend(dir, row)
}
