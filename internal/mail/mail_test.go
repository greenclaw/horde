package mail

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/testkit"
)

func TestMain(m *testing.M) {
	root := testkit.Setup()
	code := m.Run()
	os.RemoveAll(root)
	os.Exit(code)
}

type testEnv struct {
	dataDir    string
	claudeDir  string
	managedDir string
	fakeDir    string
	sockDir    string
}

func setupEnv(t *testing.T) testEnv {
	t.Helper()
	base := t.TempDir()
	e := testEnv{
		dataDir:    filepath.Join(base, "data"),
		claudeDir:  filepath.Join(base, "claude"),
		managedDir: filepath.Join(base, "managed"),
		fakeDir:    filepath.Join(base, "fake"),
		sockDir:    filepath.Join(base, "sock"),
	}
	// Use a short socket path directory in /tmp on macOS (104-byte sun_path limit).
	sockDir, err := os.MkdirTemp("/tmp", "hm-sock-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	e.sockDir = sockDir

	for _, d := range []string{e.dataDir, filepath.Join(e.claudeDir, "sessions"), e.managedDir, e.fakeDir, filepath.Join(base, "bin")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HORDE_HOME", e.dataDir)
	t.Setenv("CLAUDE_CONFIG_DIR", e.claudeDir)
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	t.Setenv("AGENTDECK_PROFILE", "")
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", "")

	origManaged := ManagedSettingsDir
	origProcStart := ProcStartFn
	origAlive := ProcessAliveFn
	origLinger := SendFrameLinger
	ManagedSettingsDir = func() string { return e.managedDir }
	ProcStartFn = func(pid int) (string, error) { return "Fri Dec 25 10:00:00 2026", nil }
	ProcessAliveFn = func(pid int) bool { return true }
	SendFrameLinger = 20 * time.Millisecond
	t.Cleanup(func() {
		ManagedSettingsDir = origManaged
		ProcStartFn = origProcStart
		ProcessAliveFn = origAlive
		SendFrameLinger = origLinger
	})

	testkit.Executable(t, filepath.Join(base, "bin", "agent-deck"), "#!/bin/sh\n"+
		"[ \"$1\" = -p ] && { p=$2; shift 2; }\n"+
		"case \"$1 $2\" in\n"+
		"\"profile list\") echo '{\"default_profile\":\"personal\",\"profiles\":[{\"name\":\"personal\"}]}' ;;\n"+
		"\"list --json\") if [ -f \"$FAKE/rows.json\" ]; then cat \"$FAKE/rows.json\"; else echo '[]'; fi ;;\n"+
		"\"session send\")\n"+
		"  printf '%s\\n' \"$*\" >> \"$FAKE/send-args\"\n"+
		"  cat >> \"$FAKE/send-stdin\"\n"+
		"  printf '\\n---\\n' >> \"$FAKE/send-stdin\"\n"+
		"  if [ -n \"$FAKE_SEND_FAIL\" ]; then echo 'send failed' >&2; exit 1; fi\n"+
		"  echo '{\"send_id\":\"ad-1\"}'\n"+
		"  ;;\n"+
		"\"session send-status\")\n"+
		"  if [ -f \"$FAKE/status.json\" ]; then cat \"$FAKE/status.json\"; else echo '{\"state\":\"submitted\"}'; fi\n"+
		"  ;;\n"+
		"esac\n")
	t.Setenv("FAKE", e.fakeDir)
	t.Setenv("PATH", filepath.Join(base, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	return e
}

func (e testEnv) writeRows(t *testing.T, jsonStr string) {
	t.Helper()
	testkit.Write(t, filepath.Join(e.fakeDir, "rows.json"), jsonStr)
}

func (e testEnv) writeUserSettings(t *testing.T, jsonStr string) {
	t.Helper()
	testkit.Write(t, filepath.Join(e.claudeDir, "settings.json"), jsonStr)
}

func (e testEnv) writeManagedSettings(t *testing.T, name, jsonStr string) {
	t.Helper()
	testkit.Write(t, filepath.Join(e.managedDir, name), jsonStr)
}

func (e testEnv) writeSessionRecord(t *testing.T, name string, rec SessionRecord) {
	t.Helper()
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(e.claudeDir, "sessions", name), string(data))
}

func listenSocket(t *testing.T, path string) (<-chan string, func()) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan string, 16)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var buf bytes.Buffer
				tmp := make([]byte, 4096)
				_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
				for {
					n, err := c.Read(tmp)
					if n > 0 {
						buf.Write(tmp[:n])
						if bytes.Contains(tmp[:n], []byte("\n")) {
							break
						}
					}
					if err != nil {
						break
					}
				}
				if buf.Len() > 0 {
					ch <- buf.String()
				}
			}(conn)
		}
	}()
	return ch, func() { ln.Close() }
}

