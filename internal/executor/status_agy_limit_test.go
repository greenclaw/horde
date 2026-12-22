package executor

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

type agyLimitRig struct {
	t        *testing.T
	mainDir  string
	worktree string
	taskDir  string
	fake     string
	home     string
	logDir   string
	convDir  string
}

func newAgyLimitRig(t *testing.T, id, createdAt string) *agyLimitRig {
	t.Helper()
	mainDir, _ := testkit.Repo(t)
	baseSHA := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	base := t.TempDir()
	wt := filepath.Join(base, "wt-"+id)
	testkit.Git(t, mainDir, "worktree", "add", "-b", "task/"+id, wt, baseSHA)
	wtReal := repo.RealPath(wt)
	taskDir := filepath.Join(mainDir, ".horde", "tasks", id)
	fake := filepath.Join(base, "fake")
	bin := filepath.Join(base, "bin")
	home := filepath.Join(base, "home")
	convDir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
	for _, d := range []string{taskDir, fake, bin, convDir, logDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	brief := fmt.Sprintf("# Task %s: test\nBase: main @ %s\n\n## Run config\nMode: session\nMethodology: dev\n\n## Stage owners\nImplement: executor\n\n## Done when\n- Behaviour: it works\n", id, baseSHA)
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), brief)

	deckBin := filepath.Join(bin, "agent-deck")
	testkit.Executable(t, deckBin, `#!/bin/sh
if [ "$1" = "-p" ]; then
  shift 2
fi
case "$1 $2" in
`+testkit.DeckProfileCase+`"list --json")
  if [ "$3" = "-all" ]; then
    `+testkit.CatWithSelf(`"$FAKE/all.json"`)+`
  else
    cat "$FAKE/profile.json"
    [ ! -f "$FAKE/next.json" ] || mv "$FAKE/next.json" "$FAKE/profile.json"
  fi
  ;;
"session output")
  cat "$FAKE/output.txt"
  ;;
*)
  exit 2
  ;;
esac
`)
	agyBin := filepath.Join(bin, "agy")
	testkit.Executable(t, agyBin, `#!/bin/sh
if [ "$1" = "conversations" ] && [ "$2" = "list" ]; then
  [ -f "$FAKE/agy.txt" ] && cat "$FAKE/agy.txt"
  exit 0
fi
exit 2
`)

	testkit.Write(t, filepath.Join(fake, "output.txt"), "idle\n")
	testkit.Write(t, filepath.Join(fake, "all.json"), fmt.Sprintf(`[{"id":"sess-x","title":%q,"path":%q,"profile":"personal","tool":"antigravity"}]`, id, wtReal))
	createdField := ""
	if createdAt != "" {
		createdField = fmt.Sprintf(`,"created_at":%q`, createdAt)
	}
	testkit.Write(t, filepath.Join(fake, "profile.json"), fmt.Sprintf(`[{"id":"sess-x","status":"idle","status_source":"live","tmux_session":"tmux-x","tool":"antigravity","conversation":"conv-x","path":%q%s}]`, wtReal, createdField))
	convFile := filepath.Join(convDir, "conv-x.db")
	testkit.Write(t, convFile, "db")
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(convFile, old, old); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE", fake)
	t.Setenv("AGENTDECK_INSTANCE_ID", "lead-session")

	return &agyLimitRig{
		t:        t,
		mainDir:  mainDir,
		worktree: wtReal,
		taskDir:  taskDir,
		fake:     fake,
		home:     home,
		logDir:   logDir,
		convDir:  convDir,
	}
}

