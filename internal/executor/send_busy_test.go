package executor

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/testkit"
)

// setBusyTimings sets the send's waits. A test of the early exit gives a limit of an hour: a send that returns at all
// ended by the short one, however loaded the machine is, and one that does not is a test timeout.
func setBusyTimings(t *testing.T, poll, busyAfter, busyEvery, limit time.Duration) {
	t.Helper()
	op, oa, oagy, oe, ol := SendPollEvery, SendBusyAfter, agyWorkingWindow, SendBusyCheckEvery, SendPollLimit
	SendPollEvery, SendBusyAfter, agyWorkingWindow, SendBusyCheckEvery, SendPollLimit = poll, busyAfter, busyAfter, busyEvery, limit
	t.Cleanup(func() {
		SendPollEvery, SendBusyAfter, agyWorkingWindow, SendBusyCheckEvery, SendPollLimit = op, oa, oagy, oe, ol
	})
}

func (r *menuRig) setProfileRow(row map[string]string) {
	r.t.Helper()
	rows := []map[string]string{
		row,
		{"id": "lead-session", "tool": "claude", "status": "waiting", "status_source": "live"},
	}
	b, err := json.Marshal(rows)
	if err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(r.fake, "profile.json"), string(b))
	if tool := row["tool"]; tool != "" {
		var all []map[string]string
		if err := json.Unmarshal([]byte(testkit.Read(r.t, filepath.Join(r.fake, "all.json"))), &all); err == nil && len(all) > 0 {
			all[0]["tool"] = tool
			if ab, err := json.Marshal(all); err == nil {
				testkit.Write(r.t, filepath.Join(r.fake, "all.json"), string(ab))
			}
		}
	}
}

func writeProfileRowAsync(path string, row map[string]string) {
	rows := []map[string]string{
		row,
		{"id": "lead-session", "tool": "claude", "status": "waiting", "status_source": "live"},
	}
	if b, err := json.Marshal(rows); err == nil {
		_ = os.WriteFile(path, b, 0o600)
	}
}

func (r *menuRig) worktreePath() string {
	r.t.Helper()
	var rows []map[string]string
	if err := json.Unmarshal([]byte(testkit.Read(r.t, filepath.Join(r.fake, "all.json"))), &rows); err != nil || len(rows) == 0 {
		r.t.Fatalf("all.json: %v", err)
	}
	return rows[0]["path"]
}

func (r *menuRig) setupClaudeSocket(t *testing.T) (string, <-chan struct{}) {
	t.Helper()
	t.Setenv("HORDE_HOME", t.TempDir())
	base := filepath.Dir(r.fake)
	claudeDir := filepath.Join(base, "claude")
	managedDir := filepath.Join(base, "managed")
	sockDir, err := os.MkdirTemp("/tmp", "hb-sock-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	for _, d := range []string{filepath.Join(claudeDir, "sessions"), managedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", "")

	origManaged, origProcStart, origAlive, origLinger := mail.ManagedSettingsDir, mail.ProcStartFn, mail.ProcessAliveFn, mail.SendFrameLinger
	mail.ManagedSettingsDir = func() string { return managedDir }
	mail.ProcStartFn = func(int) (string, error) { return "Fri Dec 25 10:00:00 2026", nil }
	mail.ProcessAliveFn = func(int) bool { return true }
	mail.SendFrameLinger = 10 * time.Millisecond
	t.Cleanup(func() {
		mail.ManagedSettingsDir, mail.ProcStartFn, mail.ProcessAliveFn, mail.SendFrameLinger = origManaged, origProcStart, origAlive, origLinger
	})

	testkit.Write(t, filepath.Join(claudeDir, "settings.json"), `{"crossSessionInbound":"accept"}`)
	sockPath := filepath.Join(sockDir, "c.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	rung := make(chan struct{}, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 4096)
				_ = c.SetReadDeadline(time.Now().Add(time.Second))
				_, _ = c.Read(buf)
				select {
				case rung <- struct{}{}:
				default:
				}
			}(conn)
		}
	}()
	rec := map[string]any{
		"pid":                 4242,
		"sessionId":           "cs-busy-1",
		"messagingSocketPath": sockPath,
		"tmux":                "tm-1",
		"procStart":           "Fri Dec 25 10:00:00 2026",
		"entrypoint":          "cli",
		"cwd":                 r.worktreePath(),
	}
	b, _ := json.Marshal(rec)
	testkit.Write(t, filepath.Join(claudeDir, "sessions", "4242.json"), string(b))
	return sockPath, rung
}

