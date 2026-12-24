package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// deckWrapped puts a script around the fake agent-deck: body runs first, with the arguments of the call.
func deckWrapped(t *testing.T, f *beckFake, body string) {
	t.Helper()
	bin := filepath.Join(filepath.Dir(f.dir), "bin", "agent-deck")
	if err := os.Rename(bin, bin+".fake"); err != nil {
		t.Fatal(err)
	}
	testkit.Executable(t, bin, "#!/bin/sh\n"+body+"\nexec '"+bin+".fake' \"$@\"\n")
}

// the checks of a long list run side by side: one after another they would leave no time to ask, whatever the owner does
func TestAllowChecksALongListInTime(t *testing.T) {
	oldLimit, oldDialog, oldReserve := allowLimit, allowDialog, allowReserve
	t.Cleanup(func() { allowLimit, allowDialog, allowReserve = oldLimit, oldDialog, oldReserve })
	f, _ := allowFake(t)
	// the first list is for the caller; each check then asks for one and gets no answer before all twelve have asked (or a
	// minute has passed)
	deckWrapped(t, f, "case \"$*\" in '-p '*' list --json') : > \"$FAKE/look.$$\"; i=0; while n=$(ls \"$FAKE\" | grep -c '^look\\.'); [ \"$n\" -gt 1 ] && [ \"$n\" -lt 13 ] && [ $i -lt 600 ]; do sleep 0.1; i=$((i+1)); done ;; esac")
	args := []string{"allow"}
	for range 12 {
		args = append(args, beckRepo(t, beckOn))
	}
	allowLimit, allowDialog, allowReserve = 2*time.Minute, 20*time.Second, 10*time.Second // 90 s for the checks
	if _, out := hordeRun(args...); f.asked() == "" {
		t.Errorf("not asked: %s", out)
	}
}

// --sessions-only takes nothing away: where dispatchers are allowed already, the window and the answer say they stay so
func TestAllowSessionsOnlyNamesAnOlderConsent(t *testing.T) {
	f, _ := allowFake(t)
	older, none := beckRepo(t, beckOn), beckRepo(t, beckOn)
	if err := beckLog(older, "launch", "o-1", ""); err != nil {
		t.Fatal(err)
	}
	code, out := hordeRun("allow", "--sessions-only", older, none)
	if code != 0 || strings.Count(f.asked(), "stay allowed") != 1 || strings.Count(f.asked(), "stopped sessions only") != 1 {
		t.Errorf("exit %d, asked %q", code, f.asked())
	}
	if !strings.Contains(out, older+": allowed (sessions; dispatchers stay allowed, horde allow --revoke ends both)") || !strings.Contains(out, none+": allowed (sessions)") {
		t.Errorf("out: %s", out)
	}
}

// every line horde init will derive is in the window, and one that comes out otherwise after the yes is not written
func TestAllowShowsAndHoldsWhatInitWrites(t *testing.T) {
	f, _ := allowFake(t)
	bare, changed := bareRepo(t), bareRepo(t)
	t.Setenv("CHANGED", changed)
	t.Setenv("FAKE_DURING", "echo 'module x' > \"$CHANGED/go.mod\"") // untracked: only the derived Tests and Lint change
	code, out := hordeRun("allow", bare, changed)
	if code != 1 || !strings.Contains(out, changed+": not allowed: not touched: ") || exists(filepath.Join(changed, ".horde")) {
		t.Errorf("exit %d: %s", code, out)
	}
	block, _, _ := strings.Cut(f.asked()[strings.Index(f.asked(), bare+"\n"):], "\n\n")
	text := testkit.Read(t, filepath.Join(bare, ".horde", "profile.md"))
	derived := 0
	for _, l := range strings.Split(text, "\n") {
		label, _, _ := strings.Cut(l, ":")
		key, _, _ := strings.Cut(label, " (") // the label's explanation
		if !strings.Contains(l, "<!-- derived: ") || key == "Dispatcher" || key == "Code dirs" || key == "Open dirs" {
			continue
		}
		if derived++; !strings.Contains(block, "\n    "+key+": "+profileField(text, label)+"\n") {
			t.Errorf("%s: %q is not in the window: %q", key, profileField(text, label), block)
		}
	}
	if derived == 0 || !strings.Contains(block, "    Ship command: ") {
		t.Errorf("%d derived lines, window %q", derived, block)
	}
}

// what the settings close beyond Code dirs is shown, by a name that cannot pass for a line of the window; the settings
// written are those shown, so an untracked file that comes up meanwhile neither changes them nor stops the yes
func TestAllowShowsUntrackedClosedEntries(t *testing.T) {
	f, _ := allowFake(t)
	main := beckRepo(t, beckOffNew)
	for _, d := range []string{"build", "x\n  open to a dispatcher (Open dirs): all"} {
		if err := os.Mkdir(filepath.Join(main, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CHANGED", main)
	t.Setenv("FAKE_DURING", "mkdir \"$CHANGED/later\"")
	if code, out := hordeRun("allow", main); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if a := f.asked(); !strings.Contains(a, "closed too, not named in Code dirs: build, \"x\\n  open") || strings.Contains(a, "\n  open to a dispatcher (Open dirs): all") {
		t.Errorf("asked = %q", a)
	}
	files, _ := filepath.Glob(filepath.Join(os.Getenv("HORDE_HOME"), "beck", "*.json"))
	if len(files) != 1 {
		t.Fatalf("settings: %q", files)
	}
	if s := testkit.Read(t, files[0]); !strings.Contains(s, main+"/build\"") || strings.Contains(s, main+"/later") {
		t.Errorf("settings are not those shown: build %v, later %v", strings.Contains(s, main+"/build\""), strings.Contains(s, main+"/later"))
	}
}

// a revoke while horde spawn launches holds: the launch of an agent is not the owner's word
func TestSpawnLaunchIsNoConsent(t *testing.T) {
	f, own := allowFake(t)
	main, msg := beckRepo(t, beckOn), msgFile(t, own)
	if err := beckLog(main, "launch", "o-1", ""); err != nil {
		t.Fatal(err)
	}
	deckWrapped(t, f, "case \"$3\" in launch) echo '{\"repo\":\""+main+"\",\"event\":\"revoke\"}' >> \"$HORDE_HOME/beck/log.jsonl\" ;; esac")
	if code, out := hordeRun("spawn", main, "--message-file", msg); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if _, out := hordeRun("allow", "--list"); strings.Contains(out, main) {
		t.Errorf("the revoke was undone: %s", out)
	}
	if code, out := hordeRun("spawn", main, "--message-file", msg); code != 1 || !strings.Contains(out, "was revoked") {
		t.Errorf("exit %d: %s", code, out)
	}
}