func TestSendSocketAndReadLifecycle(t *testing.T) {
	e := setupEnv(t)
	e.writeUserSettings(t, `{"crossSessionInbound":"accept"}`)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"claude","status":"idle","status_source":"live","tmux_session":"agentdeck_tgt"}]`)
	sock := filepath.Join(e.sockDir, "100.sock")
	frames, closeSock := listenSocket(t, sock)
	defer closeSock()

	e.writeSessionRecord(t, "100.json", SessionRecord{
		PID:                 100,
		SessionID:           "sid-current",
		MessagingSocketPath: sock,
		Tmux:                "agentdeck_tgt:@1.%1",
		ProcStart:           "Fri Dec 25 10:00:00 2026",
		Entrypoint:          "cli",
	})
	// A headless sdk-cli record in the same tmux pane must be ignored.
	e.writeSessionRecord(t, "101.json", SessionRecord{
		PID:                 101,
		SessionID:           "sid-sdk",
		MessagingSocketPath: filepath.Join(e.sockDir, "nope.sock"),
		Tmux:                "agentdeck_tgt:@1.%1",
		ProcStart:           "Fri Dec 25 10:00:00 2026",
		Entrypoint:          "sdk-cli",
	})

	target := deck.DeckSession{ID: "tgt-1", Title: "target", Profile: "personal", Tool: "claude"}
	text := "hello\nline 2 without trailing newline"
	id, err := SendWithOptions(target, text, "k1", SendOptions{Sender: "lead-a", SenderID: "lead-1", SenderProfile: "personal"})
	if err != nil {
		t.Fatalf("SendWithOptions: %v", err)
	}
	if !IsMailID(id) || len(id) != 15 {
		t.Fatalf("bad letter id: %q", id)
	}

	// Verify file permissions (0600 file, 0700 dir).
	p, err := letterPath("tgt-1", id)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("letter mode = %v, err = %v", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(filepath.Dir(p)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v, err = %v", fi.Mode().Perm(), err)
	}

	// Verify socket got one frame with no auth line and never the message text.
	select {
	case raw := <-frames:
		var f struct {
			MsgV      int    `json:"msgV"`
			Type      string `json:"type"`
			SessionID string `json:"session_id"`
			Priority  string `json:"priority"`
			Message   struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			t.Fatalf("frame not JSON: %v (%q)", err, raw)
		}
		if f.MsgV != 1 || f.Type != "user" || f.SessionID != "sid-current" || f.Priority != "next" || f.Message.Role != "user" {
			t.Fatalf("unexpected frame: %+v", f)
		}
		wantLine := `horde mail ` + id + ` from lead-a: run "horde mail read ` + id + `" and do what it says`
		if f.Message.Content != wantLine {
			t.Fatalf("content = %q, want %q", f.Message.Content, wantLine)
		}
		if strings.Contains(raw, "hello") {
			t.Fatalf("frame leaked letter text: %q", raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for socket frame")
	}

	// No agent-deck session send was called.
	if _, err := os.Stat(filepath.Join(e.fakeDir, "send-args")); !os.IsNotExist(err) {
		t.Fatalf("agent-deck session send should not have been called")
	}

	// Status is submitted while untaken.
	st, err := Status("personal", id)
	if err != nil || st.State != "submitted" {
		t.Fatalf("Status untaken = %+v, err=%v", st, err)
	}

	// Another session cannot read it.
	t.Setenv("AGENTDECK_INSTANCE_ID", "other-session")
	var out, errb bytes.Buffer
	if code := RunMail([]string{"read", id}, &out, &errb); code == 0 {
		t.Fatalf("expected refusal for wrong session, got stdout=%q", out.String())
	}

	// Target lists it.
	t.Setenv("AGENTDECK_INSTANCE_ID", "tgt-1")
	out.Reset()
	errb.Reset()
	if code := RunMail([]string{"list"}, &out, &errb); code != 0 || !strings.Contains(out.String(), id) {
		t.Fatalf("list code=%d out=%q err=%q", code, out.String(), errb.String())
	}

	// First read marks taken and prints sender line + exact bytes.
	out.Reset()
	errb.Reset()
	if code := RunMail([]string{"read", id}, &out, &errb); code != 0 {
		t.Fatalf("read code=%d err=%q", code, errb.String())
	}
	header, body, ok := strings.Cut(out.String(), "\n")
	if !ok || !strings.Contains(header, "lead-a") || !strings.Contains(header, "not the owner") {
		t.Fatalf("bad header: %q", header)
	}
	if body != text {
		t.Fatalf("body = %q, want exact %q", body, text)
	}

	// Status is now landed with LandedAt.
	st, err = Status("personal", id)
	if err != nil || st.State != "landed" || st.LandedAt == "" {
		t.Fatalf("Status taken = %+v, err=%v", st, err)
	}

	// Second read prints "already read at ..." + exact bytes.
	out.Reset()
	if code := RunMail([]string{"read", id}, &out, &errb); code != 0 {
		t.Fatalf("second read code=%d err=%q", code, errb.String())
	}
	if !strings.HasPrefix(out.String(), "already read at ") || !strings.HasSuffix(out.String(), "\n"+text) {
		t.Fatalf("second read = %q", out.String())
	}
}

func TestEmptyKeyMakesTwoLettersAndKeyReuses(t *testing.T) {
	e := setupEnv(t)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"kimi","status":"idle","status_source":"live"}]`)
	target := deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "kimi"}

	// While untaken, same text with empty key reuses the letter and rings it again.
	id1, err := Send(target, "same words", "")
	if err != nil {
		t.Fatal(err)
	}
	idSame, err := Send(target, "same words", "")
	if err != nil {
		t.Fatal(err)
	}
	if id1 != idSame {
		t.Fatalf("untaken empty-key resend gave different ids: %q vs %q", id1, idSame)
	}
	if l, _, _ := findLetter(id1); len(l.Rung) != 2 {
		t.Fatalf("expected untaken resend to ring again, got %d rungs", len(l.Rung))
	}
	// Once taken, empty key makes a new letter.
	if _, err := updateLetter("tgt-1", id1, func(disk *Letter) bool {
		disk.Taken = Now().UTC().Format(time.RFC3339)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	id2, err := Send(target, "same words", "")
	if err != nil {
		t.Fatal(err)
	}
	if id1 == id2 {
		t.Fatalf("empty key reused taken letter id %q", id1)
	}

	k1, err := Send(target, "keyed", "my-key")
	if err != nil {
		t.Fatal(err)
	}
	k2, err := Send(target, "keyed", "my-key")
	if err != nil {
		t.Fatal(err)
	}
	if k1 != k2 {
		t.Fatalf("same key gave different ids: %q vs %q", k1, k2)
	}
	if _, err := Send(target, "different", "my-key"); err == nil {
		t.Fatalf("expected error for same key with different text")
	}
}

func TestCrossSessionInboundSettingsGate(t *testing.T) {
	e := setupEnv(t)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"claude","status":"idle","status_source":"live","tmux_session":"agentdeck_tgt"}]`)
	sock := filepath.Join(e.sockDir, "s.sock")
	_, closeSock := listenSocket(t, sock)
	defer closeSock()
	e.writeSessionRecord(t, "100.json", SessionRecord{PID: 100, SessionID: "sid-1", MessagingSocketPath: sock, Tmux: "agentdeck_tgt:@0.%0", Entrypoint: "cli"})

	// Neither set -> false.
	if crossSessionInboundAccepted() {
		t.Fatal("expected false with no settings")
	}
	// User accept, no managed -> true.
	e.writeUserSettings(t, `{"crossSessionInbound":"accept"}`)
	if !crossSessionInboundAccepted() {
		t.Fatal("expected true with user accept")
	}
	// User accept + managed hold -> false.
	e.writeManagedSettings(t, "managed-settings.json", `{"crossSessionInbound":"hold"}`)
	if crossSessionInboundAccepted() {
		t.Fatal("expected false when managed holds")
	}
	// Invalid managed JSON -> false.
	e.writeManagedSettings(t, "managed-settings.json", `{broken`)
	if crossSessionInboundAccepted() {
		t.Fatal("expected false on invalid JSON")
	}
}

func TestRingChangedSocketsAndPruneOld(t *testing.T) {
	e := setupEnv(t)
	e.writeUserSettings(t, `{"crossSessionInbound":"accept"}`)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"claude","status":"idle","status_source":"live","tmux_session":"agentdeck_tgt"}]`)
	sock1 := filepath.Join(e.sockDir, "1.sock")
	sock2 := filepath.Join(e.sockDir, "2.sock")
	f1, c1 := listenSocket(t, sock1)
	defer c1()
	f2, c2 := listenSocket(t, sock2)
	defer c2()

	e.writeSessionRecord(t, "100.json", SessionRecord{PID: 100, SessionID: "sid-1", MessagingSocketPath: sock1, Tmux: "agentdeck_tgt:@0.%0", Entrypoint: "cli"})
	target := deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}
	id, err := Send(target, "wait for me", "rk1")
	if err != nil {
		t.Fatal(err)
	}
	<-f1

	// Same socket: RingChangedSockets sends nothing.
	RingChangedSockets(func(profile, id string) bool { return true }, nil)
	select {
	case raw := <-f1:
		t.Fatalf("unexpected re-ring on same socket: %q", raw)
	case <-time.After(100 * time.Millisecond):
	}

	// New socket: RingChangedSockets rings once on sock2.
	e.writeSessionRecord(t, "100.json", SessionRecord{PID: 100, SessionID: "sid-2", MessagingSocketPath: sock2, Tmux: "agentdeck_tgt:@0.%0", Entrypoint: "cli"})
	RingChangedSockets(func(profile, id string) bool { return true }, nil)
	select {
	case raw := <-f2:
		if !strings.Contains(raw, "sid-2") || !strings.Contains(raw, id) {
			t.Fatalf("unexpected re-ring frame: %q", raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected re-ring on new socket")
	}

	// PruneOld removes taken > 7 days, keeps untaken.
	oldTaken := Letter{ID: "hm-000000000001", TargetID: "tgt-1", Profile: "personal", Tool: "claude", Text: "old", Created: Now().Add(-10 * 24 * time.Hour).UTC().Format(time.RFC3339), Taken: Now().Add(-8 * 24 * time.Hour).UTC().Format(time.RFC3339)}
	if err := saveLetter(oldTaken); err != nil {
		t.Fatal(err)
	}
	PruneOld()
	if p, _ := letterPath("tgt-1", oldTaken.ID); fileExists(p) {
		t.Fatalf("old taken letter was not pruned")
	}
	if p, _ := letterPath("tgt-1", id); !fileExists(p) {
		t.Fatalf("untaken letter was pruned")
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func TestTypedStatusFailedKeepsLetterReadable(t *testing.T) {
	e := setupEnv(t)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"kimi","status":"idle","status_source":"live"}]`)
	target := deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "kimi"}
	id, err := Send(target, "hello", "")
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(e.fakeDir, "status.json"), `{"state":"failed","reason":"composer_blocked"}`)
	st, err := Status("personal", id)
	if err != nil || st.State != "failed" || st.Reason != "composer_blocked" {
		t.Fatalf("Status = %+v, err=%v", st, err)
	}
	// Letter stays intact and readable; once read, Status reports landed even after the failed ring.
	t.Setenv("AGENTDECK_INSTANCE_ID", "tgt-1")
	var out, errb bytes.Buffer
	if code := RunMail([]string{"read", id}, &out, &errb); code != 0 || !strings.Contains(out.String(), "hello") {
		t.Fatalf("letter should stay readable after failed ring: code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	st, err = Status("personal", id)
	if err != nil || st.State != "landed" {
		t.Fatalf("Status after read = %+v err=%v, want landed", st, err)
	}
}

func TestStatusReloadsLandedWhenSendStatusFails(t *testing.T) {
	e := setupEnv(t)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"kimi","status":"idle","status_source":"live"}]`)
	target := deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "kimi"}
	id, err := Send(target, "read meanwhile", "")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := letterPath("tgt-1", id)
	takenAt := Now().UTC().Format(time.RFC3339)
	takenFile := filepath.Join(e.fakeDir, "taken.json")
	raw := testkit.Read(t, p)
	testkit.Write(t, takenFile, `{"taken":"`+takenAt+`",`+raw[1:])
	// Fake send-status marks the letter taken on disk (simulating a concurrent mail read) and then fails.
	testkit.Executable(t, filepath.Join(filepath.Dir(e.fakeDir), "bin", "agent-deck"), "#!/bin/sh\n"+
		"[ \"$1\" = -p ] && shift 2\n"+
		"case \"$1 $2\" in\n"+
		"\"profile list\") echo '{\"default_profile\":\"personal\",\"profiles\":[{\"name\":\"personal\"}]}' ;;\n"+
		"\"session send-status\") cp \""+takenFile+"\" \""+p+"\"; echo 'boom' >&2; exit 1 ;;\n"+
		"*) exit 2 ;;\n"+
		"esac\n")

	st, err := Status("personal", id)
	if err != nil || st.State != "landed" || st.LandedAt != takenAt {
		t.Fatalf("Status = %+v, err=%v; want landed at %s", st, err, takenAt)
	}
}

