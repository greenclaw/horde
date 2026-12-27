package executor

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/testkit"
)

func TestStatusMissingBrief(t *testing.T) {
	dir := t.TempDir()
	var out, errBuf bytes.Buffer
	code := RunStatus([]string{dir}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("got exit %d, want 1 (stderr: %s)", code, errBuf.String())
	}
}

func TestReadSessionContextUsesClaudeConfigDir(t *testing.T) {
	const claudeID = "11111111-2222-3333-4444-555555555555"

	t.Run("reads CLAUDE_CONFIG_DIR", func(t *testing.T) {
		home := t.TempDir()
		cfg := t.TempDir()
		trDir := filepath.Join(cfg, "projects", "proj-a")
		if err := os.MkdirAll(trDir, 0o700); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(trDir, claudeID+".jsonl"), usageLine(250000))
		t.Setenv("HOME", home)
		t.Setenv("CLAUDE_CONFIG_DIR", cfg)

		c, err := readSessionContext(deck.DeckSession{Claude: claudeID}, StatusProfileRow{})
		if err != nil {
			t.Fatalf("readSessionContext: %v", err)
		}
		n, ok := c.tokens()
		if !ok || n != 250000 {
			t.Fatalf("tokens() = (%d, %v), want (250000, true)", n, ok)
		}
	})

	t.Run("falls back to meta.Claude", func(t *testing.T) {
		home := t.TempDir()
		cfg := t.TempDir()
		trDir := filepath.Join(cfg, "projects", "proj-b")
		if err := os.MkdirAll(trDir, 0o700); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(trDir, claudeID+".jsonl"), usageLine(12345))
		t.Setenv("HOME", home)
		t.Setenv("CLAUDE_CONFIG_DIR", cfg)

		c, err := readSessionContext(deck.DeckSession{}, StatusProfileRow{Claude: claudeID})
		if err != nil {
			t.Fatalf("readSessionContext: %v", err)
		}
		n, ok := c.tokens()
		if !ok || n != 12345 {
			t.Fatalf("tokens() = (%d, %v), want (12345, true)", n, ok)
		}
	})

	t.Run("errors on ambiguous matches", func(t *testing.T) {
		home := t.TempDir()
		cfg := t.TempDir()
		for _, p := range []string{"proj-1", "proj-2"} {
			trDir := filepath.Join(cfg, "projects", p)
			if err := os.MkdirAll(trDir, 0o700); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(trDir, claudeID+".jsonl"), usageLine(1000))
		}
		t.Setenv("HOME", home)
		t.Setenv("CLAUDE_CONFIG_DIR", cfg)

		if _, err := readSessionContext(deck.DeckSession{Claude: claudeID}, StatusProfileRow{}); err == nil || !strings.Contains(err.Error(), "2 files") {
			t.Fatalf("err = %v, want ambiguous match error naming 2 files", err)
		}
	})

	t.Run("unknown when missing", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())

		_, err := readSessionContext(deck.DeckSession{Claude: claudeID}, StatusProfileRow{})
		if err == nil || err.Error() != "transcript path is unknown" {
			t.Fatalf("err = %v, want %q", err, "transcript path is unknown")
		}
	})

	t.Run("falls back to ~/.claude when CLAUDE_CONFIG_DIR has no match", func(t *testing.T) {
		home := t.TempDir()
		cfg := t.TempDir()
		trDir := filepath.Join(home, ".claude", "projects", "proj-home")
		if err := os.MkdirAll(trDir, 0o700); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(trDir, claudeID+".jsonl"), usageLine(222000))
		t.Setenv("HOME", home)
		t.Setenv("CLAUDE_CONFIG_DIR", cfg)

		c, err := readSessionContext(deck.DeckSession{Claude: claudeID}, StatusProfileRow{})
		if err != nil {
			t.Fatalf("readSessionContext: %v", err)
		}
		n, ok := c.tokens()
		if !ok || n != 222000 {
			t.Fatalf("tokens() = (%d, %v), want (222000, true)", n, ok)
		}
	})
}

func TestSymlinkedTaskDirResolved(t *testing.T) {
	r := newMenuRig(t, "", "")
	linkDir := filepath.Join(t.TempDir(), "link-to-mn-1")
	if err := os.Symlink(r.taskDir, linkDir); err != nil {
		t.Fatal(err)
	}

	t.Run("RunStatus", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if code := RunStatus([]string{linkDir}, &out, &errOut); code != 0 {
			t.Fatalf("RunStatus exit %d: %s", code, errOut.String())
		}
		if !strings.Contains(out.String(), "session: sess-1") {
			t.Fatalf("RunStatus failed to resolve symlinked task directory:\n%s", out.String())
		}
	})

	t.Run("RunSend file", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if code := RunSend([]string{linkDir, r.msg}, &out, &errOut); code != 0 {
			t.Fatalf("RunSend exit %d: stdout=%s stderr=%s", code, out.String(), errOut.String())
		}
	})

	t.Run("RunSend -m", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if code := RunSend([]string{linkDir, "-m", "hello via symlink"}, &out, &errOut); code != 0 {
			t.Fatalf("RunSend -m exit %d: stdout=%s stderr=%s", code, out.String(), errOut.String())
		}
		if !strings.Contains(out.String(), "send: landed") {
			t.Fatalf("RunSend -m stdout = %q, stderr = %q", out.String(), errOut.String())
		}
	})
}
