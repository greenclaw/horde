package watch

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// errorSeen records that earlier ticks already read these sessions in error, so the next tick believes it.
func (r *deckRig) errorSeen(ids ...string) {
	r.t.Helper()
	path := filepath.Join(r.home, "watch.json")
	s, err := loadWatchState(path)
	if err != nil {
		r.t.Fatal(err)
	}
	if s.ErrorSeen == nil {
		s.ErrorSeen = map[string]errorSeen{}
	}
	for _, id := range ids {
		s.ErrorSeen[id] = errorSeen{First: time.Now().Add(-10 * time.Minute), Last: time.Now().Add(-5 * time.Minute)}
	}
	if err := saveWatchState(path, s); err != nil {
		r.t.Fatal(err)
	}
}

func TestErrorStandsFromTheSecondTick(t *testing.T) {
	var s watchState
	start := time.Now()
	tick := func(after time.Duration, isError bool) bool {
		f := s.errorStands(start.Add(after))
		first := f("s1", isError)
		if again := f("s1", isError); again != first {
			t.Errorf("after %s: the same tick answers %v then %v", after, first, again)
		}
		return first
	}
	for i, c := range []struct {
		after           time.Duration
		isError, stands bool
	}{
		{0, true, false},
		{time.Second, true, false}, // another repository's tick right after is the same reading
		{5 * time.Minute, true, true},
		{10 * time.Minute, false, false},
		{15 * time.Minute, true, false},
		{2 * time.Hour, true, false}, // nobody read it in between
	} {
		if got := tick(c.after, c.isError); got != c.stands {
			t.Errorf("step %d: stands = %v, want %v", i, got, c.stands)
		}
	}
}

func TestWatchKeepsAClaimOnOneErrorReading(t *testing.T) {
	old := errorConfirmAfter
	errorConfirmAfter = 0
	t.Cleanup(func() { errorConfirmAfter = old })
	r := newDeckRig(t)
	r.sessions(fakeSession{"me", "personal", r.main, "running"}, fakeSession{"holder", "personal", r.main, "error"})
	id := r.note("a")
	t.Setenv("AGENTDECK_INSTANCE_ID", "holder")
	r.take(0, "took "+id, id)
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	if out := r.tick(); r.sends() != 0 {
		t.Fatalf("re-offered on one reading of error:\n%s", out)
	}
	if out := r.tick(); r.sends() == 0 {
		t.Errorf("not offered once the error stood:\n%s", out)
	}
}

func TestWatchLoadProfileGuardsTheOwnRow(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"me", "personal", r.main, "running"})
	wd, err := readWatchDeck()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTDECK_INSTANCE_ID", "me")
	// the profile's own listing comes back without the caller
	r.sessions(fakeSession{"me", "personal", r.main, "running"}, fakeSession{"x", "work", r.main, "running"})
	testkit.Write(t, filepath.Join(r.fake, "profile.personal.json"), "[]")
	if p := wd.loadProfile("personal"); p.err == nil {
		t.Error("an empty listing of the caller's own profile was taken")
	}
}