func TestNestedSocketMismatchDoesNotMarkRead(t *testing.T) {
	e := setupEnv(t)
	e.writeUserSettings(t, `{"crossSessionInbound":"accept"}`)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"claude","status":"idle","status_source":"live","tmux_session":"agentdeck_tgt"}]`)
	sock := filepath.Join(e.sockDir, "real.sock")
	_, closeSock := listenSocket(t, sock)
	defer closeSock()
	e.writeSessionRecord(t, "100.json", SessionRecord{PID: 100, SessionID: "sid-main", MessagingSocketPath: sock, Tmux: "agentdeck_tgt:@0.%0", Entrypoint: "cli"})
	target := deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}
	id, err := Send(target, "secret order", "")
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("AGENTDECK_INSTANCE_ID", "tgt-1")
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", filepath.Join(e.sockDir, "nested.sock"))
	var out, errb bytes.Buffer
	if code := RunMail([]string{"read", id}, &out, &errb); code != 0 {
		t.Fatalf("read code=%d err=%q", code, errb.String())
	}
	if !strings.Contains(errb.String(), "not marking read") {
		t.Fatalf("expected mismatch warning on stderr, got %q", errb.String())
	}
	if st, _ := Status("personal", id); st.State == "landed" {
		t.Fatalf("nested session should not have marked letter landed")
	}
}

// In a dispatcher's sandbox agent-deck lists nothing, so no session record is found: the mark is the hook's, and the
// reader is told nothing (2026-12-25: one took the line for a fault).
func TestReadWithoutARecordIsSilent(t *testing.T) {
	e := setupEnv(t)
	l, err := Store(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}, "secret order", "", SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTDECK_INSTANCE_ID", "tgt-1")
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", filepath.Join(e.sockDir, "own.sock"))
	var out, errb bytes.Buffer
	if code := RunMail([]string{"read", l.ID}, &out, &errb); code != 0 || !strings.Contains(out.String(), "secret order") || errb.Len() != 0 {
		t.Fatalf("read: %d %q %q", code, out.String(), errb.String())
	}
	if !IsUntaken(l.ID) {
		t.Error("marked read without the hook")
	}
}

func TestMultipleCliRecordsFallBackToTyped(t *testing.T) {
	e := setupEnv(t)
	e.writeUserSettings(t, `{"crossSessionInbound":"accept"}`)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"claude","status":"idle","status_source":"live","tmux_session":"agentdeck_tgt"}]`)
	e.writeSessionRecord(t, "100.json", SessionRecord{PID: 100, SessionID: "s1", MessagingSocketPath: "/tmp/a.sock", Tmux: "agentdeck_tgt:@0.%0", Entrypoint: "cli"})
	e.writeSessionRecord(t, "101.json", SessionRecord{PID: 101, SessionID: "s2", MessagingSocketPath: "/tmp/b.sock", Tmux: "agentdeck_tgt:@0.%0", Entrypoint: "cli"})
	id, err := Send(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}, "hi", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.fakeDir, "send-args")); err != nil {
		t.Fatalf("expected fallback to agent-deck session send when multiple cli records exist")
	}
	if l, _, err := findLetter(id); err != nil || len(l.Rung) != 1 || l.Rung[0].By != "typed" {
		t.Fatalf("expected typed rung, got %+v err=%v", l.Rung, err)
	}
}

