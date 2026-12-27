package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// ownerRig is a deckRig whose repository has a GitHub origin, is registered, has one live lead, and has a fake gh
// first on PATH. gh prints $FAKE/gh.<owner>_<repo> (a JSON list) and logs each call.
func ownerRig(t *testing.T, issues string) *deckRig {
	t.Helper()
	r := newDeckRig(t)
	testkit.Git(t, r.main, "remote", "add", "origin", "git@github.com:acme/widget.git")
	r.registerRepos(r.main)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	path := filepath.Join(r.bin, "gh")
	t.Setenv("GH_HINT", ghHint)
	testkit.Executable(t, path, "#!/bin/sh\n"+ghHintSh+`echo "$*" >> "$FAKE/gh.log"
[ ! -e "$FAKE/gh.hang" ] || exec sleep 30
[ ! -e "$FAKE/gh.fail" ] || { echo "gh auth login required" >&2; exit 4; }
cat "$FAKE/gh.$(echo "$4" | tr / _)"
`)
	r.ghIssues("acme/widget", issues)
	return r
}

func (r *deckRig) ghIssues(slug, json string) {
	testkit.Write(r.t, filepath.Join(r.fake, "gh."+strings.ReplaceAll(slug, "/", "_")), json)
}

func (r *deckRig) ghCalls() int {
	b, _ := os.ReadFile(filepath.Join(r.fake, "gh.log"))
	return strings.Count(string(b), "\n")
}

// clock moves the owner-issues clock to now, until the test ends.
func clock(t *testing.T, now time.Time) {
	t.Helper()
	old := ownerNow
	t.Cleanup(func() { ownerNow = old })
	ownerNow = func() time.Time { return now }
}

const twoIssues = `[{"number":61,"title":"second question","updatedAt":"x"},{"number":60,"title":"first question","updatedAt":"x"}]`

// noon puts a day clear of any midnight and of a 23 or 25 hour DST day.
func noon(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 12, 0, 0, 0, time.Local) }

func TestWatchOwnerIssuesOncePerDay(t *testing.T) {
	r := ownerRig(t, twoIssues)
	y, m, d := time.Now().Date()
	day := noon(y, m, d)
	clock(t, day)
	out := r.tick()
	id := ownerEventID("acme/widget", r.main, day.Format("2006-01-02"))
	want := "[horde watch] automatic notice, not from the owner\n" +
		"Waiting for the owner (1):\n" +
		id + "  acme/widget  2 issue(s) wait for the owner: acme/widget#60 first question; acme/widget#61 second question\n" +
		"    list: gh issue list -R acme/widget --label owner\n"
	if r.sends() != 1 || r.sent("lead") != want {
		t.Fatalf("sends %d, got:\n%s\ntick:\n%s", r.sends(), r.sent("lead"), out)
	}
	if !strings.Contains(r.ghLog(), "issue list -R acme/widget --label owner --state open") {
		t.Errorf("gh called as:\n%s", r.ghLog())
	}
	r.tick() // the delivery is proven now; nothing more today, and gh is not asked again
	r.tick()
	if r.sends() != 1 || r.ghCalls() != 1 {
		t.Fatalf("same day: %d sends, %d gh calls", r.sends(), r.ghCalls())
	}
	next := noon(y, m, d+1) // the next local day
	clock(t, next)
	r.tick()
	if r.sends() != 2 || r.received("lead", ownerEventID("acme/widget", r.main, next.Format("2006-01-02"))) != 1 {
		t.Fatalf("next day: %d sends:\n%s", r.sends(), r.sent("lead"))
	}
	if len(r.state().OwnerDays) != 2 {
		t.Errorf("state: %v", r.state().OwnerDays)
	}
	clock(t, noon(y, m, d+2)) // two days on, the first id has left the state, yesterday's stays
	r.ghIssues("acme/widget", "[]")
	r.tick()
	st := r.state()
	_, yesterday := st.Offers[ownerEventID("acme/widget", r.main, next.Format("2006-01-02"))]
	if _, ok := st.Offers[id]; ok || !yesterday || len(st.OwnerDays) != 1 {
		t.Errorf("old ids stay: offers %v days %v", st.Offers, st.OwnerDays)
	}
}

