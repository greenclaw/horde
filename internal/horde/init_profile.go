package horde

// What horde init derives for a new profile.md that deriveLines does not hold itself: the repository facts it reads
// and the terminal questions.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"horde/internal/repo"
)

// todoLineRe finds a profile line whose value still starts with TODO.
var todoLineRe = regexp.MustCompile("(?m)^[A-Za-z][^:\n]*: TODO")

// derivedFor is the derived line for a template line whose key is d.key or starts with d.key and a space.
func derivedFor(line string, lines []derived) (derived, bool) {
	if !profileKeyRe.MatchString(line) {
		return derived{}, false
	}
	key := line[:strings.IndexByte(line, ':')]
	for _, d := range lines {
		if key == d.key || strings.HasPrefix(key, d.key+" ") {
			return d, true
		}
	}
	return derived{}, false
}

// safeProfileText says whether text read from disk may go into a profile value, comment or prompt: valid UTF-8 with no
// control character, C1 included (a newline would start a profile line of its own, U+009B starts a terminal
// sequence), and no HTML comment delimiter.
func safeProfileText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return !strings.Contains(s, "<!--") && !strings.Contains(s, "-->")
}

// safeName says whether a name read from disk may go into a profile value, comment or prompt: safeProfileText with
// none of the list separator and glob characters , * ? [ \ (a list item must name only itself; filepath.Match reads
// a backslash as an escape).
func safeName(s string) bool {
	return safeProfileText(s) && !strings.ContainsAny(s, ",*?[\\")
}

// gitZ runs a NUL-separated git listing in root and returns its entries; nil when git cannot.
func gitZ(root string, args ...string) ([]string, error) {
	out, err := repo.GitOut(append([]string{"-C", root}, args...)...)
	if err != nil {
		return nil, err
	}
	var entries []string
	for _, e := range strings.Split(out, "\x00") {
		if e != "" {
			entries = append(entries, e)
		}
	}
	return entries, nil
}

// trackedFiles lists the repository's tracked paths, raw; nil when git cannot.
func trackedFiles(root string) []string {
	files, _ := gitZ(root, "ls-files", "-z")
	return files
}

// migrationDirs are the distinct directories named migrations or alembic on tracked paths, in path order.
// Each path component up to and including that directory must pass safeName; an unsafe component below it does not
// hide the directory.
func migrationDirs(tracked []string) []string {
	var dirs []string
	seen := map[string]bool{}
	for _, p := range tracked {
		parts := strings.Split(p, "/")
		for i := 0; i < len(parts)-1; i++ {
			if !safeName(parts[i]) {
				break
			}
			if parts[i] != "migrations" && parts[i] != "alembic" {
				continue
			}
			if d := strings.Join(parts[:i+1], "/"); !seen[d] {
				seen[d] = true
				dirs = append(dirs, d)
			}
			break
		}
	}
	return dirs
}

// shipCandidates are the executable regular files matching .claude/scripts/ship* or scripts/ship*, which a person
// may name as the ship command (never the derived value: a ship command is a full invocation); hasOrigin says whether
// the repository has an origin remote.
func shipCandidates(root string) (candidates []string, hasOrigin bool) {
	_, err := repo.GitOut("-C", root, "remote", "get-url", "origin")
	hasOrigin = err == nil
	for _, pattern := range []string{".claude/scripts/ship*", "scripts/ship*"} {
		matches, _ := filepath.Glob(filepath.Join(root, pattern))
		sort.Strings(matches)
		for _, m := range matches {
			rel, _ := filepath.Rel(root, m)
			slash := filepath.ToSlash(rel)
			if st, err := os.Stat(m); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 && safeName(slash) {
				candidates = append(candidates, slash)
			}
		}
	}
	return candidates, hasOrigin
}

// docsLike says whether a top-level entry goes to Open dirs: docs, .horde, .planning, .claude, and *.md and LICENSE*
// only when they are regular files; every other entry is code (fail closed).
func docsLike(name string, isFile bool) bool {
	switch name {
	case "docs", ".horde", ".planning", ".claude":
		return true
	}
	return isFile && (strings.HasSuffix(name, ".md") || strings.HasPrefix(name, "LICENSE"))
}

