package digest

// horde digest --triage: the daily, unattended triage. It builds the personal-side digest, sends it to one
// `claude -p` run and records each candidate as a feedback row (kind "digest") that horde watch offers to the lead.
// A failed run records one "digest-error" row per failure streak and leaves the mark where it was.

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/feedback"
	"github.com/greenclaw/horde/internal/repo"
)

const (
	digestLabel     = "dev.horde.digest"
	maxTriagePrompt = 80 << 10
	maxTriageWindow = 7 * 24 * time.Hour
	// triageSchema is the answer's shape; claude gets it inline as --json-schema and answers in structured_output.
	// fix_class stays free text: the answers carry their reason in it.
	triageSchema = `{"type":"object","additionalProperties":false,"required":["candidates"],"properties":{"candidates":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["label","evidence","fix_class","confidence"],"properties":{"label":{"type":"string","enum":["obsolete-rule","false-positive","recurring-violation","friction","other"]},"evidence":{"type":"string"},"fix_class":{"type":"string"},"confidence":{"type":"string","enum":["high","medium","low"]}}}}}}`
)

var triageTimeout = 5 * time.Minute // a variable so that a test can shorten it

type candidate struct {
	Label      string `json:"label"`
	Evidence   string `json:"evidence"`
	FixClass   string `json:"fix_class"`
	Confidence string `json:"confidence"`
}

// parseCandidates reads the run's structured_output: {"candidates": [...]}, every field a non-empty string. claude
// exits 0 without structured_output when the answer does not meet the schema (SGR-H0).
func parseCandidates(raw json.RawMessage) ([]candidate, error) {
	if s := strings.TrimSpace(string(raw)); s == "" || s == "null" {
		return nil, errors.New("no structured_output: the answer did not meet the schema")
	}
	var ans struct {
		Candidates *[]candidate `json:"candidates"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ans); err != nil {
		return nil, fmt.Errorf("structured_output is not an object of candidates: %w", err)
	}
	if ans.Candidates == nil {
		return nil, errors.New("structured_output has no candidates list")
	}
	out := *ans.Candidates
	for _, c := range out {
		if c.Label == "" || c.Evidence == "" || c.FixClass == "" || c.Confidence == "" {
			return nil, errors.New("a candidate has an empty field")
		}
	}
	return out, nil
}

// row is the text of the candidate's feedback row.
func (c candidate) row(hide *regexp.Regexp) string {
	return clip(hide, c.Label, 80) + ": " + clip(hide, c.Evidence, 1500) + " | fix: " + clip(hide, c.FixClass, 300) + " | " + clip(hide, c.Confidence, 20)
}

// addObsolete adds an obsolete-rule candidate for each obsolete rule of the premise check that the evidence of none
// in cands names as "OBSOLETE <rule>", the form
// triage.md asks for: a bare mention can say anything, and a double costs less than a lost rule. It comes back on every run until the rule is fixed.
func addObsolete(cands []candidate, rules []premiseRule) []candidate {
	for _, r := range rules {
		name := regexp.MustCompile(`OBSOLETE[\s:\x60"']+(?:rule[\s:\x60"']+)?` + regexp.QuoteMeta(r.Rule) + `(?:[^\w-]|$)`)
		if r.Holds || slices.ContainsFunc(cands, func(c candidate) bool {
			return c.Label == "obsolete-rule" && name.MatchString(repo.OneLine(c.Evidence, 1500))
		}) {
			continue
		}
		cands = append(cands, candidate{"obsolete-rule",
			fmt.Sprintf("premise check: OBSOLETE %s (claude %s, checked %s); added by code, no candidate of the model names it", r.Rule, r.ClaudeVersion, r.At),
			"hook change: remove the rule, what it prevents no longer happens", "high"})
	}
	return cands
}

// capPrompt cuts whole "## " sections from the bottom until the prompt fits max bytes.
func capPrompt(p string, max int) (string, string) {
	if len(p) <= max {
		return p, ""
	}
	cut := 0
	for len(p) > max {
		i := strings.LastIndex(p, "\n## ")
		if i < 0 {
			break
		}
		p, cut = p[:i+1], cut+1
	}
	if len(p) > max {
		p = strings.ToValidUTF8(p[:max], "")
	}
	return p, fmt.Sprintf("note: %d section(s) cut from the bottom to keep the prompt under %d bytes\n", cut, max)
}

// triageRepo is the repo of the rows: the registered checkout named horde, else the data dir.
func triageRepo(dir string) string {
	repos, _ := repo.ReadRepos()
	for _, r := range repos {
		if filepath.Base(r) == "horde" && filepath.IsAbs(r) {
			return r
		}
	}
	return dir
}

// stdoutReason is repo.StdoutReason with work paths hidden and secrets masked before its cut: the one JSON answer's
// result, else the last non-empty line. What neither prints cannot hide the reason.
func stdoutReason(stdout []byte, hide *regexp.Regexp) string {
	var answer repo.ClaudeResult
	dec := json.NewDecoder(bytes.NewReader(stdout))
	if dec.Decode(&answer) != nil || dec.More() {
		lines := strings.Split(strings.TrimSpace(string(stdout)), "\n")
		return clip(hide, lines[len(lines)-1], 200)
	}
	answer.Result = clip(hide, answer.Result, 200)
	out, _ := json.Marshal(answer) // strings, numbers and an already decoded RawMessage
	return repo.StdoutReason(out)
}

func runClaude(dir, prompt string, hide *regexp.Regexp) (repo.ClaudeResult, error) {
	var res repo.ClaudeResult
	run := filepath.Join(dir, "digest-run")
	if err := os.MkdirAll(run, 0o700); err != nil {
		return res, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), triageTimeout)
	defer cancel()
	// The prompt carries text from transcripts and reports: no built-in tool, and no MCP server without --mcp-config.
	cmd := exec.CommandContext(ctx, "claude", "-p", "--model", "sonnet", "--output-format", "json", "--tools", "", "--strict-mcp-config", "--json-schema", triageSchema)
	cmd.Dir, cmd.Stdin, cmd.Env = run, strings.NewReader(prompt), repo.ClaudeEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return res, fmt.Errorf("claude -p timed out after %s", triageTimeout)
		}
		// stdout first: claude -p always prints a policy warning on stderr, the real reason is in the JSON result
		detail := stdoutReason(stdout.Bytes(), hide)
		var keep []string // the policy warning would fill the 200-char cut before the real error
		for _, l := range strings.Split(stderr.String(), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(l), "Warning: claude.ai MCP servers blocked by enterprise policy") {
				keep = append(keep, l)
			}
		}
		if se := clip(hide, strings.TrimSpace(strings.Join(keep, "\n")), 200); se != "" {
			if detail != "" {
				detail += "\nstderr: " // own line: failed() hides work paths per line, so one part cannot hide the other
			}
			detail += se
		}
		if detail == "" {
			detail = "no reason on stdout or stderr"
		}
		return res, fmt.Errorf("claude -p failed: %v: %s", err, detail)
	}
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		return res, fmt.Errorf("claude -p output is not JSON: %w", err)
	}
	if res.IsError {
		return res, fmt.Errorf("claude -p reported an error: %s", clip(hide, res.Result, 200))
	}
	return res, nil
}

