package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

const reportUsage = `usage: horde report new <task>
       horde report put <task> [file]   (report from stdin or file)
       horde report check <task> [--session <id>] [--ledger <file>]... [--no-ledger] [--fresh <dir>]
         (--fresh: the tree whose changes void a passed check; default the current directory)`

var (
	stringArrays = []string{"changed_files", "decisions_made", "deviations", "shared_file_requests", "residual_risk", "lessons"}
	NonAlnumRe   = regexp.MustCompile(`[^a-z0-9]+`)
	sanitizeRe   = regexp.MustCompile(`[^A-Za-z0-9_-]`)
)

// norm is the comparison form of a stage name: lower case, runs of non-alphanumerics become "_", trimmed.
func norm(s string) string {
	return strings.Trim(NonAlnumRe.ReplaceAllString(strings.ToLower(s), "_"), "_")
}

func Sanitize(id string) string { return sanitizeRe.ReplaceAllString(id, "_") }

// ModeRe reads the brief's Mode line.
var ModeRe = regexp.MustCompile(`(?m)^Mode:[ \t]*(.*?)[ \t\r]*$`)

// BaseBranchRe is the branch of the header form "Base: <branch> @ <sha>"; "Base:" in a title or prose does not match.
var BaseBranchRe = regexp.MustCompile(`Base:[ \t]*([^ \t\r\n@]*)[ \t]*@[ \t]*[0-9a-f]{7,40}\b`)

var BaseRe = regexp.MustCompile(`Base:[^\n]*?@\s*([0-9a-f]{7,40})\b`)

type BriefInfo struct {
	Base           string   // the sha in the header's "Base: <branch> @ <sha>", or ""
	stages         []string // normalised names of executor-owned stages, Fix rounds excluded
	doneWhen       []doneItem
	leadSmoke      []doneItem // checks of dropped Smoke bullets: an older report may carry the row, its expected exit holds
	Methodology    string
	HasStageOwners bool
	HasDoneWhen    bool
	unpicked       []string // keys of Run config and Stage owners that still offer the template's alternatives (unpickedKey)
}

type doneItem struct {
	Check        string `json:"check"`
	Kind         string `json:"kind"`
	Result       string `json:"result"`
	Evidence     string `json:"evidence"`
	expectedExit int
	ambiguous    bool // the bullet names several commands and one "exits N"
}

func ParseBrief(path string) (BriefInfo, error) {
	var b BriefInfo
	data, err := os.ReadFile(path)
	if err != nil {
		return b, err
	}
	section := ""
	var bullets []string
	smokeNotOurs := false // a "Live smoke:" owner line names someone other than the executor
	if m := BaseRe.FindStringSubmatch(string(data)); m != nil {
		b.Base = m[1]
	}
	for _, line := range strings.Split(string(data), "\n") {
		if h, ok := strings.CutPrefix(line, "## "); ok {
			section = strings.TrimSpace(h)
			switch section {
			case "Stage owners":
				b.HasStageOwners = true
			case "Done when":
				b.HasDoneWhen = true
			}
			continue
		}
		if section == "Run config" || section == "Stage owners" {
			if key := unpickedKey(section, line); key != "" {
				b.unpicked = append(b.unpicked, key)
			}
		}
		switch section {
		case "Run config":
			if value, ok := strings.CutPrefix(line, "Methodology:"); ok {
				b.Methodology = strings.TrimSpace(value)
			}
		case "Stage owners":
			name, owner, ok := strings.Cut(line, ":")
			n, own := norm(name), strings.HasPrefix(strings.TrimSpace(owner), "executor")
			if ok && n != "" && n != "fix_rounds" && own {
				b.stages = append(b.stages, n)
			}
			if ok && n == "live_smoke" {
				smokeNotOurs = !own
			}
		case "Done when":
			if text, ok := DoneBullet(line); ok {
				bullets = append(bullets, text)
			}
		}
	}
	for _, text := range bullets { // after the loop: the owner line may follow "Done when"
		if smokeNotOurs && smokeRe.MatchString(text) {
			b.leadSmoke = append(b.leadSmoke, bulletChecks(text)...)
			continue
		}
		b.doneWhen = append(b.doneWhen, bulletChecks(text)...)
	}
	return b, nil
}

