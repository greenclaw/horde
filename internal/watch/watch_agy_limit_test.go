package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"horde/internal/repo"
	"horde/internal/testkit"
)

func TestWatchStalledAntigravityIncludesLimitLine(t *testing.T) {
	r, convDir, brief, wt := watchAgyRig(t, "WSL1")
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), "ID SIZE MODIFIED STATUS TITLE\nconv-wsl1-uuid 1.0 MB 2026-12-13 23:44 idle WSL1\n")
	oldTime := time.Now().Add(-20 * time.Minute).Truncate(time.Second)
	p := filepath.Join(convDir, "conv-wsl1-uuid.db")
	testkit.Write(t, p, "db")
	if err := os.Chtimes(p, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	logDir := filepath.Join(filepath.Dir(convDir), "log")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "cli-"+oldTime.Format("20060102_150405")+".log")
	glogTS := oldTime.Format("0102 15:04:05") + ".123456"
	logText := strings.Join([]string{
		fmt.Sprintf("I%s       1 server.go:315] Creating CLI server backend: product=antigravity workspaceDirs=[%s] appDataDir=/tmp/agy", glogTS, wt),
		fmt.Sprintf("E%s     493 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): 5-hour third-party usage limit reached. Switch to Gemini models or wait for your limit to reset. Resets in 4h58m26s.: RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Switch to Gemini models or wait for your limit to reset. Resets in 4h58m26s.", glogTS),
	}, "\n") + "\n"
	testkit.Write(t, logPath, logText)
	if err := os.Chtimes(logPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	out := r.tick()
	msg := r.sent("lead-1")
	wantReset := oldTime.Add(4*time.Hour + 58*time.Minute + 26*time.Second).Format(time.RFC3339)
	for _, want := range []string{
		"WSL1: Antigravity executor idle since " + oldTime.Format(time.RFC3339),
		"RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached.",
		wantReset,
		"/model <id>",
		"horde send",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("stalled notice missing %q:\n%s\nout:\n%s", want, msg, out)
		}
	}
	if r.received("lead-1", stalledEventID(repo.Canon(brief), oldTime)) != 1 {
		t.Errorf("expected stalled event delivered once:\n%s", msg)
	}
}

func TestWatchStalledAntigravityIncludesAmbiguousLimitLine(t *testing.T) {
	r, convDir, _, _ := watchAgyRig(t, "WSL2")
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), "ID SIZE MODIFIED STATUS TITLE\nconv-wsl2-uuid 1.0 MB 2026-12-13 23:44 idle WSL2\n")
	oldTime := time.Now().Add(-20 * time.Minute).Truncate(time.Second)
	p := filepath.Join(convDir, "conv-wsl2-uuid.db")
	testkit.Write(t, p, "db")
	if err := os.Chtimes(p, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	logDir := filepath.Join(filepath.Dir(convDir), "log")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "cli-"+oldTime.Format("20060102_150405")+".log")
	glogTS := oldTime.Format("0102 15:04:05") + ".123456"
	logText := fmt.Sprintf("E%s     493 errorreport.go:282] RESOURCE_EXHAUSTED (code 429): 5-hour third-party usage limit reached. Resets in 4h58m26s.\n", glogTS)
	testkit.Write(t, logPath, logText)
	if err := os.Chtimes(logPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	out := r.tick()
	msg := r.sent("lead-1")
	if !strings.Contains(msg, "an agy session on this machine hit RESOURCE_EXHAUSTED (code 429)") {
		t.Errorf("want ambiguous limit attribution in stalled notice:\n%s\nout:\n%s", msg, out)
	}
}

func TestWatchStalledAntigravityMissingLogDirWarnsAndNotifies(t *testing.T) {
	r, convDir, brief, _ := watchAgyRig(t, "WSL3")
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), "ID SIZE MODIFIED STATUS TITLE\nconv-wsl3-uuid 1.0 MB 2026-12-13 23:44 idle WSL3\n")
	oldTime := time.Now().Add(-20 * time.Minute).Truncate(time.Second)
	p := filepath.Join(convDir, "conv-wsl3-uuid.db")
	testkit.Write(t, p, "db")
	if err := os.Chtimes(p, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	out := r.tick()
	msg := r.sent("lead-1")
	if !strings.Contains(msg, "WSL3: Antigravity executor idle since "+oldTime.Format(time.RFC3339)) || r.received("lead-1", stalledEventID(repo.Canon(brief), oldTime)) != 1 {
		t.Fatalf("missing log dir must not block stalled notice:\n%s\nout:\n%s", msg, out)
	}
	if !strings.Contains(out, "WSL3:") || !strings.Contains(out, "log") {
		t.Errorf("want one warn line for missing agy log dir, got:\n%s", out)
	}

	// Second tick (in-flight) and third tick (delivered): must not rescan agy logs or repeat the log-dir warn.
	out2 := r.tick()
	if strings.Contains(out2, "antigravity log dir") {
		t.Errorf("in-flight stalled event should not rescan or repeat log-dir warn:\n%s", out2)
	}
	out3 := r.tick()
	if strings.Contains(out3, "antigravity log dir") {
		t.Errorf("delivered stalled event should not rescan or repeat log-dir warn:\n%s", out3)
	}
}
