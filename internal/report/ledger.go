package report

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

// Entry is one line of a run ledger: a Bash command a session or its subagents ran, and whether it succeeded.
type Entry struct {
	TS          time.Time `json:"ts"`
	Agent       string    `json:"agent"`
	OK          bool      `json:"ok"`
	Exit        *int      `json:"exit,omitempty"`
	ExitUnknown bool      `json:"exit_unknown,omitempty"` // exit code could not be determined: never proves a check
	Cmd         string    `json:"cmd"`
	ID          string    `json:"id,omitempty"`   // tool_use_id: the failure and the completion events of one call share it
	BG          bool      `json:"bg,omitempty"`   // ran in the background: its exit code was not known when the event fired
	Tree        string    `json:"tree,omitempty"` // root of the checkout the shell's cwd was in; empty in old rows
	// Transcript is the session transcript of a bg row, where Claude Code records the call's end (ledger_bg.go).
	Transcript string `json:"transcript,omitempty"`
	bgWhy      string // why a bg row proves nothing: set by resolveBackground
}

// idTail is how much of the file end AppendLedger searches for a row with the same id. A call's two events
// arrive together, so a twin further back is not expected; if there is one it is appended (readers tolerate duplicates).
const idTail = 16 << 10

// AppendLedger adds one line with a single O_APPEND write, so concurrent agents do not interleave.
// A row whose non-empty id is already in the last idTail bytes is skipped: one Bash call, one row.
func AppendLedger(path string, e Entry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if e.ID != "" {
		lockLedger(f) // check and append are one step; closing f releases it
		if st, err := f.Stat(); err == nil {
			tail := make([]byte, min(st.Size(), idTail))
			n, _ := f.ReadAt(tail, st.Size()-int64(len(tail)))
			// The marshalled id carries its closing quote, so "toolu_A" does not match "toolu_AB"; a command
			// cannot fake it, its quotes are escaped.
			id, _ := json.Marshal(e.ID)
			if bytes.Contains(tail[:n], append([]byte(`"id":`), id...)) {
				return f.Close()
			}
		}
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// ledgerLockTries is a variable so a test of the lock itself does not depend on how fast the machine is.
var ledgerLockTries = 5

// lockLedger takes an exclusive lock on the open ledger without ever blocking: the post-tool hook must not wait
// for another process (take.go's lockFile does). Still busy after about 5 ms: append unlocked, readers tolerate duplicates.
func lockLedger(f *os.File) {
	for range ledgerLockTries {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return // locked, or this file cannot be locked at all
		}
		time.Sleep(time.Millisecond)
	}
}

// loadLedgers reads every readable ledger file; found says whether at least one was. Broken lines are skipped.
func loadLedgers(paths []string) (entries []Entry, found bool) {
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		found = true
		for _, line := range bytes.Split(data, []byte("\n")) {
			var e Entry
			if json.Unmarshal(line, &e) == nil && e.Cmd != "" {
				entries = append(entries, e)
			}
		}
	}
	return entries, found
}

// segment is one command of a shell line, normalised; piped marks a segment that has an unquoted "|" and or marks "||".
// group numbers the ;/newline-separated parts of the line: only the last group decides the exit code.
type segment struct {
	text   string
	piped  bool
	or     bool
	group  int
	stages []string // the pipeline stages, normalised
}

var (
	assignRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	redirectRe = regexp.MustCompile(`^(\d*|&)>>?(.*)$`)
)