func TestStatusAntigravityLimitMatchedByWorkspace(t *testing.T) {
	created := time.Date(2026, 12, 13, 23, 42, 34, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-1", created.Format(time.RFC3339))

	logPath := filepath.Join(r.logDir, "cli-20261213_234235.log")
	logText := strings.Join([]string{
		fmt.Sprintf("I1213 23:42:35.106491       1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy languageServer=true", r.worktree),
		"E1213 23:44:15.483824     493 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): 5-hour third-party usage limit reached. Switch to Gemini models or wait for your limit to reset. Resets in 4h58m26s.: RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Switch to Gemini models or wait for your limit to reset. Resets in 4h58m26s.",
	}, "\n") + "\n"
	testkit.Write(t, logPath, logText)
	logTime := time.Date(2026, 12, 13, 23, 44, 15, 0, time.Local)
	if err := os.Chtimes(logPath, logTime, logTime); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	if errBuf.Len() != 0 {
		t.Errorf("unexpected stderr: %s", errBuf.String())
	}
	wantReset := logTime.Add(4*time.Hour + 58*time.Minute + 26*time.Second).Format(time.RFC3339)
	got := out.String()
	for _, want := range []string{
		"limit: ",
		"RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached.",
		"Resets in 4h58m26s",
		wantReset,
		"Gemini",
		"horde model <task dir> <id>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("status output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "an agy session on this machine hit") {
		t.Errorf("workspace matched; should not use ambiguous phrasing:\n%s", got)
	}
	// Read-only check: log directory entries and file mtime unchanged.
	ents, err := os.ReadDir(r.logDir)
	if err != nil || len(ents) != 1 || ents[0].Name() != "cli-20261213_234235.log" {
		t.Errorf("log dir changed: %v, err=%v", ents, err)
	}
}

func TestStatusAntigravityLimitAmbiguousWorkspace(t *testing.T) {
	created := time.Date(2026, 12, 13, 23, 42, 34, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-2", created.Format(time.RFC3339))

	// Log does not name a workspace: must say "an agy session on this machine hit ..." rather than guessing.
	logPath := filepath.Join(r.logDir, "cli-20261213_234235.log")
	logText := "E1213 23:44:15.483824     493 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): 5-hour third-party usage limit reached. Switch to Gemini models or wait for your limit to reset. Resets in 4h58m26s.: RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Switch to Gemini models or wait for your limit to reset. Resets in 4h58m26s.\n"
	testkit.Write(t, logPath, logText)
	logTime := time.Date(2026, 12, 13, 23, 44, 15, 0, time.Local)
	if err := os.Chtimes(logPath, logTime, logTime); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{
		"limit: an agy session on this machine hit ",
		"RESOURCE_EXHAUSTED (code 429)",
		"Resets in 4h58m26s",
		"horde model <task dir> <id>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("status output missing %q:\n%s", want, got)
		}
	}
}

func TestStatusAntigravityLimitIgnoresOtherWorkspaceAndOldLogs(t *testing.T) {
	created := time.Date(2026, 12, 13, 23, 42, 34, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-3", created.Format(time.RFC3339))

	limitLine := "E1213 23:44:15.483824     493 errorreport.go:282] RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Resets in 4h58m26s.\n"

	// Log for a different workspace within the time window: must not match.
	otherLog := filepath.Join(r.logDir, "cli-20261213_234240.log")
	testkit.Write(t, otherLog, "I1213 23:42:40.000000 1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[/tmp/other-worktree] appDataDir=/tmp/agy\n"+limitLine)
	afterTime := created.Add(2 * time.Minute)
	if err := os.Chtimes(otherLog, afterTime, afterTime); err != nil {
		t.Fatal(err)
	}

	// Log for THIS workspace written before session started: must not match.
	oldLog := filepath.Join(r.logDir, "cli-20261213_200000.log")
	testkit.Write(t, oldLog, fmt.Sprintf("I1213 20:00:00.000000 1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy\nE1213 20:01:00.000000 493 errorreport.go:282] RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Resets in 4h58m26s.\n", r.worktree))
	beforeTime := created.Add(-3 * time.Hour)
	if err := os.Chtimes(oldLog, beforeTime, beforeTime); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	if strings.Contains(out.String(), "limit:") || strings.Contains(out.String(), "RESOURCE_EXHAUSTED") {
		t.Errorf("should ignore other workspace and pre-session logs, got:\n%s", out.String())
	}
}

func TestStatusAntigravityLimitClearedAfterRecovery(t *testing.T) {
	created := time.Date(2026, 12, 13, 23, 42, 34, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-4", created.Format(time.RFC3339))

	logPath := filepath.Join(r.logDir, "cli-20261213_234235.log")
	logText := strings.Join([]string{
		fmt.Sprintf("I1213 23:42:35.106491 1 manager.go:615] Initializing CLI store manager for workspace %s", r.worktree),
		"E1213 23:44:15.483824 493 errorreport.go:282] RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Resets in 4h58m26s.",
		`I1213 23:51:48.616378 5641 input_loop.go:104] HandleUserInput called with text: "The previous model hit its usage limit. Continue."`,
		"I1213 23:51:52.715184 5739 http_helpers.go:816] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x1a1d0c83cde08dd3 ResponseID: ZQUfa5CLD7PskdUPzMS-gAE",
	}, "\n") + "\n"
	testkit.Write(t, logPath, logText)
	logTime := time.Date(2026, 12, 13, 23, 51, 52, 0, time.Local)
	if err := os.Chtimes(logPath, logTime, logTime); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	if strings.Contains(out.String(), "limit:") || strings.Contains(out.String(), "RESOURCE_EXHAUSTED") {
		t.Errorf("recovered session should not report stale limit, got:\n%s", out.String())
	}
}

func TestStatusAntigravityLimitMissingLogDirWarnsOnly(t *testing.T) {
	created := time.Date(2026, 12, 13, 23, 42, 34, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-5", created.Format(time.RFC3339))
	if err := os.RemoveAll(r.logDir); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("missing log dir must not fail status, exit %d (stderr: %s)", code, errBuf.String())
	}
	if strings.Contains(out.String(), "limit:") {
		t.Errorf("unexpected limit line when log dir missing:\n%s", out.String())
	}
	warnLines := strings.Split(strings.TrimSpace(errBuf.String()), "\n")
	if len(warnLines) != 1 || !strings.Contains(warnLines[0], "log") {
		t.Errorf("want exactly one warn line naming log dir, got %q", errBuf.String())
	}
}

func TestStatusAntigravityLimitUnreadableLogDirWarnsOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores chmod 0000")
	}
	created := time.Date(2026, 12, 13, 23, 42, 34, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-6", created.Format(time.RFC3339))
	if err := os.Chmod(r.logDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(r.logDir, 0o755) })

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("unreadable log dir must not fail status, exit %d (stderr: %s)", code, errBuf.String())
	}
	warnLines := strings.Split(strings.TrimSpace(errBuf.String()), "\n")
	if len(warnLines) != 1 || !strings.Contains(warnLines[0], "log") {
		t.Errorf("want exactly one warn line naming log dir, got %q", errBuf.String())
	}
}

