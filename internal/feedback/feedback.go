// Package feedback is the feedback store: one append-only file for the whole machine, where sessions record what went
// wrong with horde (`horde feedback`) and the stop hook records its own refusals.
package feedback

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"horde/internal/buildinfo"
	"horde/internal/repo"
)

// MaxText is the most bytes of text a row keeps; a longer text keeps its full copy in FullTextPath.
const MaxText = 4000

type FeedbackRow struct {
	TS      string `json:"ts"`
	Kind    string `json:"kind"` // note | stop-refused
	Repo    string `json:"repo"`
	Session string `json:"session"`
	Agent   string `json:"agent,omitempty"`
	Task    string `json:"task"`
	Version string `json:"version"`
	Text    string `json:"text"`
	Cut     int    `json:"cut,omitempty"` // full length in bytes when Text was cut; the full text is in FullTextPath
}

// FeedbackID names a row as an event (`horde take <id>`); it depends only on what the row says and when.
func FeedbackID(r FeedbackRow) string { return "fb-" + repo.Sum(r.TS + "\n" + r.Text)[:10] }

// FullTextPath is where a cut row's full text lives: <data dir>/feedback/<id>.txt.
func FullTextPath(dataDir, id string) string { return filepath.Join(dataDir, "feedback", id+".txt") }

// FullTextError is Record's partial failure: the row was appended with the cut text, the full-text file was not written.
type FullTextError struct{ Err error }

func (e *FullTextError) Error() string { return e.Err.Error() }
func (e *FullTextError) Unwrap() error { return e.Err }

// Record appends one row with a single O_APPEND write; ts, version and the text cut are filled in here. A text over
// MaxText is written whole to FullTextPath first and the row keeps its first MaxText bytes and "cut".
// cut is the full length when the text was cut, else 0. A *FullTextError means the row was appended without its file.
func Record(r FeedbackRow) (id, fullPath string, cut int, err error) {
	dir, err := repo.DataDir()
	if err != nil {
		return "", "", 0, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", 0, err
	}
	r.TS, r.Version = time.Now().Format(time.RFC3339), buildinfo.Commit
	var fileErr error
	if len(r.Text) > MaxText {
		full := r.Text
		r.Text, r.Cut = strings.ToValidUTF8(r.Text[:MaxText], ""), len(full)
		id, cut = FeedbackID(r), r.Cut
		fullPath = FullTextPath(dir, id)
		// Never replace another text: two long texts with the same first MaxText bytes in the same second share the id.
		// ponytail: check then write, two such writers racing can still overwrite; os.Link of the temp file if it matters.
		if old, rerr := os.ReadFile(fullPath); rerr == nil && string(old) != full {
			fileErr = fmt.Errorf("%s already holds a different text", fullPath)
		} else if fileErr = os.MkdirAll(filepath.Dir(fullPath), 0o700); fileErr == nil {
			fileErr = repo.WriteAtomicMode(fullPath, []byte(full), 0o600)
		}
	}
	line, err := json.Marshal(r)
	if err != nil {
		return id, fullPath, cut, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "feedback.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return id, fullPath, cut, err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && fileErr != nil {
		err = &FullTextError{fileErr}
	}
	return FeedbackID(r), fullPath, cut, err
}

// RecordFeedback is Record for callers that need only whether the row was appended (a lost full-text file is not a failure).
func RecordFeedback(r FeedbackRow) error {
	_, _, _, err := Record(r)
	if fe := (*FullTextError)(nil); errors.As(err, &fe) {
		return nil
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
