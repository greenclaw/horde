package digest

// Counting rules shared with an independent reference implementation (LOOP-1 counting-spec.md): events are
// counted by their own timestamp and once per id over all files of a side. File modification times are never used,
// so every file of the side is read, line by line.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

const (
	eventRefusal = "refusal"
	eventStop    = "stop"
)

// refusedPrefix opens the error result of a refused call, before the words of whatever refused it.
const refusedPrefix = `\A(?:<tool_use_error>)?(?:Permission denied for ([\w-]+): )?` // captures the wrapper's tool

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
	key     string // what events are grouped by
	label   string // the group's printed name, cut from the whole text
	trigger string // refusals: what the sample must show
	tool    string // denials: the tool the result names, for a call that is not found
}

// rowEvent is one event found in a row.
type rowEvent struct {
	id                 eventID
	key, trigger, tool string
	prefix, full       string // the printed name is prefix and full cut to width
	width              int
}

var (
	// A tool name is word characters (MCP names add "-"), so a quoted "PreToolUse:<Tool> hook error" is not one.
	// A refusal opens the refused call's own error result, bare or after <tool_use_error> and "Permission denied for <Tool>: ".
	// The same words in a successful result, or later in any result, are quoted
	// text (a script's output, a file read, a report); a script's refused inner call has a row of its own (DIGEST-QUOTE).
	refusalRe  = regexp.MustCompile(refusedPrefix + `PreToolUse:([\w-]+) hook error: `)
	backtickRe = regexp.MustCompile("`([^`]*)`")
)

// refusalText is what a refusal's group is named by, before the cut to refusalLen.
func refusalText(reason string) string {
	reason = repo.CollapseSpace(backtickRe.ReplaceAllLiteralString(reason, "`…`"))
	reason, _, _ = strings.Cut(reason, ". ")
	return reason
}

const (
	refusalLen = 160
	stopLen    = 80
)

// grouped is an event of a group whose name is prefix and full cut to width.
func grouped(event, id, prefix, full string, width int) rowEvent {
	return rowEvent{id: eventID{event, id}, key: prefix + repo.FirstRunes(full, width), prefix: prefix, full: full, width: width}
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
		if !ok || item["type"] != "tool_result" || item["is_error"] != true {
			continue
		}
		text := strings.Join(partsText(item["content"]), "")
		m := refusalRe.FindStringSubmatchIndex(text)
		if m == nil {
			if class, tool := deniedClass(text); class != "" {
				add(rowEvent{id: eventID{eventDenied, repo.Str(item, "tool_use_id")}, key: class, tool: tool})
			}
			continue
		}
		reason, _, _ := strings.Cut(text[m[1]:], "\n")
		reason, _, _ = strings.Cut(reason, "</tool_use_error>")
		// a reason can carry HTML entities, one quoting another twice: one refusal, one label
		for plain := html.UnescapeString(reason); plain != reason; plain = html.UnescapeString(reason) {
			reason = plain
		}
		reason = strings.TrimRight(reason, `",.`)
		e := grouped(eventRefusal, repo.Str(item, "tool_use_id"), text[m[4]:m[5]]+": ", refusalText(reason), refusalLen)
		e.trigger = triggerOf(reason)
		add(e)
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
	add(grouped(eventStop, repo.Str(row, "uuid"), "Stop: ", repo.CollapseSpace(second), stopLen))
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

// a row holding none of these holds no event; "ermitted" covers the sandbox's words in any usual case
var eventMarks = [][]byte{[]byte("hook error"), []byte("Stop hook feedback:"), []byte("been denied"),
	[]byte("denied by your permission settings"), []byte("by a deny rule"), []byte("ermitted"), []byte("ERMITTED"), []byte("readonly database")}

// mayHoldEvent is the cheap test that spares decoding every row.
func mayHoldEvent(line []byte) bool {
	return slices.ContainsFunc(eventMarks, func(mark []byte) bool { return bytes.Contains(line, mark) })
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
	return repo.EachLine(path, buf, func(line []byte) bool {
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
				label := ""
				if e.id.event != eventDenied { // a denial is named once its call is read
					label = keyLabel(d.hide, e.prefix, e.full, e.width)
				}
				events[e.id] = occurrence{at: at, kind: kind, file: path, key: e.key, label: label, trigger: e.trigger, tool: e.tool}
			}
		}
		return true
	})
}

