package watch

// Feedback: the `horde feedback` CLI over the store in internal/feedback, where sessions record what went wrong with
// horde and the stop hook records its own refusals.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/greenclaw/horde/internal/feedback"
	"github.com/greenclaw/horde/internal/repo"
)

func RunFeedback(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "show" {
		if len(args) != 2 {
			fmt.Fprintln(stderr, "usage: horde feedback show <id>")
			return 64
		}
		if err := showFeedback(stdout, args[1]); err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		return 0
	}
	if len(args) > 0 && args[0] == "list" {
		all := false
		for _, a := range args[1:] {
			if a != "--all" {
				fmt.Fprintln(stderr, "usage: horde feedback list [--all]")
				return 64
			}
			all = true
		}
		if err := listFeedback(stdout, all); err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		return 0
	}
	const usage = "usage: horde feedback <text...> | - | --file <file> | list [--all] | show <id>"
	// --file alone with its path: a text word "--file" elsewhere would record the line and never read the file
	if slices.Contains(args, "--file") {
		if args[0] != "--file" || len(args) != 2 {
			fmt.Fprintln(stderr, usage)
			return 64
		}
		text, err := feedbackFile(args[1])
		if err != nil {
			fmt.Fprintln(stderr, "horde: refused", err)
			return 1
		}
		return recordNote(strings.TrimSpace(text), stdout, stderr)
	}
	if len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-" {
		if args[0] == "-h" || args[0] == "--help" {
			fmt.Fprintln(stdout, usage)
			return 0
		}
		fmt.Fprintln(stderr, usage)
		return 64
	}
	text := strings.TrimSpace(strings.Join(args, " "))
	if text == "-" {
		b, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		text = strings.TrimSpace(string(b))
	}
	return recordNote(text, stdout, stderr)
}

// feedbackFile is the text of a --file: a beck's line holding a backtick or a redirect stays sandboxed, where
// feedback.jsonl is not writable, so such a text comes from a file the main checkout of the cwd's repository holds
// (repo.ReadCheckedFile's rules, as horde profile set --value-file).
func feedbackFile(path string) (string, error) {
	common, err := repo.CommonDir(".")
	if err != nil {
		return "", fmt.Errorf("--file needs a git repository to hold the file: %v", err)
	}
	main := repo.RealPath(filepath.Dir(common))
	// a .git file in a stray directory can name any repository: only one horde init set up is a main checkout here
	if fi, err := os.Stat(filepath.Join(main, ".horde")); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("--file: %s has no .horde/ (horde init): the file must be in a horde repository", main)
	}
	return repo.ReadCheckedFile(main, path, "--file")
}

// recordNote records a trimmed note text.
func recordNote(text string, stdout, stderr io.Writer) int {
	if text == "" {
		fmt.Fprintln(stderr, "horde: feedback text is empty; usage: horde feedback <text...> | horde feedback - | horde feedback --file <file> | horde feedback list [--all] | horde feedback show <id>")
		return 1
	}
	row := feedback.FeedbackRow{Kind: "note", Session: os.Getenv("CLAUDE_SESSION_ID"), Text: text}
	if common, err := repo.CommonDir("."); err == nil {
		row.Repo = filepath.Dir(common)
	}
	id, path, cut, err := feedback.Record(row)
	if fe := (*feedback.FullTextError)(nil); errors.As(err, &fe) {
		fmt.Fprintf(stderr, "horde: recorded %s, but only the first %d of %d bytes were kept (%v); fix that and send the text again\n", id, feedback.MaxText, cut, fe.Err)
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if cut > 0 {
		fmt.Fprintf(stdout, "recorded %s: %d bytes; the row keeps the first %d, the full text is in %s (horde feedback show %s)\n", id, cut, feedback.MaxText, path, id)
		return 0
	}
	fmt.Fprintln(stdout, "recorded")
	return 0
}

// listFeedback prints the rows after the remembered byte offset (all rows with --all, which leaves the offset alone).
func listFeedback(out io.Writer, all bool) error {
	dir, err := repo.DataDir()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, "feedback.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	seenPath := filepath.Join(dir, "feedback.seen")
	start := 0
	if !all {
		if b, err := os.ReadFile(seenPath); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n >= 0 && n <= len(data) {
				start = n
			}
		}
	}
	end := start // only complete lines count
	for _, line := range strings.SplitAfter(string(data[start:]), "\n") {
		if !strings.HasSuffix(line, "\n") {
			break
		}
		end += len(line)
		var r feedback.FeedbackRow
		if json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		first, _, _ := strings.Cut(r.Text, "\n")
		if rs := []rune(first); len(rs) > 120 {
			first = string(rs[:120])
		}
		repo := ""
		if r.Repo != "" {
			repo = filepath.Base(r.Repo)
		}
		if r.Cut > 0 {
			first += " [cut: horde feedback show " + feedback.FeedbackID(r) + "]"
		}
		fmt.Fprintf(out, "%s  %s  %s  %s  %s  %s\n", feedback.FeedbackID(r), r.TS, r.Kind, repo, r.Task, first)
	}
	if all || end == start {
		return nil
	}
	return repo.WriteAtomic(seenPath, []byte(strconv.Itoa(end)+"\n"))
}

// showFeedback prints one event in full: the feedback row for an fb-<hash> id, the reminder for an rm-<hash> id.
func showFeedback(out io.Writer, id string) error {
	dir, err := repo.DataDir()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, "feedback.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, line := range strings.SplitAfter(string(data), "\n") {
		var r feedback.FeedbackRow
		if !strings.HasSuffix(line, "\n") || json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		if feedback.FeedbackID(r) == id {
			text := r.Text
			if r.Cut > 0 {
				path := feedback.FullTextPath(dir, id)
				b, err := os.ReadFile(path)
				switch {
				case err == nil && r.Cut > feedback.MaxText && len(b) == r.Cut && strings.ToValidUTF8(string(b[:feedback.MaxText]), "") == r.Text: // the row's text as Record derives it
					text = string(b)
				case err == nil:
					text += fmt.Sprintf("\n(cut at %d of %d bytes; full text file %s holds another text)", feedback.MaxText, r.Cut, path)
				case errors.Is(err, os.ErrNotExist):
					text += fmt.Sprintf("\n(cut at %d of %d bytes; full text file %s missing)", feedback.MaxText, r.Cut, path)
				default:
					return err
				}
			}
			fmt.Fprintf(out, "id: %s\nts: %s\nkind: %s\nrepo: %s\nsession: %s\nagent: %s\ntask: %s\nversion: %s\ntext: %s\n",
				id, r.TS, r.Kind, r.Repo, r.Session, r.Agent, r.Task, r.Version, text)
			return nil
		}
	}
	rows, err := readReminders(dir)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if reminderID(r) == id {
			fmt.Fprintf(out, "id: %s\nts: %s\ndue: %s\nrepo: %s\ntext: %s\n", id, r.TS, r.Due, r.Repo, r.Text)
			return nil
		}
	}
	return fmt.Errorf("no event %s", id)
}
