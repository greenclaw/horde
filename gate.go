package main

// Gate: `horde gate <task dir>` runs the steps between an executor's claim and the lead's decision: acceptance, then
// either the opus risk list (written and sent to the executor) or, once the executor has answered it, one headless
// reviewer per kind the brief names, recorded on the accepted head. It decides nothing: it writes no fix-round file,
// changes no report and ships nothing. Anything it could not finish writes no record and ends in a non-zero exit.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"text/template"
	"time"

	_ "embed"
)

//go:embed templates/risk.md
var riskTmpl string

//go:embed templates/review.md
var reviewTmpl string

const (
	gateUsage  = "usage: horde gate [--reviewer-model sonnet|opus] <task dir> | --risk-delivered <task dir>"
	riskName   = "risk-check.md"
	riskHeader = "# Risk list: a self-check, not a fix round\n\n" +
		"Answer every item below in report.json as a decisions_made or deviations entry: fixed (with the commit), or not a\n" +
		"defect (with the reason). Then recommit, rerun every Done-when command and claim completion again. This is not a\n" +
		"fix round.\n\n"
)

// variables so that a test can shorten them
var (
	riskTimeout   = 10 * time.Minute
	reviewTimeout = 20 * time.Minute
)

var (
	verdictRe  = regexp.MustCompile(`(?mi)^[ \t>*_-]*Verdict:[ \t*_]*(ship|fix first)\b`)
	severityRe = regexp.MustCompile(`(?i)\bseverity\b[ \t:=(*_]*(important|minor)(?:[^|a-z]|$)`) // "important|minor" is the echoed format line
	noneFound  = regexp.MustCompile(`(?i)\bno findings\b`)
)

// gateRun is one run on one accepted claim.
type gateRun struct {
	dir, tree, base, head, mode string
	profile                     []byte
	stdout, stderr              io.Writer
	mu                          sync.Mutex // reviewers print and record from their own goroutines
}

