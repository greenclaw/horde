package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const shipUsage = "usage: horde ship <task> <pr>\n       horde ship --no-task <pr>"

// version is the git tag or describe string the binary was built from (-ldflags "-X main.version=<tag>").
var version = ""

// commit is the commit the binary was built from (-ldflags "-X main.commit=<sha>").
var commit = "unknown"

func versionString() string {
	if version != "" && version != commit {
		return version + " (" + commit + ")"
	}
	return commit
}

// prHead is the head commit of a pull request, read from GitHub in the main checkout.
var prHead = func(main string, pr int) (string, error) {
	cmd := exec.Command("gh", "pr", "view", strconv.Itoa(pr), "--json", "headRefOid", "-q", ".headRefOid")
	cmd.Dir = main
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("gh pr view %d: %w", pr, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// shell runs the ship command as `<shell> -c <command>`.
var shell = "sh"

var (
	digitsRe  = regexp.MustCompile(`^[0-9]+$`)
	commentRe = regexp.MustCompile(`\s*<!--.*-->\s*$`)
)

// shipCommand reads the ship command from the profile; "" means the project has none.
func shipCommand(profile string) string {
	data, _ := os.ReadFile(profile)
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "Ship command") {
			continue
		}
		rest := line
		if i := strings.Index(rest, ")"); i >= 0 {
			rest = rest[i:]
		}
		_, v, ok := strings.Cut(rest, ":")
		if !ok {
			return ""
		}
		v = strings.TrimSpace(commentRe.ReplaceAllString(strings.TrimSpace(v), ""))
		if len(v) >= 2 && strings.ContainsRune("\"'`", rune(v[0])) && v[len(v)-1] == v[0] {
			v = strings.TrimSpace(v[1 : len(v)-1])
		}
		if v == "" || strings.EqualFold(v, "none") || strings.HasPrefix(v, "TODO") {
			return ""
		}
		return v
	}
	return ""
}

// postAcceptPaths reads the Post-accept paths globs from the profile; nil means none are allowed.
func postAcceptPaths(profile string) []string {
	data, _ := os.ReadFile(profile)
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "Post-accept paths") {
			continue
		}
		_, v, ok := strings.Cut(line, ":")
		if !ok {
			return nil
		}
		v = strings.TrimSpace(commentRe.ReplaceAllString(strings.TrimSpace(v), ""))
		if len(v) >= 2 && strings.ContainsRune("\"'`", rune(v[0])) && v[len(v)-1] == v[0] {
			v = strings.TrimSpace(v[1 : len(v)-1])
		}
		if v == "" || strings.EqualFold(v, "none") || strings.HasPrefix(v, "TODO") {
			return nil
		}
		var globs []string
		for _, part := range strings.Split(v, ",") {
			p := strings.TrimSpace(part)
			if len(p) >= 2 && strings.ContainsRune("\"'`", rune(p[0])) && p[len(p)-1] == p[0] {
				p = strings.TrimSpace(p[1 : len(p)-1])
			}
			if p != "" {
				globs = append(globs, p)
			}
		}
		return globs
	}
	return nil
}

// matchPostAcceptGlob reports whether filePath matches pat under the Post-accept paths rules:
// "dir/**" matches every path under dir; any other pattern is matched with path.Match against the whole path.
func matchPostAcceptGlob(pat, filePath string) bool {
	if strings.HasSuffix(pat, "/**") {
		return strings.HasPrefix(filePath, strings.TrimSuffix(pat, "**"))
	}
	ok, err := path.Match(pat, filePath)
	return err == nil && ok
}

