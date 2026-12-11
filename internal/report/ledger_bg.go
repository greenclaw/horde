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
// A subagent's call is notified only in <transcript without .jsonl>/subagents/agent-<agent id>.jsonl (the event's
// transcript_path is the parent's), and after /clear the notification lands in the new session's transcript, a
// sibling file in the same directory (probe 2026-12-11).

type bgEnd struct {
	proven bool   // status completed and exit code 0
	why    string // otherwise: what the notification said
}

var (
	toolUseIDRe = regexp.MustCompile(`<tool-use-id>([^<\n]+)</tool-use-id>`)
	statusRe    = regexp.MustCompile(`<status>([^<\n]+)</status>`)
	bgExitRe    = regexp.MustCompile(`exit code (-?\d+)\)?$`)
	bgCloseRe   = regexp.MustCompile(`</summary>\s*</task-notification>`)
)

// resolveBackground turns every bg row whose session holds a completion with exit code 0 for the row's own
// tool_use_id into a row with exit 0 that is no longer bg, so every rule of a foreground row (command, tree,
// freshness from the row's time, the call's start) applies to it unchanged. Any other bg row stays a non-pass and
// gets bgWhy for its refusal. Each transcript is read once.
func resolveBackground(entries []Entry) {
	ends := map[string]map[string]bgEnd{}
	load := func(p string) map[string]bgEnd {
		byID, read := ends[p]
		if !read {
			byID = backgroundEnds(p)
			ends[p] = byID
		}
		return byID
	}
	for i := range entries {
		e := &entries[i]
		if !e.BG || !e.OK || e.Exit != nil {
			continue
		}
		if e.ID == "" || e.Transcript == "" {
			e.bgWhy = "the row has no call id, transcript or start time"
			continue
		}
		readable, found := false, false
		var end bgEnd
		for _, p := range transcriptsFor(*e) {
			if byID := load(p); byID != nil {
				readable = true
				if end, found = byID[e.ID]; found {
					break
				}
			}
		}
		switch {
		case !readable:
			e.bgWhy = "its transcript could not be read"
		case !found:
			e.bgWhy = "no transcript of its session has a completion for this call; a stopped or still running task has none"
		case end.proven:
			e.BG, e.Exit = false, new(int)
		default:
			e.bgWhy = end.why
		}
	}
}

var agentIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// transcriptsFor lists where the row's completion can be: a subagent's own transcript, the row's transcript, then
// the other transcripts of that directory written since the call started (a /clear moves the session to a new one).
// A tool_use_id names one call, and only rows Claude Code wrote for a notification count, so a wider search cannot
// credit another call. ponytail: one directory listing per row that lacks a proof; cache it if that ever shows.
func transcriptsFor(e Entry) []string {
	var out []string
	if agentIDRe.MatchString(e.Agent) {
		out = append(out, filepath.Join(strings.TrimSuffix(e.Transcript, ".jsonl"), "subagents", "agent-"+e.Agent+".jsonl"))
	}
	out = append(out, e.Transcript)
	dir := filepath.Dir(e.Transcript)
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		p := filepath.Join(dir, f.Name())
		if info, err := f.Info(); err == nil && info.Mode().IsRegular() && filepath.Ext(p) == ".jsonl" && p != e.Transcript && !info.ModTime().Before(e.TS) {
			out = append(out, p)
		}
	}
	return out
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
// line: text a model or a tool printed (assistant rows, tool results), a queue-operation copy or a person's prompt
// never counts.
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
			Type        string `json:"type"`
			CommandMode string `json:"commandMode"`
			Prompt      string `json:"prompt"`
			Origin      origin `json:"origin"`
		} `json:"attachment"`
	}
	if json.Unmarshal(line, &m) != nil {
		return ""
	}
	switch {
	case m.Type == "user" && m.Origin.Kind == "task-notification":
		s, _ := m.Message.Content.(string)
		return s
	case m.Type == "attachment" && m.Attachment.Type == "queued_command" && m.Attachment.CommandMode == "task-notification" &&
		m.Attachment.Origin.Kind == "task-notification":
		return m.Attachment.Prompt
	}
	return ""
}

// parseNotification reads the first notification of text. The id and status come before <summary>, the only part
// that holds the command's own text, and the summary ends at the notification's closing tags (any whitespace, \r\n
// included, between them); text after them is ignored.
// ponytail: one notification per message, as the probe saw; a batched second one stays unproven, never misread.
func parseNotification(text string) (id string, end bgEnd, ok bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "<task-notification>") {
		return "", end, false
	}
	head, rest, found := strings.Cut(text, "<summary>")
	closing := bgCloseRe.FindStringIndex(rest)
	idm, stm := toolUseIDRe.FindStringSubmatch(head), statusRe.FindStringSubmatch(head)
	if !found || closing == nil || idm == nil || stm == nil {
		return "", end, false
	}
	summary := rest[:closing[0]]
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