// topLevelSplit splits the tracked top-level entries into Code dirs and Open dirs, the entry type from git ls-tree
// (only a regular-file blob is a file); before the first commit it takes the entries on disk minus .git and what git
// ignores (node_modules, .venv), the type from lstat. A name safeName refuses is left out, so horde beck's coverage
// check names it. .horde is always open and first.
func topLevelSplit(root string) (code, open []string) {
	type entry struct {
		name   string
		isFile bool
	}
	var entries []entry
	if tree, err := gitZ(root, "ls-tree", "-z", "HEAD"); err == nil {
		for _, e := range tree {
			meta, name, _ := strings.Cut(e, "\t")
			mode, _, _ := strings.Cut(meta, " ")
			entries = append(entries, entry{name, mode == "100644" || mode == "100755"})
		}
	} else if paths, err := gitZ(root, "ls-files", "-z", "-co", "--exclude-standard", "--directory"); err == nil {
		seen := map[string]bool{}
		for _, p := range paths {
			n, _, _ := strings.Cut(p, "/")
			if n == "" || seen[n] {
				continue
			}
			seen[n] = true
			st, err := os.Lstat(filepath.Join(root, n))
			entries = append(entries, entry{n, err == nil && st.Mode().IsRegular()})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	}
	open = []string{".horde"}
	for _, e := range entries {
		switch {
		case !safeName(e.name) || e.name == ".horde":
		case docsLike(e.name, e.isFile):
			open = append(open, e.name)
		default:
			code = append(code, e.name)
		}
	}
	return code, open
}

// listValue joins names for a profile list so that it never starts with TODO, which every reader takes as unfilled:
// names starting with TODO go last, and a list of nothing else gets its first name in backticks (profileList trims
// them).
func listValue(names []string) string {
	var head, todo []string
	for _, n := range names {
		if strings.HasPrefix(n, "TODO") {
			todo = append(todo, n)
		} else {
			head = append(head, n)
		}
	}
	if len(head) == 0 && len(todo) > 0 {
		todo[0] = "`" + todo[0] + "`"
	}
	return strings.Join(append(head, todo...), ", ")
}

// reviewerStandard is the first of .claude/*guide*.md and CLAUDE.md in root, else none.
func reviewerStandard(root string) string {
	matches, _ := filepath.Glob(filepath.Join(root, ".claude", "*guide*.md"))
	sort.Strings(matches)
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && st.Mode().IsRegular() && safeName(filepath.Base(m)) {
			return ".claude/" + filepath.Base(m)
		}
	}
	if repo.FileExists(filepath.Join(root, "CLAUDE.md")) {
		return "CLAUDE.md"
	}
	return "none"
}

// isTerminal says whether f is a terminal: a character device other than the null device, which is one too.
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	if err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err == nil && !os.SameFile(st, null)
}

// askProfile asks for each derived line in the template's order, showing the default and its reason: an empty answer
// confirms it, any text replaces it. At the end of in (Ctrl-D) a typed partial line still counts; every line not
// answered stays unconfirmed and keeps its derived marker.
func askProfile(in io.Reader, out io.Writer, tmpl string, lines []derived) []derived {
	r := bufio.NewReader(in)
	eof := false
	var answers []derived
	for _, line := range strings.Split(tmpl, "\n") {
		d, ok := derivedFor(line, lines)
		if !ok {
			continue
		}
		if !eof {
			fmt.Fprintf(out, "%s [%s] (%s): ", d.key, d.value, d.why)
			text, err := r.ReadString('\n')
			eof = err != nil
			if eof {
				fmt.Fprintln(out)
			}
			text = strings.TrimSpace(text)
			d.confirmed = !eof || text != ""
			if text != "" {
				d.value, d.why = text, "set at init"
			}
		}
		answers = append(answers, d)
	}
	return answers
}

// ciCheck is the Lint or Tests command derived from one GitHub Actions job, or the omitted-step note when every run
// step of that job had to be left out.
type ciCheck struct {
	cmd, why, omitted string
}

type ciStep struct {
	index             int
	name, run         string
	hasRun, multiLine bool
	hasCond           bool
	workDir, shell    string
}

type ciJob struct {
	file, id, name string
	workDir, shell string
	steps          []ciStep
}

