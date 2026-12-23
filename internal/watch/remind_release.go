package watch

// Reminders fired by the next release of a repository: `horde remind --on-release` records the commit a release must
// contain and the newest release at that time; `horde watch` reads origin's tags at most once an hour per repository
// with waiting reminders, and a release (a <prefix>X.Y.Z tag, prefix from profile.md's Release tags, default v,
// semver-greater than the baseline that contains the commit) gives one notice per repository to the tasks' leads. A
// reminder is fired (a kindFired row) only once a delivery is proven: agent-deck answered landed (watchOffer.Proven).
// A notice that ends unproven for every lead is not the end: the next release replaces it with fresh offers.
//
// Limits: with several leads one proven delivery fires the check, since every lead gets the whole notice. The commit is
// looked for by ancestry only, so a dev branch squashed or rebased into the release branch needs --commit <commit on
// the release branch>; what can be seen of that at recording is refused or named (remindOnRelease).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const (
	releaseRecheck = time.Hour        // between two tag reads of one repository
	releaseGit     = 30 * time.Second // one git call of the watch tick
	onReleaseUsage = "usage: horde remind --on-release <repo dir> [--task <task dir>] [--commit <sha>] <text...>"
)

// releasePending is a release notice offered and not yet proven delivered: the reminders it fires.
type releasePending struct {
	Event string   `json:"event"`
	Tag   string   `json:"tag"`
	IDs   []string `json:"ids"`
	// Tags: the release of a check merged in from an earlier notice, when older than Tag
	Tags map[string]string `json:"tags,omitempty"`
	// Spent: at the last tick with a live lead, each of them had had its offers and nothing was in flight (noteSpent)
	Spent bool `json:"spent,omitempty"`
}

// tagOf is the release that fired the check id: its own one from an earlier notice, else the notice's.
func (p *releasePending) tagOf(id string) string {
	if t := p.Tags[id]; t != "" {
		return t
	}
	return p.Tag
}

// releaseEvent is one repository's notice and the task dirs whose leads receive it (none: the repository's leads).
type releaseEvent struct {
	event    watchEvent
	repoMain string
	taskDirs []string
	noTask   bool
	tagsRead bool // this tick read the repository's tags: the hourly one, which may warn
}

// releaseTag is a release on origin. commit is the id origin gives (peeled for an annotated tag), so a local tag of
// that name that points elsewhere changes nothing.
type releaseTag struct {
	name, commit, prefix string
}

// newer: a tag that does not parse with the present prefix (Release tags changed since) is nothing to beat.
func (r releaseTag) newer(tag string) bool {
	old, ok := repo.ParseSemverPrefix(tag, r.prefix)
	own, _ := repo.ParseSemverPrefix(r.name, r.prefix)
	return !ok || own.Greater(old)
}