// spanOrCommentRe is a backtick span, or an HTML comment up to its end or the end of the line.
var spanOrCommentRe = regexp.MustCompile("`[^`]*`|<!--.*?(?:-->|$)")

// DoneBullet is the text of a "- " line of the brief's Done-when section without its HTML comments; ok is false for any
// other line and for a bullet that is only a comment. A "<!--" inside a backtick span is part of the command. Every reader
// of these bullets takes them from here (ParseBrief; briefSmoke and briefRuns in internal/gate).
func DoneBullet(line string) (text string, ok bool) {
	text, ok = strings.CutPrefix(strings.TrimSpace(line), "- ")
	text = strings.TrimSpace(spanOrCommentRe.ReplaceAllStringFunc(text, func(m string) string {
		if m[0] == '`' {
			return m
		}
		return " "
	}))
	return text, ok && text != ""
}

var (
	// quotedRe is a comment, a command or a note in parentheses: its | is no alternative
	quotedRe = regexp.MustCompile("<!--.*?-->|`[^`]*`|\\([^()]*\\)")
	// choiceRe holds, per key whose template value offers alternatives, how each of them starts (templates/brief.md)
	choiceRe = map[string]*regexp.Regexp{
		"Mode":         regexp.MustCompile(`^(?:session|subagent)\b`),
		"Isolation":    regexp.MustCompile(`^(?:own|lead's)\b`),
		"Commit":       regexp.MustCompile(`^(?:own|none)\b`),
		"Budget":       regexp.MustCompile(`^(?:none\b|<)`),
		"Stage owners": regexp.MustCompile(`^(?:lead|executor|none)\b`), // every line of the section
	}
)

// unpickedKey is the key of a Run config or Stage owners line that still offers the template's alternatives, else "".
// Every side of a " | " must start as one of them: a sentence that holds a | passes. Methodology is checked by Problem;
// Model and Effort are not checked here: horde launch takes them from its flags, and an Agent call carries its own model.
func unpickedKey(section, line string) string {
	key, value, ok := strings.Cut(quotedRe.ReplaceAllString(line, ""), ":")
	key = strings.Trim(key, " \t-*")
	choice := choiceRe[key]
	if section == "Stage owners" {
		choice = choiceRe[section]
	}
	sides := strings.Split(value, " | ")
	if !ok || choice == nil || len(sides) < 2 {
		return ""
	}
	for _, side := range sides {
		if !choice.MatchString(strings.TrimSpace(side)) {
			return ""
		}
	}
	return key
}

// Problem is the first thing that keeps an executor from starting on the brief, "" when it is in order. horde launch,
// horde adopt and the pre-tool hook share it; what depends on the way of starting (Mode, Model) each checks itself.
func (b BriefInfo) Problem() string {
	switch {
	case b.Methodology == "" || strings.Contains(b.Methodology, " | "):
		return "brief Methodology must have one chosen value"
	case !b.HasStageOwners:
		return "brief has no ## Stage owners section"
	case !b.HasDoneWhen:
		return "brief has no ## Done when section"
	case len(b.unpicked) > 0:
		return "brief still offers alternatives for " + strings.Join(b.unpicked, ", ") + ": keep one value of each"
	case b.exitsProblem() != "":
		return b.exitsProblem()
	case b.Placeholder() != "":
		return fmt.Sprintf("brief Done when: command check holds a placeholder (%s): write real values, or make the line a \"- Behaviour: ...\" line", b.Placeholder())
	}
	return ""
}

