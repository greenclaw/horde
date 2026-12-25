package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestLaunchTranscript(t *testing.T) {
	t.Run("explicit path wins", func(t *testing.T) {
		tr, known, err := LaunchTranscript("/some/file.jsonl", "bad id")
		if err != nil || !known || tr != "/some/file.jsonl" {
			t.Fatalf("got (%q, %v, %v)", tr, known, err)
		}
	})
	t.Run("neither path nor valid claude id", func(t *testing.T) {
		for _, id := range []string{"", "../escape", "bad id"} {
			tr, known, err := LaunchTranscript("", id)
			if err != nil || known || tr != "" {
				t.Errorf("id=%q: got (%q, %v, %v), want (\"\", false, nil)", id, tr, known, err)
			}
		}
	})
	t.Run("valid claude id with no file yet is known and empty", func(t *testing.T) {
		t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
		tr, known, err := LaunchTranscript("", "abc-123")
		if err != nil || !known || tr != "" {
			t.Fatalf("got (%q, %v, %v), want (\"\", true, nil)", tr, known, err)
		}
	})
	t.Run("valid claude id finds single file", func(t *testing.T) {
		cfg := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", cfg)
		want := filepath.Join(cfg, "projects", "-proj", "abc-123.jsonl")
		if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, want, "")
		tr, known, err := LaunchTranscript("", "abc-123")
		if err != nil || !known || tr != want {
			t.Fatalf("got (%q, %v, %v), want (%q, true, nil)", tr, known, err, want)
		}
	})
	t.Run("multiple files for same claude id errors", func(t *testing.T) {
		cfg := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", cfg)
		for _, p := range []string{"-a", "-b"} {
			f := filepath.Join(cfg, "projects", p, "abc-123.jsonl")
			if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, f, "")
		}
		_, known, err := LaunchTranscript("", "abc-123")
		if err == nil || known || !strings.Contains(err.Error(), "2 files") {
			t.Fatalf("got (known=%v, err=%v), want 2 files error", known, err)
		}
	})
}

func TestTranscriptHasLine(t *testing.T) {
	const line = "Task T1: implement. Brief: /x/.horde/tasks/T1/brief.md"
	t.Run("empty or missing path returns false nil", func(t *testing.T) {
		for _, p := range []string{"", filepath.Join(t.TempDir(), "missing.jsonl")} {
			has, err := TranscriptHasLine(p, line)
			if has || err != nil {
				t.Errorf("path=%q: got (%v, %v)", p, has, err)
			}
		}
	})
	t.Run("directory returns read error", func(t *testing.T) {
		has, err := TranscriptHasLine(t.TempDir(), line)
		if has || err == nil {
			t.Fatalf("got (%v, %v), want error", has, err)
		}
	})
	t.Run("matches string and block content, ignores sidechain and assistant", func(t *testing.T) {
		cases := map[string]struct {
			body string
			want bool
		}{
			"string":    {`{"type":"user","isSidechain":false,"message":{"role":"user","content":"` + line + `"}}` + "\n", true},
			"blocks":    {`{"type":"user","isSidechain":false,"message":{"role":"user","content":[{"type":"text","text":"` + line + `"}]}}` + "\n", true},
			"sidechain": {`{"type":"user","isSidechain":true,"message":{"role":"user","content":"` + line + `"}}` + "\n", false},
			"assistant": {`{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":"` + line + `"}}` + "\n", false},
			"other":     {`{"type":"user","isSidechain":false,"message":{"role":"user","content":"something else"}}` + "\n", false},
		}
		for name, c := range cases {
			p := filepath.Join(t.TempDir(), name+".jsonl")
			testkit.Write(t, p, c.body)
			has, err := TranscriptHasLine(p, line)
			if err != nil || has != c.want {
				t.Errorf("%s: got (%v, %v), want (%v, nil)", name, has, err, c.want)
			}
		}
	})
}