func TestStatusAntigravityLimitIndividualQuota(t *testing.T) {
	created := time.Date(2026, 12, 14, 0, 34, 14, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-7", created.Format(time.RFC3339))

	logPath := filepath.Join(r.logDir, "cli-20261214_003415.log")
	logText := strings.Join([]string{
		fmt.Sprintf("I1214 00:34:15.106491       1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy", r.worktree),
		"E1214 00:38:08.144004     766 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 4h13m40s.: RESOURCE_EXHAUSTED (code 429): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 4h13m40s.",
	}, "\n") + "\n"
	testkit.Write(t, logPath, logText)
	logTime := time.Date(2026, 12, 14, 0, 38, 8, 0, time.Local)
	if err := os.Chtimes(logPath, logTime, logTime); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	wantReset := logTime.Add(4*time.Hour + 13*time.Minute + 40*time.Second).Format(time.RFC3339)
	got := out.String()
	for _, want := range []string{"limit: RESOURCE_EXHAUSTED (code 429): Individual quota reached.", wantReset} {
		if !strings.Contains(got, want) {
			t.Errorf("status output missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"Gemini", "horde model"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("individual quota limit should not suggest %q:\n%s", unwanted, got)
		}
	}
}

func TestStatusAntigravityLimitUnreadableFileWarnsAndStillMatches(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores chmod 0000")
	}
	created := time.Date(2026, 12, 13, 23, 42, 34, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-8", created.Format(time.RFC3339))

	badLog := filepath.Join(r.logDir, "cli-20261213_234500.log")
	testkit.Write(t, badLog, "unreadable\n")
	if err := os.Chmod(badLog, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(badLog, 0o644) })

	goodLog := filepath.Join(r.logDir, "cli-20261213_234235.log")
	testkit.Write(t, goodLog, fmt.Sprintf("I1213 23:42:35.000000 1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy\nE1213 23:44:15.000000 493 errorreport.go:282] RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Resets in 4h58m26s.\n", r.worktree))
	goodTime := time.Date(2026, 12, 13, 23, 44, 15, 0, time.Local)
	if err := os.Chtimes(goodLog, goodTime, goodTime); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "limit: RESOURCE_EXHAUSTED (code 429)") {
		t.Errorf("valid log should still match despite unreadable sibling:\n%s", out.String())
	}
	warnLines := strings.Split(strings.TrimSpace(errBuf.String()), "\n")
	if len(warnLines) != 1 || !strings.Contains(warnLines[0], "cli-20261213_234500.log") {
		t.Errorf("want one warn line naming unreadable file, got %q", errBuf.String())
	}
}

