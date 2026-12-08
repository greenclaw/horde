package horde

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const shipUsage = "usage: horde ship [--keep] <task> [<pr>]\n       horde ship [--keep] --tasks <task> <task>...\n" +
	"       horde ship [--keep] --tasks <task>... <pr> --review <file> --head <sha>\n       horde ship --no-task <pr>"

// version is the git tag or describe string the binary was built from (-ldflags "-X horde/internal/horde.version=<tag>").
var version = ""

// commit is the commit the binary was built from (-ldflags "-X horde/internal/horde.commit=<sha>").
var commit = "unknown"

func versionString() string {
	if version != "" && version != commit {
		return version + " (" + commit + ")"
	}
	return commit
}

// prInfo is what GitHub shows of a pull request's head branch.
type prInfo struct {
	Oid   string `json:"headRefOid"`
	Ref   string `json:"headRefName"`
	Cross bool   `json:"isCrossRepository"`
}

const (
	shipCallTimeout = 10 * time.Second // one gh or ls-remote call
	shipPollEvery   = 3 * time.Second
	shipWaitLimit   = 30 * time.Second
)

// shipSleep and shipNow are replaced by tests (the shape of sleep and now in scripts/ship/main.go).
var (
	shipSleep = time.Sleep
	shipNow   = time.Now
)

var sha40Re = regexp.MustCompile(`^[0-9a-f]{40}$`)

// prHead reads the head of a pull request from GitHub in the main checkout.
var prHead = func(main string, pr int, timeout time.Duration) (prInfo, error) {
	var info prInfo
	out, err := doneRunFor(timeout, nil, main, "gh", "pr", "view", strconv.Itoa(pr), "--json", "headRefOid,headRefName,isCrossRepository")
	if err == nil {
		if err = json.Unmarshal([]byte(out), &info); err != nil {
			err = fmt.Errorf("gh pr view %d: %w", pr, err)
		}
	}
	return info, err
}

// pushedHead is the sha origin holds for exactly refs/heads/<ref>; "" when it cannot be told (a note says why
// when origin could not be read) or the branch is absent.
func pushedHead(main, ref string, stderr io.Writer) string {
	out, err := doneRunFor(shipCallTimeout, nil, main, "git", "ls-remote", "origin", "refs/heads/"+ref)
	if err != nil {
		line, _, _ := strings.Cut(err.Error(), "\n")
		fmt.Fprintf(stderr, "note: could not read origin's branch %s (%s); not checking for GitHub lag\n", ref, line)
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "refs/heads/"+ref && sha40Re.MatchString(f[0]) {
			return f[0]
		}
	}
	return ""
}

type waitedRecord struct {
	Old      string `json:"old"`
	Pushed   string `json:"pushed"`
	Seconds  int    `json:"seconds"`
	CaughtUp bool   `json:"caught_up"` // the wait ended because GitHub showed the pushed or a newer head
}

