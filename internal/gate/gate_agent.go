package gate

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

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

var (
	verdictRe     = regexp.MustCompile(`(?mi)^[ \t>*_-]*Verdict:[ \t*_]*(ship|fix first)\b`)
	verdictLineRe = regexp.MustCompile(`(?mi)^[ \t>*_-]*Verdict:.*$`)                                            // any value
	fLineRe       = regexp.MustCompile(`^(?:- )?F[0-9]+ \| ((?i:important|minor)) \| [^|<]*[^|\s<][^|<]* \| \S`) // templates/review.md; "<file>" is the echoed format
)

// userInstructions is the owner's own CLAUDE.md, which a run without user settings does not load; "" when there is none.
func userInstructions() string {
	dir, err := repo.ClaudeConfigDir()
	if err != nil {
		return ""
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

// verdictProblem is "" when gateVerdict reads the answer's last Verdict line, else why not: that line names another
// value ("Verdict: incomplete ..." from a dev-review-gate result, 2026-12-10; an earlier "Verdict: ship" does not
// hide it), or there is none.
func verdictProblem(answer string) string {
	m := verdictLineRe.FindAllString(answer, -1)
	switch {
	case m == nil:
		return "no Verdict line"
	case gateVerdict(m[len(m)-1]) == "":
		return notShipOrFixFirst(m[len(m)-1])
	}
	return ""
}

func notShipOrFixFirst(line string) string {
	return `Verdict line "` + strings.TrimSpace(line) + `" is not ship or fix first`
}

// parsedReview is a reviewer's answer read against the format templates/review.md asks for.
type parsedReview struct {
	findings         []string // each one its F line and its continuation lines, verbatim
	important, minor int
	bad              string // the first line off the format; "" when the answer parsed
	prose            string // bad only because of this text before "No findings.": the gate asks the reviewer once more
}

// parseReview reads the findings part (F lines with indented continuation lines, or the single line "No findings."),
// then the line "Verdict: ship" or "Verdict: fix first"; after it, only another F or Verdict line is refused. Anything
// else is unparsed: free text cannot be read reliably (2026-12-07: a "fix first" report read as zero findings), so it
// is never taken for clean. Text before the first F line is forwarded with that finding (leadIn); prose before
// "No findings." stays unparsed (proseBeforeNone). Accepted gap: prose after the Verdict line, the Verified text
// included, is not read; only another F or Verdict line there is refused.
func parseReview(answer string) parsedReview {
	var p parsedReview
	none, verdict := false, ""
	lines := splitNone(strings.Split(answer, "\n"))
	pre, at := leadIn(lines)
	if pre != "" {
		lines = lines[at:]
	} else {
		lines = skipPreamble(lines)
		p.prose = proseBeforeNone(lines)
	}
	i := 0
	for ; i < len(lines) && verdict == ""; i++ {
		line := strings.TrimRight(lines[i], " \t\r")
		m := fLineRe.FindStringSubmatch(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "Verdict:"):
			verdict = line
		case m != nil && !none:
			if len(p.findings) == 0 && pre != "" {
				line = pre + "\n" + line
			}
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
			if verdictLineRe.MatchString(line) && gateVerdict(line) == "" { // "- Verdict: incomplete": named as summary names it
				p.bad = notShipOrFixFirst(line)
			}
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
	case gateVerdict(verdict) == "": // neither value: named, never "no Verdict line"
		p.bad = notShipOrFixFirst(verdict)
	case verdict != "Verdict: ship" && verdict != "Verdict: fix first", none && verdict != "Verdict: ship":
		p.bad = verdict // a known value off the exact form ("fix first (F1 only)"), or fix first without findings
	case !none && len(p.findings) == 0:
		p.bad = "no findings part before " + verdict
	}
	return p
}

// splitNone gives "No findings." its own line when a reviewer ran it into the text before it ("...writing the
// review.No findings.", 2026-12-13), which then takes the prose rules. A Verdict line stays as written, as does every
// line of an answer with an F line or a "No findings." line of its own: a second marker would send a report that
// parsed before to the lead.
func splitNone(lines []string) []string {
	if slices.ContainsFunc(lines, func(l string) bool {
		return fLineRe.MatchString(strings.TrimSpace(l)) || strings.TrimRight(l, " \t\r") == "No findings."
	}) {
		return lines
	}
	var out []string
	for _, l := range lines {
		head, ok := strings.CutSuffix(strings.TrimRight(l, " \t\r"), "No findings.")
		if ok && strings.TrimSpace(head) != "" && !verdictLineRe.MatchString(l) {
			out = append(out, strings.TrimRight(head, " \t"), "No findings.")
			continue
		}
		out = append(out, l)
	}
	return out
}

// leadIn is the non-blank lines before the first F line, verbatim, and that line's index, when none of them is a
// "No findings" line (any case, spacing or final period), a Verdict line or an F line off the format ("" otherwise:
// unparsed as before). They go to the executor with the first finding, never dropped: a finding written as a sentence
// before it is still a finding (issue 96). Counts come from the F lines alone.
func leadIn(lines []string) (string, int) {
	var kept []string
	for i, l := range lines {
		l = strings.TrimRight(l, " \t\r")
		switch t := strings.TrimSpace(l); {
		case fLineRe.MatchString(l):
			return strings.Join(kept, "\n"), i
		case strings.EqualFold(strings.TrimSuffix(t, "."), "No findings") || strings.HasPrefix(t, "Verdict:") || verdictRe.MatchString(l) || fLikeRe.MatchString(t):
			return "", 0
		case t != "":
			kept = append(kept, l)
		}
	}
	return "", 0
}

// fLikeRe is a line shaped like a finding but off the format ("### F1", "**F1**", "  - F1 | high | ...").
var fLikeRe = regexp.MustCompile(`^[>*_#(\[|-]*\s*\**F[0-9]+\b`)

// proseBeforeNone is the non-blank text before the first "No findings." line, verbatim, when it holds no F or Verdict
// line and is the only thing off the format ("" otherwise). Such an answer stays unparsed: a sentence there may be a
// defect (plan critique wf_0f4b2df3-a5b), so it is never read as clean; the gate asks that reviewer once more, quoting
// the text back, instead of the lead at once.
func proseBeforeNone(lines []string) string {
	var prose []string
	for i, l := range lines {
		l = strings.TrimRight(l, " \t\r")
		switch t := strings.TrimSpace(l); {
		case l == "No findings.":
			if len(prose) == 0 || parseReview(strings.Join(lines[i:], "\n")).bad != "" {
				return ""
			}
			return strings.Join(prose, "\n")
		case fLineRe.MatchString(t) || strings.HasPrefix(t, "Verdict:") || verdictRe.MatchString(l):
			return ""
		case t != "":
			prose = append(prose, l)
		}
	}
	return ""
}

var (
	preambleBadRe = regexp.MustCompile(`(?i)F[0-9]|finding|:[0-9]`) // ":<digit>" is a file:line reference
	preambleLead  = "-*#|[(0123456789>"
)

// skipPreamble drops the text before the "No findings." line only when it is one Status paragraph: the first non-blank
// line starts with "Status:", no blank line splits it, and no line starts with a list, heading, table, quote or number
// mark or names a file:line (":<digit>"), F<digit> or "Finding". Anything else stays and parses as off the format (a
// whitelist: a finding in the preamble must never be dropped). Text before findings or the verdict is never skipped.
// ponytail: a prose defect inside a one-paragraph Status line without file:line still reads clean; the shape cannot tell.
func skipPreamble(lines []string) []string {
	for i, l := range lines {
		if strings.TrimRight(l, " \t\r") != "No findings." {
			continue
		}
		first, gap := true, false
		for _, p := range lines[:i] {
			t := strings.TrimSpace(p)
			if t == "" {
				gap = !first
				continue
			}
			if gap || first && !strings.HasPrefix(t, "Status:") || strings.ContainsRune(preambleLead, rune(t[0])) || preambleBadRe.MatchString(t) || verdictRe.MatchString(p) {
				return lines
			}
			first = false
		}
		return lines[i:]
	}
	return lines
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

// toolRules are what a headless run may do without a prompt (in dontAsk mode everything else is refused): read, search
// and read-only git, also as git -C <tree> (one real run, 2026-12-07: a write, a redirect and git commit were refused,
// and git -C until it was allowed here). git's --output writes a file, so it is denied. The project's checks are not allowed: they ran before the
// claim, and they can write build outputs.
func toolRules(tree string) (allow, deny []string) {
	allow = []string{"Read", "Grep", "Glob"}
	trees := []string{tree}
	if real, err := filepath.EvalSymlinks(tree); err == nil && real != tree {
		trees = append(trees, real)
	}
	for _, c := range gitReads {
		allow = append(allow, "Bash(git "+c+":*)")
		for _, t := range trees {
			allow = append(allow, "Bash(git -C "+t+" "+c+":*)")
		}
		deny = append(deny, "Bash(git "+c+"*--output*)")
	}
	return allow, append(deny, "Bash(git -C*--output*)")
}

var gitReads = []string{"diff", "log", "show", "status", "blame", "ls-files"} // no git grep: -O runs a pager

// allowedText tells an agent what will run, so that it does not try a call that is refused.
func (g *gateRun) allowedText() string {
	return "the Read, Grep and Glob tools; git " + strings.Join(gitReads, ", ") + ", also as git -C " + g.tree +
		" <command> (never --output); one command per call, without a pipe, ; or &&"
}

// claude is one headless read-only run in the executor's tree. No user, project or local settings load, so no allow
// rule of theirs widens the list (managed settings still apply); there is no tool that edits files or starts agents.
// A Stop hook can make the run answer twice: the JSON result is the last answer. refused names the refused calls; the
// run fails when its transcript shows no successful read of the change from..head and of each of merges (readTheChange).
var errInterrupted = errors.New("interrupted")

// agentRun is what one claude run gave: its answer, the refused calls and, for the owner's audit, its session id and
// transcript path.
type agentRun struct {
	Answer, SessionID, Transcript string
	Refused                       []string
}

// schema, when not empty, is the reviewer schema (reviewSchema): the run answers through --json-schema, and its
// structured_output, rendered into the strict text format, is the answer; "" keeps a free-text answer (the risk list). started is the line printed before the run, with the transcript path of the
// session id the run is given (newSession), when known. The answer's own session_id is the one recorded and read: a
// claude that ignores --session-id only makes that line wrong.
func (g *gateRun) claude(model, effort string, timeout time.Duration, prompt, from string, merges []string, schema, started string) (agentRun, error) {
	allow, deny := g.allow, g.deny
	args := []string{"-p", "--model", model, "--effort", effort, "--output-format", "json",
		"--setting-sources", "", "--strict-mcp-config", "--permission-mode", "dontAsk", "--tools", "Read,Grep,Glob,Bash"}
	args = append(append(args, "--allowedTools"), allow...)
	args = append(append(args, "--disallowedTools"), deny...)
	if id, path := newSession(g.tree); id != "" {
		args = append(args, "--session-id", id)
		started += ", transcript " + path
	}
	if schema != "" {
		args = append(args, "--json-schema", schema)
	}
	g.say(started)
	ctx, cancel := context.WithTimeout(g.ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Env = repo.ClaudeEnv()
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
		return agentRun{}, errInterrupted
	case ctx.Err() != nil:
		return agentRun{}, fmt.Errorf("claude -p timed out after %s", timeout)
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		// an error result (max turns, an API error) exits 1 and still prints the JSON with its session_id
		var partial struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(stdout.Bytes(), &partial) // no JSON: no session to name
		return agentRun{}, fmt.Errorf("claude -p failed: %v: %s %s%s", err, repo.StdoutReason(stdout.Bytes()), repo.OneLine(stderr.String(), 200), g.traced(partial.SessionID).trace())
	}
	var res struct {
		Result     string          `json:"result"`
		Structured json.RawMessage `json:"structured_output"`
		Subtype    string          `json:"subtype"`
		IsError    bool            `json:"is_error"`
		SessionID  string          `json:"session_id"`
		Denials    []struct {
			Tool  string         `json:"tool_name"`
			Input map[string]any `json:"tool_input"`
		} `json:"permission_denials"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		return agentRun{}, fmt.Errorf("claude -p output is not JSON: %w", err)
	}
	// the run's trace, also named in a failure so that a failed run can be audited; an unusable id leaves the path empty
	run := g.traced(res.SessionID)
	failed := func(err error) (agentRun, error) { return agentRun{}, fmt.Errorf("%w%s", err, run.trace()) }
	switch {
	case res.IsError:
		return failed(fmt.Errorf("claude -p reported an error: %s", repo.OneLine(res.Result, 200)))
	case res.Subtype != "" && res.Subtype != "success":
		return failed(fmt.Errorf("claude -p ended with %s", res.Subtype))
	}
	for _, d := range res.Denials { // in dontAsk mode a refused call is no error
		what := d.Tool
		for _, k := range []string{"command", "file_path", "path", "pattern"} {
			if v, ok := d.Input[k].(string); ok {
				what += " " + v
				break
			}
		}
		run.Refused = append(run.Refused, what)
	}
	if schema != "" {
		// claude exits 0 without structured_output when the answer does not meet the schema (SGR-H0)
		rv, err := decodeReview(res.Structured)
		if err != nil {
			return failed(err)
		}
		run.Answer = rv.render()
	} else if run.Answer = strings.TrimSpace(res.Result); run.Answer == "" {
		return failed(errors.New("claude -p returned an empty answer"))
	}
	// the answer may rest on guesswork when no call read the change
	if err := readTheChange(g.tree, res.SessionID, from, g.head, merges); err != nil {
		if len(run.Refused) > 0 {
			err = fmt.Errorf("%w; %d tool call(s) refused: %s", err, len(run.Refused), repo.OneLine(strings.Join(run.Refused, "; "), 300))
		}
		return failed(err)
	}
	return run, nil
}

// traced is a run of session id with its transcript path; an unusable id leaves the path empty.
func (g *gateRun) traced(id string) agentRun {
	run := agentRun{SessionID: id}
	run.Transcript, _ = transcriptPath(g.tree, id)
	return run
}

// trace names the run's session and transcript for a failure message; empty when the result named no session.
func (r agentRun) trace() string {
	if r.SessionID == "" {
		return ""
	}
	t := r.Transcript
	if t == "" {
		t = "unknown"
	}
	return fmt.Sprintf(" (session %s, transcript %s)", r.SessionID, t)
}

const FixRoundHeader = "# Fix round %d: every finding of the reviews of %.7s, written by horde gate\n\n" +
	"Fix or answer each finding below in report.json, naming it by kind and number (reviewer F1): fixed (with the\n" +
	"commit) or not a defect (with the reason). Make one commit, rerun every Done-when command, run horde report check\n" +
	"and claim completion again. The severity is the reviewer's own; it decides nothing.\n"

// decide reads the report of every kind on the head and does what they call for: hand the task to the lead, say it
// is clean, or write and send the next fix round with every finding.
func (g *gateRun) decide(kinds, files []string, delivered []sentRow, bad int) int {
	if len(kinds) == 0 { // Package review: none
		checks, err := leadChecks(g.dir)
		if err != nil {
			return g.lead("lead checks: " + repo.OneLine(err.Error(), 200))
		}
		if _, _, on := g.shipKey(); on || len(checks) > 0 {
			return g.clean(delivered, bad)
		}
		fmt.Fprintln(g.stdout, "gate: no review required by the brief")
		return 0
	}
	if slices.Contains(kinds, "dev-review-gate") { // the base check first: a conflict goes back as the merge round
		ref, need, err := g.baseCheck()
		why := ""
		switch {
		case g.ctx.Err() != nil:
			fmt.Fprintln(g.stdout, "interrupted")
			return 130
		case err != nil:
			why = "; base check: " + err.Error()
		case !need.none() && mergeMayGo(kinds, files):
			g.sentNote = fmt.Sprintf("; the dev-review-gate findings of %.7s, if any, are still yours to send", g.head)
			return g.needsMerge(ref, need, delivered, bad)
		case !need.none(): // findings, or a report off the format, go out through the lead
			why = "; base check: " + need.why(ref)
		}
		return g.lead("the brief names dev-review-gate: its findings go back through you; " + g.devReviewCall() + why)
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
			return g.lead("unparsed review " + kind + ": " + repo.OneLine(p.bad, 120))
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
		return g.clean(delivered, bad)
	case g.mode == "subagent":
		return g.lead("Mode: subagent: send the findings to the executor with SendMessage yourself")
	}
	return g.fixRound(body.String(), k, delivered, bad, reviewRound, "")
}

// mergeMayGo: a merge round sent now loses no finding the gate can read (a later run reviews only the change). Every
// kind but dev-review-gate must parse clean without findings; the dev-review-gate report holds the round back only
// when it parses with findings, since the workflow's own report is off the strict format and its findings are the
// lead's to send (the round's last line says so).
func mergeMayGo(kinds, files []string) bool {
	for i, kind := range kinds {
		data, err := os.ReadFile(files[i])
		p := parseReview(string(data))
		if kind == "dev-review-gate" {
			if err == nil && p.bad == "" && len(p.findings) > 0 {
				return false
			}
			continue
		}
		if err != nil || p.bad != "" || len(p.findings) > 0 {
			return false
		}
	}
	return true
}

// reviewArgsName holds the args of the printed dev-review-gate call as JSON, in the task dir.
const reviewArgsName = "review-args.json"

// devReviewCall is the exact call that reviews the executor's accepted head where it lives, so the lead never checks
// the branch out, with every argument the workflow's gate needs (~/.claude/workflows/dev-review-gate.js): testsGreen
// is true because the gate reviews only after the report check passed; scriptPath is the form for a session that
// started before a workflow edit. It ends with the form of the review file horde review records.
func (g *gateRun) devReviewCall() string {
	dir, err := filepath.Abs(g.dir)
	if err != nil {
		dir = g.dir
	}
	// An earlier run's file names an older head or files: gone before any return, so the file is this call's or none.
	path := filepath.Join(dir, reviewArgsName)
	stale := ""
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		stale = "; the earlier " + path + " could not be removed (" + repo.OneLine(err.Error(), 200) + "): do not use it"
	}
	if g.tree == "" {
		return "stop-check.json names no tree: claim completion again from the task's tree, then run dev-review-gate on it" + stale
	}
	changed, err := g.changedFiles()
	if err != nil {
		return "the changed files are unknown (" + repo.OneLine(err.Error(), 200) + "): run dev-review-gate on " + g.tree + " yourself" + stale
	}
	files := []string{} // never nil: "files":[] rather than null
	for _, f := range strings.Split(changed, "\n") {
		if f != "" {
			files = append(files, f)
		}
	}
	risks := "none: no risk list"
	if p := filepath.Join(dir, riskName); report.FileSum(p) != "" {
		risks = p
	}
	type smoke struct {
		Tier   string `json:"tier"`
		Result string `json:"result"`
	}
	branch, _ := repo.GitOut("-C", g.tree, "branch", "--show-current") // "" on a detached HEAD: no branch key, the lead adds it
	args, err := json.Marshal(struct {
		Tree       string   `json:"tree"`
		Branch     string   `json:"branch,omitempty"`
		Head       string   `json:"head"`
		Files      []string `json:"files"`
		TestsGreen bool     `json:"testsGreen"`
		Smoke      smoke    `json:"smoke"`
		Risks      string   `json:"risks"`
	}{g.tree, branch, g.head, files, true, smoke{"live", smokeResult(dir, g.globs)}, risks})
	if err != nil {
		return err.Error() + stale
	}
	// One JSON for the file and the printed call: a REPL lead cannot eval a literal and passes JSON.parse of the file.
	saved := "args: JSON.parse of " + path
	if stale != "" {
		saved = "review-args.json not written" + stale + ": use the printed args"
	} else if err := repo.WriteAtomic(path, append(args, '\n')); err != nil {
		saved = "review-args.json not written: " + repo.OneLine(err.Error(), 200) + "; " + path + " does not exist: use the printed args"
	}
	return fmt.Sprintf("run Workflow({name: \"dev-review-gate\", args: %s}) (%s), or the same call with scriptPath: \"~/.claude/workflows/dev-review-gate.js\" "+
		"in place of name for a session started before a workflow edit, then horde review %s dev-review-gate <file>, the file holding one line "+
		"per confirmed finding, \"- F<n> | important|minor | <file>:<line> | <text>\" (none: the line \"No findings.\"), then a last line "+
		"\"Verdict: ship\" or \"Verdict: fix first\" (a result incomplete only because the smoke is pending, with no confirmed finding, "+
		"is Verdict: ship: %s)", args, saved, dir, smokeTiming(dir))
}

// briefSmoke is the brief's Live smoke owner ("executor" when there is no Live smoke line, as report.ParseBrief reads
// it) and its Smoke bullets that are not none.
func briefSmoke(brief []byte) (owner string, bullets []string) {
	section, owner := "", "executor"
	for _, line := range strings.Split(string(brief), "\n") {
		if h, ok := strings.CutPrefix(line, "## "); ok {
			section = strings.TrimSpace(h)
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		switch {
		case !ok:
		case section == "Stage owners" && strings.Trim(report.NonAlnumRe.ReplaceAllString(strings.ToLower(name), "_"), "_") == "live_smoke":
			owner = strings.TrimSpace(value)
		case section == "Done when":
			text, bullet := strings.CutPrefix(strings.TrimSpace(line), "- ")
			name, value, _ = strings.Cut(text, ":")
			if rest := strings.TrimSpace(value); bullet && strings.EqualFold(name, "smoke") && !report.NoneRe.MatchString(rest) {
				bullets = append(bullets, rest)
			}
		}
	}
	return owner, bullets
}

// smokeTiming is when the smoke runs, by the brief's Live smoke owner, for the dev-review-gate hint.
func smokeTiming(dir string) string {
	brief, _ := os.ReadFile(filepath.Join(dir, "brief.md"))
	switch owner, _ := briefSmoke(brief); {
	case leadBeforeShip(owner):
		return "the lead's smoke runs before ship, recorded with horde gate --record smoke"
	case strings.HasPrefix(owner, "executor"):
		return "the executor's Smoke line runs before its claim"
	case report.NoneRe.MatchString(owner):
		return "the brief plans no smoke"
	}
	return "the smoke runs after integration"
}

// smokeResult is the smoke result the dev-review-gate call passes: "pass" when the executor owns the smoke (the
// brief's Live smoke owner starts with "executor", or there is no Live smoke line) and every check of each Smoke bullet
// has a passed done_when row in report.json, or when the owner is "lead before ship" and the lead recorded a pass on
// the claimed head or one it carries from (horde gate --record smoke, passCarries); else "pending".
func smokeResult(dir string, globs []string) string {
	brief, err := os.ReadFile(filepath.Join(dir, "brief.md"))
	if err != nil {
		return "pending"
	}
	owner, bullets := briefSmoke(brief)
	if leadBeforeShip(owner) {
		sc, err := report.ReadStopCheck(dir)
		rec, rerr := readPreship(dir, "smoke")
		if err == nil && rerr == nil && sc.Head != "" && rec.Result == "pass" && (rec.Head == sc.Head || passCarries(sc.Tree, "smoke", rec, sc.Head, globs)) {
			return "pass"
		}
		return "pending"
	}
	if !strings.HasPrefix(owner, "executor") || len(bullets) == 0 {
		return "pending"
	}
	var r struct {
		DoneWhen []struct{ Check, Result string } `json:"done_when"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil || json.Unmarshal(data, &r) != nil {
		return "pending"
	}
	results := map[string]map[bool]bool{} // check -> pass seen, other result seen
	for _, row := range r.DoneWhen {
		c := strings.TrimSpace(row.Check)
		if results[c] == nil {
			results[c] = map[bool]bool{}
		}
		results[c][row.Result == "pass"] = true
	}
	passed := func(c string) bool { return results[c][true] && !results[c][false] }
	for _, b := range bullets {
		// the bullet's checks as report new lists them (report.bulletChecks): when it starts with a backtick span, one
		// per leading span joined by and, then, a comma or &&, each split on &&; else (or for a span with a pipe or ;,
		// whose row holds the whole text) only the whole bullet text
		var checks []string
		for rest := b; ; {
			m := smokeSpanRe.FindStringSubmatch(rest)
			if m == nil {
				break
			}
			for _, seg := range strings.Split(m[1], "&&") {
				checks = append(checks, strings.TrimSpace(seg))
			}
			rest = rest[len(m[0]):]
			j := smokeJoinRe.FindString(rest)
			if j == "" || !strings.HasPrefix(rest[len(j):], "`") {
				break
			}
			rest = rest[len(j):]
		}
		spansPass := len(checks) > 0 && !slices.ContainsFunc(checks, func(c string) bool { return !passed(c) })
		if !spansPass && !passed(b) {
			return "pending"
		}
	}
	return "pass"
}

var (
	smokeSpanRe = regexp.MustCompile("^`([^`]+)`")
	smokeJoinRe = regexp.MustCompile(`^\s*(?:and|then|,|&&)\s*`)
)

func (g *gateRun) lead(why string) int {
	fmt.Fprintf(g.stdout, "gate: lead decides (%s)\n", why)
	return 3
}

// fixRound writes fix-round-<N>.md and sends it as `horde send` does. N is the next free number; the gate's own round
// that did not reach the executor is sent again as the file is now, never rewritten (the lead may have edited it): the
// send row, not the file, says a round was sent. A round the lead wrote and delivered counts as the gate's own.
// kind says whose findings these are; for a mergeRound, merge is its reason in the last line and findings its one [merge] line.
func (g *gateRun) fixRound(findings string, k int, delivered []sentRow, bad int, kind roundKind, merge string) int {
	failed := func(why string) int {
		why = executor.FoldLines(why)
		fmt.Fprintf(g.stdout, "fix round: failed (%s)\ngate: incomplete (fix round: %s)\n", why, why)
		return 2
	}
	if bad > 0 { // one of them may be a round's delivery: never send a round twice
		return failed(fmt.Sprintf("sends.jsonl has %d unreadable row(s), one may be a round's delivery; repair or remove them", bad))
	}
	if r, ok := lastRound(delivered); ok && (r.Head == g.head || r.Head == g.claimed) {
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
		if m := executor.FixRoundFile.FindStringSubmatch(filepath.Base(name)); m != nil {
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
	// a new merge round is merge-only by construction; the file it reads does not exist yet (send checks it again)
	if kind != mergeRound || resend {
		if err := executor.DecisionNote(g.dir, path); err != nil {
			return g.lead(executor.FoldLines(err.Error()))
		}
	}
	header, sent := FixRoundHeader, fmt.Sprintf("fix round %d sent (%d findings)", n, k)
	switch kind {
	case mergeRound:
		header, sent = MergeRoundHeader, fmt.Sprintf("merge round %d sent (%s)", n, merge)
	case leadRound:
		header = LeadCheckRoundHeader
	}
	if resend {
		text, err := os.ReadFile(path)
		if err != nil {
			return failed(err.Error())
		}
		// the unsent round is of the other kind: its findings are not this run's, and this run's would go nowhere
		if roundKindOf(path, string(text)) != kind {
			now := map[roundKind]string{reviewRound: "the reviews now have findings", mergeRound: "the head now needs the base merged in",
				leadRound: "a lead check failed"}[kind]
			return g.lead(fmt.Sprintf("fix-round-%d.md was never delivered and %s: remove it, then run horde gate again", n, now))
		}
		if kind != mergeRound {
			sent = fmt.Sprintf("fix round %d sent (%d findings)", n, roundFindings(string(text)))
		}
		return g.sendRound(path, n, sent, failed)
	}
	// The row comes before the file: a run that dies between them leaves a row without a file, which the next run
	// fills, never a file of the gate's that reads as the lead's. One row per round and head, for the owner's measure.
	if row, mine, err := gateRow(g.dir, filepath.Base(path)); err != nil {
		return failed(err.Error())
	} else if !mine || row.Head != g.head { // a removed stale round, or a row left by a run that died: this head's row
		row := executor.SendRow{At: time.Now().UTC().Format(time.RFC3339), Kind: "fix-round", File: path, Head: g.head, Result: "written", By: "gate"}
		if err := executor.AppendSendRow(g.dir, row); err != nil {
			return failed(err.Error())
		}
	}
	if err := repo.WriteAtomic(path, []byte(fmt.Sprintf(header, n, g.head)+findings)); err != nil {
		return failed(err.Error())
	}
	return g.sendRound(path, n, sent, failed)
}

// roundKind is whose findings a round of the gate carries.
type roundKind int

const (
	reviewRound roundKind = iota // the reviewers'
	mergeRound                   // the base check's one [merge] line
	leadRound                    // the lead's failed lead checks
)

// roundKindOf reads a round file's kind: merge-only by its lines, a lead-check round by its header, else a review round.
func roundKindOf(path, text string) roundKind {
	switch {
	case executor.MergeOnly(path):
		return mergeRound
	case leadRoundRe.MatchString(text):
		return leadRound
	}
	return reviewRound
}

var leadRoundRe = regexp.MustCompile(`^# Fix round [0-9]+: a failed lead check on `) // LeadCheckRoundHeader

// roundLabelRe marks one finding of a fix round: the labels horde digest counts. A forwarded lead-in may hold other
// "- [" lines ("- [x] a.go", a checklist); they are no findings.
var roundLabelRe = regexp.MustCompile(`^- \[(?:brief|fix|execution|review|merge|smoke|docs|check)\] `)

// roundFindings is the number of findings in a fix round's text, as the gate wrote it or the lead edited it.
func roundFindings(text string) int {
	k := 0
	for _, line := range strings.Split(text, "\n") {
		if roundLabelRe.MatchString(line) {
			k++
		}
	}
	return k
}

// sendRound sends the round as horde send does and prints sent, its summary, as the last line.
func (g *gateRun) sendRound(path string, n int, sent string, failed func(string) int) int {
	if g.ctx.Err() != nil {
		fmt.Fprintln(g.stdout, "interrupted")
		return 130
	}
	var sendErr bytes.Buffer
	if executor.RunSend([]string{g.dir, path}, g.stdout, io.MultiWriter(g.stderr, &sendErr)) != 0 {
		if g.ctx.Err() != nil {
			fmt.Fprintln(g.stdout, "interrupted")
			return 130
		}
		return failed(fmt.Sprintf("fix-round-%d.md not delivered: %s", n, sendErr.String()))
	}
	fmt.Fprintln(g.stdout, "gate: "+sent+g.sentNote)
	return 0
}

// maySent: a fix round or risk list whose send was neither refused nor failed (uncertain, say) may have reached the
// executor, so it counts as sent: the gate does not send it again, and a round's number is taken, it counts toward the
// round limit and its file is never rewritten.
func maySent(r executor.SendRow) bool {
	name := filepath.Base(r.File)
	return (name == riskName || executor.FixRoundFile.MatchString(name)) && !strings.HasPrefix(r.Result, "refused") && !strings.HasPrefix(r.Result, "failed")
}

// lastRound is the last fix-round file that reached the executor, whoever wrote it.
func lastRound(delivered []sentRow) (sentRow, bool) {
	for i := len(delivered) - 1; i >= 0; i-- {
		if executor.FixRoundFile.MatchString(filepath.Base(delivered[i].File)) {
			return delivered[i], true
		}
	}
	return sentRow{}, false
}

// gateRow is the last row of sends.jsonl that records horde gate writing the fix-round file name; ok false when none
// does. The last one names the head the file was built for.
func gateRow(dir, name string) (row executor.SendRow, ok bool, err error) {
	data, err := os.ReadFile(filepath.Join(dir, "sends.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return row, false, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		var r executor.SendRow
		if json.Unmarshal([]byte(line), &r) == nil && r.Kind == "fix-round" && r.By == "gate" && filepath.Base(r.File) == name {
			row, ok = r, true
		}
	}
	return row, ok, nil
}

// The reviewer's structured answer (templates/review.schema.json) and its rendering into the strict text format of
// parseReview, which everything after the run reads (review-<kind>.md, reviews/, fix rounds, carry-over, status).

// errNoStructured is a run whose result holds no structured_output, or one off the schema's shape.
var errNoStructured = errors.New("no structured_output: the answer did not meet the schema")

type structuredReview struct {
	FilesRead []struct {
		Path   string   `json:"path"`
		Ranges []string `json:"ranges"`
	} `json:"files_read"`
	Findings []struct {
		File     string `json:"file"`
		Line     int    `json:"line"`
		Severity string `json:"severity"`
		Scenario string `json:"scenario"`
	} `json:"findings"`
	Verdict  string `json:"verdict"`
	Verified string `json:"verified"`
}

// decodeReview reads structured_output against the schema: every required key present and not null at every level
// (a pointer left nil), no other key, line an integer, the enums held; anything else is errNoStructured.
func decodeReview(raw json.RawMessage) (structuredReview, error) {
	var rv structuredReview
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return rv, errNoStructured
	}
	var in struct {
		FilesRead *[]*struct {
			Path   *string   `json:"path"`
			Ranges *[]string `json:"ranges"`
		} `json:"files_read"`
		Findings *[]*struct {
			File     *string `json:"file"`
			Line     *int    `json:"line"`
			Severity *string `json:"severity"`
			Scenario *string `json:"scenario"`
		} `json:"findings"`
		Verdict  *string `json:"verdict"`
		Verified *string `json:"verified"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return rv, fmt.Errorf("%w (%v)", errNoStructured, err)
	}
	missing := func(what string) (structuredReview, error) {
		return structuredReview{}, fmt.Errorf("%w (%s missing or null)", errNoStructured, what)
	}
	switch {
	case in.FilesRead == nil:
		return missing("files_read")
	case in.Findings == nil:
		return missing("findings")
	case in.Verdict == nil:
		return missing("verdict")
	case in.Verified == nil:
		return missing("verified")
	}
	if *in.Verdict != "ship" && *in.Verdict != "fix first" {
		return rv, fmt.Errorf("%w (verdict %q)", errNoStructured, *in.Verdict)
	}
	rv.Verdict, rv.Verified = *in.Verdict, *in.Verified
	for i, f := range *in.FilesRead {
		if f == nil || f.Path == nil || f.Ranges == nil {
			return missing(fmt.Sprintf("files_read[%d] or its path or ranges", i))
		}
		rv.FilesRead = append(rv.FilesRead, struct {
			Path   string   `json:"path"`
			Ranges []string `json:"ranges"`
		}{*f.Path, *f.Ranges})
	}
	for i, f := range *in.Findings {
		if f == nil || f.File == nil || f.Line == nil || f.Severity == nil || f.Scenario == nil {
			return missing(fmt.Sprintf("findings[%d] or one of its keys", i))
		}
		if *f.Severity != "important" && *f.Severity != "minor" {
			return rv, fmt.Errorf("%w (severity %q)", errNoStructured, *f.Severity)
		}
		rv.Findings = append(rv.Findings, struct {
			File     string `json:"file"`
			Line     int    `json:"line"`
			Severity string `json:"severity"`
			Scenario string `json:"scenario"`
		}{*f.File, *f.Line, *f.Severity, *f.Scenario})
	}
	return rv, nil
}

// render is the answer in the strict text format: the F lines (scenario lines after the first indented by two spaces)
// or "No findings.", the Verdict line as given, then the Verified line with the files read. A field that breaks the
// format (a "|" in a file, an empty scenario) leaves the answer unparsed, so the lead decides; Verified is one line,
// since a line after the verdict that looks like an F or Verdict line is refused.
func (rv structuredReview) render() string {
	var b strings.Builder
	for i, f := range rv.Findings {
		loc := strings.TrimSpace(f.File)
		if loc == "" { // a finding about no one file (the brief, a missing test) still parses
			loc = "(no file)"
		}
		if f.Line > 0 {
			loc += ":" + strconv.Itoa(f.Line)
		}
		lines := strings.Split(strings.TrimSpace(f.Scenario), "\n")
		fmt.Fprintf(&b, "- F%d | %s | %s | %s\n", i+1, f.Severity, loc, strings.TrimSpace(lines[0]))
		for _, l := range lines[1:] {
			if l = strings.TrimSpace(l); l != "" {
				b.WriteString("  " + l + "\n")
			}
		}
	}
	if len(rv.Findings) == 0 {
		b.WriteString("No findings.\n")
	}
	b.WriteString("Verdict: " + rv.Verdict + "\n")
	verified := "Verified: " + repo.CollapseSpace(rv.Verified)
	var read []string
	for _, f := range rv.FilesRead {
		read = append(read, strings.TrimSpace(f.Path+" "+strings.Join(f.Ranges, " ")))
	}
	if len(read) > 0 {
		verified += " (read: " + repo.CollapseSpace(strings.Join(read, ", ")) + ")"
	}
	return b.String() + verified
}