// splitSegments splits a shell command on &&, ; and newlines outside quotes. Heredoc bodies are skipped and a
// trailing backslash joins lines.
func splitSegments(cmd string) []segment {
	var segs []segment
	var cur strings.Builder // current stage
	var stages, pending []string
	group, arith := 0, 0
	orChain := false
	flush := func(next bool) {
		stages = append(stages, cur.String())
		cur.Reset()
		var norm []string
		for _, s := range stages {
			if n := normalise(s); n != "" {
				norm = append(norm, n)
			}
		}
		if len(norm) > 0 {
			segs = append(segs, segment{text: normalise(strings.Join(stages, "|")), piped: len(stages) > 1, or: orChain, group: group, stages: norm})
			if next {
				group++
			}
		}
		stages = nil
		orChain = false
	}
	var quote rune
	rs := []rune(cmd)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' && i+1 < len(rs) {
				cur.WriteRune(c)
				i++
				c = rs[i]
			} else if c == quote {
				quote = 0
			}
		case c == '\\' && i+1 < len(rs):
			if rs[i+1] == '\n' {
				cur.WriteRune(' ')
				i++
				continue
			}
			cur.WriteRune(c)
			i++
			c = rs[i]
		case c == '\'' || c == '"':
			quote = c
		case c == '$' && i+2 < len(rs) && rs[i+1] == '(' && rs[i+2] == '(':
			cur.WriteString("$((")
			i += 2
			arith++
			continue
		case arith > 0 && c == ')' && i+1 < len(rs) && rs[i+1] == ')':
			cur.WriteString("))")
			i++
			arith--
			continue
		case arith == 0 && c == '<' && i+1 < len(rs) && rs[i+1] == '<':
			if w := heredocWord(rs[i+2:]); w != "" {
				pending = append(pending, w)
			}
			cur.WriteString("<<") // both characters, so the second is not read as a start
			i++
			continue
		case c == ';' || c == '\n' || (c == '&' && i+1 < len(rs) && rs[i+1] == '&'):
			if c == '&' {
				i++
				flush(false)
				continue
			}
			flush(true)
			if c == '\n' {
				for _, d := range pending { // skip the heredoc bodies
					for i+1 < len(rs) {
						k := i + 1
						for k < len(rs) && rs[k] != '\n' {
							k++
						}
						line := strings.TrimSpace(string(rs[i+1 : k]))
						i = k
						if line == d {
							break
						}
					}
				}
				pending = nil
			}
			continue
		case c == '|':
			orChain = orChain || i+1 < len(rs) && rs[i+1] == '|'
			stages = append(stages, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteRune(c)
	}
	flush(false)
	return segs
}

// heredocWord reads the delimiter after "<<": optional "-" and blanks, then WORD, 'WORD' or "WORD". Anything else
// (a here-string "<<<x", a shift "1<<2") is not a heredoc and yields "".
func heredocWord(rs []rune) string {
	j := 0
	if j < len(rs) && rs[j] == '-' {
		j++
	}
	for j < len(rs) && (rs[j] == ' ' || rs[j] == '\t') {
		j++
	}
	if j < len(rs) && (rs[j] == '\'' || rs[j] == '"' || rs[j] == '\\') {
		j++
	}
	start := j
	for j < len(rs) && (rs[j] == '_' || rs[j] >= 'a' && rs[j] <= 'z' || rs[j] >= 'A' && rs[j] <= 'Z' || j > start && rs[j] >= '0' && rs[j] <= '9') {
		j++
	}
	return string(rs[start:j])
}

// normalise splits one command into words (quotes stay inside their word), drops leading VAR=value words and
// redirections, and joins the rest with single spaces.
func normalise(s string) string {
	words := shellWords(s)
	var out []string
	for i := 0; i < len(words); i++ {
		w := words[i]
		if len(out) == 0 && assignRe.MatchString(w) {
			continue
		}
		if m := redirectRe.FindStringSubmatch(w); m != nil {
			if m[2] == "" {
				i++ // the target is the next word
			}
			continue
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	var quote rune
	in := false
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' && i+1 < len(rs) {
				cur.WriteRune(c)
				i++
				c = rs[i]
			} else if c == quote {
				quote = 0
			}
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if in {
				words = append(words, cur.String())
				cur.Reset()
				in = false
			}
			continue
		case c == '\\' && i+1 < len(rs):
			cur.WriteRune(c)
			i++
			c = rs[i]
		case c == '\'' || c == '"':
			quote = c
		}
		in = true
		cur.WriteRune(c)
	}
	if in {
		words = append(words, cur.String())
	}
	return words
}

