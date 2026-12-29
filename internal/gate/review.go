package gate

// Review: `horde review` records the lead's package review of a task (a copy of the report plus one row in
// <task dir>/reviews.jsonl); `horde ship` refuses accepted work whose brief names a review that was never recorded,
// and `horde send` refuses a third fix round without the lead's decision note. The check resists a careless lead,
// not a cheating one: it proves a file was recorded, not that it was read.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const reviewUsage = "usage: horde review <task dir> <kind> <file>   (kind: reviewer, security, performance, silent-failure, dev-review-gate)"

var reviewKinds = []string{"reviewer", "security", "performance", "silent-failure", "dev-review-gate"}

var (
	specialistSplitRe = regexp.MustCompile(`[,/+&]|\band\b|\bor\b`)
	specialistOrRe    = regexp.MustCompile(`\bor\b`)
	noneOrRe          = regexp.MustCompile(`(?i)^none\s+or\b`)
	reviewOptionOrRe  = regexp.MustCompile(`(?i)(?:dev-review-gate|fresh reviewer|acceptance by reading)\)?\s+or\s+(?:lead\b|none\b|dev-review-gate\b|fresh reviewer\b|acceptance by reading\b)|\)\s+or\s+(?:lead\b|none\b|dev-review-gate\b|fresh reviewer\b|acceptance by reading\b)`)
	looseSpecialistRe = regexp.MustCompile(`(?i)(?:^|[^\w/-])(security|performance|silent-failure)(?:[^\w/-]|$)`)
	specialistListRe  = regexp.MustCompile(`specialist:[^)]*`)
)

// reviewRow is one line of reviews.jsonl. head is the reviewed commit: the stop check's head at record time for
// `horde review`, the head of its run for `horde gate`. from is the start of the range the gate's reviewer read
// (empty for `horde review` and in rows older than it). session_id and transcript name the gate's reviewer run
// (empty for `horde review` and in rows older than them). made_on is the head the report was made on, in the row of a
// later head with the same tree (recordSameTree); ts, from, session_id and transcript are then those of that report.
type reviewRow struct {
	TS         string `json:"ts"`
	Kind       string `json:"kind"`
	Head       string `json:"head"`
	From       string `json:"from"`
	File       string `json:"file"`
	SHA256     string `json:"sha256"`
	SessionID  string `json:"session_id"`
	Transcript string `json:"transcript"`
	MadeOn     string `json:"made_on,omitempty"`
}

func RunReview(args []string, stdout, stderr io.Writer) int {
	if len(args) != 3 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, reviewUsage)
		return 64
	}
	dir, err := report.ResolveTask(args[0])
	var head string
	if err == nil {
		head, err = reviewHead(dir)
	}
	if err == nil {
		var name string
		if name, err = RecordReview(dir, args[1], args[2], head, stdout); err == nil && args[1] != "dev-review-gate" {
			warnOffFormat(dir, name, args[1], head, args[2], stderr)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "horde: review refused:", executor.FoldLines(err.Error()))
		return 1
	}
	return 0
}

// warnOffFormat tells the lead, after recording, what the gate will do with the copy. CLI path only: the gate
// records through RecordReview and prints nothing here. It mirrors the gate's rule (gate.go, "again"): prose before
// "No findings." with this the only record of the kind on the head gets one model re-run; anything else is the lead's.
func warnOffFormat(dir, name, kind, head, src string, stderr io.Writer) {
	data, err := os.ReadFile(filepath.Join(dir, "reviews", name))
	if err != nil {
		return
	}
	p := parseReview(string(data))
	if p.bad == "" {
		return
	}
	n := 0
	if rows, err := ReadReviewRows(dir); err == nil {
		for _, r := range rows {
			if r.Kind == kind && r.Head == head {
				n++
			}
		}
	}
	next := "horde gate will hand this task to the lead"
	if p.prose != "" && n == 1 {
		next = "horde gate will run the reviewer once more (a model run) instead of reading this file"
	}
	bad := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, repo.OneLine(p.bad, 120))
	fmt.Fprintf(stderr, "horde review: %s is off the review format (%s): %s; the format is internal/gate/templates/review.md\n", src, bad, next)
}