func runGate(args []string, stdout, stderr io.Writer) int {
	model, delivered := "sonnet", false
	var tasks []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--risk-delivered":
			delivered = true
		case a == "--reviewer-model" && i+1 < len(args):
			i++
			model = args[i]
		case strings.HasPrefix(a, "-"):
			fmt.Fprintln(stderr, gateUsage)
			return 64
		default:
			tasks = append(tasks, a)
		}
	}
	if len(tasks) != 1 || model != "sonnet" && model != "opus" {
		fmt.Fprintln(stderr, gateUsage)
		return 64
	}
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: gate: "+format+"\n", a...)
		return 1
	}
	dir, err := resolveTask(tasks[0])
	if err != nil {
		return refuse("%v", err)
	}
	// The kernel drops the lock when the process dies, so it never goes stale; take.go's helper waits, this one must not.
	lock, err := os.OpenFile(filepath.Join(dir, "gate.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return refuse("%v", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
		fmt.Fprintf(stdout, "a gate is already running for %s\n", filepath.Base(dir))
		return 1
	} else if err != nil {
		return refuse("lock: %v", err)
	}
	if delivered {
		return riskDeliveredByLead(dir, stdout, stderr)
	}

	if runReport([]string{"check", "--accept", dir}, stdout, stderr) != 0 {
		return 1
	}
	sc, err := readStopCheck(dir)
	switch {
	case err != nil:
		return refuse("%v", err)
	case sc.Dirty:
		fmt.Fprintln(stdout, "commit first: the stop check saw uncommitted changes")
		return 1
	case sc.Head == "" || sc.Tree == "":
		return refuse("stop-check.json names no head or no tree; the executor must claim completion again")
	}
	if err := treeAt(sc.Tree, sc.Head); err != nil {
		return refuse("%v; the executor must claim completion again", err)
	}
	briefPath := filepath.Join(dir, "brief.md")
	brief, err := parseBrief(briefPath)
	if err != nil {
		return refuse("%v", err)
	}
	if brief.base == "" {
		return refuse("the brief names no \"Base: <branch> @ <commit>\"")
	}
	kinds, err := requiredReviewKinds(dir)
	if err != nil {
		return refuse("%v", err)
	}
	g := &gateRun{dir: dir, tree: sc.Tree, base: brief.base, head: sc.Head, stdout: stdout, stderr: stderr}
	text, err := os.ReadFile(briefPath)
	if err != nil {
		return refuse("%v", err)
	}
	if m := modeRe.FindSubmatch(text); m != nil {
		g.mode = string(m[1])
	}
	g.profile, err = os.ReadFile(filepath.Join(dir, "..", "..", "profile.md"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return refuse("%v", err)
	}

	rows, err := deliveredRows(dir)
	if err != nil {
		return refuse("%v", err)
	}
	var riskAt time.Time
	for _, r := range rows {
		if filepath.Base(r.File) == riskName {
			if at, err := time.Parse(time.RFC3339, r.At); err == nil {
				riskAt = at
			}
		}
	}
	if riskAt.IsZero() {
		fmt.Fprintf(stdout, "gate: phase risk list, head %.7s\n", g.head)
		return g.riskPhase()
	}
	claimed, err := time.Parse(time.RFC3339Nano, sc.CheckedAt)
	if err != nil {
		return refuse("stop-check.json has no readable checked_at; the executor must claim completion again")
	}
	if !claimed.Truncate(time.Second).After(riskAt) { // a send row has whole seconds
		fmt.Fprintln(stdout, "waiting for the executor's answers to the risk list\nrisk list: waiting for answers\ngate: waiting")
		return 0
	}
	fmt.Fprintf(stdout, "gate: phase review, head %.7s\n", g.head)
	return g.reviewPhase(kinds, model, rows)
}

// treeAt says why tree is not exactly head (committed, no tracked change), or nil. Every agent of a run reads the tree,
// so it is checked before the first agent and again before each answer is kept.
func treeAt(tree, head string) error {
	at, err := gitOut("-C", tree, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if at != head {
		return fmt.Errorf("the tree %s moved from the accepted head %.7s to %.7s", tree, head, at)
	}
	st, err := gitOut("-C", tree, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return err
	}
	if st != "" {
		return fmt.Errorf("the tree %s has uncommitted changes to tracked files", tree)
	}
	return nil
}

// isAncestor: a is b or an ancestor of b in tree.
func isAncestor(tree, a, b string) bool {
	return exec.Command("git", "-C", tree, "merge-base", "--is-ancestor", a, b).Run() == nil
}

// deliveredRows are the messages of sends.jsonl that reached the executor, oldest first.
func deliveredRows(dir string) ([]sendRow, error) {
	data, err := os.ReadFile(filepath.Join(dir, "sends.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var rows []sendRow
	for _, line := range strings.Split(string(data), "\n") {
		var r sendRow
		if json.Unmarshal([]byte(line), &r) == nil && r.Kind == "message" && (r.Result == "landed" || strings.HasPrefix(r.Result, "delivered")) {
			rows = append(rows, r)
		}
	}
	return rows, nil
}

// riskDeliveredByLead records the delivery horde cannot see: SendMessage to a subagent.
func riskDeliveredByLead(dir string, stdout, stderr io.Writer) int {
	path := filepath.Join(dir, riskName)
	_, err := sendFileText(path)
	if err == nil {
		sc, _ := readStopCheck(dir) // the head is for the reader of the row only
		err = appendSendRow(dir, sendRow{At: time.Now().UTC().Format(time.RFC3339), Kind: "message", File: path, Head: sc.Head, Result: "delivered: by the lead (--risk-delivered)"})
	}
	if err != nil {
		fmt.Fprintln(stderr, "horde: gate:", err)
		return 1
	}
	fmt.Fprintln(stdout, "gate: risk list recorded as delivered")
	return 0
}

func (g *gateRun) riskPhase() int {
	failed := func(why string) int {
		why = foldLines(why)
		fmt.Fprintf(g.stdout, "risk list: failed (%s)\ngate: incomplete (risk list: %s)\n", why, why)
		return 2
	}
	path := filepath.Join(g.dir, riskName)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		files, err := gitOut("-C", g.tree, "diff", "--name-only", g.base+".."+g.head)
		if err != nil {
			return failed(err.Error())
		}
		prompt, err := render(riskTmpl, map[string]any{"Brief": filepath.Join(g.dir, "brief.md"), "From": g.base, "Head": g.head, "Files": files})
		if err != nil {
			return failed(err.Error())
		}
		fmt.Fprintln(g.stdout, "risk list: asking opus")
		answer, err := g.claude("opus", "medium", riskTimeout, prompt)
		if err == nil {
			err = treeAt(g.tree, g.head)
		}
		if err == nil {
			err = writeAtomic(path, []byte(riskHeader+answer+"\n"))
		}
		if err != nil {
			return failed(err.Error())
		}
		fmt.Fprintln(g.stdout, "risk list: written to "+path)
	} else if err != nil {
		return failed(err.Error())
	}
	if g.mode == "subagent" {
		fmt.Fprintf(g.stdout, "send risk-check.md to the executor with SendMessage, then run horde gate --risk-delivered %s\n", g.dir)
		return 2
	}
	var sendErr bytes.Buffer
	if runSend([]string{g.dir, path}, g.stdout, io.MultiWriter(g.stderr, &sendErr)) != 0 {
		return failed("not delivered: " + sendErr.String())
	}
	fmt.Fprintln(g.stdout, "risk list: sent\ngate: risk list sent")
	return 0
}

// reviewPhase runs, in parallel, every kind that has no record on the head, then prints the summary of all of them.
func (g *gateRun) reviewPhase(kinds []string, model string, delivered []sendRow) int {
	rows, err := readReviewRows(g.dir)
	if err != nil {
		fmt.Fprintln(g.stderr, "horde: gate:", err)
		return 1
	}
	lines := make([]string, len(kinds))
	missing := make([]string, len(kinds))
	var wg sync.WaitGroup
	for i, kind := range kinds {
		var onHead, prev *reviewRow
		for j := range rows {
			switch r := &rows[j]; {
			case r.Kind != kind:
			case r.Head == g.head:
				onHead = r
			case r.Head != "" && isAncestor(g.tree, r.Head, g.head) && (prev == nil || isAncestor(g.tree, prev.Head, r.Head)):
				prev = r // the nearest earlier review, whatever the file order
			}
		}
		switch {
		case onHead != nil:
			lines[i] = g.summary(kind, filepath.Join(g.dir, "reviews", filepath.Base(onHead.File)))
		case kind == "dev-review-gate":
			lines[i] = "review dev-review-gate: failed (run dev-review-gate yourself and record it with horde review)"
			missing[i] = "review " + kind
		default:
			wg.Add(1)
			go func() {
				defer wg.Done()
				file, err := g.review(kind, model, prev, delivered)
				if err != nil {
					lines[i], missing[i] = fmt.Sprintf("review %s: failed (%s)", kind, foldLines(err.Error())), "review "+kind
					g.say(lines[i])
					return
				}
				lines[i] = g.summary(kind, file)
			}()
		}
	}
	wg.Wait()
	fmt.Fprintln(g.stdout, "\nrisk list: sent\n"+strings.Join(lines, "\n"))
	if missing = slices.DeleteFunc(missing, func(s string) bool { return s == "" }); len(missing) > 0 {
		fmt.Fprintf(g.stdout, "gate: incomplete (%s)\n", strings.Join(missing, ", "))
		return 2
	}
	fmt.Fprintln(g.stdout, "gate: ok")
	return 0
}

func (g *gateRun) say(line string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fmt.Fprintln(g.stdout, line)
}

// review runs one reviewer and records its report on the head. prev, an earlier record on an ancestor, makes it a
// review of the change since then.
func (g *gateRun) review(kind, model string, prev *reviewRow, delivered []sendRow) (string, error) {
	data := map[string]any{"Kind": kind, "Brief": filepath.Join(g.dir, "brief.md"), "From": g.base, "Head": g.head, "Prev": "", "Risk": "", "UserMD": userInstructions()}
	if prev != nil {
		data["From"], data["Prev"] = prev.Head, filepath.Join(g.dir, "reviews", filepath.Base(prev.File))
		data["Delivered"] = g.sentSince(prev.TS, delivered)
	}
	if risk := filepath.Join(g.dir, riskName); fileSum(risk) != "" {
		data["Risk"] = risk
	}
	standard, ok := profileLine(g.profile, "Reviewer standard")
	if _, v, cut := strings.Cut(standard, ":"); ok && cut {
		standard = profileValue(v)
	}
	if standard == "" {
		standard = "the CLAUDE.md of this repository"
	}
	data["Standard"] = standard
	var report map[string]any
	raw, err := os.ReadFile(filepath.Join(g.dir, "report.json"))
	if err == nil {
		err = json.Unmarshal(raw, &report)
	}
	if err != nil {
		return "", err
	}
	claims, err := json.MarshalIndent(map[string]any{"decisions_made": report["decisions_made"], "deviations": report["deviations"], "residual_risk": report["residual_risk"]}, "", "  ")
	if err != nil {
		return "", err
	}
	data["Claims"] = string(claims)
	prompt, err := render(reviewTmpl, data)
	if err != nil {
		return "", err
	}
	g.say(fmt.Sprintf("review %s: started (%s, %.7s..%.7s)", kind, model, data["From"], g.head))
	answer, err := g.claude(model, "high", reviewTimeout, prompt)
	if err != nil {
		return "", err
	}
	if gateVerdict(answer) == "" {
		return "", fmt.Errorf("the answer has no Verdict: line: %s", oneLine(answer, 200))
	}
	if err := treeAt(g.tree, g.head); err != nil {
		return "", fmt.Errorf("%w during the review; it read another tree", err)
	}
	file := filepath.Join(g.dir, "review-"+kind+".md")
	if err := writeAtomic(file, []byte(answer+"\n")); err != nil {
		return "", err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return file, recordReview(g.dir, kind, file, g.head, g.stdout)
}

// sentSince are the fix-round and risk files that reached the executor since ts. SendMessage to a subagent leaves no
// row, so there a fix-round file written since then counts.
func (g *gateRun) sentSince(ts string, delivered []sendRow) []string {
	since, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return nil
	}
	var files []string
	for _, r := range delivered {
		name := filepath.Base(r.File)
		if at, err := time.Parse(time.RFC3339, r.At); err == nil && !at.Before(since) && (name == riskName || fixRoundFile.MatchString(name)) {
			files = append(files, r.File)
		}
	}
	if g.mode == "subagent" {
		all, _ := filepath.Glob(filepath.Join(g.dir, "fix-round-*.md"))
		for _, f := range all {
			if fi, err := os.Stat(f); err == nil && !fi.ModTime().Before(since) {
				files = append(files, f)
			}
		}
	}
	slices.Sort(files)
	return slices.Compact(files)
}

// userInstructions is the owner's own CLAUDE.md, which a run without user settings does not load; "" when there is none.
func userInstructions() string {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".claude")
	}
	p := filepath.Join(dir, "CLAUDE.md")
	if fi, err := os.Stat(p); err != nil || fi.IsDir() {
		return ""
	}
	return p
}

// summary is the summary line of a recorded report.
func (g *gateRun) summary(kind, file string) string {
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Sprintf("review %s: recorded, but unreadable (%v)", kind, err)
	}
	verdict := gateVerdict(string(data))
	if verdict == "" {
		verdict = "no Verdict line"
	}
	return fmt.Sprintf("review %s: %s %s %s", kind, verdict, gateCounts(string(data)), file)
}

