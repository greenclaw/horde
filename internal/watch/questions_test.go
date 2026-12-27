package watch

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

var qidRe = regexp.MustCompile(`^q-[0-9a-f]{10}$`)

// qHome is a data dir and a repository whose worktree is the cwd until the test ends, outside any agent-deck session.
func qHome(t *testing.T) (home, main, wt string) {
	t.Helper()
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	home = testkit.FbHome(t)
	main, wt = testkit.Repo(t)
	t.Chdir(wt)
	return home, main, wt
}

func qrun(t *testing.T, args ...string) (int, string) {
	t.Helper()
	return horde(t, args...)
}

func qask(t *testing.T, args ...string) string {
	t.Helper()
	var so, se strings.Builder
	code := RunQuestions("ask", args, &so, &se)
	out := so.String() + se.String()
	id := strings.TrimSpace(so.String())
	if code != 0 || !qidRe.MatchString(id) {
		t.Fatalf("ask %q: exit %d: %q", args, code, out)
	}
	return id
}

func TestQuestionsAskAnswerLifecycle(t *testing.T) {
	_, main, _ := qHome(t)
	id := qask(t, "keep", "X?")
	code, out := qrun(t, "questions")
	if code != 0 || !strings.Contains(out, id) || !strings.Contains(out, "keep X?") || !strings.Contains(out, filepath.Base(main)) {
		t.Fatalf("questions: exit %d: %s", code, out)
	}
	_, ho, _ := runHandoverCmd(main)
	_, sec, _ := strings.Cut(ho, "Open owner questions:\n")
	if first, _, _ := strings.Cut(sec, "\n\n"); !strings.Contains(first, id) || !strings.Contains(first, "keep X?") {
		t.Fatalf("handover before the answer:\n%s", ho)
	}
	code, out = qrun(t, "answer", id, "yes")
	want := "Decision (" + time.Now().Format("2006-01-02") + "): keep X? -> yes"
	if code != 0 || !strings.Contains(out, want+"\n") {
		t.Fatalf("answer: exit %d: %s", code, out)
	}
	if _, out = qrun(t, "questions"); strings.Contains(out, id) {
		t.Fatalf("answered question still open: %s", out)
	}
	if _, out = qrun(t, "questions", "--open"); strings.Contains(out, id) {
		t.Fatalf("--open lists the answered question: %s", out)
	}
	if code, out = qrun(t, "questions", "--all"); code != 0 || !strings.Contains(out, id) || !strings.Contains(out, "answered") || !strings.Contains(out, "-> yes") {
		t.Fatalf("--all: exit %d: %s", code, out)
	}
	_, ho, _ = runHandoverCmd(main)
	if strings.Contains(ho, id) || !strings.Contains(ho, "Open owner questions:\n(none)") {
		t.Fatalf("handover after the answer:\n%s", ho)
	}
	if code, out = qrun(t, "answer", id, "again"); code == 0 || !strings.Contains(out, "already answered") {
		t.Fatalf("second answer: exit %d: %s", code, out)
	}
}

func TestQuestionsRows(t *testing.T) {
	home, main, _ := qHome(t)
	task := filepath.Join(main, ".horde", "tasks", "T1")
	if err := os.MkdirAll(task, 0o755); err != nil {
		t.Fatal(err)
	}
	id := qask(t, "--task", task, "--issue", "acme/widget#7", "ship", "it?")
	if code, out := qrun(t, "withdraw", id, "not", "needed"); code != 0 || !strings.Contains(out, id) {
		t.Fatalf("withdraw: exit %d: %s", code, out)
	}
	rows, err := readQuestions(home)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows %+v, %v", rows, err)
	}
	a, w := rows[0], rows[1]
	if a.ID != id || a.Kind != "ask" || a.Repo != repo.Canon(main) || a.Task != task || a.Issue != "acme/widget#7" || a.Text != "ship it?" || a.TS == "" {
		t.Errorf("ask row %+v", a)
	}
	if w.ID != id || w.Kind != "withdraw" || w.Text != "not needed" {
		t.Errorf("withdraw row %+v", w)
	}
	if b := testkit.Read(t, filepath.Join(home, "questions.jsonl")); strings.Count(b, "\n") != 2 {
		t.Errorf("file %q", b)
	}
	if fi, err := os.Stat(filepath.Join(home, "questions.jsonl")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v %v", fi, err)
	}
	if _, out := qrun(t, "questions", "--all"); !strings.Contains(out, "withdrawn") {
		t.Errorf("--all: %s", out)
	}
}

