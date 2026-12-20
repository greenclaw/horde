package digest

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
)

func TestDigestSamplesStratified(t *testing.T) {
	e := newDigestEnv(t)
	n := 0
	// add records one refused call; minute orders the events, and rows are written in call order, not time order.
	add := func(minute int, text, tool string, input any) {
		n++
		id := fmt.Sprintf("id%d", n)
		ts := fmt.Sprintf("2026-11-15T10:%02d:00Z", minute)
		e.transcript(t, "personal", "s1.jsonl", toolUse(ts, id, tool, input), refusal(ts, id, "PreToolUse:"+tool+" hook error: "+text))
	}
	bash := func(minute int, text, cmd string) { add(minute, text, "Bash", obj{"command": cmd}) }
	bash(23, "one", "cat <<EOF\nh3\nEOF")
	bash(21, "one", "cat <<'EOF'\nh1\nEOF")
	bash(22, "one", "cat <<-EOF\nh2\nEOF")
	for _, m := range []int{14, 11, 13, 12} {
		bash(m, "one", fmt.Sprintf("s%d", m))
	}
	bash(1, "one", "m1\nm1b")
	bash(2, "one", "m2\nm2b")

	bash(30, "two", "cat <<EOF\nonly\nEOF")
	bash(31, "two", "grep x <<<y")
	for m := 40; m < 45; m++ {
		bash(m, "two", fmt.Sprintf("m%d\n%s", m, strings.Repeat("z", 300)))
	}
	add(50, "three", "Write", json.RawMessage(`{"file_path":"/x", "content":"a\nb"}`))
	e.transcript(t, "personal", "s1.jsonl", refusal("2026-11-15T10:51:00Z", "orphan", "PreToolUse:Bash hook error: no tool_use here"))

	d := digestJSON(t, "personal")
	want := []string{"cat <<EOF⏎h3⏎EOF", "cat <<-EOF⏎h2⏎EOF", "s14", "s13", "s12"}
	if got := d.Groups["Bash: one"].Samples; !reflect.DeepEqual(got, want) {
		t.Errorf("one: %q, want %q", got, want)
	}
	cut := func(m int) string { return fmt.Sprintf("m%d⏎%s", m, strings.Repeat("z", 156)) }
	want = []string{"cat <<EOF⏎only⏎EOF", "grep x <<<y", cut(44), cut(43), cut(42)}
	if got := d.Groups["Bash: two"].Samples; !reflect.DeepEqual(got, want) {
		t.Errorf("two: %q, want %q", got, want)
	}
	want = []string{`{"file_path":"/x","content":"a\nb"}`}
	if got := d.Groups["Write: three"].Samples; !reflect.DeepEqual(got, want) {
		t.Errorf("three: %q, want %q", got, want)
	}
	if got := d.Groups["Bash: no tool_use here"].Samples; len(got) != 0 {
		t.Errorf("a refusal without its tool_use has no sample, got %q", got)
	}
}

// The sample is the tool_use of the file whose occurrence was kept.
func TestDigestSampleComesFromTheKeptFile(t *testing.T) {
	e := newDigestEnv(t)
	e.transcript(t, "personal", "s1.jsonl", bashUse("2026-11-16T10:00:00Z", "A", "later copy"), refusal("2026-11-16T10:00:00Z", "A", cdText))
	e.transcript(t, "personal", "s2.jsonl", bashUse("2026-11-15T10:00:00Z", "A", "kept copy"), refusal("2026-11-15T10:00:00Z", "A", cdText))
	if got := digestJSON(t, "personal").Groups[cdKey].Samples; !reflect.DeepEqual(got, []string{"kept copy"}) {
		t.Errorf("samples %q", got)
	}
}