func TestStatusAntigravityLimitBadCreatedAtWarnsAndFallsBack(t *testing.T) {
	r := newAgyLimitRig(t, "LIM-9", "not-a-timestamp")
	recent := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	glogTS := recent.Format("0102 15:04:05") + ".000000"
	logPath := filepath.Join(r.logDir, "cli-"+recent.Format("20060102_150405")+".log")
	testkit.Write(t, logPath, fmt.Sprintf("I%s 1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy\nE%s 493 errorreport.go:282] RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Resets in 4h58m26s.\n", glogTS, r.worktree, glogTS))
	if err := os.Chtimes(logPath, recent, recent); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "limit: RESOURCE_EXHAUSTED (code 429)") {
		t.Errorf("bad created_at should fall back and still report recent limit:\n%s", out.String())
	}
	if !strings.Contains(errBuf.String(), "created_at") {
		t.Errorf("want warn for malformed created_at, got %q", errBuf.String())
	}
}

func TestStatusAntigravityLimitMissingCreatedAtIgnoresOlderDayLogs(t *testing.T) {
	r := newAgyLimitRig(t, "LIM-11", "")
	oldDay := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	glogTS := oldDay.Format("0102 15:04:05") + ".000000"

	// Older-day log matching this workspace: must be excluded by the 6h fallback window.
	wsOld := filepath.Join(r.logDir, "cli-"+oldDay.Format("20060102_150405")+".log")
	testkit.Write(t, wsOld, fmt.Sprintf("I%s 1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy\nE%s 493 errorreport.go:282] RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Resets in 4h58m26s.\n", glogTS, r.worktree, glogTS))
	if err := os.Chtimes(wsOld, oldDay, oldDay); err != nil {
		t.Fatal(err)
	}

	// Older-day unnamed log (no workspace line): must also be excluded by the 6h fallback window.
	anonOld := filepath.Join(r.logDir, "cli-"+oldDay.Add(time.Minute).Format("20060102_150405")+".log")
	testkit.Write(t, anonOld, fmt.Sprintf("E%s 493 errorreport.go:282] RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Resets in 4h58m26s.\n", glogTS))
	if err := os.Chtimes(anonOld, oldDay, oldDay); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	if strings.Contains(out.String(), "limit:") || strings.Contains(out.String(), "RESOURCE_EXHAUSTED") {
		t.Errorf("missing created_at must ignore older-day logs, got:\n%s", out.String())
	}
}

func TestStatusAntigravityLimitLineContainingWorkspaceTextStillMatches(t *testing.T) {
	created := time.Date(2026, 12, 13, 23, 42, 34, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-12", created.Format(time.RFC3339))

	logPath := filepath.Join(r.logDir, "cli-20261213_234235.log")
	logText := strings.Join([]string{
		fmt.Sprintf("I1213 23:42:35.106491 1 manager.go:615] Initializing CLI store manager for workspace %s", r.worktree),
		fmt.Sprintf("E1213 23:44:15.483824 493 errorreport.go:282] request failed for workspace %s: RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Resets in 4h58m26s.", r.worktree),
	}, "\n") + "\n"
	testkit.Write(t, logPath, logText)
	logTime := time.Date(2026, 12, 13, 23, 44, 15, 0, time.Local)
	if err := os.Chtimes(logPath, logTime, logTime); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "limit: RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached.") {
		t.Errorf("limit line containing 'for workspace ' must still match:\n%s", out.String())
	}
}