// awaitBusyCheck returns once the send has asked for the profile's sessions three times more. A busy check of an idle
// executor asks twice (whose ring it was, then the state) and the fake logs a call before it answers it, so only the
// third ask, the next check's, says that one check has read the executor as it was.
func (r *menuRig) awaitBusyCheck(stop <-chan struct{}) {
	asked := func() int {
		b, _ := os.ReadFile(filepath.Join(r.fake, "deck.log"))
		n := 0
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, "list --json") && !strings.Contains(l, "-all") {
				n++
			}
		}
		return n
	}
	for n := asked(); asked() < n+3; {
		select {
		case <-stop:
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// afterRing puts content at path once the ring is recorded in the letter: the fake agent-deck does it itself, before it
// answers its next list, so every busy check reads the new state however slow the machine is.
func (r *menuRig) afterRing(path, content string) {
	r.t.Helper()
	next := filepath.Join(r.fake, "next")
	testkit.Write(r.t, next, content)
	bin := filepath.Join(filepath.Dir(r.fake), "bin", "agent-deck")
	const arm = `"list --json") `
	text := testkit.Read(r.t, bin)
	if !strings.Contains(text, arm) {
		r.t.Fatal("fixture: no list answer to change")
	}
	testkit.Executable(r.t, bin, strings.Replace(text, arm, arm+`grep -qs '"rung"' "$HORDE_HOME"/mail/sess-1/*.json && [ -f "$FAKE/next" ] && mv "$FAKE/next" '`+path+`'; `, 1))
}

// busyRows is profile.json with the executor in the given status.
func busyRows(t *testing.T, status string) string {
	t.Helper()
	b, err := json.Marshal([]map[string]string{
		{"id": "sess-1", "tool": "claude", "status": status, "status_source": "live", "tmux_session": "tm-1", "model": "opus"},
		{"id": "lead-session", "tool": "claude", "status": "waiting", "status_source": "live"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (r *menuRig) sendBusy(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := RunSendAllowBusy(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func (r *menuRig) markLatestMailTaken(t *testing.T, id string) time.Time {
	t.Helper()
	p := filepath.Join(os.Getenv("HORDE_HOME"), "mail", "sess-1", id+".json")
	var l mail.Letter
	if err := json.Unmarshal([]byte(testkit.Read(t, p)), &l); err != nil {
		t.Fatal(err)
	}
	taken := time.Now().UTC().Truncate(time.Second)
	l.Taken = taken.Format(time.RFC3339)
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, p, string(b)+"\n")
	return taken
}

func TestSendBusyWorkingClaudeSocket(t *testing.T) {
	r := newMenuRig(t, "", "")
	_, _ = r.setupClaudeSocket(t)
	r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
	setBusyTimings(t, 10*time.Millisecond, 250*time.Millisecond, 50*time.Millisecond, time.Hour)

	start := time.Now()
	code, out, errOut := r.sendBusy(r.taskDir, r.msg)
	if code != 0 {
		t.Fatalf("exit %d, want 0; out=%q err=%q", code, out, errOut)
	}
	if !strings.Contains(out, busyResult) {
		t.Fatalf("stdout = %q, want %q", out, busyResult)
	}
	row := r.lastRow()
	if row.Result != busyResult {
		t.Fatalf("row.Result = %q, want %q", row.Result, busyResult)
	}
	if row.Proven() {
		t.Fatalf("row.Proven() = true, want false")
	}
	if !mail.IsMailID(row.SendID) {
		t.Fatalf("row.SendID = %q, want hm- id", row.SendID)
	}
	// row.At must be when polling first saw submitted, not the busy exit time.
	if at := rowTime(t, row); at.Before(start.Truncate(time.Second)) {
		t.Fatalf("row.At = %s before start %s", at, start)
	}
	// Once the letter is read, mail.ResolveRow returns landed with the reading time.
	taken := r.markLatestMailTaken(t, row.SendID)
	res, gotAt := mail.ResolveRow(row.SendID, row.Result, rowTime(t, row))
	if res != "landed" || !gotAt.Equal(taken) {
		t.Fatalf("ResolveRow after read = (%q, %s), want (landed, %s)", res, gotAt, taken)
	}
}

func TestSendBusyReadWithinWaitSaysLanded(t *testing.T) {
	r := newMenuRig(t, "", "")
	_, rung := r.setupClaudeSocket(t)
	r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
	setBusyTimings(t, 10*time.Millisecond, time.Minute, 50*time.Millisecond, time.Hour)

	mailDir := filepath.Join(os.Getenv("HORDE_HOME"), "mail", "sess-1")
	stop, done := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(stop); <-done })
	go func() {
		defer close(done)
		select {
		case <-rung:
		case <-stop:
			return
		}
		for {
			entries, err := os.ReadDir(mailDir)
			if err == nil {
				for _, e := range entries {
					if !strings.HasSuffix(e.Name(), ".json") {
						continue
					}
					p := filepath.Join(mailDir, e.Name())
					data, err := os.ReadFile(p)
					if err != nil {
						continue
					}
					var l mail.Letter
					if json.Unmarshal(data, &l) != nil || len(l.Rung) == 0 {
						continue
					}
					mail.MarkTakenFromHook("sess-1", l.ID, "")
					return
				}
			}
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()

	code, out, errOut := r.sendBusy(r.taskDir, r.msg)
	if code != 0 || !strings.Contains(out, "send: landed") {
		t.Fatalf("exit %d, out=%q err=%q, want exit 0 and landed", code, out, errOut)
	}
	if !r.lastRow().Proven() {
		t.Fatalf("row.Proven() = false, want true")
	}
}

func TestSendBusyKeepsLongWaitCases(t *testing.T) {
	cases := map[string]struct {
		setup func(t *testing.T, r *menuRig)
		args  func(r *menuRig) []string
		gate  bool // call RunSend instead of RunSendAllowBusy
	}{
		"idle session": {
			setup: func(t *testing.T, r *menuRig) {
				_, _ = r.setupClaudeSocket(t)
				r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "waiting", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
			},
			args: func(r *menuRig) []string { return []string{r.taskDir, r.msg} },
		},
		"becomes idle before wait ends": {
			setup: func(t *testing.T, r *menuRig) {
				_, _ = r.setupClaudeSocket(t)
				r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
				r.afterRing(filepath.Join(r.fake, "profile.json"), busyRows(t, "waiting"))
			},
			args: func(r *menuRig) []string { return []string{r.taskDir, r.msg} },
		},
		"stopped after send": {
			setup: func(t *testing.T, r *menuRig) {
				_, _ = r.setupClaudeSocket(t)
				r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
				r.afterRing(filepath.Join(r.fake, "profile.json"), busyRows(t, "stopped"))
			},
			args: func(r *menuRig) []string { return []string{r.taskDir, r.msg} },
		},
		"socket process restarted after send": {
			setup: func(t *testing.T, r *menuRig) {
				sockPath, _ := r.setupClaudeSocket(t)
				r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
				rec, err := json.Marshal(map[string]any{
					"pid":                 4242,
					"sessionId":           "cs-busy-2",
					"messagingSocketPath": sockPath + ".new",
					"tmux":                "tm-1",
					"procStart":           "Fri Dec 25 10:00:00 2026",
					"entrypoint":          "cli",
					"cwd":                 r.worktreePath(),
				})
				if err != nil {
					t.Fatal(err)
				}
				r.afterRing(filepath.Join(filepath.Dir(r.fake), "claude", "sessions", "4242.json"), string(rec))
			},
			args: func(r *menuRig) []string { return []string{r.taskDir, r.msg} },
		},
		"unreadable state after send": {
			setup: func(t *testing.T, r *menuRig) {
				_, _ = r.setupClaudeSocket(t)
				r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
				r.afterRing(filepath.Join(r.fake, "profile.json"), "{broken")
			},
			args: func(r *menuRig) []string { return []string{r.taskDir, r.msg} },
		},
		"last ring typed by agent-deck": {
			setup: func(t *testing.T, r *menuRig) {
				t.Setenv("HORDE_HOME", t.TempDir())
				// No socket configured -> falls back to agent-deck SendQueuedKey.
				bin := filepath.Join(filepath.Dir(r.fake), "bin", "agent-deck")
				text := testkit.Read(t, bin)
				text = strings.Replace(text, testkit.FakeMailMark("true"), "", 1)
				text = strings.Replace(text, `"session send-status") echo '{"state":"landed"}' ;;`, `"session send-status") echo '{"state":"submitted"}' ;;`, 1)
				testkit.Executable(t, bin, text)
				r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
			},
			args: func(r *menuRig) []string { return []string{r.taskDir, r.msg} },
		},
		"launch line": {
			setup: func(t *testing.T, r *menuRig) {
				_, _ = r.setupClaudeSocket(t)
				bin := filepath.Join(filepath.Dir(r.fake), "bin", "agent-deck")
				text := testkit.Read(t, bin)
				text = strings.Replace(text, testkit.FakeMailMark("true"), "", 1)
				text = strings.Replace(text, `"session send-status") echo '{"state":"landed"}' ;;`, `"session send-status") echo '{"state":"submitted"}' ;;`, 1)
				testkit.Executable(t, bin, text)
				testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), testkit.Read(t, r.msg))
				tr := filepath.Join(r.fake, "transcript.jsonl")
				testkit.Write(t, tr, "")
				r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus", "transcript_path": tr})
			},
			args: func(r *menuRig) []string { return []string{r.taskDir, filepath.Join(r.taskDir, "launch.txt")} },
		},
		"pause flag": {
			setup: func(t *testing.T, r *menuRig) {
				_, _ = r.setupClaudeSocket(t)
				r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
			},
			args: func(r *menuRig) []string { return []string{"--pause", r.taskDir} },
		},
		"RunSend (non-CLI caller, e.g. gate)": {
			setup: func(t *testing.T, r *menuRig) {
				_, _ = r.setupClaudeSocket(t)
				r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
			},
			args: func(r *menuRig) []string { return []string{r.taskDir, r.msg} },
			gate: true,
		},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newMenuRig(t, "", "")
			c.setup(t, r)
			setBusyTimings(t, 10*time.Millisecond, 150*time.Millisecond, 50*time.Millisecond, 600*time.Millisecond)
			start := time.Now()
			var code int
			var errOut string
			if c.gate {
				code, errOut = r.send(c.args(r)...)
			} else {
				code, _, errOut = r.sendBusy(c.args(r)...)
			}
			elapsed := time.Since(start)
			if code != 1 {
				t.Fatalf("exit %d, want 1; err=%q", code, errOut)
			}
			if elapsed < 500*time.Millisecond {
				t.Fatalf("ended too early after %s (want long wait >= 600ms)", elapsed)
			}
			if !strings.Contains(errOut, "uncertain: still submitted after") {
				t.Fatalf("stderr = %q, want uncertain: still submitted after ...", errOut)
			}
		})
	}
}

func TestSendBusyStartsWorkingAfterFirstWait(t *testing.T) {
	r := newMenuRig(t, "", "")
	_, rung := r.setupClaudeSocket(t)
	r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "waiting", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
	setBusyTimings(t, 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond, time.Hour)

	p := filepath.Join(r.fake, "profile.json")
	stop, done := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(stop); <-done })
	go func() {
		defer close(done)
		select {
		case <-rung:
			r.awaitBusyCheck(stop)
			writeProfileRowAsync(p, map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
		case <-stop:
		}
	}()

	code, out, errOut := r.sendBusy(r.taskDir, r.msg)
	if code != 0 || !strings.Contains(out, busyResult) {
		t.Fatalf("exit %d, out=%q err=%q, want 0 and %q", code, out, errOut, busyResult)
	}
}

func TestSendBusyAntigravityDirect(t *testing.T) {
	setupAgy := func(t *testing.T, activityAge time.Duration) *menuRig {
		t.Helper()
		r := newMenuRigFor(t, "antigravity", "", "", "")
		t.Setenv("HORDE_HOME", t.TempDir())
		bin := filepath.Join(filepath.Dir(r.fake), "bin")
		testkit.FakeAgyTmux(t, bin, r.fake, testkit.AgyPane("", "repo │ main │ Gemini Helium (High) │ 0%q"))
		home := os.Getenv("HOME")
		convDir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
		logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
		for _, d := range []string{convDir, logDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		dbPath := filepath.Join(convDir, "conv-agy-1.db")
		testkit.Write(t, dbPath, "db")
		mt := time.Now().Add(-activityAge)
		if err := os.Chtimes(dbPath, mt, mt); err != nil {
			t.Fatal(err)
		}
		// agent-deck wrongly reports waiting while Antigravity works; conversation_id points status.go at conv-agy-1.
		r.setProfileRow(map[string]string{
			"id": "sess-1", "tool": "antigravity", "status": "waiting", "status_source": "live",
			"tmux_session": "tm-1", "path": r.worktreePath(), "conversation_id": "conv-agy-1",
		})
		return r
	}

	touchAgyDB := func(t *testing.T, r *menuRig) {
		t.Helper()
		dbPath := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "conversations", "conv-agy-1.db")
		stop, done := make(chan struct{}), make(chan struct{})
		t.Cleanup(func() { close(stop); <-done })
		go func() {
			defer close(done)
			tk := time.NewTicker(40 * time.Millisecond)
			defer tk.Stop()
			for {
				now := time.Now()
				_ = os.Chtimes(dbPath, now, now)
				select {
				case <-stop:
					return
				case <-tk.C:
				}
			}
		}()
	}

	t.Run("working exits early 0", func(t *testing.T) {
		r := setupAgy(t, 10*time.Second)
		touchAgyDB(t, r)
		setBusyTimings(t, 10*time.Millisecond, 250*time.Millisecond, 50*time.Millisecond, time.Hour)
		code, out, errOut := r.sendBusy(r.taskDir, r.msg)
		if code != 0 || !strings.Contains(out, busyResult) {
			t.Fatalf("exit %d, out=%q err=%q, want 0 and %q", code, out, errOut, busyResult)
		}
		if row := r.lastRow(); row.Result != busyResult || row.Proven() {
			t.Fatalf("row = %+v", row)
		}
	})

	t.Run("activity shortly before ring and none after keeps long wait", func(t *testing.T) {
		r := setupAgy(t, 10*time.Millisecond)
		setBusyTimings(t, 10*time.Millisecond, 200*time.Millisecond, 50*time.Millisecond, 700*time.Millisecond)
		start := time.Now()
		code, _, errOut := r.sendBusy(r.taskDir, r.msg)
		elapsed := time.Since(start)
		if code != 1 || !strings.Contains(errOut, "uncertain: still submitted after") {
			t.Fatalf("exit %d, err=%q, want 1 and uncertain: still submitted after", code, errOut)
		}
		if elapsed < 600*time.Millisecond {
			t.Fatalf("elapsed = %s, expected long wait >= 700ms", elapsed)
		}
	})

	t.Run("idle keeps long wait and exits 1", func(t *testing.T) {
		r := setupAgy(t, 10*time.Minute)
		setBusyTimings(t, 10*time.Millisecond, 150*time.Millisecond, 50*time.Millisecond, 600*time.Millisecond)
		start := time.Now()
		code, _, errOut := r.sendBusy(r.taskDir, r.msg)
		elapsed := time.Since(start)
		if code != 1 || !strings.Contains(errOut, "uncertain: still submitted after") {
			t.Fatalf("exit %d, err=%q, want 1 and uncertain: still submitted after", code, errOut)
		}
		if elapsed < 500*time.Millisecond {
			t.Fatalf("elapsed = %s, expected long wait >= 600ms", elapsed)
		}
	})

	t.Run("default agy wait blocks early exit inside 2m window", func(t *testing.T) {
		r := setupAgy(t, 10*time.Second)
		origAgy := agyWorkingWindow
		setBusyTimings(t, 10*time.Millisecond, 150*time.Millisecond, 50*time.Millisecond, 600*time.Millisecond)
		agyWorkingWindow = origAgy // leave at default 2m
		start := time.Now()
		code, _, errOut := r.sendBusy(r.taskDir, r.msg)
		elapsed := time.Since(start)
		if code != 1 || !strings.Contains(errOut, "uncertain: still submitted after") {
			t.Fatalf("exit %d, err=%q, want 1 and uncertain: still submitted after", code, errOut)
		}
		if elapsed < 500*time.Millisecond {
			t.Fatalf("elapsed = %s, expected long wait >= 600ms", elapsed)
		}
	})

	t.Run("active limit keeps long wait and exits 1", func(t *testing.T) {
		r := setupAgy(t, 10*time.Second)
		touchAgyDB(t, r)
		logDir := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "log")
		now := time.Now()
		logName := "cli-" + now.Format("20060102_150405") + ".log"
		ts := now.Format("0102 15:04:05.000000")
		logText := "I" + ts + " 1 app.go:1] workspace=" + r.worktreePath() + "\n" +
			"E" + ts + " 1 errorreport.go:1] RESOURCE_EXHAUSTED quota reached\n"
		testkit.Write(t, filepath.Join(logDir, logName), logText)
		setBusyTimings(t, 10*time.Millisecond, 150*time.Millisecond, 50*time.Millisecond, 600*time.Millisecond)
		start := time.Now()
		code, _, errOut := r.sendBusy(r.taskDir, r.msg)
		elapsed := time.Since(start)
		if code != 1 || !strings.Contains(errOut, "uncertain: still submitted after") {
			t.Fatalf("exit %d, err=%q, want 1 and uncertain: still submitted after", code, errOut)
		}
		if elapsed < 500*time.Millisecond {
			t.Fatalf("elapsed = %s, expected long wait >= 600ms", elapsed)
		}
	})

	t.Run("missing log dir keeps long wait and exits 1", func(t *testing.T) {
		r := setupAgy(t, 10*time.Second)
		touchAgyDB(t, r)
		if err := os.RemoveAll(filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "log")); err != nil {
			t.Fatal(err)
		}
		setBusyTimings(t, 10*time.Millisecond, 150*time.Millisecond, 50*time.Millisecond, 600*time.Millisecond)
		start := time.Now()
		code, _, errOut := r.sendBusy(r.taskDir, r.msg)
		elapsed := time.Since(start)
		if code != 1 || !strings.Contains(errOut, "uncertain: still submitted after") {
			t.Fatalf("exit %d, err=%q, want 1 and uncertain: still submitted after", code, errOut)
		}
		if elapsed < 500*time.Millisecond {
			t.Fatalf("elapsed = %s, expected long wait >= 600ms", elapsed)
		}
	})

	t.Run("unreadable log file keeps long wait and exits 1", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("running as root bypasses chmod 000")
		}
		r := setupAgy(t, 10*time.Second)
		touchAgyDB(t, r)
		logFile := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "log", "cli-unreadable.log")
		testkit.Write(t, logFile, "hello\n")
		if err := os.Chmod(logFile, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(logFile, 0o600) })
		setBusyTimings(t, 10*time.Millisecond, 150*time.Millisecond, 50*time.Millisecond, 600*time.Millisecond)
		start := time.Now()
		code, _, errOut := r.sendBusy(r.taskDir, r.msg)
		elapsed := time.Since(start)
		if code != 1 || !strings.Contains(errOut, "uncertain: still submitted after") {
			t.Fatalf("exit %d, err=%q, want 1 and uncertain: still submitted after", code, errOut)
		}
		if elapsed < 500*time.Millisecond {
			t.Fatalf("elapsed = %s, expected long wait >= 600ms", elapsed)
		}
	})

	t.Run("more than cap logs still exits early 0", func(t *testing.T) {
		r := setupAgy(t, 10*time.Second)
		touchAgyDB(t, r)
		logDir := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "log")
		oldCap := agyMaxLogFiles
		agyMaxLogFiles = 2
		t.Cleanup(func() { agyMaxLogFiles = oldCap })
		ts := time.Now().Format("0102 15:04:05.000000")
		for _, name := range []string{"cli-1.log", "cli-2.log", "cli-3.log"} {
			testkit.Write(t, filepath.Join(logDir, name), "I"+ts+" 1 app.go:1] ok\n")
		}
		setBusyTimings(t, 10*time.Millisecond, 250*time.Millisecond, 50*time.Millisecond, time.Hour)
		code, out, errOut := r.sendBusy(r.taskDir, r.msg)
		if code != 0 || !strings.Contains(out, busyResult) {
			t.Fatalf("exit %d, out=%q err=%q, want 0 and %q", code, out, errOut, busyResult)
		}
	})

	writeAgyIndex := func(t *testing.T, r *menuRig, convID, title string) {
		t.Helper()
		cliDir := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli")
		dbFile := filepath.Join(cliDir, "conversation_summaries.db")
		sql := `CREATE TABLE conversation_summaries (conversation_id TEXT, title TEXT, workspace_uris TEXT, nesting_depth INTEGER);` +
			`INSERT INTO conversation_summaries VALUES ('` + convID + `', '` + title + `', '["file://` + r.worktreePath() + `"]', 0);`
		cmd := exec.Command("sqlite3", dbFile, sql)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sqlite3: %v: %s", err, out)
		}
	}

	t.Run("empty row path falls back to sess.Path", func(t *testing.T) {
		r := setupAgy(t, 10*time.Second)
		touchAgyDB(t, r)
		writeAgyIndex(t, r, "conv-agy-1", "Task MN-1")
		// Drop both path and conversation_id from profile.json; all.json (sess.Path) still names the worktree.
		r.setProfileRow(map[string]string{
			"id": "sess-1", "tool": "antigravity", "status": "waiting", "status_source": "live", "tmux_session": "tm-1",
		})
		setBusyTimings(t, 10*time.Millisecond, 250*time.Millisecond, 50*time.Millisecond, time.Hour)
		code, out, errOut := r.sendBusy(r.taskDir, r.msg)
		if code != 0 || !strings.Contains(out, busyResult) {
			t.Fatalf("exit %d, out=%q err=%q, want 0 and %q", code, out, errOut, busyResult)
		}
	})

	t.Run("untitled workspace guess keeps long wait and exits 1", func(t *testing.T) {
		r := setupAgy(t, 10*time.Second)
		touchAgyDB(t, r)
		writeAgyIndex(t, r, "conv-agy-1", "unrelated reviewer session")
		r.setProfileRow(map[string]string{
			"id": "sess-1", "tool": "antigravity", "status": "waiting", "status_source": "live",
			"tmux_session": "tm-1", "path": r.worktreePath(),
		})
		setBusyTimings(t, 10*time.Millisecond, 150*time.Millisecond, 50*time.Millisecond, 600*time.Millisecond)
		start := time.Now()
		code, _, errOut := r.sendBusy(r.taskDir, r.msg)
		elapsed := time.Since(start)
		if code != 1 || !strings.Contains(errOut, "uncertain: still submitted after") {
			t.Fatalf("exit %d, err=%q, want 1 and uncertain: still submitted after", code, errOut)
		}
		if elapsed < 500*time.Millisecond {
			t.Fatalf("elapsed = %s, expected long wait >= 600ms", elapsed)
		}
	})
}