// proof says what the ledger shows about one check command.
type proof struct {
	passedAt                       time.Time // newest passing run as its own command
	failed, piped, hidden, chained bool
	unknown                        bool   // ran with an unknown exit code
	bg                             bool   // ran only in the background
	bgWhy                          string // why the newest such run proves nothing
	lastFailed                     bool   // failed after its newest pass
	lastUnknown                    bool   // newest deciding run had an unknown exit code
	otherTree                      string // a tree other than the checked one where the check ran (set only when nothing counted)
	failedExit                     *int   // exit of the newest deciding failure; nil means no exit was recorded
	closest                        string // closest normalised command recorded in the checked tree
	wrapper                        string // a row of the checked tree whose directory wrapper hid the check from it (set only when nothing counted)
	compound                       string // a row of the checked tree holding the push alias beside other commands (set only when nothing counted)
}

// TreeRoot is the root of the checkout (main or worktree) that holds dir: the nearest ancestor with a .git entry,
// symlinks resolved so that /var and /private/var compare equal. "" when dir is not inside a checkout.
// No subprocess. ponytail: the tree is the shell's cwd, so `go test -C <other>` or `(cd <other> && go test)` is
// recorded under the cwd's tree; binding by the tree the command really touched is not attempted.
func TreeRoot(dir string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			if r, err := filepath.EvalSymlinks(d); err == nil {
				return r
			}
			return d
		}
		if filepath.Dir(d) == d {
			return ""
		}
	}
}

// sameTree: a row without a tree (old binary, or outside a checkout) is about every tree, as before.
func sameTree(rowTree, tree string) bool {
	if rowTree == "" || tree == "" || rowTree == tree {
		return true
	}
	r, err := filepath.EvalSymlinks(rowTree)
	return err == nil && r == tree
}

// runPassed compares the recorded exit with the brief's expectation. Successful rows of older ledgers have no exit
// field, so OK remains their proof only for the default expectation of zero. An ExitUnknown row never passes.
func runPassed(e Entry, expected int) bool {
	if e.ExitUnknown {
		return false
	}
	if e.Exit != nil {
		return *e.Exit == expected
	}
	return expected == 0 && e.OK
}

// hookUnwrap returns the command inside the block-cd hook's wrapper "(\n" + cmd + "\n)", one level, or cmd as
// it is. Only that exact form is trusted: a one-line "(cd x && cmd)" written by an agent is judged as before.
// The outer "(" can only close early through a ")" in the inner text, as in "(\nexit 0) || (\ngo test\n)", whose
// unwrapped lines would credit a command that never ran; so no ")" is allowed inside, nor "#", "<<", "$'" or "`",
// which can hide one from the line splitter. Such a row stays hidden, as on Base.
// Known limit: the post-tool hook cuts a recorded command at 4000 bytes, so a wrapped command longer than about
// 3996 bytes loses its "\n)" and stays a hidden, unproven run.
func hookUnwrap(cmd string) string {
	if len(cmd) < 4 || !strings.HasPrefix(cmd, "(\n") || !strings.HasSuffix(cmd, "\n)") {
		return cmd
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(cmd, "(\n"), "\n)")
	for _, s := range []string{")", "#", "<<", "$'", "`"} {
		if strings.Contains(inner, s) {
			return cmd
		}
	}
	return inner
}

