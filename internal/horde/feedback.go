package horde

// Feedback: one append-only file for the whole machine, where sessions record what went wrong with horde
// (`horde feedback`) and the stop hook records its own refusals.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"horde/internal/repo"
)

const maxFeedbackText = 4000

type feedbackRow struct {
	TS      string `json:"ts"`
	Kind    string `json:"kind"` // note | stop-refused
	Repo    string `json:"repo"`
	Session string `json:"session"`
	Agent   string `json:"agent,omitempty"`
	Task    string `json:"task"`
	Version string `json:"version"`
	Text    string `json:"text"`
}

// feedbackID names a row as an event (`horde take <id>`); it depends only on what the row says and when.
func feedbackID(r feedbackRow) string { return "fb-" + sum(r.TS + "\n" + r.Text)[:10] }

// dataDir: $HORDE_HOME, else $XDG_DATA_HOME/horde, else ~/.local/share/horde.
func dataDir() (string, error) {
	if d := os.Getenv("HORDE_HOME"); d != "" {
		return d, nil
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "horde"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "horde"), nil
}

// recordFeedback appends one row with a single O_APPEND write; ts, version and the text cut are filled in here.
func recordFeedback(r feedbackRow) error {
	dir, err := dataDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	r.TS, r.Version = time.Now().Format(time.RFC3339), commit
	if len(r.Text) > maxFeedbackText {
		r.Text = strings.ToValidUTF8(r.Text[:maxFeedbackText], "")
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "feedback.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// recordRefusal is the stop hook's call: best effort, every error and panic swallowed.
func recordRefusal(main, session, agent, taskDir string, problems []string, gaveUp bool) {
	defer func() { _ = recover() }()
	text := strings.Join(problems, "\n")
	if gaveUp {
		text += "\ngave up after three identical refusals"
	}
	_ = recordFeedback(feedbackRow{Kind: "stop-refused", Repo: main, Session: session, Agent: agent, Task: filepath.Base(taskDir), Text: text})
}

func runFeedback(args []string, stdout, stderr io.Writer) int {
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
	const usage = "usage: horde feedback <text...> | - | list [--all] | show <id>"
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
	if text == "" {
		fmt.Fprintln(stderr, "horde: feedback text is empty; usage: horde feedback <text...> | horde feedback - | horde feedback list [--all] | horde feedback show <id>")
		return 1
	}
	row := feedbackRow{Kind: "note", Session: os.Getenv("CLAUDE_SESSION_ID"), Text: text}
	if common, err := repo.CommonDir("."); err == nil {
		row.Repo = filepath.Dir(common)
	}
	if err := recordFeedback(row); err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	fmt.Fprintln(stdout, "recorded")
	return 0
}

// listFeedback prints the rows after the remembered byte offset (all rows with --all, which leaves the offset alone).
func listFeedback(out io.Writer, all bool) error {
	dir, err := dataDir()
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
		var r feedbackRow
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
		fmt.Fprintf(out, "%s  %s  %s  %s  %s  %s\n", feedbackID(r), r.TS, r.Kind, repo, r.Task, first)
	}
	if all || end == start {
		return nil
	}
	return repo.WriteAtomic(seenPath, []byte(strconv.Itoa(end)+"\n"))
}

// showFeedback prints one event in full: the feedback row for an fb-<hash> id, the reminder for an rm-<hash> id.
func showFeedback(out io.Writer, id string) error {
	dir, err := dataDir()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, "feedback.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, line := range strings.SplitAfter(string(data), "\n") {
		var r feedbackRow
		if !strings.HasSuffix(line, "\n") || json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		if feedbackID(r) == id {
			fmt.Fprintf(out, "id: %s\nts: %s\nkind: %s\nrepo: %s\nsession: %s\nagent: %s\ntask: %s\nversion: %s\ntext: %s\n",
				id, r.TS, r.Kind, r.Repo, r.Session, r.Agent, r.Task, r.Version, r.Text)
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
