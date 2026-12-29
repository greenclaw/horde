package watch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/greenclaw/horde/internal/repo"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/feedback"
	"github.com/greenclaw/horde/internal/hooks"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// deckRig is a repository with a lead worktree, a scratch data dir and a fake agent-deck and tmux first on PATH.
type deckRig struct {
	t               *testing.T
	main, wt        string
	home, fake, bin string
	seenMail        map[string]map[string]mail.Letter // sessionID -> letterID -> snapshot of rung letter
}

type fakeSession struct{ id, profile, path, status string }

func newDeckRig(t *testing.T) *deckRig {
	t.Helper()
	mainDir, wt := testkit.Repo(t)
	r := &deckRig{t: t, main: mainDir, wt: wt, home: testkit.FbHome(t), fake: t.TempDir(), bin: t.TempDir()}
	script := `#!/bin/sh
p=NOP
if [ "$1" = -p ]; then p=$2; shift 2; fi
echo "$p ${AGENTDECK_PROFILE:+ENV=$AGENTDECK_PROFILE }$*" >> "$FAKE/log"
case "$1 $2" in
"profile list") echo '{"default_profile":"default","profiles":[{"name":"default"},{"name":"personal"},{"name":"work"}]}' ;;
"list --json") if [ "$3" = -all ]; then ` + testkit.CatWithSelf(`"$FAKE/all.json"`) + `; else cat "$FAKE/profile.$p.json"; fi ;;
"session send") for to; do :; done # the session is the last argument
  [ ! -e "$FAKE/fail.$to" ] || { cat >/dev/null; echo "target not running" >&2; exit 1; }
  cat >> "$FAKE/sent.$to"; printf '{"send_id":"s-%s-%s","state":"queued"}\n' "$to" "$(grep -c ' session send ' "$FAKE/log")" ;;
"session send-status") who=${3#s-}; who=${who%-*}
  case "$(cat "$FAKE/status.$who" 2>/dev/null)" in
  "") echo '{"state":"landed"}' ;;
  unknown) echo '{"success":false,"error":"unknown send id"}'; exit 2 ;;
  broken) echo "database is locked" >&2; exit 1 ;;
  *) cat "$FAKE/status.$who" ;;
  esac ;;
esac
`
	tmux := `#!/bin/sh
[ -z "$TMUX" ] || { echo "inherited TMUX" >&2; exit 1; }
[ ! -e "$FAKE/tmux.broken" ] || { echo "protocol version mismatch" >&2; exit 1; }
name=${4#=}
[ -e "$FAKE/alive.$name" ] || { echo "can't find session: $name" >&2; exit 1; }
`
	for name, text := range map[string]string{"agent-deck": script, "tmux": tmux} {
		path := filepath.Join(r.bin, name)
		testkit.Executable(t, path, text)
	}
	t.Setenv("TMUX", "/elsewhere,1,0")
	t.Setenv("PATH", r.bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE", r.fake)
	t.Setenv("AGENTDECK_INSTANCE_ID", "me")
	t.Setenv("AGENTDECK_PROFILE", "personal")
	r.sessions()
	return r
}

// sessions writes both listings: `list --json -all` names the profile and gives no status, a profile's list gives it.
// A status "x@cached" or "x@stale" sets status_source; without a suffix the status is live. The tmux session of id
// is ad_id; it exists after r.alive(id).
func (r *deckRig) sessions(s ...fakeSession) {
	r.t.Helper()
	all := []map[string]string{}
	profiles := map[string][]map[string]string{}
	for _, x := range s {
		all = append(all, map[string]string{"id": x.id, "title": x.id, "path": x.path, "profile": x.profile})
		status, source, found := strings.Cut(x.status, "@")
		if !found {
			source = "live"
		}
		profiles[x.profile] = append(profiles[x.profile], map[string]string{
			"id": x.id, "path": x.path, "status": status, "status_source": source, "tmux_session": "ad_" + x.id})
	}
	put := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			r.t.Fatal(err)
		}
		testkit.Write(r.t, filepath.Join(r.fake, name), string(b))
	}
	put("all.json", all)
	for p, rows := range profiles {
		put("profile."+p+".json", rows)
	}
}

// taskTree adds a worktree on branch; with a task id it also creates the task directory.
func (r *deckRig) taskTree(branch, task string) string {
	r.t.Helper()
	dir := filepath.Join(filepath.Dir(r.main), strings.ReplaceAll(branch, "/", "-"))
	testkit.Git(r.t, r.main, "worktree", "add", "-q", dir, "-b", branch)
	if task != "" {
		if err := os.MkdirAll(filepath.Join(r.main, ".horde", "tasks", task), 0o755); err != nil {
			r.t.Fatal(err)
		}
	}
	return dir
}

// note records a feedback note and returns its event id.
func (r *deckRig) note(text string) string {
	r.t.Helper()
	if err := feedback.RecordFeedback(feedback.FeedbackRow{Kind: "note", Repo: r.main, Text: text}); err != nil {
		r.t.Fatal(err)
	}
	rows := testkit.FbRows[feedback.FeedbackRow](r.t, r.home)
	return feedback.FeedbackID(rows[len(rows)-1])
}

// tick runs one watch tick, which must exit 0, and returns its output.
// Before running, simulates mailbox delivery for untaken letters whose fake status.<session> is empty or landed.
func (r *deckRig) tick() string {
	r.t.Helper()
	r.captureMailTexts()
	r.simulateMailReads()
	code, out := horde(r.t, "watch", "--repo", r.main)
	if code != 0 {
		r.t.Fatalf("watch exit %d: %s", code, out)
	}
	r.captureMailTexts()
	r.profiled()
	return out
}

func (r *deckRig) captureMailTexts() {
	r.t.Helper()
	root := filepath.Join(r.home, "mail")
	dirs, err := os.ReadDir(root)
	if err != nil {
		r.seenMail = nil
		return
	}
	if r.seenMail == nil {
		r.seenMail = map[string]map[string]mail.Letter{}
	}
	liveSessions := map[string]bool{}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		sid := d.Name()
		liveSessions[sid] = true
		sd := filepath.Join(root, sid)
		files, _ := os.ReadDir(sd)
		liveLetters := map[string]bool{}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(sd, f.Name()))
			if err != nil {
				continue
			}
			var l mail.Letter
			if json.Unmarshal(b, &l) != nil || len(l.Rung) == 0 {
				continue
			}
			liveLetters[l.ID] = true
			if l.Text == "" {
				continue
			}
			if r.seenMail[sid] == nil {
				r.seenMail[sid] = map[string]mail.Letter{}
			}
			r.seenMail[sid][l.ID] = l
		}
		for id := range r.seenMail[sid] {
			if !liveLetters[id] {
				delete(r.seenMail[sid], id)
			}
		}
	}
	for sid := range r.seenMail {
		if !liveSessions[sid] {
			delete(r.seenMail, sid)
		}
	}
}

func (r *deckRig) simulateMailReads() {
	r.t.Helper()
	root := filepath.Join(r.home, "mail")
	dirs, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		stBytes, _ := os.ReadFile(filepath.Join(r.fake, "status."+d.Name()))
		st := strings.TrimSpace(string(stBytes))
		if st != "" && !strings.Contains(st, `"landed"`) {
			continue
		}
		sd := filepath.Join(root, d.Name())
		files, _ := os.ReadDir(sd)
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			p := filepath.Join(sd, f.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			var l mail.Letter
			if json.Unmarshal(b, &l) != nil || l.Taken != "" || len(l.Rung) == 0 || l.Rung[len(l.Rung)-1].State == "failed" || l.Rung[len(l.Rung)-1].State == "uncertain" {
				continue
			}
			l.Taken = time.Now().UTC().Format(time.RFC3339)
			out, err := json.MarshalIndent(l, "", "  ")
			if err == nil {
				_ = os.WriteFile(p, append(out, '\n'), 0o600)
			}
		}
	}
}

// profiled fails the test for an agent-deck call that named no profile or ran with AGENTDECK_PROFILE set; profile list,
// the call that checks profile names, is the one call without -p.
func (r *deckRig) profiled() {
	r.t.Helper()
	b, _ := os.ReadFile(filepath.Join(r.fake, "log"))
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.Contains(line, " ENV=") || strings.HasPrefix(line, "NOP ") && line != "NOP profile list --json" {
			r.t.Errorf("agent-deck call without -p or with AGENTDECK_PROFILE: %q", line)
		}
	}
}

func (r *deckRig) sent(id string) string {
	r.captureMailTexts()
	if m := r.seenMail[id]; len(m) > 0 {
		ls := make([]mail.Letter, 0, len(m))
		for _, l := range m {
			ls = append(ls, l)
		}
		slices.SortFunc(ls, func(a, b mail.Letter) int {
			if a.Created != b.Created {
				return strings.Compare(a.Created, b.Created)
			}
			return strings.Compare(a.ID, b.ID)
		})
		var b strings.Builder
		for _, l := range ls {
			for _, rg := range l.Rung {
				if rg.SendID != "" || rg.By == "socket" {
					b.WriteString(l.Text)
				}
			}
		}
		return b.String()
	}
	if txt := testkit.ReadMailTexts(r.t, r.home, id); txt != "" {
		return txt
	}
	b, _ := os.ReadFile(filepath.Join(r.fake, "sent."+id))
	return string(b)
}

func (r *deckRig) sends() int {
	b, _ := os.ReadFile(filepath.Join(r.fake, "log"))
	return strings.Count(string(b), " session send ")
}

func (r *deckRig) alive(id string) { testkit.Write(r.t, filepath.Join(r.fake, "alive.ad_"+id), "") }

// status sets what send-status answers for the sends to id.
func (r *deckRig) status(id, answer string) {
	testkit.Write(r.t, filepath.Join(r.fake, "status."+id), answer)
}

func (r *deckRig) state() watchState {
	r.t.Helper()
	var s watchState
	if err := json.Unmarshal([]byte(testkit.Read(r.t, filepath.Join(r.home, "watch.json"))), &s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *deckRig) offered() map[string]map[string]*watchOffer { return r.state().Offers }

// to is what the state remembers about event id for one recipient; zero when nothing.
func (r *deckRig) to(id, session string) watchOffer {
	r.t.Helper()
	if o := r.offered()[id][session]; o != nil {
		return *o
	}
	return watchOffer{}
}

// received counts the messages the fake took for session that list id.
func (r *deckRig) received(session, id string) int {
	return strings.Count(r.sent(session), "\n"+id+"  ")
}

// age moves everything the state remembers d further into the past.
func (r *deckRig) age(d time.Duration) {
	r.t.Helper()
	s := r.state()
	back := func(at time.Time) time.Time {
		if at.IsZero() {
			return at
		}
		return at.Add(-d)
	}
	for _, leads := range s.Offers {
		for _, o := range leads {
			o.Offered = back(o.Offered)
		}
	}
	for _, leads := range s.Offers {
		for _, o := range leads {
			o.BlockedSince = back(o.BlockedSince)
		}
	}
	for i := range s.Sends {
		s.Sends[i].At = back(s.Sends[i].At)
	}
	for main, at := range s.OwnerChecked {
		s.OwnerChecked[main] = back(at)
	}
	b, err := json.Marshal(s)
	if err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(r.home, "watch.json"), string(b))
}

// claimed writes a claim file by hand.
func (r *deckRig) claimed(id, session string, lease time.Duration, done bool) {
	r.t.Helper()
	c := takeClaim{ID: id, Session: session, Profile: "personal", At: time.Now(), LeaseUntil: time.Now().Add(lease)}
	if done {
		now := time.Now()
		c.DoneAt = &now
	}
	b, err := json.Marshal(c)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.home, "claims"), 0o700); err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(r.home, "claims", id+".json"), string(b))
}

func TestWatchOneMessagePerLiveLead(t *testing.T) {
	r := newDeckRig(t)
	noDir := r.taskTree("feature/task/NODIR", "")
	e1 := r.taskTree("feature/task/E1", "E1")
	e2 := r.taskTree("task/E2", "E2")
	sub := filepath.Join(r.main, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	r.sessions(
		fakeSession{"lead-main", "personal", r.main, "waiting"},
		fakeSession{"lead-wt", "default", r.wt, "running"},
		fakeSession{"lead-idle", "default", r.wt, "idle"},
		fakeSession{"lead-nodir", "personal", noDir, "running"},
		fakeSession{"exec-1", "personal", e1, "running"},
		fakeSession{"exec-2", "default", e2, "waiting"},
		fakeSession{"stopped", "personal", r.main, "stopped"},
		fakeSession{"errored", "default", r.main, "error"},
		fakeSession{"elsewhere", "personal", t.TempDir(), "running"},
		fakeSession{"subdir", "personal", sub, "running"},
	)
	r.errorSeen("errored")
	one, two := r.note("first note"), r.note("second note")
	if err := feedback.RecordFeedback(feedback.FeedbackRow{Kind: "stop-refused", Repo: r.main, Text: "refusal text"}); err != nil {
		t.Fatal(err)
	}
	out := r.tick()
	if r.sends() != 4 {
		t.Fatalf("%d sends:\n%s", r.sends(), out)
	}
	for _, id := range []string{"lead-main", "lead-wt", "lead-idle", "lead-nodir"} {
		msg := r.sent(id)
		lines := strings.Split(strings.TrimRight(msg, "\n"), "\n")
		want := []string{
			"[horde watch] automatic notice, not from the owner: 2 new or unclaimed",
			one + "  main  first note",
			two + "  main  second note",
			"Read: horde feedback show <id> | take one: horde take <id> (waiting for the owner: horde take --hold <id>) | finished: horde take --done <id>",
		}
		if strings.Join(lines, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s got:\n%s", id, msg)
		}
		if !strings.Contains(out, "queued 2 event(s) for "+id) || !strings.Contains(out, "send_id hm-") {
			t.Errorf("no send line for %s:\n%s", id, out)
		}
	}
	log := testkit.Read(t, filepath.Join(r.fake, "log"))
	for _, want := range []string{"personal session send --queue --json --message-file - lead-main", "default session send --queue --json --message-file - lead-wt"} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %q:\n%s", want, log)
		}
	}
	if !strings.Contains(out, "offered 2 event(s): 4 of 4 send(s) queued") {
		t.Errorf("no summary:\n%s", out)
	}
	if o := r.offered(); len(o) != 2 || len(o[one]) != 4 || r.to(two, "lead-wt").Offered.IsZero() {
		t.Errorf("offered: %v", o)
	}
}

