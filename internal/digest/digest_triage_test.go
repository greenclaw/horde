package digest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/feedback"
	"github.com/greenclaw/horde/internal/testkit"
)

// goodAnswer is a structured_output; a rig answer "" leaves the key out of the result.
const goodAnswer = `{"candidates":[{"label":"false-positive","evidence":"cd refusals, 209","fix_class":"hook change","confidence":"high"}]}`

// triageRig is a digest env with a personal signal and a fake `claude` first on PATH.
type triageRig struct {
	digestEnv
	t    *testing.T
	fake string
}

func newTriageRig(t *testing.T, mode, answer string) *triageRig {
	e := newDigestEnv(t)
	fake := t.TempDir()
	res := map[string]any{"result": "", "is_error": false,
		"usage": map[string]int{"input_tokens": 10, "output_tokens": 20, "cache_creation_input_tokens": 30, "cache_read_input_tokens": 40}}
	if answer != "" {
		res["structured_output"] = json.RawMessage(answer)
	}
	resp, _ := json.Marshal(res)
	script := "#!/bin/sh\ncat > \"$FAKE/stdin\"\n" + map[string]string{
		"ok":         "cat \"$FAKE/resp\"\n",
		"junk":       "echo 'not json at all'\n",
		"exit1":      "echo 'not logged in' >&2\nexit 1\n",
		"timeout":    "exec sleep 30\n",
		"workerr":    "echo \"cannot open $HOME/work/x\" >&2\nexit 1\n",
		"warnerr":    "echo 'Warning: claude.ai MCP servers blocked by enterprise policy' >&2\necho '{\"is_error\":true,\"result\":\"API Error: 529 overloaded\"}'\nexit 1\n",
		"stderrwork": "echo \"cannot open $HOME/work/x\" >&2\necho '{\"is_error\":true,\"result\":\"API Error: 529 overloaded\"}'\nexit 1\n",
		"stream":     "echo '{\"type\":\"system\"}'\necho 'boom: real cause'\nexit 1\n",
		"answer":     "echo '{\"is_error\":false,\"result\":\"here is my answer\"}'\necho 'real stderr cause' >&2\nexit 1\n",
		"maxturns":   "echo '{\"is_error\":true,\"subtype\":\"error_max_turns\",\"result\":\"\"}'\nexit 1\n",
		"warnonly":   "echo 'Warning: claude.ai MCP servers blocked by enterprise policy: x' >&2\nexit 1\n",
		"warnfatal":  "echo 'Warning: claude.ai MCP servers blocked by enterprise policy: x' >&2\necho 'fatal: x' >&2\nexit 1\n",
		"sysonly":    "echo '{\"type\":\"system\"}'\nexit 1\n",
		"workout":    "echo \"{\\\"is_error\\\":true,\\\"result\\\":\\\"cannot open $HOME/work/x\\\"}\"\nexit 1\n",
		"warncr":     "printf 'Warning: claude.ai MCP servers blocked by enterprise policy: x\\r\\nfatal: x\\n' >&2\nexit 1\n",
		"jsonerr":    "echo '{\"is_error\":true,\"result\":\"Not logged in - run /login\"}'\nexit 1\n",
	}[mode]
	testkit.Executable(t, filepath.Join(fake, "claude"), script)
	if err := os.WriteFile(filepath.Join(fake, "resp"), resp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake+":"+os.Getenv("PATH"))
	t.Setenv("FAKE", fake)
	old := triageTimeout
	triageTimeout = 5 * time.Second
	if mode == "timeout" {
		triageTimeout = 300 * time.Millisecond // the timeout case stays fast
	}
	t.Cleanup(func() { triageTimeout = old })
	e.transcript(t, "personal", "s1.jsonl", refusal(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "A", cdText))
	// a feedback row of the personal side that names a work path
	appendFile(t, filepath.Join(e.data, "feedback.jsonl"), testkit.JsonLine(t, map[string]any{"ts": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "kind": "note", "repo": "", "text": "see " + filepath.Join(e.home, "work", "secret", "x.go")})+"\n")
	return &triageRig{e, t, fake}
}