func (r *deckRig) ghLog() string {
	b, _ := os.ReadFile(filepath.Join(r.fake, "gh.log"))
	return string(b)
}

func TestWatchOwnerEmptyListGivesNothing(t *testing.T) {
	r := ownerRig(t, "[]")
	r.tick()
	r.tick() // not asked again within 30 minutes
	if r.sends() != 0 || r.ghCalls() != 1 {
		t.Fatalf("%d sends, %d gh calls", r.sends(), r.ghCalls())
	}
	r.ghIssues("acme/widget", twoIssues) // an issue labelled later today is announced after the recheck time
	r.age(31 * time.Minute)
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("%d sends", r.sends())
	}
}

func TestWatchOwnerGithubSlugInsteadOfRewrite(t *testing.T) {
	r := ownerRig(t, "[]")
	testkit.Git(t, r.main, "remote", "set-url", "origin", "https://github.com/octocat/hello-world.git")
	testkit.Git(t, r.main, "config", "url.git@mirror.example:.insteadOf", "https://github.com/")

	if got := githubSlug(r.main); got != "octocat/hello-world" {
		t.Fatalf("githubSlug hid configured GitHub origin rewritten by insteadOf: got %q, want %q", got, "octocat/hello-world")
	}

	// Alias rewritten to github.com still resolves via insteadOf.
	aliasRepo, _ := testkit.Repo(t)
	testkit.Git(t, aliasRepo, "remote", "add", "origin", "ghalias:octocat/alias-repo.git")
	testkit.Git(t, aliasRepo, "config", "url.git@github.com:.insteadOf", "ghalias:")
	if got := githubSlug(aliasRepo); got != "octocat/alias-repo" {
		t.Fatalf("githubSlug failed to resolve insteadOf to github.com: got %q, want %q", got, "octocat/alias-repo")
	}

	// Non-GitHub origin and missing origin stay "".
	otherRepo, _ := testkit.Repo(t)
	if got := githubSlug(otherRepo); got != "" {
		t.Fatalf("githubSlug with no origin: got %q, want %q", got, "")
	}
	testkit.Git(t, otherRepo, "remote", "add", "origin", "https://gitlab.example/acme/repo.git")
	if got := githubSlug(otherRepo); got != "" {
		t.Fatalf("githubSlug with non-GitHub origin: got %q, want %q", got, "")
	}
}

func TestWatchOwnerGhFailureWarnsAndTickContinues(t *testing.T) {
	r := ownerRig(t, twoIssues)
	testkit.Write(t, filepath.Join(r.fake, "gh.fail"), "")
	note := r.note("a note")
	out := r.tick()
	if !strings.Contains(out, "owner issues of acme/widget") || !strings.Contains(out, "gh auth login required") {
		t.Errorf("no warning:\n%s", out)
	}
	if r.sends() != 1 || r.received("lead", note) != 1 || strings.Contains(r.sent("lead"), "Waiting for the owner") {
		t.Fatalf("the note must still go out alone:\n%s", r.sent("lead"))
	}
	r.ghIssues("acme/widget", "not json")
	t.Setenv("GH_HINT", "") // the named output starts with the answer itself
	if err := os.Remove(filepath.Join(r.fake, "gh.fail")); err != nil {
		t.Fatal(err)
	}
	if r.tick(); r.ghCalls() != 1 {
		t.Fatalf("a failed check is not repeated within 30 minutes: %d gh calls", r.ghCalls())
	}
	r.age(31 * time.Minute)
	if out := r.tick(); !strings.Contains(out, "owner issues of acme/widget: gh issue list -R acme/widget") || !strings.Contains(out, `"not json`) || r.sends() != 1 {
		t.Fatalf("bad JSON: %d sends:\n%s", r.sends(), out)
	}
}

func TestWatchOwnerSkipsRepoWithoutGitHubOrigin(t *testing.T) {
	r := ownerRig(t, twoIssues)
	testkit.Git(t, r.main, "remote", "set-url", "origin", "https://gitlab.com/acme/widget.git")
	out := r.tick()
	if r.sends() != 0 || r.ghCalls() != 0 || strings.Contains(out, "owner issues") {
		t.Fatalf("%d sends, %d gh calls:\n%s", r.sends(), r.ghCalls(), out)
	}
	testkit.Git(t, r.main, "remote", "remove", "origin") // no origin at all
	if out := r.tick(); r.ghCalls() != 0 || strings.Contains(out, "owner issues") {
		t.Fatalf("no origin:\n%s", out)
	}
}