func TestWatchSecondTickWithin2hSendsNothing(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	r.note("x")
	r.tick()
	r.tick()
	r.age(time.Hour + 59*time.Minute)
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("%d sends", r.sends())
	}
	r.age(reofferAfter + time.Minute) // unclaimed for more than 2h: offered again
	r.tick()
	if r.sends() != 2 {
		t.Fatalf("%d sends", r.sends())
	}
}

func TestWatchRefusedSendIsRetriedOnlyToThatLead(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"a", "personal", r.main, "waiting"}, fakeSession{"b", "personal", r.wt, "waiting"})
	id := r.note("x")
	fail := filepath.Join(r.fake, "fail.a")
	testkit.Write(t, fail, "")
	out := r.tick()
	if o := r.to(id, "a"); !o.Offered.IsZero() || o.Failed != 1 || !strings.Contains(out, "target not running") || !strings.Contains(out, "exit status 1") {
		t.Fatalf("%+v:\n%s", o, out)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.tick()
	if r.sends() != 3 || r.received("a", id) != 1 || r.received("b", id) != 1 {
		t.Fatalf("%d sends, a %d, b %d", r.sends(), r.received("a", id), r.received("b", id))
	}
}

// A send that exits 0 is a success even when a process it left behind keeps the output open.
func TestWatchSendWithALingeringChildSucceeds(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	id := r.note("x")
	path := filepath.Join(r.bin, "agent-deck")
	const last = `log")" ;;`
	script := testkit.Read(t, path)
	if !strings.Contains(script, last) {
		t.Fatal("the fake changed")
	}
	testkit.Executable(t, path, strings.Replace(script, last, `log")"; sleep 7 & ;;`, 1))
	r.tick()
	if r.to(id, "lead").Offered.IsZero() || len(r.state().Sends) != 1 || r.state().Sends[0].SendID == "" {
		t.Fatalf("the send was counted as failed: %+v", r.state())
	}
}

func TestWatchClaimedAndDoneEventsAreNotReoffered(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	taken, finished, free := r.note("taken"), r.note("finished"), r.note("free")
	r.tick()
	r.tick() // tick 1's letter is read and recorded landed before ageing 3h
	before := map[string]bool{}
	for _, f := range r.mailFiles("lead") {
		before[f] = true
	}
	r.claimed(taken, "lead", time.Hour, false)
	r.claimed(finished, "gone", -time.Hour, true) // done stays done, whatever became of its holder
	r.age(3 * time.Hour)
	if err := os.Remove(filepath.Join(r.fake, "sent.lead")); err != nil {
		t.Fatal(err)
	}
	r.tick()
	var msg string
	for _, f := range r.mailFiles("lead") {
		if !before[f] {
			var l mail.Letter
			if err := json.Unmarshal([]byte(testkit.Read(t, f)), &l); err != nil {
				t.Fatal(err)
			}
			msg += l.Text
		}
	}
	if !strings.Contains(msg, "owner: 1 new") || !strings.Contains(msg, free) || strings.Contains(msg, taken) || strings.Contains(msg, finished) {
		t.Fatalf("%s", msg)
	}
}

func (r *deckRig) mailFiles(id string) []string {
	entries, err := os.ReadDir(filepath.Join(r.home, "mail", id))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			out = append(out, filepath.Join(r.home, "mail", id, e.Name()))
		}
	}
	return out
}

func TestWatchLostClaimIsReofferedAfter2h(t *testing.T) {
	for name, c := range map[string]struct {
		holder fakeSession // zero: agent-deck has no row for the holder
		lease  time.Duration
		want   int // sends after the offer is 3h old
	}{
		"holder gone":     {lease: time.Hour, want: 2},
		"holder stopped":  {holder: fakeSession{"h", "default", "/elsewhere", "stopped"}, lease: time.Hour, want: 2},
		"holder error":    {holder: fakeSession{"h", "default", "/elsewhere", "error"}, lease: time.Hour, want: 2},
		"lease expired":   {holder: fakeSession{"h", "default", "/elsewhere", "running"}, lease: -time.Minute, want: 2},
		"holder live":     {holder: fakeSession{"h", "default", "/elsewhere", "running"}, lease: time.Hour, want: 1},
		"held for a week": {holder: fakeSession{"h", "default", "/elsewhere", "running"}, lease: 7 * 24 * time.Hour, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeckRig(t)
			s := []fakeSession{{"lead", "personal", r.main, "waiting"}}
			if c.holder.id != "" {
				s = append(s, c.holder)
			}
			r.sessions(s...)
			id := r.note("x")
			r.tick()
			r.claimed(id, "h", c.lease, false)
			r.age(time.Hour)
			r.tick()
			if r.sends() != 1 {
				t.Fatalf("within 2h: %d sends", r.sends())
			}
			r.age(3 * time.Hour)
			r.errorSeen("h") // read only when it is in error
			r.tick()
			if r.sends() != c.want {
				t.Fatalf("after 2h: %d sends, want %d", r.sends(), c.want)
			}
		})
	}
}

func TestWatchUnreadableHolderProfileIsNotDead(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"}, fakeSession{"h", "default", "/elsewhere", "running"})
	id := r.note("x")
	r.tick()
	r.claimed(id, "h", time.Hour, false)
	r.age(3 * time.Hour)
	if err := os.Remove(filepath.Join(r.fake, "profile.default.json")); err != nil {
		t.Fatal(err)
	}
	out := r.tick()
	if r.sends() != 1 || !strings.Contains(out, "profile default") {
		t.Fatalf("%d sends:\n%s", r.sends(), out)
	}
}

func TestWatchNoRecipientMarksNothing(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"exec", "personal", r.taskTree("feature/task/E1", "E1"), "running"})
	r.note("x")
	r.tick()
	if r.sends() != 0 || len(r.offered()) != 0 {
		t.Fatalf("%d sends, offered %v", r.sends(), r.offered())
	}
}

// A state that cannot be read is not "nothing offered": the tick sends nothing and counts every current note as seen.
func TestWatchBadStateSendsNothingAndSeeds(t *testing.T) {
	for name, content := range map[string]string{
		"not json": "{not json", "empty": "", "null": "null", "another shape": `{"offered":{}}`,
		"wrong type": `{"offers":{"fb-x":5}}`, "unreadable": "",
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeckRig(t)
			r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
			old := r.note("old")
			state := filepath.Join(r.home, "watch.json")
			testkit.Write(t, state, content)
			if name == "unreadable" {
				if err := os.Chmod(state, 0); err != nil {
					t.Fatal(err)
				}
			}
			out := r.tick()
			if r.sends() != 0 || !strings.Contains(out, "nothing sent") || !slices.Equal(r.state().Seeded, []string{old}) {
				t.Fatalf("%d sends, %+v:\n%s", r.sends(), r.state(), out)
			}
			fresh := r.note("fresh")
			r.tick()
			if r.sends() != 1 || r.received("lead", fresh) != 1 || r.received("lead", old) != 0 {
				t.Fatalf("%d sends: %s", r.sends(), r.sent("lead"))
			}
		})
	}
}

func TestWatchMessageCleansAndCutsText(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	id := r.note("a\x1b[31m\nb\tc\x03\u200b\u202e\ufeff\U000e0041\u00a0d " + strings.Repeat("я", 3000))
	r.tick()
	line := strings.Split(r.sent("lead"), "\n")[1]
	text, ok := strings.CutPrefix(line, id+"  main  ")
	hidden := strings.IndexFunc(text, func(c rune) bool { return !unicode.IsPrint(c) })
	if !ok || !strings.HasPrefix(text, "a[31m b c d я") || len([]rune(text)) != 100 || hidden >= 0 {
		t.Fatalf("%q", line)
	}
}

func TestWatchErrorsExitZeroAndBadFlagsExit64(t *testing.T) {
	r := newDeckRig(t)
	r.note("x")
	if err := os.Remove(filepath.Join(r.fake, "all.json")); err != nil {
		t.Fatal(err)
	}
	if out := r.tick(); !strings.Contains(out, "agent-deck -p default list --json -all") {
		t.Errorf("%q", out)
	}
	if code, out := horde(t, "watch", "--repo", t.TempDir()); code != 0 || !strings.Contains(out, "git") {
		t.Errorf("not a repository: %d %q", code, out)
	}
	for _, args := range [][]string{{"watch"}, {"watch", "--bogus"}, {"watch", "--repo", r.main, "extra"}, {"watch", "--plist"},
		{"watch", "--seed", "--repo", r.main}, {"watch", "--seed", "--plist"}} {
		if code, out := horde(t, args...); code != 64 || !strings.Contains(out, "usage: horde watch") {
			t.Errorf("%v: %d %q", args, code, out)
		}
	}
}

func TestWatchPlist(t *testing.T) {
	r := newDeckRig(t)
	home := filepath.Join(t.TempDir(), "a&b")
	t.Setenv("HORDE_HOME", home)
	code, out := horde(t, "watch", "--plist", "--repo", r.wt) // a worktree names its main checkout
	if code != 0 {
		t.Fatal(code, out)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	escaped := strings.ReplaceAll(home, "&", "&amp;")
	for _, want := range []string{
		"<key>Label</key><string>com.horde.watch</string>",
		"<key>StartInterval</key><integer>300</integer>",
		fmt.Sprintf("<array><string>%s</string><string>watch</string><string>--repo</string><string>%s</string></array>", exe, r.main),
		"<key>PATH</key><string>" + r.bin + ":" + filepath.Dir(exe) + ":",
		"<key>HORDE_HOME</key><string>" + escaped + "</string>",
		"<key>StandardOutPath</key><string>" + escaped + "/watch.log</string>",
		"<key>StandardErrorPath</key><string>" + escaped + "/watch.log</string>",
		"/usr/bin",
		"<key>AbandonProcessGroup</key><true/>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if fi, err := os.Stat(home); err != nil || !fi.IsDir() {
		t.Errorf("launchd needs the log directory: %v", err)
	}
	if runtime.GOOS == "darwin" {
		file := filepath.Join(t.TempDir(), "w.plist")
		testkit.Write(t, file, out)
		if o, err := exec.Command("/usr/bin/plutil", "-lint", file).CombinedOutput(); err != nil {
			t.Errorf("plutil: %v: %s", err, o)
		}
	}
	t.Setenv("PATH", t.TempDir())
	if code, out := horde(t, "watch", "--plist", "--repo", r.main); code != 1 {
		t.Errorf("without agent-deck or git on PATH: %d %q", code, out)
	}
}

func TestWatchUnwritableStateSendsNothing(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	r.tick() // creates the lock files
	r.note("x")
	if err := os.Chmod(r.home, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(r.home, 0o700)
	for range 2 {
		if out := r.tick(); r.sends() != 0 || !strings.Contains(out, "state not writable, nothing sent") {
			t.Fatalf("%d sends: %s", r.sends(), out)
		}
	}
	if err := os.Chmod(r.home, 0o700); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("%d sends", r.sends())
	}
}

func TestWatchForgetsDoneAndVanishedIDs(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	gone := r.note("gone")
	kept := r.note("kept")
	done := r.note("done")
	r.tick()
	r.claimed(done, "lead", time.Hour, true)
	path := filepath.Join(r.home, "feedback.jsonl")
	var rest []string
	for _, line := range strings.SplitAfter(testkit.Read(t, path), "\n") {
		if !strings.Contains(line, `"text":"gone"`) {
			rest = append(rest, line)
		}
	}
	testkit.Write(t, path, strings.Join(rest, ""))
	r.tick()
	if o := r.offered(); len(o) != 1 || r.to(kept, "lead").Offered.IsZero() || o[gone] != nil {
		t.Fatalf("%+v", o)
	}
}

func TestWatchClaimedBeforeTheFirstOfferIsNotSent(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"}, fakeSession{"h", "default", "/elsewhere", "running"})
	id := r.note("x")
	r.claimed(id, "h", time.Hour, false)
	r.tick()
	if r.sends() != 0 || len(r.offered()) != 0 {
		t.Fatalf("%d sends, %+v", r.sends(), r.offered())
	}
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("holder gone: %d sends", r.sends())
	}
}

// A live status is agent-deck's word; a cached or stale one is checked against tmux.
func TestWatchRecipientLiveness(t *testing.T) {
	for _, c := range []struct {
		status string
		tmux   bool
		want   int
	}{
		{"error@cached", true, 1},
		{"stopped@cached", true, 1},
		{"error@stale", true, 1},
		{"running@cached", false, 0},
		{"waiting@stale", false, 0},
		{"error@cached", false, 0},
		{"error@live", true, 0},
		{"waiting@live", false, 1},
	} {
		r := newDeckRig(t)
		r.sessions(fakeSession{"lead", "default", r.main, c.status})
		if c.tmux {
			r.alive("lead")
		}
		r.note("x")
		r.errorSeen("lead")
		out := r.tick()
		if r.sends() != c.want {
			t.Errorf("%s, tmux %v: %d sends:\n%s", c.status, c.tmux, r.sends(), out)
		}
	}
}

// twoLeads: a's delivery answers as given, b's is always landed.
func twoLeads(t *testing.T, answerA string) (*deckRig, string) {
	t.Helper()
	r := newDeckRig(t)
	r.sessions(fakeSession{"a", "default", r.main, "waiting"}, fakeSession{"b", "personal", r.wt, "waiting"})
	id := r.note("x")
	r.status("a", answerA)
	return r, id
}

