package digest

// Fix rounds by executor model and change size: one cumulative table over every task of the side that has a
// report.json (not limited to the digest window). It carries counts only, no paths. The same pass keeps the texts of
// the [brief] findings of the window (d.BriefFindings).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/repo"
)

var (
	briefModelWordRe = regexp.MustCompile(`(?m)^Model:[ \t]*(\S+)`)
	briefMethodRe    = regexp.MustCompile(`(?m)^Methodology:[ \t]*(\S+)`)
	gateRoundRe      = regexp.MustCompile(`^# Fix round [0-9]+: every finding of the reviews of \S+, written by horde gate\n`) // gate.FixRoundHeader
	leadRoundRe      = regexp.MustCompile(`^# Fix round [0-9]+: a failed lead check on \S+, written by horde gate\n`)          // gate.LeadCheckRoundHeader
	reviewLabelRe    = regexp.MustCompile(`^- \[review\] `)                                                                    // the only label the gate writes in a review round
	leadLabelRe      = regexp.MustCompile(`^- \[(?:smoke|docs|check)\] `)                                                      // the labels the gate writes in a lead-check round
	roundLabelRe     = regexp.MustCompile(`^\s*(?:(?:[-*]|[0-9]+\.)\s+)?\[(brief|fix|execution|review|smoke|docs|check)\]`)
	anyLabelRe       = regexp.MustCompile(`^\s*(?:(?:[-*]|[0-9]+\.)\s+)?\[[a-z-]+\]`) // also a label the table does not count, such as [owner]
)

// roundsRow is one model x size x methodology cell.
type roundsRow struct {
	Model         string  `json:"model"`
	Size          string  `json:"size"`
	Methodology   string  `json:"methodology"`
	Tasks         int     `json:"tasks"`
	MeanRounds    float64 `json:"mean_rounds"`
	Rounds3       int     `json:"tasks_with_3_rounds"`
	Brief         int     `json:"brief"`
	Fix           int     `json:"fix"`
	Execution     int     `json:"execution"`
	Review        int     `json:"review"`         // a finding of a round horde gate wrote
	LeadCheck     int     `json:"lead_check"`     // a failed lead check before ship ([smoke], [docs], [check])
	MedianMinutes *int    `json:"median_minutes"` // nil: no task of the cell has a time
	NoTime        int     `json:"no_time"`
}

// briefFinding is the first line of a finding the lead laid to the brief.
type briefFinding struct {
	Repo string `json:"repo"`
	Task string `json:"task"`
	Text string `json:"text"`
}

type roundsAcc struct {
	roundsRow
	rounds int
	spans  []int
}

func sizeBucket(files int) string {
	switch {
	case files < 0:
		return "unknown"
	case files <= 2:
		return "0-2"
	case files <= 6:
		return "3-6"
	}
	return ">=7"
}

// readTaskFile reads a regular file of a task; a missing file is nothing, an unreadable one is a note.
func (d *digest) readTaskFile(path string) ([]byte, bool) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	if err == nil && !fi.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	var data []byte
	if err == nil {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		d.note("skipped %s: %v", path, err)
		return nil, false
	}
	return data, true
}

func mtime(path string) (time.Time, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

func firstMtime(dir string, names ...string) (time.Time, bool) {
	for _, n := range names {
		if t, ok := mtime(filepath.Join(dir, n)); ok {
			return t, true
		}
	}
	return time.Time{}, false
}

// readRounds fills d.Rounds from every task of repos that has a report.json.
func (d *digest) readRounds(repos []string) {
	cells := map[[3]string]*roundsAcc{}
	for _, repoDir := range repos {
		tasks := filepath.Join(repoDir, ".horde", "tasks")
		dirs, err := os.ReadDir(tasks)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				d.note("skipped %s: %v", tasks, err)
			}
			continue
		}
		for _, task := range dirs {
			if task.IsDir() {
				d.addRoundsTask(cells, filepath.Join(tasks, task.Name()))
			}
		}
	}
	d.Rounds = []roundsRow{}
	for _, c := range cells {
		c.MeanRounds = float64(c.rounds) / float64(c.Tasks)
		if len(c.spans) > 0 {
			slices.Sort(c.spans)
			m := (c.spans[(len(c.spans)-1)/2] + c.spans[len(c.spans)/2] + 1) / 2
			c.MedianMinutes = &m
		}
		d.Rounds = append(d.Rounds, c.roundsRow)
	}
	sort.Slice(d.Rounds, func(i, j int) bool {
		a, b := d.Rounds[i], d.Rounds[j]
		if a.Model != b.Model {
			return a.Model < b.Model
		}
		if a.Size != b.Size {
			return a.Size < b.Size
		}
		return a.Methodology < b.Methodology
	})
}

