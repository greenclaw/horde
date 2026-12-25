package testkit

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const agyRule = "\x1b[90m────────────────────────────────────────────────────────────────────────────────\n"

// AgyPane is a tmux capture (-e) of an idle agy 1.6.2: a line of conversation, the input box with text in it (wrapped
// text: its lines) and bar as the status bar.
func AgyPane(text, bar string) string {
	return "  READY\n\n" + agyRule + "\x1b[94m>\x1b[39m " + strings.ReplaceAll(text, "\n", "\n  ") + "\n" + agyRule + "\x1b[39m" + bar + "\n"
}

// FakeAgyTmux puts a fake tmux into bin that plays one agy pane from files in dir:
//   - pane.txt: the screen; the last line is the status bar. Typing puts the text into the box, Enter empties it.
//   - typed.sh and enter.sh: sourced after the typing and after the Enter, with $text, to change pane.txt or mode.txt.
//   - keep: while it exists, Enter leaves the text in the box. type.fail: typing fails with its text.
//   - mode.txt: #{pane_in_mode}, 0 without it.
//
// It writes typed.log (one line per typing), enter.log (one line per Enter) and tmux.log (every call).
func FakeAgyTmux(t *testing.T, bin, dir, pane string) {
	t.Helper()
	Write(t, filepath.Join(dir, "pane.txt"), pane)
	Executable(t, filepath.Join(bin, "tmux"), "#!/bin/sh\nd='"+dir+"'\n"+`
[ "$1" = -u ] && shift
printf '%s\n' "$*" >> "$d/tmux.log"
box() {
	bar=$(tail -n 1 "$d/pane.txt")
	rule=$(printf '\033[90m────────────────────────────────────────────────────────────────────────────────')
	printf '%s\n\033[94m>\033[39m %s\n%s\n\033[39m%s\n' "$rule" "$1" "$rule" "$bar" > "$d/pane.new"
	mv "$d/pane.new" "$d/pane.txt"
}
case "$1" in
display-message) if [ -f "$d/mode.txt" ]; then cat "$d/mode.txt"; else echo 0; fi ;;
capture-pane)
	for a; do [ "$a" = -e ] && exec cat "$d/pane.txt"; done
	exec sed "s/$(printf '\033')\[[0-9;]*m//g" "$d/pane.txt" ;;
send-keys)
	for text; do :; done
	if [ "$2" = -l ]; then
		[ -f "$d/type.fail" ] && { cat "$d/type.fail" >&2; exit 1; }
		printf '%s\n' "$text" >> "$d/typed.log"
		box "$text"
		[ -f "$d/typed.sh" ] && . "$d/typed.sh"
	else
		printf '%s\n' "$text" >> "$d/enter.log"
		text=$(tail -n 1 "$d/typed.log")
		[ -f "$d/keep" ] || box ""
		[ -f "$d/enter.sh" ] && . "$d/enter.sh"
	fi
	exit 0 ;;
*) exit 2 ;;
esac
`)
}

// AgySummariesDBAdd lists conversation conv of tree in the index AgySummariesDB made under cli.
func AgySummariesDBAdd(t *testing.T, cli, conv, tree string) {
	t.Helper()
	sql := "insert into conversation_summaries values ('" + conv + "','','[\"file://" + tree + "\"]',0)"
	if out, err := exec.Command("sqlite3", filepath.Join(cli, "conversation_summaries.db"), sql).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// AgyRecord is a line for enter.sh: agy records the typed line as a user message of conversation conv in tree, in its
// transcript and in the index AgySummariesDB made under cli.
func AgyRecord(cli, tree, conv string) string {
	return "conv='" + conv + "' cli='" + cli + "' tree='" + tree + "'" + `
log="$cli/brain/$conv/.system_generated/logs"; mkdir -p "$log"
printf '{"step_index":%s,"type":"USER_INPUT","created_at":"%s","content":"<USER_REQUEST>\\n%s\\n</USER_REQUEST>\\n<ADDITIONAL_METADATA>"}\n' \
	"$(cat "$log/transcript.jsonl" 2>/dev/null | wc -l | tr -d ' ')" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$(printf '%s' "$text" | sed 's/["\\]/\\&/g')" >> "$log/transcript.jsonl"
sqlite3 "$cli/conversation_summaries.db" "insert into conversation_summaries select '$conv','','[\"file://$tree\"]',0 where not exists (select 1 from conversation_summaries where conversation_id='$conv')"
`
}