func TestWatchOwnerEachRepoGetsItsOwnEventForItsOwnLeads(t *testing.T) {
	r := ownerRig(t, twoIssues)
	other, _ := testkit.Repo(t)
	testkit.Git(t, other, "remote", "add", "origin", "https://github.com/acme/gadget")
	r.registerRepos(r.main, other)
	r.ghIssues("acme/gadget", `[{"number":7,"title":"gadget question"}]`)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"}, fakeSession{"lead2", "personal", other, "waiting"})
	r.tick()
	if r.sends() != 2 || strings.Contains(r.sent("lead"), "gadget") || strings.Contains(r.sent("lead2"), "widget") ||
		!strings.Contains(r.sent("lead2"), "1 issue(s) wait for the owner: acme/gadget#7 gadget question") {
		t.Fatalf("lead:\n%s\nlead2:\n%s", r.sent("lead"), r.sent("lead2"))
	}
}

func TestWatchOwnerTextCutsTitlesAndCountsTheRest(t *testing.T) {
	var issues []ownerIssue
	for i := 1; i <= 8; i++ {
		issues = append(issues, ownerIssue{Number: i, Title: strings.Repeat("я", 70)})
	}
	text := ownerEventText("o/r", issues)
	want := "8 issue(s) wait for the owner: "
	for i := 1; i <= 5; i++ {
		want += fmt.Sprintf("o/r#%d %s; ", i, strings.Repeat("я", 60))
	}
	if text != want+"and 3 more" {
		t.Fatalf("got %q", text)
	}
	if got := ownerEventText("o/r", issues[:5]); strings.Contains(got, "more") {
		t.Errorf("exactly five: %q", got)
	}
	full := make([]ownerIssue, ownerLimit)
	for i := range full {
		full[i] = ownerIssue{Number: i + 1, Title: "t"}
	}
	if got := ownerEventText("o/r", full); !strings.HasPrefix(got, "100+ issue(s) wait for the owner: o/r#1 t;") || !strings.HasSuffix(got, "and 95+ more") {
		t.Errorf("a full answer may be longer: %q", got)
	}
}

func TestWatchOwnerMessageKeepsItsOwnHeading(t *testing.T) {
	msg := watchMessage([]watchEvent{
		{id: "fb-1", repo: "main", text: "a note"},
		{id: "ow-1", repo: "acme/widget", text: "1 issue(s) wait for the owner: #1 x", hint: "gh issue list -R acme/widget --label owner", owner: true},
	})
	i, j := strings.Index(msg, "take one"), strings.Index(msg, "Waiting for the owner (1):")
	if i < 0 || j < i || strings.Count(msg, "take one") != 1 {
		t.Fatalf("%s", msg)
	}
}

func TestGithubOrigins(t *testing.T) {
	for url, want := range map[string][]string{
		"git@github.com:acme/widget.git":             {"acme", "widget"},
		"https://github.com/acme/widget":             {"acme", "widget"},
		"https://github.com/acme/widget.git/":        {"acme", "widget"},
		"ssh://git@github.com/acme/wid.get.git":      {"acme", "wid.get"},
		"https://user@github.com/acme/widget.git":    {"acme", "widget"},
		"https://gitlab.com/acme/widget.git":         nil,
		"git@notgithub.com:acme/widget.git":          nil,
		"https://github.com.evil.example/acme/w.git": nil,
	} {
		m := githubOriginRe.FindStringSubmatch(url)
		if want == nil && m != nil || want != nil && (m == nil || m[1] != want[0] || m[2] != want[1]) {
			t.Errorf("%s: %v, want %v", url, m, want)
		}
	}
}

