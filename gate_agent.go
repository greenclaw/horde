package main

// The agents of horde gate: one headless read-only claude -p run, the reading of a reviewer's answer and the fix round
// built from the answers.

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
	"strconv"
	"strings"
	"syscall"
	"text/template" // nosemgrep: go.lang.security.audit.xss.import-text-template.import-text-template -- renders prompts for headless agents, never HTML
	"time"
)

var (
	verdictRe = regexp.MustCompile(`(?mi)^[ \t>*_-]*Verdict:[ \t*_]*(ship|fix first)\b`)
	fLineRe   = regexp.MustCompile(`^- F[0-9]+ \| ((?i:important|minor)) \| [^|<]*[^|\s<][^|<]* \| \S`) // templates/review.md; "<file>" is the echoed format
)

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

// gateVerdict is the answer's last Verdict line, "" when it has none.
func gateVerdict(answer string) string {
	m := verdictRe.FindAllStringSubmatch(answer, -1)
	if m == nil {
		return ""
	}
	return "Verdict: " + strings.ToLower(m[len(m)-1][1])
}

// parsedReview is a reviewer's answer read against the format templates/review.md asks for.
type parsedReview struct {
	findings         []string // each one its F line and its continuation lines, verbatim
	important, minor int
	bad              string // the first line off the format; "" when the answer parsed
}

// parseReview reads the findings part (F lines with indented continuation lines, or the single line "No findings."),
// then the line "Verdict: ship" or "Verdict: fix first"; after it, only another F or Verdict line is refused. Anything
// else is unparsed: free text cannot be read reliably (2026-12-07: a "fix first" report read as zero findings), so it
// is never taken for clean.
func parseReview(answer string) parsedReview {
	var p parsedReview
	none, verdict := false, ""
	lines := strings.Split(answer, "\n")
	i := 0
	for ; i < len(lines) && verdict == ""; i++ {
		line := strings.TrimRight(lines[i], " \t\r")
		m := fLineRe.FindStringSubmatch(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "Verdict:"):
			verdict = line
		case m != nil && !none:
			p.findings = append(p.findings, line)
			if strings.EqualFold(m[1], "important") {
				p.important++
			} else {
				p.minor++
			}
		case (line[0] == ' ' || line[0] == '\t') && len(p.findings) > 0 && !fLineRe.MatchString(strings.TrimLeft(line, " \t")):
			p.findings[len(p.findings)-1] += "\n" + line
		case line == "No findings." && !none && len(p.findings) == 0:
			none = true
		default:
			p.bad = line
			return p
		}
	}
	for _, line := range lines[i:] { // gateVerdict takes the last Verdict line, and a finding after the verdict would be lost
		if t := strings.TrimSpace(line); fLineRe.MatchString(t) || strings.HasPrefix(t, "Verdict:") || verdictRe.MatchString(line) {
			p.bad = "after " + verdict + ": " + t
			return p
		}
	}
	switch {
	case verdict == "":
		p.bad = "no Verdict line"
	case verdict != "Verdict: ship" && verdict != "Verdict: fix first", none && verdict != "Verdict: ship":
		p.bad = verdict
	case !none && len(p.findings) == 0:
		p.bad = "no findings part before " + verdict
	}
	return p
}

