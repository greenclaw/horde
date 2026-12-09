package horde

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"horde/internal/buildinfo"
	"horde/internal/feedback"
	"horde/internal/repo"
	"horde/internal/testkit"
)

func TestFeedbackNoteFromArgsAndStdin(t *testing.T) {
	dir := testkit.FbHome(t)
	t.Setenv("CLAUDE_SESSION_ID", "S9")
	if code, out := horde(t, "feedback", "a", "hook", "refused"); code != 0 || out != "recorded\n" {
		t.Fatalf("%d %q", code, out)
	}
	old := stdin
	stdin = strings.NewReader("from stdin\nsecond line\n")
	defer func() { stdin = old }()
	if code, out := horde(t, "feedback", "-"); code != 0 || out != "recorded\n" {
		t.Fatalf("%d %q", code, out)
	}
	rows := testkit.FbRows[feedback.FeedbackRow](t, dir)
	if len(rows) != 2 || rows[0].Text != "a hook refused" || rows[1].Text != "from stdin\nsecond line" {
		t.Fatalf("%+v", rows)
	}
	if r := rows[0]; r.Kind != "note" || r.Session != "S9" || r.TS == "" || r.Version != buildinfo.Commit {
		t.Errorf("%+v", r)
	}
	if fi, err := os.Stat(filepath.Join(dir, "feedback.jsonl")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode: %v %v", fi, err)
	}
}

func TestFeedbackCreatesDirWith0700(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new")
	t.Setenv("HORDE_HOME", dir)
	if code, _ := horde(t, "feedback", "x"); code != 0 {
		t.Fatal(code)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("%v %v", fi, err)
	}
}