func TestWatchOwnerNoLiveLeadAsksNoGh(t *testing.T) {
	r := ownerRig(t, twoIssues)
	r.sessions() // nobody is live
	r.tick()
	if r.sends() != 0 || r.ghCalls() != 0 {
		t.Fatalf("%d sends, %d gh calls", r.sends(), r.ghCalls())
	}
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"})
	r.tick() // the lead came, but the repository was looked at a moment ago
	if r.ghCalls() != 0 {
		t.Fatalf("%d gh calls", r.ghCalls())
	}
	r.age(31 * time.Minute)
	r.tick()
	if r.sends() != 1 || r.ghCalls() != 1 {
		t.Fatalf("%d sends, %d gh calls", r.sends(), r.ghCalls())
	}
}

func TestWatchOwnerTwoCheckoutsOfOneOriginEachGetTheirEvent(t *testing.T) {
	r := ownerRig(t, twoIssues)
	other, _ := testkit.Repo(t)
	testkit.Git(t, other, "remote", "add", "origin", "git@github.com:acme/widget.git")
	r.registerRepos(r.main, other)
	r.sessions(fakeSession{"lead", "personal", r.main, "waiting"}, fakeSession{"lead2", "personal", other, "waiting"})
	r.tick()
	if r.sends() != 2 || !strings.Contains(r.sent("lead"), "Waiting for the owner") || !strings.Contains(r.sent("lead2"), "Waiting for the owner") {
		t.Fatalf("%d sends:\n%s\n%s", r.sends(), r.sent("lead"), r.sent("lead2"))
	}
	if ownerEventID("acme/widget", r.main, "d") == ownerEventID("acme/widget", other, "d") {
		t.Error("ids are equal")
	}
}

func TestWatchOwnerPhaseHasAnOverallBudget(t *testing.T) {
	oldT, oldB := ghTimeout, ownerBudget
	t.Cleanup(func() { ghTimeout, ownerBudget = oldT, oldB })
	ghTimeout, ownerBudget = 4*time.Second, 8*time.Second // four seconds for each call to start on a busy machine
	r := ownerRig(t, twoIssues)
	sessions := []fakeSession{{"lead", "personal", r.main, "waiting"}}
	repos := []string{r.main}
	for i, slug := range []string{"b", "c", "d"} {
		dir, _ := testkit.Repo(t)
		testkit.Git(t, dir, "remote", "add", "origin", "git@github.com:acme/"+slug+".git")
		repos = append(repos, dir)
		sessions = append(sessions, fakeSession{fmt.Sprintf("lead%d", i), "personal", dir, "waiting"})
	}
	r.registerRepos(repos...)
	r.sessions(sessions...)
	testkit.Write(t, filepath.Join(r.fake, "gh.hang"), "")
	start := time.Now()
	out := r.tick()
	if time.Since(start) > 28*time.Second || r.ghCalls() != 2 || !strings.Contains(out, "budget is spent") {
		t.Fatalf("%v, %d gh calls:\n%s", time.Since(start), r.ghCalls(), out)
	}
	// The first call ran and failed (marked); the second was cut by the budget (not marked); the rest never started.
	if checked := r.state().OwnerChecked; len(checked) != 1 || checked[r.main].IsZero() {
		t.Fatalf("owner_checked: %v", checked)
	}
}

// leadSessions warns about a session it cannot judge; the tick asks for the leads of one repository only once.
func TestWatchOwnerLeadLookupWarnsOncePerTick(t *testing.T) {
	r := ownerRig(t, twoIssues)
	r.sessions(fakeSession{"lead", "personal", r.main, "running@cached"})
	testkit.Write(t, filepath.Join(r.fake, "tmux.broken"), "") // a cached status is checked against tmux, which is broken
	r.note("a note")                                           // the feedback offer asks for the leads of the same repository
	out := r.tick()
	if n := strings.Count(out, "skipped lead"); n != 1 {
		t.Fatalf("%d warnings:\n%s", n, out)
	}
}

func TestWatchPlistHasGhDirectory(t *testing.T) {
	r := newDeckRig(t)
	ghDir := t.TempDir()
	testkit.Executable(t, filepath.Join(ghDir, "gh"), "#!/bin/sh\n")
	t.Setenv("PATH", ghDir+":"+os.Getenv("PATH"))
	code, out := horde(t, "watch", "--plist", "--repo", r.main)
	if code != 0 || !strings.Contains(out, "<string>"+ghDir) && !strings.Contains(out, ":"+ghDir+":") {
		t.Fatalf("%d, no gh dir %s in:\n%s", code, ghDir, out)
	}
}

