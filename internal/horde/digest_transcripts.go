package horde

// Counting rules shared with an independent reference implementation (LOOP-1 counting-spec.md): events are
// counted by their own timestamp and once per id over all files of a side. File modification times are never used,
// so every file of the side is read, line by line.

import (
	"bufio"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"horde/internal/repo"
)

const (
	eventRefusal = "refusal"
	eventStop    = "stop"

	maxLine = 256 << 20 // a longer transcript line is reported as unreadable
)

type group struct {
	Event    string   `json:"event"`
	Total    int      `json:"total"`
	Main     int      `json:"main"`
	Subagent int      `json:"subagent"`
	Workflow int      `json:"workflow"`
	Previous int      `json:"previous"` // the same length of time immediately before since
	Samples  []string `json:"samples,omitempty"`
}

// agent kinds, in the order that breaks a timestamp tie: a copy of a main session's row is the main session's.
const (
	kindMain = iota
	kindSubagent
	kindWorkflow
)

type eventID struct{ event, id string }

type occurrence struct {
	at      time.Time
	kind    int
	file    string
	key     string
	trigger string // refusals: what the sample must show
}

// rowEvent is one event found in a row.
type rowEvent struct {
	id           eventID
	key, trigger string
}

var (
	// A tool name is word characters (MCP names add "-"), so a quoted "PreToolUse:<Tool> hook error" is not one.
	// A refusal is the prefix opening the result, right after <tool_use_error>, or right after "Permission denied for <Tool>: "
	// (also inside a script result's <refused> block or message field); the same words mid-text, in a file a tool read,
	// a diff or grep output, are not one (DIGEST-LABEL).
	refusalRe  = regexp.MustCompile(`(?:\A|<tool_use_error>|Permission denied for [\w-]+: )PreToolUse:([\w-]+) hook error: `)
	backtickRe = regexp.MustCompile("`([^`]*)`")
)

// collapseSpace replaces every run of whitespace with one space; it does not trim.
func collapseSpace(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	if space {
		b.WriteByte(' ')
	}
	return b.String()
}

func refusalKey(tool, reason string) string {
	reason = collapseSpace(backtickRe.ReplaceAllLiteralString(reason, "`…`"))
	reason, _, _ = strings.Cut(reason, ". ")
	return tool + ": " + firstRunes(reason, 160)
}

// eachLine calls fn for every line of a file until it returns false; the slice is valid only during the call.
func eachLine(path string, buf []byte, fn func([]byte) bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(buf, maxLine)
	for sc.Scan() && fn(sc.Bytes()) {
	}
	return sc.Err()
}

// partsText is a message or tool_result content as text: a string, or its text parts.
func partsText(content any) []string {
	if s, ok := content.(string); ok {
		return []string{s}
	}
	var parts []string
	blocks, _ := content.([]any)
	for _, b := range blocks {
		if m, ok := b.(map[string]any); ok && m["type"] == "text" {
			s, _ := m["text"].(string)
			parts = append(parts, s)
		}
	}
	return parts
}

// rowEvents finds the events of one transcript row.
func rowEvents(row map[string]any, add func(rowEvent)) {
	content := repo.Nested(row, "message", "content")
	blocks, _ := content.([]any)
	for _, b := range blocks {
		item, ok := b.(map[string]any)
		if !ok || item["type"] != "tool_result" {
			continue
		}
		text := strings.Join(partsText(item["content"]), "")
		// A script result lists a refused call twice: in its <refused> block and again as "[error] …" in the output.
		// With a block, only the block counts.
		if i := strings.Index(text, "<refused>"); i >= 0 {
			text, _, _ = strings.Cut(text[i+len("<refused>"):], "</refused>")
		}
		for i, m := range refusalRe.FindAllStringSubmatchIndex(text, -1) {
			reason, _, _ := strings.Cut(text[m[1]:], "\n")
			reason = strings.TrimRight(reason, `",.`) // the same refusal quoted in a script result (refused: "…." / message: "…",) gets the same label
			id := repo.Str(item, "tool_use_id")
			if i > 0 { // several refused calls in one script result: one event each
				id += "#" + strconv.Itoa(i)
			}
			add(rowEvent{eventID{eventRefusal, id}, refusalKey(text[m[2]:m[3]], reason), triggerOf(reason)})
		}
	}
	if row["type"] != "user" || row["isMeta"] != true {
		return
	}
	parts := partsText(content)
	if len(parts) == 0 {
		return
	}
	rest, ok := strings.CutPrefix(parts[0], "Stop hook feedback:\n")
	if !ok {
		return
	}
	if strings.HasPrefix(rest, "New session messages") { // agent-deck's inbox delivery, not a refusal
		return
	}
	second, _, _ := strings.Cut(rest, "\n")
	second, _, _ = strings.Cut(second, ":")
	add(rowEvent{id: eventID{eventStop, repo.Str(row, "uuid")}, key: "Stop: " + firstRunes(collapseSpace(second), 80)})
}

type sessionLog struct{ path, folder string } // folder: the first path component, the encoded cwd