func TestWatchFailedDeliveryIsResentOnlyToThatLead(t *testing.T) {
	r, id := twoLeads(t, `{"state":"failed","reason":"composer_blocked"}`)
	r.tick()
	out := r.tick() // no ageing: a send that did not arrive is due at once
	if r.received("a", id) != 2 || r.received("b", id) != 1 || !strings.Contains(out, "delivery: 1 delivered, 1 failed, 0 uncertain, 0 unproven, 0 pending of 2 queued send(s)") {
		t.Fatalf("a %d, b %d:\n%s", r.received("a", id), r.received("b", id), out)
	}
	r.status("a", "")
	r.tick()
	r.tick()
	if r.received("a", id) != 2 || r.received("b", id) != 1 {
		t.Fatalf("after delivery: a %d, b %d", r.received("a", id), r.received("b", id))
	}
	if log := testkit.Read(t, filepath.Join(r.fake, "log")); !strings.Contains(log, "default session send-status s-a-") {
		t.Errorf("not asked in the recipient's profile:\n%s", log)
	}
}

func TestWatchFailedAttemptsStopAtThree(t *testing.T) {
	for _, how := range []string{"refused at once", "failed later"} {
		t.Run(how, func(t *testing.T) {
			r, id := twoLeads(t, "")
			if how == "failed later" {
				r.status("a", `{"state":"failed"}`)
			} else {
				testkit.Write(t, filepath.Join(r.fake, "fail.a"), "")
			}
			var out strings.Builder
			for range 6 {
				out.WriteString(r.tick())
			}
			r.age(3 * time.Hour) // the 2h re-offer does not revive it either
			out.WriteString(r.tick())
			attempts := strings.Count(testkit.Read(t, filepath.Join(r.fake, "log")), "--message-file - a\n")
			if attempts != 3 || r.to(id, "a").Failed != 3 {
				t.Fatalf("%d attempts, %+v:\n%s", attempts, r.to(id, "a"), out.String())
			}
			if n := strings.Count(out.String(), id+": giving up on session a after 3 failed attempts"); n != 1 {
				t.Errorf("logged %d times:\n%s", n, out.String())
			}
			if r.received("b", id) != 2 { // the first offer and the 2h one
				t.Errorf("b got it %d times", r.received("b", id))
			}
		})
	}
}

func TestWatchUncertainWaitsForTheDeliveryWindow(t *testing.T) {
	for _, later := range []string{`{"state":"uncertain"}`, ""} {
		r, id := twoLeads(t, `{"state":"uncertain"}`)
		r.tick()
		r.tick()
		r.age(29 * time.Minute)
		out := r.tick()
		if r.sends() != 2 || len(r.state().Sends) != 1 || !strings.Contains(out, "1 pending of 1 queued send(s)") {
			t.Fatalf("inside the window: %d sends, %+v:\n%s", r.sends(), r.state(), out)
		}
		r.status("a", later)
		r.age(2 * time.Minute)
		out = r.tick()
		want, summary := 2, "0 delivered, 0 failed, 1 uncertain"
		if later == "" { // it landed after all: nothing to resend
			want, summary = 1, "1 delivered, 0 failed, 0 uncertain"
		}
		if r.received("a", id) != want || r.received("b", id) != 1 || !strings.Contains(out, summary) || r.to(id, "a").Count != 1 {
			t.Fatalf("%q: a %d, b %d, %+v:\n%s", later, r.received("a", id), r.received("b", id), r.to(id, "a"), out)
		}
	}
}

func TestWatchPendingAndUnreadableDelivery(t *testing.T) {
	for answer, kept := range map[string]bool{
		`{"state":"queued"}`:                   true,
		`{"state":"submitted"}`:                true,
		"broken":                               true,
		`{"state":"submitted","settled":true}`: false,
		"unknown":                              false,
	} {
		t.Run(answer, func(t *testing.T) {
			r := newDeckRig(t)
			r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
			id := r.note("x")
			r.status("lead", answer)
			r.tick()
			out := r.tick()
			if r.sends() != 1 || (len(r.state().Sends) == 1) != kept {
				t.Fatalf("%d sends, state %+v:\n%s", r.sends(), r.state(), out)
			}
			if !kept {
				if r.to(id, "lead").Count != 1 {
					t.Fatalf("an offer that cannot be disproved counts: %+v", r.to(id, "lead"))
				}
				return
			}
			r.age(time.Hour) // still pending, so not sent again either
			r.tick()
			if r.sends() != 1 || len(r.state().Sends) != 1 {
				t.Fatalf("%d sends while pending", r.sends())
			}
			r.age(2 * time.Hour)
			r.tick() // given up and counted; the offer is now old enough to repeat
			if r.to(id, "lead").Count != 1 || r.sends() != 2 {
				t.Fatalf("%d sends, %+v", r.sends(), r.to(id, "lead"))
			}
		})
	}
}

func TestWatchOffersALeadAnEventAtMostThreeTimes(t *testing.T) {
	for _, answer := range []string{"", `{"state":"uncertain"}`} {
		r := newDeckRig(t)
		r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
		id := r.note("x")
		r.status("lead", answer)
		var out strings.Builder
		for range 6 {
			out.WriteString(r.tick())
			r.age(3 * time.Hour)
		}
		if n := strings.Count(out.String(), id+": offered to session lead 3 times"); r.sends() != 3 || n != 1 {
			t.Errorf("%q: %d sends, limit logged %d times:\n%s", answer, r.sends(), n, out.String())
		}
		// the limit is per recipient: a lead that appears later still hears of it
		r.sessions(fakeSession{"lead", "personal", r.main, "waiting"}, fakeSession{"late", "personal", r.wt, "waiting"})
		r.tick()
		if r.received("late", id) != 1 || r.received("lead", id) != 3 {
			t.Errorf("%q: late %d, lead %d", answer, r.received("late", id), r.received("lead", id))
		}
	}
}

func TestWatchSeedSkipsExactlyTheNotesRecordedSoFar(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	old := r.note("old")
	code, out := horde(t, "watch", "--seed")
	if code != 0 || !strings.Contains(out, "seeded: 1 note(s)") || !slices.Equal(r.state().Seeded, []string{old}) {
		t.Fatalf("%d %q %+v", code, out, r.state())
	}
	fresh := r.note("fresh") // the same second as the seed
	r.tick()
	if r.received("lead", fresh) != 1 || r.received("lead", old) != 0 || !slices.Equal(r.state().Seeded, []string{old}) {
		t.Fatalf("%q", r.sent("lead"))
	}
	if _, list := horde(t, "feedback", "list", "--all"); !strings.Contains(list, old) {
		t.Errorf("the old note left the list: %q", list)
	}
}

func TestWatchReminders(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(
		fakeSession{"lead-1", "personal", r.main, "waiting"},
		fakeSession{"lead-2", "default", r.wt, "running"},
	)
	today := time.Now().Format("2006-01-02")
	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	otherRepo := t.TempDir()

	rec := func(due, repoPath, text string) string {
		id, err := recordReminder(reminderRow{Due: due, Repo: repoPath, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	dueToday := rec(today, r.main, "due today for main "+strings.Repeat("x", 120))
	dueEmpty := rec(today, "", "due today anywhere")
	dueTomorrow := rec(tomorrow, r.main, "due tomorrow")
	otherRepoID := rec(today, otherRepo, "due today for other repo")

	// --seed does not touch reminders.
	if code, out := horde(t, "watch", "--seed"); code != 0 {
		t.Fatalf("seed exit %d: %s", code, out)
	}

	out := r.tick()
	if r.sends() != 2 {
		t.Fatalf("want 2 sends, got %d:\n%s", r.sends(), out)
	}
	for _, lead := range []string{"lead-1", "lead-2"} {
		msg := r.sent(lead)
		if strings.Contains(msg, dueTomorrow) || strings.Contains(msg, otherRepoID) {
			t.Fatalf("%s unexpectedly received excluded reminder:\n%s", lead, msg)
		}
		lines := strings.Split(strings.TrimRight(msg, "\n"), "\n")
		want1 := dueToday + "  due " + today + "  main  " + "due today for main " + strings.Repeat("x", 100-len("due today for main "))
		want2 := dueEmpty + "  due " + today + "    due today anywhere"
		if len(lines) != 4 || lines[1] != want1 || lines[2] != want2 {
			t.Fatalf("%s got:\n%s", lead, msg)
		}
	}

	// Second tick within 2h sends nothing.
	r.tick()
	if r.sends() != 2 {
		t.Fatalf("second tick within 2h: %d sends", r.sends())
	}

	// Mark dueToday done and age >2h: dueToday is never offered again, dueEmpty is re-offered.
	r.claimed(dueToday, "lead-1", time.Hour, true)
	r.age(3 * time.Hour)
	r.tick()
	if r.received("lead-1", dueToday) != 1 || r.received("lead-1", dueEmpty) != 2 {
		t.Fatalf("after done: dueToday=%d, dueEmpty=%d", r.received("lead-1", dueToday), r.received("lead-1", dueEmpty))
	}
}

func TestWatchRemindersMultiRepoDoesNotPruneOtherRepo(t *testing.T) {
	r := newDeckRig(t)
	repoB, _ := testkit.Repo(t)
	r.sessions(
		fakeSession{"lead-a", "personal", r.main, "waiting"},
		fakeSession{"lead-b", "personal", repoB, "waiting"},
	)
	today := time.Now().Format("2006-01-02")
	idA, err := recordReminder(reminderRow{Due: today, Repo: r.main, Text: "for A"})
	if err != nil {
		t.Fatal(err)
	}
	idB, err := recordReminder(reminderRow{Due: today, Repo: repoB, Text: "for B"})
	if err != nil {
		t.Fatal(err)
	}

	if code, out := horde(t, "watch", "--repo", repoB); code != 0 {
		t.Fatalf("watch B: %d %s", code, out)
	}
	r.tick() // watch A must not prune B's offer record
	if code, out := horde(t, "watch", "--repo", r.main); code != 0 {
		t.Fatalf("watch A: %d %s", code, out)
	}
	if code, out := horde(t, "watch", "--repo", repoB); code != 0 {
		t.Fatalf("watch B again: %d %s", code, out)
	}
	if r.received("lead-a", idA) != 1 || r.received("lead-b", idB) != 1 || r.sends() != 2 {
		t.Fatalf("sends=%d, a=%d, b=%d", r.sends(), r.received("lead-a", idA), r.received("lead-b", idB))
	}
	if r.to(idB, "lead-b").Offered.IsZero() {
		t.Error("repo B offer was pruned by repo A tick")
	}
}

func TestWatchBadStateSeedsRemindersToo(t *testing.T) {
	r := newDeckRig(t)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	today := time.Now().Format("2006-01-02")
	oldNote := r.note("old note")
	oldRem, err := recordReminder(reminderRow{Due: today, Repo: r.main, Text: "old rem"})
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(r.home, "watch.json"), "{not json")
	out := r.tick()
	if r.sends() != 0 || !strings.Contains(out, "nothing sent") {
		t.Fatalf("%d sends: %s", r.sends(), out)
	}
	seeded := r.state().Seeded
	if !slices.Contains(seeded, oldNote) || !slices.Contains(seeded, oldRem) {
		t.Fatalf("expected both note and reminder seeded, got %v", seeded)
	}
	if code, out := horde(t, "watch", "--seed"); code != 0 {
		t.Fatalf("seed exit %d: %s", code, out)
	}
	if !slices.Contains(r.state().Seeded, oldRem) {
		t.Fatalf("--seed dropped reminder id from Seeded: %v", r.state().Seeded)
	}
	freshRem, err := recordReminder(reminderRow{Due: today, Repo: r.main, Text: "fresh rem"})
	if err != nil {
		t.Fatal(err)
	}
	r.tick()
	if r.sends() != 1 || r.received("lead", freshRem) != 1 || r.received("lead", oldRem) != 0 || r.received("lead", oldNote) != 0 {
		t.Fatalf("sends=%d, msg:\n%s", r.sends(), r.sent("lead"))
	}
}

type fakeFullSession struct {
	id, title, profile, path, status string
	tool, command, parentID, claude  string
	conversation                     string
	activity                         string // last_activity_at in the -all listing
}

func (r *deckRig) sessionsFull(s ...fakeFullSession) {
	r.t.Helper()
	all := []map[string]string{}
	profiles := map[string][]map[string]string{}
	for _, x := range s {
		title := x.title
		if title == "" {
			title = x.id
		}
		allRow := map[string]string{"id": x.id, "title": title, "path": x.path, "profile": x.profile}
		if x.tool != "" {
			allRow["tool"] = x.tool
		}
		if x.command != "" {
			allRow["command"] = x.command
		}
		if x.parentID != "" {
			allRow["parent_session_id"] = x.parentID
		}
		if x.claude != "" {
			allRow["claude_session_id"] = x.claude
		}
		if x.conversation != "" {
			allRow["conversation"] = x.conversation
		}
		if x.activity != "" {
			allRow["last_activity_at"] = x.activity
		}
		all = append(all, allRow)

		status, source, found := strings.Cut(x.status, "@")
		if !found {
			source = "live"
		}
		profRow := map[string]string{
			"id": x.id, "path": x.path, "status": status, "status_source": source, "tmux_session": "ad_" + x.id,
		}
		if x.tool != "" {
			profRow["tool"] = x.tool
		}
		if x.command != "" {
			profRow["command"] = x.command
		}
		if x.conversation != "" {
			profRow["conversation"] = x.conversation
		}
		profiles[x.profile] = append(profiles[x.profile], profRow)
	}
	put := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			r.t.Fatal(err)
		}
		testkit.Write(r.t, filepath.Join(r.fake, name), string(b))
	}
	put("all.json", all)
	for p, rows := range profiles {
		put("profile."+p+".json", rows)
	}
}