// deriveCIChecks reads .github/workflows/*.yml and *.yaml (ci.yml/ci.yaml first, then by name) and derives Tests and
// Lint from the matching job's run: commands joined with &&, naming any omitted run: steps in the derived reason.
func deriveCIChecks(repoRoot string) (tests, lint ciCheck) {
	wfDir := filepath.Join(repoRoot, ".github", "workflows")
	entries, err := os.ReadDir(wfDir)
	if err != nil {
		return ciCheck{}, ciCheck{}
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		lower := strings.ToLower(name)
		if e.IsDir() || (!strings.HasSuffix(lower, ".yml") && !strings.HasSuffix(lower, ".yaml")) || !safeProfileText(name) {
			continue
		}
		if st, err := os.Lstat(filepath.Join(wfDir, name)); err == nil && st.Mode().IsRegular() && st.Size() <= 1<<20 {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		ciI := strings.EqualFold(names[i], "ci.yml") || strings.EqualFold(names[i], "ci.yaml")
		ciJ := strings.EqualFold(names[j], "ci.yml") || strings.EqualFold(names[j], "ci.yaml")
		if ciI != ciJ {
			return ciI
		}
		return names[i] < names[j]
	})
	bestTest, bestLint := 99, 99
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(wfDir, name))
		if err != nil {
			continue
		}
		for _, job := range parseCIJobs(".github/workflows/"+name, string(data)) {
			if !safeProfileText(job.id) {
				continue
			}
			res := formatCIJob(job)
			if res.cmd == "" && res.omitted == "" {
				continue
			}
			if tier := ciJobTier(job, "test"); tier >= 0 && tier < bestTest {
				bestTest, tests = tier, res
			}
			if tier := ciJobTier(job, "lint"); tier >= 0 && tier < bestLint {
				bestLint, lint = tier, res
			}
		}
	}
	return tests, lint
}

// ciJobTier ranks how well job matches role ("test" or "lint"): 0 exact id, 1 id token, 2 name token, -1 no match.
func ciJobTier(job ciJob, role string) int {
	id := strings.ToLower(strings.TrimSpace(job.id))
	if (role == "lint" && id == "lint") || (role == "test" && (id == "test" || id == "tests")) {
		return 0
	}
	match := func(s string) (hit, any bool) {
		isTest, isLint := false, false
		for _, tok := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			switch {
			case strings.HasPrefix(tok, "lint"):
				isLint = true
			case strings.HasPrefix(tok, "test"), tok == "pytest", tok == "unittest", tok == "unittests", tok == "vitest", tok == "jest":
				isTest = true
			}
		}
		return (role == "test" && isTest) || (role == "lint" && isLint && !isTest), isTest || isLint
	}
	if hit, any := match(id); any {
		if hit {
			return 1
		}
		return -1
	}
	if hit, _ := match(job.name); hit {
		return 2
	}
	return -1
}

func isPosixShell(sh string) bool {
	fields := strings.Fields(sh)
	if len(fields) == 0 {
		return true
	}
	b := filepath.Base(fields[0])
	return b == "sh" || b == "bash" || b == "zsh"
}

// hasShellComment reports whether cmd has an unquoted '#' comment, which would comment out commands joined with &&.
func hasShellComment(cmd string) bool {
	var quote byte
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case quote != 0:
			if quote == '"' && c == '\\' && i+1 < len(cmd) {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '\\' && i+1 < len(cmd):
			i++
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || cmd[i-1] == ' ' || cmd[i-1] == '\t'):
			return true
		}
	}
	return false
}

func formatCIJob(job ciJob) ciCheck {
	var included, omitted []string
	for _, s := range job.steps {
		if !s.hasRun {
			continue
		}
		label := fmt.Sprintf("step %d", s.index)
		if s.name != "" && safeProfileText(s.name) {
			label = s.name
		}
		if s.multiLine {
			omitted = append(omitted, label+" (multi-line)")
			continue
		}
		cmd := strings.TrimSpace(s.run)
		if cmd == "" {
			continue
		}
		workDir, sh := s.workDir, s.shell
		if workDir == "" {
			workDir = job.workDir
		}
		if sh == "" {
			sh = job.shell
		}
		switch {
		case !safeProfileText(cmd):
			omitted = append(omitted, label+" (unsafe)")
		case hasShellComment(cmd):
			omitted = append(omitted, label+" (comment)")
		case strings.Contains(cmd, "${{"):
			omitted = append(omitted, label+" (CI expression)")
		case workDir != "" && workDir != "." && workDir != "./":
			omitted = append(omitted, label+" (working-directory)")
		case sh != "" && !isPosixShell(sh):
			omitted = append(omitted, label+" (shell)")
		case s.hasCond:
			omitted = append(omitted, label+" (conditional)")
		case strings.HasPrefix(cmd, "TODO") || strings.EqualFold(cmd, "none"):
			omitted = append(omitted, label+" (placeholder)")
		default:
			included = append(included, cmd)
		}
	}
	if len(included) == 0 {
		if len(omitted) == 0 {
			return ciCheck{}
		}
		return ciCheck{omitted: fmt.Sprintf("%s job %s omitted: %s", job.file, job.id, strings.Join(omitted, ", "))}
	}
	why := fmt.Sprintf("%s job %s", job.file, job.id)
	if len(omitted) > 0 {
		why += "; omitted: " + strings.Join(omitted, ", ")
	}
	return ciCheck{cmd: strings.Join(included, " && "), why: why}
}