func (d *digest) addRoundsTask(cells map[[3]string]*roundsAcc, dir string) {
	reportData, ok := d.readTaskFile(filepath.Join(dir, "report.json"))
	if !ok { // no row in the table; the [brief] findings of its rounds are read all the same
		cells = map[[3]string]*roundsAcc{}
	}
	size := "unknown"
	var report struct {
		ChangedFiles *[]any `json:"changed_files"`
	}
	if json.Unmarshal(reportData, &report) == nil && report.ChangedFiles != nil {
		size = sizeBucket(len(*report.ChangedFiles))
	}
	model, method := "unknown", "unknown"
	if b, ok := d.readTaskFile(filepath.Join(dir, "brief.md")); ok {
		if m := briefModelWordRe.FindSubmatch(b); m != nil {
			model = string(m[1])
		}
		if m := briefMethodRe.FindSubmatch(b); m != nil && slices.Contains([]string{"dev", "ultra-dev", "research", "review"}, string(m[1])) {
			method = string(m[1])
		}
	}
	sent := map[string]time.Time{} // when a file of the task was first sent, by its name
	if s, ok := d.readTaskFile(filepath.Join(dir, "sends.jsonl")); ok {
		for _, line := range bytes.Split(s, []byte("\n")) {
			var row struct{ Kind, Result, Model, File, At string }
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			if err := json.Unmarshal(line, &row); err != nil {
				d.note("skipped a row of %s: %v", filepath.Join(dir, "sends.jsonl"), err)
				continue
			}
			name := filepath.Base(row.File)
			if at, err := time.Parse(time.RFC3339, row.At); err == nil && sent[name].IsZero() {
				sent[name] = at
			}
			if row.Kind == "model" && strings.HasPrefix(row.Result, "switched") {
				if row.Model == "" { // rows written before the model key was always set were opus switches
					row.Model = "opus"
				}
				model += "->" + row.Model
			}
		}
	}
	key := [3]string{model, size, method}
	c := cells[key]
	if c == nil {
		c = &roundsAcc{roundsRow: roundsRow{Model: model, Size: size, Methodology: method}}
		cells[key] = c
	}
	c.Tasks++
	rounds := 0
	entries, err := os.ReadDir(dir)
	if err != nil {
		d.cannotRead("cannot read the fix rounds of %s: %v", dir, err)
	}
	for _, e := range entries {
		if !executor.FixRoundRe.MatchString(e.Name()) {
			continue
		}
		rounds++
		at, ok := sent[e.Name()]
		if !ok { // a round given to a subagent has no row
			at, ok = mtime(filepath.Join(dir, e.Name()))
		}
		inWindow := ok && d.inWindow(at)
		read := d.readTaskFile
		if inWindow { // its findings must stay unseen when it cannot be read
			read = d.readRegular
		}
		data, ok := read(filepath.Join(dir, e.Name()))
		if !ok {
			continue
		}
		// a round horde gate wrote quotes reviewers (also unindented, a lead-in before F1) or the lead: only the labels the
		// gate writes for that kind of round count
		own := (*regexp.Regexp)(nil)
		switch {
		case gateRoundRe.Match(data):
			own = reviewLabelRe
		case leadRoundRe.Match(data):
			own = leadLabelRe
		}
		lines := bytes.Split(data, []byte("\n"))
		for i, line := range lines {
			switch m := roundLabelRe.FindSubmatch(line); {
			case m == nil, own != nil && !own.Match(line):
			case string(m[1]) == "brief":
				c.Brief++
				if inWindow { // hidden, then masked, then cut: each needs the whole line
					text := maskSecrets(d.shown(findingText(line[len(m[0]):], lines[i+1:])))
					d.BriefFindings = append(d.BriefFindings, briefFinding{filepath.Base(filepath.Join(dir, "..", "..", "..")), filepath.Base(dir), repo.OneLine(text, 200)})
				}
			case string(m[1]) == "fix":
				c.Fix++
			case string(m[1]) == "review":
				c.Review++
			case string(m[1]) == "smoke", string(m[1]) == "docs", string(m[1]) == "check":
				c.LeadCheck++
			default:
				c.Execution++
			}
		}
	}
	c.rounds += rounds
	if rounds >= 3 {
		c.Rounds3++
	}
	start, ok1 := firstMtime(dir, "launch.txt", "brief.md")
	end, ok2 := firstMtime(dir, "ship.json", "report.json")
	if span := end.Sub(start); ok1 && ok2 && span >= 0 {
		c.spans = append(c.spans, int(span.Round(time.Minute)/time.Minute))
	} else {
		c.NoTime++
	}
}

// findingText is the text behind a finding's label, else the next line that is not blank, unless that is a finding too.
func findingText(rest []byte, next [][]byte) string {
	for i, l := range append([][]byte{rest}, next...) {
		if i > 0 && anyLabelRe.Match(l) {
			break
		}
		if s := bytes.TrimSpace(l); len(s) > 0 {
			return string(s)
		}
	}
	return "(no text)"
}

func (d *digest) roundsText() string {
	if len(d.Rounds) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n## Fix rounds by executor model, change size and methodology (cumulative over every task with a report, not limited to the window)\n")
	fmt.Fprintf(&b, "model | size | methodology | tasks | mean rounds | >=3 rounds | [brief] | [fix] | [execution] | [review] | [lead check] | median min | no time\n")
	for _, r := range d.Rounds {
		med := "-"
		if r.MedianMinutes != nil {
			med = fmt.Sprint(*r.MedianMinutes)
		}
		fmt.Fprintf(&b, "%s | %s | %s | %d | %.2f | %d | %d | %d | %d | %d | %d | %s | %d\n", r.Model, r.Size, r.Methodology, r.Tasks, r.MeanRounds, r.Rounds3, r.Brief, r.Fix, r.Execution, r.Review, r.LeadCheck, med, r.NoTime)
	}
	return b.String()
}