func (r *deckRig) registerRepos(repos ...string) {
	r.t.Helper()
	testkit.Write(r.t, filepath.Join(r.home, "repos"), strings.Join(repos, "\n")+"\n")
}

func (r *deckRig) writeBrief(repoMain, taskID, leadTitle string) string {
	r.t.Helper()
	taskDir := filepath.Join(repoMain, ".horde", "tasks", taskID)
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	content := fmt.Sprintf("# Task %s: test\nTicket: none     Lead session: %s     Base: main @ abcdef1\n\n## Run config\nMode: session\n", taskID, leadTitle)
	testkit.Write(r.t, filepath.Join(taskDir, "brief.md"), content)
	return taskDir
}

func (r *deckRig) writeStopCheck(taskDir string, sc report.StopCheck) {
	r.t.Helper()
	b, err := json.Marshal(sc)
	if err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(taskDir, "stop-check.json"), string(b))
}

func (r *deckRig) setupAgy() string {
	r.t.Helper()
	home := r.t.TempDir()
	convDir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	r.t.Setenv("HOME", home)
	agyBin := filepath.Join(r.bin, "agy")
	testkit.Executable(r.t, agyBin, `#!/bin/sh
if [ "$1" = "conversations" ] && [ "$2" = "list" ]; then
  if [ -f "$FAKE/agy.fail" ]; then
    echo "agy failed" >&2
    exit 1
  fi
  [ -f "$FAKE/agy.txt" ] && cat "$FAKE/agy.txt"
  exit 0
fi
exit 2
`)
	return convDir
}

func TestWatchExecClaimedOfferedOnceAndPrunedOnShip(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "lead-2", title: "other-lead", profile: "personal", path: r.wt, status: "waiting"},
	)
	// First tick seeds r.main (no tasks yet).
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("seed tick sent %d", r.sends())
	}

	taskDir := r.writeBrief(r.main, "T1", "my-lead")
	sc := report.StopCheck{OK: true, ReportSHA256: "abc123", Head: "deadbeef", CheckedAt: time.Now().Format(time.RFC3339Nano)}
	r.writeStopCheck(taskDir, sc)
	wantID := claimedEventID(repo.Canon(taskDir), sc)

	// Offer tick: only lead-1 (the brief's lead) gets it, not lead-2.
	out := r.tick()
	if r.sends() != 1 || r.received("lead-1", wantID) != 1 || r.received("lead-2", wantID) != 0 {
		t.Fatalf("sends=%d, lead-1=%d, lead-2=%d:\n%s", r.sends(), r.received("lead-1", wantID), r.received("lead-2", wantID), out)
	}
	msg := r.sent("lead-1")
	if !strings.Contains(msg, "1 executor update(s)") ||
		!strings.Contains(msg, "T1: executor claimed completion, stop check ok; read: horde report check "+repo.Canon(taskDir)) ||
		strings.Contains(msg, "take one:") {
		t.Fatalf("unexpected message:\n%s", msg)
	}

	// Next tick confirms delivery; ageing >2h must NEVER re-offer a one-shot ex- event.
	r.tick()
	r.age(3 * time.Hour)
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("one-shot ex- event was re-offered: %d sends", r.sends())
	}
	if r.offered()[wantID] == nil {
		t.Fatalf("expected %s to stay in offers while unshipped", wantID)
	}

	// Shipping the task removes the ex- event from state.
	testkit.Write(t, filepath.Join(taskDir, "ship.json"), `{"pr":1}`)
	r.tick()
	if r.offered()[wantID] != nil {
		t.Fatalf("expected %s to be pruned after ship.json, offers=%+v", wantID, r.offered())
	}
}

func TestWatchExecClaimedGaveUpRewriteSameID(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick() // seed repo

	taskDir := r.writeBrief(r.main, "T2", "my-lead")
	sc := report.StopCheck{
		OK:        false,
		GaveUp:    true,
		Problems:  []string{"report.json is missing", "second problem"},
		CheckedAt: time.Now().Add(-5 * time.Minute).Format(time.RFC3339Nano),
	}
	r.writeStopCheck(taskDir, sc)
	wantID := claimedEventID(repo.Canon(taskDir), sc)

	r.tick()
	if r.sends() != 1 || r.received("lead-1", wantID) != 1 {
		t.Fatalf("sends=%d, received=%d", r.sends(), r.received("lead-1", wantID))
	}
	if msg := r.sent("lead-1"); !strings.Contains(msg, "T2: executor claimed completion, stop check refused (report.json is missing); read: horde report check "+repo.Canon(taskDir)) {
		t.Fatalf("unexpected message:\n%s", msg)
	}

	// Delivery confirmed, then stop-check.json rewritten with a new checked_at (same gave-up state).
	r.tick()
	sc.CheckedAt = time.Now().Format(time.RFC3339Nano)
	r.writeStopCheck(taskDir, sc)
	if gotID := claimedEventID(repo.Canon(taskDir), sc); gotID != wantID {
		t.Fatalf("id changed after checked_at rewrite: %s != %s", gotID, wantID)
	}
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("rewritten gave-up check triggered a new send: %d sends", r.sends())
	}
}

func TestWatchExecClaimedSkipsClaudeChildOfLead(t *testing.T) {
	r := newDeckRig(t)
	r.peekFake() // empty inbox: the lead has seen it (watch_lead_test.go)
	r.registerRepos(r.main)
	r.tick() // seed empty repo first

	wtCC := r.taskTree("feature/task/CC1", "CC1")
	wtAgy := r.taskTree("feature/task/AGY1", "AGY1")
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-cc", title: "CC1", profile: "personal", path: wtCC, status: "waiting", tool: "claude", parentID: "lead-1", claude: "cc-sess-1"},
		fakeFullSession{id: "exec-agy", title: "AGY1", profile: "personal", path: wtAgy, status: "waiting", tool: "antigravity", parentID: "lead-1"},
	)

	ccDir := r.writeBrief(r.main, "CC1", "my-lead")
	r.writeStopCheck(ccDir, report.StopCheck{OK: true, Tree: wtCC, Session: "cc-sess-1", ReportSHA256: "s1", Head: "h1"})
	agyDir := r.writeBrief(r.main, "AGY1", "my-lead")
	agySC := report.StopCheck{OK: true, Tree: wtAgy, ReportSHA256: "s2", Head: "h2"}
	r.writeStopCheck(agyDir, agySC)

	r.tick()
	if r.sends() != 1 {
		t.Fatalf("want 1 send (AGY1 only), got %d:\n%s", r.sends(), r.sent("lead-1"))
	}
	msg := r.sent("lead-1")
	if strings.Contains(msg, "CC1:") {
		t.Fatalf("Claude child of lead was not skipped:\n%s", msg)
	}
	if !strings.Contains(msg, "AGY1: executor claimed completion, stop check ok") {
		t.Fatalf("Antigravity child should not be skipped:\n%s", msg)
	}
}

