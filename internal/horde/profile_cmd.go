package horde

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"horde/internal/repo"
)

const profileUsage = "usage: horde profile set <key> <value...> [--dir <dir>]"

// profileRefused are the normalised keys a beck must not set: the restriction's own inputs, and Ship command, which horde
// ship runs unsandboxed through sh -c. A key is refused when its normalised form starts with one of them.
var profileRefused = []string{"beck", "code dirs", "open dirs", "ship command"}

// profileMarkRe is the indent and list marker repo.ProfileLine skips before a key.
var profileMarkRe = regexp.MustCompile(`^\s*(?:[-*+] +)?`)

// profileNorm is the key a profile line is matched by: indent and list marker cut as repo.ProfileLine does, trimmed, cut
// at its " (" label, lower case.
func profileNorm(key string) string {
	key, _, _ = strings.Cut(strings.TrimSpace(profileMarkRe.ReplaceAllString(key, "")), " (")
	return strings.ToLower(strings.TrimSpace(key))
}

// profileSetRefusal says why key may not be set to value, "" when it may.
func profileSetRefusal(key, value string) string {
	switch {
	case strings.TrimSpace(key) == "" || strings.ContainsAny(key, ":\n\r") || strings.Contains(key, "<!--"):
		return "a key must be non-empty without a newline, \":\" or \"<!--\""
	case strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\n\r"):
		return "a value must be non-empty without a newline"
	}
	n := profileNorm(key)
	if n == "ship command" && (value == "none" || value == "merge") {
		return ""
	}
	for _, r := range profileRefused {
		if strings.HasPrefix(n, r) {
			if r == "ship command" {
				return "Ship command takes only none or merge here: horde ship runs it outside the sandbox"
			}
			return key + " defines the beck's own restriction: the owner sets it"
		}
	}
	return ""
}

// profileSetText rewrites the value of the first line whose normalised key equals key's (after the indent and list marker
// repo.ProfileLine skips), keeping that prefix, its label and its comment, or appends "key: value". It returns the new
// text and the old value.
func profileSetText(text, key, value string) (string, string) {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		pre := profileMarkRe.FindString(line)
		body := line[len(pre):]
		if !profileKeyRe.MatchString(body) {
			continue
		}
		k, _, _ := strings.Cut(body, ":")
		if profileNorm(k) == profileNorm(key) {
			old := profileField(body, k)
			lines[i] = pre + k + ": " + value + anyCommentRe.FindString(body)
			return strings.Join(lines, "\n"), old
		}
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text + profileKey(key) + ": " + value + "\n", ""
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
	if len(rest) < 3 || rest[0] != "set" {
		fmt.Fprintln(stderr, profileUsage)
		return 64
	}
	key, value := rest[1], strings.Join(rest[2:], " ")
	if why := profileSetRefusal(key, value); why != "" {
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
	path := filepath.Join(main, ".horde", "profile.md")
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stdout, "profile: refused no %s: run horde init first\n", path)
		return 1
	}
	text, old := profileSetText(string(data), key, value)
	if err := repo.WriteAtomic(path, []byte(text)); err != nil {
		fmt.Fprintln(stdout, "profile: refused", err)
		return 1
	}
	fmt.Fprintf(stdout, "profile: %s: %s -> %s\n", profileKey(key), old, value)
	if err := profileLog(main, profileKey(key), old, value); err != nil {
		fmt.Fprintln(stderr, "horde profile: log:", err)
	}
	return 0
}

// profileLog appends a profile-set row to <data dir>/beck/log.jsonl when the repository has a beck (its settings file).
func profileLog(main, key, old, value string) error {
	data, err := repo.DataDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(data, "beck")
	if _, err := os.Stat(filepath.Join(dir, beckID(main)+".json")); err != nil {
		return nil // ponytail: no beck settings, no beck to audit
	}
	row, _ := json.Marshal(map[string]string{"time": time.Now().Format(time.RFC3339), "repo": main, "event": "profile-set",
		"key": key, "old": old, "new": value})
	return beckAppend(dir, row)
}