// parseCIJobs extracts top-level jobs and their steps from a GitHub Actions workflow YAML file using stdlib only.
func parseCIJobs(relPath, content string) []ciJob {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var jobs []ciJob
	section, jobSub := 0, 0 // section: 0 none, 1 wf defaults, 2 jobs; jobSub: 0 none, 1 defaults, 2 steps
	wfWorkDir, wfShell := "", ""
	wfDefRun, jobDefRun := -1, -1
	jobIndent, fieldIndent, stepDash, stepKey := -1, -1, -1, -1

	readDefaults := func(k, rest string, indent int, i *int, runIndent *int, workDir, shell *string) {
		if *runIndent >= 0 && indent > *runIndent {
			if v, multi := readYAMLFieldValue(lines, i, indent, rest); !multi {
				if k == "working-directory" {
					*workDir = v
				} else if k == "shell" {
					*shell = v
				}
			}
		} else if k == "run" && yamlTrimComment(rest) == "" {
			*runIndent = indent
		} else {
			*runIndent = -1
		}
	}
	applyStep := func(step *ciStep, k, rest string, indent int, i *int) {
		switch k {
		case "name", "run", "if", "working-directory", "shell":
		default:
			if _, _, ok := parseBlockIndicator(rest); ok {
				readYAMLFieldValue(lines, i, indent, rest)
			}
			return
		}
		val, multi := readYAMLFieldValue(lines, i, indent, rest)
		switch k {
		case "name":
			if !multi {
				step.name = val
			}
		case "run":
			step.hasRun, step.run, step.multiLine = true, val, multi
		case "if":
			step.hasCond = step.hasCond || val != "" || multi
		case "working-directory":
			if !multi {
				step.workDir = val
			}
		case "shell":
			if !multi {
				step.shell = val
			}
		}
	}

	for i := 0; i < len(lines); i++ {
		line := strings.TrimSuffix(lines[i], "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent, ok := spaceIndent(line)
		if !ok {
			continue
		}
		if indent == 0 {
			section, jobSub, wfDefRun, jobDefRun = 0, 0, -1, -1
			jobIndent, fieldIndent, stepDash, stepKey = -1, -1, -1, -1
			if k, rest, ok := yamlKeyValue(trimmed); ok && yamlTrimComment(rest) == "" {
				if k == "jobs" {
					section = 2
				} else if k == "defaults" {
					section = 1
				}
			}
			continue
		}
		if section == 1 {
			if k, rest, ok := yamlKeyValue(trimmed); ok {
				readDefaults(k, rest, indent, &i, &wfDefRun, &wfWorkDir, &wfShell)
			}
			continue
		}
		if section != 2 {
			continue
		}
		if jobIndent < 0 {
			jobIndent = indent
		}
		if indent < jobIndent {
			section = 0
			continue
		}
		if indent == jobIndent {
			if k, _, ok := yamlKeyValue(trimmed); ok && trimmed != "-" && !strings.HasPrefix(trimmed, "- ") {
				jobs = append(jobs, ciJob{file: relPath, id: k})
				fieldIndent, jobSub, jobDefRun, stepDash, stepKey = -1, 0, -1, -1, -1
			}
			continue
		}
		if len(jobs) == 0 {
			continue
		}
		cur := &jobs[len(jobs)-1]
		if fieldIndent < 0 {
			fieldIndent = indent
		}
		isDash := trimmed == "-" || strings.HasPrefix(trimmed, "- ")
		if indent == fieldIndent && !(jobSub == 2 && isDash) {
			jobSub, jobDefRun, stepDash, stepKey = 0, -1, -1, -1
			if k, rest, ok := yamlKeyValue(trimmed); ok {
				switch {
				case k == "name":
					if v, multi := readYAMLFieldValue(lines, &i, indent, rest); !multi {
						cur.name = v
					}
				case k == "steps" && yamlTrimComment(rest) == "":
					jobSub = 2
				case k == "defaults" && yamlTrimComment(rest) == "":
					jobSub = 1
				default:
					if _, _, isBlock := parseBlockIndicator(rest); isBlock {
						readYAMLFieldValue(lines, &i, indent, rest)
					}
				}
			}
			continue
		}
		if jobSub == 1 {
			if k, rest, ok := yamlKeyValue(trimmed); ok {
				readDefaults(k, rest, indent, &i, &jobDefRun, &cur.workDir, &cur.shell)
			}
			continue
		}
		if jobSub != 2 {
			continue
		}
		if stepDash < 0 && isDash {
			stepDash = indent
		}
		if indent == stepDash && isDash {
			cur.steps = append(cur.steps, ciStep{index: len(cur.steps) + 1})
			stepKey = -1
			after := strings.TrimPrefix(trimmed, "-")
			if lt := strings.TrimLeft(after, " "); lt != "" && !strings.HasPrefix(lt, "#") {
				stepKey = indent + 1 + len(after) - len(lt)
				if k, rest, ok := yamlKeyValue(lt); ok {
					applyStep(&cur.steps[len(cur.steps)-1], k, rest, stepKey, &i)
				}
			}
			continue
		}
		if len(cur.steps) > 0 && stepDash >= 0 && indent > stepDash {
			if stepKey < 0 {
				stepKey = indent
			}
			if indent == stepKey {
				if k, rest, ok := yamlKeyValue(trimmed); ok {
					applyStep(&cur.steps[len(cur.steps)-1], k, rest, stepKey, &i)
				}
			}
		}
	}
	for i := range jobs {
		if jobs[i].workDir == "" {
			jobs[i].workDir = wfWorkDir
		}
		if jobs[i].shell == "" {
			jobs[i].shell = wfShell
		}
	}
	return jobs
}

func spaceIndent(line string) (int, bool) {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return n, n == len(line) || line[n] != '\t'
}

func yamlKeyValue(s string) (key, rest string, ok bool) {
	if s == "" {
		return "", "", false
	}
	if s[0] == '\'' || s[0] == '"' {
		q := s[0]
		for i := 1; i < len(s); i++ {
			if q == '"' && s[i] == '\\' && i+1 < len(s) {
				i++
			} else if q == '\'' && s[i] == '\'' && i+1 < len(s) && s[i+1] == '\'' {
				i++
			} else if s[i] == q {
				if i+1 < len(s) && s[i+1] == ':' && (i+2 == len(s) || s[i+2] == ' ' || s[i+2] == '\t') {
					val, _, _ := yamlUnquoteScalar(s[:i+1])
					return val, s[i+2:], true
				}
				return "", "", false
			}
		}
		return "", "", false
	}
	for i := 0; i < len(s); i++ {
		if s[i] == ':' && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t') {
			return strings.TrimSpace(s[:i]), s[i+1:], true
		}
	}
	return "", "", false
}

