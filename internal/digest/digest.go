package digest

// Digest: a read-only, deterministic summary of recurring problems for ONE side of the work/personal boundary,
// handed to a triage agent. Only the requested side is counted and printed. The side of a transcript is recorded in
// its rows, so a transcript of the other side is opened up to its first row with a cwd (to its end when none has
// one); nothing from it is counted or printed. Repositories of the other side are not opened. A personal session can
// still handle work files: on the personal side every string of the output passes through one function that hides a
// line naming a path under $HOME/work.

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

//go:embed templates/triage.md
var triageMD string

const (
	digestUsage = "usage: horde digest [--side work|personal] [--since T] [--until T] [--all] [--json] [--prompt] [--premise-state FILE]\n       horde digest --triage [--side personal] | --plist"
	firstWindow = 14 * 24 * time.Hour
)

type digest struct {
	Side   string    `json:"side"`
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
	Totals struct {
		Premise          int `json:"premise"` // obsolete rules
		Refusals         int `json:"refusals"`
		RefusalsPrevious int `json:"refusals_previous"`
		Stop             int `json:"stop"`
		StopPrevious     int `json:"stop_previous"`
		Denied           int `json:"denied"` // calls stopped by a permission rule, or by the sandbox or system
		DeniedPrevious   int `json:"denied_previous"`
		LedgerRepeats    int `json:"ledger_repeats"`
		Feedback         int `json:"feedback"`
		Lessons          int `json:"lessons"`
	} `json:"totals"`
	Premise       []premiseRule     `json:"premise"` // every rule, the obsolete ones first
	Groups        map[string]*group `json:"groups"`  // refusal, denial and Stop-hook groups
	LedgerRepeats []ledgerRepeat    `json:"ledger_repeats"`
	Feedback      []feedbackKind    `json:"feedback"`
	BriefFindings []briefFinding    `json:"brief_findings"` // [brief] findings of the fix rounds in the window
	Lessons       []lesson          `json:"lessons"`
	Rounds        []roundsRow       `json:"rounds"` // cumulative, not limited to the window
	Notes         []string          `json:"notes"`  // what was skipped; none of it holds back the mark

	unkeyed string   // the note on denials left out, also shown on stdout when there is nothing else
	unread  []string // sources that could not be read: their events must stay unseen
	skips   map[string]*skipped
	hide    *regexp.Regexp // personal side: lines that must not be shown
}

// skipped counts the rows of one source that were left out.
type skipped struct{ notObject, noTime, blobs int }

func (d *digest) cannotRead(format string, a ...any) {
	d.unread = append(d.unread, fmt.Sprintf(format, a...))
}

func (d *digest) note(format string, a ...any) { d.Notes = append(d.Notes, fmt.Sprintf(format, a...)) }

func (d *digest) skip(source string) *skipped {
	if d.skips == nil {
		d.skips = map[string]*skipped{}
	}
	if d.skips[source] == nil {
		d.skips[source] = &skipped{}
	}
	return d.skips[source]
}

// decodeRow reads one JSON row leniently. A blank one is nothing; anything else that is not an object is counted.
func (d *digest) decodeRow(source string, data []byte) map[string]any {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	var row map[string]any
	if json.Unmarshal(data, &row) != nil || row == nil {
		d.skip(source).notObject++
		return nil
	}
	return row
}

// rowTime is the instant in a row's field; a row without a parseable one is counted.
func (d *digest) rowTime(source string, row map[string]any, field string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339, repo.Str(row, field))
	if err != nil {
		d.skip(source).noTime++
	}
	return at, err == nil
}

func (d *digest) noteSkips() {
	for _, source := range []string{"transcripts", "ledgers", "feedback", "reports"} {
		s := d.skips[source]
		if s == nil {
			continue
		}
		blobs := ""
		if source == "transcripts" {
			blobs = fmt.Sprintf(" (%d of them api-request-blob replays)", s.blobs)
		}
		d.note("skipped in %s: %d rows that are not a JSON object, %d events without a parseable timestamp%s", source, s.notObject, s.noTime, blobs)
	}
}

// collectDigest reads every source of d.Side for the window of d.
func collectDigest(d *digest, home, premiseState string) error {
	d.readPremise(home, premiseState)
	if err := d.readTranscripts(home); err != nil {
		return err
	}
	registered, err := repo.ReadRepos()
	if err != nil {
		return err
	}
	var repos []string
	relative := 0
	for _, r := range registered {
		switch {
		case !filepath.IsAbs(r):
			relative++
		case sideOf(isWork(home, r)) == d.Side:
			repos = append(repos, r)
		}
	}
	if relative > 0 {
		d.note("skipped %d registry paths that are not absolute", relative)
	}
	d.readLedgerRepeats(repos)
	d.readFeedback(home)
	d.readLessons(repos)
	d.readRounds(repos)
	d.noteSkips()
	return nil
}