func TestWatchExecClaimedNestedLeadGetsNotice(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	wtExec := r.taskTree("feature/task/NEST1", "NEST1")
	r.sessionsFull(
		fakeFullSession{id: "top-lead", title: "top-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "nested-lead", title: "nested-lead", profile: "personal", path: r.wt, status: "waiting", parentID: "top-lead"},
		// agent-deck parents the nested lead's executor to top-lead, not nested-lead.
		fakeFullSession{id: "exec-1", title: "NEST1", profile: "personal", path: wtExec, status: "waiting", tool: "claude", parentID: "top-lead", claude: "cc-nest-1"},
	)
	r.tick() // seed repo

	taskDir := r.writeBrief(r.main, "NEST1", "nested-lead")
	sc := report.StopCheck{OK: true, Tree: wtExec, Session: "cc-nest-1", ReportSHA256: "r1", Head: "h1"}
	r.writeStopCheck(taskDir, sc)

	r.tick()
	if r.sends() != 1 || r.received("nested-lead", claimedEventID(repo.Canon(taskDir), sc)) != 1 || r.sent("top-lead") != "" {
		t.Fatalf("sends=%d, nested=%q, top=%q", r.sends(), r.sent("nested-lead"), r.sent("top-lead"))
	}
}

func TestWatchExecLeadFallbackAndProfilePreference(t *testing.T) {
	r := newDeckRig(t)
	otherRepo, _ := testkit.Repo(t)
	r.registerRepos(r.main, otherRepo)

	// Two sessions share title "shared-lead": one in r.main's profile ("personal"), one in "work".
	r.sessionsFull(
		fakeFullSession{id: "lead-repo", title: "shared-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "lead-other-prof", title: "shared-lead", profile: "work", path: otherRepo, status: "waiting"},
		fakeFullSession{id: "lead-dup-1", title: "dup-lead", profile: "personal", path: r.wt, status: "waiting"},
		fakeFullSession{id: "lead-dup-2", title: "dup-lead", profile: "personal", path: r.wt, status: "running"},
	)
	r.tick() // seed both repos

	// 1. Profile preference: "shared-lead" resolves uniquely to lead-repo in r.main's profile.
	tPref := r.writeBrief(r.main, "PREF", "shared-lead")
	scPref := report.StopCheck{OK: true, ReportSHA256: "p1", Head: "h1"}
	r.writeStopCheck(tPref, scPref)
	r.tick()
	if r.received("lead-repo", claimedEventID(repo.Canon(tPref), scPref)) != 1 || r.sent("lead-other-prof") != "" {
		t.Fatalf("profile preference failed: repo=%q other=%q", r.sent("lead-repo"), r.sent("lead-other-prof"))
	}
	r.tick() // settle

	// 2. Missing lead: falls back to r.main's live non-executor leads with "lead session ghost not found".
	tMiss := r.writeBrief(r.main, "MISS", "ghost")
	scMiss := report.StopCheck{OK: true, ReportSHA256: "m1", Head: "h1"}
	r.writeStopCheck(tMiss, scMiss)
	r.tick()
	missID := claimedEventID(repo.Canon(tMiss), scMiss)
	for _, id := range []string{"lead-repo", "lead-dup-1", "lead-dup-2"} {
		if r.received(id, missID) != 1 || !strings.Contains(r.sent(id), "lead session ghost not found") {
			t.Errorf("fallback missing for %s:\n%s", id, r.sent(id))
		}
	}
	if strings.Contains(r.sent("lead-other-prof"), missID) {
		t.Errorf("other repo's session should not get r.main fallback")
	}
	r.tick() // settle

	// 3. Ambiguous lead ("dup-lead" has 2 live matches in personal): falls back with "lead session dup-lead ambiguous".
	tAmb := r.writeBrief(r.main, "AMB", "dup-lead")
	scAmb := report.StopCheck{OK: true, ReportSHA256: "a1", Head: "h1"}
	r.writeStopCheck(tAmb, scAmb)
	r.tick()
	ambID := claimedEventID(repo.Canon(tAmb), scAmb)
	if !strings.Contains(r.sent("lead-repo"), "lead session dup-lead ambiguous: lead-dup-1 (profile personal), lead-dup-2 (profile personal)") && !strings.Contains(r.sent("lead-repo"), "lead session dup-lead ambiguous: lead-dup-2 (profile personal), lead-dup-1 (profile personal)") || r.received("lead-repo", ambID) != 1 {
		t.Fatalf("ambiguous fallback failed:\n%s", r.sent("lead-repo"))
	}
	r.tick() // settle

	// 4. agent-deck profile list failing during lead lookup: NO offer and NO fallback; retries next tick.
	tErr := r.writeBrief(r.main, "PERR", "work-lead")
	scErr := report.StopCheck{OK: true, ReportSHA256: "e1", Head: "h1"}
	r.writeStopCheck(tErr, scErr)
	r.sessionsFull(
		fakeFullSession{id: "lead-repo", title: "shared-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "work-lead", title: "work-lead", profile: "work", path: otherRepo, status: "waiting"},
	)
	if err := os.Remove(filepath.Join(r.fake, "profile.work.json")); err != nil {
		t.Fatal(err)
	}
	errID := claimedEventID(repo.Canon(tErr), scErr)
	out := r.tick()
	if strings.Contains(r.sent("lead-repo"), errID) || strings.Contains(r.sent("work-lead"), errID) {
		t.Fatalf("profile list error should not fall back or send:\n%s", out)
	}
	// Restore profile.work.json: next tick delivers to work-lead.
	r.sessionsFull(
		fakeFullSession{id: "lead-repo", title: "shared-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "work-lead", title: "work-lead", profile: "work", path: otherRepo, status: "waiting"},
	)
	r.tick()
	if r.received("work-lead", errID) != 1 {
		t.Fatalf("expected retry delivery to work-lead, got %q", r.sent("work-lead"))
	}
}

// A lead in profile default and its executor in personal (2026-12-13): the notice goes to the lead with -p default.
func TestWatchExecLeadInAnotherProfile(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.tick() // seed the empty repo
	wt := r.taskTree("feature/task/XP1", "XP1")
	elsewhere := t.TempDir()
	r.sessionsFull(
		fakeFullSession{id: "lead-d", title: "far-lead", profile: "default", path: elsewhere, status: "waiting"},
		fakeFullSession{id: "local", title: "local", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-p", title: "XP1", profile: "personal", path: wt, status: "running", claude: "cc-xp1"},
	)
	dir := r.writeBrief(r.main, "XP1", "far-lead")
	sc := report.StopCheck{OK: true, Tree: wt, Session: "cc-xp1", ReportSHA256: "x1", Head: "h1"}
	r.writeStopCheck(dir, sc)
	out := r.tick()
	id := claimedEventID(repo.Canon(dir), sc)
	if r.received("lead-d", id) != 1 || strings.Contains(r.sent("lead-d"), "not found") || r.sent("local") != "" {
		t.Fatalf("lead-d=%q local=%q\n%s", r.sent("lead-d"), r.sent("local"), out)
	}
	if log := testkit.Read(t, filepath.Join(r.fake, "log")); !strings.Contains(log, "default session send --queue --json --message-file - lead-d") {
		t.Fatalf("no send with -p default:\n%s", log)
	}
}

// A row of the default profile without a profile name (agent-deck's empty profile) gets agent-deck's default_profile,
// so the notice still goes with -p default.
func TestWatchExecLeadWithEmptyProfile(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.tick()
	wt := r.taskTree("feature/task/EP1", "EP1")
	r.sessionsFull(
		fakeFullSession{id: "lead-d", title: "far-lead", profile: "default", path: t.TempDir(), status: "waiting"},
		fakeFullSession{id: "exec-p", title: "EP1", profile: "personal", path: wt, status: "running", claude: "cc-ep1"},
	)
	all := filepath.Join(r.fake, "all.json")
	testkit.Write(t, all, strings.Replace(testkit.Read(t, all), `"profile":"default"`, `"profile":""`, 1))
	dir := r.writeBrief(r.main, "EP1", "far-lead")
	sc := report.StopCheck{OK: true, Tree: wt, Session: "cc-ep1", ReportSHA256: "e1", Head: "h1"}
	r.writeStopCheck(dir, sc)
	out := r.tick()
	if r.received("lead-d", claimedEventID(repo.Canon(dir), sc)) != 1 {
		t.Fatalf("lead-d=%q\n%s", r.sent("lead-d"), out)
	}
	if log := testkit.Read(t, filepath.Join(r.fake, "log")); !strings.Contains(log, "default session send --queue --json --message-file - lead-d") {
		t.Fatalf("no send with -p default:\n%s", log)
	}
}

// A lead found but not live is named with its status, so a fallback shows its cause.
func TestWatchExecLeadNotLiveWarns(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.tick()
	wt := r.taskTree("feature/task/NL1", "NL1")
	r.sessionsFull(
		fakeFullSession{id: "lead-d", title: "far-lead", profile: "default", path: t.TempDir(), status: "error"},
		fakeFullSession{id: "local", title: "local", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-p", title: "NL1", profile: "personal", path: wt, status: "running", claude: "cc-nl1"},
	)
	dir := r.writeBrief(r.main, "NL1", "far-lead")
	r.writeStopCheck(dir, report.StopCheck{OK: true, Tree: wt, Session: "cc-nl1", ReportSHA256: "n1", Head: "h1"})
	r.errorSeen("lead-d")
	out := r.tick()
	if !strings.Contains(out, "NL1: lead session far-lead is not live: lead-d (profile default) status error (live)") {
		t.Fatalf("no not-live warning:\n%s", out)
	}
	if got := r.sent("local"); !strings.Contains(got, "(lead session far-lead not live: lead-d (profile default) status error (live))") || strings.Contains(got, "not found") {
		t.Fatalf("the fallback notice must say the lead is not live: %q", got)
	}
}

func TestWatchExecStalledAntigravity(t *testing.T) {
	r := newDeckRig(t)
	convDir := r.setupAgy()
	r.registerRepos(r.main)
	r.tick() // seed empty repo first

	wtIdle := r.taskTree("feature/task/STALL1", "STALL1")
	wtFresh := r.taskTree("feature/task/FRESH1", "FRESH1")
	wtClaimed := r.taskTree("feature/task/DONE1", "DONE1")
	wtUnknown := r.taskTree("feature/task/UNK1", "UNK1")

	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "agy-idle", title: "STALL1", profile: "personal", path: wtIdle, status: "waiting", tool: "antigravity", conversation: "conv-idle"},
		fakeFullSession{id: "agy-fresh", title: "FRESH1", profile: "personal", path: wtFresh, status: "waiting", tool: "antigravity", conversation: "conv-fresh"},
		fakeFullSession{id: "agy-claimed", title: "DONE1", profile: "personal", path: wtClaimed, status: "waiting", tool: "antigravity", conversation: "conv-claimed"},
		fakeFullSession{id: "agy-unk", title: "UNK1", profile: "personal", path: wtUnknown, status: "waiting", tool: "antigravity", conversation: "conv-missing"},
	)

	oldTime := time.Now().Add(-20 * time.Minute).Truncate(time.Second)
	recentTime := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	touchDB := func(name string, mt time.Time) {
		p := filepath.Join(convDir, name+".db")
		testkit.Write(t, p, "db")
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	touchDB("conv-idle", oldTime)
	touchDB("conv-fresh", recentTime)
	touchDB("conv-claimed", oldTime)

	dIdle := r.writeBrief(r.main, "STALL1", "my-lead")
	r.writeBrief(r.main, "FRESH1", "my-lead")
	dClaimed := r.writeBrief(r.main, "DONE1", "my-lead")
	r.writeStopCheck(dClaimed, report.StopCheck{OK: true, Tree: wtClaimed, CheckedAt: oldTime.Add(time.Minute).Format(time.RFC3339Nano), ReportSHA256: "r1", Head: "h1"})
	r.writeBrief(r.main, "UNK1", "my-lead")

	out := r.tick()
	stallID := stalledEventID(repo.Canon(dIdle), oldTime)
	msg := r.sent("lead-1")
	if r.received("lead-1", stallID) != 1 ||
		!strings.Contains(msg, "STALL1: Antigravity executor idle since "+oldTime.Format(time.RFC3339)+" without a completion claim; look: horde status "+repo.Canon(dIdle)) {
		t.Fatalf("expected STALL1 notice:\n%s\nout:\n%s", msg, out)
	}
	if strings.Contains(msg, "FRESH1:") {
		t.Errorf("FRESH1 (idle 5m) should not fire:\n%s", msg)
	}
	if strings.Contains(msg, "DONE1: Antigravity executor idle") {
		t.Errorf("DONE1 (has newer stop-check) should not fire stalled:\n%s", msg)
	}
	if strings.Contains(msg, "UNK1:") {
		t.Errorf("UNK1 (unknown conv) should not fire:\n%s", msg)
	}
	if !strings.Contains(out, "UNK1: antigravity status unknown") {
		t.Errorf("expected warn for UNK1 unknown status:\n%s", out)
	}
}

// An Antigravity executor's final message lands after its stop check: a claim is not idleness (#68).
func TestWatchExecStalledIgnoresAClaim(t *testing.T) {
	r := newDeckRig(t)
	convDir := r.setupAgy()
	r.registerRepos(r.main)
	r.tick() // seed empty repo first
	activity := time.Now().Add(-20 * time.Minute).Truncate(time.Second)
	cases := []struct {
		task   string
		sc     report.StopCheck
		before time.Duration // the check's age relative to the activity
		stalls bool
	}{
		{"OKNEAR", report.StopCheck{OK: true, ReportSHA256: "r1", Head: "h1"}, 30 * time.Second, false},
		{"OKFAR", report.StopCheck{OK: true, ReportSHA256: "r2", Head: "h2"}, 2 * time.Hour, true}, // a fix round after the claim went idle
		{"REFNEAR", report.StopCheck{Problems: []string{"p"}, ReportSHA256: "r3", Head: "h3"}, 4 * time.Minute, false},
		{"REFOLD", report.StopCheck{Problems: []string{"p"}, ReportSHA256: "r4", Head: "h4"}, 10 * time.Minute, true},
	}
	sessions := []fakeFullSession{{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"}}
	dirs := map[string]string{}
	for _, c := range cases {
		wt := r.taskTree("feature/task/"+c.task, c.task)
		sessions = append(sessions, fakeFullSession{id: "agy-" + c.task, title: c.task, profile: "personal", path: wt, status: "waiting", tool: "antigravity", conversation: "conv-" + c.task})
		p := filepath.Join(convDir, "conv-"+c.task+".db")
		testkit.Write(t, p, "db")
		if err := os.Chtimes(p, activity, activity); err != nil {
			t.Fatal(err)
		}
		dir := r.writeBrief(r.main, c.task, "my-lead")
		dirs[c.task] = dir
		sc := c.sc
		sc.Tree, sc.CheckedAt = wt, activity.Add(-c.before).Format(time.RFC3339Nano)
		r.writeStopCheck(dir, sc)
	}
	r.sessionsFull(sessions...)
	r.tick()
	msg := r.sent("lead-1")
	for _, c := range cases {
		got := strings.Contains(msg, c.task+": Antigravity executor idle")
		if got != c.stalls {
			t.Errorf("%s: stalled notice %v, want %v:\n%s", c.task, got, c.stalls, msg)
		}
	}
}

func TestWatchExecPerRepoSeed(t *testing.T) {
	r := newDeckRig(t)
	repoB, _ := testkit.Repo(t)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})

	// Repo A already has a task with stop-check.json before first tick.
	oldA := r.writeBrief(r.main, "OLDA", "my-lead")
	r.writeStopCheck(oldA, report.StopCheck{OK: true, ReportSHA256: "a0", Head: "h0"})
	r.registerRepos(r.main)

	r.tick()
	if r.sends() != 0 || !slices.Contains(r.state().SeededRepos, repo.Canon(r.main)) {
		t.Fatalf("first tick should seed repo A without sending: sends=%d state=%+v", r.sends(), r.state())
	}

	// Register repo B which already has an old task, and add a new task in repo A.
	oldB := r.writeBrief(repoB, "OLDB", "my-lead")
	r.writeStopCheck(oldB, report.StopCheck{OK: true, ReportSHA256: "b0", Head: "h0"})
	newA := r.writeBrief(r.main, "NEWA", "my-lead")
	scNewA := report.StopCheck{OK: true, ReportSHA256: "a1", Head: "h1"}
	r.writeStopCheck(newA, scNewA)
	r.registerRepos(r.main, repoB)

	r.tick()
	if r.sends() != 1 || r.received("lead-1", claimedEventID(repo.Canon(newA), scNewA)) != 1 {
		t.Fatalf("expected only NEWA to be offered: sends=%d msg=%q", r.sends(), r.sent("lead-1"))
	}
	if strings.Contains(r.sent("lead-1"), "OLDA:") || strings.Contains(r.sent("lead-1"), "OLDB:") {
		t.Fatalf("seeded tasks were offered:\n%s", r.sent("lead-1"))
	}
	if !slices.Contains(r.state().SeededRepos, repo.Canon(repoB)) {
		t.Fatalf("repoB not recorded in SeededRepos: %v", r.state().SeededRepos)
	}
}

func TestWatchExecLookupErrorsSkipWithoutStoppingTick(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick() // seed repo

	// 1. Corrupt stop-check.json
	badSC := r.writeBrief(r.main, "BADSC", "my-lead")
	testkit.Write(t, filepath.Join(badSC, "stop-check.json"), "{not json")

	// 2. Missing brief.md
	noBrief := filepath.Join(r.main, ".horde", "tasks", "NOBRIEF")
	if err := os.MkdirAll(noBrief, 0o755); err != nil {
		t.Fatal(err)
	}
	r.writeStopCheck(noBrief, report.StopCheck{OK: true, ReportSHA256: "nb", Head: "h"})

	// 3. Healthy task in the same repo
	good := r.writeBrief(r.main, "GOOD1", "my-lead")
	scGood := report.StopCheck{OK: true, ReportSHA256: "g1", Head: "h1"}
	r.writeStopCheck(good, scGood)

	out := r.tick()
	if r.sends() != 1 || r.received("lead-1", claimedEventID(repo.Canon(good), scGood)) != 1 {
		t.Fatalf("healthy task should still be delivered: sends=%d msg=%q\nout:\n%s", r.sends(), r.sent("lead-1"), out)
	}
	if !strings.Contains(out, "BADSC: invalid stop-check.json") || !strings.Contains(out, "NOBRIEF: unreadable brief") {
		t.Fatalf("expected warnings for bad tasks:\n%s", out)
	}
}

func TestWatchExecSeedDeferredOnSkippedTask(t *testing.T) {
	r := newDeckRig(t)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})

	goodOld := r.writeBrief(r.main, "OLDGOOD", "my-lead")
	r.writeStopCheck(goodOld, report.StopCheck{OK: true, ReportSHA256: "g0", Head: "h0"})
	badOld := r.writeBrief(r.main, "OLDBAD", "my-lead")
	testkit.Write(t, filepath.Join(badOld, "stop-check.json"), "{corrupt")
	r.registerRepos(r.main)

	// First tick: repo IS seeded, OLDBAD goes into PendingSeedTasks, nothing sent.
	out := r.tick()
	if r.sends() != 0 || !slices.Contains(r.state().SeededRepos, repo.Canon(r.main)) || !slices.Contains(r.state().PendingSeedTasks, repo.Canon(badOld)) {
		t.Fatalf("first tick should seed repo and defer OLDBAD: sends=%d seededRepos=%v pending=%v out:\n%s",
			r.sends(), r.state().SeededRepos, r.state().PendingSeedTasks, out)
	}

	// Fix OLDBAD's stop-check.json: second tick seeds OLDBAD's claim without offering and clears PendingSeedTasks.
	r.writeStopCheck(badOld, report.StopCheck{OK: true, Tree: r.wt, ReportSHA256: "b0", Head: "h0"})
	out = r.tick()
	if r.sends() != 0 || slices.Contains(r.state().PendingSeedTasks, repo.Canon(badOld)) {
		t.Fatalf("second tick should seed OLDBAD without sending: sends=%d pending=%v out:\n%s",
			r.sends(), r.state().PendingSeedTasks, out)
	}

	// Third tick: a newly claimed task IS offered.
	fresh := r.writeBrief(r.main, "NEW1", "my-lead")
	scFresh := report.StopCheck{OK: true, ReportSHA256: "n1", Head: "h1"}
	r.writeStopCheck(fresh, scFresh)
	r.tick()
	if r.sends() != 1 || r.received("lead-1", claimedEventID(repo.Canon(fresh), scFresh)) != 1 {
		t.Fatalf("expected NEW1 to be offered: sends=%d msg=%q", r.sends(), r.sent("lead-1"))
	}
}

func TestWatchExecPerTaskRetentionPrunesShippedAndKeepsErrored(t *testing.T) {
	r := newDeckRig(t)
	convDir := r.setupAgy()
	r.registerRepos(r.main)
	r.tick() // seed empty repo

	wtStall := r.taskTree("feature/task/KEEP1", "KEEP1")
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "agy-keep", title: "KEEP1", profile: "personal", path: wtStall, status: "waiting", tool: "antigravity", conversation: "conv-keep"},
	)

	// Create a shipped-to-be claimed task and a stalled agy task.
	shipDir := r.writeBrief(r.main, "SHIP1", "my-lead")
	scShip := report.StopCheck{OK: true, ReportSHA256: "s1", Head: "h1"}
	r.writeStopCheck(shipDir, scShip)
	shipID := claimedEventID(repo.Canon(shipDir), scShip)

	oldTime := time.Now().Add(-20 * time.Minute).Truncate(time.Second)
	convPath := filepath.Join(convDir, "conv-keep.db")
	testkit.Write(t, convPath, "db")
	if err := os.Chtimes(convPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	keepDir := r.writeBrief(r.main, "KEEP1", "my-lead")
	keepID := stalledEventID(repo.Canon(keepDir), oldTime)

	// Deliver both and settle.
	r.tick()
	r.tick()
	if r.received("lead-1", shipID) != 1 || r.received("lead-1", keepID) != 1 {
		t.Fatalf("expected both delivered: ship=%d keep=%d", r.received("lead-1", shipID), r.received("lead-1", keepID))
	}

	// Add a permanently broken sibling, ship SHIP1, and break KEEP1's conv lookup temporarily.
	broken := r.writeBrief(r.main, "BROKEN1", "my-lead")
	testkit.Write(t, filepath.Join(broken, "stop-check.json"), "{bad")
	testkit.Write(t, filepath.Join(shipDir, "ship.json"), `{"pr":42}`)
	if err := os.Remove(convPath); err != nil {
		t.Fatal(err)
	}

	r.tick()
	// SHIP1 must be pruned despite BROKEN1 and KEEP1 erroring; KEEP1 must be retained across its own error.
	if r.offered()[shipID] != nil {
		t.Fatalf("shipped task %s was not pruned when sibling errored: offers=%+v", shipID, r.offered())
	}
	if r.offered()[keepID] == nil {
		t.Fatalf("errored task %s offer was prematurely pruned: offers=%+v", keepID, r.offered())
	}

	// Restore KEEP1's conv file: KEEP1 must NOT be re-offered.
	testkit.Write(t, convPath, "db")
	if err := os.Chtimes(convPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if r.received("lead-1", keepID) != 1 {
		t.Fatalf("delivered ex- offer %s was re-offered after recovery: count=%d", keepID, r.received("lead-1", keepID))
	}
}

func TestWatchExecLookupErrorStillOffersClaim(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.tick() // seed empty repo

	wt := r.taskTree("feature/task/TWO1", "TWO1")
	// Two sessions share the executor's worktree -> deck.ExecutorSession returns "also uses <tree>".
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-a", title: "TWO1", profile: "personal", path: wt, status: "waiting", tool: "claude", parentID: "lead-1", claude: "cc-two"},
		fakeFullSession{id: "exec-b", title: "stray", profile: "personal", path: wt, status: "waiting", tool: "claude"},
	)
	taskDir := r.writeBrief(r.main, "TWO1", "my-lead")
	sc := report.StopCheck{OK: true, Tree: wt, Session: "cc-two", ReportSHA256: "t1", Head: "h1"}
	r.writeStopCheck(taskDir, sc)
	wantID := claimedEventID(repo.Canon(taskDir), sc)

	out := r.tick()
	if r.sends() != 1 || r.received("lead-1", wantID) != 1 || !strings.Contains(out, "also uses") {
		t.Fatalf("expected claim offered despite executor lookup error: sends=%d rec=%d out:\n%s", r.sends(), r.received("lead-1", wantID), out)
	}
}

func TestWatchExecEmptyToolStatusRowErrorWarnsAndKeeps(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.tick() // seed empty repo

	wt := r.taskTree("feature/task/NT1", "NT1")
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-nt", title: "NT1", profile: "other", path: wt, status: "waiting"}, // tool == ""
	)
	if err := os.Remove(filepath.Join(r.fake, "profile.other.json")); err != nil {
		t.Fatal(err)
	}
	r.writeBrief(r.main, "NT1", "my-lead")

	out := r.tick()
	if !strings.Contains(out, "NT1: executor status lookup failed") {
		t.Fatalf("expected warning for Tool==\"\" statusRow error, got:\n%s", out)
	}
}

func TestWatchExecOfferContinuesOnMainLeadError(t *testing.T) {
	r := newDeckRig(t)
	otherRepo, _ := testkit.Repo(t)
	r.registerRepos(otherRepo)
	r.sessionsFull(fakeFullSession{id: "other-lead", title: "other-lead", profile: "personal", path: otherRepo, status: "waiting"})
	r.tick() // seed otherRepo

	taskDir := r.writeBrief(otherRepo, "EX1", "other-lead")
	sc := report.StopCheck{OK: true, ReportSHA256: "x1", Head: "h1"}
	r.writeStopCheck(taskDir, sc)
	wantID := claimedEventID(repo.Canon(taskDir), sc)

	// Add a feedback note so offerAll calls leadSessions(main), with a bogus non-git main path.
	fbID := r.note("fb")
	wd, err := readWatchDeck()
	if err != nil {
		t.Fatal(err)
	}
	state := watchState{Offers: map[string]map[string]*watchOffer{}}
	var warns []string
	err = offerAll(
		t.TempDir(), // not a git repo -> leadSessions(main) fails
		[]watchEvent{{id: fbID, repo: "main", text: "fb"}},
		map[string]takeClaim{},
		[]execEvent{{
			event:    watchEvent{id: wantID, repo: filepath.Base(otherRepo), repoPath: repo.Canon(otherRepo), text: claimedEventText("EX1", repo.Canon(taskDir), sc), oneShot: true},
			kind:     "claimed",
			taskDir:  repo.Canon(taskDir),
			repoMain: repo.Canon(otherRepo),
		}},
		nil, nil,
		wd, &state,
		func(string, ...any) {},
		func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) },
	)
	if err == nil {
		t.Fatal("expected leadSessions error to be returned")
	}
	if len(warns) != 0 {
		t.Fatalf("main leadSessions error should not also be warned (would print twice): warns=%v", warns)
	}
	if r.received("other-lead", wantID) != 1 {
		t.Fatalf("expected exec event delivered despite main leadSessions error, got %q (warns=%v)", r.sent("other-lead"), warns)
	}
}