// reviewHead is the head `horde review` records: that of the stop check.
func reviewHead(dir string) (string, error) {
	var sc report.StopCheck
	data, err := os.ReadFile(filepath.Join(dir, "stop-check.json"))
	if err == nil {
		err = json.Unmarshal(data, &sc)
	}
	if err != nil { // an empty head is recorded as "": ship skips the head rule for it and needs only the kinds
		return "", fmt.Errorf("%s has no usable stop-check.json; the executor must claim completion first (%w)", dir, err)
	}
	return sc.Head, nil
}

// RecordReview copies src into <dir>/reviews/ and adds its row; it returns the copy's file name.
func RecordReview(dir, kind, src, head string, stdout io.Writer) (string, error) {
	return recordReview(dir, src, reviewRow{Kind: kind, Head: head}, stdout)
}

// recordReview is RecordReview for a row that also holds what the gate knows of the run; it sets the row's file and
// sum, and its time when the row has none.
func recordReview(dir, src string, r reviewRow, stdout io.Writer) (string, error) {
	kind := r.Kind
	if !slices.Contains(reviewKinds, kind) {
		return "", fmt.Errorf("unknown kind %q; use one of %s", kind, strings.Join(reviewKinds, ", "))
	}
	content, err := os.ReadFile(src)
	if err != nil {
		return "", fmt.Errorf("cannot read the review file: %w", err)
	}
	if len(bytes.TrimSpace(content)) == 0 {
		return "", fmt.Errorf("%s is empty; record the reviewer's report", src)
	}
	now := time.Now().UTC()
	if err := os.MkdirAll(filepath.Join(dir, "reviews"), 0o700); err != nil {
		return "", err
	}
	name, err := repo.CreateUnique(filepath.Join(dir, "reviews"), now.Format("20060102T150405Z")+"-"+kind, content)
	if err != nil {
		return "", fmt.Errorf("cannot write the copy: %w", err)
	}
	sum := sha256.Sum256(content)
	r.TS = cmp.Or(r.TS, now.Format(time.RFC3339))
	r.File, r.SHA256 = name, hex.EncodeToString(sum[:])
	row, err := json.Marshal(r)
	if err == nil {
		err = repo.AppendLine(filepath.Join(dir, "reviews.jsonl"), append(row, '\n'))
	}
	if err != nil {
		_ = os.Remove(filepath.Join(dir, "reviews", name))
		return "", fmt.Errorf("reviews.jsonl not written: %w", err)
	}
	fmt.Fprintf(stdout, "review: recorded %s on head %q (%s)\n", kind, r.Head, name)
	return name, nil
}

// requiredReviewKinds reads the brief's Package review line.
func requiredReviewKinds(taskDir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		v, ok := strings.CutPrefix(line, "Package review:")
		if !ok {
			continue
		}
		v = strings.TrimSpace(repo.CommentRe.ReplaceAllString(strings.TrimSpace(v), ""))
		bad := func(why string) error {
			return fmt.Errorf("the brief's line %q %s; fix it in brief.md", strings.TrimSpace(line), why)
		}
		switch {
		case report.NoneRe.MatchString(v), strings.HasPrefix(v, "lead (acceptance by reading"):
			return nil, nil
		case strings.Contains(v, " | "):
			return nil, bad("still lists the template options; pick one")
		}
		if m := looseSpecialistRe.FindStringSubmatch(specialistListRe.ReplaceAllString(v, " ")); m != nil {
			return nil, bad("names " + m[1] + " outside a specialist list; write it as the matching specialist: " + m[1])
		}
		var kinds []string
		if strings.Contains(v, "dev-review-gate") {
			kinds = append(kinds, "dev-review-gate")
		}
		if strings.Contains(v, "fresh reviewer") {
			kinds = append(kinds, "reviewer")
		}
		if _, names, ok := strings.Cut(v, "specialist:"); ok {
			names, _, _ = strings.Cut(names, ")")
			for _, n := range specialistSplitRe.Split(names, -1) {
				switch n = strings.TrimSpace(n); {
				case n == "":
				case slices.Contains([]string{"security", "performance", "silent-failure"}, n):
					kinds = append(kinds, n)
				default:
					return nil, bad("names an unknown specialist " + strconv.Quote(n))
				}
			}
		}
		if len(kinds) == 0 {
			return nil, bad("names no package review horde understands")
		}
		return kinds, nil
	}
	return nil, errors.New("brief.md has no Package review line; add it (none, lead (dev-review-gate) or lead (fresh reviewer + the matching specialist: ...))")
}