func TestLegacyIDPassesThroughToDeck(t *testing.T) {
	e := setupEnv(t)
	testkit.Write(t, filepath.Join(e.fakeDir, "status.json"), `{"state":"landed","landed_at":"2026-12-25T10:00:00Z"}`)
	st, err := Status("personal", "legacy-send-123")
	if err != nil || st.State != "landed" || st.LandedAt != "2026-12-25T10:00:00Z" {
		t.Fatalf("legacy Status = %+v, err=%v", st, err)
	}
}

func TestProcStartUsesUTC(t *testing.T) {
	t.Setenv("TZ", "Asia/Tokyo")
	got, err := procStart(os.Getpid())
	if err != nil {
		t.Fatalf("procStart: %v", err)
	}
	cmd := exec.Command("ps", "-o", "lstart=", "-p", jsonInt(os.Getpid()))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TZ=UTC", "LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	want := strings.TrimSpace(string(out))
	if got != want {
		t.Fatalf("procStart = %q, want UTC %q", got, want)
	}
}

func jsonInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestRepeatRingFailureKeepsLetterAndRecordsState(t *testing.T) {
	e := setupEnv(t)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"kimi","status":"idle","status_source":"live"}]`)
	target := deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "kimi"}
	id, err := Send(target, "keep this body", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SEND_FAIL", "1")
	if _, err := Ring(id); err == nil {
		t.Fatal("expected repeat Ring to return error")
	}
	l, _, err := findLetter(id)
	if err != nil || l.Text != "keep this body" || len(l.Rung) != 2 || l.Rung[1].State != "failed" {
		t.Fatalf("repeat Ring failure altered letter wrongly: %+v err=%v", l, err)
	}
	if st, serr := Status("personal", id); serr != nil || st.State != "failed" {
		t.Fatalf("Status after failed repeat ring = %+v err=%v, want failed", st, serr)
	}
}

func TestUntakenSameTextReusesLetterAndKeepsTextOnFailure(t *testing.T) {
	e := setupEnv(t)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"kimi","status":"idle","status_source":"live"}]`)
	target := deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "kimi"}
	t.Setenv("FAKE_SEND_FAIL", "1")
	id1, err := Send(target, "top-secret-token", "")
	if err == nil {
		t.Fatal("expected send failure")
	}
	l, _, lerr := findLetter(id1)
	if lerr != nil || l.Text != "top-secret-token" || len(l.Rung) != 1 || l.Rung[0].State != "failed" {
		t.Fatalf("expected failed rung with text preserved, got %+v err=%v", l, lerr)
	}
	// Repeat send without key reuses the same untaken letter and rings it again.
	t.Setenv("FAKE_SEND_FAIL", "")
	id2, err := Send(target, "top-secret-token", "")
	if err != nil || id2 != id1 {
		t.Fatalf("repeat Send = (%q, %v), want (%q, nil)", id2, err, id1)
	}
	l, _, _ = findLetter(id1)
	if len(l.Rung) != 2 || l.Rung[1].State != "submitted" {
		t.Fatalf("expected 2 rungs with latest submitted, got %+v", l.Rung)
	}
}

func TestStatusFailedReloadsBeforeMarkingRung(t *testing.T) {
	t.Run("preserves concurrent taken", func(t *testing.T) {
		e := setupEnv(t)
		e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"kimi","status":"idle","status_source":"live"}]`)
		id, err := Send(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "kimi"}, "body", "")
		if err != nil {
			t.Fatal(err)
		}
		p, _ := letterPath("tgt-1", id)
		// Simulate the target reading the letter right before agent-deck answers failed.
		bin := filepath.Join(filepath.Dir(e.fakeDir), "bin", "agent-deck")
		script := testkit.Read(t, bin)
		testkit.Executable(t, bin, strings.Replace(script,
			`if [ -f "$FAKE/status.json" ]; then cat "$FAKE/status.json"; else echo '{"state":"submitted"}'; fi`,
			`sed '1s/^{/{"taken":"2026-12-25T15:00:00Z",/' "`+p+`" > "`+p+`.tmp" && mv "`+p+`.tmp" "`+p+`"; echo '{"state":"failed","reason":"stale"}'`, 1))
		st, err := Status("personal", id)
		if err != nil || st.State != "landed" || st.LandedAt != "2026-12-25T15:00:00Z" {
			t.Fatalf("Status = %+v err=%v, want landed", st, err)
		}
		if l, _, _ := findLetter(id); l.Taken == "" {
			t.Fatalf("letter taken erased: %+v", l)
		}
	})

	t.Run("skips marking old rung after newer socket rung", func(t *testing.T) {
		e := setupEnv(t)
		e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"claude","status":"idle","status_source":"live"}]`)
		id, err := Send(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}, "body", "")
		if err != nil {
			t.Fatal(err)
		}
		l, _, _ := findLetter(id)
		if err := saveRung(&l, Rung{At: Now().UTC().Format(time.RFC3339), By: "socket", Socket: "/tmp/new.sock", State: "submitted"}); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(e.fakeDir, "status.json"), `{"state":"failed","reason":"old typed"}`)
		st, err := Status("personal", id)
		if err != nil || st.State != "submitted" {
			t.Fatalf("Status = %+v err=%v, want submitted", st, err)
		}
		if l, _, _ := findLetter(id); l.Text != "body" || l.Rung[len(l.Rung)-1].State != "submitted" {
			t.Fatalf("newer socket rung clobbered: %+v", l)
		}
	})
}

func TestProjectLocalHoldBlocksSocketAndHomeConfigFound(t *testing.T) {
	e := setupEnv(t)
	e.writeUserSettings(t, `{"crossSessionInbound":"accept"}`)
	proj := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(proj, ".claude", "settings.local.json"), `{"crossSessionInbound":"hold"}`)
	if crossSessionInboundAccepted(proj) {
		t.Fatal("target project settings.local.json hold must block socket ring")
	}

	// Caller uses a different CLAUDE_CONFIG_DIR while session record lives in HOME/.claude/sessions.
	homeDir := t.TempDir()
	homeClaude := filepath.Join(homeDir, ".claude")
	if err := os.MkdirAll(filepath.Join(homeClaude, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "other-claude"))
	rec := SessionRecord{PID: 200, SessionID: "sid-home", MessagingSocketPath: filepath.Join(e.sockDir, "h.sock"), Tmux: "agentdeck_home:@0.%0", Entrypoint: "cli"}
	b, _ := json.Marshal(rec)
	testkit.Write(t, filepath.Join(homeClaude, "sessions", "200.json"), string(b))
	got, ok := findRecordForTmux("agentdeck_home")
	if !ok || got.SessionID != "sid-home" {
		t.Fatalf("expected record from HOME/.claude/sessions, got %+v ok=%v", got, ok)
	}
}