// exitsProblem names the first Done-when bullet with several commands and one "exits N", or "": which command the code is
// for is unknown, and dropping the declaration would only show after the run.
func (b BriefInfo) exitsProblem() string {
	for _, d := range b.doneWhen {
		if d.ambiguous {
			return fmt.Sprintf("brief Done when: the bullet of %q names several commands and an exit code other than 0: write one command per bullet with `exits N`", d.Check)
		}
	}
	return ""
}

var (
	labelRe        = regexp.MustCompile(`^[A-Za-z][A-Za-z-]*(?: [A-Za-z-]+)?:\s+`)
	spanRe         = regexp.MustCompile("^`([^`]+)`")
	behRe          = regexp.MustCompile(`(?i)^behaviou?r:`) // a Behaviour bullet is never a command
	joinRe         = regexp.MustCompile(`^\s*(?:and|then|,|&&)\s*`)
	expectedExitRe = regexp.MustCompile(`^\s*exits\s+([0-9]+)\b`)
	spanOutcomeRe  = regexp.MustCompile("`[^`]+`(?:\\s*(?:(passes)\\b|exits\\s+([0-9]+)\\b))?") // a span, and the outcome directly behind it
	smokeRe        = regexp.MustCompile(`(?i)^smoke:\s`)
	NoneRe         = regexp.MustCompile(`^none(?:$|[\s\p{P}])`)
)

// bulletChecks turns one "Done when" bullet into checks: a bullet that starts (after an optional label such as
// "Tests:") with backtick spans yields one command check per span, joined only by and/then/comma/&&, and a span with
// && inside yields one per segment; prose after the spans, with any span in it, is ignored. A first span of one command
// with "exits N" directly behind it declares expected exit N; N other than 0 marks the bullet ambiguous (exitsProblem) when
// it stands behind several joined commands, or when a later span has "passes" or "exits N" directly behind it; so does N
// other than 0 behind any later span, whatever the first one declares. "none" yields nothing, as does a "Smoke:" bullet
// that starts with the word "none"; any other bullet is one behaviour check. report new and rule 8 both use it, through
// ParseBrief.
func bulletChecks(text string) []doneItem {
	rest := strings.TrimSpace(labelRe.ReplaceAllString(text, ""))
	if strings.TrimRight(rest, ". ") == "none" || smokeRe.MatchString(text) && NoneRe.MatchString(rest) {
		return nil
	}
	if !strings.HasPrefix(rest, "`") || behRe.MatchString(text) {
		return []doneItem{{Check: rest, Kind: "behaviour"}}
	}
	var out []doneItem
	full := rest
	for {
		m := spanRe.FindStringSubmatch(rest)
		if m == nil {
			break
		}
		span := strings.TrimSpace(m[1])
		segs := splitSegments(span)
		if len(segs) > 0 && (segs[len(segs)-1].group > 0 || anyPiped(segs)) {
			return []doneItem{{Check: full, Kind: "behaviour"}} // a pipe or ; hides the exit code: not a command check
		}
		if len(segs) > 1 {
			for _, sg := range segs {
				out = append(out, doneItem{Check: sg.text, Kind: "command"})
			}
		} else {
			out = append(out, doneItem{Check: span, Kind: "command"})
		}
		rest = rest[len(m[0]):]
		j := joinRe.FindString(rest)
		if j == "" || !strings.HasPrefix(rest[len(j):], "`") {
			break
		}
		rest = rest[len(j):]
	}
	exit := 0       // also what "exits 0" says: the default, no declaration
	second := false // a later span with an outcome of its own is a second check, any other is prose
	if m := expectedExitRe.FindStringSubmatch(rest); m != nil {
		exit, _ = strconv.Atoi(m[1])
	}
	for _, s := range spanOutcomeRe.FindAllStringSubmatch(rest, -1) {
		n, _ := strconv.Atoi(s[2])
		second = second || n != 0 || exit != 0 && s[1]+s[2] != ""
	}
	if len(out) > 1 && exit != 0 || second {
		out[0].ambiguous = true
	} else {
		out[0].expectedExit = exit
	}
	return out
}