// countEvents builds the groups from the deduplicated events and samples the refused and denied commands.
func (d *digest) countEvents(events map[eventID]occurrence, buf []byte) {
	prevSince := d.Since.Add(-d.Until.Sub(d.Since))
	d.keyDenied(events, prevSince, buf)
	// a hook's reason can read like a denial's key, so a group is its event and its text
	type groupID struct{ event, key string }
	groups, previous := map[groupID]*group{}, map[groupID]int{}
	// One name per group, from the window's events. They can differ behind the cut: a hidden name wins, else the least.
	labels := map[groupID]string{}
	groupOf := map[string]*group{} // tool_use id -> the group of a refused or denied call in the window
	t := &d.Totals
	totals := map[string]struct{ now, before *int }{
		eventRefusal: {&t.Refusals, &t.RefusalsPrevious},
		eventStop:    {&t.Stop, &t.StopPrevious},
		eventDenied:  {&t.Denied, &t.DeniedPrevious},
	}
	wanted := map[string]map[string]occurrence{} // file -> tool_use id of a refused or denied call in the window
	for id, o := range events {
		switch {
		case !o.at.Before(d.Since) && o.at.Before(d.Until):
			g := groups[groupID{id.event, o.key}]
			if g == nil {
				g = &group{Event: id.event}
				groups[groupID{id.event, o.key}] = g
			}
			g.Total++
			k := groupID{id.event, o.key}
			if l := labels[k]; l == "" || o.label == hiddenText || l != hiddenText && o.label < l {
				labels[k] = o.label
			}
			switch o.kind {
			case kindMain:
				g.Main++
			case kindSubagent:
				g.Subagent++
			default:
				g.Workflow++
			}
			*totals[id.event].now++
			if id.event == eventStop {
				continue
			}
			if wanted[o.file] == nil {
				wanted[o.file] = map[string]occurrence{}
			}
			wanted[o.file][id.id] = o
			groupOf[id.id] = g
		case !o.at.Before(prevSince) && o.at.Before(d.Since):
			previous[groupID{id.event, o.key}]++
			*totals[id.event].before++
		}
	}
	cands := map[*group][]sampleCand{}
	for file, ids := range wanted {
		d.readCalls(file, buf, ids, func(id string, o occurrence, _ string, input json.RawMessage) {
			command, g := commandOf(input), groupOf[id]
			// what was denied to a file tool is its path; the content it carried stays out
			fields := rawObject(input)
			if path := cmp.Or(rawString(fields["file_path"]), rawString(fields["notebook_path"])); path != "" && g.Event == eventDenied {
				command = path
			}
			if command != "" {
				cands[g] = append(cands[g], newSample(o, id, command, d.hide))
			}
		})
	}
	// the text alone names a group in the output; where two events have the same one, the later is told apart
	ids := slices.SortedFunc(maps.Keys(groups), func(a, b groupID) int { return cmp.Compare(a.key, b.key) })
	for _, event := range []string{eventRefusal, eventDenied, eventStop} {
		for _, id := range ids {
			if id.event != event {
				continue
			}
			g := groups[id]
			g.Previous, g.Samples = previous[id], pickSamples(cands[g], d)
			base := labels[id]
			if d.Groups[base] != nil && base != hiddenText {
				base += " (" + event + ")"
			}
			name := base
			for n := 2; d.Groups[name] != nil; n++ {
				name = fmt.Sprintf("%s (%d)", base, n)
			}
			d.Groups[name] = g
		}
	}
}