func runTriage(stdout, stderr io.Writer) int {
	dir, err := repo.DataDir()
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	home, _ := os.UserHomeDir()
	logf := func(format string, a ...any) {
		line := time.Now().Format(time.RFC3339) + " digest: " + fmt.Sprintf(format, a...) + "\n"
		_ = repo.AppendLine(filepath.Join(dir, "digest.log"), []byte(line))
		fmt.Fprint(stderr, "horde: "+line)
	}
	hide := workPathRe(home)
	windowNote := ""
	flag := filepath.Join(dir, "digest-error.flag")
	repoDir := triageRepo(dir)
	failed := func(why string) int {
		if windowNote != "" { // its own line: a work path in the reason must not hide it
			why = strings.TrimSpace(windowNote) + "\n" + why
		}
		lines := strings.Split(why, "\n") // C3: a reason may carry claude's stderr or a raw error
		for i, l := range lines {
			if hide.MatchString(l) {
				lines[i] = hiddenText
			}
		}
		why = strings.Join(lines, "\n")
		logf("error: %s", why)
		if _, err := os.Stat(flag); err != nil { // one row per streak
			if feedback.RecordFeedback(feedback.FeedbackRow{Kind: "digest-error", Repo: repoDir, Text: "triage run failed: " + why}) == nil {
				_ = os.WriteFile(flag, []byte(why+"\n"), 0o600)
			}
		}
		return 1
	}

	seenPath := filepath.Join(dir, "digest-personal.seen")
	until := time.Now()
	since := until.Add(-maxTriageWindow)
	seen, ok, err := readSeen(seenPath)
	if err != nil {
		return failed(err.Error())
	}
	if ok && seen.After(since) {
		since = seen
	} else if ok {
		windowNote = fmt.Sprintf(" (window cut to 7 days, since %s; mark was %s)", since.Format(time.RFC3339), seen.Format(time.RFC3339))
	}
	var dg, dgErr bytes.Buffer
	args := []string{"--side", "personal", "--prompt", "--since", since.Format(time.RFC3339Nano), "--until", until.Format(time.RFC3339Nano)}
	code, empty := runDigest(args, &dg, &dgErr)
	if code != 0 {
		return failed(fmt.Sprintf("digest exit %d: %s", code, clip(hide, dgErr.String(), 200)))
	}
	prompt := dg.String()
	if empty {
		if err := repo.WriteAtomic(seenPath, []byte(until.Format(time.RFC3339Nano)+"\n")); err != nil {
			return failed(err.Error())
		}
		_ = os.Remove(flag)
		note := windowNote
		if raw := strings.TrimSpace(dgErr.String()); raw != "" {
			var lines []string
			for _, l := range strings.Split(raw, "\n") {
				if l = strings.TrimPrefix(l, "horde: "); l != "" {
					lines = append(lines, l)
				}
			}
			if len(lines) > 0 {
				note += " (" + strings.Join(lines, "; ") + ")"
			}
		}
		logf("no new signals since %s%s; no claude run", since.Format(time.RFC3339), note)
		return 0
	}
	premise := digest{} // before the claude run: the state the digest has just shown
	if premise.readPremise(home, ""); len(premise.unread) > 0 {
		return failed(premise.unread[0])
	}
	prompt, cutNote := capPrompt(prompt, maxTriagePrompt)
	prompt += cutNote

	res, err := runClaude(dir, prompt, hide)
	if err != nil {
		return failed(err.Error())
	}
	u := res.RawUsage
	tokens := u.In + u.Out + u.CacheCreate + u.CacheRead
	cands, err := parseCandidates(res.StructuredOutput)
	if err != nil {
		logf("prompt_bytes=%d tokens=%d (input %d, output %d, cache_create %d, cache_read %d)", len(prompt), tokens, u.In, u.Out, u.CacheCreate, u.CacheRead)
		return failed(err.Error())
	}
	answered := len(cands)
	// C3: never a work path in a shared row, a candidate that would carry one is dropped whole
	hidden := func(c candidate) bool { return c.row(hide) != c.row(nil) }
	cands = addObsolete(slices.DeleteFunc(cands, hidden), premise.Premise) // a hidden candidate names no rule
	written := 0
	for _, c := range slices.DeleteFunc(cands, hidden) {
		if err := feedback.RecordFeedback(feedback.FeedbackRow{Kind: "digest", Repo: repoDir, Text: c.row(nil)}); err != nil {
			return failed("cannot record a row: " + err.Error())
		}
		written++
	}
	if err := repo.WriteAtomic(seenPath, []byte(until.Format(time.RFC3339Nano)+"\n")); err != nil {
		return failed(err.Error())
	}
	_ = os.Remove(flag)
	logf("ok: since=%s%s prompt_bytes=%d tokens=%d (input %d, output %d, cache_create %d, cache_read %d) candidates=%d rows=%d", since.Format(time.RFC3339), windowNote, len(prompt), tokens, u.In, u.Out, u.CacheCreate, u.CacheRead, answered, written)
	fmt.Fprintf(stdout, "triage: %d row(s) recorded\n", written)
	return 0
}

