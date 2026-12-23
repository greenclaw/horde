package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

func (r *minorRig) fakeClaude(t *testing.T, answerFile string) {
	t.Helper()
	claudeCfg := t.TempDir()
	testkit.Executable(t, filepath.Join(r.bin, "claude"), `#!/bin/sh
cat >/dev/null
range=$(cat "$FAKE/range")
d="$CLAUDE_CONFIG_DIR/projects/$(pwd -P | tr -c 'A-Za-z0-9\n' -)"
mkdir -p "$d"
n=$(( $(cat "$FAKE/n" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$FAKE/n"
printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"git diff %s"}}]}}\n{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":false,"content":"diff --git a/b.txt b/b.txt"}]}}\n' "$range" > "$d/rev-$n.jsonl"
sed "s/SESSION/rev-$n/" "$FAKE/`+answerFile+`"
`)
	t.Setenv("FAKE", r.fake)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeCfg)
	t.Setenv("PATH", r.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func rowDateFromFile(t *testing.T, taskDir string, idx int) string {
	t.Helper()
	rows, err := ReadReviewRows(taskDir)
	if err != nil {
		t.Fatal(err)
	}
	if idx >= len(rows) {
		t.Fatalf("only %d rows, want index %d", len(rows), idx)
	}
	return rows[idx].TS[:10]
}

func writeCustomReviewRow(t *testing.T, taskDir, kind, head, from, ts, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(taskDir, "reviews"), 0o700); err != nil {
		t.Fatal(err)
	}
	name := kind + "-" + head[:7] + ".md"
	testkit.Write(t, filepath.Join(taskDir, "reviews", name), text)
	raw := map[string]any{
		"ts":         ts,
		"kind":       kind,
		"head":       head,
		"file":       name,
		"sha256":     report.FileSum(filepath.Join(taskDir, "reviews", name)),
		"session_id": "",
		"transcript": "",
	}
	if from != "" {
		raw["from"] = from
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(taskDir, "reviews.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

func TestGateReviewCoversFullReview(t *testing.T) {
	r := newMinorRig(t, "lead (fresh reviewer)")
	r.markRiskDelivered(t)
	testkit.Write(t, filepath.Join(r.fake, "range"), r.baseSHA+".."+r.headSHA)
	testkit.Write(t, filepath.Join(r.fake, "answer"), `{"result":"","structured_output":{"files_read":[],"findings":[],"verdict":"ship","verified":"diff"},"subtype":"success","session_id":"SESSION"}`+"\n")
	r.fakeClaude(t, "answer")

	code, out, last := r.gate()
	if code != 0 || last != cleanLine {
		t.Fatalf("code=%d last=%q\nout:\n%s", code, last, out)
	}
	rows, err := ReadReviewRows(r.taskDir)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	if rows[0].From != r.baseSHA {
		t.Errorf("row.From = %q, want %q", rows[0].From, r.baseSHA)
	}
	date := rows[0].TS[:10]
	want := "review reviewer: covers " + r.baseSHA[:7] + ".." + r.headSHA[:7] + " (" + date + ")"
	i, j := strings.Index(out, want), strings.Index(out, cleanLine)
	if i < 0 || j < i {
		t.Fatalf("want %q before %q\nout:\n%s", want, cleanLine, out)
	}
}

func TestGateReviewCoversFixRoundChain(t *testing.T) {
	r := newMinorRig(t, "lead (fresh reviewer)")
	r.fakeDeck(t, `"session send") echo '{"send_id":"q-1"}' ;;
"session send-status") echo '{"state":"landed"}' ;;`)
	r.markRiskDelivered(t)
	head1 := r.headSHA
	testkit.Write(t, filepath.Join(r.fake, "range"), r.baseSHA+".."+head1)
	testkit.Write(t, filepath.Join(r.fake, "answer"), `{"result":"","structured_output":{"files_read":[],"findings":[{"file":"b.txt","line":1,"severity":"minor","scenario":"fix it"}],"verdict":"fix first","verified":"diff"},"subtype":"success","session_id":"SESSION"}`+"\n")
	r.fakeClaude(t, "answer")

	code, out, last := r.gate()
	if code != 0 || last != "gate: fix round 1 sent (1 findings)" {
		t.Fatalf("round 1: code=%d last=%q\nout:\n%s", code, last, out)
	}

	head2 := r.commit(t)
	writeMinorStopCheck(t, r.taskDir, r.worktree, head2, 2*time.Second)
	testkit.Write(t, filepath.Join(r.fake, "range"), head1+".."+head2)
	testkit.Write(t, filepath.Join(r.fake, "answer"), `{"result":"","structured_output":{"files_read":[],"findings":[],"verdict":"ship","verified":"diff"},"subtype":"success","session_id":"SESSION"}`+"\n")

	code, out, last = r.gate()
	if code != 0 || last != cleanLine {
		t.Fatalf("round 2: code=%d last=%q\nout:\n%s", code, last, out)
	}
	rows, err := ReadReviewRows(r.taskDir)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	if rows[0].From != r.baseSHA || rows[1].From != head1 {
		t.Errorf("from fields: [%q, %q], want [%q, %q]", rows[0].From, rows[1].From, r.baseSHA, head1)
	}
	d0, d1 := rows[0].TS[:10], rows[1].TS[:10]
	want := "review reviewer: covers " + r.baseSHA[:7] + ".." + head1[:7] + " (" + d0 + "), " + head1[:7] + ".." + head2[:7] + " (" + d1 + ")"
	i, j := strings.Index(out, want), strings.Index(out, cleanLine)
	if i < 0 || j < i {
		t.Fatalf("want %q before %q\nout:\n%s", want, cleanLine, out)
	}
}

func TestGateReviewCoversRowWithoutFrom(t *testing.T) {
	t.Run("only row without from", func(t *testing.T) {
		r := newMinorRig(t, "lead (fresh reviewer)")
		r.markRiskDelivered(t)
		if _, err := RecordReview(r.taskDir, "reviewer", testkit.ReviewFile(t, testkit.GateClean), r.headSHA, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		code, out, last := r.gate()
		if code != 0 || last != cleanLine {
			t.Fatalf("code=%d last=%q\nout:\n%s", code, last, out)
		}
		d := rowDateFromFile(t, r.taskDir, 0)
		want := "review reviewer: covers up to " + r.headSHA[:7] + " (" + d + ", range not recorded)"
		i, j := strings.Index(out, want), strings.Index(out, cleanLine)
		if i < 0 || j < i || strings.Contains(out, "; not covered:") {
			t.Fatalf("want %q before %q (no not covered)\nout:\n%s", want, cleanLine, out)
		}
	})

	t.Run("row without from then fix round review", func(t *testing.T) {
		r := newMinorRig(t, "lead (fresh reviewer)")
		r.markRiskDelivered(t)
		head1 := r.headSHA
		writeCustomReviewRow(t, r.taskDir, "reviewer", head1, "", "2026-12-20T10:00:00Z", "- F1 | minor | b.txt:1 | fix it\nVerdict: fix first\nVerified: diff\n")
		head2 := r.commit(t)
		writeMinorStopCheck(t, r.taskDir, r.worktree, head2, 2*time.Second)
		testkit.Write(t, filepath.Join(r.fake, "range"), head1+".."+head2)
		testkit.Write(t, filepath.Join(r.fake, "answer"), `{"result":"","structured_output":{"files_read":[],"findings":[],"verdict":"ship","verified":"diff"},"subtype":"success","session_id":"SESSION"}`+"\n")
		r.fakeClaude(t, "answer")

		code, out, last := r.gate()
		if code != 0 || last != cleanLine {
			t.Fatalf("code=%d last=%q\nout:\n%s", code, last, out)
		}
		d1 := rowDateFromFile(t, r.taskDir, 1)
		want := "review reviewer: covers up to " + head1[:7] + " (2026-12-20, range not recorded), " + head1[:7] + ".." + head2[:7] + " (" + d1 + ")"
		i, j := strings.Index(out, want), strings.Index(out, cleanLine)
		if i < 0 || j < i || strings.Contains(out, "; not covered:") {
			t.Fatalf("want %q before %q (no not covered)\nout:\n%s", want, cleanLine, out)
		}
	})
}

func TestGateReviewCoversNotCoveredGap(t *testing.T) {
	r := newMinorRig(t, "lead (fresh reviewer)")
	r.markRiskDelivered(t)
	mid := r.headSHA
	head := r.commit(t)
	writeMinorStopCheck(t, r.taskDir, r.worktree, head, 0)
	writeCustomReviewRow(t, r.taskDir, "reviewer", head, mid, "2026-12-22T12:00:00Z", testkit.GateClean)

	code, out, last := r.gate()
	if code != 0 || last != cleanLine {
		t.Fatalf("code=%d last=%q\nout:\n%s", code, last, out)
	}
	want := "review reviewer: covers " + mid[:7] + ".." + head[:7] + " (2026-12-22); not covered: " + r.baseSHA[:7] + ".." + mid[:7]
	i, j := strings.Index(out, want), strings.Index(out, cleanLine)
	if i < 0 || j < i {
		t.Fatalf("want %q before %q\nout:\n%s", want, cleanLine, out)
	}
}

func TestGateReviewCoversCarriedOver(t *testing.T) {
	r := newMinorRig(t, "lead (fresh reviewer)")
	profile := filepath.Join(r.mainDir, ".horde", "profile.md")
	testkit.Write(t, profile, testkit.Read(t, profile)+"Post-accept paths: docs/**\n")
	r.markRiskDelivered(t)
	head1 := r.headSHA
	testkit.Write(t, filepath.Join(r.fake, "range"), r.baseSHA+".."+head1)
	testkit.Write(t, filepath.Join(r.fake, "answer"), `{"result":"","structured_output":{"files_read":[],"findings":[],"verdict":"ship","verified":"diff"},"subtype":"success","session_id":"SESSION"}`+"\n")
	r.fakeClaude(t, "answer")

	if code, out, last := r.gate(); code != 0 || last != cleanLine {
		t.Fatalf("first gate: code=%d last=%q\nout:\n%s", code, last, out)
	}
	if err := os.MkdirAll(filepath.Join(r.worktree, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(r.worktree, "docs", "note.md"), "doc\n")
	testkit.Git(t, r.worktree, "add", "docs/note.md")
	testkit.Git(t, r.worktree, "commit", "-q", "-m", "docs: note")

	code, out, last := r.gate()
	if code != 0 || last != cleanLine {
		t.Fatalf("carried gate: code=%d last=%q\nout:\n%s", code, last, out)
	}
	d := rowDateFromFile(t, r.taskDir, 0)
	wantCarried := "review reviewer: carried over from " + head1[:7] + " (later commits touch only Post-accept paths)"
	wantCovers := "review reviewer: covers " + r.baseSHA[:7] + ".." + head1[:7] + " (" + d + ")"
	if !strings.Contains(out, wantCarried) || !strings.Contains(out, wantCovers) || strings.Index(out, wantCovers) > strings.Index(out, cleanLine) {
		t.Fatalf("want %q and %q before %q\nout:\n%s", wantCarried, wantCovers, cleanLine, out)
	}
}

func TestReviewCoversEdgeCases(t *testing.T) {
	t.Run("first from older than rangeStart is covered", func(t *testing.T) {
		r := newMinorRig(t, "lead (fresh reviewer)")
		mid := r.commit(t)
		testkit.Write(t, filepath.Join(r.worktree, "d.txt"), "d\n")
		testkit.Git(t, r.worktree, "add", "d.txt")
		testkit.Git(t, r.worktree, "commit", "-q", "-m", "feat: d")
		head := testkit.Git(t, r.worktree, "rev-parse", "HEAD")
		writeCustomReviewRow(t, r.taskDir, "reviewer", head, r.baseSHA, "2026-12-22T12:00:00Z", testkit.GateClean)
		var out strings.Builder
		g := &gateRun{dir: r.taskDir, tree: r.worktree, base: mid, branch: "main", head: head, stdout: &out, ctx: context.Background()}
		// Fix start directly to mid so rangeStart() is strictly after r.baseSHA.
		g.startOnce.Do(func() { g.start = mid })
		g.reviewCovers()
		want := "review reviewer: covers " + r.baseSHA[:7] + ".." + head[:7] + " (2026-12-22)\n"
		if out.String() != want {
			t.Fatalf("got %q, want %q", out.String(), want)
		}
	})

	t.Run("newest row on same head wins", func(t *testing.T) {
		r := newMinorRig(t, "lead (fresh reviewer)")
		mid := r.commit(t)
		testkit.Write(t, filepath.Join(r.worktree, "d.txt"), "d\n")
		testkit.Git(t, r.worktree, "add", "d.txt")
		testkit.Git(t, r.worktree, "commit", "-q", "-m", "feat: d")
		head := testkit.Git(t, r.worktree, "rev-parse", "HEAD")
		writeCustomReviewRow(t, r.taskDir, "reviewer", mid, r.baseSHA, "2026-12-20T10:00:00Z", testkit.GateClean)
		writeCustomReviewRow(t, r.taskDir, "reviewer", mid, r.baseSHA, "2026-12-21T10:00:00Z", testkit.GateClean)
		writeCustomReviewRow(t, r.taskDir, "reviewer", head, mid, "2026-12-22T10:00:00Z", testkit.GateClean)
		var out strings.Builder
		g := &gateRun{dir: r.taskDir, tree: r.worktree, base: r.baseSHA, branch: "main", head: head, stdout: &out, ctx: context.Background()}
		g.startOnce.Do(func() { g.start = r.baseSHA })
		g.reviewCovers()
		want := "review reviewer: covers " + r.baseSHA[:7] + ".." + mid[:7] + " (2026-12-21), " + mid[:7] + ".." + head[:7] + " (2026-12-22)\n"
		if out.String() != want {
			t.Fatalf("got %q, want %q", out.String(), want)
		}
	})

	t.Run("cycle terminates and uses each row once", func(t *testing.T) {
		r := newMinorRig(t, "lead (fresh reviewer)")
		a := r.baseSHA
		b := r.headSHA
		writeCustomReviewRow(t, r.taskDir, "reviewer", a, b, "2026-12-21T10:00:00Z", testkit.GateClean)
		writeCustomReviewRow(t, r.taskDir, "reviewer", b, a, "2026-12-22T10:00:00Z", testkit.GateClean)
		var out strings.Builder
		g := &gateRun{dir: r.taskDir, tree: r.worktree, base: a, branch: "main", head: b, stdout: &out, ctx: context.Background()}
		g.startOnce.Do(func() { g.start = a })
		g.reviewCovers()
		want := "review reviewer: covers " + b[:7] + ".." + a[:7] + " (2026-12-21), " + a[:7] + ".." + b[:7] + " (2026-12-22); not covered: " + a[:7] + ".." + b[:7] + "\n"
		if out.String() != want {
			t.Fatalf("got %q, want %q", out.String(), want)
		}
	})

	t.Run("unreadable reviews.jsonl prints nothing", func(t *testing.T) {
		r := newMinorRig(t, "lead (fresh reviewer)")
		testkit.Write(t, filepath.Join(r.taskDir, "reviews.jsonl"), "{not json\n")
		var out strings.Builder
		g := &gateRun{dir: r.taskDir, tree: r.worktree, base: r.baseSHA, branch: "main", head: r.headSHA, stdout: &out, ctx: context.Background()}
		g.reviewCovers()
		if out.String() != "" {
			t.Fatalf("got %q, want empty", out.String())
		}
	})
}