func TestStatusAntigravityLimitClearedAcrossRestartedLog(t *testing.T) {
	created := time.Date(2026, 12, 13, 23, 42, 34, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-10", created.Format(time.RFC3339))

	// First log hit 429.
	log1 := filepath.Join(r.logDir, "cli-20261213_234235.log")
	testkit.Write(t, log1, fmt.Sprintf("I1213 23:42:35.000000 1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy\nE1213 23:44:15.000000 493 errorreport.go:282] RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Resets in 4h58m26s.\n", r.worktree))
	t1 := time.Date(2026, 12, 13, 23, 44, 15, 0, time.Local)
	if err := os.Chtimes(log1, t1, t1); err != nil {
		t.Fatal(err)
	}

	// Newer log in same workspace is generating cleanly.
	log2 := filepath.Join(r.logDir, "cli-20261213_235500.log")
	testkit.Write(t, log2, fmt.Sprintf("I1213 23:55:00.000000 1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy\nI1213 23:55:10.000000 5739 http_helpers.go:816] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x1 ResponseID: ok1\n", r.worktree))
	t2 := time.Date(2026, 12, 13, 23, 55, 10, 0, time.Local)
	if err := os.Chtimes(log2, t2, t2); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	if strings.Contains(out.String(), "limit:") {
		t.Errorf("restarted log generating cleanly should clear earlier limit:\n%s", out.String())
	}
}

func TestStatusAntigravityLimitParallelSessionInSameTreeDoesNotClearHit(t *testing.T) {
	created := time.Date(2026, 12, 13, 23, 42, 34, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-13", created.Format(time.RFC3339))

	// Executor log hits third-party 429 at 23:44:15 and stops.
	execLog := filepath.Join(r.logDir, "cli-20261213_234235.log")
	testkit.Write(t, execLog, fmt.Sprintf("I1213 23:42:35.000000 1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy\nE1213 23:44:15.000000 493 errorreport.go:282] RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Resets in 4h58m26s.\n", r.worktree))
	tHit := time.Date(2026, 12, 13, 23, 44, 15, 0, time.Local)
	if err := os.Chtimes(execLog, tHit, tHit); err != nil {
		t.Fatal(err)
	}

	// Parallel Gemini session started before the hit (23:43:00) in the same worktree succeeds later at 23:45:00.
	parLog := filepath.Join(r.logDir, "cli-20261213_234300.log")
	testkit.Write(t, parLog, fmt.Sprintf("I1213 23:43:00.000000 1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy\nI1213 23:45:00.000000 5739 http_helpers.go:816] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x1 ResponseID: ok1\n", r.worktree))
	tPar := time.Date(2026, 12, 13, 23, 45, 0, 0, time.Local)
	if err := os.Chtimes(parLog, tPar, tPar); err != nil {
		t.Fatal(err)
	}

	// Older parallel session (23:40:00) in the same worktree also succeeds at 23:45:30.
	olderLog := filepath.Join(r.logDir, "cli-20261213_234000.log")
	testkit.Write(t, olderLog, fmt.Sprintf("I1213 23:40:00.000000 1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy\nI1213 23:45:30.000000 5739 http_helpers.go:816] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x2 ResponseID: ok2\n", r.worktree))
	tOlder := time.Date(2026, 12, 13, 23, 45, 30, 0, time.Local)
	if err := os.Chtimes(olderLog, tOlder, tOlder); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "limit: RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached.") {
		t.Errorf("parallel session in same tree must not clear executor 429 hit:\n%s", out.String())
	}
}

func TestStatusAntigravityLimitTruncatedCandidatesWarns(t *testing.T) {
	origCap := agyMaxLogFiles
	agyMaxLogFiles = 2
	t.Cleanup(func() { agyMaxLogFiles = origCap })

	created := time.Date(2026, 12, 13, 23, 40, 0, 0, time.Local)
	r := newAgyLimitRig(t, "LIM-14", created.Format(time.RFC3339))

	for i, name := range []string{"cli-20261213_234100.log", "cli-20261213_234200.log", "cli-20261213_234300.log"} {
		p := filepath.Join(r.logDir, name)
		testkit.Write(t, p, fmt.Sprintf("I1213 23:4%d:00.000000 1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[/tmp/other-%d] appDataDir=/tmp/agy\n", i+1, i))
		mt := created.Add(time.Duration(i+1) * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	var out, errBuf bytes.Buffer
	if code := RunStatus([]string{r.taskDir}, &out, &errBuf); code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "skipped 1 older log(s) beyond 2-file cap") {
		t.Errorf("want truncation warning on stderr, got %q", errBuf.String())
	}
}

func TestParseAgyLogTimeYearRollover(t *testing.T) {
	// File started Dec 31 2026, error logged Jan 1 2027.
	mod := time.Date(2027, 1, 1, 0, 5, 0, 0, time.Local)
	got := parseAgyLogTime("E0101 00:05:00.123456 1 errorreport.go:282] RESOURCE_EXHAUSTED", 2026, 12, mod)
	want := time.Date(2027, 1, 1, 0, 5, 0, 0, time.Local)
	if !got.Equal(want) {
		t.Errorf("rollover with filename date: got %v, want %v", got, want)
	}
	// Non-standard filename without date, Dec 31 line in file modified Jan 1.
	got2 := parseAgyLogTime("E1231 23:55:00.123456 1 errorreport.go:282] RESOURCE_EXHAUSTED", 0, 0, mod)
	want2 := time.Date(2026, 12, 31, 23, 55, 0, 0, time.Local)
	if !got2.Equal(want2) {
		t.Errorf("rollover without filename date: got %v, want %v", got2, want2)
	}
}