func TestSendWithOptionsRingsExistingUnrungLetter(t *testing.T) {
	e := setupEnv(t)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"kimi","status":"idle","status_source":"live"}]`)
	target := deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "kimi"}
	l, err := Store(target, "unrung order", "k-unrung", SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := SendWithOptions(target, "unrung order", "k-unrung", SendOptions{Sender: "lead"})
	if err != nil || id != l.ID {
		t.Fatalf("SendWithOptions = (%q, %v), want (%q, nil)", id, err, l.ID)
	}
	after, _, err := findLetter(l.ID)
	if err != nil || len(after.Rung) != 1 || after.Rung[0].By != "typed" {
		t.Fatalf("expected existing unrung letter to be rung, got %+v err=%v", after, err)
	}
}

func TestUpdateLetterPreservesConcurrentFields(t *testing.T) {
	e := setupEnv(t)
	_ = e
	target := deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}
	l, err := Store(target, "secret", "", SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	stale := l
	// Simulate stop hook incrementing Offers concurrently on disk.
	if _, err := updateLetter(l.TargetID, l.ID, func(disk *Letter) bool {
		disk.Offers = 2
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if err := saveRung(&stale, Rung{At: Now().UTC().Format(time.RFC3339), By: "socket", Socket: "/tmp/s.sock", State: "submitted"}); err != nil {
		t.Fatal(err)
	}
	after, _, err := findLetter(l.ID)
	if err != nil || after.Offers != 2 || len(after.Rung) != 1 || after.Text != "secret" {
		t.Fatalf("updateLetter clobbered concurrent field: %+v err=%v", after, err)
	}
}

func TestManagedSettingsDirErrorFailsClosed(t *testing.T) {
	e := setupEnv(t)
	e.writeUserSettings(t, `{"crossSessionInbound":"accept"}`)
	// A regular file named managed-settings.d makes os.ReadDir fail with ENOTDIR (not ErrNotExist).
	testkit.Write(t, filepath.Join(e.managedDir, "managed-settings.d"), "not a dir")
	if crossSessionInboundAccepted() {
		t.Fatal("non-ErrNotExist error reading managed-settings.d must fail closed")
	}
}

func TestUntakenSameTextDifferentSendersStaySeparate(t *testing.T) {
	e := setupEnv(t)
	e.writeRows(t, `[{"id":"tgt-1","title":"lead","tool":"kimi","status":"idle","status_source":"live"}]`)
	target := deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "kimi"}
	idA, err := SendWithOptions(target, "done", "", SendOptions{Sender: "session-a", SenderID: "a-1"})
	if err != nil {
		t.Fatal(err)
	}
	idB, err := SendWithOptions(target, "done", "", SendOptions{Sender: "session-b", SenderID: "b-1"})
	if err != nil {
		t.Fatal(err)
	}
	if idA == idB {
		t.Fatalf("different senders with same text reused one letter %q", idA)
	}
	// Repeating from sender A still reuses A's untaken letter.
	idA2, err := SendWithOptions(target, "done", "", SendOptions{Sender: "session-a", SenderID: "a-1"})
	if err != nil || idA2 != idA {
		t.Fatalf("same sender retry = (%q, %v), want (%q, nil)", idA2, err, idA)
	}
}

func TestResolveRowMissingIsLandedAndCorruptIsUncertain(t *testing.T) {
	setupEnv(t)
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	// Absent mail root (e.g. wrong HORDE_HOME) is an error, NOT a pruned read letter.
	res, _ := ResolveRow("hm-deadbeef0001", "uncertain: still submitted", at)
	if !strings.HasPrefix(res, "uncertain: mail unreadable:") {
		t.Fatalf("absent mail root ResolveRow = %q, want uncertain: mail unreadable:...", res)
	}
	// Once mail root exists, a missing letter file was pruned after being taken -> landed at row time.
	root, _ := mailRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	res, gotAt := ResolveRow("hm-deadbeef0001", "uncertain: still submitted", at)
	if res != "landed" || !gotAt.Equal(at) {
		t.Fatalf("missing letter ResolveRow = (%q, %v), want (landed, %v)", res, gotAt, at)
	}
	corruptPath, _ := letterPath("tgt-1", "hm-deadbeef0002")
	if err := os.MkdirAll(filepath.Dir(corruptPath), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, corruptPath, "{not json")
	res, _ = ResolveRow("hm-deadbeef0002", "submitted", at)
	if !strings.HasPrefix(res, "uncertain: mail unreadable:") {
		t.Fatalf("corrupt letter ResolveRow = %q, want uncertain: mail unreadable:...", res)
	}
}

func TestFindLetterReturnsStatError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root bypasses chmod 000")
	}
	e := setupEnv(t)
	_ = e
	sd := filepath.Join(os.Getenv("HORDE_HOME"), "mail", "tgt-1")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sd, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sd, 0o700) })
	_, _, err := findLetter("hm-deadbeef0003")
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("findLetter on unreadable dir returned %v, want non-ErrNotExist error", err)
	}
	res, _ := ResolveRow("hm-deadbeef0003", "submitted", time.Now().UTC())
	if !strings.HasPrefix(res, "uncertain: mail unreadable:") {
		t.Fatalf("ResolveRow on unreadable dir = %q, want uncertain: mail unreadable:...", res)
	}
	// A healthy letter in a directory sorting after the unreadable one must still be found.
	goodDir := filepath.Join(os.Getenv("HORDE_HOME"), "mail", "zzz-good")
	if err := os.MkdirAll(goodDir, 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(goodDir, "hm-deadbeef0004.json"), `{"id":"hm-deadbeef0004","target_id":"zzz-good","profile":"personal","tool":"claude","text":"ok"}`)
	found, _, ferr := findLetter("hm-deadbeef0004")
	if ferr != nil || found.ID != "hm-deadbeef0004" {
		t.Fatalf("findLetter missed healthy letter after unreadable dir: %+v err=%v", found, ferr)
	}
}

func TestRungByHorde(t *testing.T) {
	e := setupEnv(t)
	e.writeRows(t, `[{"id":"t-1","tool":"claude","status":"running","status_source":"live","tmux_session":"tm-1"}]`)
	e.writeSessionRecord(t, "4242.json", SessionRecord{
		PID:                 4242,
		SessionID:           "cs-1",
		MessagingSocketPath: "/tmp/s.sock",
		Tmux:                "tm-1",
		ProcStart:           "Fri Dec 25 10:00:00 2026",
		Entrypoint:          "cli",
		Cwd:                 t.TempDir(),
	})
	write := func(l Letter) {
		t.Helper()
		if err := saveLetter(l); err != nil {
			t.Fatal(err)
		}
	}
	now := "2026-12-25T10:00:00Z"
	cases := map[string]struct {
		id     string
		letter *Letter
		want   bool
	}{
		"non-mail id": {id: "q-1", want: false},
		"missing":     {id: "hm-000000000099", want: false},
		"queued (no rungs)": {
			id: "hm-000000000001",
			letter: &Letter{
				ID: "hm-000000000001", TargetID: "t-1", Profile: "personal", Tool: "claude", Text: "hi", Created: now,
			},
			want: false,
		},
		"socket submitted": {
			id: "hm-000000000002",
			letter: &Letter{
				ID: "hm-000000000002", TargetID: "t-1", Profile: "personal", Tool: "claude", Text: "hi", Created: now,
				Rung: []Rung{{At: now, By: "socket", Socket: "/tmp/s.sock", State: "submitted"}},
			},
			want: true,
		},
		"socket submitted, restarted to another socket": {
			id: "hm-000000000011",
			letter: &Letter{
				ID: "hm-000000000011", TargetID: "t-1", Profile: "personal", Tool: "claude", Text: "hi", Created: now,
				Rung: []Rung{{At: now, By: "socket", Socket: "/tmp/old.sock", State: "submitted"}},
			},
			want: false,
		},
		"socket submitted, no live claude record": {
			id: "hm-000000000012",
			letter: &Letter{
				ID: "hm-000000000012", TargetID: "t-gone", Profile: "personal", Tool: "claude", Text: "hi", Created: now,
				Rung: []Rung{{At: now, By: "socket", Socket: "/tmp/s.sock", State: "submitted"}},
			},
			want: false,
		},
		"socket submitted, empty socket": {
			id: "hm-000000000013",
			letter: &Letter{
				ID: "hm-000000000013", TargetID: "t-1", Profile: "personal", Tool: "claude", Text: "hi", Created: now,
				Rung: []Rung{{At: now, By: "socket", Socket: "", State: "submitted"}},
			},
			want: false,
		},
		"direct tmux submitted": {
			id: "hm-000000000003",
			letter: &Letter{
				ID: "hm-000000000003", TargetID: "t-1", Profile: "personal", Tool: "antigravity", Direct: true, Text: "hi", Created: now,
				Rung: []Rung{{At: now, By: "typed", State: "submitted"}},
			},
			want: true,
		},
		"agent-deck typed submitted": {
			id: "hm-000000000004",
			letter: &Letter{
				ID: "hm-000000000004", TargetID: "t-1", Profile: "personal", Tool: "claude", Direct: false, Text: "hi", Created: now,
				Rung: []Rung{{At: now, By: "typed", SendID: "q-1", State: "submitted"}},
			},
			want: false,
		},
		"direct with send_id": {
			id: "hm-000000000005",
			letter: &Letter{
				ID: "hm-000000000005", TargetID: "t-1", Profile: "personal", Tool: "antigravity", Direct: true, Text: "hi", Created: now,
				Rung: []Rung{{At: now, By: "typed", SendID: "q-1", State: "submitted"}},
			},
			want: false,
		},
		"socket taken": {
			id: "hm-000000000006",
			letter: &Letter{
				ID: "hm-000000000006", TargetID: "t-1", Profile: "personal", Tool: "claude", Text: "hi", Created: now, Taken: now,
				Rung: []Rung{{At: now, By: "socket", Socket: "/tmp/s.sock", State: "submitted"}},
			},
			want: false,
		},
		"socket failed": {
			id: "hm-000000000007",
			letter: &Letter{
				ID: "hm-000000000007", TargetID: "t-1", Profile: "personal", Tool: "claude", Text: "hi", Created: now,
				Rung: []Rung{{At: now, By: "socket", Socket: "/tmp/s.sock", State: "failed", Reason: "closed"}},
			},
			want: false,
		},
		"direct uncertain": {
			id: "hm-000000000008",
			letter: &Letter{
				ID: "hm-000000000008", TargetID: "t-1", Profile: "personal", Tool: "antigravity", Direct: true, Text: "hi", Created: now,
				Rung: []Rung{{At: now, By: "typed", State: "uncertain", Reason: "no enter"}},
			},
			want: false,
		},
		"agent-deck then socket": {
			id: "hm-000000000009",
			letter: &Letter{
				ID: "hm-000000000009", TargetID: "t-1", Profile: "personal", Tool: "claude", Text: "hi", Created: now,
				Rung: []Rung{
					{At: now, By: "typed", SendID: "q-1", State: "submitted"},
					{At: now, By: "socket", Socket: "/tmp/s.sock", State: "submitted"},
				},
			},
			want: true,
		},
		"socket then agent-deck": {
			id: "hm-000000000010",
			letter: &Letter{
				ID: "hm-000000000010", TargetID: "t-1", Profile: "personal", Tool: "claude", Text: "hi", Created: now,
				Rung: []Rung{
					{At: now, By: "socket", Socket: "/tmp/s.sock", State: "submitted"},
					{At: now, By: "typed", SendID: "q-2", State: "submitted"},
				},
			},
			want: false,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if c.letter != nil {
				write(*c.letter)
			}
			if got := RungByHorde(c.id); got != c.want {
				t.Fatalf("RungByHorde(%q) = %v, want %v", c.id, got, c.want)
			}
		})
	}
}

func TestUpdateLetterSerializesConcurrentUpdates(t *testing.T) {
	e := setupEnv(t)
	e.writeUserSettings(t, `{"crossSessionInbound":"accept"}`)
	sockPath := filepath.Join(e.sockDir, "s.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	frameSeen := make(chan struct{}, 2)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			sc := bufio.NewScanner(conn)
			if sc.Scan() {
				frameSeen <- struct{}{}
			}
			conn.Close()
		}
	}()

	proj := t.TempDir()
	e.writeRows(t, `[{"id":"tgt-1","title":"lead","tool":"claude","status":"idle","status_source":"live","tmux_session":"tm-1"}]`)
	e.writeSessionRecord(t, "1234.json", SessionRecord{
		PID:                 1234,
		SessionID:           "sid-1",
		MessagingSocketPath: sockPath,
		Tmux:                "tm-1:0.0",
		ProcStart:           "Fri Dec 25 10:00:00 2026",
		Entrypoint:          "cli",
		Cwd:                 proj,
	})

	id, err := SendWithOptions(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude", Path: proj}, "hello", "", SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatalf("initial SendWithOptions: %v", err)
	}
	<-frameSeen

	origNow := Now
	defer func() { Now = origNow }()
	var entered atomic.Bool
	ringDone := make(chan error, 1)
	Now = func() time.Time {
		if entered.CompareAndSwap(false, true) {
			go func() {
				_, rerr := Ring(id)
				ringDone <- rerr
			}()
			<-frameSeen
			select {
			case rerr := <-ringDone:
				ringDone <- rerr // put back so the caller's read after RunMail never blocks
				t.Errorf("Ring finished updateLetter while runRead held the lock (err=%v)", rerr)
			case <-time.After(300 * time.Millisecond):
			}
		}
		return time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	}

	t.Setenv("AGENTDECK_INSTANCE_ID", "tgt-1")
	var out, errOut bytes.Buffer
	if code := RunMail([]string{"read", id}, &out, &errOut); code != 0 {
		t.Fatalf("RunMail read exit %d: %s", code, errOut.String())
	}
	if rerr := <-ringDone; rerr != nil {
		t.Fatalf("concurrent Ring error: %v", rerr)
	}

	after, _, err := findLetter(id)
	if err != nil {
		t.Fatalf("findLetter: %v", err)
	}
	if after.Taken == "" {
		t.Fatalf("updateLetter clobbered concurrent update (wiped Taken): %+v", after)
	}
	if len(after.Rung) != 2 {
		t.Fatalf("updateLetter clobbered concurrent update (lost rung entry): got len(Rung)=%d, want 2 (%+v)", len(after.Rung), after.Rung)
	}
}

func TestRunMailReadReadOnlyMailbox(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	setupEnv(t)
	l, err := Store(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}, "hello world", "", SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := letterPath("tgt-1", l.ID)
	if err != nil {
		t.Fatal(err)
	}
	sd := filepath.Dir(p)
	if err := os.Chmod(sd, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sd, 0o700) })

	t.Setenv("AGENTDECK_INSTANCE_ID", "tgt-1")
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", "")
	var out, errOut bytes.Buffer
	if code := RunMail([]string{"read", l.ID}, &out, &errOut); code != 0 {
		t.Fatalf("RunMail read on read-only dir exit %d: %s", code, errOut.String())
	}
	want := readHeader(l) + "\nhello world"
	if out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", errOut.String())
	}
	after, err := loadLetter(p)
	if err != nil || after.Taken != "" {
		t.Fatalf("after = %+v, err = %v; want Taken empty", after, err)
	}
}

func TestPruneOldRemovesLockFileAndMissingSkipsLock(t *testing.T) {
	setupEnv(t)
	origNow := Now
	defer func() { Now = origNow }()

	old := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	Now = func() time.Time { return old }
	l, err := Store(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}, "old", "", SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := updateLetter("tgt-1", l.ID, func(disk *Letter) bool {
		disk.Taken = old.Format(time.RFC3339)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	p, _ := letterPath("tgt-1", l.ID)
	lockPath := p + ".lock"
	testkit.Write(t, lockPath, "")

	Now = func() time.Time { return old.Add(KeepTakenFor + time.Hour) }
	PruneOld()
	if fileExists(p) || fileExists(lockPath) {
		t.Fatalf("PruneOld left letter=%v lock=%v", fileExists(p), fileExists(lockPath))
	}

	missingID := "hm-00000000dead"
	mp, _ := letterPath("tgt-1", missingID)
	if _, err := updateLetter("tgt-1", missingID, func(disk *Letter) bool { return true }); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("updateLetter missing err = %v, want ErrNotExist", err)
	}
	if fileExists(mp + ".lock") {
		t.Fatalf("updateLetter created orphan lock file %s for missing letter", mp+".lock")
	}
}

func TestUpdateLetterTimesOutAndMailReadStillPrints(t *testing.T) {
	setupEnv(t)
	origTimeout := updateLockTimeout
	updateLockTimeout = 50 * time.Millisecond
	defer func() { updateLockTimeout = origTimeout }()

	l, err := Store(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}, "still readable", "", SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := letterPath("tgt-1", l.ID)
	if err != nil {
		t.Fatal(err)
	}
	lf, err := os.OpenFile(p+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AGENTDECK_INSTANCE_ID", "tgt-1")
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", "")
	done := make(chan struct{})
	var code int
	var out, errOut bytes.Buffer
	go func() {
		code = RunMail([]string{"read", l.ID}, &out, &errOut)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunMail read hung waiting for locked letter")
	}
	if code != 0 {
		t.Fatalf("RunMail read exit %d: %s", code, errOut.String())
	}
	if want := readHeader(l) + "\nstill readable"; out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}
	after, err := loadLetter(p)
	if err != nil || after.Taken != "" {
		t.Fatalf("after = %+v, err = %v; want Taken empty", after, err)
	}
}

func TestPruneOldSkipsLockedLetter(t *testing.T) {
	setupEnv(t)
	origNow := Now
	defer func() { Now = origNow }()

	old := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	Now = func() time.Time { return old }
	l, err := Store(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}, "old", "", SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := updateLetter("tgt-1", l.ID, func(disk *Letter) bool {
		disk.Taken = old.Format(time.RFC3339)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	p, _ := letterPath("tgt-1", l.ID)
	lockPath := p + ".lock"
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	Now = func() time.Time { return old.Add(KeepTakenFor + time.Hour) }
	PruneOld()
	if !fileExists(p) || !fileExists(lockPath) {
		t.Fatalf("PruneOld removed locked letter=%v lock=%v", !fileExists(p), !fileExists(lockPath))
	}
}

func TestCrossSessionInboundChecksWorktreeAndRepoRoot(t *testing.T) {
	e := setupEnv(t)
	e.writeUserSettings(t, `{"crossSessionInbound":"accept"}`)

	// Case 1: linked worktree with .horde in main checkout; hold in worktree root, cwd is worktree subdir.
	mainDir, _ := testkit.Repo(t)
	baseSHA := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	wt := filepath.Join(t.TempDir(), "wt-sub")
	testkit.Git(t, mainDir, "worktree", "add", "-b", "feature/task/SUB-1", wt, baseSHA)
	sub := filepath.Join(wt, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wt, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(wt, ".claude", "settings.local.json"), `{"crossSessionInbound":"hold"}`)

	if crossSessionInboundAccepted(sub) {
		t.Fatalf("crossSessionInboundAccepted(%s) = true, want false (worktree root says hold)", sub)
	}

	// Case 1b: symlink pointing directly to worktree subdir.
	linkSub := filepath.Join(t.TempDir(), "link-to-sub")
	if err := os.Symlink(sub, linkSub); err != nil {
		t.Fatal(err)
	}
	if crossSessionInboundAccepted(linkSub) {
		t.Fatalf("crossSessionInboundAccepted(%s) = true, want false (symlink to held worktree subdir)", linkSub)
	}

	// Case 1c: hold in main checkout, clean worktree subdir.
	if err := os.Remove(filepath.Join(wt, ".claude", "settings.local.json")); err != nil {
		t.Fatal(err)
	}
	if !crossSessionInboundAccepted(sub) {
		t.Fatalf("crossSessionInboundAccepted(%s) = false, want true (no hold anywhere)", sub)
	}
	if err := os.MkdirAll(filepath.Join(mainDir, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(mainDir, ".claude", "settings.json"), `{"crossSessionInbound":"refuse"}`)
	if crossSessionInboundAccepted(sub) {
		t.Fatalf("crossSessionInboundAccepted(%s) = true, want false (main checkout says refuse)", sub)
	}

	// Case 2: git repo WITHOUT .horde/ directory; hold and corrupt JSON in repo root, cwd is subdir.
	bareMain := t.TempDir()
	testkit.Git(t, bareMain, "init")
	bareSub := filepath.Join(bareMain, "deep", "sub")
	if err := os.MkdirAll(bareSub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(bareMain, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(bareMain, ".claude", "settings.json"), `{"crossSessionInbound":"hold"}`)
	if crossSessionInboundAccepted(bareSub) {
		t.Fatalf("crossSessionInboundAccepted(%s) = true, want false (repo without .horde says hold)", bareSub)
	}
	testkit.Write(t, filepath.Join(bareMain, ".claude", "settings.json"), `{not json`)
	if crossSessionInboundAccepted(bareSub) {
		t.Fatalf("crossSessionInboundAccepted(%s) = true, want false (repo without .horde has corrupt settings)", bareSub)
	}

	// Case 3: malformed or unreadable .git file in worktree root fails closed even if hold is there.
	badGit := t.TempDir()
	badSub := filepath.Join(badGit, "sub")
	if err := os.MkdirAll(badSub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(badGit, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(badGit, ".claude", "settings.local.json"), `{"crossSessionInbound":"hold"}`)
	testkit.Write(t, filepath.Join(badGit, ".git"), "not-a-gitdir-pointer\n")
	if crossSessionInboundAccepted(badSub) {
		t.Fatalf("crossSessionInboundAccepted(%s) = true, want false (malformed .git file)", badSub)
	}
	// Case 3b: missing gitdir target with no hold in the worktree itself must still fail closed.
	missingWt := t.TempDir()
	missingSub := filepath.Join(missingWt, "sub")
	if err := os.MkdirAll(missingSub, 0o700); err != nil {
		t.Fatal(err)
	}
	missingGitDir := filepath.Join(t.TempDir(), "missing-admin-dir")
	testkit.Write(t, filepath.Join(missingWt, ".git"), "gitdir: "+missingGitDir+"\n")
	if crossSessionInboundAccepted(missingSub) {
		t.Fatalf("crossSessionInboundAccepted(%s) = true, want false (missing gitdir target)", missingSub)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(filepath.Join(badGit, ".git"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(badGit, ".git"), 0o600) })
		if crossSessionInboundAccepted(badSub) {
			t.Fatalf("crossSessionInboundAccepted(%s) = true, want false (unreadable .git file)", badSub)
		}
	}
}

func TestResolveRowReportsUnrungLetterAsQueued(t *testing.T) {
	setupEnv(t)
	l, err := Store(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}, "hello", "", SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	st, serr := Status(l.Profile, l.ID)
	if serr != nil || st.State != "queued" {
		t.Fatalf("Status = (%+v, %v), want queued", st, serr)
	}
	got, gotAt := ResolveRow(l.ID, "queued", at)
	if got != "queued" || !gotAt.Equal(at) {
		t.Fatalf("ResolveRow = (%q, %v), want (%q, %v)", got, gotAt, "queued", at)
	}
}

func TestStatusReturnsErrorWhenFailedRungUpdateTimesOut(t *testing.T) {
	e := setupEnv(t)
	origTimeout := updateLockTimeout
	updateLockTimeout = 50 * time.Millisecond
	defer func() { updateLockTimeout = origTimeout }()

	testkit.Write(t, filepath.Join(e.fakeDir, "status.json"), `{"state":"failed","reason":"composer_blocked"}`)
	l, err := Store(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}, "hello", "", SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if err := saveRung(&l, Rung{At: Now().UTC().Format(time.RFC3339), By: "typed", SendID: "q-1", State: "submitted"}); err != nil {
		t.Fatal(err)
	}
	p, err := letterPath("tgt-1", l.ID)
	if err != nil {
		t.Fatal(err)
	}
	lf, err := os.OpenFile(p+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	st, serr := Status(l.Profile, l.ID)
	if serr == nil || !strings.Contains(serr.Error(), "composer_blocked") {
		t.Fatalf("Status = (%+v, %v), want error naming composer_blocked", st, serr)
	}
	if got, _ := ResolveRow(l.ID, "submitted", time.Now().UTC()); got != "submitted" {
		t.Fatalf("ResolveRow = %q, want %q", got, "submitted")
	}
}

func TestRingChangedSocketsSkipsLetterReadDuringLiveCheck(t *testing.T) {
	e := setupEnv(t)
	e.writeUserSettings(t, `{"crossSessionInbound":"accept"}`)
	e.writeRows(t, `[{"id":"tgt-1","title":"target","tool":"claude","status":"idle","status_source":"live","tmux_session":"agentdeck_tgt"}]`)
	t.Setenv("AGENTDECK_INSTANCE_ID", "tgt-1")
	t.Setenv("AGENTDECK_PROFILE", "personal")

	sock1 := filepath.Join(e.sockDir, "old.sock")
	sock2 := filepath.Join(e.sockDir, "new.sock")
	f2, c2 := listenSocket(t, sock2)
	defer c2()

	e.writeSessionRecord(t, "100.json", SessionRecord{PID: 100, SessionID: "sid-2", MessagingSocketPath: sock2, Tmux: "agentdeck_tgt:@0.%0", Entrypoint: "cli"})
	l, err := Store(deck.DeckSession{ID: "tgt-1", Profile: "personal", Tool: "claude"}, "hello", "", SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if err := saveRung(&l, Rung{At: Now().UTC().Format(time.RFC3339), By: "socket", Socket: sock1, State: "submitted"}); err != nil {
		t.Fatal(err)
	}

	liveStarted := make(chan struct{})
	liveRelease := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		RingChangedSockets(func(profile, targetID string) bool {
			close(liveStarted)
			<-liveRelease
			return true
		}, nil)
	}()

	<-liveStarted
	var readOut, readErr bytes.Buffer
	if code := RunMail([]string{"read", l.ID}, &readOut, &readErr); code != 0 {
		close(liveRelease)
		t.Fatalf("horde mail read failed (%d): %s %s", code, readOut.String(), readErr.String())
	}
	close(liveRelease)
	<-done

	select {
	case msg := <-f2:
		t.Fatalf("RingChangedSockets rang an already-read letter (%s): %s", l.ID, msg)
	case <-time.After(100 * time.Millisecond):
	}
}