func TestWatchExecStopCheckTimeUnparseableAndMissing(t *testing.T) {
	var warns []string
	warn := func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) }

	p := filepath.Join(t.TempDir(), "stop-check.json")
	testkit.Write(t, p, "{}")
	if _, ok := stopCheckTime(p, report.StopCheck{CheckedAt: "not-a-time"}, warn, "T1"); !ok || len(warns) != 1 || !strings.Contains(warns[0], "unparseable") {
		t.Fatalf("expected warning + mtime fallback, ok=%v warns=%v", ok, warns)
	}

	warns = nil
	if _, ok := stopCheckTime(filepath.Join(t.TempDir(), "missing.json"), report.StopCheck{CheckedAt: "not-a-time"}, warn, "T2"); ok || len(warns) != 2 {
		t.Fatalf("expected false + 2 warnings when both parse and stat fail, ok=%v warns=%v", ok, warns)
	}
}

func TestWatchExecOneShotLimitLogsWarn(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick() // seed

	taskDir := r.writeBrief(r.main, "FAIL1", "my-lead")
	sc := report.StopCheck{OK: true, ReportSHA256: "f1", Head: "h1"}
	r.writeStopCheck(taskDir, sc)
	wantID := claimedEventID(repo.Canon(taskDir), sc)
	testkit.Write(t, filepath.Join(r.fake, "fail.lead-1"), "")

	var outBuf, errBuf strings.Builder
	for range 4 {
		code := RunWatch([]string{"--repo", r.main}, &outBuf, &errBuf)
		if code != 0 {
			t.Fatalf("watch exit %d", code)
		}
	}
	if !strings.Contains(errBuf.String(), wantID+": giving up on session lead-1 after 3 failed attempts") {
		t.Fatalf("expected limit message on stderr (warn), stdout=%q stderr=%q", outBuf.String(), errBuf.String())
	}
	if strings.Contains(outBuf.String(), wantID+": giving up") {
		t.Fatalf("limit message should not be on stdout: %q", outBuf.String())
	}
}

func TestWatchExecIdleTickSkipsAgentDeck(t *testing.T) {
	r := newDeckRig(t)
	taskDir := r.writeBrief(r.main, "SHIPPED1", "my-lead")
	testkit.Write(t, filepath.Join(taskDir, "ship.json"), `{"pr":1}`)
	r.registerRepos(r.main)

	r.tick()
	r.tick()
	logData, _ := os.ReadFile(filepath.Join(r.fake, "log"))
	if strings.TrimSpace(string(logData)) != "" {
		t.Fatalf("idle tick with no open tasks should not call agent-deck, log:\n%s", string(logData))
	}
}

