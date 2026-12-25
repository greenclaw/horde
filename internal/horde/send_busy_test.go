package horde

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/testkit"
)

func setupSendSocket(t *testing.T, r *sendRig) string {
	t.Helper()
	t.Setenv("HORDE_HOME", t.TempDir())
	claudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	if claudeDir == "" {
		claudeDir = t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	}
	managedDir := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "hb-hsock-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	if err := os.MkdirAll(filepath.Join(claudeDir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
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
			}(conn)
		}
	}()
	rec := map[string]any{
		"pid":                 4242,
		"sessionId":           "cs-busy-cli",
		"messagingSocketPath": sockPath,
		"tmux":                "tm-1",
		"procStart":           "Fri Dec 25 10:00:00 2026",
		"entrypoint":          "cli",
		"cwd":                 r.worktree,
	}
	b, _ := json.Marshal(rec)
	testkit.Write(t, filepath.Join(claudeDir, "sessions", "4242.json"), string(b))
	return sockPath
}

func addSelfRow(t *testing.T, r *sendRig) {
	t.Helper()
	p := filepath.Join(r.fake, "profile.json")
	var rows []map[string]string
	if err := json.Unmarshal([]byte(testkit.Read(t, p)), &rows); err != nil {
		t.Fatal(err)
	}
	if self := os.Getenv("AGENTDECK_INSTANCE_ID"); self != "" {
		rows = append(rows, map[string]string{"id": self, "tool": "claude", "status": "waiting", "status_source": "live"})
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, p, string(b))
	ap := filepath.Join(r.fake, "all.json")
	var all []map[string]string
	if err := json.Unmarshal([]byte(testkit.Read(t, ap)), &all); err == nil && len(all) > 0 {
		all[0]["tool"] = "claude"
		if ab, err := json.Marshal(all); err == nil {
			testkit.Write(t, ap, string(ab))
		}
	}
}

func TestSendCLIBusyWorkingSession(t *testing.T) {
	const want = "submitted: the executor is working; the letter waits in the mailbox and is read when its turn ends"
	r := newSendRig(t, "claude")
	setupSendSocket(t, r)
	r.session("claude", "running", "live")
	addSelfRow(t, r)
	r.looked(0)

	op, oa, oe, ol := executor.SendPollEvery, executor.SendBusyAfter, executor.SendBusyCheckEvery, executor.SendPollLimit
	executor.SendPollEvery, executor.SendBusyAfter, executor.SendBusyCheckEvery, executor.SendPollLimit = 10*time.Millisecond, 200*time.Millisecond, 50*time.Millisecond, 2*time.Second
	t.Cleanup(func() {
		executor.SendPollEvery, executor.SendBusyAfter, executor.SendBusyCheckEvery, executor.SendPollLimit = op, oa, oe, ol
	})

	start := time.Now()
	code, out, errOut := r.send(r.taskDir, r.msg)
	elapsed := time.Since(start)
	if code != 0 || !strings.Contains(out, want) {
		t.Fatalf("exit %d, elapsed %s, out=%q err=%q", code, elapsed, out, errOut)
	}
	if elapsed >= 1200*time.Millisecond {
		t.Fatalf("elapsed %s, want early exit before 2s limit", elapsed)
	}
	row := r.onlyRow()
	if row.Result != want || row.Proven() {
		t.Fatalf("row = %+v", row)
	}
}

func TestGateWorkingSessionKeepsLongWait(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	setupSendSocket(t, r.sendRig)
	r.session("claude", "running", "live")
	addSelfRow(t, r.sendRig)

	op, oa, oe, ol := executor.SendPollEvery, executor.SendBusyAfter, executor.SendBusyCheckEvery, executor.SendPollLimit
	executor.SendPollEvery, executor.SendBusyAfter, executor.SendBusyCheckEvery, executor.SendPollLimit = 10*time.Millisecond, 150*time.Millisecond, 50*time.Millisecond, 600*time.Millisecond
	t.Cleanup(func() {
		executor.SendPollEvery, executor.SendBusyAfter, executor.SendBusyCheckEvery, executor.SendPollLimit = op, oa, oe, ol
	})

	start := time.Now()
	var stdout, stderr bytes.Buffer
	code := run([]string{"gate", r.taskDir}, &stdout, &stderr)
	elapsed := time.Since(start)
	if code != 2 {
		t.Fatalf("exit %d, want 2; out=%q err=%q", code, stdout.String(), stderr.String())
	}
	if elapsed < 500*time.Millisecond {
		t.Fatalf("gate ended early after %s, want long wait >= 600ms", elapsed)
	}
	if !strings.Contains(stderr.String(), "uncertain: still submitted after 600ms, it may yet arrive") {
		t.Fatalf("stderr = %q, want uncertain: still submitted after 600ms, it may yet arrive", stderr.String())
	}
	if !strings.Contains(stdout.String(), "gate: incomplete") {
		t.Fatalf("stdout = %q, want gate: incomplete", stdout.String())
	}
}
