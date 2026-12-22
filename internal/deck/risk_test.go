package deck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func noRereadWait(t *testing.T) {
	old := ErrorRereadWait
	ErrorRereadWait = 0
	t.Cleanup(func() { ErrorRereadWait = old })
}

func TestSettleErrorKeepsACachedError(t *testing.T) {
	noRereadWait(t)
	got := SettleError(DeckRow{Status: "error", StatusSource: "live"}, func() (DeckRow, error) {
		return DeckRow{Status: "error", StatusSource: "cached"}, nil
	})
	if !got.LiveError() {
		t.Errorf("a cached error replaced the live one: %+v", got)
	}
}

// horde watch never waits: ErrorStands says whether an error is to be believed, and hears every live status.
func TestLiveAsksErrorStands(t *testing.T) {
	for name, c := range map[string]struct {
		status       string
		stands, live bool
	}{"first error": {"error", false, true}, "standing error": {"error", true, false}, "running": {"running", true, true}} {
		t.Run(name, func(t *testing.T) {
			fakeListDeck(t, "[]", `[{"id":"s1","status":"`+c.status+`","status_source":"live"}]`)
			told := []bool{}
			d := &Deck{Profiles: map[string]DeckProfile{}, ErrorStands: func(_ string, isError bool) bool {
				told = append(told, isError)
				return c.stands
			}}
			live, err := d.Live(DeckSession{ID: "s1", Profile: "personal"})
			if err != nil || live != c.live || len(told) != 1 || told[0] != (c.status == "error") {
				t.Errorf("live = %v, %v, told %v", live, err, told)
			}
		})
	}
}

// Another session's first error, seen in the listing that ended the first one's rereads, gets rereads of its own.
func TestLiveRereadsASecondSession(t *testing.T) {
	noRereadWait(t)
	rows := func(s1, s2 string) string {
		return `[{"id":"s1","status":"` + s1 + `","status_source":"live"},{"id":"s2","status":"` + s2 + `","status_source":"live"}]`
	}
	for name, last := range map[string]string{"first recovers on the last read": "idle", "first stays in error": "error"} {
		t.Run(name, func(t *testing.T) {
			bad := rows("error", "running")
			fakeListDeck(t, "[]", bad, bad, bad, rows(last, "error"), rows(last, "running"))
			d := &Deck{Profiles: map[string]DeckProfile{}, Reread: true}
			if _, err := d.Live(DeckSession{ID: "s1", Profile: "personal"}); err != nil {
				t.Fatal(err)
			}
			if live, err := d.Live(DeckSession{ID: "s2", Profile: "personal"}); err != nil || !live {
				t.Errorf("s2 live = %v, %v", live, err)
			}
		})
	}
}

// The sessions a spent reread found in error still skip new ones after another session rereads and recovers.
func TestLiveKeepsStoodAcrossAReread(t *testing.T) {
	noRereadWait(t)
	rows := func(b string) string {
		return `[{"id":"a","status":"error","status_source":"live"},{"id":"b","status":"` + b + `","status_source":"live"},{"id":"c","status":"error","status_source":"live"}]`
	}
	dir := fakeListDeck(t, "[]", rows("running"), rows("running"), rows("running"), rows("error"), rows("running"))
	d := &Deck{Profiles: map[string]DeckProfile{}, Reread: true}
	for _, id := range []string{"a", "b", "c"} {
		if live, err := d.Live(DeckSession{ID: id, Profile: "personal"}); err != nil || live != (id == "b") {
			t.Errorf("%s live = %v, %v", id, live, err)
		}
	}
	read, err := os.ReadFile(filepath.Join(dir, "n"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.TrimSpace(string(read)); n != "5" {
		t.Errorf("%s listings, want 5: c waited again", n)
	}
}

// A session that recovered during another one's reread is no longer spent: its next error gets rereads of its own.
func TestLiveForgetsStoodOnRecovery(t *testing.T) {
	noRereadWait(t)
	rows := func(b, c string) string {
		return `[{"id":"a","status":"error","status_source":"live"},{"id":"b","status":"` + b + `","status_source":"live"},{"id":"c","status":"` + c + `","status_source":"live"}]`
	}
	ok := rows("running", "error")
	fakeListDeck(t, "[]", ok, ok, ok, rows("error", "error"), rows("error", "running"), ok, rows("running", "running"))
	d := &Deck{Profiles: map[string]DeckProfile{}, Reread: true}
	for _, id := range []string{"a", "b", "c"} {
		if live, err := d.Live(DeckSession{ID: id, Profile: "personal"}); err != nil || live != (id != "a") {
			t.Errorf("%s live = %v, %v", id, live, err)
		}
	}
}