// remindOnRelease records a check. It refuses what can never fire or needs no waiting: a shipped head that neither the
// effective base nor the default branch of origin holds, a stop check whose tree was dirty, a commit the newest release
// already holds. A commit that may still be squashed away, or a check git could not make, is one stderr line.
func remindOnRelease(args []string, stdout, stderr io.Writer) int {
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: "+format+"\n", a...)
		return 1
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, onReleaseUsage)
		return 64
	}
	dir, rest := args[0], args[1:]
	var task, commit, shipped string // shipped: the head a shipped task's ship.json names
	for len(rest) > 0 && (rest[0] == "--task" || rest[0] == "--commit") {
		if len(rest) < 2 || rest[1] == "" {
			fmt.Fprintln(stderr, onReleaseUsage)
			return 64
		}
		if rest[0] == "--task" {
			task = rest[1]
		} else {
			commit = rest[1]
		}
		rest = rest[2:]
	}
	text := strings.TrimSpace(strings.Join(rest, " "))
	if text == "" {
		fmt.Fprintln(stderr, onReleaseUsage)
		return 64
	}
	common, err := repo.CommonDir(dir)
	if err != nil {
		return refuse("%s: %v", dir, err)
	}
	main := filepath.Dir(common)
	if task != "" {
		if task, err = report.ResolveTask(task); err != nil {
			return refuse("%v", err)
		}
		if c, err := repo.CommonDir(task); err != nil || !repo.SamePath(filepath.Dir(c), main) {
			return refuse("task %s is not a task of %s", task, main)
		}
	}
	inTask := task != "" && commit == ""
	if inTask {
		var sc report.StopCheck
		if shipped = taskShippedHead(task); shipped != "" {
			commit = shipped
		} else if b, err := os.ReadFile(filepath.Join(task, "stop-check.json")); err == nil && json.Unmarshal(b, &sc) == nil {
			if commit = sc.Head; commit != "" && sc.Dirty {
				return refuse("the stop check's head %.12s lacks the work: its tree had uncommitted changes; give --commit <sha>", commit)
			}
		}
	}
	if commit == "" {
		return refuse("no commit to wait for: give --commit <sha>, or a --task whose ship.json (ok) or stop-check.json names a head")
	}
	briefOf := "" // whose base and default branch are looked in; "": every branch of origin
	if inTask {
		briefOf = task
	}
	// first: a merge commit made on the server is not here yet
	branches, baseErr, branchErr := fetchBranches(main, briefOf)
	notMerged := func() int {
		return refuse("%.12s, the head ship.json names, is not in origin's %s, so no release would fire this: a squash or rebase merge gave the work another commit, or it was merged elsewhere; give --commit <merge commit>",
			shipped, branchNames(branches))
	}
	full, err := repo.DoneRun(main, "git", "rev-parse", "--verify", "-q", commit+"^{commit}")
	if full = strings.TrimSpace(full); err != nil || full == "" {
		if shipped != "" && baseErr == nil && branchErr == nil {
			return notMerged()
		}
		why := ""
		if branchErr != nil {
			why += fmt.Sprintf("; branches of origin not fetched: %v", branchErr)
		}
		if baseErr != nil {
			why += fmt.Sprintf("; the brief's Base branch was not checked: %v", baseErr)
		}
		return refuse("commit %s is not in %s%s", commit, main, repo.CollapseSpace(why))
	}
	prefix, err := releaseTagPrefix(main)
	if err != nil {
		return refuse("%v", err)
	}
	baseline, err := newestRelease(main, prefix)
	if err != nil {
		return refuse("%v", err)
	}
	if baseline.name == "" {
		return refuse("origin of %s has no %sX.Y.Z tag: nothing tells a release apart; use a dated horde remind", main, prefix)
	}
	var notes []string
	released, err := false, fetchRelease(main, baseline)
	if err == nil {
		released, err = isAncestor(main, full, baseline.commit)
	}
	if err != nil {
		notes = append(notes, fmt.Sprintf("whether %.12s is already out in %s not checked: %v", full, baseline.name, err))
	} else if released {
		return refuse("%.12s is already out in %s: run the check now", full, baseline.name)
	}
	in := false
	if branchErr == nil {
		in, branchErr = onBranches(main, full, branches)
	}
	switch {
	case branchErr != nil:
		notes = append(notes, fmt.Sprintf("whether %.12s is merged: branches of origin not checked: %v", full, branchErr))
	case in:
	case baseErr != nil: // not in the default branch, which alone refuses nothing
		notes = append(notes, fmt.Sprintf("whether %.12s is merged: not in origin's %s, and the brief's Base branch was not checked: %v; a squash or rebase merge would need --commit <merge commit>", full, branchNames(branches), baseErr))
	case shipped != "":
		return notMerged()
	default:
		where := "on no branch of origin"
		if inTask {
			where = "not in origin's " + branchNames(branches) + " yet"
		}
		notes = append(notes, fmt.Sprintf("%.12s is %s: a squash or rebase merge would keep this reminder from ever firing; then close it (horde take --done <id>) and record it with --commit <merge commit>", full, where))
	}
	id, err := recordReminder(reminderRow{Kind: kindOnRelease, Repo: main, Task: task, Commit: full, Baseline: baseline.name, Text: text})
	if err != nil {
		return refuse("%v", err)
	}
	for _, n := range notes {
		fmt.Fprintln(stderr, "horde: warning: "+repo.CollapseSpace(n))
	}
	fmt.Fprintln(stdout, id)
	return 0
}