// readPRHead reads the PR head and, when origin holds a different sha for its branch (GitHub lags a push),
// re-reads it every shipPollEvery until it equals the pushed sha or moves off the first read (a newer push),
// for at most shipWaitLimit from the first read. refuse is a message when GitHub never caught up.
func readPRHead(main string, pr int, stderr io.Writer) (head string, w *waitedRecord, refuse string, err error) {
	start := shipNow()
	info, err := prHead(main, pr, shipCallTimeout)
	if err != nil || !sha40Re.MatchString(info.Oid) {
		if err == nil {
			err = fmt.Errorf("GitHub answered %q", info.Oid)
		}
		return "", nil, "", err
	}
	head = info.Oid
	if info.Cross || info.Ref == "" {
		return head, nil, "", nil
	}
	pushed := pushedHead(main, info.Ref, stderr)
	if pushed == "" || pushed == head {
		return head, nil, "", nil
	}
	fmt.Fprintf(stderr, "waiting for GitHub to show the pushed head %s on PR %d\n", pushed, pr)
	w = &waitedRecord{Old: head, Pushed: pushed}
	var lastErr error
	for {
		left := shipWaitLimit - shipNow().Sub(start)
		if left > 0 {
			shipSleep(min(shipPollEvery, left))
			left = shipWaitLimit - shipNow().Sub(start)
		}
		if left <= 0 {
			msg := fmt.Sprintf("not accepted, nothing was run: GitHub still shows %s on PR %d after %d s but the pushed branch is at %s", head, pr, int(shipNow().Sub(start)/time.Second), pushed)
			if lastErr != nil {
				msg += fmt.Sprintf(" (last re-read failed: %v)", lastErr)
			}
			return head, w, msg + "; run horde ship again", nil
		}
		again, e := prHead(main, pr, min(shipCallTimeout, left))
		if e == nil && !sha40Re.MatchString(again.Oid) {
			e = fmt.Errorf("GitHub answered %q", again.Oid)
		}
		lastErr = e
		w.Seconds = int(shipNow().Sub(start) / time.Second)
		if e == nil && (again.Oid == pushed || again.Oid != head) { // caught up, or a newer push moved it
			w.CaughtUp = true
			return again.Oid, w, "", nil
		}
	}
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

// profileLine is the first profile line that starts with key, after any indent and list marker.
func profileLine(data []byte, key string) (string, bool) {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if len(line) > 1 && strings.ContainsRune("-*+", rune(line[0])) && line[1] == ' ' {
			line = strings.TrimSpace(line[2:])
		}
		if strings.HasPrefix(line, key) {
			return line, true
		}
	}
	return "", false
}

// profileValue strips a value's HTML comment and quotes; none and TODO mean no value.
func profileValue(v string) string {
	v = unquote(strings.TrimSpace(commentRe.ReplaceAllString(strings.TrimSpace(v), "")))
	if strings.EqualFold(v, "none") || strings.HasPrefix(v, "TODO") {
		return ""
	}
	return v
}

func unquote(v string) string {
	if len(v) >= 2 && strings.ContainsRune("\"'`", rune(v[0])) && v[len(v)-1] == v[0] {
		return strings.TrimSpace(v[1 : len(v)-1])
	}
	return v
}

// postAcceptPaths reads the Post-accept paths globs from the profile; nil means none are allowed.
func postAcceptPaths(profile string) []string {
	data, _ := os.ReadFile(profile)
	return parsePostAcceptPaths(data)
}

