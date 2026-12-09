package horde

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
	"slices"
	"strings"
	"time"

	"horde/internal/feedback"
	"horde/internal/repo"
)

const (
	digestLabel       = "dev.horde.digest"
	maxTriagePrompt   = 80 << 10
	maxTriageWindow   = 7 * 24 * time.Hour
	triageExempt      = "critique: n/a"
	triageInstruction = "\n---\nAnswer format (machine-read). First line exactly: " + triageExempt + "\n" +
		"Then ONLY a JSON array (no prose, no code fence) of at most 5 objects with the string fields " +
		"label, evidence, fix_class, confidence. An empty array if nothing qualifies.\n"
)

var triageTimeout = 5 * time.Minute // a variable so that a test can shorten it

type candidate struct {
	Label      string `json:"label"`
	Evidence   string `json:"evidence"`
	FixClass   string `json:"fix_class"`
	Confidence string `json:"confidence"`
}

// parseCandidates reads the strict answer: the exempt line, then a JSON array.
func parseCandidates(answer string) ([]candidate, error) {
	s := strings.TrimSpace(answer)
	if !strings.HasPrefix(s, triageExempt) {
		return nil, fmt.Errorf("the answer does not start with %q", triageExempt)
	}
	s = strings.TrimSpace(strings.TrimPrefix(s, triageExempt))
	var out []candidate
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("the answer is not a JSON array of candidates: %w", err)
	}
	if dec.More() {
		return nil, errors.New("text after the JSON array")
	}
	for _, c := range out {
		if c.Label == "" || c.Evidence == "" || c.FixClass == "" || c.Confidence == "" {
			return nil, errors.New("a candidate has an empty field")
		}
	}
	return out, nil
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
	repos, _ := readRepos()
	for _, r := range repos {
		if filepath.Base(r) == "horde" && filepath.IsAbs(r) {
			return r
		}
	}
	return dir
}

type claudeResult struct {
	Result   string `json:"result"`
	Subtype  string `json:"subtype"`
	IsError  bool   `json:"is_error"`
	RawUsage struct {
		In          int `json:"input_tokens"`
		Out         int `json:"output_tokens"`
		CacheCreate int `json:"cache_creation_input_tokens"`
		CacheRead   int `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

// stdoutReason is the cause a failed claude -p left on stdout: from exactly one error JSON its subtype and result
// (a non-error result is the model's answer, not a cause); from anything else the last non-empty line.
func stdoutReason(b []byte) string {
	var out claudeResult
	dec := json.NewDecoder(bytes.NewReader(b))
	if dec.Decode(&out) == nil && !dec.More() {
		reason := out.Result
		if out.Subtype != "" {
			reason = out.Subtype + ": " + reason
		}
		if !out.IsError {
			if out.Result == "" {
				return ""
			}
			reason = "result (is_error=false): " + out.Result
		}
		return oneLine(reason, 200)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return oneLine(lines[len(lines)-1], 200)
}

func runClaude(dir, prompt string) (claudeResult, error) {
	var res claudeResult
	run := filepath.Join(dir, "digest-run")
	if err := os.MkdirAll(run, 0o700); err != nil {
		return res, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), triageTimeout)
	defer cancel()
	// The prompt carries text from transcripts and reports: no built-in tool, and no MCP server without --mcp-config.
	cmd := exec.CommandContext(ctx, "claude", "-p", "--model", "sonnet", "--output-format", "json", "--tools", "", "--strict-mcp-config")
	cmd.Dir, cmd.Stdin = run, strings.NewReader(prompt)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return res, fmt.Errorf("claude -p timed out after %s", triageTimeout)
		}
		// stdout first: claude -p always prints a policy warning on stderr, the real reason is in the JSON result
		detail := stdoutReason(stdout.Bytes())
		var keep []string // the policy warning would fill the 200-char cut before the real error
		for _, l := range strings.Split(stderr.String(), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(l), "Warning: claude.ai MCP servers blocked by enterprise policy") {
				keep = append(keep, l)
			}
		}
		if se := oneLine(strings.TrimSpace(strings.Join(keep, "\n")), 200); se != "" {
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
		return res, fmt.Errorf("claude -p reported an error: %s", oneLine(res.Result, 200))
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
		if f, err := os.OpenFile(filepath.Join(dir, "digest.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString(line)
			_ = f.Close()
		}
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
	if code := runDigest(args, &dg, &dgErr); code != 0 {
		return failed(fmt.Sprintf("digest exit %d: %s", code, oneLine(dgErr.String(), 200)))
	}
	prompt := dg.String()
	if strings.Contains(prompt, "no new signals for") && !strings.Contains(prompt, "## ") {
		_ = repo.WriteAtomic(seenPath, []byte(until.Format(time.RFC3339Nano)+"\n"))
		_ = os.Remove(flag)
		logf("no new signals since %s; no claude run", since.Format(time.RFC3339))
		return 0
	}
	prompt, cutNote := capPrompt(prompt, maxTriagePrompt)
	prompt += cutNote + triageInstruction

	res, err := runClaude(dir, prompt)
	if err != nil {
		return failed(err.Error())
	}
	u := res.RawUsage
	tokens := u.In + u.Out + u.CacheCreate + u.CacheRead
	cands, err := parseCandidates(res.Result)
	if err != nil {
		logf("prompt_bytes=%d tokens=%d (input %d, output %d, cache_create %d, cache_read %d)", len(prompt), tokens, u.In, u.Out, u.CacheCreate, u.CacheRead)
		return failed(err.Error())
	}
	written := 0
	for _, c := range cands {
		text := oneLine(c.Label, 80) + ": " + oneLine(c.Evidence, 1500) + " | fix: " + oneLine(c.FixClass, 300) + " | " + oneLine(c.Confidence, 20)
		if hide.MatchString(text) {
			continue // C3: never a work path in a shared row
		}
		if err := feedback.RecordFeedback(feedback.FeedbackRow{Kind: "digest", Repo: repoDir, Text: text}); err != nil {
			return failed("cannot record a row: " + err.Error())
		}
		written++
	}
	if err := repo.WriteAtomic(seenPath, []byte(until.Format(time.RFC3339Nano)+"\n")); err != nil {
		return failed(err.Error())
	}
	_ = os.Remove(flag)
	logf("ok: since=%s%s prompt_bytes=%d tokens=%d (input %d, output %d, cache_create %d, cache_read %d) candidates=%d rows=%d", since.Format(time.RFC3339), windowNote, len(prompt), tokens, u.In, u.Out, u.CacheCreate, u.CacheRead, len(cands), written)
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