func (d *digest) empty() bool {
	// rules that still hold are listed next to signals but are not one
	return d.Totals.Premise+len(d.Groups)+len(d.LedgerRepeats)+len(d.Feedback)+len(d.BriefFindings)+len(d.Lessons) == 0
}

func (d *digest) text() string {
	var b strings.Builder
	stamp := func(t time.Time) string { return t.Format(time.RFC3339) }
	if d.empty() {
		out := fmt.Sprintf("no new signals for %s since %s\n", d.Side, stamp(d.Since))
		if d.unkeyed != "" { // unlike other notes: these are signals, left out
			out += "note: " + d.unkeyed + "\n"
		}
		return out + d.roundsText()
	}
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	t := d.Totals
	line("horde digest: side %s", d.Side)
	line("window: %s .. %s (previous: the same length before it)", stamp(d.Since), stamp(d.Until))
	line("totals: premise %d obsolete of %d, refusals %d, denied %d, stop %d, ledger repeats %d, feedback %d, lessons %d",
		t.Premise, len(d.Premise), t.Refusals, t.Denied, t.Stop, t.LedgerRepeats, t.Feedback, t.Lessons)
	for _, n := range d.Notes {
		line("note: %s", n)
	}

	if len(d.Premise) > 0 {
		line("\n## Premise check (obsolete %d, holds %d)", t.Premise, len(d.Premise)-t.Premise)
		for _, r := range d.Premise {
			status := "OBSOLETE"
			if r.Holds {
				status = "HOLDS"
			}
			line("%s %s (claude %s, checked %s); output: %s", status, r.Rule, r.ClaudeVersion, r.At, r.Output)
		}
	}
	groups := func(event, title string, total, previous int) {
		var keys []string
		for k, g := range d.Groups {
			if g.Event == event {
				keys = append(keys, k)
			}
		}
		if len(keys) == 0 {
			return
		}
		sort.Slice(keys, func(i, j int) bool {
			a, b := d.Groups[keys[i]], d.Groups[keys[j]]
			if a.Total != b.Total {
				return a.Total > b.Total
			}
			return keys[i] < keys[j]
		})
		line("\n## %s (%d, previous window %d)", title, total, previous)
		for _, k := range keys {
			g := d.Groups[k]
			line("%s\n  total %d (main %d, subagent %d, workflow %d), previous %d", k, g.Total, g.Main, g.Subagent, g.Workflow, g.Previous)
			if event != eventStop && len(g.Samples) == 0 {
				line("  (no sample)")
			}
			for _, s := range g.Samples {
				line("  - %s", strings.ReplaceAll(s, "\n", "\n      "))
			}
		}
	}
	groups(eventRefusal, "PreToolUse refusals", t.Refusals, t.RefusalsPrevious)
	groups(eventDenied, "Permission, sandbox or system denials", t.Denied, t.DeniedPrevious)
	groups(eventStop, "Stop-hook feedback", t.Stop, t.StopPrevious)
	if len(d.LedgerRepeats) > 0 {
		line("\n## Ledger repeats (%d)", t.LedgerRepeats)
		for _, r := range d.LedgerRepeats {
			line("%s\n  runs %d, sessions %s", r.Command, r.Runs, strings.Join(r.Sessions, ", "))
		}
	}
	if len(d.Feedback) > 0 {
		line("\n## Feedback (%d)", t.Feedback)
		for _, k := range d.Feedback {
			line("%s: %d", k.Kind, k.Total)
			for _, r := range k.Latest {
				line("  - %s  %s", r.TS, r.Text)
			}
		}
	}
	if len(d.BriefFindings) > 0 { // above the lessons: capPrompt cuts from the bottom
		line("\n## [brief] findings of fix rounds (%d)", len(d.BriefFindings))
		for i, f := range d.BriefFindings {
			if i == 0 || f.Repo != d.BriefFindings[i-1].Repo {
				line("%s", f.Repo)
			}
			line("  - %s: %s", f.Task, f.Text)
		}
	}
	if len(d.Lessons) > 0 {
		line("\n## Report lessons (%d)", t.Lessons)
		for _, l := range d.Lessons {
			line("%s/%s %s: %s", l.Repo, l.Task, l.Field, l.Text)
		}
	}
	b.WriteString(d.roundsText())
	return b.String()
}

