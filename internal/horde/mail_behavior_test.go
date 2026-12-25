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

	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/testkit"
)

func TestTellSocketAndReadRequired(t *testing.T) {
	main, _ := testkit.Repo(t)
	base := t.TempDir()
	fake := filepath.Join(base, "fake")
	claudeDir := filepath.Join(base, "claude")
	managedDir := filepath.Join(base, "managed")
	dataDir := filepath.Join(base, "data")
	bin := filepath.Join(base, "bin")
	for _, d := range []string{fake, filepath.Join(claudeDir, "sessions"), managedDir, dataDir, bin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sockDir, err := os.MkdirTemp("/tmp", "hm-tell-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "200.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	frames := make(chan string, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var buf bytes.Buffer
			tmp := make([]byte, 4096)
			_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
			for {
				n, rerr := c.Read(tmp)
				if n > 0 {
					buf.Write(tmp[:n])
					if bytes.Contains(tmp[:n], []byte("\n")) {
						break
					}
				}
				if rerr != nil {
					break
				}
			}
			_ = c.Close()
			if buf.Len() > 0 {
				frames <- buf.String()
			}
		}
	}()

	t.Setenv("HORDE_HOME", dataDir)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("AGENTDECK_PROFILE", "")
	t.Setenv("AGENTDECK_INSTANCE_ID", "me-1")
	t.Setenv("FAKE", fake)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Chdir(main)

	origManaged, origStart, origAlive, origLinger, origWait := mail.ManagedSettingsDir, mail.ProcStartFn, mail.ProcessAliveFn, mail.SendFrameLinger, tellWait
	mail.ManagedSettingsDir = func() string { return managedDir }
	mail.ProcStartFn = func(pid int) (string, error) { return "Fri Dec 25 10:00:00 2026", nil }
	mail.ProcessAliveFn = func(pid int) bool { return true }
	mail.SendFrameLinger = 20 * time.Millisecond
	tellWait = 0
	t.Cleanup(func() {
		mail.ManagedSettingsDir, mail.ProcStartFn, mail.ProcessAliveFn, mail.SendFrameLinger, tellWait = origManaged, origStart, origAlive, origLinger, origWait
	})

	testkit.Write(t, filepath.Join(claudeDir, "settings.json"), `{"crossSessionInbound":"accept"}`)
	recBytes, _ := json.Marshal(mail.SessionRecord{
		PID:                 200,
		SessionID:           "sid-peer",
		MessagingSocketPath: sock,
		Tmux:                "ad_peer:@2.%1",
		ProcStart:           "Fri Dec 25 10:00:00 2026",
		Entrypoint:          "cli",
	})
	testkit.Write(t, filepath.Join(claudeDir, "sessions", "200.json"), string(recBytes))
	testkit.Write(t, filepath.Join(dataDir, "repos"), main+"\n")
	testkit.Write(t, filepath.Join(fake, "current.json"), `{"id":"me-1","title":"lead","profile":"personal"}`)
	testkit.Write(t, filepath.Join(fake, "rows.json"), `[{"id":"me-1","title":"lead","tool":"claude","status":"running","status_source":"live","tmux_session":"ad_lead"},
{"id":"peer-1","title":"peer","tool":"claude","status":"idle","status_source":"live","tmux_session":"ad_peer"}]`)
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), "#!/bin/sh\n"+
		"[ \"$1\" = -p ] && shift 2\n"+
		"case \"$1 $2\" in\n"+
		"\"profile list\") echo '{\"default_profile\":\"personal\",\"profiles\":[{\"name\":\"personal\"}]}' ;;\n"+
		"\"session current\") cat \"$FAKE/current.json\" ;;\n"+
		"\"list --json\") cat \"$FAKE/rows.json\" ;;\n"+
		"\"session send\") echo \"$*\" >> \"$FAKE/send-called\"; echo '{\"send_id\":\"bad\"}' ;;\n"+
		"esac\n")

	if err := os.MkdirAll(filepath.Join(main, ".horde"), 0o755); err != nil {
		t.Fatal(err)
	}
	msg := filepath.Join(main, ".horde", "m.md")
	testkit.Write(t, msg, "check this body text\n")

	// First call: sends one line to socket, calls no agent-deck session send, and is NOT yet delivered.
	var out, errb bytes.Buffer
	code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb)
	if code == 0 || strings.Contains(out.String(), "tell: delivered") {
		t.Fatalf("tell must not report delivered before mail read: code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	if _, err := os.Stat(filepath.Join(fake, "send-called")); !os.IsNotExist(err) {
		t.Fatalf("agent-deck session send must not be called when socket accepts")
	}
	var letterID string
	select {
	case raw := <-frames:
		var f struct {
			SessionID string `json:"session_id"`
			Message   struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			t.Fatalf("bad frame: %v (%q)", err, raw)
		}
		if f.SessionID != "sid-peer" || strings.Contains(f.Message.Content, "check this body text") {
			t.Fatalf("unexpected frame: %+v", f)
		}
		fields := strings.Fields(f.Message.Content)
		if len(fields) < 3 || !mail.IsMailID(fields[2]) {
			t.Fatalf("no letter id in %q", f.Message.Content)
		}
		letterID = fields[2]
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for socket frame")
	}

	// Target reads the letter.
	t.Setenv("AGENTDECK_INSTANCE_ID", "peer-1")
	out.Reset()
	errb.Reset()
	if rcode := run([]string{"mail", "read", letterID}, &out, &errb); rcode != 0 {
		t.Fatalf("mail read failed: code=%d err=%q", rcode, errb.String())
	}
	if !strings.HasSuffix(out.String(), "\ncheck this body text") {
		t.Fatalf("mail read output = %q", out.String())
	}

	// Re-run tell: now says delivered, and still no agent-deck session send and no second socket frame.
	t.Setenv("AGENTDECK_INSTANCE_ID", "me-1")
	out.Reset()
	errb.Reset()
	if code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb); code != 0 || !strings.Contains(out.String(), "tell: delivered to peer") {
		t.Fatalf("tell after read: code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	if _, err := os.Stat(filepath.Join(fake, "send-called")); !os.IsNotExist(err) {
		t.Fatalf("agent-deck session send must not be called")
	}
	select {
	case raw := <-frames:
		t.Fatalf("unexpected second socket frame after read: %q", raw)
	case <-time.After(100 * time.Millisecond):
	}
}