func TestFeedbackLeadingFlagIsUsageNotNote(t *testing.T) {
	dir := testkit.FbHome(t)
	for _, c := range []struct {
		arg  string
		code int
	}{{"--help", 0}, {"-h", 0}, {"--bogus", 64}} {
		code, out := horde(t, "feedback", c.arg)
		if code != c.code || !strings.Contains(out, "usage: horde feedback <text...> | - | list [--all]") {
			t.Errorf("%s: %d %q", c.arg, code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "feedback.jsonl")); err == nil {
		t.Error("a flag must not create the feedback file")
	}
}

func TestFeedbackEmptyTextRefused(t *testing.T) {
	dir := testkit.FbHome(t)
	old := stdin
	stdin = strings.NewReader("  \n")
	defer func() { stdin = old }()
	for _, args := range [][]string{{"feedback"}, {"feedback", " "}, {"feedback", "-"}} {
		code, out := horde(t, args...)
		if code != 1 || strings.Count(out, "\n") != 1 {
			t.Errorf("%v: %d %q", args, code, out)
		}
	}
	if len(testkit.FbRows[feedback.FeedbackRow](t, dir)) != 0 {
		t.Error("an empty note must not be recorded")
	}
}

func TestFeedbackTextCutAt4000Bytes(t *testing.T) {
	dir := testkit.FbHome(t)
	horde(t, "feedback", strings.Repeat("я", 3000))
	if n := len(testkit.FbRows[feedback.FeedbackRow](t, dir)[0].Text); n > 4000 || n < 3990 {
		t.Errorf("len %d", n)
	}
}

func TestFeedbackNoteInsideRepoHasMainCheckout(t *testing.T) {
	dir := testkit.FbHome(t)
	mainDir, wt := testkit.Repo(t)
	old, _ := os.Getwd()
	if err := os.Chdir(wt); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	horde(t, "feedback", "x")
	if r := testkit.FbRows[feedback.FeedbackRow](t, dir)[0]; r.Repo != mainDir {
		t.Errorf("repo %q, want %q", r.Repo, mainDir)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if code, _ := horde(t, "feedback", "y"); code != 0 {
		t.Error("must work outside a repository")
	}
	if r := testkit.FbRows[feedback.FeedbackRow](t, dir)[1]; r.Repo != "" {
		t.Errorf("repo %q outside a repository", r.Repo)
	}
}

func TestFeedbackListTwiceAndAll(t *testing.T) {
	testkit.FbHome(t)
	horde(t, "feedback", "first line of one\nmore")
	horde(t, "feedback", "two")
	code, out := horde(t, "feedback", "list")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 2 || !strings.HasSuffix(lines[0], "  first line of one") || !strings.Contains(lines[0], "  note  ") || !strings.HasSuffix(lines[1], "  two") {
		t.Fatalf("%d %q", code, out)
	}
	if code, out := horde(t, "feedback", "list"); code != 0 || out != "" {
		t.Errorf("second list: %d %q", code, out)
	}
	if _, out := horde(t, "feedback", "list", "--all"); strings.Count(out, "\n") != 2 {
		t.Errorf("--all: %q", out)
	}
	if code, out := horde(t, "feedback", "list"); code != 0 || out != "" {
		t.Errorf("--all must not move the position: %d %q", code, out)
	}
	horde(t, "feedback", "three")
	if _, out := horde(t, "feedback", "list"); strings.Count(out, "\n") != 1 || !strings.Contains(out, "three") {
		t.Errorf("only the new row: %q", out)
	}
	if code, _ := horde(t, "feedback", "list", "--bogus"); code != 64 {
		t.Error(code)
	}
}

func TestFeedbackListStartsWithTheEventID(t *testing.T) {
	testkit.FbHome(t)
	horde(t, "feedback", "one")
	horde(t, "feedback", "two")
	_, first := horde(t, "feedback", "list", "--all")
	lines := strings.Split(strings.TrimSpace(first), "\n")
	dir, _ := repo.DataDir()
	for i, r := range testkit.FbRows[feedback.FeedbackRow](t, dir) {
		h := sha256.Sum256([]byte(r.TS + "\n" + r.Text))
		if want := "fb-" + hex.EncodeToString(h[:])[:10] + "  " + r.TS + "  "; !strings.HasPrefix(lines[i], want) {
			t.Errorf("line %q, want prefix %q", lines[i], want)
		}
	}
	if _, again := horde(t, "feedback", "list", "--all"); again != first {
		t.Errorf("ids changed:\n%s\n%s", first, again)
	}
}

func TestFeedbackListCutsLongFirstLine(t *testing.T) {
	testkit.FbHome(t)
	horde(t, "feedback", strings.Repeat("x", 300))
	_, out := horde(t, "feedback", "list")
	if f := strings.Split(strings.TrimRight(out, "\n"), "  "); len(f[len(f)-1]) != 120 {
		t.Errorf("%q", out)
	}
}

func TestFeedbackListWithNoFile(t *testing.T) {
	testkit.FbHome(t)
	if code, out := horde(t, "feedback", "list"); code != 0 || out != "" {
		t.Errorf("%d %q", code, out)
	}
}

func TestFeedbackShowPrintsTheFullRow(t *testing.T) {
	dir := testkit.FbHome(t)
	t.Setenv("CLAUDE_SESSION_ID", "S9")
	long := strings.Repeat("x", 300) + "\nsecond line"
	horde(t, "feedback", long)
	r := testkit.FbRows[feedback.FeedbackRow](t, dir)[0]
	id := feedback.FeedbackID(r)
	code, out := horde(t, "feedback", "show", id)
	if code != 0 {
		t.Fatalf("%d %q", code, out)
	}
	for _, want := range []string{
		"id: " + id + "\n", "ts: " + r.TS + "\n", "kind: note\n", "repo: " + r.Repo + "\n",
		"session: S9\n", "version: " + r.Version + "\n", "text: " + long + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if !strings.HasSuffix(out, long+"\n") {
		t.Errorf("text is not last:\n%s", out)
	}
	if code, out := horde(t, "feedback", "show"); code != 64 || !strings.Contains(out, "usage: horde feedback show <id>") {
		t.Errorf("%d %q", code, out)
	}
	if code, out := horde(t, "feedback", "show", "fb-0000000000"); code != 1 || !strings.Contains(out, "no event fb-0000000000") {
		t.Errorf("%d %q", code, out)
	}
}

func TestFeedbackShowPrintsAReminder(t *testing.T) {
	testkit.FbHome(t)
	today := time.Now().Format("2006-01-02")
	id, err := recordReminder(reminderRow{Due: today, Repo: "/repo/x", Text: "check the thing\nin full"})
	if err != nil {
		t.Fatal(err)
	}
	code, out := horde(t, "feedback", "show", id)
	if code != 0 {
		t.Fatalf("%d %q", code, out)
	}
	for _, want := range []string{"id: " + id + "\n", "due: " + today + "\n", "repo: /repo/x\n", "text: check the thing\nin full\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if code, out := horde(t, "feedback", "show", "rm-0000000000"); code != 1 || !strings.Contains(out, "no event rm-0000000000") {
		t.Errorf("%d %q", code, out)
	}
}

func TestStopRefusalRecordsOneRowAndAllowedStopNone(t *testing.T) {
	dir := testkit.FbHome(t)
	mainDir, taskDir := testkit.TaskFixture(t)
	tr := testkit.ExecTranscript(t, mainDir)
	if code, out := hookRun(t, "stop", testkit.StopEvent(mainDir, tr, "Which option?", nil)); code != 0 || out != "" {
		t.Fatal(code, out)
	}
	if len(testkit.FbRows[feedback.FeedbackRow](t, dir)) != 0 {
		t.Error("a stop that is not a claim leaves no row")
	}
	_, out := hookRun(t, "stop", testkit.StopEvent(mainDir, tr, testkit.Claim, map[string]any{"agent_id": "A1"}))
	if d, _ := decision(t, out); d != "block" {
		t.Fatal(out)
	}
	rows := testkit.FbRows[feedback.FeedbackRow](t, dir)
	if len(rows) != 1 {
		t.Fatalf("%+v", rows)
	}
	r := rows[0]
	if r.Kind != "stop-refused" || r.Repo != mainDir || r.Session != "S1" || r.Agent != "A1" || r.Task != "T1" || r.Text == "" || strings.Contains(r.Text, "gave up") {
		t.Errorf("%+v", r)
	}
	_ = taskDir
}

func TestStopDecisionIdenticalWhenDataDirUnwritable(t *testing.T) {
	good := testkit.FbHome(t)
	mainDir, _ := testkit.TaskFixture(t)
	tr := testkit.ExecTranscript(t, mainDir)
	ev := testkit.StopEvent(mainDir, tr, testkit.Claim, nil)
	_, want := hookRun(t, "stop", ev)
	if len(testkit.FbRows[feedback.FeedbackRow](t, good)) != 1 {
		t.Fatal("the control run must record")
	}
	blocker := filepath.Join(t.TempDir(), "file")
	testkit.Write(t, blocker, "x")
	t.Setenv("HORDE_HOME", filepath.Join(blocker, "sub")) // a directory cannot be created under a file
	// the guard counts identical refusals; reset it so the second run is a first refusal again
	_ = os.RemoveAll(filepath.Join(mainDir, ".horde", "sessions"))
	code, got := hookRun(t, "stop", ev)
	if code != 0 || got != want || want == "" {
		t.Errorf("decision changed:\n%q\n%q", want, got)
	}
}