// ReviewLineRefusal returns why launch or adopt must refuse the brief's Package review line, or "".
// requiredReviewKinds itself stays unchanged so running tasks that kept "or" are not refused by gate or ship.
func ReviewLineRefusal(taskDir string) string {
	if _, err := requiredReviewKinds(taskDir); err != nil {
		return err.Error()
	}
	data, err := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	if err != nil {
		return err.Error()
	}
	for _, line := range strings.Split(string(data), "\n") {
		v, ok := strings.CutPrefix(line, "Package review:")
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(line)
		v = strings.TrimSpace(repo.CommentRe.ReplaceAllString(strings.TrimSpace(v), ""))
		switch {
		case strings.Contains(v, " | "):
			return fmt.Sprintf("the brief's line %q still lists the template options; pick one; fix it in brief.md", trimmed)
		case noneOrRe.MatchString(v):
			return fmt.Sprintf("the brief's line %q still offers a choice; pick one option; fix it in brief.md", trimmed)
		case report.NoneRe.MatchString(v):
			return ""
		case reviewOptionOrRe.MatchString(v):
			return fmt.Sprintf("the brief's line %q still offers a choice; pick one option; fix it in brief.md", trimmed)
		case strings.HasPrefix(v, "lead (acceptance by reading"):
			return ""
		}
		lists := specialistListRe.FindAllString(v, -1)
		if len(lists) > 1 {
			return fmt.Sprintf("the brief's line %q has more than one specialist: list, and the gate reads only the first; combine them into one list; fix it in brief.md", trimmed)
		}
		for _, list := range lists {
			names := strings.TrimPrefix(list, "specialist:")
			if strings.TrimSpace(names) == "" {
				return fmt.Sprintf("the brief's line %q has an empty specialist list; keep only the specialists this change needs, joined by a comma or \"and\", or write lead (fresh reviewer) for none; fix it in brief.md", trimmed)
			}
			if specialistOrRe.MatchString(names) || strings.Contains(names, "/") {
				return fmt.Sprintf("the brief's line %q still offers a choice in the specialist list; keep only the specialists this change needs, joined by a comma or \"and\", or write lead (fresh reviewer) for none; fix it in brief.md", trimmed)
			}
		}
		return ""
	}
	return ""
}

func ReadReviewRows(taskDir string) ([]reviewRow, error) {
	path := filepath.Join(taskDir, "reviews.jsonl")
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s is unreadable: %w", path, err)
	}
	defer f.Close()
	var rows []reviewRow
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var r reviewRow
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil || !slices.Contains(reviewKinds, r.Kind) {
			return nil, fmt.Errorf("%s line %d is malformed; remove that line, then record the review again", path, n)
		}
		if copy, err := os.ReadFile(filepath.Join(taskDir, "reviews", filepath.Base(r.File))); err != nil {
			return nil, fmt.Errorf("%s line %d: the review copy %q is missing; restore it or remove that line, then record the review again", path, n, r.File)
		} else if sum := sha256.Sum256(copy); hex.EncodeToString(sum[:]) != r.SHA256 {
			return nil, fmt.Errorf("%s line %d: the review copy %q changed after it was recorded; restore it or remove that line, then record the review again", path, n, r.File)
		}
		rows = append(rows, r)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s is unreadable: %w", path, err)
	}
	return rows, nil
}