func TestWatchFailedShipReopenedBySendAndClaim(t *testing.T) {
	chtimes := func(t *testing.T, path string, ts time.Time) {
		t.Helper()
		if err := os.Chtimes(path, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	oldAt := time.Now().Add(-30 * time.Minute).Truncate(time.Second)
	shipAt := oldAt.Add(5 * time.Minute)
	sendAt := shipAt.Add(5 * time.Minute)
	newAt := sendAt.Add(5 * time.Minute)

	t.Run("failed ship with later send and claim offers only the new claim", func(t *testing.T) {
		r := newDeckRig(t)
		r.registerRepos(r.main)
		r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
		r.tick() // seed empty repo

		taskDir := r.writeBrief(r.main, "SR1", "my-lead")
		oldSC := report.StopCheck{OK: true, ReportSHA256: "old", Head: "head1", CheckedAt: oldAt.Format(time.RFC3339)}
		r.writeStopCheck(taskDir, oldSC)
		chtimes(t, filepath.Join(taskDir, "stop-check.json"), oldAt)
		shipPath := filepath.Join(taskDir, "ship.json")
		testkit.Write(t, shipPath, `{"ok":false,"last_line":"CI red"}`)
		chtimes(t, shipPath, shipAt)

		// While untouched after the failed ship, nothing is offered.
		r.tick()
		if r.sends() != 0 {
			t.Fatalf("untouched failed ship offered a notice: %d sends", r.sends())
		}

		// A send after the failed ship reopens the task; the old claim is answered so it is not offered.
		sendsPath := filepath.Join(taskDir, "sends.jsonl")
		testkit.Write(t, sendsPath, `{"at":"`+sendAt.UTC().Format(time.RFC3339)+`","kind":"fix-round","file":"/x/fix-round-1.md","result":"written"}`+"\n")
		chtimes(t, sendsPath, sendAt)
		r.tick()
		if r.sends() != 0 {
			t.Fatalf("answered old claim was offered after send: %d sends", r.sends())
		}

		// A new claim after the send reaches the lead on the next tick.
		newSC := report.StopCheck{OK: true, ReportSHA256: "new", Head: "head2", CheckedAt: newAt.Format(time.RFC3339)}
		r.writeStopCheck(taskDir, newSC)
		chtimes(t, filepath.Join(taskDir, "stop-check.json"), newAt)
		out := r.tick()
		newID := claimedEventID(repo.Canon(taskDir), newSC)
		if r.sends() != 1 || r.received("lead-1", newID) != 1 {
			t.Fatalf("new claim after failed ship not offered: sends=%d\n%s", r.sends(), out)
		}
	})

	t.Run("failed ship untouched stays quiet across ticks", func(t *testing.T) {
		r := newDeckRig(t)
		r.registerRepos(r.main)
		r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
		r.tick()

		taskDir := r.writeBrief(r.main, "SR2", "my-lead")
		oldSC := report.StopCheck{OK: true, ReportSHA256: "old", Head: "head1", CheckedAt: oldAt.Format(time.RFC3339)}
		r.writeStopCheck(taskDir, oldSC)
		chtimes(t, filepath.Join(taskDir, "stop-check.json"), oldAt)
		shipPath := filepath.Join(taskDir, "ship.json")
		testkit.Write(t, shipPath, `{"ok":false,"last_line":"CI red"}`)
		chtimes(t, shipPath, shipAt)

		for i := 0; i < 3; i++ {
			if out := r.tick(); r.sends() != 0 {
				t.Fatalf("tick %d offered notice for untouched failed ship: sends=%d\n%s", i+1, r.sends(), out)
			}
		}
	})

	t.Run("ok ship with later stop check stays quiet", func(t *testing.T) {
		r := newDeckRig(t)
		r.registerRepos(r.main)
		r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
		r.tick()

		taskDir := r.writeBrief(r.main, "SR3", "my-lead")
		shipPath := filepath.Join(taskDir, "ship.json")
		testkit.Write(t, shipPath, `{"ok":true,"pr":7}`)
		chtimes(t, shipPath, shipAt)
		newSC := report.StopCheck{OK: true, ReportSHA256: "new", Head: "head2", CheckedAt: newAt.Format(time.RFC3339)}
		r.writeStopCheck(taskDir, newSC)
		chtimes(t, filepath.Join(taskDir, "stop-check.json"), newAt)

		if out := r.tick(); r.sends() != 0 {
			t.Fatalf("ok ship with later stop check offered a notice: sends=%d\n%s", r.sends(), out)
		}
	})

	t.Run("failed ship reopened by non-answering send row does not re-offer old claim", func(t *testing.T) {
		r := newDeckRig(t)
		r.registerRepos(r.main)
		r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
		r.tick()

		taskDir := r.writeBrief(r.main, "SR4", "my-lead")
		oldSC := report.StopCheck{OK: true, ReportSHA256: "old", Head: "head1", CheckedAt: oldAt.Format(time.RFC3339)}
		r.writeStopCheck(taskDir, oldSC)
		chtimes(t, filepath.Join(taskDir, "stop-check.json"), oldAt)
		// Deliver the original claim and let watch forget it once the failed ship lands.
		r.tick()
		r.tick()
		if r.sends() != 1 {
			t.Fatalf("initial claim not sent: sends=%d", r.sends())
		}
		shipPath := filepath.Join(taskDir, "ship.json")
		testkit.Write(t, shipPath, `{"ok":false,"last_line":"CI red"}`)
		chtimes(t, shipPath, shipAt)
		r.tick()

		// A model row (or pause/menu/refused send) reopens the task, but staleClaim ignores it.
		sendsPath := filepath.Join(taskDir, "sends.jsonl")
		testkit.Write(t, sendsPath, `{"at":"`+sendAt.UTC().Format(time.RFC3339)+`","kind":"model","model":"opus","result":"switched"}`+"\n")
		chtimes(t, sendsPath, sendAt)
		out := r.tick()
		if r.sends() != 1 {
			t.Fatalf("old claim before failed ship was re-offered: sends=%d\n%s", r.sends(), out)
		}
		if !strings.Contains(out, "SR4: claim predates failed ship.json") {
			t.Fatalf("missing predates-failed-ship say line:\n%s", out)
		}
		// Next tick stays silent and does not repeat the line.
		out = r.tick()
		if r.sends() != 1 || strings.Contains(out, "predates failed ship.json") {
			t.Fatalf("second tick re-offered or repeated line: sends=%d\n%s", r.sends(), out)
		}

		// A new claim written after the failed ship still reaches the lead.
		newSC := report.StopCheck{OK: true, ReportSHA256: "new", Head: "head2", CheckedAt: newAt.Format(time.RFC3339)}
		r.writeStopCheck(taskDir, newSC)
		chtimes(t, filepath.Join(taskDir, "stop-check.json"), newAt)
		out = r.tick()
		newID := claimedEventID(repo.Canon(taskDir), newSC)
		if r.sends() != 2 || r.received("lead-1", newID) != 1 {
			t.Fatalf("new claim after failed ship not offered: sends=%d\n%s", r.sends(), out)
		}
	})
}

func TestWatchExecDeckListFailureRetriesNextTick(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick() // seed

	taskDir := r.writeBrief(r.main, "RETRY1", "my-lead")
	sc := report.StopCheck{OK: true, ReportSHA256: "r1", Head: "h1"}
	r.writeStopCheck(taskDir, sc)
	wantID := claimedEventID(repo.Canon(taskDir), sc)

	// Break agent-deck list --json -all
	if err := os.Remove(filepath.Join(r.fake, "all.json")); err != nil {
		t.Fatal(err)
	}
	out := r.tick()
	if r.sends() != 0 || !strings.Contains(out, "agent-deck -p default list --json -all") {
		t.Fatalf("expected deck list failure and 0 sends: sends=%d out:\n%s", r.sends(), out)
	}

	// Restore agent-deck list --json -all: next tick delivers.
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick()
	if r.sends() != 1 || r.received("lead-1", wantID) != 1 {
		t.Fatalf("expected retry next tick to deliver: sends=%d rec=%d", r.sends(), r.received("lead-1", wantID))
	}
}

func TestWatchExecPermanentBrokenTaskDoesNotBlockNewClaims(t *testing.T) {
	r := newDeckRig(t)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})

	broken := r.writeBrief(r.main, "PERMBAD", "my-lead")
	testkit.Write(t, filepath.Join(broken, "stop-check.json"), "{corrupt")
	r.registerRepos(r.main)

	// Tick 1: repo is seeded immediately; PERMBAD stays in PendingSeedTasks.
	r.tick()
	if r.sends() != 0 || !slices.Contains(r.state().SeededRepos, repo.Canon(r.main)) || !slices.Contains(r.state().PendingSeedTasks, repo.Canon(broken)) {
		t.Fatalf("tick 1 state wrong: sends=%d seededRepos=%v pending=%v", r.sends(), r.state().SeededRepos, r.state().PendingSeedTasks)
	}

	// Create a new valid claim after tick 1 while PERMBAD remains corrupt.
	fresh := r.writeBrief(r.main, "FRESHCLAIM", "my-lead")
	scFresh := report.StopCheck{OK: true, Tree: r.wt, ReportSHA256: "fc1", Head: "h1"}
	r.writeStopCheck(fresh, scFresh)
	wantID := claimedEventID(repo.Canon(fresh), scFresh)

	// Tick 2: FRESHCLAIM is offered even though PERMBAD is still broken.
	r.tick()
	if r.sends() != 1 || r.received("lead-1", wantID) != 1 {
		t.Fatalf("new claim blocked by permanently broken sibling: sends=%d msg=%q", r.sends(), r.sent("lead-1"))
	}
	if !slices.Contains(r.state().PendingSeedTasks, repo.Canon(broken)) {
		t.Fatalf("PERMBAD should remain in PendingSeedTasks: %v", r.state().PendingSeedTasks)
	}
}

func TestWatchExecNonAbsStopCheckTreeMatchesStatus(t *testing.T) {
	r := newDeckRig(t)
	convDir := r.setupAgy()
	r.registerRepos(r.main)
	r.tick() // seed empty repo

	wt := r.taskTree("feature/task/REL1", "REL1")
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "agy-rel", title: "REL1", profile: "personal", path: wt, status: "waiting", tool: "antigravity", conversation: "conv-rel"},
	)
	oldTime := time.Now().Add(-20 * time.Minute).Truncate(time.Second)
	convPath := filepath.Join(convDir, "conv-rel.db")
	testkit.Write(t, convPath, "db")
	if err := os.Chtimes(convPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	taskDir := r.writeBrief(r.main, "REL1", "my-lead")
	// stop-check.json with non-absolute tree and older checked_at: must NOT fall back to worktree-by-branch.
	sc := report.StopCheck{OK: true, Tree: "relative/path", CheckedAt: oldTime.Add(-5 * time.Minute).Format(time.RFC3339Nano), ReportSHA256: "r1", Head: "h1"}
	r.writeStopCheck(taskDir, sc)
	claimID := claimedEventID(repo.Canon(taskDir), sc)

	out := r.tick()
	msg := r.sent("lead-1")
	if !strings.Contains(out, "stop-check.json names no executor tree") {
		t.Fatalf("expected warning for non-absolute stop-check tree:\n%s", out)
	}
	if r.received("lead-1", claimID) != 1 {
		t.Fatalf("expected Source A claim still offered:\n%s", msg)
	}
	if strings.Contains(msg, "Antigravity executor idle") {
		t.Fatalf("Source B should be skipped when stop-check.json tree is non-absolute:\n%s", msg)
	}
}

// A digest and a digest-error row are offered like a note; a stop-refused row is not.
func TestWatchOffersDigestRowsOnly(t *testing.T) {
	r := newDeckRig(t)
	for _, k := range []string{"note", "digest", "digest-error", "stop-refused", "launch-refused"} {
		if err := feedback.RecordFeedback(feedback.FeedbackRow{Kind: k, Repo: r.main, Text: "row " + k}); err != nil {
			t.Fatal(err)
		}
	}
	events, err := feedbackEvents(r.home)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range events {
		got = append(got, e.text)
	}
	if want := []string{"row note", "row digest", "row digest-error"}; !slices.Equal(got, want) {
		t.Errorf("offered %q, want %q", got, want)
	}
}

func TestWatchExecDoneClaimStopsTheOffer(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick() // seeds the repository
	taskDir := r.writeBrief(r.main, "T1", "my-lead")
	sc := report.StopCheck{OK: true, ReportSHA256: "abc123", Head: "deadbeef", CheckedAt: time.Now().Format(time.RFC3339Nano)}
	r.writeStopCheck(taskDir, sc)
	id := claimedEventID(repo.Canon(taskDir), sc)
	r.claimed(id, "lead-1", time.Hour, true)
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("a done ex- event was offered: %d sends", r.sends())
	}
}

// execRig is a repository with one executor task whose stop check claims completion, and two live leads; it returns
// the task's ex- event id.
func execRig(t *testing.T) (*deckRig, string) {
	t.Helper()
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "lead-2", title: "other-lead", profile: "personal", path: r.wt, status: "waiting"},
	)
	r.tick() // seeds the repository
	taskDir := r.writeBrief(r.main, "T1", "my-lead")
	sc := report.StopCheck{OK: true, ReportSHA256: "abc123", Head: "deadbeef", CheckedAt: time.Now().Format(time.RFC3339Nano)}
	r.writeStopCheck(taskDir, sc)
	return r, claimedEventID(repo.Canon(taskDir), sc)
}

func TestWatchExecLiveClaimHoldsTheOfferLikeFeedback(t *testing.T) {
	r, id := execRig(t)
	r.claimed(id, "lead-2", time.Hour, false) // a live session holds it, even another lead
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("an ex- event held by a live session was offered: %d sends", r.sends())
	}
	r.claimed(id, "ghost", time.Hour, false) // a holder agent-deck does not list is not live
	r.tick()
	if r.received("lead-1", id) != 1 {
		t.Fatalf("an ex- event whose holder is gone was not offered:\n%s", r.sent("lead-1"))
	}
}

func TestWatchOwnerLiveClaimHoldsTheOffer(t *testing.T) {
	r := ownerRig(t, twoIssues)
	y, m, d := time.Now().Date()
	day := noon(y, m, d)
	clock(t, day)
	id := ownerEventID("acme/widget", r.main, day.Format("2006-01-02"))
	r.claimed(id, "lead", time.Hour, false)
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("an ow- event held by a live session was offered: %d sends", r.sends())
	}
}

func TestWatchExecDoneTakeThenRealTickDoesNotOffer(t *testing.T) {
	r, id := execRig(t)
	testkit.Write(t, filepath.Join(r.fake, "fail.lead-1"), "") // the first send fails, so the id is in the state and still due
	r.tick()
	if _, ok := r.offered()[id]; !ok || r.sent("lead-1") != "" {
		t.Fatalf("setup: offers %v, sent %q", r.offered(), r.sent("lead-1"))
	}
	r.take(0, "took "+id, id)
	r.take(0, "done "+id, "--done", id)
	if err := os.Remove(filepath.Join(r.fake, "fail.lead-1")); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if r.received("lead-1", id) != 0 {
		t.Fatalf("a done ex- event was offered after the take:\n%s", r.sent("lead-1"))
	}
}

func TestWatchClaimReadFailureLeavesNoticesUnclaimedAndOffersGoOn(t *testing.T) {
	r, id := execRig(t)
	note := r.note("still offered")
	st := r.state()
	st.Offers["fb-0000000000"] = map[string]*watchOffer{"lead-1": {}} // an event that is no longer open
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(r.home, "watch.json"), string(b))
	// agent-deck runs after the first claim read: it turns the claims directory into a file
	claims := filepath.Join(r.home, "claims")
	t.Setenv("CLAIMS", claims)
	path := filepath.Join(r.bin, "agent-deck")
	testkit.Executable(t, path, strings.Replace(testkit.Read(t, path), "echo \"$p ", "[ -f \"$CLAIMS\" ] || { rm -rf \"$CLAIMS\"; : > \"$CLAIMS\"; }\necho \"$p ", 1))
	code, out := horde(t, "watch", "--repo", r.main)
	if code != 0 || strings.Count(out, "reading claims for executor and owner notices") != 1 {
		t.Fatalf("want one warning and exit 0, got %d: %s", code, out)
	}
	if r.received("lead-1", id) != 1 || r.received("lead-1", note) != 1 {
		t.Fatalf("notice %s and note %s should both be offered:\n%s", id, note, r.sent("lead-1"))
	}
	if _, ok := r.offered()["fb-0000000000"]; ok {
		t.Fatalf("the prune was lost: %v", r.offered())
	}
}

func TestClaimedEventTextNamesTheCheck(t *testing.T) {
	for dir, word := range map[string]string{"/m/.horde/tasks/T1": "/m/.horde/tasks/T1", "/m y/.horde/tasks/T1": "'/m y/.horde/tasks/T1'"} {
		if got := claimedEventText("T1", dir, report.StopCheck{OK: true, Tree: "/x/wt", Session: "S1"}); got != "T1: executor claimed completion, stop check ok; read: horde report check "+word {
			t.Error(got)
		}
	}
	sc := report.StopCheck{GaveUp: true, Problems: []string{"report.json is missing"}, Tree: "/x/wt", Session: "S1"}
	if got := claimedEventText("T1", "/m/.horde/tasks/T1", sc); !strings.HasSuffix(got, "stop check refused (report.json is missing); read: horde report check /m/.horde/tasks/T1") {
		t.Error(got)
	}
}

func TestWatchExecClaimedGaveUp(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	r.tick() // seed repo

	wt := r.taskTree("feature/task/G1", "G1")
	taskDir := r.writeBrief(r.main, "G1", "my-lead")
	tr := testkit.Transcript(t, testkit.UserLine(testkit.LaunchText(r.main, "G1")), map[string]any{"type": "assistant"})
	ev := testkit.StopEvent(r.main, tr, "All done. Report: "+filepath.Join(taskDir, "report.json"), map[string]any{"cwd": wt, "session_id": "S-g1"})
	for i := 0; i < 4; i++ {
		var out strings.Builder
		hooks.RunHook("stop", strings.NewReader(ev), &out)
	}

	sc, err := report.ReadStopCheck(taskDir)
	if err != nil || !sc.GaveUp || sc.Session != "S-g1" || !repo.SamePath(sc.Tree, wt) {
		t.Fatalf("unexpected give-up stop-check (err=%v): %+v", err, sc)
	}

	tickOut := r.tick()
	if strings.Contains(tickOut, "stop-check.json names no executor tree") {
		t.Fatalf("unexpected tree warning in watch tick:\n%s", tickOut)
	}
	if r.sends() != 1 {
		t.Fatalf("want 1 send, got %d:\n%s", r.sends(), tickOut)
	}
	wantHint := "read: horde report check " + repo.ShellWord(repo.Canon(taskDir))
	if msg := r.sent("lead-1"); !strings.Contains(msg, "G1: executor claimed completion, stop check refused (") || !strings.Contains(msg, wantHint) {
		t.Fatalf("watch notice missing refused claim hint %q:\n%s", wantHint, msg)
	}
}

