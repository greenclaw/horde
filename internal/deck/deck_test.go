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

// fakeSendDeck puts a fake agent-deck on PATH that writes session send args/stdin to args.log and stdin.txt,
// and answers session send with a fixed send_id and list --json with list.json (none: it fails).
func fakeSendDeck(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), "#!/bin/sh\n"+
		"case \"$*\" in *' list --json') cat \"$FAKE_DIR/list.json\"; exit ;; esac\n"+
		"printf '%s\\n' \"$*\" > \"$FAKE_DIR/args.log\"\n"+
		"cat > \"$FAKE_DIR/stdin.txt\"\n"+
		"printf '{\"send_id\":\"send-1\"}\\n'\n")
	t.Setenv("FAKE_DIR", dir)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func TestEscapePastedContentTag(t *testing.T) {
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

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EscapePastedContentTag(tc.in); got != tc.want {
				t.Errorf("got:  %q\nwant: %q", got, tc.want)
			}
		})
	}
}

func TestSendQueuedTargetToolAndIdempotencyKey(t *testing.T) {
	dir := fakeSendDeck(t)
	msg := "quote <pasted_content> and </pasted_content>"
	escaped := "quote <\\pasted_content> and <\\/pasted_content>"

	t.Run("claude tool escapes and preserves idempotency key", func(t *testing.T) {
		const key = "caller-key-from-original-text"
		id, err := SendQueuedKey(DeckSession{ID: "sess-1", Profile: "personal", Tool: "claude"}, msg, key)
		if err != nil || id != "send-1" {
			t.Fatalf("SendQueuedKey: id=%q err=%v", id, err)
		}
		if got := testkit.Read(t, filepath.Join(dir, "stdin.txt")); got != escaped {
			t.Errorf("stdin = %q, want %q", got, escaped)
		}
		if args := testkit.Read(t, filepath.Join(dir, "args.log")); !strings.Contains(args, "--idempotency-key "+key+" ") {
			t.Errorf("args = %q, want --idempotency-key %s", args, key)
		}
	})

	for _, tool := range []string{"", "antigravity", "codex", "gemini"} {
		name := tool
		if name == "" {
			name = "empty"
		}
		t.Run("non-claude tool "+name+" unchanged", func(t *testing.T) {
			id, err := SendQueuedKey(DeckSession{ID: "sess-2", Profile: "personal", Tool: tool}, msg, "k-1")
			if err != nil || id != "send-1" {
				t.Fatalf("SendQueuedKey(%q): id=%q err=%v", tool, id, err)
			}
			if got := testkit.Read(t, filepath.Join(dir, "stdin.txt")); got != msg {
				t.Errorf("stdin for %q = %q, want byte-for-byte %q", tool, got, msg)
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

func TestTransitionNotifyOnMarksOwnerForDispatcher(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), "#!/bin/sh\necho 'boom' >&2\nexit 1\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HORDE_BECK_REPO", dir)

	err := TransitionNotifyOn("personal", "new-1", "T1")
	want := "; the owner runs agent-deck -p personal session set-transition-notify new-1 on"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("TransitionNotifyOn err = %v, want substring %q", err, want)
	}
}