// fetchBranches fetches the branches of origin a commit is looked for in and returns each with its commit id: every
// one, or, with a task, the effective base of its brief and the default branch. baseErr: the base is not known, so the
// default branch alone was taken. No ref is written: a stale origin/foo would block a new foo/bar.
func fetchBranches(main, task string) (heads map[string]string, baseErr, err error) {
	out, err := repo.DoneRun(main, "git", "ls-remote", "--symref", "origin", "HEAD", "refs/heads/*")
	if err != nil {
		return nil, nil, err
	}
	heads = map[string]string{}
	def := ""
	for _, line := range strings.Split(out, "\n") {
		left, right, _ := strings.Cut(line, "\t")
		if ref, ok := strings.CutPrefix(left, "ref: refs/heads/"); ok {
			def = ref
		} else if name, ok := strings.CutPrefix(right, "refs/heads/"); ok {
			heads[name] = left
		}
	}
	if task != "" {
		var base string
		base, baseErr = taskBase(main, task)
		if baseErr == nil && heads[base] == "" {
			baseErr = fmt.Errorf("origin has no branch %q", base)
		}
		maps.DeleteFunc(heads, func(n, _ string) bool { return n != def && (baseErr != nil || n != base) })
	}
	if len(heads) == 0 {
		return nil, baseErr, errors.New("origin has neither the brief's Base branch nor a default branch")
	}
	args := []string{"fetch", "-q", "--no-tags", "--refmap=", "origin"}
	for name := range heads {
		args = append(args, "refs/heads/"+name)
	}
	_, err = repo.DoneRun(main, "git", args...)
	return heads, baseErr, err
}

// taskBase is the effective base (repo.EffectiveBase) of the task's brief.
func taskBase(main, task string) (string, error) {
	brief, err := os.ReadFile(filepath.Join(task, "brief.md"))
	if err != nil {
		return "", err
	}
	header, _, _ := strings.Cut(string(brief), "\n## ")
	m, sha := report.BaseBranchRe.FindStringSubmatch(header), report.BaseRe.FindStringSubmatch(header)
	if m == nil || sha == nil {
		return "", errors.New("no \"Base: <branch> @ <sha>\" in the brief's Base line")
	}
	b := repo.EffectiveBase(context.Background(), main, m[1], sha[1])
	return strings.TrimPrefix(b.Name, "origin/"), b.Err
}

func branchNames(heads map[string]string) string {
	return strings.Join(slices.Sorted(maps.Keys(heads)), " or ")
}

// onBranches: one of the fetched heads holds commit, i.e. nothing of it is left once they are excluded.
func onBranches(main, commit string, heads map[string]string) (bool, error) {
	args := []string{"rev-list", "-1", commit, "--not"}
	out, err := repo.DoneRun(main, "git", slices.AppendSeq(args, maps.Values(heads))...)
	return err == nil && out == "", err
}

// taskShippedHead is the head a ship.json with ok: true names (the pull request's head, else the accepted one).
func taskShippedHead(task string) string {
	var ship struct {
		PRHead string `json:"pr_head"`
		Head   string `json:"head"`
		OK     bool   `json:"ok"`
	}
	if b, err := os.ReadFile(filepath.Join(task, "ship.json")); err == nil && json.Unmarshal(b, &ship) == nil && ship.OK {
		return cmp.Or(ship.PRHead, ship.Head)
	}
	return ""
}

var releaseTagPrefixRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// releaseTagPrefix reads the profile's "Release tags: <prefix>" line (list marker, trailing HTML comment, and spaces
// before the colon allowed; no parenthesised label) before X.Y.Z; missing file, missing key, none or TODO default to
// "v". Any other line starting with "Release tags", a prefix outside letters, digits, ., _, -, /, a leading "-", or a
// trailing digit or digit followed by "." is refused naming the key.
func releaseTagPrefix(main string) (string, error) {
	path := filepath.Join(main, ".horde", "profile.md")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "v", nil
	}
	if err != nil {
		return "", fmt.Errorf("Release tags: %v", err)
	}
	line, ok := repo.ProfileLine(data, "Release tags")
	if !ok {
		return "v", nil
	}
	rest := strings.TrimSpace(strings.TrimPrefix(repo.CommentRe.ReplaceAllString(line, ""), "Release tags"))
	if !strings.HasPrefix(rest, ":") {
		return "", fmt.Errorf("Release tags: invalid line %q (want Release tags: <prefix>)", line)
	}
	v := repo.Unquote(strings.TrimSpace(strings.TrimPrefix(rest, ":")))
	if strings.EqualFold(v, "none") || strings.HasPrefix(v, "TODO") {
		return "v", nil
	}
	if !releaseTagPrefixRe.MatchString(v) || strings.HasPrefix(v, "-") {
		return "", fmt.Errorf("Release tags: bad prefix %q (use letters, digits, ., _, -, / only, not starting with -, or none)", v)
	}
	if !repo.ValidSemverPrefix(v) {
		return "", fmt.Errorf("Release tags: bad prefix %q (must not end in a digit or a digit followed by \".\")", v)
	}
	return v, nil
}

