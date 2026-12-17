package watch

// Reminders fired by the next release of a repository: `horde remind --on-release` records the commit a release must
// contain and the newest release at that time; `horde watch` reads origin's tags at most once an hour per repository
// with waiting reminders, and a release (a vX.Y.Z tag semver-greater than the baseline that contains the commit) gives
// one notice per repository to the tasks' leads. A reminder is fired (a kindFired row) only once a delivery is proven.

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"horde/internal/deck"
	"horde/internal/repo"
	"horde/internal/report"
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
}

// releaseEvent is one repository's notice and the task dirs whose leads receive it (none: the repository's leads).
type releaseEvent struct {
	event    watchEvent
	repoMain string
	taskDirs []string
	noTask   bool
}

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
	var task, commit string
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
		if commit == "" {
			commit = taskShippedHead(task)
		}
	}
	if commit == "" {
		return refuse("no commit to wait for: give --commit <sha>, or a --task whose ship.json or stop-check.json names a head")
	}
	full, err := repo.DoneRun(main, "git", "rev-parse", "--verify", "-q", commit+"^{commit}")
	if full = strings.TrimSpace(full); err != nil || full == "" {
		return refuse("commit %s is not in %s", commit, main)
	}
	baseline, err := newestRelease(main)
	if err != nil {
		return refuse("%v", err)
	}
	if baseline == "" {
		return refuse("origin of %s has no vX.Y.Z tag: nothing tells a release apart; use a dated horde remind", main)
	}
	id, err := recordReminder(reminderRow{Kind: kindOnRelease, Repo: main, Task: task, Commit: full, Baseline: baseline, Text: text})
	if err != nil {
		return refuse("%v", err)
	}
	fmt.Fprintln(stdout, id)
	return 0
}

// taskShippedHead is the head ship.json names (the pull request's head, else the accepted one), else the stop check's.
func taskShippedHead(task string) string {
	var ship struct {
		PRHead string `json:"pr_head"`
		Head   string `json:"head"`
	}
	if b, err := os.ReadFile(filepath.Join(task, "ship.json")); err == nil && json.Unmarshal(b, &ship) == nil {
		if h := cmp.Or(ship.PRHead, ship.Head); h != "" {
			return h
		}
	}
	var sc report.StopCheck
	if b, err := os.ReadFile(filepath.Join(task, "stop-check.json")); err == nil && json.Unmarshal(b, &sc) == nil {
		return sc.Head
	}
	return ""
}

// newestRelease is the semver-highest vX.Y.Z tag on origin ("" when there is none); no origin remote is an error.
func newestRelease(main string) (string, error) {
	remotes, err := repo.DoneRunFor(releaseGit, nil, main, "git", "remote")
	if err != nil {
		return "", err
	}
	if !slices.Contains(strings.Fields(remotes), "origin") {
		return "", fmt.Errorf("%s has no origin remote: no release can be seen", main)
	}
	out, err := repo.DoneRunFor(releaseGit, nil, main, "git", "ls-remote", "--tags", "origin", "refs/tags/v*")
	if err != nil {
		return "", err
	}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if _, ref, ok := strings.Cut(line, "\t"); ok {
			names = append(names, strings.TrimSuffix(strings.TrimPrefix(ref, "refs/tags/"), "^{}"))
		}
	}
	return repo.HighestSemver(strings.Join(names, "\n")), nil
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
	for main, p := range state.ReleasePending {
		if !state.delivered(p.Event) {
			continue
		}
		ok := true
		for _, id := range p.IDs {
			if _, open := byID[id]; !open {
				continue // fired already, or gone
			}
			if _, err := recordReminder(reminderRow{Kind: kindFired, Ref: id, Tag: p.Tag}); err != nil {
				warn("%s: cannot record it fired at %s, tried again next tick: %v", id, p.Tag, err)
				ok = false
				continue
			}
			delete(byID, id)
			say("%s: fired at %s", id, p.Tag)
		}
		if ok {
			delete(state.ReleasePending, main)
		}
	}
	claims, err := readClaims(dir, waiting)
	if err != nil {
		warn("release reminders: claims: %v", err)
		return nil
	}
	repos := map[string][]reminderRow{}
	for id, r := range byID {
		if claims[id].DoneAt == nil {
			repos[r.Repo] = append(repos[r.Repo], r)
		}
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
	for main, rs := range repos {
		if state.ReleasePending[main] != nil || time.Since(checked[main]) < releaseRecheck {
			continue
		}
		checked[main] = time.Now()
		tag, ids, err := releasedReminders(main, rs)
		if err != nil {
			warn("release tags of %s: %v; tried again in an hour", main, err)
			continue
		}
		if len(ids) == 0 {
			continue
		}
		slices.Sort(ids)
		if state.ReleasePending == nil {
			state.ReleasePending = map[string]*releasePending{}
		}
		state.ReleasePending[main] = &releasePending{Event: "rr-" + repo.Sum(main + "\n" + tag + "\n" + strings.Join(ids, " "))[:10], Tag: tag, IDs: ids}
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
		events = append(events, releaseNotice(main, p, due))
	}
	return events
}

// releasedReminders reads origin's newest release and returns it with the reminders it fires: semver-greater than
// their baseline and containing their commit.
func releasedReminders(main string, rs []reminderRow) (string, []string, error) {
	tag, err := newestRelease(main)
	if err != nil || tag == "" {
		return "", nil, err
	}
	newest, _ := repo.ParseSemver(tag)
	fetched := false
	var ids []string
	for _, r := range rs {
		if base, ok := repo.ParseSemver(r.Baseline); ok && !newest.Greater(base) {
			continue
		}
		if !fetched {
			if _, err := repo.DoneRunFor(releaseGit, nil, main, "git", "fetch", "-q", "origin", "tag", tag); err != nil {
				return "", nil, err
			}
			fetched = true
		}
		_, err := repo.DoneRunFor(releaseGit, nil, main, "git", "merge-base", "--is-ancestor", r.Commit, "refs/tags/"+tag)
		if err == nil {
			ids = append(ids, reminderID(r))
		} else if !exitCode1(err) {
			return "", nil, err
		}
	}
	return tag, ids, nil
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
		first, _, _ := strings.Cut(r.Text, "\n")
		groups[name] = append(groups[name], reminderID(r)+" "+capRunes(first, 120))
	}
	var parts []string
	for _, name := range order {
		parts = append(parts, name+": "+strings.Join(groups[name], "; "))
	}
	ev.event = watchEvent{
		id: p.Event, repo: filepath.Base(main), release: true,
		text: fmt.Sprintf("%s released; %d check(s) wait for it: %s", p.Tag, len(due), strings.Join(parts, " | ")),
		hint: "horde remind list; finished: horde take --done <rm id>",
	}
	return ev
}

// releaseRecipients are the brief leads of the notice's tasks (each falling back to the repository's live leads) and,
// for a check without a task, the repository's live leads.
func releaseRecipients(re releaseEvent, wd *watchDeck, warn func(string, ...any)) []deck.DeckSession {
	var out []deck.DeckSession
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
