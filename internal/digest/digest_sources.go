package digest

// The digest's other sources: premise-check state, feedback rows and task reports.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

type premiseRule struct {
	Rule          string `json:"rule"`
	Holds         bool   `json:"holds"`
	Output        string `json:"output"`
	ClaudeVersion string `json:"claude_version"`
	At            string `json:"at"`
}

type feedbackKind struct {
	Kind   string         `json:"kind"`
	Total  int            `json:"total"`
	Latest []feedbackText `json:"latest"` // the last three, oldest first
}

type feedbackText struct {
	TS   string `json:"ts"`
	Text string `json:"text"`
}

type lesson struct {
	Repo  string `json:"repo"`
	Task  string `json:"task"`
	Field string `json:"field"`
	Text  string `json:"text"`
}

func (d *digest) inWindow(t time.Time) bool { return !t.Before(d.Since) && t.Before(d.Until) }

// readPremise lists every rule and whether its premise holds. This is the machine's state, the same for both sides.
func (d *digest) readPremise(home, path string) {
	override := path != ""
	if !override {
		path = filepath.Join(home, ".local", "share", "claude-managed-settings", "premise-check.json")
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if override {
			d.note("no premise state at %s: section omitted", path)
		}
		return
	}
	if err != nil {
		d.cannotRead("cannot read %s: %v", path, err)
		return
	}
	var state struct {
		ClaudeVersion string `json:"claude_version"`
		At            string `json:"at"`
		Results       []struct {
			Rule   *string `json:"rule"`
			Holds  *bool   `json:"holds"`
			Output string  `json:"output"`
		} `json:"results"`
	}
	err = json.Unmarshal(data, &state)
	if err == nil && state.Results == nil {
		err = errors.New("no results list")
	}
	var rules []premiseRule
	for i, r := range state.Results {
		if err != nil {
			break
		}
		if r.Rule == nil || r.Holds == nil {
			err = fmt.Errorf("results[%d] needs a rule name and a boolean holds", i)
		} else {
			rules = append(rules, premiseRule{*r.Rule, *r.Holds, clip(d.hide, strings.TrimSpace(r.Output), sampleLen), state.ClaudeVersion, state.At})
		}
	}
	if err != nil {
		d.cannotRead("unexpected premise state in %s: %v", path, err)
		return
	}
	slices.SortStableFunc(rules, func(a, b premiseRule) int { // obsolete first
		switch {
		case a.Holds == b.Holds:
			return 0
		case b.Holds:
			return -1
		}
		return 1
	})
	d.Premise = append(d.Premise, rules...)
	for _, r := range rules {
		if !r.Holds {
			d.Totals.Premise++
		}
	}
}

// readFeedback groups the side's feedback rows by kind. A row without a repository is personal; one whose
// repository is not an absolute path is on neither side.
func (d *digest) readFeedback(home string) {
	dir, err := repo.DataDir()
	if err != nil {
		d.cannotRead("cannot find the data directory: %v", err)
		return
	}
	path := filepath.Join(dir, "feedback.jsonl")
	type row struct {
		at   time.Time
		text feedbackText
	}
	kinds := map[string][]row{}
	neither := 0
	err = repo.EachLine(path, make([]byte, 64<<10), func(line []byte) bool {
		r := d.decodeRow("feedback", line)
		if r == nil {
			return true
		}
		rowRepo, isString := r["repo"].(string)
		unplaced := r["repo"] != nil && !isString || rowRepo != "" && !filepath.IsAbs(rowRepo)
		if !unplaced && sideOf(isWork(home, rowRepo)) != d.Side {
			return true
		}
		at, ok := d.rowTime("feedback", r, "ts")
		switch {
		case !ok || !d.inWindow(at):
		case unplaced:
			neither++
		default:
			kind := repo.Str(r, "kind")
			if kind == "digest" || kind == "digest-error" { // the triage's own rows are not a signal
				return true
			}
			kinds[kind] = append(kinds[kind], row{at, feedbackText{repo.Str(r, "ts"), clip(d.hide, repo.Str(r, "text"), 200)}})
			d.Totals.Feedback++
		}
		return true
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		d.cannotRead("cannot read %s: %v", path, err)
	}
	if neither > 0 {
		d.note("skipped %d feedback rows whose repo is not an absolute path", neither)
	}
	for kind, rows := range kinds {
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].at.Before(rows[j].at) })
		k := feedbackKind{Kind: kind, Total: len(rows)}
		for _, r := range rows[max(0, len(rows)-3):] {
			k.Latest = append(k.Latest, r.text)
		}
		d.Feedback = append(d.Feedback, k)
	}
	sort.Slice(d.Feedback, func(i, j int) bool {
		a, b := d.Feedback[i], d.Feedback[j]
		if a.Total != b.Total {
			return a.Total > b.Total
		}
		return a.Kind < b.Kind
	})
}

// readRegular reads a file of a task. A symlink (or anything else that is not a regular file) is not followed.
func (d *digest) readRegular(path string) ([]byte, bool) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	if err == nil && !fi.Mode().IsRegular() {
		d.note("skipped %s: not a regular file", path)
		return nil, false
	}
	var data []byte
	if err == nil {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		d.cannotRead("cannot read %s: %v", path, err)
		return nil, false
	}
	return data, true
}

// readLessons takes the lessons, deviations and residual risks of the tasks whose stop check ran in the window.
// The time recorded in stop-check.json dates a report: touching or copying the files does not bring it back.
func (d *digest) readLessons(repos []string) {
	for _, repoDir := range repos {
		tasks := filepath.Join(repoDir, ".horde", "tasks")
		dirs, err := os.ReadDir(tasks)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				d.cannotRead("cannot read %s: %v", tasks, err)
			}
			continue
		}
		for _, task := range dirs {
			if !task.IsDir() {
				continue
			}
			data, ok := d.readRegular(filepath.Join(tasks, task.Name(), "stop-check.json"))
			if !ok {
				continue
			}
			check := d.decodeRow("reports", data)
			if check == nil {
				continue
			}
			if at, ok := d.rowTime("reports", check, "checked_at"); !ok || !d.inWindow(at) {
				continue
			}
			path := filepath.Join(tasks, task.Name(), "report.json")
			if data, ok = d.readRegular(path); !ok {
				continue
			}
			var report map[string]any
			if err := json.Unmarshal(data, &report); err != nil {
				// not "unread": a report that is fixed gets a new stop check and is picked up then
				d.note("skipped %s: %v", path, err)
				continue
			}
			for _, field := range []string{"lessons", "deviations", "residual_risk"} {
				values, _ := report[field].([]any)
				for _, v := range values {
					if s, _ := v.(string); strings.TrimSpace(s) != "" {
						d.Lessons = append(d.Lessons, lesson{filepath.Base(repoDir), task.Name(), field, maskHiding(maskSecrets, d.hide, repo.CollapseSpace(strings.TrimSpace(s)))})
						d.Totals.Lessons++
					}
				}
			}
		}
	}
}