// gateVerdict is the answer's last Verdict line, "" when it has none.
func gateVerdict(answer string) string {
	m := verdictRe.FindAllStringSubmatch(answer, -1)
	if m == nil {
		return ""
	}
	return "Verdict: " + strings.ToLower(m[len(m)-1][1])
}

// gateCounts counts the findings by the word after "severity". No parsed line and no "no findings" is unknown, never zero.
func gateCounts(answer string) string {
	n := map[string]int{}
	for _, line := range strings.Split(answer, "\n") {
		if m := severityRe.FindStringSubmatch(line); m != nil {
			n[strings.ToLower(m[1])]++
		}
	}
	if len(n) == 0 && !noneFound.MatchString(answer) {
		return "(unknown important, unknown minor)"
	}
	return fmt.Sprintf("(%d important, %d minor)", n["important"], n["minor"])
}

func render(text string, data any) (string, error) {
	t, err := template.New("").Option("missingkey=error").Parse(text)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	err = t.Execute(&b, data)
	return b.String(), err
}

// toolRules are what a headless run may do without a prompt (in dontAsk mode everything else is refused): read, search,
// read-only git and exactly the profile's check commands (one real run, 2026-12-07: a write, a redirect, git commit and git -C were
// refused). git's --output writes a file, so it is denied.
func toolRules(profile []byte) (allow, deny []string) {
	allow = []string{"Read", "Grep", "Glob"}
	for _, c := range []string{"diff", "log", "show", "status", "blame", "ls-files"} { // no git grep: -O runs a pager
		allow = append(allow, "Bash(git "+c+":*)")
		deny = append(deny, "Bash(git "+c+"*--output*)")
	}
	for _, key := range []string{"Tests:", "Lint:", "Docs:"} {
		line, _ := profileLine(profile, key)
		for _, cmd := range strings.Split(profileValue(strings.TrimPrefix(line, key)), "&&") {
			if cmd = unquote(strings.TrimSpace(cmd)); cmd != "" {
				allow = append(allow, "Bash("+cmd+")")
			}
		}
	}
	return allow, deny
}