// newestRelease is the semver-highest <prefix>X.Y.Z tag on origin (no name when there is none); no origin remote is an
// error.
func newestRelease(main, prefix string) (releaseTag, error) {
	remotes, err := repo.DoneRunFor(releaseGit, nil, main, "git", "remote")
	if err != nil {
		return releaseTag{}, err
	}
	if !slices.Contains(strings.Fields(remotes), "origin") {
		return releaseTag{}, fmt.Errorf("%s has no origin remote: no release can be seen", main)
	}
	out, err := repo.DoneRunFor(releaseGit, nil, main, "git", "ls-remote", "--tags", "origin", "refs/tags/"+prefix+"*")
	if err != nil {
		return releaseTag{}, err
	}
	var names []string
	commits := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if id, ref, ok := strings.Cut(line, "\t"); ok {
			name, peeled := strings.CutSuffix(strings.TrimPrefix(ref, "refs/tags/"), "^{}")
			names = append(names, name)
			if peeled || commits[name] == "" { // an annotated tag's own line names the tag object
				commits[name] = id
			}
		}
	}
	name := repo.HighestSemverPrefix(strings.Join(names, "\n"), prefix)
	return releaseTag{name: name, commit: commits[name], prefix: prefix}, nil
}

// fetchRelease brings a release's objects and writes no local tag: --no-tags, and an empty --refmap against a
// configured refs/tags refspec.
func fetchRelease(main string, rel releaseTag) error {
	_, err := repo.DoneRunFor(releaseGit, nil, main, "git", "fetch", "-q", "--no-tags", "--refmap=", "origin", "refs/tags/"+rel.name)
	return err
}

// isAncestor: of holds commit; an error means git could not tell.
func isAncestor(main, commit, of string) (bool, error) {
	_, err := repo.DoneRunFor(releaseGit, nil, main, "git", "merge-base", "--is-ancestor", commit, of)
	if exitCode1(err) {
		return false, nil
	}
	return err == nil, err
}

// noteWaiting sets Waiting of each unfired reminder whose notice is spent, read from the watch state.
func noteWaiting(dir string, rows []reminderRow) {
	open := func(r reminderRow) bool { return r.Kind == kindOnRelease && r.Fired == "" }
	if !slices.ContainsFunc(rows, open) {
		return
	}
	state, err := loadWatchState(filepath.Join(dir, "watch.json"))
	for i, r := range rows {
		if !open(r) {
			continue
		}
		if err != nil {
			rows[i].Waiting = "watch state unreadable"
			continue
		}
		p := state.ReleasePending[r.Repo]
		if p != nil && slices.Contains(p.IDs, reminderID(r)) && p.Spent {
			rows[i].Waiting = "offered to every lead at " + p.Tag + " without a proven delivery"
		}
	}
}