func yamlTrimComment(s string) string {
	s = strings.TrimSpace(s)
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i])
		}
	}
	return s
}

func parseBlockIndicator(s string) (style byte, explicitIndent int, ok bool) {
	s = yamlTrimComment(s)
	if len(s) == 0 || (s[0] != '|' && s[0] != '>') {
		return 0, 0, false
	}
	for _, c := range s[1:] {
		if c >= '1' && c <= '9' && explicitIndent == 0 {
			explicitIndent = int(c - '0')
		} else if c != '-' && c != '+' {
			return 0, 0, false
		}
	}
	return s[0], explicitIndent, true
}

func readYAMLFieldValue(lines []string, idx *int, keyIndent int, rest string) (val string, multiLine bool) {
	if style, exp, ok := parseBlockIndicator(rest); ok {
		return readYAMLBlock(lines, idx, keyIndent, style, exp)
	}
	trimmed := strings.TrimSpace(rest)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		var extra []string
		for *idx+1 < len(lines) {
			next := strings.TrimSuffix(lines[*idx+1], "\r")
			nt := strings.TrimSpace(next)
			if nt == "" {
				break
			}
			if ni, ok := spaceIndent(next); !ok || ni <= keyIndent {
				break
			}
			*idx++
			if !strings.HasPrefix(nt, "#") {
				extra = append(extra, yamlTrimComment(nt))
			}
		}
		if len(extra) == 1 {
			v, m, _ := yamlUnquoteScalar(extra[0])
			return v, m
		}
		return "", len(extra) > 1
	}
	if trimmed[0] == '\'' || trimmed[0] == '"' {
		v, m, closed := yamlUnquoteScalar(trimmed)
		if closed {
			return v, m
		}
		for *idx+1 < len(lines) {
			next := strings.TrimSuffix(lines[*idx+1], "\r")
			if strings.TrimSpace(next) != "" {
				if ni, ok := spaceIndent(next); !ok || ni <= keyIndent {
					break
				}
			}
			*idx++
		}
		return "", true
	}
	val = yamlTrimComment(trimmed)
	for *idx+1 < len(lines) {
		next := strings.TrimSuffix(lines[*idx+1], "\r")
		nt := strings.TrimSpace(next)
		if nt == "" || strings.HasPrefix(nt, "#") {
			break
		}
		if ni, ok := spaceIndent(next); !ok || ni <= keyIndent {
			break
		}
		*idx++
		multiLine = true
	}
	return val, multiLine
}

