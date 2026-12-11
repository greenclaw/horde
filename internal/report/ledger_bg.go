package report

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// A Bash call Claude Code moved to the background (after its timeout, or run_in_background) gets no hook event when
// it ends. Its end is recorded in the session transcript as a task notification naming the call's tool_use_id, a
// status and a summary with the exit code (probe, Claude Code 2.1.345, 2026-12-11; hooks/testdata), either as a
// user turn or, when it arrived mid-turn, as a queued_command attachment, both with origin kind "task-notification":
//
//	<task-notification>
//	<task-id>bywnk0xtz</task-id>
//	<tool-use-id>toolu_018r...</tool-use-id>
//	<output-file>...</output-file>
//	<status>completed</status>
//	<summary>Background command "go test ./..." completed (exit code 0)</summary>
//	</task-notification>
//
// A failure reads <status>failed</status> and "failed with exit code 1"; a task stopped with TaskStop gets none.

type bgEnd struct {
	proven bool   // status completed and exit code 0
	why    string // otherwise: what the notification said
}

var (
	toolUseIDRe = regexp.MustCompile(`<tool-use-id>([^<\n]+)</tool-use-id>`)
	statusRe    = regexp.MustCompile(`<status>([^<\n]+)</status>`)
	bgExitRe    = regexp.MustCompile(`exit code (-?\d+)\)?$`)
)

// resolveBackground turns every bg row whose transcript holds a completion with exit code 0 for the row's own
// tool_use_id into a row with exit 0 that is no longer bg, so every rule of a foreground row (command, tree,
// freshness from the row's time, the call's start) applies to it unchanged. Any other bg row stays a non-pass and
// gets bgWhy for its refusal. Each transcript is read once.
func resolveBackground(entries []Entry) {
	ends := map[string]map[string]bgEnd{}
	for i := range entries {
		e := &entries[i]
		if !e.BG || !e.OK || e.Exit != nil {
			continue
		}
		if e.ID == "" || e.Transcript == "" {
			e.bgWhy = "the row names no call id or transcript"
			continue
		}
		byID, read := ends[e.Transcript]
		if !read {
			byID = backgroundEnds(e.Transcript)
			ends[e.Transcript] = byID
		}
		end, found := byID[e.ID]
		switch {
		case byID == nil:
			e.bgWhy = "its transcript could not be read"
		case !found:
			e.bgWhy = "its transcript has no completion for this call; a stopped or still running task has none"
		case end.proven:
			e.BG, e.Exit = false, new(int)
		default:
			e.bgWhy = end.why
		}
	}
}

// backgroundEnds reads the task notifications of one transcript by tool_use_id; nil when it cannot be read.
func backgroundEnds(path string) map[string]bgEnd {
	if !filepath.IsAbs(path) || filepath.Ext(path) != ".jsonl" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	byID := map[string]bgEnd{}
	r := bufio.NewReaderSize(f, 1<<16)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"task-notification"`)) {
			if id, end, ok := parseNotification(notificationText(line)); ok {
				if _, seen := byID[id]; !seen {
					byID[id] = end
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return byID
		}
		if err != nil {
			return nil
		}
	}
}

// notificationText is the text of a transcript line Claude Code wrote for a task notification, "" for any other
// line: text a model or a tool printed, or a person typed, has no task-notification origin.
func notificationText(line []byte) string {
	type origin struct {
		Kind string `json:"kind"`
	}
	var m struct {
		Type    string `json:"type"`
		Origin  origin `json:"origin"`
		Message struct {
			Content any `json:"content"`
		} `json:"message"`
		Attachment struct {
			Type   string `json:"type"`
			Prompt string `json:"prompt"`
			Origin origin `json:"origin"`
		} `json:"attachment"`
	}
	if json.Unmarshal(line, &m) != nil {
		return ""
	}
	switch {
	case m.Type == "user" && m.Origin.Kind == "task-notification":
		s, _ := m.Message.Content.(string)
		return s
	case m.Type == "attachment" && m.Attachment.Type == "queued_command" && m.Attachment.Origin.Kind == "task-notification":
		return m.Attachment.Prompt
	}
	return ""
}

// parseNotification reads the first notification of text. The id and status come before <summary>, the only part
// that holds the command's own text, and the summary ends at the notification's closing lines.
// ponytail: one notification per message, as the probe saw; a batched second one stays unproven, never misread.
func parseNotification(text string) (id string, end bgEnd, ok bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "<task-notification>") {
		return "", end, false
	}
	head, rest, found := strings.Cut(text, "<summary>")
	summary, _, closed := strings.Cut(rest, "</summary>\n</task-notification>")
	idm, stm := toolUseIDRe.FindStringSubmatch(head), statusRe.FindStringSubmatch(head)
	if !found || !closed || idm == nil || stm == nil {
		return "", end, false
	}
	if stm[1] == "completed" && strings.HasSuffix(summary, `" completed (exit code 0)`) {
		return idm[1], bgEnd{proven: true}, true
	}
	end.why = "it ended with status " + stm[1]
	if m := bgExitRe.FindStringSubmatch(summary); m != nil {
		end.why += ", exit code " + m[1]
	} else {
		end.why += ", no exit code"
	}
	return idm[1], end, true
}
