package deck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// fakeListDeck answers "list --json -all" with all.json and the n-th "list --json" with <n>.json, the last one repeating.
func fakeListDeck(t *testing.T, all string, lists ...string) string {
	t.Helper()
	dir := t.TempDir()
	testkit.Executable(t, filepath.Join(dir, "agent-deck"), "#!/bin/sh\n"+
		"shift 2 2>/dev/null\n"+
		"case \"$*\" in\n"+
		"  '--json') printf '{\"default_profile\":\"personal\",\"profiles\":[{\"name\":\"personal\"}]}' ;;\n"+
		"  'list --json -all') cat \"$FAKE_DIR/all.json\" ;;\n"+
		"  'list --json') n=$(($(cat \"$FAKE_DIR/n\" 2>/dev/null || echo 0)+1)); echo $n >\"$FAKE_DIR/n\"\n"+
		"    f=\"$FAKE_DIR/$n.json\"; [ -f \"$f\" ] || f=\"$FAKE_DIR/last.json\"; cat \"$f\" ;;\n"+
		"  *) exit 2 ;;\n"+
		"esac\n")
	testkit.Write(t, filepath.Join(dir, "all.json"), all)
	for i, l := range lists {
		testkit.Write(t, filepath.Join(dir, string(rune('1'+i))+".json"), l)
		testkit.Write(t, filepath.Join(dir, "last.json"), l)
	}
	t.Setenv("FAKE_DIR", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func TestListAllNeedsTheCallingSession(t *testing.T) {
	const other = `[{"id":"other","profile":"personal"}]`
	for name, c := range map[string]struct {
		self, all string
		refused   bool
	}{
		"empty outside a session":   {"", "[]", false},
		"empty inside a session":    {"me", "[]", true},
		"a list without the caller": {"me", other, true},
		"the caller listed":         {"other", other, false},
	} {
		t.Run(name, func(t *testing.T) {
			fakeListDeck(t, c.all)
			t.Setenv("AGENTDECK_INSTANCE_ID", c.self)
			var rows []DeckSession
			err := ListAll(&rows)
			if (err != nil) != c.refused {
				t.Fatalf("err = %v, want refused %v", err, c.refused)
			}
			if c.refused && (!strings.Contains(err.Error(), "does not show this session itself (me)") || strings.Contains(err.Error(), "\n")) {
				t.Errorf("error text %q", err)
			}
		})
	}
}

func TestCheckOwnRow(t *testing.T) {
	fakeListDeck(t, `[{"id":"me","profile":"personal"}]`)
	t.Setenv("AGENTDECK_INSTANCE_ID", "me")
	if err := CheckOwnRow("personal", nil); err == nil {
		t.Error("an empty answer of the caller's own profile was taken")
	}
	if err := CheckOwnRow("work", nil); err != nil {
		t.Errorf("another profile: %v", err)
	}
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	if err := CheckOwnRow("personal", nil); err != nil {
		t.Errorf("outside a session: %v", err)
	}
}

func TestLiveReadsAnErrorAgain(t *testing.T) {
	old := ErrorRereadWait
	ErrorRereadWait = 0
	t.Cleanup(func() { ErrorRereadWait = old })
	row := func(status string) string {
		return `[{"id":"s1","status":"` + status + `","status_source":"live"}]`
	}
	for name, c := range map[string]struct {
		lists  []string
		reread bool
		live   bool
		reads  string
	}{
		"error once then running":  {[]string{row("error"), row("running")}, true, true, "2"},
		"error every time":         {[]string{row("error")}, true, false, "4"},
		"stopped is believed":      {[]string{row("stopped"), row("running")}, true, false, "1"},
		"a failed reading is none": {[]string{row("error"), "nonsense", row("idle")}, true, true, "3"},
		"watch never rereads":      {[]string{row("error"), row("running")}, false, false, "1"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := fakeListDeck(t, "[]", c.lists...)
			d := &Deck{Profiles: map[string]DeckProfile{}, Reread: c.reread}
			live, err := d.Live(DeckSession{ID: "s1", Profile: "personal"})
			if err != nil || live != c.live {
				t.Fatalf("live = %v, %v, want %v", live, err, c.live)
			}
			if got := strings.TrimSpace(testkit.Read(t, filepath.Join(dir, "n"))); got != c.reads {
				t.Errorf("reads = %s, want %s", got, c.reads)
			}
		})
	}
}
