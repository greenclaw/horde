package horde

// Review: `horde review` records the lead's package review of a task (a copy of the report plus one row in
// <task dir>/reviews.jsonl); `horde ship` refuses accepted work whose brief names a review that was never recorded,
// and `horde send` refuses a third fix round without the lead's decision note. The check resists a careless lead,
// not a cheating one: it proves a file was recorded, not that it was read.

import (
	"bufio"
	"bytes"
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
	"time"

	"horde/internal/repo"
	"horde/internal/report"
)

const reviewUsage = "usage: horde review <task dir> <kind> <file>   (kind: reviewer, security, performance, silent-failure, dev-review-gate)"

var reviewKinds = []string{"reviewer", "security", "performance", "silent-failure", "dev-review-gate"}

var (
	specialistSplitRe = regexp.MustCompile(`[,/+&]|\band\b|\bor\b`)
)

// reviewRow is one line of reviews.jsonl. head is the reviewed commit: the stop check's head at record time for
// `horde review`, the head of its run for `horde gate`.
type reviewRow struct {
	TS     string `json:"ts"`
	Kind   string `json:"kind"`
	Head   string `json:"head"`
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

func runReview(args []string, stdout, stderr io.Writer) int {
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
		_, err = recordReview(dir, args[1], args[2], head, stdout)
	}
	if err != nil {
		fmt.Fprintln(stderr, "horde: review refused:", foldLines(err.Error()))
		return 1
	}
	return 0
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

// recordReview copies src into <dir>/reviews/ and adds its row; it returns the copy's file name.
func recordReview(dir, kind, src, head string, stdout io.Writer) (string, error) {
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
	name, err := createUnique(filepath.Join(dir, "reviews"), now.Format("20060102T150405Z")+"-"+kind, content)
	if err != nil {
		return "", fmt.Errorf("cannot write the copy: %w", err)
	}
	sum := sha256.Sum256(content)
	row, err := json.Marshal(reviewRow{TS: now.Format(time.RFC3339), Kind: kind, Head: head, File: name, SHA256: hex.EncodeToString(sum[:])})
	if err == nil {
		err = appendLine(filepath.Join(dir, "reviews.jsonl"), append(row, '\n'))
	}
	if err != nil {
		_ = os.Remove(filepath.Join(dir, "reviews", name))
		return "", fmt.Errorf("reviews.jsonl not written: %w", err)
	}
	fmt.Fprintf(stdout, "review: recorded %s on head %q (%s)\n", kind, head, name)
	return name, nil
}

// createUnique writes content to <dir>/<base>.md, or <base>-2.md and so on when that name is taken.
func createUnique(dir, base string, content []byte) (string, error) {
	for n := 1; ; n++ {
		name := base + ".md"
		if n > 1 {
			name = base + "-" + strconv.Itoa(n) + ".md"
		}
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(content)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(filepath.Join(dir, name))
			return "", err
		}
		return name, nil
	}
}

// appendLine adds one line with a single O_APPEND write.
// A file that does not end in a newline gets one first, in the same write, so the rows stay apart.
func appendLine(path string, line []byte) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if fi, serr := f.Stat(); serr == nil && fi.Size() > 0 {
		last := make([]byte, 1)
		if _, rerr := f.ReadAt(last, fi.Size()-1); rerr == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, err = f.Write(line)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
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

func readReviewRows(taskDir string) ([]reviewRow, error) {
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

// reviewGate returns why the task may not ship for want of a recorded review, or "". skipHead is the head rule's skip
// case (no head, or a dirty tree at the stop check): then any record suffices for the accepted head.
func reviewGate(taskDir string, head string, skipHead bool) string {
	required, err := requiredReviewKinds(taskDir)
	if err != nil {
		return err.Error()
	}
	if len(required) == 0 {
		return ""
	}
	rows, err := readReviewRows(taskDir)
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
		missing = append(missing, "no review recorded on the accepted head "+head)
	}
	if len(missing) == 0 {
		return ""
	}
	return strings.Join(missing, "; ") + "; record it with horde review " + taskDir + " <kind> <file>"
}

// decisionNote refuses a fix-round-N.md with N >= 3 unless the lead's decision-round-N.md exists and has text.
func decisionNote(dir, file string) error {
	m := fixRoundFile.FindStringSubmatch(filepath.Base(file))
	if m == nil {
		return nil
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return fmt.Errorf("%s: the round number is not readable; name the file fix-round-<N>.md with a small N", filepath.Base(file))
	}
	if n < 3 {
		return nil
	}
	round := strconv.Itoa(n) // fix-round-03.md is round 3
	note := filepath.Join(dir, "decision-round-"+round+".md")
	data, err := os.ReadFile(note)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot read %s: %w", note, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("round %s needs the lead's decision on the labels first: write %s (delegate skill step 6.4)", round, note)
	}
	return nil
}