// releaseEvents settles the pending notices whose delivery is now proven (fired rows), reads the tags of each
// repository with waiting reminders once an hour, and returns the notices still to offer.
func releaseEvents(dir string, state *watchState, say, warn func(string, ...any)) []releaseEvent {
	rows, err := readReminders(dir)
	if err != nil {
		warn("release reminders: %v", err)
		return nil
	}
	byID := map[string]reminderRow{}
	var waiting []watchEvent
	for _, r := range rows {
		if r.Kind == kindOnRelease && r.Fired == "" {
			byID[reminderID(r)] = r
			waiting = append(waiting, watchEvent{id: reminderID(r)})
		}
	}
	// a reminder closed with horde take --done is neither offered nor recorded fired, even inside a pending notice
	claims, err := readClaims(dir, waiting)
	if err != nil {
		warn("release reminders: claims: %v", err)
		return nil
	}
	maps.DeleteFunc(byID, func(id string, _ reminderRow) bool { return claims[id].DoneAt != nil })
	for main, p := range state.ReleasePending {
		if !state.proven(p.Event) {
			continue
		}
		ok := true
		for _, id := range p.IDs {
			if _, open := byID[id]; !open {
				continue // fired already, or gone
			}
			if _, err := recordReminder(reminderRow{Kind: kindFired, Ref: id, Tag: p.tagOf(id)}); err != nil {
				warn("%s: cannot record it fired at %s, tried again next tick: %v", id, p.tagOf(id), err)
				ok = false
				continue
			}
			delete(byID, id)
			say("%s: fired at %s", id, p.tagOf(id))
		}
		if ok {
			delete(state.ReleasePending, main)
		}
	}
	repos := map[string][]reminderRow{}
	for _, r := range byID {
		repos[r.Repo] = append(repos[r.Repo], r)
	}
	if state.ReleaseChecked == nil {
		state.ReleaseChecked = map[string]time.Time{}
	}
	checked := state.ReleaseChecked
	for main := range checked {
		if _, ok := repos[main]; !ok {
			delete(checked, main)
		}
	}
	// a pending notice never stops the hourly read: a reminder recorded later joins it as a new notice, and a newer
	// release replaces it, with fresh offers, even when its checks are the same
	tagsRead := map[string]bool{}
	for main, rs := range repos {
		if time.Since(checked[main]) < releaseRecheck {
			continue
		}
		p := state.ReleasePending[main]
		// A send still in flight is left to settle first, since replacing its notice would lose the record of that
		// delivery; a delivered notice whose fired rows are not all written yet is finished by the next tick. The hour
		// is not counted meanwhile: the tick that sees the send settled reads the tags.
		if p != nil && (state.proven(p.Event) || state.anyInFlight(p.Event)) {
			continue
		}
		checked[main] = time.Now()
		tagsRead[main] = true
		if p != nil && p.Spent {
			warn("%s: offered to each recipient so far as often as allowed without a proven delivery; its checks stay waiting (horde remind list)", p.Event)
		}
		rel, ids, err := releasedReminders(main, rs, warn)
		if err != nil {
			warn("release tags of %s: %v; tried again in an hour", main, err)
			continue
		}
		var tags map[string]string
		if p != nil {
			// the pending notice's checks stay in it with their own release; the notice names the newest one
			for _, id := range p.IDs {
				if _, open := byID[id]; !open {
					continue
				}
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
				if t := p.tagOf(id); t != rel.name {
					if tags == nil {
						tags = map[string]string{}
					}
					tags[id] = t
				}
			}
		}
		if len(ids) == 0 {
			continue
		}
		slices.Sort(ids)
		if p != nil && slices.Equal(ids, p.IDs) && !rel.newer(p.Tag) {
			continue
		}
		if state.ReleasePending == nil {
			state.ReleasePending = map[string]*releasePending{}
		}
		state.ReleasePending[main] = &releasePending{Event: "rr-" + repo.Sum(main + "\n" + rel.name + "\n" + strings.Join(ids, " "))[:10], Tag: rel.name, IDs: ids, Tags: tags}
	}
	var events []releaseEvent
	for main, p := range state.ReleasePending {
		var due []reminderRow
		for _, id := range p.IDs {
			if r, ok := byID[id]; ok {
				due = append(due, r)
			}
		}
		if len(due) == 0 {
			delete(state.ReleasePending, main)
			continue
		}
		ev := releaseNotice(main, p, due)
		ev.tagsRead = tagsRead[main]
		events = append(events, ev)
	}
	return events
}

// releasedReminders reads origin's newest release and returns it with the reminders it fires: semver-greater than
// their baseline and containing their commit.
// A reminder whose commit git cannot test (gone from the repository, say) is one warn line and stays waiting; the
// others are still decided.
func releasedReminders(main string, rs []reminderRow, warn func(string, ...any)) (releaseTag, []string, error) {
	prefix, err := releaseTagPrefix(main)
	if err != nil {
		return releaseTag{}, nil, err
	}
	rel, err := newestRelease(main, prefix)
	if err != nil {
		return releaseTag{}, nil, err
	}
	if rel.name == "" {
		return releaseTag{}, nil, fmt.Errorf("no %sX.Y.Z tag on origin", prefix)
	}
	fetched := false
	var ids []string
	for _, r := range rs {
		if !rel.newer(r.Baseline) {
			continue
		}
		if !fetched {
			if err := fetchRelease(main, rel); err != nil {
				return releaseTag{}, nil, err
			}
			fetched = true
		}
		in, err := isAncestor(main, r.Commit, rel.commit)
		if err != nil {
			warn("%s: cannot tell whether %s contains %s: %v; tried again in an hour", reminderID(r), rel.name, r.Commit, err)
		} else if in {
			ids = append(ids, reminderID(r))
		}
	}
	return rel, ids, nil
}