// proofOf looks for the check among the ledger's commands. A non-empty alias is a command that counts as the check
// when a row holds it alone (one segment, no pipe): pushAlias. Rows from another tree are evaluated against tree and
// count only when a directory wrapper names an absolute directory resolving into tree; otherwise a row from another
// tree is neither proof nor failure. A passing entry with expected exit 0 proves only the && segments of its
// LAST ;/newline group: an earlier group's exit code is hidden by what follows it. A non-zero expectation instead
// requires the whole line, because no other segment of a chain can be credited with the line's exit code.
func proofOf(entries []Entry, check, tree string, expected int, waiveTree bool, alias string) proof {
	want := normalise(check)
	wantTokens := shellWords(want)
	var p proof
	failedIDs := map[string]bool{}  // a failing line cancels every passing line of the same call, wherever it sits
	unknownIDs := map[string]bool{} // an unknown-exit line cancels every passing line of the same call
	var other, wrapper string
	var wrapperTS time.Time // the newest row whose directory wrapper hid the check
	var compound string     // the newest row of the checked tree holding the push alias beside other commands
	var compoundTS time.Time
	for _, e := range entries {
		if e.ID == "" {
			continue
		}
		if e.ExitUnknown {
			unknownIDs[e.ID] = true
		} else if !runPassed(e, expected) && !(e.BG && e.OK && e.Exit == nil) {
			failedIDs[e.ID] = true
		}
	}
	type newestKind int
	const (
		newestNone newestKind = iota
		newestPassed
		newestFailed
		newestUnknown
	)
	var newestAt time.Time // newest run that decides: a failure, an unknown-exit run, or a pass as its own command; ties go to the later line
	newest := newestNone
	decide := func(e Entry, kind newestKind) {
		if !e.TS.Before(newestAt) {
			newestAt, newest = e.TS, kind
			if kind == newestFailed {
				p.failedExit = e.Exit
				if p.failedExit == nil && e.OK {
					p.failedExit = new(int)
				}
			}
		}
	}
	var bestClosest string
	bestPrefix := 0
	var bestTS time.Time
	considerClosest := func(cand string, ts time.Time) {
		if cand == "" || cand == want || strings.HasPrefix(cand, "(") {
			return
		}
		if plen := commonPrefixLen(wantTokens, shellWords(cand)); plen > 0 {
			if plen > bestPrefix || (plen == bestPrefix && !ts.Before(bestTS)) {
				bestClosest, bestPrefix, bestTS = cand, plen, ts
			}
		}
	}
	for _, e := range entries {
		failedCall := e.ID != "" && failedIDs[e.ID]
		unknownCall := e.ID != "" && unknownIDs[e.ID]
		passed := runPassed(e, expected) && !failedCall && !unknownCall
		segs := splitSegments(hookUnwrap(e.Cmd))
		evals := evalSegments(segs, e.Tree, tree, waiveTree)
		last := -1
		if len(segs) > 0 {
			last = segs[len(segs)-1].group
		}
		for i, s := range segs {
			ev := evals[i].asWritten(want)
			if !ev.inTree {
				if bare := bareCommand(s.text); !s.piped && sameTree(e.Tree, tree) && (bare == want || isAlias(bare, alias)) && !e.TS.Before(wrapperTS) {
					wrapper, wrapperTS = hookUnwrap(e.Cmd), e.TS
				}
				continue
			}
			if alias != "" && expected == 0 && isAlias(ev.cmd, alias) {
				if aloneAfterDirChanges(segs, i) {
					ev.cmd = want
				} else if !s.piped && !e.TS.Before(compoundTS) {
					compound, compoundTS = hookUnwrap(e.Cmd), e.TS
				}
			}
			switch {
			case expected != 0 && s.or:
				for _, st := range s.stages {
					p.chained = p.chained || st == want
				}
			case s.piped:
				matched := false
				for _, st := range s.stages {
					if st == want || (alias != "" && expected == 0 && isAlias(bareCommand(st), alias)) {
						matched = true
					}
				}
				p.piped = p.piped || matched
				if !matched && len(s.stages) > 0 {
					considerClosest(s.stages[0], e.TS)
				}
			case ev.cmd != want:
				considerClosest(ev.cmd, e.TS)
			case expected != 0 && (len(segs) != 1 || s.text != want):
				p.chained = true
			case e.ExitUnknown || (unknownCall && !failedCall):
				p.unknown = true
				decide(e, newestUnknown)
			case e.BG && e.OK && e.Exit == nil && !failedCall:
				p.bg = true // no completion with exit 0 for it in its transcript (resolveBackground)
				p.bgWhy = e.bgWhy
			case !passed:
				p.failed = true
				decide(e, newestFailed)
			case e.BG:
				p.bg = true
			case s.group != last:
				p.hidden = true
			default:
				decide(e, newestPassed)
				if e.TS.After(p.passedAt) {
					p.passedAt = e.TS
				}
			}
		}
		if !sameTree(e.Tree, tree) {
			evalsOther := evalSegments(segs, e.Tree, e.Tree, false)
			for i := range segs {
				if ev, eo := evals[i].asWritten(want), evalsOther[i].asWritten(want); !ev.inTree && eo.inTree && eo.cmd == want {
					other = e.Tree
				}
			}
		}
	}
	// The newest run decides: a pass at or before the newest failure or unknown-exit run proves nothing.
	switch newest {
	case newestFailed:
		p.lastFailed = !p.passedAt.IsZero()
		p.passedAt = time.Time{}
	case newestUnknown:
		p.lastUnknown = !p.passedAt.IsZero() || p.failed
		p.passedAt = time.Time{}
	}
	if p.passedAt.IsZero() {
		p.otherTree = other
		p.closest = bestClosest
		p.wrapper = wrapper
		p.compound = compound
	}
	return p
}