func TestQuestionsReject(t *testing.T) {
	qHome(t)
	id := qask(t, "use", "temperature", "0?")
	if code, out := qrun(t, "reject", id, "temperature", "0"); code != 64 && code != 1 || !strings.Contains(out, " - ") {
		t.Fatalf("reject without ' - ': exit %d: %s", code, out)
	}
	code, out := qrun(t, "reject", id, "temperature 0 - breaks", "sampling")
	want := "Rejected (" + time.Now().Format("2006-01-02") + "): temperature 0 - breaks sampling"
	if code != 0 || !strings.Contains(out, want+"\n") {
		t.Fatalf("reject: exit %d: %s", code, out)
	}
	if _, out = qrun(t, "questions"); strings.Contains(out, id) {
		t.Fatalf("rejected question still open: %s", out)
	}
	if _, out = qrun(t, "questions", "--all"); !strings.Contains(out, "rejected") {
		t.Fatalf("--all: %s", out)
	}
}

func TestQuestionsRefusals(t *testing.T) {
	_, main, _ := qHome(t)
	for _, c := range [][]string{
		{"ask"},
		{"ask", "--issue", "not-an-issue", "x?"},
		{"ask", "--task", filepath.Join(main, "missing"), "x?"},
		{"ask", "--repo"},
		{"answer", "q-0000000000", "yes"},
		{"answer", "nonsense", "yes"},
		{"withdraw", "q-0000000000", "why"},
		{"questions", "--bogus"},
	} {
		if code, out := qrun(t, c...); code == 0 {
			t.Errorf("%q: exit 0: %s", c, out)
		}
	}
	id := qask(t, "x?")
	if code, out := qrun(t, "answer", id); code == 0 {
		t.Errorf("empty answer: exit 0: %s", out)
	}
}

func TestQuestionsOrderAndRepoFilter(t *testing.T) {
	_, main, _ := qHome(t)
	other, _ := testkit.Repo(t)
	first := qask(t, "first?")
	second := qask(t, "--repo", other, "second?")
	_, out := qrun(t, "questions")
	if i, j := strings.Index(out, second), strings.Index(out, first); i < 0 || j < 0 || i > j {
		t.Fatalf("not newest first:\n%s", out)
	}
	if _, out = qrun(t, "questions", "--repo", main); !strings.Contains(out, first) || strings.Contains(out, second) {
		t.Fatalf("--repo main:\n%s", out)
	}
	_, ho, _ := runHandoverCmd(other) // the dir's repository first
	if i, j := strings.Index(ho, second), strings.Index(ho, first); i < 0 || j < 0 || i > j {
		t.Fatalf("handover order:\n%s", ho)
	}
	long := strings.Repeat("é", 150)
	id := qask(t, long)
	_, out = qrun(t, "questions")
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, id) && (strings.Contains(l, strings.Repeat("é", 101)) || !strings.Contains(l, strings.Repeat("é", 100))) {
			t.Errorf("not cut at 100 runes: %s", l)
		}
	}
}

func TestQuestionsFlagWordsInTextStayText(t *testing.T) {
	home, _, _ := qHome(t)
	id := qask(t, "--issue", "acme/widget#7", "move", "--repo", "flag", "--file", "too?")
	rows, err := readQuestions(home)
	if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Text != "move --repo flag --file too?" || rows[0].Issue != "acme/widget#7" {
		t.Fatalf("rows %+v, %v", rows, err)
	}
}

func TestQuestionsAskOutsideRepoWarns(t *testing.T) {
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	testkit.FbHome(t)
	t.Chdir(t.TempDir())
	var out, errb strings.Builder
	if code := RunQuestions("ask", []string{"where?"}, &out, &errb); code != 0 || !qidRe.MatchString(strings.TrimSpace(out.String())) || !strings.Contains(errb.String(), "--repo") || !strings.Contains(errb.String(), "not a git repository") {
		t.Fatalf("exit %d out %q err %q", code, out.String(), errb.String())
	}
}

func TestQuestionsAskUnregisteredRepoWarns(t *testing.T) {
	home, main, _ := qHome(t)
	var out, errb strings.Builder
	if code := RunQuestions("ask", []string{"here?"}, &out, &errb); code != 0 || !strings.Contains(errb.String(), "horde init") {
		t.Fatalf("unregistered: exit %d err %q", code, errb.String())
	}
	testkit.Write(t, filepath.Join(home, "repos"), main+"\n")
	errb.Reset()
	if code := RunQuestions("ask", []string{"here?"}, &out, &errb); code != 0 || errb.String() != "" {
		t.Fatalf("registered: exit %d err %q", code, errb.String())
	}
}

func TestWatchOwnerLedgerErrorSendsNoPartialNotice(t *testing.T) {
	r := ownerRig(t, twoIssues)
	testkit.Write(t, filepath.Join(r.home, "questions.jsonl"), "")
	if err := os.Chmod(filepath.Join(r.home, "questions.jsonl"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(r.home, "questions.jsonl"), 0o600) })
	out := r.tick()
	if r.sends() != 0 || !strings.Contains(out, "owner questions") || r.ghCalls() != 0 {
		t.Fatalf("%d sends, tick:\n%s", r.sends(), out)
	}
	os.Chmod(filepath.Join(r.home, "questions.jsonl"), 0o600)
	r.age(31 * time.Minute)
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("after the ledger is readable: %d sends", r.sends())
	}
}