func parsePostAcceptPaths(data []byte) []string {
	line, _ := profileLine(data, "Post-accept paths")
	_, v, _ := strings.Cut(line, ":")
	var globs []string
	for _, part := range strings.Split(profileValue(v), ",") {
		if p := unquote(strings.TrimSpace(part)); p != "" {
			globs = append(globs, p)
		}
	}
	return globs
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

// checkPostAccept verifies that prHead is a descendant of acceptedHead in main and that every changed path matches
// one of globs. Without merges on prHead's first-parent line every commit must be a non-merge; with them (the lead
// merged base, the brief's Base branch), the changes are read against a clean merge of base into acceptedHead.
func checkPostAccept(main, base, acceptedHead, prHead string, globs []string) (*postAcceptRecord, string) {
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
	leadMerges, err := gitOut("-C", main, "rev-list", "--first-parent", "--merges", acceptedHead+".."+prHead)
	if err != nil {
		return nil, fmt.Sprintf("git rev-list --merges failed: %v", err)
	}
	if fields := strings.Fields(leadMerges); len(fields) > 0 {
		return checkBaseMerge(main, base, acceptedHead, prHead, fields, globs)
	}
	merges, err := gitOut("-C", main, "rev-list", "--merges", acceptedHead+".."+prHead)
	if err != nil {
		return nil, fmt.Sprintf("git rev-list --merges failed: %v", err)
	}
	if fields := strings.Fields(merges); len(fields) > 0 {
		return nil, "merge commit " + fields[0]
	}
	files, reason := postAcceptFiles(main, acceptedHead, prHead, globs)
	if reason != "" {
		return nil, reason
	}
	return &postAcceptRecord{From: acceptedHead, To: prHead, Files: files}, ""
}

// checkBaseMerge is checkPostAccept when the lead merged on prHead's first-parent line: B is the newest commit of
// origin/<base> in prHead, T a clean merge of B into acceptedHead, and T..prHead may touch only Post-accept paths.
// A side-branch merge is read the same way: what it brings lands in T..prHead.
func checkBaseMerge(main, base, acceptedHead, prHead string, merges, globs []string) (*postAcceptRecord, string) {
	// the accepted head must be on the first-parent line, else the walk lists other merges (a task merged into base)
	line, err := gitOut("-C", main, "rev-list", "--first-parent", acceptedHead+".."+prHead)
	if err != nil {
		return nil, baseMergeStep + "git failed (" + err.Error() + "); fix it and run horde ship again"
	}
	walk := strings.Fields(line)
	if parent, err := gitOut("-C", main, "rev-parse", walk[len(walk)-1]+"^1"); err != nil || parent != acceptedHead {
		return nil, "merge commit " + merges[0] + ", and the accepted head is not on the pull request head's first-parent line"
	}
	if !usableRef(base) {
		return nil, baseMergeStep + "merge commit " + merges[0] + " in the pull request, but the brief's Base line names no branch; " +
			"write it as Base: <branch> @ <sha> and run horde ship again"
	}
	// an explicit refspec: a single-branch clone or a custom fetch refspec would leave origin/<base> stale
	if _, err := doneRunFor(netTimeout, nil, main, "git", "fetch", "origin", "+refs/heads/"+base+":refs/remotes/origin/"+base); err != nil {
		line, _, _ := strings.Cut(err.Error(), "\n")
		return nil, baseMergeStep + "git fetch origin " + base + " failed (" + line + "); check the brief's Base branch and the fetch, then run horde ship again"
	}
	b, err := gitOut("-C", main, "merge-base", prHead, "refs/remotes/origin/"+base)
	if err != nil {
		return nil, baseMergeStep + "git failed (" + err.Error() + "); fix it and run horde ship again"
	}
	mt := exec.Command("git", "-C", main, "merge-tree", "--write-tree", acceptedHead, b)
	out, err := mt.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil, "the merge of " + base + " needed conflict resolution; the executor must claim completion again"
		}
		why := err.Error()
		if ee != nil && strings.TrimSpace(string(ee.Stderr)) != "" {
			why = strings.TrimSpace(string(ee.Stderr))
		}
		return nil, baseMergeStep + "git merge-tree failed (" + why + "); fix it and run horde ship again"
	}
	tree, _, _ := strings.Cut(string(out), "\n")
	files, reason := postAcceptFiles(main, tree, prHead, globs)
	if reason != "" {
		return nil, reason
	}
	return &postAcceptRecord{From: acceptedHead, To: prHead, Files: files, Base: b, Merges: merges}, ""
}

// baseMergeStep starts a refusal of the base-merge check whose next step is the lead's, not a new claim.
const baseMergeStep = "base merge: "

// leadStep reports whether a checkPostAccept refusal names the lead's next step itself (printed without the re-claim text).
func leadStep(reason string) bool {
	return strings.HasPrefix(reason, "PR head ") || strings.HasPrefix(reason, baseMergeStep) || strings.HasPrefix(reason, "the merge of ")
}

// postAcceptFiles lists the paths changed from..to and refuses the first one outside globs.
func postAcceptFiles(main, from, to string, globs []string) ([]string, string) {
	diffCmd := exec.Command("git", "-C", main, "diff", "--name-only", "-z", "--no-renames", "--ignore-submodules=none", from+".."+to)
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
	return files, ""
}

// briefBase is the branch of the brief's Base line, "" when it names none.
func briefBase(taskDir string) string {
	brief, _ := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	header, _, _ := strings.Cut(string(brief), "\n## ")
	if m := headerBaseRe.FindStringSubmatch(header); m != nil {
		return strings.TrimPrefix(m[1], "origin/")
	}
	return ""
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
	// set only when the lead merged on the PR head's first-parent line: files is then read from a clean merge of Base
	Base   string   `json:"base,omitempty"`
	Merges []string `json:"merges,omitempty"`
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
	Waited     *waitedRecord     `json:"waited,omitempty"`
	Proof      string            `json:"proof,omitempty"` // set by horde done only: how a merge without a pull request was proven
}

