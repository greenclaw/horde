package repo

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Every git this process starts, through a helper here or not, inherits both: git replace on a pull request's head, or
// other parents for it in .git/info/grafts, would show horde another commit or history than the one GitHub holds and
// merges (2026-12-24). The graft file must be a path that cannot exist: an empty one still prints git's graft hint.
func init() {
	_ = os.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
	_ = os.Setenv("GIT_GRAFT_FILE", "/dev/null/none")
}

// GitOut runs git and returns trimmed stdout; a failure carries git's own stderr, or the exec error when git did not start.
func GitOut(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(ee.Stderr)))
	case err != nil:
		return "", fmt.Errorf("cannot run git: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// CommonDir is the repository's shared git directory, the same for the main checkout and every worktree.
func CommonDir(dir string) (string, error) { return CommonDirBy(GitOut, dir) }

// CommonDirBy is CommonDir with the caller's way to run git.
func CommonDirBy(git func(args ...string) (string, error), dir string) (string, error) {
	common, err := git("-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	bare, err := git("--git-dir="+common, "rev-parse", "--is-bare-repository")
	if err != nil {
		return "", err
	}
	if bare == "true" {
		return "", fmt.Errorf("unsupported layout: %s is a bare repository, horde needs a repository with a main checkout", common)
	}
	if filepath.Base(common) != ".git" {
		return "", fmt.Errorf("unsupported layout: git dir %s has no main checkout next to it", common)
	}
	return common, nil
}

// WriteAtomic writes through a temp file in the same directory and renames it over path, so a crash never leaves a half-written file.
// The temp file is created 0o644 before the umask, like os.WriteFile did.
func WriteAtomic(path string, data []byte) error {
	return WriteAtomicMode(path, data, 0o644)
}

// WriteAtomicMode writes data to path atomically with perm. Executable modes (any execute bit set)
// are enforced with Chmod before rename; non-executable modes follow the process umask.
func WriteAtomicMode(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	var f *os.File
	var err error
	for i := 0; i < 100; i++ { // O_EXCL: retry on a name clash
		name := filepath.Join(dir, fmt.Sprintf(".horde-tmp-%d-%d", os.Getpid(), time.Now().UnixNano()))
		if f, err = os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm); !errors.Is(err, os.ErrExist) {
			break
		}
	}
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if perm&0o111 != 0 {
		if err := f.Chmod(perm); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// WriteJSON writes v as indented JSON with mode 0o644.
func WriteJSON(path string, v any) error { return WriteJSONMode(path, v, 0o644) }

// WriteJSONMode takes 0o600 for records that can quote commands or their output.
func WriteJSONMode(path string, v any, mode os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteAtomicMode(path, append(data, '\n'), mode)
}

// MainCheckout finds the main checkout from a working directory with file operations only (no git process).
// It returns the checkout only when it holds a .horde/ directory.
func MainCheckout(cwd string) (string, bool) {
	if !filepath.IsAbs(cwd) {
		return "", false
	}
	for d := filepath.Clean(cwd); ; d = filepath.Dir(d) {
		if main, found := CheckoutAt(d); found {
			fi, err := os.Stat(filepath.Join(main, ".horde"))
			return main, err == nil && fi.IsDir()
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

// CheckoutAt resolves the .git entry of d: a directory is a main checkout; a file points at a worktree's git dir,
// whose commondir leads to the shared git dir; a file without commondir (a submodule) is its own main checkout.
func CheckoutAt(d string) (string, bool) {
	git := filepath.Join(d, ".git")
	fi, err := os.Lstat(git)
	if err != nil {
		return "", false
	}
	if fi.IsDir() {
		return d, true
	}
	data, err := os.ReadFile(git)
	if err != nil {
		return "", false
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return "", false
	}
	gitdir = strings.TrimSpace(gitdir)
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(d, gitdir)
	}
	common, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return d, true
	}
	c := strings.TrimSpace(string(common))
	if !filepath.IsAbs(c) {
		c = filepath.Join(gitdir, c)
	}
	return filepath.Dir(filepath.Clean(c)), true
}

// DataDir: $HORDE_HOME, else $XDG_DATA_HOME/horde, else ~/.local/share/horde.
func DataDir() (string, error) {
	if d := os.Getenv("HORDE_HOME"); d != "" {
		return d, nil
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "horde"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "horde"), nil
}

// Sum is the hex SHA-256 of content.
func Sum(content string) string {
	h := sha256.Sum256([]byte(content))
	return hex.EncodeToString(h[:])
}

// Str reads a nested string field; anything else yields "".
func Str(m map[string]any, path ...string) string {
	s, _ := Nested(m, path...).(string)
	return s
}

// Nested reads the value at path in nested JSON objects; a missing key or a non-object on the way yields nil.
func Nested(m map[string]any, path ...string) any {
	var v any = m
	for _, k := range path {
		mm, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = mm[k]
	}
	return v
}

const maxLine = 256 << 20 // a longer transcript line is reported as unreadable

// EachLine calls fn for every line of a file until it returns false; the slice is valid only during the call.
func EachLine(path string, buf []byte, fn func([]byte) bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(buf, maxLine)
	for sc.Scan() && fn(sc.Bytes()) {
	}
	return sc.Err()
}

// FirstRunes is the first n runes of s.
func FirstRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// OneLine is the display form of a command or a text: the first n characters, newlines shown as ⏎.
func OneLine(s string, n int) string { return strings.ReplaceAll(FirstRunes(s, n), "\n", "⏎") }

// CreateUnique writes content to <dir>/<base>.md, or <base>-2.md and so on when that name is taken.
func CreateUnique(dir, base string, content []byte) (string, error) {
	for n := 1; ; n++ {
		name := base + ".md"
		if n > 1 {
			name = base + "-" + strconv.Itoa(n) + ".md"
		}
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(content)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(filepath.Join(dir, name))
			return "", err
		}
		return name, nil
	}
}

// AppendLine adds one line with a single O_APPEND write.
// A file that does not end in a newline gets one first, in the same write, so the rows stay apart.
func AppendLine(path string, line []byte) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if fi, serr := f.Stat(); serr == nil && fi.Size() > 0 {
		last := make([]byte, 1)
		if _, rerr := f.ReadAt(last, fi.Size()-1); rerr == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, err = f.Write(line)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// CollapseSpace replaces every run of whitespace with one space; it does not trim.
func CollapseSpace(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	if space {
		b.WriteByte(' ')
	}
	return b.String()
}

// ReposFile is the registry of repositories that use horde: `<data dir>/repos`, one main-checkout path per line.
func ReposFile() (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "repos"), nil
}

// ReadRepos lists the registered main checkouts; no registry is an empty list.
func ReadRepos() ([]string, error) {
	path, err := ReposFile()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var repos []string
	for _, l := range strings.Split(string(data), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			repos = append(repos, l)
		}
	}
	return repos, nil
}

// FromOrigin is what parse reads from dir's origin: from the configured URL, else, when that names nothing, from the
// one git remote get-url gives (url.*.insteadOf applied). The configured one goes first, so a rewrite to a mirror does
// not hide the host. No origin is ("", nil); a git failure or parse's own error is returned.
func FromOrigin(dir string, parse func(url string) (string, error)) (string, error) {
	raw, err := DoneRun(dir, "git", "config", "--get", "remote.origin.url")
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return "", nil
		}
		return "", fmt.Errorf("git config --get remote.origin.url: %w", err)
	}
	name, resErr := parse(raw)
	if name != "" {
		return name, nil
	}
	resolved, err := DoneRun(dir, "git", "remote", "get-url", "origin")
	if err != nil {
		if resErr == nil {
			resErr = fmt.Errorf("git remote get-url origin: %w", err)
		}
		return "", resErr
	}
	if resolved != raw {
		name, err2 := parse(resolved)
		if name != "" {
			return name, nil
		}
		if resErr == nil {
			resErr = err2
		}
	}
	return "", resErr
}

// Canon is the cleaned path with symlinks resolved; a path that cannot be resolved (gone) stays cleaned.
func Canon(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

// FileExists reports whether path is a regular file (or a symlink to one).
func FileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

var notAlnumRe = regexp.MustCompile(`[^A-Za-z0-9]`)

// ProjectDirName is how Claude Code names a path's directory under <config dir>/projects: every character but a letter
// or a digit made '-'. (It hashes a name longer than 200 characters, which this does not follow.)
func ProjectDirName(path string) string { return notAlnumRe.ReplaceAllString(path, "-") }

// ClaudeConfigDir is Claude Code's user config directory: CLAUDE_CONFIG_DIR, else ~/.claude.
func ClaudeConfigDir() (string, error) {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".claude"), err
}
