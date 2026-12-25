package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
)

var claudeIDRe = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// LaunchTranscript names the session's Claude transcript: agent-deck's transcript_path, else the one file
// <claude config dir>/projects/*/<claude session id>.jsonl. agent-deck names no path for a session that never got a
// message (observed 2026-12-14, v1.16.45), and Claude writes that file only with the first message: no file, no line.
// known is false when neither the path nor a Claude session id is there.
func LaunchTranscript(path, claudeID string) (string, bool, error) {
	if path != "" {
		return path, true, nil
	}
	if !claudeIDRe.MatchString(claudeID) {
		return "", false, nil
	}
	dir, err := repo.ClaudeConfigDir()
	if err != nil {
		return "", false, err
	}
	matches, err := filepath.Glob(filepath.Join(dir, "projects", "*", claudeID+".jsonl"))
	if err != nil || len(matches) > 1 {
		return "", false, fmt.Errorf("transcript of Claude session %s: %d files (%v)", claudeID, len(matches), err)
	}
	if len(matches) == 0 {
		return "", true, nil
	}
	return matches[0], true, nil
}

// TranscriptHasLine reports whether a main-chain user message of the Claude transcript holds line. A missing or
// unnamed transcript holds nothing yet (a session that got no message may have none).
func TranscriptHasLine(path, line string) (bool, error) {
	if path == "" {
		return false, nil
	}
	found := false
	err := repo.EachLine(path, make([]byte, 1<<20), func(b []byte) bool {
		if !bytes.Contains(b, []byte(`"user"`)) {
			return true
		}
		var e struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				Content any `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(b, &e) != nil || e.Type != "user" || e.IsSidechain {
			return true
		}
		found = strings.Contains(userText(e.Message.Content), line)
		return !found
	})
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return found, err
}

// userText is a message's text: a string, or the text of its blocks.
func userText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	var parts []string
	blocks, _ := content.([]any)
	for _, b := range blocks {
		if m, ok := b.(map[string]any); ok {
			if t, ok := m["text"].(string); ok {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n")
}