func TestWatchOwnerDoneClaimStopsTheOffer(t *testing.T) {
	r := ownerRig(t, twoIssues)
	y, m, d := time.Now().Date()
	day := noon(y, m, d)
	clock(t, day)
	r.claimed(ownerEventID("acme/widget", r.main, day.Format("2006-01-02")), "lead", time.Hour, true)
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("a done ow- event was offered: %d sends", r.sends())
	}
}

// ghHint is the block gh 2.106 prints on stderr beside its answer when it runs under an agent (CLAUDECODE or
// AI_AGENT set), as seen 2026-12-09. The fake gh prints $GH_HINT before and after its answer on stdout and stderr both,
// so a parser that read either stream raw, or stdout past its JSON document, would take it as data.
const ghHint = "hint: if you need to wait for this pull request to be reviewed, merged, or closed before continuing, use this instead of polling:\n    gh event listen --resource https://github.com/o/r/pull/7 --event com.github.pull_request.review.submitted.v1,com.github.pull_request.state.changed.v1\n  - It prints the first event as a JSON line on stdout and exits; run it again to wait for the next one.\n  - Add `--timeout` to stop waiting after a while, for example `--timeout 30m`; it then exits with status 8.\n  - Events carry no details; read the pull request to see what changed.\n  - It misses changes made before it starts, so read the pull request once it is running.\n  - See `gh event listen --help` for other event types.\n  - Event subscriptions are in preview and may not be enabled for your account."

// ghHintSh is the fake gh's first line: the hint block around everything the fake prints, also on a non-zero exit.
const ghHintSh = `[ -z "$GH_HINT" ] || { printf '%s\n' "$GH_HINT"; printf '%s\n' "$GH_HINT" >&2; trap 'printf "%s\n" "$GH_HINT"; printf "%s\n" "$GH_HINT" >&2' EXIT; }
`

// The rig prints the hint block around every gh answer; the event is the same without it.
func TestWatchOwnerGhHintBlockChangesNothing(t *testing.T) {
	var sent [2]string
	for i, variant := range []string{"plain", "hint"} {
		t.Run(variant, func(t *testing.T) {
			r := ownerRig(t, twoIssues)
			if variant == "plain" {
				t.Setenv("GH_HINT", "")
			}
			y, m, d := time.Now().Date()
			clock(t, noon(y, m, d))
			r.tick()
			if r.sends() != 1 {
				t.Fatalf("%d sends", r.sends())
			}
			_, sent[i], _ = strings.Cut(r.sent("lead"), "acme/widget")
		})
	}
	if sent[0] == "" || sent[0] != sent[1] {
		t.Errorf("plain and hint differ:\n%s\n---\n%s", sent[0], sent[1])
	}
}

// ghJSON takes the first whole JSON value that starts a line, whatever surrounds it, and names the call otherwise.
func TestGhJSONTakesTheDocument(t *testing.T) {
	hint := "hint: if you need to wait for this pull request to be reviewed, merged, or closed before continuing, use this instead of polling:\n" +
		"    gh event listen --resource https://github.com/o/r/pull/7 --event x\n  - It prints the first event as a JSON line on stdout and exits."
	for name, in := range map[string]string{
		"plain":            `{"a":1}`,
		"hint around":      hint + "\n" + `{"a":1}` + "\n" + hint + "\n",
		"notice line":      "[notice] gh is updating\n" + `{"a":1}` + "\n",
		"several lines":    "{\n  \"a\": 1\n}\n",
		"trailing garbage": `{"a":1}` + "\n[not json\n",
	} {
		var v struct{ A int }
		if err := ghJSON(in, &v, "pr", "view", "7"); err != nil || v.A != 1 {
			t.Errorf("%s: %v %+v", name, err, v)
		}
	}
	for name, in := range map[string]string{"empty": "", "hint only": hint, "cut": `{"a":`, "notice only": "[notice] x\n", "wrong type": `{"a":"x"}`} {
		var v struct{ A int }
		err := ghJSON(in, &v, "pr", "view", "7")
		if err == nil || !strings.Contains(err.Error(), "gh pr view 7: unreadable answer") || !strings.Contains(err.Error(), strconv.Quote(in[:min(len(in), 200)])) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