const (
	onlyFailed   = "ran only and failed; fix the cause and run it again as its own command"
	mustFailHint = "; a check that must fail is written in the brief as `<command>` exits 1" // behind the first onlyFailed of a report
)

// proofProblem is the problem line for check number i when the ledger holds no passing run of it.
func proofProblem(pr proof, i int, check string, expected int) string {
	var why string
	noExactRun := false
	switch {
	case pr.lastUnknown && expected != 0:
		why = fmt.Sprintf("its last run had an unknown exit code (expected %d); run it again as its own command", expected)
	case pr.lastUnknown:
		why = "its last run had an unknown exit code; run it again as its own command"
	case pr.lastFailed && expected != 0 && pr.failedExit != nil:
		why = fmt.Sprintf("its last run exited %d, expected %d; run it again after fixing", *pr.failedExit, expected)
	case pr.lastFailed && expected != 0:
		why = fmt.Sprintf("its last run had no recorded exit code, expected %d; run it again after fixing", expected)
	case pr.lastFailed:
		why = "its last run failed; run it again after fixing"
	case pr.failed && expected != 0 && pr.failedExit != nil:
		why = fmt.Sprintf("ran only and exited %d, expected %d; run it again as its own command", *pr.failedExit, expected)
	case pr.failed && expected != 0:
		why = fmt.Sprintf("ran only without a recorded exit code, expected %d; run it again as its own command", expected)
	case pr.failed:
		why = onlyFailed
	case pr.unknown && expected != 0:
		why = fmt.Sprintf("ran, but its exit code is unknown (expected %d); run it again as its own command", expected)
	case pr.unknown:
		why = "ran, but its exit code is unknown; run it again as its own command"
	case pr.chained:
		why = "ran only inside a chain, which hides which command set the exit code; run it as its own command"
	case pr.bg:
		why = "ran in the background; run it in the foreground"
		if pr.bgWhy != "" {
			why += " (no completion with exit 0 recorded: " + pr.bgWhy + ")"
		}
	case pr.hidden:
		why = "ran, but a later command in the same call hides its exit code; run it as its own command"
	case pr.piped:
		why = "ran only inside a pipe, which hides the exit code; run the check as its own command without a pipe"
	case pr.compound != "":
		why = compoundNote(pr.compound) // no closest hint: the closest is this push itself, whose diff is only the placeholder
	case pr.otherTree != "" && pr.closest != "" && sameCommand(check, pr.closest):
		why = "ran in this tree with different arguments (as written only in another tree, " + pr.otherTree + "); run it as written in the tree you are checking"
		noExactRun = true
	case pr.otherTree != "":
		why = "ran only in another tree, " + pr.otherTree + "; run it in the tree you are checking"
		noExactRun = true
	case pr.closest != "" && sameCommand(check, pr.closest):
		why = "ran in this tree with different arguments; run it as written after your last change"
		if pr.wrapper != "" {
			why += "; also" + strings.TrimPrefix(wrapperNote(pr.wrapper), " (recorded only")
			why = strings.TrimSuffix(why, ")")
		}
		noExactRun = true
	default:
		why = "never ran in the recorded session; run it as its own command after your last change"
		if pr.wrapper != "" {
			why = "never ran in this tree as a counted run" + wrapperNote(pr.wrapper) + "; run it as its own command in the tree you are checking"
		}
		noExactRun = true
	}
	if noExactRun && pr.closest != "" {
		if diff := tokenDiff(shellWords(normalise(check)), shellWords(pr.closest)); diff != "" {
			why += fmt.Sprintf("; closest recorded: %q %s", singleLineToken(pr.closest), diff)
		}
	}
	return fmt.Sprintf("done_when[%d] %q: %s", i, check, why)
}