func readYAMLBlock(lines []string, idx *int, keyIndent int, style byte, explicitIndent int) (string, bool) {
	var raw []string
	contentIndent := -1
	if explicitIndent > 0 {
		contentIndent = keyIndent + explicitIndent
	}
	for *idx+1 < len(lines) {
		next := strings.TrimSuffix(lines[*idx+1], "\r")
		if strings.TrimSpace(next) == "" {
			raw = append(raw, "")
			*idx++
			continue
		}
		if ni, ok := spaceIndent(next); !ok || ni <= keyIndent {
			break
		} else if contentIndent < 0 {
			contentIndent = ni
		}
		raw = append(raw, next)
		*idx++
	}
	for len(raw) > 0 && raw[0] == "" {
		raw = raw[1:]
	}
	for len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}
	if len(raw) == 0 {
		return "", false
	}
	var nonComment []string
	canFold := style == '>'
	for _, l := range raw {
		if l == "" {
			canFold = false
			continue
		}
		if len(l) < contentIndent {
			return "", true
		}
		s := l[contentIndent:]
		t := strings.TrimSpace(s)
		if s[0] == ' ' || s[0] == '\t' || strings.HasPrefix(t, "#") {
			canFold = false
		}
		if t != "" && !strings.HasPrefix(t, "#") {
			nonComment = append(nonComment, t)
		}
	}
	if canFold && len(nonComment) > 0 {
		return strings.Join(nonComment, " "), false
	}
	if len(nonComment) == 1 {
		return nonComment[0], false
	}
	return "", len(nonComment) > 1
}

func yamlUnquoteScalar(s string) (val string, multiLine bool, closed bool) {
	if len(s) == 0 {
		return "", false, true
	}
	trailingOK := func(tail string) bool {
		t := strings.TrimSpace(tail)
		return t == "" || t[0] == '#'
	}
	if s[0] == '\'' {
		var sb strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					sb.WriteByte('\'')
					i++
					continue
				}
				if !trailingOK(s[i+1:]) {
					return "", true, true
				}
				return sb.String(), false, true
			}
			sb.WriteByte(s[i])
		}
		return "", true, false
	}
	if s[0] == '"' {
		var sb strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
				switch s[i] {
				case '"', '\\', '/':
					sb.WriteByte(s[i])
				case 'n', 'r':
					multiLine = true
					sb.WriteByte('\n')
				case 't':
					sb.WriteByte('\t')
				case '0':
					sb.WriteByte(0)
				case 'x', 'u', 'U':
					w := map[byte]int{'x': 2, 'u': 4, 'U': 8}[s[i]]
					if i+w < len(s) {
						if r, err := strconv.ParseInt(s[i+1:i+1+w], 16, 32); err == nil {
							sb.WriteRune(rune(r))
							multiLine = multiLine || r == '\n' || r == '\r'
							i += w
							continue
						}
					}
					sb.WriteByte(s[i])
				default:
					sb.WriteByte(s[i])
				}
				continue
			}
			if s[i] == '"' {
				if !trailingOK(s[i+1:]) {
					return "", true, true
				}
				return sb.String(), multiLine, true
			}
			sb.WriteByte(s[i])
		}
		return "", true, false
	}
	return yamlTrimComment(s), false, true
}