func runShip(args []string, stdout, stderr io.Writer) int {
	keep := len(args) > 0 && args[0] == "--keep"
	if keep {
		args = args[1:]
	}
	noTask := len(args) > 0 && args[0] == "--no-task"
	if noTask {
		args = args[1:]
	}
	isFlag := func(a string) bool { return strings.HasPrefix(a, "-") }
	if !noTask && len(args) > 0 && args[0] == "--tasks" { // ship_tasks.go
		return shipTasks(args[1:], keep, stdout, stderr)
	}
	if !noTask && len(args) == 1 && args[0] != "" && !isFlag(args[0]) {
		return shipOpen(args[0], keep, stdout, stderr)
	}
	if keep && noTask || slices.ContainsFunc(args, isFlag) || len(args) != 2-btoi(noTask) || !digitsRe.MatchString(args[len(args)-1]) {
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
	if !noTask {
		if why := reviewGate(taskDir, sc.Head, sc.Head == "" || sc.Dirty); why != "" {
			fmt.Fprintln(stdout, "not accepted, nothing was run: "+why)
			return 1
		}
		if why := critiqueRefusal(taskDir); why != "" {
			fmt.Fprintf(stdout, "not accepted, nothing was run: %s\n", why)
			return 1
		}
	}
	profilePath := filepath.Join(main, ".horde", "profile.md")
	command := shipCommand(profilePath)
	if command == "" {
		return fail(1, "this project has no ship command: set the Ship command line in %s", profilePath)
	}
	head, waited, refuse, err := readPRHead(main, pr, stderr)
	if err != nil {
		return fail(3, "the head of pull request %d is unknown (%v); refusing to ship on a guess", pr, err)
	}
	if refuse != "" {
		fmt.Fprintln(stdout, refuse)
		return 1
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
			postAccept, reason = checkPostAccept(main, briefBase(taskDir), sc.Head, head, globs)
			if reason != "" {
				if leadStep(reason) {
					fmt.Fprintf(stdout, "not accepted, nothing was run: %s\n", reason)
				} else {
					fmt.Fprintf(stdout, "not accepted, nothing was run: the pull request head is %s but the accepted work is at %s (%s); the executor must claim completion again on the new head\n", head, sc.Head, reason)
				}
				return 1
			}
		}
	}
	rec, out := runShipCommand(main, command, pr, head, stdout, stderr)
	rec.PostAccept, rec.Waited = postAccept, waited
	code := rec.Exit
	path := filepath.Join(taskDir, "ship.json")
	if noTask {
		path = filepath.Join(main, ".horde", "ships", strconv.Itoa(pr)+".json")
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err := writeJSONMode(path, rec, 0o600); err != nil { // last_line is the ship command's own output
		return fail(1, "cannot write %s: %v", path, err)
	}
	switch {
	case code != 0:
		return code
	case !rec.OK:
		return fail(1, "the ship command exited 0 but its last line is %q, not DONE: not shipped", rec.LastLine)
	}
	switch {
	case keep:
		fmt.Fprintf(stdout, "cleanup skipped (--keep): run horde done %s when the worktree is no longer needed\n", taskDir)
	case !noTask:
		cleanup(taskDir, stdout) // what it leaves behind is printed and never changes the result of the ship
	}
	out.release() // the held DONE: after the cleanup lines, and only for a recorded success
	return 0
}

// runShipCommand runs the profile's ship command for pr in the main checkout and returns its record; out holds a DONE
// line that the caller releases after its cleanup.
func runShipCommand(main, command string, pr int, head string, stdout, stderr io.Writer) (rec shipRecord, out *holdDone) {
	command = strings.ReplaceAll(command, "{pr}", strconv.Itoa(pr))
	last := &lastLine{}
	cmd := exec.Command(shell, "-c", command)
	cmd.Dir = main
	cmd.Env = append(os.Environ(), "HORDE_PR="+strconv.Itoa(pr), "HORDE_PR_HEAD="+head)
	out = &holdDone{w: stdout}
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
	rec = shipRecord{PR: pr, Command: command, StartedAt: started.Format(time.RFC3339), FinishedAt: time.Now().Format(time.RFC3339),
		Exit: code, LastLine: last.result(), PRHead: head}
	rec.OK = code == 0 && rec.LastLine == "DONE"
	rec.Head, _ = gitOut("-C", main, "rev-parse", "HEAD")
	return rec, out
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