// carriedOver reports whether a row recorded on an earlier head stands for head: every commit after it touches only the
// profile's Post-accept paths (repo.PostAcceptOnly), read in the main checkout. A git or profile error is false.
func carriedOver(taskDir string, rows []reviewRow, head string) (bool, error) {
	common, err := repo.CommonDir(taskDir)
	if err != nil {
		return false, nil
	}
	main := filepath.Dir(common)
	profile, err := os.ReadFile(filepath.Join(main, ".horde", "profile.md"))
	if err != nil {
		return false, nil
	}
	globs := repo.ParsePostAcceptPaths(profile)
	ref := sync.OnceValues(func() (string, error) { return shipBaseRef(taskDir, main) }) // a fetch: only when a merge needs it
	var carryErr error                                                                   // the base-merge carry's first git error, named in the refusal (the gate warns with it too)
	ok := slices.ContainsFunc(rows, func(r reviewRow) bool {
		if repo.PostAcceptOnly(main, r.Head, head, globs) {
			return true
		}
		if merges, err := repo.GitOut("-C", main, "rev-list", "--merges", r.Head+".."+head); err != nil || merges == "" {
			return false
		}
		base, err := ref()
		if err != nil {
			carryErr = cmp.Or(carryErr, err)
			return false
		}
		_, same, err := repo.BaseMergeCarry(main, r.Head, head, base, globs) // the gate's rule over a base merge (baseMergeCarry)
		if err != nil {
			carryErr = cmp.Or(carryErr, err)
		}
		return err == nil && same
	})
	if ok {
		return true, nil
	}
	return false, carryErr
}

// shipBaseRef is the effective base of the brief (repo.EffectiveBase: origin's default branch for a Base branch gone
// from origin), fetched as the gate's base check fetches it (baseRef; an origin/ prefix dropped), as a full ref name;
// an error when the brief names no branch or a git call fails, so nothing carries.
func shipBaseRef(taskDir, main string) (string, error) {
	brief, err := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	if err != nil {
		return "", err
	}
	header, _, _ := bytes.Cut(brief, []byte("\n## "))
	m := report.BaseBranchRe.FindSubmatch(header)
	if m == nil {
		return "", errors.New("the brief's Base line names no branch")
	}
	sha := ""
	if s := report.BaseRe.FindSubmatch(header); s != nil {
		sha = string(s[1])
	}
	b := repo.EffectiveBase(context.Background(), main, string(m[1]), sha)
	if b.Err != nil {
		return "", b.Err
	}
	branch := strings.TrimPrefix(b.Name, "origin/")
	if !usableRef(branch) {
		return "", fmt.Errorf("unusable base branch %q", branch)
	}
	ctx, cancel := context.WithTimeout(context.Background(), rangeFetchTimeout)
	defer cancel()
	ref, err := baseRef(ctx, main, branch)
	if err != nil {
		return "", err
	}
	return fullBaseRef(ref), nil
}

// ReviewGate returns why the task may not ship for want of a recorded review, or "". skipHead is the head rule's skip
// case (no head, or a dirty tree at the stop check): then any record suffices for the accepted head.
func ReviewGate(taskDir string, head string, skipHead bool) string {
	required, err := requiredReviewKinds(taskDir)
	if err != nil {
		return err.Error()
	}
	if len(required) == 0 {
		return ""
	}
	rows, err := ReadReviewRows(taskDir)
	if err != nil {
		return err.Error()
	}
	var missing []string
	for _, k := range required {
		if !slices.ContainsFunc(rows, func(r reviewRow) bool { return r.Kind == k }) {
			missing = append(missing, "no "+k+" review recorded")
		}
	}
	if !skipHead && !slices.ContainsFunc(rows, func(r reviewRow) bool { return r.Head == head }) {
		if ok, err := carriedOver(taskDir, rows, head); !ok {
			why := "no review recorded on the accepted head " + head
			if err != nil { // a git failure, not a missing review: the gate may have carried it a minute earlier
				why += " (the carry over the base merge could not be checked: " + repo.OneLine(err.Error(), 200) + "; run horde ship again once git works)"
			}
			missing = append(missing, why)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return strings.Join(missing, "; ") + "; record it with horde review " + repo.ShellWord(taskDir) + " <kind> <file>"
}

// unverifiedDecisions are the lines of the brief's "Decisions already made" section that contain "unverified" (any
// case): premises the executor was told to check, which every reviewer checks too.
func unverifiedDecisions(brief []byte) []string {
	var lines []string
	in := false
	for _, line := range strings.Split(string(brief), "\n") {
		if strings.HasPrefix(line, "## ") {
			in = strings.HasPrefix(line, "## Decisions already made")
			continue
		}
		if in && strings.Contains(strings.ToLower(line), "unverified") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}