// DoneCommands are the command checks of the brief's Done-when bullets as the ledger matches them, the push check
// (whose one trailing placeholder is allowed) left out.
func (b BriefInfo) DoneCommands() []string {
	var out []string
	for _, d := range b.doneWhen {
		if d.Kind == "command" && !isPushCheck(d.Check) {
			out = append(out, d.Check)
		}
	}
	return out
}

// placeholderRe is a template placeholder such as <scratch dir>: no space just inside either angle, so the shell
// redirections of "cmd < in > out" do not match, and no / just after <, so a closing tag such as </text> does not.
var placeholderRe = regexp.MustCompile(`<[^\s<>/](?:[^<>\n]*[^\s<>])?>`)

// Placeholder is the first placeholder in a Done-when command check, or "": the ledger never holds such a command as
// written, so the check could never pass. The push check's one trailing placeholder is allowed (isPushCheck).
func (b BriefInfo) Placeholder() string {
	for _, d := range b.doneWhen {
		if d.Kind == "command" && !isPushCheck(d.Check) {
			if p := placeholderRe.FindString(d.Check); p != "" {
				return p
			}
		}
	}
	return ""
}

// PushBranches is the literal branch word of each Done-when push check ("git push -u origin <branch>" or
// --set-upstream), read as the shell reads it; the bare check, a placeholder, HEAD and a word the shell expands
// ($ or a backtick: the ledger matches such a check only as written) name none.
func (b BriefInfo) PushBranches() []string {
	var out []string
	for _, d := range b.doneWhen {
		w := shellWords(normalise(d.Check))
		if d.Kind != "command" || isPushCheck(d.Check) || len(w) < 5 || w[0] != "git" || w[1] != "push" ||
			w[2] != "-u" && w[2] != "--set-upstream" || w[3] != "origin" {
			continue
		}
		// a "(cd <dir> && push)" segment keeps the subshell's closing paren on its last word
		w[4] = strings.TrimSuffix(w[4], ")")
		if word := shellUnquote(w[4]); word != "HEAD" && !strings.ContainsAny(w[4], "$`") && !placeholderRe.MatchString(word) {
			out = append(out, word)
		}
	}
	return out
}

// changedList reads the report's changed_files strings.
func changedList(r map[string]any) []string {
	var files []string
	arr, _ := r["changed_files"].([]any)
	for _, f := range arr {
		if s, ok := f.(string); ok {
			files = append(files, s)
		}
	}
	return files
}

// ResolveTask accepts a task directory or an id under the main checkout's .horde/tasks/.
func ResolveTask(task string) (string, error) {
	if fi, err := os.Stat(task); err == nil && fi.IsDir() {
		return filepath.Abs(task)
	}
	if filepath.IsAbs(task) || strings.ContainsRune(task, filepath.Separator) {
		return "", fmt.Errorf("no task directory %s", task)
	}
	common, err := repo.CommonDir(".")
	if err != nil {
		return "", fmt.Errorf("%s is not a directory and the main checkout was not found: %w", task, err)
	}
	dir := filepath.Join(filepath.Dir(common), ".horde", "tasks", task)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("no task directory %s", dir)
	}
	return dir, nil
}

type stageItem struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type skeleton struct {
	TaskID             string      `json:"task_id"`
	Status             string      `json:"status"`
	Summary            string      `json:"summary"`
	Stages             []stageItem `json:"stages"`
	DoneWhen           []doneItem  `json:"done_when"`
	ChangedFiles       []string    `json:"changed_files"`
	DecisionsMade      []string    `json:"decisions_made"`
	Deviations         []string    `json:"deviations"`
	SharedFileRequests []string    `json:"shared_file_requests"`
	ResidualRisk       []string    `json:"residual_risk"`
	Lessons            []string    `json:"lessons"`
}

