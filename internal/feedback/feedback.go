// Package feedback is the feedback store: one append-only file for the whole machine, where sessions record what went
// wrong with horde (`horde feedback`) and the stop hook records its own refusals.
package feedback

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"horde/internal/buildinfo"
	"horde/internal/repo"
)

const maxFeedbackText = 4000

type FeedbackRow struct {
	TS      string `json:"ts"`
	Kind    string `json:"kind"` // note | stop-refused
	Repo    string `json:"repo"`
	Session string `json:"session"`
	Agent   string `json:"agent,omitempty"`
	Task    string `json:"task"`
	Version string `json:"version"`
	Text    string `json:"text"`
}

// FeedbackID names a row as an event (`horde take <id>`); it depends only on what the row says and when.
func FeedbackID(r FeedbackRow) string { return "fb-" + repo.Sum(r.TS + "\n" + r.Text)[:10] }

// RecordFeedback appends one row with a single O_APPEND write; ts, version and the text cut are filled in here.
func RecordFeedback(r FeedbackRow) error {
	dir, err := repo.DataDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	r.TS, r.Version = time.Now().Format(time.RFC3339), buildinfo.Commit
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

// RecordRefusal is the stop hook's call: best effort, every error and panic swallowed.
func RecordRefusal(main, session, agent, taskDir string, problems []string, gaveUp bool) {
	defer func() { _ = recover() }()
	text := strings.Join(problems, "\n")
	if gaveUp {
		text += "\ngave up after three identical refusals"
	}
	_ = RecordFeedback(FeedbackRow{Kind: "stop-refused", Repo: main, Session: session, Agent: agent, Task: filepath.Base(taskDir), Text: text})
}