// A sample also shows up to two lines that hold what the refusal is about, when the 160-character head hides it.
func TestDigestSampleTriggerLines(t *testing.T) {
	filler := strings.Repeat("filler line of thirty chars..\n", 6)
	long := "R=1; " + strings.Repeat("a", 200) + "; echo ===; ls " + strings.Repeat("b", 200)
	for _, c := range []struct {
		name, reason, command string
		want                  []string
	}{
		{"first word, whole word, hidden lines only", "cd is blocked here. Use paths",
			"cat > p <<'EOF'\ncd /visible\n" + filler + "abcd is no word\n  cd /one\ncd_x\ncd /two\ncd /three\nEOF",
			[]string{"line 10:   cd /one (inside a heredoc body)", "line 12: cd /two (inside a heredoc body)"}},
		{"first backtick span, a long line is cut around it", "zsh token: bare `===` (x). Quote `it`", long,
			[]string{"line 1: …" + strings.Repeat("a", 33) + "; echo ===; ls " + strings.Repeat("b", 71)}},
		{"punctuation matches inside a word", "unquoted `?` in a word", filler + "x\n" + filler + "gh api a.md?ref=1",
			[]string{"line 14: gh api a.md?ref=1"}},
		{"a long line is cut to 120", "cd is blocked", filler + "cd " + strings.Repeat("d", 300),
			[]string{"line 7: cd " + strings.Repeat("d", 117)}},
		{"already visible", "cd is blocked", "cd /x\n" + filler, nil},
		{"only the clause before the first '. ' names the trigger", "cd is blocked: cwd persists. Use instead: `git -C <dir>`",
			filler + "cd /w\ngit -C <dir>", []string{"line 7: cd /w"}},
		{"empty span falls back to the first word", "cd `` is blocked", filler + "cd /z", []string{"line 7: cd /z"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newDigestEnv(t)
			ts := "2026-11-15T10:00:00Z"
			e.transcript(t, "personal", "s1.jsonl", bashUse(ts, "A", c.command), refusal(ts, "A", "PreToolUse:Bash hook error: "+c.reason))
			var samples []string
			for _, g := range digestJSON(t, "personal").Groups {
				samples = g.Samples
			}
			if len(samples) != 1 {
				t.Fatalf("samples %q", samples)
			}
			lines := strings.Split(samples[0], "\n")
			if head := strings.ReplaceAll(repo.FirstRunes(c.command, 160), "\n", "⏎"); lines[0] != head {
				t.Errorf("head %q, want %q", lines[0], head)
			}
			if got := lines[1:]; len(got) != len(c.want) || len(got) > 0 && !reflect.DeepEqual(got, c.want) {
				t.Errorf("lines\n got %q\nwant %q", got, c.want)
			}
			out, _, _ := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
			for _, l := range c.want {
				if !strings.Contains(out, "\n      "+l+"\n") {
					t.Errorf("text output lacks the indented %q:\n%s", l, out)
				}
			}
		})
	}
}

// A trigger line inside a heredoc body says so: it is text on stdin, not a command of the call.
func TestDigestTriggerLineInHeredocBody(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	command := "cat > /x/.horde/tasks/HOOK-3/fix2.py <<'EOF'\nimport json\n" + strings.Repeat("p = 'filler line of thirty ch'\n", 6) +
		"cd /inside\nEOF\ncd /outside"
	e.transcript(t, "personal", "s1.jsonl", bashUse(ts, "A", command), refusal(ts, "A", cdText))
	want := []string{repo.OneLine(command, 160) + "\nline 9: cd /inside (inside a heredoc body)\nline 11: cd /outside"}
	if got := digestJSON(t, "personal").Groups[cdKey].Samples; !reflect.DeepEqual(got, want) {
		t.Errorf("samples\n got %q\nwant %q", got, want)
	}
}

// The rules of the cd hook (claude-managed-settings hooks/block-cd.py).
func TestHeredocBodies(t *testing.T) {
	for _, c := range []struct {
		name, command string
		body          []int // indices of the body lines
	}{
		{"plain", "cat <<EOF\na\nb\nEOF\nc", []int{1, 2}},
		{"quoted", "cat <<'EOF'\na\nEOF", []int{1}},
		{"double quoted, spaced", "cat << \"END.x-1\"\na\nEND.x-1", []int{1}},
		{"backslash", "cat <<\\EOF\na\nEOF", []int{1}},
		{"dash with an indented terminator", "cat <<-EOF\n\ta\n\tEOF\nb", []int{1}},
		{"after a redirect on the line", "cat <<EOF > f; echo\na\nEOF", []int{1}},
		{"two in a row", "cat <<A\n1\nA\ncat <<B\n2\nB", []int{1, 4}},
		{"an opener inside a body opens nothing", "cat <<A\n<<B\nA\nx\nB", []int{1}},
		{"only the first opener of a line", "cat <<A <<B\n1\nA\n2\nB", []int{1}},
		{"no terminator", "cat <<EOF\na\nb", nil},
		{"terminator is a whole line", "cat <<EOF\na\nEOF x", nil},
		{"here-string", "cat <<<EOF\na\nEOF", nil},
		{"here-string, then a heredoc", "cat <<<x <<EOF\na\nEOF", []int{1}},
		{"delimiter with a variable", "cat <<$X\na\n$X", nil},
		{"delimiter followed by more word", "cat <<'A'$x\na\nA", nil},
		{"shift in arithmetic without a matching line", "echo $((1<<2))\na", nil},
	} {
		var got []int
		for i, in := range heredocBodies(strings.Split(c.command, "\n")) {
			if in {
				got = append(got, i)
			}
		}
		if !reflect.DeepEqual(got, c.body) {
			t.Errorf("%s: body lines %v, want %v", c.name, got, c.body)
		}
	}
}