// checkPostAccept verifies that prHead is a non-merge descendant of acceptedHead in main
// and that every changed path matches one of globs.
func checkPostAccept(main, acceptedHead, prHead string, globs []string) (*postAcceptRecord, string) {
	if _, err := gitOut("-C", main, "cat-file", "-e", prHead+"^{commit}"); err != nil {
		return nil, fmt.Sprintf("PR head %s not found locally; git fetch first", prHead)
	}
	ancCmd := exec.Command("git", "-C", main, "merge-base", "--is-ancestor", acceptedHead, prHead)
	if _, err := ancCmd.Output(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil, "not a descendant"
		}
		if ee != nil && strings.TrimSpace(string(ee.Stderr)) != "" {
			return nil, "git failed: " + strings.TrimSpace(string(ee.Stderr))
		}
		return nil, fmt.Sprintf("git failed: %v", err)
	}
	merges, err := gitOut("-C", main, "rev-list", "--merges", acceptedHead+".."+prHead)
	if err != nil {
		return nil, fmt.Sprintf("git rev-list --merges failed: %v", err)
	}
	if fields := strings.Fields(merges); len(fields) > 0 {
		return nil, "merge commit " + fields[0]
	}
	diffCmd := exec.Command("git", "-C", main, "diff", "--name-only", "-z", "--no-renames", "--ignore-submodules=none", acceptedHead+".."+prHead)
	diffOut, err := diffCmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && strings.TrimSpace(string(ee.Stderr)) != "" {
			return nil, "git diff failed: " + strings.TrimSpace(string(ee.Stderr))
		}
		return nil, fmt.Sprintf("git diff failed: %v", err)
	}
	parts := strings.Split(string(diffOut), "\x00")
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	files := make([]string, 0, len(parts))
	files = append(files, parts...)
	for _, p := range files {
		matched := false
		for _, g := range globs {
			if matchPostAcceptGlob(g, p) {
				matched = true
				break
			}
		}
		if !matched {
			return nil, p + " is outside Post-accept paths"
		}
	}
	return &postAcceptRecord{From: acceptedHead, To: prHead, Files: files}, ""
}

// lastLine remembers the last non-empty line written through it.
type lastLine struct{ buf, last string }

func (l *lastLine) Write(p []byte) (int, error) {
	l.buf += string(p)
	for {
		line, rest, ok := strings.Cut(l.buf, "\n")
		if !ok {
			break
		}
		if s := strings.TrimRight(line, " \r"); s != "" {
			l.last = s
		}
		l.buf = rest
	}
	return len(p), nil
}

func (l *lastLine) result() string {
	if s := strings.TrimRight(l.buf, " \r"); s != "" {
		return s
	}
	return l.last
}

// holdDone passes lines through but keeps a DONE line, and the blank lines after it, until it knows that nothing else
// follows: ship prints its cleanup lines before that last line.
// ponytail: output is line-buffered; pass partial lines through if a ship command ever shows progress without newlines.
type holdDone struct {
	w          io.Writer
	line, held string
}

func (h *holdDone) Write(p []byte) (int, error) {
	h.line += string(p)
	for {
		line, rest, ok := strings.Cut(h.line, "\n")
		if !ok {
			return len(p), nil
		}
		h.line = rest
		h.take(line + "\n")
	}
}

func (h *holdDone) take(line string) {
	switch s := strings.TrimRight(line, " \r\n"); {
	case s == "" && h.held != "":
		h.held += line
	case s == "DONE":
		h.release()
		h.held = line
	default:
		h.release()
		io.WriteString(h.w, line)
	}
}

// end takes the line that has no newline, once the command has finished.
func (h *holdDone) end() {
	if h.line != "" {
		h.take(h.line)
		h.line = ""
	}
}

func (h *holdDone) release() {
	io.WriteString(h.w, h.held)
	h.held = ""
}

type postAcceptRecord struct {
	From  string   `json:"from"`
	To    string   `json:"to"`
	Files []string `json:"files"`
}

type shipRecord struct {
	PR         int               `json:"pr"`
	Command    string            `json:"command"`
	StartedAt  string            `json:"started_at"`
	FinishedAt string            `json:"finished_at"`
	Exit       int               `json:"exit"`
	LastLine   string            `json:"last_line"`
	OK         bool              `json:"ok"`
	PRHead     string            `json:"pr_head"`
	Head       string            `json:"head"`
	PostAccept *postAcceptRecord `json:"post_accept,omitempty"`
}