// counts is the summary's count of findings by the reviewer's own severity.
func (p parsedReview) counts() string {
	if p.bad != "" {
		return "(unparsed)"
	}
	return fmt.Sprintf("(%d important, %d minor)", p.important, p.minor)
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
// A profile command with * is refused: in an allow rule it is a wildcard.
func toolRules(profile []byte) (allow, deny, checks []string, err error) {
	allow = []string{"Read", "Grep", "Glob"}
	for _, c := range gitReads {
		allow = append(allow, "Bash(git "+c+":*)")
		deny = append(deny, "Bash(git "+c+"*--output*)")
	}
	for _, key := range []string{"Tests:", "Lint:", "Docs:"} {
		line, _ := profileLine(profile, key)
		for _, cmd := range strings.Split(profileValue(strings.TrimPrefix(line, key)), "&&") {
			cmd = strings.TrimSpace(cmd)
			if m := spanRe.FindStringSubmatch(cmd); m != nil { // `go vet ./...` (as CI runs it)
				cmd = m[1]
			}
			switch cmd = unquote(strings.TrimSpace(cmd)); {
			case cmd == "" || noneRe.MatchString(strings.ToLower(cmd)):
			case strings.Contains(cmd, "*"):
				return nil, nil, nil, fmt.Errorf("the profile's %s command %q contains *, which an allow rule reads as a wildcard; write it without *", strings.TrimSuffix(key, ":"), cmd)
			default:
				allow, checks = append(allow, "Bash("+cmd+")"), append(checks, cmd)
			}
		}
	}
	return allow, deny, checks, nil
}

var gitReads = []string{"diff", "log", "show", "status", "blame", "ls-files"} // no git grep: -O runs a pager

// allowedText tells an agent what will run, so that it does not try a call that is refused.
func (g *gateRun) allowedText() string {
	s := "the Read, Grep and Glob tools; git " + strings.Join(gitReads, ", ") + " (never --output)"
	if len(g.checks) > 0 {
		s += "; and exactly these commands: " + strings.Join(g.checks, ", ")
	}
	return s
}

// claude is one headless read-only run in the executor's tree. No user, project or local settings load, so no allow
// rule of theirs widens the list (managed settings still apply); there is no tool that edits files or starts agents.
// A Stop hook can make the run answer twice: the JSON result is the last answer. A refused call fails the run.
var errInterrupted = errors.New("interrupted")

func (g *gateRun) claude(model, effort string, timeout time.Duration, prompt string) (string, error) {
	allow, deny := g.allow, g.deny
	args := []string{"-p", "--model", model, "--effort", effort, "--output-format", "json",
		"--setting-sources", "", "--strict-mcp-config", "--permission-mode", "dontAsk", "--tools", "Read,Grep,Glob,Bash"}
	args = append(append(args, "--allowedTools"), allow...)
	args = append(append(args, "--disallowedTools"), deny...)
	ctx, cancel := context.WithTimeout(g.ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", args...)
	// with the lead's AGENTDECK_ variables the run's hooks would report as the lead's session
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "AGENTDECK_") })
	var stdout, stderr bytes.Buffer
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = g.tree, strings.NewReader(prompt), &stdout, &stderr, 5*time.Second
	// A group of its own: a timeout, or the end of the run, also stops the checks it started, which write in the tree.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	err := cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // ESRCH when nothing is left
	}
	switch {
	case g.ctx.Err() != nil:
		return "", errInterrupted
	case ctx.Err() != nil:
		return "", fmt.Errorf("claude -p timed out after %s", timeout)
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		return "", fmt.Errorf("claude -p failed: %v: %s %s", err, stdoutReason(stdout.Bytes()), oneLine(stderr.String(), 200))
	}
	var res struct {
		Result  string `json:"result"`
		Subtype string `json:"subtype"`
		IsError bool   `json:"is_error"`
		Denials []struct {
			Tool  string         `json:"tool_name"`
			Input map[string]any `json:"tool_input"`
		} `json:"permission_denials"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		return "", fmt.Errorf("claude -p output is not JSON: %w", err)
	}
	switch {
	case res.IsError:
		return "", fmt.Errorf("claude -p reported an error: %s", oneLine(res.Result, 200))
	case res.Subtype != "" && res.Subtype != "success":
		return "", fmt.Errorf("claude -p ended with %s", res.Subtype)
	case len(res.Denials) > 0: // in dontAsk mode a refused call is no error: the answer may rest on guesswork
		var calls []string
		for _, d := range res.Denials {
			what := d.Tool
			for _, k := range []string{"command", "file_path", "path", "pattern"} {
				if v, ok := d.Input[k].(string); ok {
					what += " " + v
					break
				}
			}
			calls = append(calls, what)
		}
		return "", fmt.Errorf("%d tool call(s) refused: %s", len(calls), oneLine(strings.Join(calls, "; "), 300))
	}
	if answer := strings.TrimSpace(res.Result); answer != "" {
		return answer, nil
	}
	return "", errors.New("claude -p returned an empty answer")
}

const fixRoundHeader = "# Fix round %d: every finding of the reviews of %.7s, written by horde gate\n\n" +
	"Fix or answer each finding below in report.json, naming it by kind and number (reviewer F1): fixed (with the\n" +
	"commit) or not a defect (with the reason). Make one commit, rerun every Done-when command, run horde report check\n" +
	"and claim completion again. The severity is the reviewer's own; it decides nothing.\n"

// decide reads the report of every kind on the head and does what they call for: hand the task to the lead, say it
// is clean, or write and send the next fix round with every finding.
func (g *gateRun) decide(kinds, files []string, delivered []sentRow, bad int) int {
	if len(kinds) == 0 { // Package review: none
		fmt.Fprintln(g.stdout, "gate: no review required by the brief")
		return 0
	}
	if slices.Contains(kinds, "dev-review-gate") {
		return g.lead("the brief names dev-review-gate: its findings go back through you")
	}
	var body strings.Builder
	k := 0
	for i, kind := range kinds {
		data, err := os.ReadFile(files[i])
		p := parseReview(string(data))
		if err != nil {
			p.bad = err.Error()
		}
		if p.bad != "" {
			return g.lead("unparsed review " + kind + ": " + oneLine(p.bad, 120))
		}
		if len(p.findings) > 0 {
			fmt.Fprintf(&body, "\n## %s\n", kind)
		}
		for _, f := range p.findings {
			body.WriteString("- [review] " + strings.TrimPrefix(f, "- ") + "\n")
		}
		k += len(p.findings)
	}
	switch {
	case k == 0:
		fmt.Fprintln(g.stdout, "gate: clean, ready for the lead's ship")
		return 0
	case g.mode == "subagent":
		return g.lead("Mode: subagent: send the findings to the executor with SendMessage yourself")
	}
	return g.fixRound(body.String(), k, delivered, bad)
}

func (g *gateRun) lead(why string) int {
	fmt.Fprintf(g.stdout, "gate: lead decides (%s)\n", why)
	return 3
}

// fixRound writes fix-round-<N>.md and sends it as `horde send` does. N is the next free number; the gate's own round
// that did not reach the executor is sent again as the file is now, never rewritten (the lead may have edited it): the
// send row, not the file, says a round was sent. A round the lead wrote and delivered counts as the gate's own.
func (g *gateRun) fixRound(findings string, k int, delivered []sentRow, bad int) int {
	failed := func(why string) int {
		why = foldLines(why)
		fmt.Fprintf(g.stdout, "fix round: failed (%s)\ngate: incomplete (fix round: %s)\n", why, why)
		return 2
	}
	if bad > 0 { // one of them may be a round's delivery: never send a round twice
		return failed(fmt.Sprintf("sends.jsonl has %d unreadable row(s), one may be a round's delivery; repair or remove them", bad))
	}
	if r, ok := lastRound(delivered); ok && r.Head == g.head {
		return g.lead(fmt.Sprintf("the executor claimed again without a commit after %s; read its answers", filepath.Base(r.File)))
	} else if ok && r.Head == "" { // unknown: it may be this head, and the same findings must not go out again
		return g.lead(fmt.Sprintf("the head at the delivery of %s is unknown, so a commit since then is not proven; read the executor's answers", filepath.Base(r.File)))
	}
	names, err := filepath.Glob(filepath.Join(g.dir, "fix-round-*.md"))
	if err != nil {
		return failed(err.Error())
	}
	top, last := 0, ""
	for _, name := range names {
		if m := fixRoundFile.FindStringSubmatch(filepath.Base(name)); m != nil {
			if i, _ := strconv.Atoi(m[1]); i > top {
				top, last = i, filepath.Base(name)
			}
		}
	}
	n, resend := top+1, false
	if last != "" && !slices.ContainsFunc(delivered, func(r sentRow) bool { return filepath.Base(r.File) == last }) {
		row, mine, err := gateRow(g.dir, last)
		switch {
		case err != nil:
			return failed(err.Error())
		case !mine:
			return g.lead(last + " was never delivered and horde gate did not write it: send it or remove it")
		case row.Head != g.head: // its findings are of another head; the current ones would go nowhere
			return g.lead(fmt.Sprintf("fix round %d was built for %.7s, the head is now %.7s", top, row.Head, g.head))
		}
		n, resend = top, true
	}
	path := filepath.Join(g.dir, fmt.Sprintf("fix-round-%d.md", n))
	if err := decisionNote(g.dir, path); err != nil {
		return g.lead(foldLines(err.Error()))
	}
	if resend {
		text, err := os.ReadFile(path)
		if err != nil {
			return failed(err.Error())
		}
		k = 0
		for _, line := range strings.Split(string(text), "\n") {
			if strings.HasPrefix(line, "- [") {
				k++
			}
		}
		return g.sendRound(path, n, k, failed)
	}
	// The row comes before the file: a run that dies between them leaves a row without a file, which the next run
	// fills, never a file of the gate's that reads as the lead's. One row per round and head, for the owner's measure.
	if row, mine, err := gateRow(g.dir, filepath.Base(path)); err != nil {
		return failed(err.Error())
	} else if !mine || row.Head != g.head { // a removed stale round, or a row left by a run that died: this head's row
		row := sendRow{At: time.Now().UTC().Format(time.RFC3339), Kind: "fix-round", File: path, Head: g.head, Result: "written", By: "gate"}
		if err := appendSendRow(g.dir, row); err != nil {
			return failed(err.Error())
		}
	}
	if err := writeAtomic(path, []byte(fmt.Sprintf(fixRoundHeader, n, g.head)+findings)); err != nil {
		return failed(err.Error())
	}
	return g.sendRound(path, n, k, failed)
}

func (g *gateRun) sendRound(path string, n, k int, failed func(string) int) int {
	var sendErr bytes.Buffer
	if runSend([]string{g.dir, path}, g.stdout, io.MultiWriter(g.stderr, &sendErr)) != 0 {
		return failed(fmt.Sprintf("fix-round-%d.md not delivered: %s", n, sendErr.String()))
	}
	fmt.Fprintf(g.stdout, "gate: fix round %d sent (%d findings)\n", n, k)
	return 0
}

// maySent: a fix round whose send was neither refused nor failed (uncertain, say) may have reached the executor, so it
// counts as sent: its number is taken, it counts toward the round limit and its file is never rewritten.
func maySent(r sendRow) bool {
	return fixRoundFile.MatchString(filepath.Base(r.File)) && !strings.HasPrefix(r.Result, "refused") && !strings.HasPrefix(r.Result, "failed")
}

// lastRound is the last fix-round file that reached the executor, whoever wrote it.
func lastRound(delivered []sentRow) (sentRow, bool) {
	for i := len(delivered) - 1; i >= 0; i-- {
		if fixRoundFile.MatchString(filepath.Base(delivered[i].File)) {
			return delivered[i], true
		}
	}
	return sentRow{}, false
}

// gateRow is the last row of sends.jsonl that records horde gate writing the fix-round file name; ok false when none
// does. The last one names the head the file was built for.
func gateRow(dir, name string) (row sendRow, ok bool, err error) {
	data, err := os.ReadFile(filepath.Join(dir, "sends.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return row, false, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		var r sendRow
		if json.Unmarshal([]byte(line), &r) == nil && r.Kind == "fix-round" && r.By == "gate" && filepath.Base(r.File) == name {
			row, ok = r, true
		}
	}
	return row, ok, nil
}