func (r *triageRig) triage() (string, int) {
	var out, errb bytes.Buffer
	code := run([]string{"digest", "--triage"}, &out, &errb)
	return out.String() + errb.String(), code
}

func (r *triageRig) rows(kind string) (n int, texts []string) {
	data, _ := os.ReadFile(filepath.Join(r.data, "feedback.jsonl"))
	for _, l := range strings.Split(string(data), "\n") {
		var row feedback.FeedbackRow
		if json.Unmarshal([]byte(l), &row) == nil && row.Kind == kind {
			n++
			texts = append(texts, row.Text)
		}
	}
	return
}

func (r *triageRig) seen() bool {
	_, err := os.Stat(filepath.Join(r.data, "digest-personal.seen"))
	return err == nil
}

func TestTriageRecordsCandidates(t *testing.T) {
	r := newTriageRig(t, "ok", goodAnswer)
	if out, code := r.triage(); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	n, texts := r.rows("digest")
	if n != 1 || texts[0] != "false-positive: cd refusals, 209 | fix: hook change | high" {
		t.Errorf("rows %d %q", n, texts)
	}
	if !r.seen() {
		t.Error("the mark must move after the rows are written")
	}
	log := testkit.Read(t, filepath.Join(r.data, "digest.log"))
	if !strings.Contains(log, " prompt_bytes=") || !strings.Contains(log, "tokens=100") {
		t.Errorf("log: %s", log)
	}
	stdin := testkit.Read(t, filepath.Join(r.fake, "stdin"))
	if !strings.Contains(stdin, cdKey) {
		t.Errorf("the prompt lacks the digest")
	}
	// C3: the work path never reaches the prompt
	if strings.Contains(stdin, "secret") || strings.Contains(stdin, "/work/") {
		t.Errorf("work path in the prompt:\n%s", stdin)
	}
	// self-echo: the next digest does not read its own rows back
	d := digestJSON(t, "personal", "--since", "2000-01-01T00:00:00Z", "--until", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	for _, k := range d.Feedback {
		if strings.HasPrefix(k.Kind, "digest") {
			t.Errorf("digest rows were read back: %v", k)
		}
	}
}

func TestTriageFailuresWriteOneErrorRow(t *testing.T) {
	for name, c := range map[string]struct{ mode, answer string }{
		"exit1": {"exit1", ""}, "junk": {"junk", ""}, "timeout": {"timeout", ""},
		"empty field":          {"ok", `{"candidates":[{"label":"x","evidence":"","fix_class":"y","confidence":"low"}]}`},
		"no structured_output": {"ok", ""}, "null": {"ok", "null"}, "array": {"ok", "[]"}, "no candidates": {"ok", "{}"},
		"unknown key": {"ok", `{"candidates":[],"note":"x"}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTriageRig(t, c.mode, c.answer)
			for i := 0; i < 2; i++ { // two failures in a row: one row
				if out, code := r.triage(); code != 1 {
					t.Fatalf("exit %d: %s", code, out)
				}
			}
			if n, _ := r.rows("digest-error"); n != 1 {
				t.Errorf("%d digest-error rows, want 1", n)
			}
			if n, _ := r.rows("digest"); n != 0 || r.seen() {
				t.Errorf("rows %d, seen %v: a failed run records nothing and does not move the mark", n, r.seen())
			}
			if !strings.Contains(testkit.Read(t, filepath.Join(r.data, "digest.log")), "error:") {
				t.Error("no error line in digest.log")
			}
		})
	}
}

func TestTriageMissingClaude(t *testing.T) {
	r := newTriageRig(t, "ok", goodAnswer)
	t.Setenv("PATH", "/usr/bin:/bin")
	if err := os.Remove(filepath.Join(r.fake, "claude")); err != nil {
		t.Fatal(err)
	}
	if _, code := r.triage(); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if n, _ := r.rows("digest-error"); n != 1 || r.seen() {
		t.Errorf("error rows %d, seen %v", n, r.seen())
	}
}

func TestTriageNewStreakAfterSuccess(t *testing.T) {
	r := newTriageRig(t, "exit1", "")
	r.triage()
	resp, _ := json.Marshal(map[string]any{"result": "", "structured_output": json.RawMessage(goodAnswer)})
	if err := os.WriteFile(filepath.Join(r.fake, "resp"), resp, 0o644); err != nil {
		t.Fatal(err)
	}
	testkit.Executable(t, filepath.Join(r.fake, "claude"), "#!/bin/sh\ncat >/dev/null\ncat \"$FAKE/resp\"\n")
	if _, code := r.triage(); code != 0 {
		t.Fatal("the fixed run must succeed")
	}
	testkit.Executable(t, filepath.Join(r.fake, "claude"), "#!/bin/sh\nexit 1\n")
	_ = os.Remove(filepath.Join(r.data, "digest-personal.seen")) // the signal is in the window again
	r.triage()
	if n, _ := r.rows("digest-error"); n != 2 {
		t.Errorf("%d error rows, a new streak after a success writes a new one: want 2", n)
	}
}

func TestTriageNoSignalsSkipsClaude(t *testing.T) {
	newDigestEnv(t)
	var out, errb bytes.Buffer
	if code := run([]string{"digest", "--triage"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(errb.String(), "no claude run") {
		t.Errorf("%s", errb.String())
	}
}

func TestTriageSkipsClaudeWhenOnlyRoundsTableExists(t *testing.T) {
	e := newDigestEnv(t)
	e.register(t, "personal")
	bin := t.TempDir()
	called := filepath.Join(bin, "claude-called")
	testkit.Executable(t, filepath.Join(bin, "claude"), "#!/bin/sh\necho called > \""+called+"\"\nexit 1\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	roundsTask(t, filepath.Join(e.repo("personal"), ".horde", "tasks", "OLD-1"),
		map[string]string{"brief.md": "Model: sonnet\nMethodology: dev\n", "report.json": `{"status":"success"}`}, nil)

	var out, errb bytes.Buffer
	code := run([]string{"digest", "--triage", "--side", "personal"}, &out, &errb)
	if _, err := os.Stat(called); err == nil {
		t.Fatalf("triage called claude -p despite no new signals (exit %d): %s", code, errb.String())
	}
	if code != 0 || !strings.Contains(errb.String(), "no claude run") {
		t.Fatalf("exit %d, want 0 with no claude run: %s", code, errb.String())
	}
}

func TestTriageLogAddsMissingNewline(t *testing.T) {
	e := newDigestEnv(t)
	logPath := filepath.Join(e.data, "digest.log")
	if err := os.WriteFile(logPath, []byte("previous line"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"digest", "--triage", "--side", "personal"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	lines := strings.Split(strings.TrimSuffix(testkit.Read(t, logPath), "\n"), "\n")
	if len(lines) != 2 || lines[0] != "previous line" || !strings.Contains(lines[1], "no claude run") {
		t.Fatalf("digest.log = %q, want 2 lines with previous line first", testkit.Read(t, logPath))
	}
}

func TestTriageEmptyLogsWindowNoteAndStderr(t *testing.T) {
	e := newDigestEnv(t)
	e.register(t, "personal")
	// An old mark triggers windowNote ("window cut to 7 days"); an unkeyed denied result triggers d.unkeyed;
	// a broken sends.jsonl in a long-named old task exceeds 200 chars before noteSkips ("skipped in transcripts:").
	old := time.Now().Add(-30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	testkit.Write(t, filepath.Join(e.data, "digest-personal.seen"), old+"\n")
	e.transcript(t, "personal", "s1.jsonl", refusal(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "A", "ls: /srv: Operation not permitted"))
	appendFile(t, filepath.Join(e.projectDir("personal"), "s1.jsonl"), "not-json hook error\n")
	longTask := "OLD-" + strings.Repeat("X", 220)
	roundsTask(t, filepath.Join(e.repo("personal"), ".horde", "tasks", longTask),
		map[string]string{"brief.md": "Model: sonnet\nMethodology: dev\n", "report.json": `{"status":"success"}`, "sends.jsonl": "{bad\n"}, nil)

	var out, errb bytes.Buffer
	if code := run([]string{"digest", "--triage", "--side", "personal"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	got := errb.String()
	for _, want := range []string{"window cut to 7 days", "(skipped 1 denied results whose call is not in their transcript; ", "skipped in transcripts: 1 rows"} {
		if !strings.Contains(got, want) {
			t.Errorf("empty triage log missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "⏎") || strings.Contains(got, "(horde: ") {
		t.Errorf("empty triage log contains stray prefix or newline marker:\n%s", got)
	}
}

func TestTriageEmptySeenWriteFailure(t *testing.T) {
	e := newDigestEnv(t)
	seenPath := filepath.Join(e.data, "digest-personal.seen")
	testkit.Write(t, seenPath, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)+"\n")
	if err := os.Chmod(e.data, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.data, 0o700) })

	var out, errb bytes.Buffer
	code := run([]string{"digest", "--triage", "--side", "personal"}, &out, &errb)
	if code == 0 || !strings.Contains(errb.String(), "digest: error:") {
		t.Fatalf("expected non-zero exit with digest error when seenPath cannot be written, got exit %d:\n%s", code, errb.String())
	}
}

func TestTriageRefusesWorkSide(t *testing.T) {
	newDigestEnv(t)
	for _, f := range []string{"--triage", "--plist"} {
		if _, _, code := digestRun(t, f, "--side", "work"); code != 64 {
			t.Errorf("%s --side work: exit %d, want 64", f, code)
		}
	}
}

func TestParseCandidates(t *testing.T) {
	if c, err := parseCandidates(json.RawMessage(goodAnswer)); err != nil || len(c) != 1 {
		t.Errorf("%v %v", c, err)
	}
	if c, err := parseCandidates(json.RawMessage(`{"candidates":[]}`)); err != nil || len(c) != 0 {
		t.Errorf("empty list: %v %v", c, err)
	}
	if _, err := parseCandidates(nil); err == nil || !strings.Contains(err.Error(), "no structured_output") {
		t.Errorf("missing structured_output: %v", err)
	}
	for _, bad := range []string{"null", "[]", "{}", `{"candidates":null}`, `{"candidates":[{"label":"x"}]}`, `{"candidates":[],"x":1}`} {
		if _, err := parseCandidates(json.RawMessage(bad)); err == nil {
			t.Errorf("%q must fail", bad)
		}
	}
}

// An empty candidates list is a successful run: no row, the mark moves, no error row.
func TestTriageEmptyCandidates(t *testing.T) {
	r := newTriageRig(t, "ok", `{"candidates":[]}`)
	if out, code := r.triage(); code != 0 || !strings.Contains(out, "triage: 0 row(s) recorded") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if n, _ := r.rows("digest"); n != 0 || !r.seen() {
		t.Errorf("rows %d, seen %v", n, r.seen())
	}
	if n, _ := r.rows("digest-error"); n != 0 {
		t.Errorf("%d error rows", n)
	}
}

func TestCapPrompt(t *testing.T) {
	p := "head\n## a\n" + strings.Repeat("x", 100) + "\n## b\n" + strings.Repeat("y", 100) + "\n"
	got, note := capPrompt(p, 150)
	if len(got) > 150 || !strings.HasPrefix(got, "head\n## a") || strings.Contains(got, "yyy") || !strings.Contains(note, "1 section") {
		t.Errorf("%q %q", got, note)
	}
	if same, note := capPrompt("short", 150); same != "short" || note != "" {
		t.Error("a short prompt is untouched")
	}
}

func TestDigestPlist(t *testing.T) {
	e := newDigestEnv(t)
	fake := t.TempDir()
	testkit.Executable(t, filepath.Join(fake, "claude"), "#!/bin/sh\n")
	t.Setenv("PATH", fake+":/usr/bin:/bin")
	out, errs, code := digestRun(t, "--plist")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	for _, want := range []string{"<string>" + fake + ":", "<key>WorkingDirectory</key><string>" + filepath.Join(e.data, "digest-run") + "</string>",
		"<key>Hour</key><integer>9</integer>", "<key>StandardErrorPath</key><string>" + filepath.Join(e.data, "digest-launchd.log") + "</string>", "<string>--triage</string>", "<key>HORDE_HOME</key>"} {
		if !strings.Contains(out, want) {
			t.Errorf("plist lacks %q:\n%s", want, out)
		}
	}
}

func TestTriageErrorReasons(t *testing.T) {
	r := newTriageRig(t, "workerr", "")
	r.triage()
	_, texts := r.rows("digest-error")
	if len(texts) != 1 || strings.Contains(texts[0], "/work/") || !strings.Contains(texts[0], hiddenText) {
		t.Errorf("work path in the error row: %q", texts)
	}
	r = newTriageRig(t, "jsonerr", "")
	r.triage()
	if _, texts := r.rows("digest-error"); len(texts) != 1 || !strings.Contains(texts[0], "Not logged in") {
		t.Errorf("the result text of the stdout JSON is missing: %q", texts)
	}
}

func TestTriageErrorKeepsStdoutReasonBesideStderrWarning(t *testing.T) {
	r := newTriageRig(t, "warnerr", "")
	r.triage()
	_, texts := r.rows("digest-error")
	if len(texts) != 1 || !strings.Contains(texts[0], "529 overloaded") || strings.Contains(texts[0], "Warning:") {
		t.Errorf("row: %q", texts)
	}
	if !strings.Contains(testkit.Read(t, filepath.Join(r.data, "digest.log")), "529 overloaded") {
		t.Error("digest.log lacks the stdout reason")
	}
}

func TestTriageErrorStdoutShapes(t *testing.T) {
	for mode, c := range map[string][2]string{
		"stderrwork": {"529 overloaded", "/work/"}, // work path in stderr hides only stderr
		"stream":     {"boom: real cause", "system"},
		"answer":     {"result (is_error=false): here is my answer", "zzz"},
		"warnonly":   {"no reason on stdout or stderr", "Warning:"},
		"warnfatal":  {"fatal: x", "Warning:"},
		"sysonly":    {"no reason on stdout or stderr", "system"},
		"warncr":     {"fatal: x", "Warning:"},
		"maxturns":   {"error_max_turns", "zzz"},
	} {
		r := newTriageRig(t, mode, "")
		r.triage()
		_, texts := r.rows("digest-error")
		if len(texts) != 1 || !strings.Contains(texts[0], c[0]) || strings.Contains(texts[0], c[1]) {
			t.Errorf("%s: %q", mode, texts)
		}
	}
}

func TestTriageWindowNoteSurvivesWorkPathInReason(t *testing.T) {
	r := newTriageRig(t, "workout", "")
	old := time.Now().Add(-20 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := os.WriteFile(filepath.Join(r.data, "digest-personal.seen"), []byte(old+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.triage()
	_, texts := r.rows("digest-error")
	if len(texts) != 1 || !strings.Contains(texts[0], "window cut to 7 days") || strings.Contains(texts[0], "/work/") {
		t.Errorf("row: %q", texts)
	}
}

func TestTriageLogsACutWindow(t *testing.T) {
	r := newTriageRig(t, "ok", goodAnswer)
	old := time.Now().Add(-20 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := os.WriteFile(filepath.Join(r.data, "digest-personal.seen"), []byte(old+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := r.triage(); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	log := testkit.Read(t, filepath.Join(r.data, "digest.log"))
	if !strings.Contains(log, "window cut to 7 days") || !strings.Contains(log, "mark was "+old) || !strings.Contains(log, "since=") {
		t.Errorf("log: %s", log)
	}
}

// The triage prompt is built from untrusted text: the unattended run gets no built-in and no MCP tool.
func TestTriageRunHasNoTools(t *testing.T) {
	r := newTriageRig(t, "ok", goodAnswer)
	path := filepath.Join(r.fake, "claude")
	testkit.Executable(t, path, strings.Replace(testkit.Read(t, path), "\n", "\nprintf '[%s]' \"$@\" > \"$FAKE/argv\"\n", 1))
	if out, code := r.triage(); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	argv := testkit.Read(t, filepath.Join(r.fake, "argv"))
	for _, want := range []string{"[--tools][]", "[--strict-mcp-config]", "[--json-schema][" + triageSchema + "]"} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv %s lacks %s", argv, want)
		}
	}
	if strings.Contains(argv, "[--mcp-config]") {
		t.Errorf("argv adds MCP servers: %s", argv)
	}
}

// A triage run started inside an agent-deck session must not carry its AGENTDECK_ variables: the run's Stop hook
// would drain that session's inbox (2026-12-13).
func TestTriageRunHasNoAgentDeckEnv(t *testing.T) {
	r := newTriageRig(t, "ok", goodAnswer)
	t.Setenv("AGENTDECK_INSTANCE_ID", "lead-1")
	t.Setenv("AGENTDECK_PROFILE", "personal")
	path := filepath.Join(r.fake, "claude")
	testkit.Executable(t, path, strings.Replace(testkit.Read(t, path), "\n", "\nenv > \"$FAKE/env\"\n", 1))
	if out, code := r.triage(); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	env := strings.Split(testkit.Read(t, filepath.Join(r.fake, "env")), "\n")
	for _, l := range env {
		if strings.HasPrefix(l, "AGENTDECK_") {
			t.Errorf("claude -p saw %s", l)
		}
	}
	if !slices.Contains(env, "HORDE_HEADLESS=1") {
		t.Error("claude -p did not see HORDE_HEADLESS=1")
	}
}

// Every OBSOLETE rule becomes a candidate: code adds the row for one that no recorded obsolete-rule candidate names.
func TestTriageAddsObsoleteRules(t *testing.T) {
	cand := func(label, evidence string) string {
		return fmt.Sprintf(`{"label":%q,"evidence":%q,"fix_class":"hook change","confidence":"high"}`, label, evidence)
	}
	for name, c := range map[string]struct {
		cands string
		added int
	}{
		"no candidate":       {"", 1},
		"named":              {cand("obsolete-rule", "OBSOLETE glob: 3 refusals"), 0},
		"about another rule": {cand("obsolete-rule", "OBSOLETE cd-chain; glob still holds"), 1},
		"inside a word":      {cand("obsolete-rule", "OBSOLETE nobareglobqual, OBSOLETE glob-x"), 1},
		"another label":      {cand("friction", "OBSOLETE glob refuses"), 1},
		"hidden, not in it":  {cand("obsolete-rule", "OBSOLETE glob, see ~/work/x"), 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTriageRig(t, "ok", `{"candidates":[`+c.cands+`]}`)
			appendFile(t, filepath.Join(r.home, ".local", "share", "claude-managed-settings", "premise-check.json"),
				`{"claude_version":"2.1.0","at":"2026-12-24T09:00:00Z","results":[{"rule":"glob","holds":false,"output":"x"},{"rule":"named-fd","holds":true,"output":"y"}]}`)
			for run := 1; run <= 2; run++ { // it comes back until the rule is fixed
				if out, code := r.triage(); code != 0 {
					t.Fatalf("exit %d: %s", code, out)
				}
				_, texts := r.rows("digest")
				added := 0
				for _, s := range texts {
					if strings.HasPrefix(s, "obsolete-rule: ") && strings.Contains(s, "glob") && strings.Contains(s, "added by code") {
						added++
					}
					if strings.Contains(s, "named-fd") {
						t.Errorf("a rule that holds was added: %q", s)
					}
				}
				if added != c.added*run {
					t.Errorf("run %d: %d added rows, want %d: %q", run, added, c.added*run, texts)
				}
			}
		})
	}
}

func TestTriageSchemaEnums(t *testing.T) {
	var s struct {
		Properties struct {
			Candidates struct {
				Items struct {
					Properties map[string]struct{ Enum []string }
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(triageSchema), &s); err != nil {
		t.Fatal(err)
	}
	p := s.Properties.Candidates.Items.Properties
	if got := p["label"].Enum; !slices.Equal(got, []string{"obsolete-rule", "false-positive", "recurring-violation", "friction", "other"}) {
		t.Errorf("label %q", got)
	}
	if got := p["confidence"].Enum; !slices.Equal(got, []string{"high", "medium", "low"}) {
		t.Errorf("confidence %q", got)
	}
	if got := p["fix_class"].Enum; got != nil {
		t.Errorf("fix_class is free text, got %q", got)
	}
	for _, l := range p["label"].Enum {
		if !strings.Contains(triageMD, l) {
			t.Errorf("triage.md lacks the label %s", l)
		}
	}
}