func TestSendBusyFirstSubmittedTimestampKept(t *testing.T) {
	r := newMenuRig(t, "", "")
	_, rung := r.setupClaudeSocket(t)
	r.setProfileRow(map[string]string{"id": "sess-1", "tool": "claude", "status": "waiting", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
	setBusyTimings(t, 10*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond, time.Hour)

	p := filepath.Join(r.fake, "profile.json")
	var busy time.Time
	stop, done := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(stop); <-done })
	go func() {
		defer close(done)
		select {
		case <-rung:
			r.awaitBusyCheck(stop)
			time.Sleep(2 * time.Second) // apart in the row's whole seconds
			busy = time.Now()
			writeProfileRowAsync(p, map[string]string{"id": "sess-1", "tool": "claude", "status": "running", "status_source": "live", "tmux_session": "tm-1", "model": "opus"})
		case <-stop:
		}
	}()

	code, out, errOut := r.sendBusy(r.taskDir, r.msg)
	if code != 0 || !strings.Contains(out, busyResult) {
		t.Fatalf("exit %d, out=%q err=%q", code, out, errOut)
	}
	<-done
	// Dated by the first sight of submitted, which was before the executor turned busy, not by the exit after it.
	if at := rowTime(t, r.lastRow()); !at.Before(busy.Add(-time.Second)) {
		t.Fatalf("row.At = %s, want well before the executor turned busy at %s", at, busy)
	}
}
