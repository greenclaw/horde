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
	"slices"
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
	Cwd                 string `json:"cwd"`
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
	cmd := exec.Command("ps", "-o", "lstart=", "-p", fmt.Sprintf("%d", pid))
	// Claude Code stores procStart in UTC with English weekday/month names; force TZ=UTC and LC_ALL=C.
	env := slices.DeleteFunc(os.Environ(), func(v string) bool {
		return strings.HasPrefix(v, "TZ=") || strings.HasPrefix(v, "LC_ALL=") || strings.HasPrefix(v, "LANG=")
	})
	cmd.Env = append(env, "TZ=UTC", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// claudeConfigDirs returns the caller's CLAUDE_CONFIG_DIR (when set) and ~/.claude, deduplicated.
func claudeConfigDirs() ([]string, error) {
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		if d == "" {
			return
		}
		clean := filepath.Clean(d)
		if r, err := filepath.EvalSymlinks(clean); err == nil {
			clean = r
		}
		if !seen[clean] {
			seen[clean] = true
			dirs = append(dirs, filepath.Clean(d))
		}
	}
	cfg, err := repo.ClaudeConfigDir()
	if err != nil {
		return nil, err
	}
	add(cfg)
	if home, herr := os.UserHomeDir(); herr == nil {
		add(filepath.Join(home, ".claude"))
	}
	return dirs, nil
}

func readInboundSetting(path string) (val string, present, ok bool) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, true
	}
	if err != nil {
		return "", false, false
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return "", false, false
	}
	raw, has := obj["crossSessionInbound"]
	if !has || raw == nil {
		return "", false, true
	}
	s, isStr := raw.(string)
	if !isStr {
		return "", false, false
	}
	return s, true, true
}

// crossSessionInboundAccepted returns true only when crossSessionInbound is "accept" in user or managed settings and
// no user, managed, or target project/local settings source says "hold", "refuse", or another non-accept value.
// Any unreadable or invalid existing settings file fails closed.
func crossSessionInboundAccepted(targetDirs ...string) bool {
	cfgDirs, err := claudeConfigDirs()
	if err != nil {
		return false
	}
	var trustFiles []string
	for _, d := range cfgDirs {
		trustFiles = append(trustFiles, filepath.Join(d, "settings.json"), filepath.Join(d, "settings.local.json"))
	}
	mdir := ManagedSettingsDir()
	trustFiles = append(trustFiles, filepath.Join(mdir, "managed-settings.json"))
	entries, err := os.ReadDir(filepath.Join(mdir, "managed-settings.d"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err == nil {
		var names []string
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".json") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			trustFiles = append(trustFiles, filepath.Join(mdir, "managed-settings.d", n))
		}
	}
	accepted := false
	for _, f := range trustFiles {
		val, present, ok := readInboundSetting(f)
		if !ok {
			return false
		}
		if !present || val == "" {
			continue
		}
		if val == "accept" {
			accepted = true
			continue
		}
		return false
	}
	if !accepted {
		return false
	}
	// Check target project and local settings; they can hold/refuse (never grant accept on their own).
	// For each target dir (and its symlink-resolved path), walk parents with repo.CheckoutAt so a linked worktree root
	// or a repository without .horde/ is checked as well as the main checkout.
	seenDirs := map[string]bool{}
	var roots []string
	addRoot := func(d string) {
		if d == "" {
			return
		}
		clean := filepath.Clean(d)
		if !filepath.IsAbs(clean) {
			if abs, err := filepath.Abs(clean); err == nil {
				clean = abs
			}
		}
		if !seenDirs[clean] {
			seenDirs[clean] = true
			roots = append(roots, clean)
		}
	}
	for _, d := range targetDirs {
		if d == "" {
			continue
		}
		addRoot(d)
		if real, err := filepath.EvalSymlinks(d); err == nil {
			addRoot(real)
		}
	}
	checked := map[string]bool{}
	for _, d := range roots {
		dirs := []string{d}
		for cur := d; ; cur = filepath.Dir(cur) {
			if main, found := repo.CheckoutAt(cur); found {
				if gitCommonDirUnreadable(cur) {
					return false
				}
				if !repo.SamePath(cur, d) {
					dirs = append(dirs, cur)
				}
				if !repo.SamePath(main, cur) {
					dirs = append(dirs, main)
				}
				break
			}
			// If .git exists at cur (or cannot be stat'd) and CheckoutAt failed, fail closed.
			if _, statErr := os.Lstat(filepath.Join(cur, ".git")); !errors.Is(statErr, os.ErrNotExist) {
				return false
			}
			if filepath.Dir(cur) == cur {
				break
			}
		}
		for _, dir := range dirs {
			if checked[dir] {
				continue
			}
			checked[dir] = true
			for _, name := range []string{"settings.json", "settings.local.json"} {
				val, present, ok := readInboundSetting(filepath.Join(dir, ".claude", name))
				if !ok {
					return false
				}
				if present && val != "" && val != "accept" {
					return false
				}
			}
		}
	}
	return true
}

// gitCommonDirUnreadable reports whether a .git pointer file at dir has a commondir file that exists but cannot be read.
func gitCommonDirUnreadable(dir string) bool {
	git := filepath.Join(dir, ".git")
	fi, err := os.Lstat(git)
	if err != nil || fi.IsDir() {
		return false
	}
	data, err := os.ReadFile(git)
	if err != nil {
		return true
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return true
	}
	gitdir = strings.TrimSpace(gitdir)
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(dir, gitdir)
	}
	common := filepath.Join(gitdir, "commondir")
	if _, err := os.Lstat(common); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return true
		}
		// A submodule's gitdir exists without commondir; a missing gitdir means a moved or pruned main checkout.
		fi, gerr := os.Stat(gitdir)
		return gerr != nil || !fi.IsDir()
	}
	_, err = os.ReadFile(common)
	return err != nil
}

// FindClaudeRecord reads Claude Code's session records anew across caller and home config dirs and returns the unique
// live cli record whose tmux session matches agent-deck's tmux_session for targetID in profile.
func FindClaudeRecord(profile, targetID string) (SessionRecord, bool) {
	tmux, err := deck.TmuxSession(profile, targetID)
	if err != nil || tmux == "" {
		return SessionRecord{}, false
	}
	return findRecordForTmux(tmux)
}

func findRecordForTmux(tmuxSession string) (SessionRecord, bool) {
	cfgDirs, err := claudeConfigDirs()
	if err != nil {
		return SessionRecord{}, false
	}
	var matches []SessionRecord
	seen := map[string]bool{}
	for _, cfg := range cfgDirs {
		sessDir := filepath.Join(cfg, "sessions")
		entries, err := os.ReadDir(sessDir)
		if err != nil {
			continue
		}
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
			key := fmt.Sprintf("%d:%s", r.PID, r.SessionID)
			if seen[key] {
				continue
			}
			seen[key] = true
			matches = append(matches, r)
		}
	}
	if len(matches) != 1 {
		return SessionRecord{}, false
	}
	return matches[0], true
}

func tryRingSocket(profile, targetID, targetPath, line string) (bool, string) {
	rec, ok := FindClaudeRecord(profile, targetID)
	if !ok {
		return false, ""
	}
	if !crossSessionInboundAccepted(targetPath, rec.Cwd) {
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