// readSeen is the end of the last digest of a side; ok is false before the first one.
func readSeen(path string) (t time.Time, ok bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return t, false, nil
	}
	if err != nil {
		return t, false, err
	}
	if t, err = time.Parse(time.RFC3339, strings.TrimSpace(string(data))); err != nil {
		return t, false, fmt.Errorf("%s: not an RFC 3339 instant (remove the file to start over): %w", path, err)
	}
	if t.After(time.Now()) {
		return t, false, fmt.Errorf("%s holds an instant in the future (%s): remove the file to start over", path, t.Format(time.RFC3339))
	}
	return t, true, nil
}

func RunDigest(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("digest", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	side := fs.String("side", "", "")
	since := fs.String("since", "", "")
	until := fs.String("until", "", "")
	all := fs.Bool("all", false, "")
	asJSON := fs.Bool("json", false, "")
	prompt := fs.Bool("prompt", false, "")
	premise := fs.String("premise-state", "", "")
	triage := fs.Bool("triage", false, "")
	plist := fs.Bool("plist", false, "")
	usage := func(why string) int {
		fmt.Fprintf(stderr, "horde: %s\n%s\n", why, digestUsage)
		return 64
	}
	switch err := fs.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprintln(stdout, digestUsage)
		return 0
	case err != nil:
		return usage(err.Error())
	case fs.NArg() > 0:
		return usage("unexpected argument " + fs.Arg(0))
	case *side != "" && *side != "work" && *side != "personal":
		return usage("--side is work or personal")
	case *all && *since != "":
		return usage("--all and --since exclude each other")
	case *asJSON && *prompt:
		return usage("--json and --prompt exclude each other")
	case (*triage || *plist) && *side == "work":
		return usage("--triage and --plist are personal-side only: a work-side triage would write work text into the shared feedback file")
	case *triage && *plist:
		return usage("--triage and --plist exclude each other")
	case (*triage || *plist) && (*since != "" || *until != "" || *all || *asJSON || *prompt || *premise != ""):
		return usage("--triage and --plist take no other flag but --side personal")
	}
	if *plist {
		text, err := digestPlist()
		if err != nil {
			fmt.Fprintln(stderr, "horde:", err)
			return 1
		}
		fmt.Fprint(stdout, text)
		return 0
	}
	if *triage {
		return runTriage(stdout, stderr)
	}
	d := &digest{Side: *side, Until: time.Now(), Premise: []premiseRule{}, Groups: map[string]*group{},
		LedgerRepeats: []ledgerRepeat{}, Feedback: []feedbackKind{}, BriefFindings: []briefFinding{}, Lessons: []lesson{}, Rounds: []roundsRow{}, Notes: []string{}}
	var err error
	if *until != "" {
		if d.Until, err = time.Parse(time.RFC3339, *until); err != nil {
			return usage("--until: " + err.Error())
		}
	}
	if *since != "" {
		if d.Since, err = time.Parse(time.RFC3339, *since); err != nil {
			return usage("--since: " + err.Error())
		}
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	if d.Side == "" {
		wd, err := os.Getwd()
		if err != nil {
			return fail(err)
		}
		d.Side = sideOf(isWork(home, wd))
	}
	if d.Side == "personal" {
		d.hide = workPathRe(home)
	}
	dir, err := repo.DataDir()
	if err != nil {
		return fail(err)
	}
	seenPath := filepath.Join(dir, "digest-"+d.Side+".seen")
	if *since == "" && !*all { // --all leaves Since at the zero time
		seen, ok, err := readSeen(seenPath)
		if err != nil {
			return fail(err)
		}
		if d.Since = d.Until.Add(-firstWindow); ok {
			d.Since = seen
		}
	}
	if d.Since.After(d.Until) {
		return usage(fmt.Sprintf("the window is empty: since %s is after until %s", d.Since.Format(time.RFC3339), d.Until.Format(time.RFC3339)))
	}
	if err := collectDigest(d, home, *premise); err != nil {
		return fail(err)
	}
	d.showAll(reflect.ValueOf(d)) // the last step before the digest is printed or encoded

	var out bytes.Buffer
	if *asJSON {
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(d); err != nil {
			return fail(err)
		}
	} else {
		if *prompt {
			out.WriteString(triageMD + "---\n")
		}
		out.WriteString(d.text())
	}
	if _, err := stdout.Write(out.Bytes()); err != nil {
		return fail(err)
	}
	for _, n := range slices.Concat(d.Notes, d.unread) {
		fmt.Fprintln(stderr, "horde:", d.shown(n))
	}
	moveMark := *since == "" && *until == "" && !*all
	if len(d.unread) > 0 {
		if moveMark {
			fmt.Fprintln(stderr, "horde: the digest is incomplete, so", seenPath, "was not moved")
		}
		return 1
	}
	if moveMark {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fail(err)
		}
		if err := repo.WriteAtomic(seenPath, []byte(d.Until.Format(time.RFC3339Nano)+"\n")); err != nil {
			return fail(err)
		}
	}
	return 0
}