func reportNew(task string) (string, error) {
	dir, err := ResolveTask(task)
	if err != nil {
		return "", err
	}
	b, err := ParseBrief(filepath.Join(dir, "brief.md"))
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "report.json")
	if _, err := os.Lstat(path); err == nil {
		return "", fmt.Errorf("%s exists; refusing to overwrite", path)
	}
	s := skeleton{TaskID: filepath.Base(dir), Stages: []stageItem{}, DoneWhen: b.doneWhen,
		ChangedFiles: []string{}, DecisionsMade: []string{}, Deviations: []string{}, SharedFileRequests: []string{},
		ResidualRisk: []string{}, Lessons: []string{}}
	if s.DoneWhen == nil {
		s.DoneWhen = []doneItem{}
	}
	for _, n := range b.stages {
		s.Stages = append(s.Stages, stageItem{Name: n})
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return "", err
	}
	return path, repo.WriteAtomic(path, append(data, '\n'))
}

func RunReport(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "put" {
		return runReportPut(args[1:], stdin, stdout, stderr)
	}
	if len(args) < 2 || args[0] != "new" && args[0] != "check" {
		fmt.Fprintln(stderr, reportUsage)
		return 64
	}
	if args[0] == "new" {
		if len(args) != 2 {
			fmt.Fprintln(stderr, reportUsage)
			return 64
		}
		path, err := reportNew(args[1])
		if err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		fmt.Fprintln(stdout, "created "+path)
		fmt.Fprintln(stdout, fillHint())
		return 0
	}
	var task, session, fresh string
	var ledgers []string
	noLedger, accept := false, false
	for i := 1; i < len(args); i++ {
		a := args[i]
		if a == "--no-ledger" {
			noLedger = true
		} else if a == "--accept" {
			accept = true
		} else if a == "--ledger" || a == "--session" || a == "--fresh" {
			if i++; i >= len(args) {
				fmt.Fprintln(stderr, reportUsage)
				return 64
			}
			switch a {
			case "--ledger":
				ledgers = append(ledgers, args[i])
			case "--session":
				session = args[i]
			default:
				fresh = args[i]
			}
		} else if task == "" && !strings.HasPrefix(a, "-") {
			task = a
		} else {
			fmt.Fprintln(stderr, reportUsage)
			return 64
		}
	}
	if task == "" {
		fmt.Fprintln(stderr, reportUsage)
		return 64
	}
	dir, err := ResolveTask(task)
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	ledgerDir := filepath.Join(dir, "..", "..", "ledger")
	if session != "" {
		ledgers = append(ledgers, filepath.Join(ledgerDir, Sanitize(session)+".jsonl"))
	}
	var problems []string
	if accept { // the lead: rules 1-4 and 8, plus a stop check recorded for exactly this report
		_, ap := AcceptCheck(dir, stderr, true)
		problems = append(ReportProblems(dir, nil, true, ""), ap...)
	} else {
		if len(ledgers) == 0 { // the executor's pre-check: every session's ledger
			ledgers, _ = filepath.Glob(filepath.Join(ledgerDir, "*.jsonl"))
		}
		if fresh == "" { // the tree being checked, as the stop hook uses its cwd
			if fresh, err = os.Getwd(); err != nil {
				fmt.Fprintln(stderr, "horde: current directory unknown, pass --fresh <your working tree>:", err)
				return 1
			}
		}
		problems = ReportProblems(dir, ledgers, noLedger, fresh)
	}
	if len(problems) == 0 {
		if accept {
			return acceptVerdict(dir, stdout)
		}
		fmt.Fprintln(stdout, "ok")
		return 0
	}
	fmt.Fprintln(stdout, strings.Join(problems, "\n"))
	return 1
}

func FileSum(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "a string"
	case float64:
		return "a number"
	case bool:
		return "a boolean"
	case []any:
		return "an array"
	}
	return "an object"
}

// IsSkeleton reports whether r is the unfilled report skeleton: status and summary are each absent or "".
// A non-string status or summary is a schema error, not a skeleton.
func IsSkeleton(r map[string]any) bool {
	skel, _ := checkSkeleton(r)
	return skel
}