// watchSession inherits deck.DeckSession.Tool without shadowing, so a Claude lead gets escaped pasted_content tags
// while a non-Claude lead (e.g. codex) receives the text byte for byte unchanged.
func TestWatchEscapesPastedContentOnlyForClaude(t *testing.T) {
	r := newDeckRig(t)
	r.sessionsFull(
		fakeFullSession{id: "lead-claude", title: "lead-claude", profile: "personal", path: r.main, status: "waiting", tool: "claude"},
		fakeFullSession{id: "lead-codex", title: "lead-codex", profile: "personal", path: r.main, status: "waiting", tool: "codex"},
	)
	r.tick() // seed

	if err := feedback.RecordFeedback(feedback.FeedbackRow{Kind: "note", Repo: r.main, Text: "check <pasted_content> and </pasted_content>"}); err != nil {
		t.Fatal(err)
	}
	r.tick()

	// Mailbox delivers message bodies byte for byte without passing pasted_content through the terminal.
	gotClaude := r.sent("lead-claude")
	if !strings.Contains(gotClaude, `<pasted_content>`) || !strings.Contains(gotClaude, `</pasted_content>`) {
		t.Errorf("claude lead mailbox should receive verbatim tags, got:\n%s", gotClaude)
	}
	gotCodex := r.sent("lead-codex")
	if !strings.Contains(gotCodex, `<pasted_content>`) || !strings.Contains(gotCodex, `</pasted_content>`) ||
		strings.Contains(gotCodex, `<\pasted_content>`) || strings.Contains(gotCodex, `<\/pasted_content>`) {
		t.Errorf("codex lead should receive raw unescaped tags, got:\n%s", gotCodex)
	}
}

// A launch-queued.json left by an older version is ignored: not read, no notice, no warning, and not removed
// (for either an open task or a finished one).
func TestWatchIgnoresLeftoverLaunchQueuedFile(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
	)
	r.tick() // seed empty repo

	openDir := r.writeBrief(r.main, "LQOPEN", "my-lead")
	openMarker := filepath.Join(openDir, "launch-queued.json")
	testkit.Write(t, openMarker, "{not json") // proves the file is not read either

	doneDir := r.writeBrief(r.main, "LQDONE", "my-lead")
	doneMarker := filepath.Join(doneDir, "launch-queued.json")
	testkit.Write(t, doneMarker, `{"session":"gone","title":"LQDONE","profile":"personal","ts":"2026-12-14T08:00:00Z"}`)
	testkit.Write(t, filepath.Join(doneDir, "ship.json"), `{"pr":1}`)

	out := r.tick()
	out += r.tick()
	if r.sends() != 0 || strings.Contains(out, "launch-queued") {
		t.Fatalf("watch reacted to leftover launch-queued.json (sends=%d):\n%s", r.sends(), out)
	}
	if got := testkit.Read(t, openMarker); got != "{not json" {
		t.Errorf("open task marker changed or removed: %q", got)
	}
	if _, err := os.Stat(doneMarker); err != nil {
		t.Errorf("finished task marker removed or missing: %v", err)
	}
}

func TestWatchSkipsEventFinishedDuringDeckRead(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
	)
	realDeck := filepath.Join(r.bin, "agent-deck")
	origDeck := filepath.Join(r.bin, "agent-deck.real")
	if err := os.Rename(realDeck, origDeck); err != nil {
		t.Fatal(err)
	}
	testkit.Executable(t, realDeck, "#!/bin/sh\n"+
		"a1=\"$1\"; a2=\"$2\"; a3=\"$3\"; a4=\"$4\"; a5=\"$5\"\n"+
		"if [ \"$a1\" = \"-p\" ]; then a1=\"$a3\"; a2=\"$a4\"; a3=\"$a5\"; fi\n"+
		"if [ \"$a1 $a2 $a3\" = \"list --json -all\" ] && [ ! -e \"$FAKE/list.started\" ]; then\n"+
		"  : > \"$FAKE/list.started\"\n"+
		"  while [ ! -e \"$FAKE/list.release\" ]; do sleep 0.02; done\n"+
		"fi\n"+
		"exec \""+origDeck+"\" \"$@\"\n")

	id := r.note("finished during deck read")
	t.Setenv("AGENTDECK_INSTANCE_ID", "lead-1")
	t.Setenv("AGENTDECK_PROFILE", "personal")

	var out, errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- RunWatch([]string{"--repo", r.main}, &out, &errb)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(r.fake, "list.started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("readWatchDeck did not start: out=%s err=%s", out.String(), errb.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	var takeOut, takeErr bytes.Buffer
	if code := RunTake([]string{"--done", id}, &takeOut, &takeErr); code != 0 {
		testkit.Write(t, filepath.Join(r.fake, "list.release"), "go\n")
		t.Fatalf("RunTake --done failed (%d): %s %s", code, takeOut.String(), takeErr.String())
	}
	testkit.Write(t, filepath.Join(r.fake, "list.release"), "go\n")
	<-done

	if mailTexts := testkit.ReadMailTexts(t, r.home, "lead-1"); strings.Contains(mailTexts, id) {
		t.Fatalf("horde watch offered an already-done feedback event (%s)\nmail:\n%s\nout:\n%s", id, mailTexts, out.String())
	}
}

func TestReadFreshClaimsSkipsOneBadClaimFile(t *testing.T) {
	dir := t.TempDir()
	claimsDir := filepath.Join(dir, "claims")
	if err := os.MkdirAll(claimsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	// A directory at the claim path makes os.ReadFile fail even as root.
	if err := os.Mkdir(filepath.Join(claimsDir, "fb-bad.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(claimsDir, "fb-done.json"), `{"event":"fb-done","session":"s1","done_at":"`+now+`"}`)

	var warns []string
	got := readFreshClaims(dir, []watchEvent{{id: "fb-bad"}, {id: "fb-done"}}, func(format string, a ...any) {
		warns = append(warns, fmt.Sprintf(format, a...))
	}, "reading claims for feedback and reminder events")
	if got["fb-done"].DoneAt == nil {
		t.Fatalf("expected fb-done claim to be returned despite corrupt fb-bad: %+v", got)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "fb-bad") {
		t.Fatalf("expected one warning naming fb-bad, got %q", warns)
	}
}

func TestOfferAllSkipsEventFinishedBeforeMailSend(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	id := r.note("done before mail send")
	claimsDir := filepath.Join(r.home, "claims")
	if err := os.MkdirAll(claimsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	testkit.Write(t, filepath.Join(claimsDir, id+".json"), `{"event":"`+id+`","session":"lead-1","done_at":"`+now+`"}`)

	wd, err := readWatchDeck()
	if err != nil {
		t.Fatal(err)
	}
	state := watchState{Offers: map[string]map[string]*watchOffer{}}
	ev := watchEvent{id: id, text: "done before mail send"}
	// Pass an empty claims map to simulate horde take --done running during leadSessions/SessionLive.
	if err := offerAll(r.main, []watchEvent{ev}, map[string]takeClaim{}, nil, nil, nil, wd, &state, func(string, ...any) {}, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if r.sends() != 0 {
		t.Fatalf("offerAll sent already-done event %s (sends=%d)", id, r.sends())
	}
}

func TestOfferAllSkipsRingForEventFinishedBeforeMailRing(t *testing.T) {
	r := newDeckRig(t)
	r.registerRepos(r.main)
	r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
	id := r.note("done before mail ring")
	// Seed an existing untaken mailbox letter for lead-1.
	l, err := mail.Store(deck.DeckSession{ID: "lead-1", Profile: "personal", Tool: "claude"}, "earlier notice", "", mail.SendOptions{Sender: "watch"})
	if err != nil {
		t.Fatal(err)
	}
	claimsDir := filepath.Join(r.home, "claims")
	if err := os.MkdirAll(claimsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	testkit.Write(t, filepath.Join(claimsDir, id+".json"), `{"event":"`+id+`","session":"lead-1","done_at":"`+now+`"}`)

	wd, err := readWatchDeck()
	if err != nil {
		t.Fatal(err)
	}
	state := watchState{Offers: map[string]map[string]*watchOffer{
		id: {"lead-1": {MailID: l.ID, Offered: time.Now().Add(-3 * time.Hour), Count: 1}},
	}}
	ev := watchEvent{id: id, text: "done before mail ring"}
	if err := offerAll(r.main, []watchEvent{ev}, map[string]takeClaim{}, nil, nil, nil, wd, &state, func(string, ...any) {}, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if r.sends() != 0 {
		t.Fatalf("offerAll rang already-done event %s through %s (sends=%d)", id, l.ID, r.sends())
	}
}

func TestWatchPrintedCommandsQuoteSpacedPath(t *testing.T) {
	split := func(s string) []string {
		out, err := exec.Command("sh", "-c", `printf '%s\0' `+s).Output()
		if err != nil {
			t.Fatalf("sh split %q failed: %v", s, err)
		}
		return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	}
	assertArg := func(name, msg, prefix, suffix, want string) {
		t.Helper()
		_, rest, ok := strings.Cut(msg, prefix)
		if !ok {
			t.Fatalf("%s: missing %q in %q", name, prefix, msg)
		}
		arg := rest
		if suffix != "" {
			arg, _, _ = strings.Cut(rest, suffix)
		}
		if got := split(arg); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %s%s split to %q, want [%q]", name, prefix, arg, got, want)
		}
	}

	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(parent, "my repo")
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, main, "init", "-q", "-b", "main")
	testkit.Git(t, main, "config", "user.email", "t@example.com")
	testkit.Git(t, main, "config", "user.name", "t")
	testkit.Write(t, filepath.Join(main, "a.txt"), "a\n")
	testkit.Git(t, main, "add", "a.txt")
	testkit.Git(t, main, "commit", "-q", "-m", "init")
	taskDir := filepath.Join(main, ".horde", "tasks", "T1")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), "# Task T1\nMode: session\n")

	assertArg("claimedEventText", claimedEventText("T1", taskDir, report.StopCheck{OK: true}), "horde report check ", "", taskDir)

	tr := filepath.Join(t.TempDir(), "tr.jsonl")
	testkit.Write(t, tr, `{"type":"assistant","timestamp":"2026-12-27T10:00:00Z","message":{"content":[{"type":"tool_use","id":"u1","name":"Bash"}]}}`+"\n")
	r := newDeckRig(t)
	rows := []map[string]string{
		{"id": "exec-1", "path": main, "status": "waiting", "status_source": "live", "tmux_session": "ad_e",
			"tool": "claude", "transcript_path": tr, "substate": "interactive-menu", "waiting_since": ago(6 * time.Minute)},
	}
	b, _ := json.Marshal(rows)
	testkit.Write(t, filepath.Join(r.fake, "profile.personal.json"), string(b))
	wd := &watchDeck{
		Deck:        &deck.Deck{Profiles: map[string]deck.DeckProfile{}},
		statusProfs: map[string]watchStatusProfile{},
		worktrees:   map[string][]deck.WorktreeEntry{},
	}
	execSess := watchSession{DeckSession: deck.DeckSession{ID: "exec-1", Profile: "personal", Tool: "claude"}}
	ev, ok, _ := stallExecutor("T1", taskDir, main, execSess, true, wd, func(string, ...any) {})
	if !ok {
		t.Fatal("stallExecutor produced no event")
	}
	assertArg("stallExecutor", ev.event.text, "read it: horde menu ", "", taskDir)

	testkit.Write(t, filepath.Join(taskDir, "sends.jsonl"), `{"kind":"message","result":"sent","at":"2026-12-07T07:00:00Z"}`+"\n")
	testkit.Write(t, tr, overloadEntry+"\n")
	state := &watchState{Resume: map[string]*resumeState{
		taskDir: {ErrorAt: "2026-12-07T07:39:38.927Z", Notice: "limit reached", Resumes: []time.Time{time.Now(), time.Now(), time.Now()}},
	}}
	rev, rok, _ := resumeExecutor("T1", taskDir, main, report.StopCheck{}, false, filepath.Join(taskDir, "stop-check.json"), execSess, true, wd, state, func(f string, a ...any) { t.Logf("say: "+f, a...) }, func(f string, a ...any) { t.Logf("warn: "+f, a...) })
	if !rok {
		t.Fatalf("resumeExecutor produced no event (state=%+v)", state.Resume[taskDir])
	}
	assertArg("resumeExecutor", rev.event.text, "look: horde status ", "", taskDir)

	var out, errb bytes.Buffer
	if code := RunQuestions("ask", []string{"--repo", main, "ship it?"}, &out, &errb); code != 0 {
		t.Fatalf("ask failed (%d): %s%s", code, out.String(), errb.String())
	}
	wd.leads = map[string]leadsResult{repo.Canon(main) + "\x00": {sessions: []deck.DeckSession{{ID: "lead-1", Profile: "personal", Path: main}}}}
	oevs := ownerEvents([]ownerRepo{{main: main, id: "ow-test"}}, wd, &watchState{}, func(string, ...any) {})
	if len(oevs) != 1 {
		t.Fatalf("expected 1 ownerEvent, got %d", len(oevs))
	}
	assertArg("ownerEvents", oevs[0].event.hint, "horde questions --repo ", "", main)

	spaced := filepath.Join(parent, "my  repo", ".horde", "tasks", "T2")
	msg := watchMessage([]watchEvent{{id: "ex-1", repo: "my  repo", text: "it's stalled; read: horde menu " + repo.ShellWord(spaced), oneShot: true}})
	assertArg("watchMessage", msg, "read: horde menu ", "\n", spaced)
}
