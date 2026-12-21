package deck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestMain(m *testing.M) {
	root := testkit.Setup()
	code := m.Run()
	os.RemoveAll(root)
	os.Exit(code)
}

// fakeSendDeck puts a fake agent-deck on PATH that logs every invocation to calls.log, writes session send
// args/stdin to args.log and stdin.txt, and answers session show with show.json (or exits 1 when absent).
func fakeSendDeck(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), "#!/bin/sh\n"+
		"printf '%s\\n' \"$*\" >> \"$FAKE_DIR/calls.log\"\n"+
		"case \"$*\" in\n"+
		"  *\" session show \"*)\n"+
		"    if [ -f \"$FAKE_DIR/show.json\" ]; then cat \"$FAKE_DIR/show.json\"; exit 0; fi\n"+
		"    exit 1 ;;\n"+
		"  *\" session send \"*)\n"+
		"    printf '%s\\n' \"$*\" > \"$FAKE_DIR/args.log\"\n"+
		"    cat > \"$FAKE_DIR/stdin.txt\"\n"+
		"    printf '{\"send_id\":\"send-1\"}\\n' ;;\n"+
		"  *) echo \"unexpected: $*\" >&2; exit 1 ;;\n"+
		"esac\n")
	t.Setenv("FAKE_DIR", dir)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func TestSendQueuedEscapesPastedContentTag(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain message unchanged",
			in:   "Hello world\n<other_tag>ok</other_tag>\nno tag here\n",
			want: "Hello world\n<other_tag>ok</other_tag>\nno tag here\n",
		},
		{
			name: "empty message unchanged",
			in:   "",
			want: "",
		},
		{
			name: "multiline both forms",
			in:   "line 1\n<pasted_content>\nbody\n</pasted_content>\nline 5",
			want: "line 1\n<\\pasted_content>\nbody\n<\\/pasted_content>\nline 5",
		},
		{
			name: "attributes and self-closing",
			in:   `<pasted_content id="1"> and <pasted_content foo="bar"/> and </pasted_content attr="1">`,
			want: `<\pasted_content id="1"> and <\pasted_content foo="bar"/> and <\/pasted_content attr="1">`,
		},
		{
			name: "upper and mixed case",
			in:   "<PASTED_CONTENT> <Pasted_Content> </PASTED_CONTENT> </Pasted_Content>",
			want: "<\\PASTED_CONTENT> <\\Pasted_Content> <\\/PASTED_CONTENT> <\\/Pasted_Content>",
		},
		{
			name: "already escaped left untouched",
			in:   "<\\pasted_content>\n<\\/pasted_content>\n<\\pasted_content id=\"1\">\n<\\PASTED_CONTENT>\n<\\/PASTED_CONTENT>\n<\\ pasted_content>\n<\\ /pasted_content>\n<\\/ pasted_content>\n<\\\\pasted_content>",
			want: "<\\pasted_content>\n<\\/pasted_content>\n<\\pasted_content id=\"1\">\n<\\PASTED_CONTENT>\n<\\/PASTED_CONTENT>\n<\\ pasted_content>\n<\\ /pasted_content>\n<\\/ pasted_content>\n<\\\\pasted_content>",
		},
		{
			name: "whitespace, quotes, punctuation, and non-ASCII before tag",
			in:   "< pasted_content> < /pasted_content> </ pasted_content> <!pasted_content> <?pasted_content> <#pasted_content> </\\pasted_content> < \\pasted_content> <\npasted_content> a < \"pasted_content\" <é pasted_content> <Яpasted_content> < / ! ? \" ' ( ) [ ] { } pasted_content>",
			want: "<\\ pasted_content> <\\ /pasted_content> <\\/ pasted_content> <\\!pasted_content> <\\?pasted_content> <\\#pasted_content> <\\/\\pasted_content> <\\ \\pasted_content> <\\\npasted_content> a <\\ \"pasted_content\" <\\é pasted_content> <\\Яpasted_content> <\\ / ! ? \" ' ( ) [ ] { } pasted_content>",
		},
		{
			name: "unclosed at eol and eof",
			in:   "<pasted_content\n</pasted_content",
			want: "<\\pasted_content\n<\\/pasted_content",
		},
		{
			name: "adjacent and doubled angle brackets",
			in:   "<<pasted_content> <pasted_content<pasted_content> </pasted_content></pasted_content>",
			want: "<<\\pasted_content> <\\pasted_content<\\pasted_content> <\\/pasted_content><\\/pasted_content>",
		},
		{
			name: "non-ident suffixes escaped including non-ASCII",
			in:   "<pasted_content.foo> <pasted_content:bar> <pasted_content/> <pasted_contenté>",
			want: "<\\pasted_content.foo> <\\pasted_content:bar> <\\pasted_content/> <\\pasted_contenté>",
		},
		{
			name: "lookalikes not escaped",
			in:   "<pasted_content_extra> <pasted_content2> <pasted_content-foo> </pasted_content-foo> <-pasted_content> <_pasted_content> <1pasted_content> <apasted_content> <\\a pasted_content> </a pasted_content> <>pasted_content < >pasted_content",
			want: "<pasted_content_extra> <pasted_content2> <pasted_content-foo> </pasted_content-foo> <-pasted_content> <_pasted_content> <1pasted_content> <apasted_content> <\\a pasted_content> </a pasted_content> <>pasted_content < >pasted_content",
		},
	}

	dir := fakeSendDeck(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(filepath.Join(dir, "calls.log"))
			id, err := SendQueued(DeckSession{ID: "sess-1", Profile: "personal", Tool: "claude"}, tc.in)
			if err != nil || id != "send-1" {
				t.Fatalf("SendQueued: id=%q err=%v", id, err)
			}
			got := testkit.Read(t, filepath.Join(dir, "stdin.txt"))
			if got != tc.want {
				t.Errorf("stdin:\ngot:  %q\nwant: %q", got, tc.want)
			}
			if calls := testkit.Read(t, filepath.Join(dir, "calls.log")); strings.Contains(calls, "session show") {
				t.Errorf("known claude tool made unexpected session show call: %q", calls)
			}
		})
	}
}