func checkSkeleton(r map[string]any) (skel bool, typeErr string) {
	if st, _ := r["status"].(string); st != "" {
		return false, ""
	}
	if sum, _ := r["summary"].(string); sum != "" {
		return false, ""
	}
	for _, f := range [][2]string{{"status", ", one of " + strings.Join(statusValues, ", ")}, {"summary", ""}} {
		if v, ok := r[f[0]]; ok {
			if _, isString := v.(string); !isString {
				return false, fmt.Sprintf("%s: must be a string%s, got %s", f[0], f[1], typeName(v))
			}
		}
	}
	return true, ""
}

// ReportProblems applies rules 1-6.
func ReportProblems(dir string, ledgers []string, noLedger bool, fresh string) []string {
	path := filepath.Join(dir, "report.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return []string{fmt.Sprintf(`report.json: not found at %s; run "horde report new %s" for the skeleton`, path, dir)}
	} else if err != nil {
		return []string{"report.json: " + err.Error()}
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return []string{"report.json: not valid JSON: " + err.Error()}
	}
	r, ok := v.(map[string]any)
	if !ok {
		return []string{fmt.Sprintf(`report.json: expected an object, got %s; run "horde report new" for the skeleton`, typeName(v))}
	}
	if skel, typeErr := checkSkeleton(r); typeErr != "" {
		return []string{typeErr}
	} else if skel { // the untouched skeleton: one line, not one per empty field
		return []string{"report.json is the unfilled skeleton: fill it (status, summary, stages, done_when), then run horde report check; " + fillHint()}
	}
	var p []string
	add := func(format string, a ...any) { p = append(p, fmt.Sprintf(format, a...)) }
	p = append(p, schemaProblems(r)...)
	if id, ok := r["task_id"].(string); ok && id != filepath.Base(dir) {
		add("task_id: %q is not the task directory name %q", id, filepath.Base(dir))
	}
	brief, err := ParseBrief(filepath.Join(dir, "brief.md"))
	if err != nil {
		add("brief.md: %v; the stage attestation needs the brief next to the report", err)
	}
	have := map[string]string{} // normalised stage name -> status
	stages, _ := r["stages"].([]any)
	for _, s := range stages {
		if m, ok := s.(map[string]any); ok {
			name, _ := m["name"].(string)
			status, _ := m["status"].(string)
			have[norm(name)] = status
		}
	}
	for _, n := range brief.stages {
		if _, ok := have[n]; !ok {
			add("stages: missing %q (an executor-owned stage in the brief); add {\"name\": %q, \"status\": \"done\"}", n, n)
		}
	}
	dw, _ := r["done_when"].([]any)
	have8 := map[string]bool{} // normalised command checks listed with kind command
	for i, it := range dw {
		if m, ok := it.(map[string]any); ok && m["kind"] == "command" {
			c, _ := m["check"].(string)
			if segs := splitSegments(c); len(segs) > 1 || len(segs) == 1 && segs[0].piped {
				add("done_when[%d] %q: a command check must be one command, without && ; or |; split it into separate done_when items", i, c)
			}
			have8[normalise(c)] = true
		}
	}
	for _, c := range brief.doneWhen {
		if c.Kind == "command" && !have8[normalise(c.Check)] {
			add("done_when: the brief's command check %q must be listed with kind \"command\" (it is missing or has another kind); add {\"check\": %q, \"kind\": \"command\", \"result\": \"pass\"}", c.Check, c.Check)
		}
	}
	if r["status"] == "success" {
		for i, it := range dw {
			if m, ok := it.(map[string]any); ok && m["result"] != "pass" {
				add("status is success but done_when[%d] %q has result %v; fix it or set status to partial_success", i, m["check"], m["result"])
			}
		}
		for _, n := range brief.stages {
			if have[n] == "skipped" {
				add("status is success but required stage %q is skipped; do the stage or set status to partial_success", n)
			}
		}
	}
	if why := brief.exitsProblem(); why != "" {
		add("brief.md: %s", why)
	}
	expected := map[string]int{}
	for _, c := range brief.doneWhen {
		if c.Kind == "command" {
			key := normalise(c.Check)
			if previous, ok := expected[key]; ok && previous != c.expectedExit {
				add("brief.md: command %q has conflicting expected exit codes %d and %d", c.Check, previous, c.expectedExit)
			} else {
				expected[key] = c.expectedExit
			}
		}
	}
	for _, c := range brief.leadSmoke { // never a conflict: an owned check wins
		if _, ok := expected[normalise(c.Check)]; !ok {
			expected[normalise(c.Check)] = c.expectedExit
		}
	}
	return append(p, ledgerProblems(dir, dw, ledgers, noLedger, fresh, changedList(r), brief.Base, expected)...)
}

