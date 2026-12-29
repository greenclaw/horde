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
	"strings"

	"github.com/greenclaw/horde/internal/repo"
)

const reportUsage = `usage: horde report new <task>
       horde report put <task> [file]   (report from stdin or file)
       horde report check <task> [--accept]   (--accept: the lead's acceptance of the executor's claim)`

var (
	stringArrays = []string{"decisions_made", "deviations", "shared_file_requests", "residual_risk", "lessons"}
	NonAlnumRe   = regexp.MustCompile(`[^a-z0-9]+`)
	sanitizeRe   = regexp.MustCompile(`[^A-Za-z0-9_-]`)
)

func Sanitize(id string) string { return sanitizeRe.ReplaceAllString(id, "_") }

// ModeRe reads the brief's Mode line.
var ModeRe = regexp.MustCompile(`(?m)^Mode:[ \t]*(.*?)[ \t\r]*$`)

// BaseBranchRe is the branch of the header form "Base: <branch> @ <sha>"; "Base:" in a title or prose does not match.
var BaseBranchRe = regexp.MustCompile(`Base:[ \t]*([^ \t\r\n@]*)[ \t]*@[ \t]*[0-9a-f]{7,40}\b`)

var BaseRe = regexp.MustCompile(`Base:[^\n]*?@\s*([0-9a-f]{7,40})\b`)

type BriefInfo struct {
	Base           string // the sha in the header's "Base: <branch> @ <sha>", or ""
	Methodology    string
	HasStageOwners bool
	HasDoneWhen    bool
	unpicked       []string // keys of Run config and Stage owners that still offer the template's alternatives (unpickedKey)
}

func ParseBrief(path string) (BriefInfo, error) {
	var b BriefInfo
	data, err := os.ReadFile(path)
	if err != nil {
		return b, err
	}
	section := ""
	header, _, _ := strings.Cut(string(data), "\n## ")
	if m := BaseRe.FindStringSubmatch(header); m != nil {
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
		if value, ok := strings.CutPrefix(line, "Methodology:"); ok && section == "Run config" {
			b.Methodology = strings.TrimSpace(value)
		}
	}
	return b, nil
}

// spanOrCommentRe is a backtick span, or an HTML comment up to its end or the end of the line.
var spanOrCommentRe = regexp.MustCompile("`[^`]*`|<!--.*?(?:-->|$)")

// DoneBullet is the text of a "- " line of the brief's Done-when section without its HTML comments; ok is false for any
// other line and for a bullet that is only a comment. A "<!--" inside a backtick span is part of the command. Every reader
// of these bullets takes them from here (briefSmoke and briefRuns in internal/gate).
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
	}
	return ""
}

// NoneRe matches a value that starts with the word none.
var NoneRe = regexp.MustCompile(`^none(?:$|[\s\p{P}])`)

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

type skeleton struct {
	TaskID             string   `json:"task_id"`
	Status             string   `json:"status"`
	Summary            string   `json:"summary"`
	DecisionsMade      []string `json:"decisions_made"`
	Deviations         []string `json:"deviations"`
	SharedFileRequests []string `json:"shared_file_requests"`
	ResidualRisk       []string `json:"residual_risk"`
	Lessons            []string `json:"lessons"`
}

func reportNew(task string) (string, error) {
	dir, err := ResolveTask(task)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dir, "brief.md")); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "report.json")
	if _, err := os.Lstat(path); err == nil {
		return "", fmt.Errorf("%s exists; refusing to overwrite", path)
	}
	s := skeleton{TaskID: filepath.Base(dir), DecisionsMade: []string{}, Deviations: []string{}, SharedFileRequests: []string{},
		ResidualRisk: []string{}, Lessons: []string{}}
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
	task, accept := "", false
	for _, a := range args[1:] {
		if a == "--accept" {
			accept = true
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
	problems := ReportProblems(dir)
	if accept { // the lead: also a stop check recorded for exactly this report, and a tree that has not moved since
		sc, ap := AcceptCheck(dir)
		if len(ap) == 0 {
			ap = movedSince(dir, sc, stderr)
		}
		problems = append(problems, ap...)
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

// FirstLine is the first line of s without the space around it.
func FirstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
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

// ReportProblems is what keeps the task's report.json from being a valid report. Unknown fields are ignored: a report from
// before 2026-12-25 still has stages, done_when and changed_files.
func ReportProblems(dir string) []string {
	path := filepath.Join(dir, "report.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return []string{fmt.Sprintf(`report.json: not found at %s; run "horde report new %s" for the skeleton`, path, repo.ShellWord(dir))}
	} else if err != nil {
		return []string{"report.json: " + err.Error()}
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return []string{"report.json: not valid JSON: " + err.Error()}
	}
	r, ok := v.(map[string]any)
	if !ok {
		return []string{fmt.Sprintf(`report.json: expected an object, got %s; remove %s, then run "horde report new %s" for the skeleton`, typeName(v), path, repo.ShellWord(dir))}
	}
	if skel, typeErr := checkSkeleton(r); typeErr != "" {
		return []string{typeErr}
	} else if skel { // the untouched skeleton: one line, not one per empty field
		return []string{fmt.Sprintf("report.json is the unfilled skeleton: fill it (status, summary), then run horde report check %s; %s", repo.ShellWord(dir), fillHint())}
	}
	p := schemaProblems(r)
	if id, ok := r["task_id"].(string); ok && id != filepath.Base(dir) {
		p = append(p, fmt.Sprintf("task_id: %q is not the task directory name %q", id, filepath.Base(dir)))
	}
	return p
}
