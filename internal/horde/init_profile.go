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

	"github.com/greenclaw/horde/internal/repo"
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
// control character (C1 included: a newline would start a profile line of its own, U+009B starts a terminal sequence),
// no Unicode format/bidi control character (Cf, such as U+202E/U+2066 that reorders text visually), and no HTML
// comment delimiter.
func safeProfileText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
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
			if d := strings.Join(parts[:i+1], "/"); !seen[d] && safeName(d) {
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

// topLevelOpen is the per-entry rule of horde init and of horde dispatcher's classification: ok false for a name
// safeName refuses or one with leading or trailing blanks or backticks (never classified); open for docs, *.md and LICENSE* when they are regular files, and, except for the
// dispatcher (narrow), .horde, .planning and .claude; every other entry is code (fail closed). The dispatcher's rule is
// narrow because a dispatcher can create and commit a top-level name after its start and must never open a directory:
// docs opens there only as a directory, never as a symlink or submodule a dispatcher could point at code.
func topLevelOpen(name string, isFile, isDir, narrow bool) (open, ok bool) {
	// a name profileList would read back trimmed (blanks, backticks) never settles in a list: refused like an unsafe one
	if !safeName(name) || strings.Trim(strings.TrimSpace(name), "`") != name {
		return false, false
	}
	switch name {
	case "docs":
		return !narrow || isDir, true
	case ".horde", ".planning", ".claude":
		if !narrow {
			return true, true
		}
	}
	return isFile && (strings.HasSuffix(name, ".md") || strings.HasPrefix(name, "LICENSE")), true
}

// isFileMode says whether a git mode is a regular-file blob (a symlink, 120000, or a submodule, 160000, is not).
func isFileMode(mode string) bool {
	return mode == "100644" || mode == "100755"
}

// topLevelSplit splits the tracked top-level entries into Code dirs and Open dirs, the entry type from git ls-tree
// (only a regular-file blob is a file); before the first commit it takes the entries on disk minus .git and what git
// ignores (node_modules, .venv), the type from lstat. A name safeName refuses is left out, so horde beck's coverage
// check names it. .horde is always open and first.
func topLevelSplit(root string) (code, open []string) {
	type entry struct {
		name          string
		isFile, isDir bool
	}
	var entries []entry
	if tree, err := gitZ(root, "ls-tree", "-z", "HEAD"); err == nil {
		for _, e := range tree {
			meta, name, _ := strings.Cut(e, "\t")
			mode, _, _ := strings.Cut(meta, " ")
			entries = append(entries, entry{name, isFileMode(mode), mode == "040000"})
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
			entries = append(entries, entry{n, err == nil && st.Mode().IsRegular(), err == nil && st.IsDir()})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	}
	open = []string{".horde"}
	for _, e := range entries {
		switch isOpen, ok := topLevelOpen(e.name, e.isFile, e.isDir, false); {
		case !ok || e.name == ".horde":
		case isOpen:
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
	index                          int
	name, run                      string
	hasRun, multiLine              bool
	hasCond, hasEnv, continueOnErr bool
	workDir, shell                 string
	unread                         bool // in a YAML form this reader does not know
}

type ciJob struct {
	file, id, name                 string
	workDir, shell                 string
	hasCond, continueOnErr, winRun bool
	hasEnv                         bool // variables of the job, the workflow, a container or $GITHUB_ENV
	unread                         bool // the job, its steps or its defaults are in a YAML form this reader does not know
	steps                          []ciStep
}

// workflowsDir returns <repoRoot>/.github/workflows when both .github and .github/workflows are real directories
// (neither is a symlink).
func workflowsDir(repoRoot string) (string, bool) {
	gh := filepath.Join(repoRoot, ".github")
	if st, err := os.Lstat(gh); err != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return "", false
	}
	wf := filepath.Join(gh, "workflows")
	if st, err := os.Lstat(wf); err != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return "", false
	}
	return wf, true
}

// deriveCIChecks reads .github/workflows/*.yml and *.yaml (regular files <= 1 MiB, no symlinks; ci.yml/ci.yaml first,
// then by name) and derives Tests and Lint from the matching job's run: commands joined with &&, naming any omitted run:
// steps in the derived reason.
func deriveCIChecks(repoRoot string) (tests, lint ciCheck) {
	wfDir, ok := workflowsDir(repoRoot)
	if !ok {
		return ciCheck{}, ciCheck{}
	}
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
	var unreadFiles []string
	better := func(tier int, res ciCheck, bestTier int, best ciCheck) bool {
		if tier < 0 {
			return false
		}
		if tier != bestTier {
			return tier < bestTier
		}
		return best.cmd == "" && res.cmd != ""
	}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(wfDir, name))
		if err != nil {
			continue
		}
		jobs, unread := parseCIJobs(".github/workflows/"+name, string(data))
		if unread {
			unreadFiles = append(unreadFiles, ".github/workflows/"+name+" omitted: jobs (unread YAML)")
		}
		for _, job := range jobs {
			if !safeProfileText(job.id) {
				continue
			}
			res := formatCIJob(job)
			if res.cmd == "" && res.omitted == "" {
				continue
			}
			if tier := ciJobTier(job, "test"); better(tier, res, bestTest, tests) {
				bestTest, tests = tier, res
			}
			if tier := ciJobTier(job, "lint"); better(tier, res, bestLint, lint) {
				bestLint, lint = tier, res
			}
		}
	}
	if len(unreadFiles) > 0 { // either check may be among jobs whose ids are not known
		note := strings.Join(unreadFiles, "; ")
		for _, c := range []*ciCheck{&tests, &lint} {
			switch {
			case c.cmd != "":
				c.why += "; " + note
			case c.omitted != "":
				c.omitted += "; " + note
			default:
				c.omitted = note
			}
		}
	}
	return tests, lint
}

