package mail

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
)

// SessionRecord holds the fields read from Claude Code's ~/.claude/sessions/<pid>.json.
// *.key files are never opened.
type SessionRecord struct {
	PID                 int    `json:"pid"`
	SessionID           string `json:"sessionId"`
	MessagingSocketPath string `json:"messagingSocketPath"`
	Tmux                string `json:"tmux"`
	ProcStart           string `json:"procStart"`
	Entrypoint          string `json:"entrypoint"`
}

// Overridable hooks for tests.
var (
	ManagedSettingsDir = func() string {
		if runtime.GOOS == "darwin" {
			return "/Library/Application Support/ClaudeCode"
		}
		return "/etc/claude-code"
	}
	ProcStartFn      = procStart
	ProcessAliveFn   = processAlive
	SendFrameTimeout = 5 * time.Second
	SendFrameLinger  = 150 * time.Millisecond
)

func procStart(pid int) (string, error) {
	out, err := exec.Command("ps", "-o", "lstart=", "-p", fmt.Sprintf("%d", pid)).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// crossSessionInboundAccepted returns true only when crossSessionInbound is "accept" in user or managed settings and
// no settings source says "hold", "refuse", or another non-accept value. Any unreadable or invalid existing file fails closed.
func crossSessionInboundAccepted() bool {
	var files []string
	if cfg, err := repo.ClaudeConfigDir(); err == nil {
		files = append(files, filepath.Join(cfg, "settings.json"))
	} else {
		return false
	}
	mdir := ManagedSettingsDir()
	files = append(files, filepath.Join(mdir, "managed-settings.json"))
	if entries, err := os.ReadDir(filepath.Join(mdir, "managed-settings.d")); err == nil {
		var names []string
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".json") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			files = append(files, filepath.Join(mdir, "managed-settings.d", n))
		}
	}
	accepted := false
	for _, f := range files {
		data, err := os.ReadFile(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false
		}
		var obj map[string]any
		if err := json.Unmarshal(data, &obj); err != nil {
			return false
		}
		raw, present := obj["crossSessionInbound"]
		if !present || raw == nil {
			continue
		}
		val, ok := raw.(string)
		if !ok {
			return false
		}
		switch val {
		case "accept":
			accepted = true
		case "hold", "refuse":
			return false
		default:
			if val != "" {
				return false
			}
		}
	}
	return accepted
}

// FindClaudeRecord reads Claude Code's session records anew and returns the unique live cli record whose tmux session
// matches agent-deck's tmux_session for targetID in profile.
func FindClaudeRecord(profile, targetID string) (SessionRecord, bool) {
	tmux, err := deck.TmuxSession(profile, targetID)
	if err != nil || tmux == "" {
		return SessionRecord{}, false
	}
	return findRecordForTmux(tmux)
}

func findRecordForTmux(tmuxSession string) (SessionRecord, bool) {
	cfg, err := repo.ClaudeConfigDir()
	if err != nil {
		return SessionRecord{}, false
	}
	sessDir := filepath.Join(cfg, "sessions")
	entries, err := os.ReadDir(sessDir)
	if err != nil {
		return SessionRecord{}, false
	}
	var matches []SessionRecord
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(sessDir, e.Name()))
		if err != nil {
			continue
		}
		var r SessionRecord
		if json.Unmarshal(data, &r) != nil {
			continue
		}
		if r.Entrypoint != "cli" {
			continue
		}
		sess, _, _ := strings.Cut(r.Tmux, ":")
		if sess != tmuxSession {
			continue
		}
		if r.PID <= 0 || !ProcessAliveFn(r.PID) {
			continue
		}
		if r.ProcStart != "" {
			got, err := ProcStartFn(r.PID)
			if err != nil || strings.TrimSpace(got) != strings.TrimSpace(r.ProcStart) {
				continue
			}
		}
		if r.SessionID == "" || r.MessagingSocketPath == "" {
			continue
		}
		matches = append(matches, r)
	}
	if len(matches) != 1 {
		return SessionRecord{}, false
	}
	return matches[0], true
}

func tryRingSocket(profile, targetID, line string) (bool, string) {
	if !crossSessionInboundAccepted() {
		return false, ""
	}
	rec, ok := FindClaudeRecord(profile, targetID)
	if !ok {
		return false, ""
	}
	if err := sendFrame(rec.MessagingSocketPath, rec.SessionID, line); err != nil {
		return false, ""
	}
	return true, rec.MessagingSocketPath
}

// sendFrame writes one userFrame JSON line with no auth line to socketPath (matching MAIL-CLAUDE's raw/poster.py).
func sendFrame(socketPath, sessionID, content string) error {
	if _, err := os.Stat(socketPath); err != nil {
		return err
	}
	conn, err := net.DialTimeout("unix", socketPath, SendFrameTimeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	frame := struct {
		MsgV      int    `json:"msgV"`
		MsgID     string `json:"msg_id"`
		Type      string `json:"type"`
		SessionID string `json:"session_id"`
		Message   struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
		Priority string `json:"priority"`
	}{
		MsgV:      1,
		MsgID:     newUUID(),
		Type:      "user",
		SessionID: sessionID,
		Priority:  "next",
	}
	frame.Message.Role = "user"
	frame.Message.Content = content
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(frame); err != nil {
		return err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(SendFrameTimeout))
	if _, err := conn.Write(buf.Bytes()); err != nil {
		return err
	}
	// Linger briefly like Claude's own client; the server never replies, so EOF/timeout is normal.
	_ = conn.SetReadDeadline(time.Now().Add(SendFrameLinger))
	var tmp [256]byte
	_, _ = conn.Read(tmp[:])
	return nil
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