func runShip(args []string, stdout, stderr io.Writer) int {
	noTask := len(args) > 0 && args[0] == "--no-task"
	if noTask {
		args = args[1:]
	}
	if len(args) != 2-btoi(noTask) || !digitsRe.MatchString(args[len(args)-1]) {
		fmt.Fprintln(stderr, shipUsage)
		return 64
	}
	pr, err := strconv.Atoi(args[len(args)-1])
	if err != nil {
		fmt.Fprintln(stderr, shipUsage)
		return 64
	}
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: "+format+"\n", a...)
		return code
	}
	var taskDir, probe string
	if noTask {
		probe = "."
	} else {
		if taskDir, err = resolveTask(args[0]); err != nil {
			return fail(1, "%v", err)
		}
		probe = taskDir
	}
	common, err := commonDir(probe)
	if err != nil {
		return fail(1, "%v", err)
	}
	main := filepath.Dir(common)

	var sc stopCheck
	if !noTask {
		var problems []string
		sc, problems = acceptCheck(taskDir, stderr, false)
		problems = append(reportProblems(taskDir, nil, true, ""), problems...)
		if len(problems) > 0 {
			fmt.Fprintln(stdout, "not accepted, nothing was run:\n"+strings.Join(problems, "\n"))
			return 1
		}
		if status, summary := reportStatus(taskDir); !acceptedStatus(status) {
			fmt.Fprintf(stdout, "not accepted, nothing was run: the executor reports status %s\n%s\n", status, summary)
			return 1
		}
	}
	profilePath := filepath.Join(main, ".horde", "profile.md")
	command := shipCommand(profilePath)
	if command == "" {
		return fail(1, "this project has no ship command: set the Ship command line in %s", profilePath)
	}
	head, err := prHead(main, pr)
	if err != nil || head == "" {
		return fail(3, "the head of pull request %d is unknown (%v); refusing to ship on a guess", pr, err)
	}
	var postAccept *postAcceptRecord
	if !noTask {
		dirty := sc.Dirty
		if sc.Head == "" {
			dirty = true
			fmt.Fprintln(stderr, "note: stop-check.json has no head (written by an older binary); treated as an uncommitted tree, the head rule is skipped")
		} else if dirty {
			fmt.Fprintln(stderr, "note: the executor's tree had uncommitted changes at the stop check (the lead commits afterwards); the head rule is skipped")
		}
		if !dirty && head != sc.Head {
			globs := postAcceptPaths(profilePath)
			if len(globs) == 0 {
				fmt.Fprintf(stdout, "not accepted, nothing was run: the pull request head is %s but the accepted work is at %s; the executor must claim completion again on the new head\n", head, sc.Head)
				return 1
			}
			var reason string
			postAccept, reason = checkPostAccept(main, sc.Head, head, globs)
			if reason != "" {
				if strings.HasPrefix(reason, "PR head ") {
					fmt.Fprintf(stdout, "not accepted, nothing was run: %s\n", reason)
				} else {
					fmt.Fprintf(stdout, "not accepted, nothing was run: the pull request head is %s but the accepted work is at %s (%s); the executor must claim completion again on the new head\n", head, sc.Head, reason)
				}
				return 1
			}
		}
	}
	command = strings.ReplaceAll(command, "{pr}", strconv.Itoa(pr))

	last := &lastLine{}
	cmd := exec.Command(shell, "-c", command)
	cmd.Dir = main
	cmd.Env = append(os.Environ(), "HORDE_PR="+strconv.Itoa(pr), "HORDE_PR_HEAD="+head)
	out := &holdDone{w: stdout}
	cmd.Stdout = io.MultiWriter(out, last)
	cmd.Stderr = stderr
	started := time.Now()
	runErr := cmd.Run()
	out.end()
	code := 0
	if runErr != nil {
		code = 1
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0 {
			code = cmd.ProcessState.ExitCode()
		} else {
			fmt.Fprintf(stderr, "horde: ship command: %v\n", runErr)
		}
	}
	rec := shipRecord{PR: pr, Command: command, StartedAt: started.Format(time.RFC3339), FinishedAt: time.Now().Format(time.RFC3339),
		Exit: code, LastLine: last.result(), PRHead: head, PostAccept: postAccept}
	rec.OK = code == 0 && rec.LastLine == "DONE"
	rec.Head, _ = gitOut("-C", main, "rev-parse", "HEAD")
	path := filepath.Join(taskDir, "ship.json")
	if noTask {
		path = filepath.Join(main, ".horde", "ships", strconv.Itoa(pr)+".json")
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
	}
	if err := writeJSON(path, rec); err != nil {
		return fail(1, "cannot write %s: %v", path, err)
	}
	switch {
	case code != 0:
		return code
	case !rec.OK:
		return fail(1, "the ship command exited 0 but its last line is %q, not DONE: not shipped", rec.LastLine)
	}
	if !noTask {
		cleanup(taskDir, stdout) // what it leaves behind is printed and never changes the result of the ship
	}
	out.release() // the held DONE: after the cleanup lines, and only for a recorded success
	return 0
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