// digestPlist is the LaunchAgent that runs the personal triage every day at 09:00 local.
func digestPlist() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		return "", err
	}
	if claude, err = filepath.Abs(claude); err != nil {
		return "", err
	}
	data, err := repo.DataDir()
	if err != nil {
		return "", err
	}
	if data, err = filepath.Abs(data); err != nil {
		return "", err
	}
	run := filepath.Join(data, "digest-run")
	if err := os.MkdirAll(run, 0o700); err != nil {
		return "", err
	}
	var path []string
	for _, d := range []string{filepath.Dir(claude), filepath.Dir(exe), "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		if !slices.Contains(path, d) {
			path = append(path, d)
		}
	}
	str := func(s string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s))
		return "<string>" + b.String() + "</string>"
	}
	env := "<key>PATH</key>" + str(strings.Join(path, ":"))
	if os.Getenv("HORDE_HOME") != "" || os.Getenv("XDG_DATA_HOME") != "" {
		env += "<key>HORDE_HOME</key>" + str(data)
	}
	log := str(filepath.Join(data, "digest-launchd.log")) // digest.log has one writer: the run's own logf
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>` + str(digestLabel) + `
	<key>StartCalendarInterval</key>
	<dict><key>Hour</key><integer>9</integer><key>Minute</key><integer>0</integer></dict>
	<key>ProgramArguments</key>
	<array>` + str(exe) + str("digest") + str("--triage") + str("--side") + str("personal") + `</array>
	<key>WorkingDirectory</key>` + str(run) + `
	<key>EnvironmentVariables</key>
	<dict>` + env + `</dict>
	<key>StandardOutPath</key>` + log + `
	<key>StandardErrorPath</key>` + log + `
</dict>
</plist>
`, nil
}