// sameCommand: got shares the check's program and, when the check has one, its first argument (go test, git push):
// only then does got differ by arguments rather than be another command.
func sameCommand(check, got string) bool {
	want := shellWords(normalise(check))
	return commonPrefixLen(want, shellWords(got)) >= min(2, len(want))
}

// pushAlias: a check that is exactly "git push -u origin" (or --set-upstream) is also satisfied by
// "git push -u origin <branch>" (or --set-upstream) naming the checked tree's current branch, run alone; "" for every
// other check. The HEAD form is not accepted. The alias is returned in the -u form; proofOf accepts both. One
// trailing <...> placeholder left from a brief template ("git push -u origin <your task branch>") is the same check;
// no other placeholder is a wildcard.
var pushPlaceholderRe = regexp.MustCompile(` <[^<>]+>$`)

// isPushCheck: the check is "git push -u origin" (or --set-upstream), with or without one trailing placeholder.
func isPushCheck(check string) bool {
	want := pushPlaceholderRe.ReplaceAllString(normalise(check), "")
	return want == "git push -u origin" || want == "git push --set-upstream origin"
}

func pushAlias(check, tree string) string {
	if !isPushCheck(check) || tree == "" {
		return ""
	}
	branch, err := repo.GitOut("-C", tree, "branch", "--show-current")
	if branch = strings.TrimSpace(branch); err != nil || branch == "" {
		return ""
	}
	return normalise("git push -u origin " + branch)
}

// isAlias: cmd is the push alias in its -u or --set-upstream form, the branch word read as the shell reads it.
func isAlias(cmd, alias string) bool {
	if alias == "" {
		return false
	}
	c := unquoteBranch(cmd)
	return c == alias || c == strings.Replace(alias, " -u ", " --set-upstream ", 1)
}

// aloneAfterDirChanges: segment i is the row's last and every segment before it is a cd or pushd, none piped or
// after ||: the push alone, or behind the directory wrappers evalSegments judges ((cd <dir> && ...), cd <dir> && ...).
func aloneAfterDirChanges(segs []segment, i int) bool {
	if i != len(segs)-1 {
		return false
	}
	for j, s := range segs {
		if s.piped || s.or {
			return false
		}
		if j == i {
			break
		}
		dir, ok := parseSubshellCD(s.text)
		if !ok {
			dir, ok = parseDirChange(s.text)
		}
		if !ok || dir == "" {
			return false
		}
	}
	return true
}

// unquoteBranch: cmd with its last word unquoted as the shell reads a branch word; only pushAlias comparisons use it.
func unquoteBranch(cmd string) string {
	words := shellWords(cmd)
	if n := len(words); n > 0 {
		words[n-1] = shellUnquote(words[n-1])
	}
	return strings.Join(words, " ")
}

// shellUnquote reads one word as the shell does: '...' literal, "..." with \ before $ ` " \, a bare \ escaping the next rune.
func shellUnquote(w string) string {
	var b strings.Builder
	var q rune
	rs := []rune(w)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case q == '\'':
			if c == '\'' {
				q = 0
			} else {
				b.WriteRune(c)
			}
		case q == '"':
			if c == '"' {
				q = 0
			} else if c == '\\' && i+1 < len(rs) && strings.ContainsRune("$`\"\\", rs[i+1]) {
				i++
				b.WriteRune(rs[i])
			} else {
				b.WriteRune(c)
			}
		case c == '\'' || c == '"':
			q = c
		case c == '\\' && i+1 < len(rs):
			i++
			b.WriteRune(rs[i])
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

func anyPiped(segs []segment) bool {
	for _, s := range segs {
		if s.piped {
			return true
		}
	}
	return false
}