func TestSendQueuedTargetToolAndIdempotencyKey(t *testing.T) {
	dir := fakeSendDeck(t)
	msg := "quote <pasted_content> and </pasted_content>"
	escaped := "quote <\\pasted_content> and <\\/pasted_content>"

	t.Run("empty tool without tag skips session show", func(t *testing.T) {
		_ = os.Remove(filepath.Join(dir, "calls.log"))
		_ = os.Remove(filepath.Join(dir, "show.json"))
		id, err := SendQueuedKey(DeckSession{ID: "sess-1", Profile: "personal"}, "plain message", "k-plain")
		if err != nil || id != "send-1" {
			t.Fatalf("SendQueuedKey: id=%q err=%v", id, err)
		}
		if got := testkit.Read(t, filepath.Join(dir, "stdin.txt")); got != "plain message" {
			t.Errorf("stdin = %q, want plain message", got)
		}
		if calls := testkit.Read(t, filepath.Join(dir, "calls.log")); strings.Contains(calls, "session show") {
			t.Errorf("tag-free message made unexpected session show call: %q", calls)
		}
	})

	t.Run("empty tool resolved as claude via session show escapes and preserves key", func(t *testing.T) {
		_ = os.Remove(filepath.Join(dir, "calls.log"))
		testkit.Write(t, filepath.Join(dir, "show.json"), `{"id":"sess-1","tool":"claude"}`)
		const key = "caller-key-from-original-text"
		id, err := SendQueuedKey(DeckSession{ID: "sess-1", Profile: "personal"}, msg, key)
		if err != nil || id != "send-1" {
			t.Fatalf("SendQueuedKey: id=%q err=%v", id, err)
		}
		if got := testkit.Read(t, filepath.Join(dir, "stdin.txt")); got != escaped {
			t.Errorf("stdin = %q, want %q", got, escaped)
		}
		if args := testkit.Read(t, filepath.Join(dir, "args.log")); !strings.Contains(args, "--idempotency-key "+key+" ") {
			t.Errorf("args = %q, want --idempotency-key %s", args, key)
		}
		if calls := testkit.Read(t, filepath.Join(dir, "calls.log")); !strings.Contains(calls, "-p personal session show sess-1 --json") {
			t.Errorf("calls = %q, want session show lookup", calls)
		}
	})

	for _, tool := range []string{"antigravity", "codex", "gemini"} {
		t.Run("empty tool resolved as "+tool+" via session show unchanged", func(t *testing.T) {
			_ = os.Remove(filepath.Join(dir, "calls.log"))
			testkit.Write(t, filepath.Join(dir, "show.json"), `{"id":"sess-2","tool":"`+tool+`"}`)
			id, err := SendQueuedKey(DeckSession{ID: "sess-2", Profile: "personal"}, msg, "k-1")
			if err != nil || id != "send-1" {
				t.Fatalf("SendQueuedKey(%s): id=%q err=%v", tool, id, err)
			}
			if got := testkit.Read(t, filepath.Join(dir, "stdin.txt")); got != msg {
				t.Errorf("stdin for resolved %s = %q, want byte-for-byte %q", tool, got, msg)
			}
		})
	}

	t.Run("empty tool with failed or empty session show stays unchanged", func(t *testing.T) {
		for name, showJSON := range map[string]string{"show fails": "", "empty tool": `{"id":"sess-3"}`} {
			t.Run(name, func(t *testing.T) {
				if showJSON == "" {
					_ = os.Remove(filepath.Join(dir, "show.json"))
				} else {
					testkit.Write(t, filepath.Join(dir, "show.json"), showJSON)
				}
				id, err := SendQueuedKey(DeckSession{ID: "sess-3", Profile: "personal"}, msg, "k-u")
				if err != nil || id != "send-1" {
					t.Fatalf("SendQueuedKey: id=%q err=%v", id, err)
				}
				if got := testkit.Read(t, filepath.Join(dir, "stdin.txt")); got != msg {
					t.Errorf("stdin = %q, want unescaped %q when tool is unknown", got, msg)
				}
			})
		}
	})

	for _, tool := range []string{"antigravity", "codex", "gemini"} {
		t.Run("known non-claude tool "+tool+" unchanged without session show", func(t *testing.T) {
			_ = os.Remove(filepath.Join(dir, "calls.log"))
			id, err := SendQueuedKey(DeckSession{ID: "sess-2", Profile: "personal", Tool: tool}, msg, "k-1")
			if err != nil || id != "send-1" {
				t.Fatalf("SendQueuedKey(%s): id=%q err=%v", tool, id, err)
			}
			if got := testkit.Read(t, filepath.Join(dir, "stdin.txt")); got != msg {
				t.Errorf("stdin for %s = %q, want byte-for-byte %q", tool, got, msg)
			}
			if calls := testkit.Read(t, filepath.Join(dir, "calls.log")); strings.Contains(calls, "session show") {
				t.Errorf("known non-claude tool %s made unexpected session show call: %q", tool, calls)
			}
		})
	}
}

func TestListAllPopulatesTool(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), "#!/bin/sh\n"+
		"case \"$*\" in\n"+
		"  \"profile list --json\") printf '{\"default_profile\":\"personal\",\"profiles\":[{\"name\":\"personal\"}]}\\n' ;;\n"+
		"  \"-p personal list --json -all\") printf '[{\"id\":\"s1\",\"title\":\"t1\",\"tool\":\"claude\",\"profile\":\"personal\"},{\"id\":\"s2\",\"title\":\"t2\",\"tool\":\"antigravity\",\"profile\":\"personal\"}]\\n' ;;\n"+
		"  *) echo \"unexpected: $*\" >&2; exit 1 ;;\n"+
		"esac\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	var rows []DeckSession
	if err := ListAll(&rows); err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	if len(rows) != 2 || rows[0].Tool != "claude" || rows[1].Tool != "antigravity" {
		t.Fatalf("got %+v, want tools claude and antigravity", rows)
	}
}