// ciJobTier ranks how well job matches role ("test" or "lint"): 0 exact id, 1 id token, 2 name token, -1 no match
// (jobs naming publish, deploy, release or upload are excluded).
func ciJobTier(job ciJob, role string) int {
	id := strings.ToLower(strings.TrimSpace(job.id))
	if (role == "lint" && id == "lint") || (role == "test" && (id == "test" || id == "tests")) {
		return 0
	}
	match := func(s string) (hit, any bool) {
		isTest, isLint := false, false
		for _, tok := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			switch tok {
			case "publish", "deploy", "release", "upload":
				return false, true
			case "lint", "lints", "linter", "linting":
				isLint = true
			case "test", "tests", "testing", "pytest", "unittest", "unittests", "vitest", "jest":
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

var shellAssignWordRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// shellStepIssue reports why a single-line run command cannot safely be joined with && across steps:
// "comment" for an unquoted '#' comment, "unclosed" for a quote, parenthesis, ${, backtick or trailing backslash that
// would reach into the next command, "ANSI-C quote" for $'...', "compound shell" for top-level ';', '||' or
// background '&', or "shell state" for a top-level shell-state builtin (cd, pushd, popd, export, unset, source, ., set, shopt,
// exit, exec, eval, trap, return) or bare variable assignment that would leak into or short-circuit following steps.
func shellStepIssue(cmd string) string {
	if substCommentRe.MatchString(cmd) {
		return "comment"
	}
	var quote byte
	depth, backticks, substs, braces := 0, 0, 0, 0 // substs: parentheses open since a $( within double quotes
	var words []string
	var cur strings.Builder
	inWord := false
	flushWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	checkSegment := func() bool {
		flushWord()
		if len(words) == 0 {
			return false
		}
		i := 0
		for i < len(words) && shellAssignWordRe.MatchString(words[i]) {
			i++
		}
		if i == len(words) {
			words = nil
			return true // bare VAR=val sets shell state
		}
		for i < len(words) && (words[i] == "builtin" || words[i] == "command") {
			i++
			for i < len(words) && strings.HasPrefix(words[i], "-") {
				i++
			}
		}
		bad := false
		if i < len(words) {
			switch words[i] {
			case "cd", "pushd", "popd", "export", "unset", "source", ".", "set", "shopt", "exit", "exec", "eval", "trap", "return":
				bad = true
			}
		}
		words = nil
		return bad
	}
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if c == '`' && quote != '\'' {
			backticks++
		}
		if c == '{' && quote != '\'' && i > 0 && cmd[i-1] == '$' {
			braces++
		} else if c == '}' && quote != '\'' && braces > 0 {
			braces--
		}
		if quote == '"' && c == '(' && (substs > 0 || cmd[i-1] == '$') {
			substs++
		} else if quote == '"' && c == ')' && substs > 0 {
			substs--
		}
		if quote != 0 {
			if quote == '"' && c == '\\' && i+1 < len(cmd) {
				i++
				if depth == 0 {
					cur.WriteByte(cmd[i])
					inWord = true
				}
				continue
			}
			if c == quote {
				quote = 0
			} else if depth == 0 {
				cur.WriteByte(c)
				inWord = true
			}
			continue
		}
		if c == '\\' {
			if i+1 == len(cmd) {
				return "unclosed"
			}
			i++
			if depth == 0 {
				cur.WriteByte(cmd[i])
				inWord = true
			}
			continue
		}
		if c == '\'' && i > 0 && cmd[i-1] == '$' {
			return "ANSI-C quote"
		}
		if c == '\'' || c == '"' {
			quote = c
			if depth == 0 {
				inWord = true
			}
			continue
		}
		if c == '#' && !inWord {
			return "comment"
		}
		if c == '(' {
			depth++
			continue
		}
		if c == ')' {
			if depth == 0 {
				return "unclosed"
			}
			depth--
			continue
		}
		if depth > 0 {
			continue
		}
		switch c {
		case ' ', '\t':
			flushWord()
		case ';':
			return "compound shell"
		case '&':
			if i+1 < len(cmd) && cmd[i+1] == '&' {
				if checkSegment() {
					return "shell state"
				}
				i++
				continue
			}
			prevRedir := i > 0 && (cmd[i-1] == '>' || cmd[i-1] == '<')
			nextRedir := i+1 < len(cmd) && cmd[i+1] == '>'
			if !prevRedir && !nextRedir {
				return "compound shell"
			}
			cur.WriteByte(c)
			inWord = true
		case '|':
			if i+1 < len(cmd) && cmd[i+1] == '|' {
				return "compound shell"
			}
			if checkSegment() {
				return "shell state"
			}
		case '{':
			if !inWord {
				continue
			}
			cur.WriteByte(c)
			inWord = true
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if quote != 0 || depth > 0 || substs > 0 || braces > 0 || backticks%2 != 0 {
		return "unclosed"
	}
	if checkSegment() {
		return "shell state"
	}
	return ""
}

var (
	// substCommentRe finds a '#' comment inside parentheses, which hides the closing one also within double quotes.
	substCommentRe = regexp.MustCompile(`\([^)]*[\s(]#`)
	ciVariableRe   = regexp.MustCompile(`\b(GITHUB|RUNNER)_[A-Z]`) // also without $: $((GITHUB_X+1)), printenv GITHUB_X
	// shellDashCRe finds a shell called with -c, also after other options and within grouped flags (-ce, -lc).
	shellDashCRe = regexp.MustCompile(`(?:^|[\s/(])(?:(?:ba|da|k|z)?sh|su(?:\s+\w+)?)\s+(?:[-+]\S+\s+(?:[^\s-]\S*\s+)?)*-\w*c`)
)

// readsVariable says whether cmd holds an unescaped '$' outside single quotes, or any '$' at all when a nested shell
// (sh -c '...') reads the text again.
func readsVariable(cmd string) bool {
	if shellDashCRe.MatchString(cmd) {
		return strings.Contains(cmd, "$")
	}
	var quote byte
	for i := 0; i < len(cmd); i++ {
		switch c := cmd[i]; {
		case quote == '\'':
			if c == quote {
				quote = 0
			}
		case c == '\\':
			i++
		case c == '$':
			return true
		case c == quote:
			quote = 0
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		}
	}
	return false
}

func isTruthyOrExpr(v string) bool {
	v = strings.TrimSpace(v)
	return strings.EqualFold(v, "true") || strings.Contains(v, "${{")
}

// formatCIJob collects a job's usable single-line run: commands joined with && and names every omitted run: step
// (job or step conditional `if:`, `continue-on-error`, multi-line, unsafe text, CI expression, step `env:`,
// `working-directory`, non-POSIX `shell:` or Windows default shell, placeholder, a variable only CI sets, YAML this
// reader does not know, or shellStepIssue).
func formatCIJob(job ciJob) ciCheck {
	if job.unread {
		return ciCheck{omitted: fmt.Sprintf("%s job %s omitted: every step (unread YAML)", job.file, job.id)}
	}
	var included, omitted []string
	for _, s := range job.steps {
		if !s.hasRun && !s.unread {
			continue
		}
		label := fmt.Sprintf("step %d", s.index)
		if s.name != "" && safeProfileText(s.name) {
			label = s.name
		}
		if s.unread {
			omitted = append(omitted, label+" (unread YAML)")
			continue
		}
		if job.hasCond {
			omitted = append(omitted, label+" (conditional)")
			continue
		}
		if job.continueOnErr || s.continueOnErr {
			omitted = append(omitted, label+" (continue-on-error)")
			continue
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
		case strings.Contains(cmd, "${{"):
			omitted = append(omitted, label+" (CI expression)")
		case ciVariableRe.MatchString(cmd):
			omitted = append(omitted, label+" (CI variable)")
		case s.hasEnv || (job.hasEnv && readsVariable(cmd)):
			omitted = append(omitted, label+" (env)")
		case workDir != "" && workDir != "." && workDir != "./":
			omitted = append(omitted, label+" (working-directory)")
		case (sh != "" && !isPosixShell(sh)) || (sh == "" && job.winRun):
			omitted = append(omitted, label+" (shell)")
		case s.hasCond:
			omitted = append(omitted, label+" (conditional)")
		case strings.HasPrefix(cmd, "TODO") || strings.EqualFold(cmd, "none"):
			omitted = append(omitted, label+" (placeholder)")
		default:
			if issue := shellStepIssue(cmd); issue != "" {
				omitted = append(omitted, label+" ("+issue+")")
			} else {
				included = append(included, cmd)
			}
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
// It is no YAML parser: it knows block mappings and plain, quoted and block scalars. Where another form (a flow
// collection, an alias, an anchor, a tag, a merge key) could change a run: step, it marks the step or the job unread.
// unread says that the file's jobs, or some of them, are in such a form themselves, so not even their ids are known.
func parseCIJobs(relPath, content string) (jobs []ciJob, unread bool) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	section, jobSub := 0, 0 // section: 0 none, 1 wf defaults, 2 jobs; jobSub: 0 none, 1 defaults, 2 steps
	wfWorkDir, wfShell := "", ""
	wfUnread := false                                // defaults that apply to every job
	wfEnv := strings.Contains(content, "GITHUB_ENV") // a step can set variables for the later ones
	wfDefRun, jobDefRun := -1, -1
	jobIndent, fieldIndent, stepDash, stepKey := -1, -1, -1, -1

	readDefaults := func(k, rest string, indent int, i *int, runIndent *int, workDir, shell *string, unread *bool) {
		if *runIndent >= 0 && indent > *runIndent {
			v, multi := readYAMLFieldValue(lines, i, indent, rest)
			switch {
			case multi:
				*unread = true
			case k == "working-directory":
				*workDir = v
			case k == "shell":
				*shell = v
			default:
				*unread = true
			}
		} else if k == "run" && yamlEmpty(rest) {
			*runIndent = indent
		} else {
			*unread = true
		}
	}
	hasIndentedBody := func(i *int, keyIndent int, rest string) bool {
		if yamlTrimComment(rest) != "" {
			return !yamlEmpty(rest)
		}
		found := false
		for *i+1 < len(lines) {
			next := strings.TrimSuffix(lines[*i+1], "\r")
			nt := strings.TrimSpace(next)
			if nt == "" || strings.HasPrefix(nt, "#") {
				*i++
				continue
			}
			if ni, ok := spaceIndent(next); ok && ni <= keyIndent {
				break
			}
			found = true
			*i++
		}
		return found
	}
	hasWindowsRunner := func(i *int, keyIndent int, rest string) bool {
		if t := yamlTrimComment(rest); t != "" {
			v, _ := readYAMLFieldValue(lines, i, keyIndent, rest)
			return windowsRunner(t) || windowsRunner(v)
		}
		win := false
		for *i+1 < len(lines) {
			next := strings.TrimSuffix(lines[*i+1], "\r")
			nt := strings.TrimSpace(next)
			if nt == "" || strings.HasPrefix(nt, "#") {
				*i++
				continue
			}
			ni, ok := spaceIndent(next)
			if (!ok && ni <= keyIndent) || ni < keyIndent || (ni == keyIndent && !strings.HasPrefix(nt, "- ") && nt != "-") {
				break
			}
			if windowsRunner(yamlTrimComment(nt)) {
				win = true
			}
			*i++
		}
		return win
	}
	applyStep := func(step *ciStep, k, rest string, indent int, i *int) {
		switch k {
		case "env":
			if hasIndentedBody(i, indent, rest) {
				step.hasEnv = true
			}
			return
		case "name", "run", "if", "working-directory", "shell", "continue-on-error":
		case "<<":
			step.unread = true
			return
		default:
			if _, _, ok := parseBlockIndicator(rest); ok {
				readYAMLFieldValue(lines, i, indent, rest)
			}
			return
		}
		val, multi := readYAMLFieldValue(lines, i, indent, rest)
		switch k {
		case "run", "working-directory", "shell":
			step.unread = step.unread || yamlOpaque(rest) || (multi && k != "run")
		}
		switch k {
		case "name":
			if !multi {
				step.name = val
			}
		case "run":
			step.hasRun, step.run, step.multiLine = true, val, multi
		case "if":
			step.hasCond = step.hasCond || val != "" || multi
		case "continue-on-error":
			step.continueOnErr = step.continueOnErr || multi || isTruthyOrExpr(val)
		case "working-directory":
			step.workDir = val
		case "shell":
			step.shell = val
		}
	}
	readStepKey := func(step *ciStep, text string, indent int, i *int) {
		if k, rest, ok := yamlKeyValue(text); ok && !yamlOpaque(text) {
			applyStep(step, k, rest, indent, i)
		} else {
			step.unread = true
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
			if section == 2 && len(jobs) > 0 && indent <= max(fieldIndent, stepKey) {
				jobs[len(jobs)-1].unread = true
			}
			continue
		}
		if strings.Trim(yamlTrimComment(trimmed), "]}") == "" {
			continue // the end of a flow collection that began on an earlier line
		}
		if indent == 0 {
			section, jobSub, wfDefRun, jobDefRun = 0, 0, -1, -1
			jobIndent, fieldIndent, stepDash, stepKey = -1, -1, -1, -1
			switch k, rest, _ := yamlKeyValue(trimmed); {
			case k == "jobs" && yamlTrimComment(rest) == "":
				section = 2
			case (k == "jobs" && !yamlEmpty(rest)) || trimmed[0] == '{' || trimmed[0] == '*':
				unread = true
			case k == "defaults" && yamlEmpty(rest):
				section = 1
			case k == "defaults" || k == "<<":
				wfUnread = true
			case k == "env" && hasIndentedBody(&i, indent, rest):
				wfEnv = true
			}
			continue
		}
		if section == 1 {
			if k, rest, ok := yamlKeyValue(trimmed); ok {
				readDefaults(k, rest, indent, &i, &wfDefRun, &wfWorkDir, &wfShell, &wfUnread)
			} else {
				wfUnread = true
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
			if k, rest, ok := yamlKeyValue(trimmed); !ok || k == "<<" || yamlOpaque(trimmed) {
				unread = true
				fieldIndent, jobSub, jobDefRun, stepDash, stepKey = -1, 0, -1, -1, -1
			} else if trimmed != "-" && !strings.HasPrefix(trimmed, "- ") {
				jobs = append(jobs, ciJob{file: relPath, id: k, unread: !yamlEmpty(rest)})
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
		isDash := trimmed == "-" || strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "-\t")
		if indent == fieldIndent && isDash && jobSub != 2 {
			continue // a list written at the indent of its key, such as needs
		}
		if indent == fieldIndent && !isDash {
			jobSub, jobDefRun, stepDash, stepKey = 0, -1, -1, -1
			if k, rest, ok := yamlKeyValue(trimmed); ok && !yamlOpaque(trimmed) {
				switch {
				case k == "name":
					if v, multi := readYAMLFieldValue(lines, &i, indent, rest); !multi {
						cur.name = v
					}
				case k == "if":
					if v, multi := readYAMLFieldValue(lines, &i, indent, rest); v != "" || multi {
						cur.hasCond = true
					}
				case k == "continue-on-error":
					if v, multi := readYAMLFieldValue(lines, &i, indent, rest); multi || isTruthyOrExpr(v) {
						cur.continueOnErr = true
					}
				case k == "runs-on":
					if hasWindowsRunner(&i, indent, rest) {
						cur.winRun = true
					}
				case k == "steps" && yamlEmpty(rest):
					jobSub = 2
				case k == "defaults" && yamlEmpty(rest):
					jobSub = 1
				case k == "steps" || k == "defaults" || k == "<<":
					cur.unread = true
				case k == "env" || k == "container":
					if hasIndentedBody(&i, indent, rest) {
						cur.hasEnv = true
					}
				default:
					if _, _, isBlock := parseBlockIndicator(rest); isBlock {
						readYAMLFieldValue(lines, &i, indent, rest)
					}
				}
			} else {
				cur.unread = true
			}
			continue
		}
		if jobSub == 1 {
			if k, rest, ok := yamlKeyValue(trimmed); ok {
				readDefaults(k, rest, indent, &i, &jobDefRun, &cur.workDir, &cur.shell, &cur.unread)
			} else {
				cur.unread = true
			}
			continue
		}
		if jobSub != 2 {
			continue
		}
		if stepDash < 0 {
			if !isDash {
				cur.unread = true
				continue
			}
			stepDash = indent
		}
		if indent == stepDash && isDash {
			cur.steps = append(cur.steps, ciStep{index: len(cur.steps) + 1})
			stepKey = -1
			after := strings.TrimPrefix(trimmed, "-")
			if lt := strings.TrimLeft(after, " "); lt != "" && !strings.HasPrefix(lt, "#") {
				if lt[0] == '\t' { // the column of the key, and so of the step's other keys, is not known
					cur.steps[len(cur.steps)-1].unread = true
				}
				stepKey = indent + 1 + len(after) - len(lt)
				readStepKey(&cur.steps[len(cur.steps)-1], lt, stepKey, &i)
			}
			continue
		}
		if stepKey < 0 {
			stepKey = indent
		}
		if indent <= stepKey {
			readStepKey(&cur.steps[len(cur.steps)-1], trimmed, stepKey, &i)
		}
	}
	for i := range jobs {
		jobs[i].hasEnv = jobs[i].hasEnv || wfEnv
		jobs[i].unread = jobs[i].unread || (wfUnread && len(jobs[i].steps) > 0)
		if jobs[i].workDir == "" {
			jobs[i].workDir = wfWorkDir
		}
		if jobs[i].shell == "" {
			jobs[i].shell = wfShell
		}
	}
	return jobs, unread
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

// yamlOpaque says whether a value begins like a YAML form other than a plain, quoted or block scalar: a flow
// collection, an alias, an anchor, a tag, a nested list, or a character no plain scalar can begin with.
func yamlOpaque(s string) bool {
	if _, _, ok := parseBlockIndicator(s); ok {
		return false
	}
	if s = yamlTrimComment(s); s == "" {
		return false
	}
	return strings.ContainsRune("{}[]&*!|>%@`,", rune(s[0])) || strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "? ")
}

// yamlEmpty says whether the text after a key leaves the value to the next lines or states an empty one.
func yamlEmpty(rest string) bool {
	t := yamlTrimComment(rest)
	return t == "" || t == "{}" || t == "[]" || t == "~" || strings.EqualFold(t, "null")
}

// windowsRunner says whether a runs-on value names Windows, or may: an alias hides the name.
func windowsRunner(v string) bool {
	return strings.Contains(strings.ToLower(v), "windows") || strings.HasPrefix(strings.TrimLeft(v, "-[ "), "*")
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

// readYAMLFieldValue reads the scalar after a key, moving idx over its lines. multiLine means the value is not one
// line this reader can give back whole: more lines, or a form yamlOpaque names.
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
			if ni, _ := spaceIndent(next); nt != "" && ni <= keyIndent {
				break
			}
			*idx++
			if nt != "" && !strings.HasPrefix(nt, "#") {
				extra = append(extra, yamlTrimComment(nt))
			}
		}
		if len(extra) == 1 && !yamlOpaque(extra[0]) {
			v, m, _ := yamlUnquoteScalar(extra[0])
			return v, m
		}
		return "", len(extra) > 0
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
	val, multiLine = yamlTrimComment(trimmed), yamlOpaque(trimmed)
	for *idx+1 < len(lines) {
		next := strings.TrimSuffix(lines[*idx+1], "\r")
		nt := strings.TrimSpace(next)
		if ni, _ := spaceIndent(next); nt != "" && ni <= keyIndent {
			break
		}
		*idx++
		multiLine = multiLine || (nt != "" && !strings.HasPrefix(nt, "#"))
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
		if ni, _ := spaceIndent(next); ni <= keyIndent {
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
		if ni, ok := spaceIndent(l); !ok || ni < contentIndent || len(l) < contentIndent {
			return "", true
		}
		s := l[contentIndent:]
		t := strings.TrimSpace(s)
		if len(s) == 0 || s[0] == ' ' || s[0] == '\t' || strings.HasPrefix(t, "#") {
			canFold = false
		}
		if t != "" && !strings.HasPrefix(t, "#") {
			nonComment = append(nonComment, t)
		}
	}
	if style == '>' { // folded with a # or indented line, the text is not the sum of its other lines
		if !canFold {
			return "", true
		}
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
						if r, err := strconv.ParseInt(s[i+1:i+1+w], 16, 32); err == nil && utf8.ValidRune(rune(r)) {
							sb.WriteRune(rune(r))
							multiLine = multiLine || r == '\n' || r == '\r'
							i += w
							continue
						}
					}
					multiLine = true
				case ' ':
					sb.WriteByte(' ')
				default: // an escape this reader does not know: the value is not usable
					multiLine = true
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