// exitCode1: git merge-base --is-ancestor answered "no"; anything else is a failure.
func exitCode1(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == 1
}

// releaseNotice lists one repository's due checks grouped by task.
func releaseNotice(main string, p *releasePending, due []reminderRow) releaseEvent {
	ev := releaseEvent{repoMain: main}
	var order []string
	groups := map[string][]string{}
	for _, r := range due {
		if r.Task == "" {
			ev.noTask = true
		} else if !slices.Contains(ev.taskDirs, r.Task) {
			ev.taskDirs = append(ev.taskDirs, r.Task)
		}
		name := "no task"
		if r.Task != "" {
			name = filepath.Base(r.Task)
		}
		if _, ok := groups[name]; !ok {
			order = append(order, name)
		}
		text, _, _ := strings.Cut(r.Text, "\n")
		if text = capRunes(text, 120); text != r.Text {
			text += "..."
		}
		id := reminderID(r)
		if t := p.tagOf(id); t != p.Tag {
			id += " (" + t + ")"
		}
		groups[name] = append(groups[name], id+" "+text)
	}
	var parts []string
	for _, name := range order {
		parts = append(parts, name+": "+strings.Join(groups[name], "; "))
	}
	ev.event = watchEvent{
		id: p.Event, repo: filepath.Base(main), release: true,
		text: fmt.Sprintf("%s released; %d check(s) wait for it: %s", p.Tag, len(due), strings.Join(parts, " | ")),
		hint: "horde remind list; full text: horde feedback show <rm id>; finished: horde take --done <rm id>",
	}
	return ev
}

// releaseRecipients are the brief leads of the notice's tasks (each falling back to the repository's live leads) and,
// for a check without a task, the repository's live leads. Nobody is one warning, with what the lookup said. Warnings come only
// in the tick that read the tags: the notice stays pending and is looked at on every tick.
func releaseRecipients(re releaseEvent, wd *watchDeck, warnTick func(string, ...any)) []deck.DeckSession {
	var out []deck.DeckSession
	var why []string
	warn := func(format string, a ...any) { why = append(why, fmt.Sprintf(format, a...)) }
	defer func() {
		if !re.tagsRead {
			return
		}
		if len(out) > 0 {
			for _, w := range why {
				warnTick("%s", w)
			}
		} else {
			warnTick("%s", strings.Join(append([]string{re.event.id + ": no live lead to offer it to, its checks stay waiting"}, why...), "; "))
		}
	}()
	add := func(ss []deck.DeckSession) {
		for _, s := range ss {
			if !slices.ContainsFunc(out, func(x deck.DeckSession) bool { return x.ID == s.ID }) {
				out = append(out, s)
			}
		}
	}
	for _, task := range re.taskDirs {
		if ss, _, ok := resolveExecRecipients(execEvent{taskDir: task, repoMain: re.repoMain}, wd, warn); ok {
			add(ss)
		}
	}
	if re.noTask || len(out) == 0 {
		leads, err := wd.leadSessions(re.repoMain, warn)
		if err != nil {
			warn("%s: lead sessions for %s: %v", re.event.id, re.repoMain, err)
		}
		add(leads)
	}
	return out
}

func (s *watchState) anyInFlight(id string) bool {
	return slices.ContainsFunc(s.Sends, func(q queuedSend) bool { return slices.Contains(q.Events, id) })
}

// noteSpent records whether every recipient of this tick has had its offers of main's notice, with nothing in flight.
// A lead that is gone does not count, whatever is left of its offers; with no recipient the last answer stays.
func (s *watchState) noteSpent(main, id string, recipients []deck.DeckSession) {
	p := s.ReleasePending[main]
	if p == nil || p.Event != id || len(recipients) == 0 {
		return
	}
	p.Spent = !s.anyInFlight(id) && !slices.ContainsFunc(recipients, func(r deck.DeckSession) bool { return s.Offers[id][r.ID].dueOneShot() })
}