func TestQuestionsAskFile(t *testing.T) {
	_, main, wt := qHome(t)
	if err := os.MkdirAll(filepath.Join(main, ".horde"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(main, ".horde", "q.txt")
	testkit.Write(t, f, "use `$(x)` here?\n")
	id := qask(t, "--file", f)
	if _, out := qrun(t, "questions"); !strings.Contains(out, id) || !strings.Contains(out, "use `$(x)` here?") {
		t.Fatalf("questions: %s", out)
	}
	outside := filepath.Join(t.TempDir(), "q.txt")
	testkit.Write(t, outside, "x")
	if code, out := qrun(t, "ask", "--file", outside); code == 0 {
		t.Fatalf("file outside the main checkout: %s", out)
	}
	if code, out := qrun(t, "ask", "--file", f, "more", "text"); code == 0 {
		t.Fatalf("file and text: %s", out)
	}
	_ = wt
}

func TestWatchOwnerNoticeListsOpenQuestions(t *testing.T) {
	r := ownerRig(t, twoIssues)
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	id, err := recordQuestion(questionRow{Kind: "ask", Repo: r.main, Text: "keep X?"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := recordQuestion(questionRow{Kind: "ask", Repo: t.TempDir(), Text: "elsewhere?"})
	if err != nil {
		t.Fatal(err)
	}
	r.tick()
	got := r.sent("lead")
	if r.sends() != 1 || !strings.Contains(got, "acme/widget#60") || !strings.Contains(got, id) || !strings.Contains(got, "keep X?") || strings.Contains(got, other) {
		t.Fatalf("%d sends:\n%s", r.sends(), got)
	}
	r.tick()
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("same day: %d sends", r.sends())
	}
}

func TestWatchOwnerNoticeQuestionsWithoutGitHub(t *testing.T) {
	r := ownerRig(t, "[]")
	testkit.Git(t, r.main, "remote", "remove", "origin")
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	id, err := recordQuestion(questionRow{Kind: "ask", Repo: r.main, Text: "keep X?"})
	if err != nil {
		t.Fatal(err)
	}
	r.tick()
	if got := r.sent("lead"); r.sends() != 1 || !strings.Contains(got, id) || r.ghCalls() != 0 {
		t.Fatalf("%d sends, %d gh calls:\n%s", r.sends(), r.ghCalls(), got)
	}
}

func TestQuestionsAskIssueForms(t *testing.T) {
	home, _, _ := qHome(t)
	for i, in := range []string{"acme/widget#7", "acme/widget/7", "https://github.com/acme/widget/issues/7", "https://github.com/acme/widget/issues/7/"} {
		qask(t, "--issue", in, "x?")
		rows, err := readQuestions(home)
		if err != nil || len(rows) != i+1 || rows[i].Issue != "acme/widget#7" {
			t.Fatalf("%q: rows %+v, %v", in, rows, err)
		}
	}
	for _, in := range []string{
		"acme/widget/x", "acme/widget/7/", "acme/widget#7/", "widget/7", "a/b/c/7",
		"https://github.com/acme/widget/pull/7", "https://github.com/acme/widget/issues/7#c", "https://github.com/acme/widget/issues/7//", "http://github.com/acme/widget/issues/7",
		"https://www.github.com/acme/widget/issues/7", "https://GitHub.com/acme/widget/issues/7", "https://github.com/acme/widget/issues/7?q=1",
	} {
		code, out := qrun(t, "ask", "--issue", in, "x?")
		if code == 0 || !strings.Contains(out, "owner/repo#N, owner/repo/N or https://github.com/owner/repo/issues/N") {
			t.Errorf("%q: exit %d: %s", in, code, out)
		}
	}
}

func TestQuestionsAppendAfterMissingNewline(t *testing.T) {
	home, _, _ := qHome(t)
	qPath := filepath.Join(home, "questions.jsonl")
	id := qask(t, "ship now?")

	testkit.Write(t, qPath, testkit.Read(t, qPath)+`{"id":"q-0000000000","kind":"ask","text":"half`)
	if code, out := qrun(t, "answer", id, "yes"); code != 0 || !strings.Contains(out, "answered "+id) {
		t.Fatalf("answer: exit %d: %s", code, out)
	}
	if _, listed := qrun(t, "questions", "--open"); strings.Contains(listed, id) {
		t.Fatalf("answered question still open after missing trailing newline:\n%s\nfile:\n%s", listed, testkit.Read(t, qPath))
	}

	testkit.Write(t, qPath, testkit.Read(t, qPath)+`{"id":"q-1111111111","kind":"ask","text":"half`)
	id2 := qask(t, "second question?")
	if _, listed := qrun(t, "questions", "--open"); !strings.Contains(listed, id2) {
		t.Fatalf("new question %s missing after missing trailing newline:\n%s", id2, listed)
	}
}