// transcriptFiles lists the transcript files of both sides; which side a file is on is decided when it is read.
// Symlinks are not followed. A folder that cannot be listed is the problem of the side its name says.
func (d *digest) transcriptFiles(rule workRule, root string) ([]sessionLog, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []sessionLog
	for _, e := range entries {
		_ = filepath.WalkDir(filepath.Join(root, e.Name()), func(path string, de fs.DirEntry, err error) error {
			switch {
			case errors.Is(err, os.ErrNotExist): // cleaned up while we were walking
			case err != nil:
				if sideOf(rule.folder(e.Name())) == d.Side {
					d.cannotRead("cannot read %s: %v", path, err)
				}
			case de.Type().IsRegular() && strings.HasSuffix(path, ".jsonl"):
				files = append(files, sessionLog{path, e.Name()})
			}
			return nil
		})
	}
	return files, nil
}

func agentKind(rel string) int {
	rel = "/" + filepath.ToSlash(rel)
	switch {
	case strings.Contains(rel, "/subagents/workflows/"):
		return kindWorkflow
	case strings.Contains(rel, "/subagents/"):
		return kindSubagent
	}
	return kindMain
}

// mayHoldEvent is the cheap test that spares decoding every row.
func mayHoldEvent(line []byte) bool {
	return bytes.Contains(line, []byte("hook error")) || bytes.Contains(line, []byte("Stop hook feedback:"))
}

func (d *digest) readTranscripts(home string) error {
	root := filepath.Join(home, ".claude", "projects")
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	rule := newWorkRule(home)
	files, err := d.transcriptFiles(rule, root)
	if err != nil {
		return err
	}
	buf := make([]byte, 1<<20)
	events := map[eventID]occurrence{} // the earliest occurrence of every id
	for _, f := range files {
		cwd, found, err := firstCwd(f.path, buf)
		work := rule.folder(f.folder)
		if found {
			work = rule.cwd(cwd)
		}
		if sideOf(work) != d.Side {
			continue
		}
		rel, _ := filepath.Rel(root, f.path)
		if err == nil {
			err = d.readEvents(f.path, agentKind(rel), buf, events)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			d.cannotRead("cannot read %s: %v", f.path, err)
		}
	}
	d.countEvents(events, buf)
	return nil
}

// readEvents merges the events of one transcript into events, keeping the earliest occurrence of each id.
func (d *digest) readEvents(path string, kind int, buf []byte, events map[eventID]occurrence) error {
	return eachLine(path, buf, func(line []byte) bool {
		if !mayHoldEvent(line) {
			return true
		}
		row := d.decodeRow("transcripts", line)
		if row == nil {
			return true
		}
		var found []rowEvent
		rowEvents(row, func(e rowEvent) { found = append(found, e) })
		if len(found) == 0 {
			return true
		}
		at, ok := d.rowTime("transcripts", row, "timestamp")
		if !ok {
			if row["type"] == "api-request-blob" {
				d.skip("transcripts").blobs++
			}
			return true
		}
		for _, e := range found {
			old, seen := events[e.id]
			if e.id.id != "" && (!seen || at.Before(old.at) || at.Equal(old.at) && kind < old.kind) {
				events[e.id] = occurrence{at: at, kind: kind, file: path, key: e.key, trigger: e.trigger}
			}
		}
		return true
	})
}

// countEvents builds the groups from the deduplicated events and samples the refused commands.
func (d *digest) countEvents(events map[eventID]occurrence, buf []byte) {
	prevSince := d.Since.Add(-d.Until.Sub(d.Since))
	previous := map[string]int{}
	wanted := map[string]map[string]occurrence{} // file -> tool_use id of a refusal in the window
	for id, o := range events {
		switch {
		case !o.at.Before(d.Since) && o.at.Before(d.Until):
			g := d.Groups[o.key]
			if g == nil {
				g = &group{Event: id.event}
				d.Groups[o.key] = g
			}
			g.Total++
			switch o.kind {
			case kindMain:
				g.Main++
			case kindSubagent:
				g.Subagent++
			default:
				g.Workflow++
			}
			if id.event == eventStop {
				d.Totals.Stop++
				continue
			}
			d.Totals.Refusals++
			if wanted[o.file] == nil {
				wanted[o.file] = map[string]occurrence{}
			}
			wanted[o.file][id.id] = o
		case !o.at.Before(prevSince) && o.at.Before(d.Since):
			previous[o.key]++
			if id.event == eventStop {
				d.Totals.StopPrevious++
			} else {
				d.Totals.RefusalsPrevious++
			}
		}
	}
	for key, g := range d.Groups {
		g.Previous = previous[key]
	}
	cands := map[string][]sampleCand{}
	for file, ids := range wanted {
		if err := collectCommands(file, buf, ids, cands); err != nil && !errors.Is(err, os.ErrNotExist) {
			d.cannotRead("cannot read %s: %v", file, err)
		}
	}
	for key, c := range cands {
		d.Groups[key].Samples = pickSamples(c, d.shown)
	}
}