// claude is one headless read-only run in the executor's tree. No user, project or local settings load, so no allow
// rule of theirs widens the list below (managed settings still apply); there is no tool that edits files or starts agents. A Stop hook can make the run answer twice:
// the JSON result is the last answer.
func (g *gateRun) claude(model, effort string, timeout time.Duration, prompt string) (string, error) {
	allow, deny := toolRules(g.profile)
	args := []string{"-p", "--model", model, "--effort", effort, "--output-format", "json",
		"--setting-sources", "", "--strict-mcp-config", "--permission-mode", "dontAsk", "--tools", "Read,Grep,Glob,Bash"}
	args = append(append(args, "--allowedTools"), allow...)
	args = append(append(args, "--disallowedTools"), deny...)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", args...)
	// with the lead's AGENTDECK_ variables the run's hooks would report as the lead's session
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "AGENTDECK_") })
	var stdout, stderr bytes.Buffer
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = g.tree, strings.NewReader(prompt), &stdout, &stderr, 5*time.Second
	err := cmd.Run()
	switch {
	case ctx.Err() != nil:
		return "", fmt.Errorf("claude -p timed out after %s", timeout)
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		return "", fmt.Errorf("claude -p failed: %v: %s %s", err, stdoutReason(stdout.Bytes()), oneLine(stderr.String(), 200))
	}
	var res claudeResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		return "", fmt.Errorf("claude -p output is not JSON: %w", err)
	}
	if res.IsError {
		return "", fmt.Errorf("claude -p reported an error: %s", oneLine(res.Result, 200))
	}
	if answer := strings.TrimSpace(res.Result); answer != "" {
		return answer, nil
	}
	return "", errors.New("claude -p returned an empty answer")
}