// ledgerProblems applies rules 5 and 6 to the passed command checks.
func ledgerProblems(taskDir string, dw []any, ledgers []string, noLedger bool, fresh string, changed []string, base string, expected map[string]int) []string {
	if noLedger {
		return nil
	}
	type item struct {
		i        int
		check    string
		expected int
	}
	var items []item
	for i, it := range dw {
		if m, ok := it.(map[string]any); ok && m["kind"] == "command" && m["result"] == "pass" {
			if c, ok := m["check"].(string); ok {
				items = append(items, item{i, c, expected[normalise(c)]})
			}
		}
	}
	if len(items) == 0 {
		return nil
	}
	entries, found := loadLedgers(ledgers)
	resolveBackground(entries)
	if !found {
		if len(ledgers) == 0 {
			return []string{"ledger: none found in .horde/ledger and none given; run each Done-when command as its own command in the session (or pass --session <id> or --ledger <file>)"}
		}
		return []string{fmt.Sprintf("ledger: not found at %s; the commands were never recorded, run each Done-when command as its own command in the session", strings.Join(ledgers, ", "))}
	}
	var p []string
	// The tree being checked: the freshness directory, else the checkout the command runs in.
	// An unknown tree must not silently accept every row, so a relative directory is made absolute first.
	dir := fresh
	if dir == "" {
		dir, _ = os.Getwd()
	} else if abs, err := filepath.Abs(dir); err == nil {
		dir, fresh = abs, abs
	}
	tree := TreeRoot(dir)
	waiveTree, waiveReason := treeRuleWaived(taskDir, dir, tree, changed, base)
	if tree == "" && !waiveTree {
		probs := []string{fmt.Sprintf("ledger: %q is not inside a git checkout, so the tree the checks must have run in is unknown; run horde report check from your working tree or pass --fresh <its directory>", dir)}
		if waiveReason != "" {
			probs = append(probs, "tree rule not waived: "+waiveReason)
		}
		return probs
	}
	newestFor := func(string) (time.Time, string, string) { return time.Time{}, "", "" }
	if fresh != "" {
		newestFor, p = newestPerCheck(taskDir, dir, tree, changed, base, waiveTree)
	}
	checkTree := tree
	if waiveTree {
		checkTree = ""
	}
	hinted := false
	for _, it := range items {
		pr := proofOf(entries, it.check, checkTree, it.expected, waiveTree, pushAlias(it.check, checkTree))
		switch {
		case !pr.passedAt.IsZero():
			if newest, newestName, why := newestFor(it.check); !newest.IsZero() && !pr.passedAt.After(newest) {
				p = append(p, fmt.Sprintf("done_when[%d] %q: passed at %s but %s changed at %s; run the check again after your last change%s",
					it.i, it.check, pr.passedAt.Format(time.RFC3339), newestName, newest.Format(time.RFC3339), why))
			}
		default:
			line := proofProblem(pr, it.i, it.check, it.expected)
			if !hinted && strings.HasSuffix(line, onlyFailed) {
				line, hinted = line+mustFailHint, true
			}
			p = append(p, line)
		}
	}
	if len(p) > 0 && !waiveTree && waiveReason != "" {
		p = append(p, "tree rule not waived: "+waiveReason)
	}
	return p
}
