package watch

// Remind: dated checks in <data dir>/reminders.jsonl, offered by `horde watch` on or after their due date, and checks
// fired by the next release of a repository (remind_release.go).

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

const remindUsage = "usage: horde remind <YYYY-MM-DD> <text...> | --on-release <repo dir> [--task <task dir>] [--commit <sha>] <text...> | list [--all]"

type reminderRow struct {
	TS   string `json:"ts"`
	Due  string `json:"due"`
	Repo string `json:"repo"`
	Text string `json:"text"`
	// Kind is "" for a dated reminder, kindOnRelease, or kindFired: the row that records an on-release reminder's
	// release (Ref its id, Tag the release), since readReminders keeps the first row per id.
	Kind     string `json:"kind,omitempty"`
	Task     string `json:"task,omitempty"`
	Commit   string `json:"commit,omitempty"`   // on-release: the commit a release must contain
	Baseline string `json:"baseline,omitempty"` // on-release: the newest release when it was recorded
	Ref      string `json:"ref,omitempty"`
	Tag      string `json:"tag,omitempty"`
	Fired    string `json:"-"` // on-release: the release it fired at, joined by readReminders
	Waiting  string `json:"-"` // on-release, not fired: what the watch state adds to "waiting" (noteWaiting)
}

const (
	kindOnRelease = "on-release"
	kindFired     = "fired"
)

// reminderID names a reminder as an event (`horde take <id>`).
func reminderID(r reminderRow) string {
	switch r.Kind {
	case "":
		return "rm-" + repo.Sum(r.TS + "\n" + r.Due + "\n" + r.Repo + "\n" + r.Text)[:10]
	case kindFired:
		return "rf-" + repo.Sum(r.TS + "\n" + r.Kind + "\n" + r.Ref + "\n" + r.Tag)[:10]
	}
	return "rm-" + repo.Sum(r.TS + "\n" + r.Kind + "\n" + r.Repo + "\n" + r.Task + "\n" + r.Commit + "\n" + r.Text)[:10]
}

func RunRemind(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, remindUsage)
		return 0
	}
	if len(args) > 0 && args[0] == "list" {
		all := false
		for _, a := range args[1:] {
			if a != "--all" {
				fmt.Fprintln(stderr, "usage: horde remind list [--all]")
				return 64
			}
			all = true
		}
		if err := listReminders(stdout, all); err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		return 0
	}
	if len(args) > 0 && args[0] == "--on-release" {
		return remindOnRelease(args[1:], stdout, stderr) // remind_release.go
	}
	if len(args) < 2 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, remindUsage)
		return 64
	}
	dueStr := args[0]
	dueDate, err := time.ParseInLocation("2006-01-02", dueStr, time.Local)
	if err != nil {
		fmt.Fprintf(stderr, "horde: invalid date %q (want YYYY-MM-DD)\n", dueStr)
		return 1
	}
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if dueDate.Before(today) {
		fmt.Fprintf(stderr, "horde: due date %s is before today (%s)\n", dueStr, today.Format("2006-01-02"))
		return 1
	}
	text := strings.TrimSpace(strings.Join(args[1:], " "))
	if text == "" {
		fmt.Fprintln(stderr, "horde: reminder text is empty")
		return 1
	}
	row := reminderRow{Due: dueStr, Text: text}
	if common, err := repo.CommonDir("."); err == nil {
		row.Repo = filepath.Dir(common)
	}
	id, err := recordReminder(row)
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	fmt.Fprintln(stdout, id)
	return 0
}

func recordReminder(r reminderRow) (string, error) {
	dir, err := repo.DataDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	r.TS = time.Now().Format(time.RFC3339)
	line, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(filepath.Join(dir, "reminders.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	return reminderID(r), nil
}

// readReminders returns the reminders, dated and on-release, each on-release one with the release it fired at.
func readReminders(dir string) ([]reminderRow, error) {
	data, err := os.ReadFile(filepath.Join(dir, "reminders.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rows []reminderRow
	seen, fired := map[string]bool{}, map[string]string{}
	for _, line := range strings.SplitAfter(string(data), "\n") {
		var r reminderRow
		if !strings.HasSuffix(line, "\n") || json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		if r.Kind == kindFired {
			if _, ok := fired[r.Ref]; !ok {
				fired[r.Ref] = r.Tag
			}
			continue
		}
		if r.Kind != "" && r.Kind != kindOnRelease {
			continue
		}
		if id := reminderID(r); !seen[id] {
			seen[id] = true
			rows = append(rows, r)
		}
	}
	for i := range rows {
		rows[i].Fired = fired[reminderID(rows[i])]
	}
	noteWaiting(dir, rows)
	return rows, nil
}

func listReminders(out io.Writer, all bool) error {
	dir, err := repo.DataDir()
	if err != nil {
		return err
	}
	rows, err := readReminders(dir)
	if err != nil || len(rows) == 0 {
		return err
	}
	var claims map[string]takeClaim
	if !all {
		events := make([]watchEvent, len(rows))
		for i, r := range rows {
			events[i] = watchEvent{id: reminderID(r)}
		}
		if claims, err = readClaims(dir, events); err != nil {
			return err
		}
	}
	for _, r := range rows {
		id := reminderID(r)
		if !all && claims[id].DoneAt != nil {
			continue
		}
		repo := ""
		if r.Repo != "" {
			repo = filepath.Base(r.Repo)
		}
		first, _, _ := strings.Cut(r.Text, "\n")
		if rs := []rune(first); len(rs) > 120 {
			first = string(rs[:120])
		}
		fmt.Fprintf(out, "%s  %s  %s  %s\n", id, reminderWhen(r), repo, first)
	}
	return nil
}

// reminderWhen is the due date of a dated reminder, or an on-release one's state.
func reminderWhen(r reminderRow) string {
	switch {
	case r.Kind != kindOnRelease:
		return r.Due
	case r.Fired != "":
		return "fired at " + r.Fired
	case r.Waiting != "":
		return "next release: waiting (" + r.Waiting + ")"
	}
	return "next release: waiting"
}
