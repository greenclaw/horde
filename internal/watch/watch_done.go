package watch

// Merged tasks of a repository whose profile says Ship command: none. The lead merges the pull request itself and
// nothing else runs horde done, so each tick runs done's merge proof for such a task (at most once per doneRetry, as it
// may call gh and git fetch) and done's cleanup only once that proof wrote ship.json (ship.CleanupIfMerged): an unproven
// task keeps its session, worktree and branch. The lead gets one ex- notice per closed task, and one per task whose
// merge stays unproven for unprovenAfter (tries go on).
//
// A task without a stop check is tried only when its executor runs without Claude hooks (an agent-deck row naming a
// tool other than claude, or, with no row or only rows naming no tool, launch.json naming harness agy via
// ship.LaunchedAgy) and is not live, and it has a report: a Claude executor writes report.json at its start, so
// without a stop check it is still working. Its head is the task branch tip (ship.BranchHead), which horde done proves.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
)

const doneRetry = 30 * time.Minute

// unprovenAfter: a task horde done could not prove merged since this long ago gets one notice to its lead.
const unprovenAfter = 72 * time.Hour

// doneUnproven is a tried task whose merge is unproven: since the first tick that saw it so, the last reason, and
// whether its one notice was queued.
type doneUnproven struct {
	Since   time.Time `json:"since"`
	Why     string    `json:"why"`
	Noticed bool      `json:"noticed,omitempty"`
}

// doneNotice is the ex- notice of a task this watch closed, kept in the state until one delivery is proven (the task
// has ship.json by then, so the scan no longer lists it).
type doneNotice struct {
	Repo string    `json:"repo"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`             // when the notice was queued: a notice not delivered within doneNoticeTTL is dropped
	Kind string    `json:"kind,omitempty"` // "" a closed task, "unproven" a task whose merge stays unproven
	Info bool      `json:"info,omitempty"` // the success line (done removed everything): asks for nothing, so the profile fallback skips it
}

// doneNoticeTTL: a notice no lead took by then (no lead found, every offer used up) is dropped with a warn line, so
// the tick stops reading agent-deck for it; the task itself is closed either way.
const doneNoticeTTL = 24 * time.Hour

// shipCommandNone: the profile's Ship command is an explicit none; TODO, empty, a command, merge or no line are not.
func shipCommandNone(repoMain string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(repoMain, ".horde", "profile.md"))
	if err != nil {
		return false, err
	}
	line, ok := repo.ProfileLine(data, "Ship command")
	if !ok {
		return false, nil
	}
	rest := strings.TrimSpace(strings.TrimPrefix(repo.CommentRe.ReplaceAllString(line, ""), "Ship command"))
	if strings.HasPrefix(rest, "(") { // the template's label note
		_, rest, _ = strings.Cut(rest, ")")
	}
	_, v, ok := strings.Cut(rest, ":")
	return ok && strings.EqualFold(repo.Unquote(strings.TrimSpace(v)), "none"), nil
}

// doneCandidate: a session-mode task without ship.json (recordMerged skips any task with ship.json, and
// CleanupIfMerged treats its existence as proof of merge) whose stop check names a head, or, hookless, that has no stop
// check but a report.
func doneCandidate(taskDir string) (ok, hookless bool) {
	if _, err := os.Lstat(filepath.Join(taskDir, "ship.json")); !errors.Is(err, os.ErrNotExist) {
		return false, false
	}
	brief, err := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	if err != nil {
		return false, false
	}
	if m := report.ModeRe.FindSubmatch(brief); m == nil || string(m[1]) != "session" {
		return false, false
	}
	sc, err := report.ReadStopCheck(taskDir)
	if errors.Is(err, os.ErrNotExist) {
		_, rerr := os.Stat(filepath.Join(taskDir, "report.json"))
		return rerr == nil, true
	}
	return err == nil && sc.Head != "", false
}

// hooklessIdle: the task's agent-deck sessions (ship.TaskSession) name a tool other than claude and none is live.
// unknown: the task has no session, or one naming no tool, unless <task dir>/launch.json records harness "agy" (then
// any row naming no tool must still not be live). A row naming a tool wins over launch.json, a claude row above all.
func hooklessIdle(wd *watchDeck, repoMain, id string) (idle, unknown bool, err error) {
	wts, err := wd.repoWorktrees(repoMain)
	if err != nil {
		return false, false, err
	}
	tree := ""
	if wt, err := deck.WorktreeByTask(wts, id); err == nil {
		tree = wt.Path
	}
	found := false
	var noTool []deck.DeckSession
	for _, s := range wd.sessions {
		if !ship.TaskSession(repoMain, tree, id, s.Title, s.Path) {
			continue
		}
		if isClaudeSession(s) {
			return false, false, nil
		}
		if s.Tool == "" { // names no tool: as unknown as no row unless launch.json names agy
			noTool = append(noTool, s.DeckSession)
			continue
		}
		live, err := wd.live(s.DeckSession)
		if err != nil || live {
			return false, false, err
		}
		found = true
	}
	if found {
		if len(noTool) > 0 {
			return false, true, nil
		}
		return true, false, nil
	}
	if !ship.LaunchedAgy(filepath.Join(repoMain, ".horde", "tasks", id)) {
		return false, true, nil
	}
	for _, s := range noTool {
		live, err := wd.live(s)
		if err != nil || live {
			return false, false, err
		}
	}
	return true, false, nil
}

// unproven starts or keeps a tried task's clock and queues its one notice once the clock passes unprovenAfter.
func (s *watchState) unproven(taskDir, repoCanon, id, why string, say func(string, ...any)) {
	if s.DoneUnproven == nil {
		s.DoneUnproven = map[string]*doneUnproven{}
	}
	u := s.DoneUnproven[taskDir]
	if u == nil {
		u = &doneUnproven{Since: time.Now()}
		s.DoneUnproven[taskDir] = u
	}
	u.Why = why
	if u.Noticed || time.Since(u.Since) < unprovenAfter {
		return
	}
	u.Noticed = true
	w := repo.ShellWord(taskDir)
	text := fmt.Sprintf("%s: merge not proven for %d days (horde watch tries every %s): %s. Not merged yet: merge it, horde watch closes it after. "+
		"Merged into a branch other than the base or default branch: horde done --into <branch> %s. "+
		"Merged with a rewritten (rebased) head, the recorded head missing from every ref, or work that will not ship: horde close %s <reason>",
		id, int(time.Since(u.Since).Hours()/24), doneRetry, why, w, w)
	if s.DoneNotices == nil {
		s.DoneNotices = map[string]doneNotice{}
	}
	s.DoneNotices[taskDir] = doneNotice{Repo: repoCanon, Text: text, At: time.Now(), Kind: "unproven"}
	say("%s", text)
}

// closeMerged runs horde done for the merged tasks of Ship command none repositories and takes the closed ones out of
// repoTasks; it returns how many it took out.
func closeMerged(repoTasks map[string][]string, state *watchState, readDeck func() (*watchDeck, error), say, warn func(string, ...any)) int {
	ended := func(taskDir string) bool {
		_, err := os.Stat(taskDir)
		return errors.Is(err, os.ErrNotExist) || ship.Ended(taskDir)
	}
	for taskDir := range state.DoneTried { // the task ended or went: no more tries
		if ended(taskDir) {
			delete(state.DoneTried, taskDir)
		}
	}
	for taskDir := range state.DoneUnproven {
		if ended(taskDir) {
			delete(state.DoneUnproven, taskDir)
		}
	}
	closed := 0
	for repoCanon, ids := range repoTasks {
		if !slices.Contains(state.SeededRepos, repoCanon) { // its first tick seeds it; closing starts on the next one
			continue
		}
		none, err := shipCommandNone(repoCanon)
		if errors.Is(err, os.ErrNotExist) { // no profile: no Ship command, nothing to say every tick
			continue
		}
		if err != nil {
			warn("repo %s: profile unreadable, merged tasks not closed: %v", repoCanon, err)
			continue
		}
		if !none {
			continue
		}
		var open []string
		for _, id := range ids {
			taskDir := filepath.Join(repoCanon, ".horde", "tasks", id)
			ok, hookless := doneCandidate(taskDir)
			if !ok || time.Since(state.DoneTried[taskDir]) < doneRetry {
				open = append(open, id)
				continue
			}
			if hookless {
				idle, unknown := false, false
				if wd, err := readDeck(); err == nil {
					idle, unknown, err = hooklessIdle(wd, repoCanon, id)
					if err != nil {
						warn("%s: executor session unknown, merge not tried: %v", id, err)
					}
				} else {
					warn("%s: agent-deck unreadable, merge not tried: %v", id, err)
				}
				if unknown { // said once per doneRetry, as a try would be
					if state.DoneTried == nil {
						state.DoneTried = map[string]time.Time{}
					}
					state.DoneTried[taskDir] = time.Now()
					warn("%s: no stop check and no agent-deck session names its executor's tool (removed?), so watch cannot tell a hookless executor from an unclaimed Claude one: merge not tried; end it by hand (horde done or horde close %s <reason>)", id, repo.ShellWord(taskDir))
				}
				if !idle {
					open = append(open, id)
					continue
				}
			}
			if state.DoneTried == nil {
				state.DoneTried = map[string]time.Time{}
			}
			state.DoneTried[taskDir] = time.Now()
			if hookless {
				tip, err := ship.BranchHead(taskDir)
				// no branch, or one whose work cannot be told from the base's (a fast-forward): unprovable, done never runs
				if why := "no task branch: nothing to prove the merge by"; err != nil || tip == "" {
					if err != nil {
						why = repo.CollapseSpace(err.Error())
					}
					open = append(open, id)
					say("%s: merge not proven, tried again in %s: %s", id, doneRetry, why)
					state.unproven(taskDir, repoCanon, id, why, say)
					continue
				}
			}
			var out strings.Builder
			recorded, clean := ship.CleanupIfMerged(taskDir, &out)
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if !recorded {
				open = append(open, id)
				if why := lineWith(lines, "done: record not written: "); why != "" {
					warn("%s: merge proven but ship.json not written, tried again in %s: %s", id, doneRetry, why)
				} else if why := lineWith(lines, "done: no record: "); why != "" {
					say("%s: merge not proven, tried again in %s: %s", id, doneRetry, why)
					state.unproven(taskDir, repoCanon, id, why, say)
				}
				continue
			}
			delete(state.DoneTried, taskDir)
			delete(state.DoneUnproven, taskDir)
			closed++
			proof := lineWith(lines, "done: recorded as merged into ")
			info := true
			text := fmt.Sprintf("%s: merged into %s; horde watch ran horde done: session, worktree and branch removed", id, proof)
			if !clean {
				info = false
				text = fmt.Sprintf("%s: merged into %s; horde watch ran horde done, which %s; finish it: horde done %s",
					id, proof, strings.TrimPrefix(lines[len(lines)-1], "done: "), repo.ShellWord(taskDir))
			}
			if state.DoneNotices == nil {
				state.DoneNotices = map[string]doneNotice{}
			}
			state.DoneNotices[taskDir] = doneNotice{Repo: repoCanon, Text: text, At: time.Now(), Info: info}
			say("%s", text)
		}
		if len(open) == 0 {
			delete(repoTasks, repoCanon)
		} else {
			repoTasks[repoCanon] = open
		}
	}
	return closed
}

// lineWith is the rest of the last line that starts with prefix, or "".
func lineWith(lines []string, prefix string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		if rest, ok := strings.CutPrefix(lines[i], prefix); ok {
			return rest
		}
	}
	return ""
}

// doneEvents are the pending notices of closed tasks; a delivered one, one whose task directory went and one older
// than doneNoticeTTL are dropped.
func doneEvents(state *watchState, warn func(string, ...any)) []execEvent {
	var evs []execEvent
	for taskDir, n := range state.DoneNotices {
		seed, what := taskDir+"\nwatch-done", "closed-task"
		if n.Kind != "" {
			seed, what = seed+"-"+n.Kind, n.Kind+"-task"
		}
		id := "ex-" + repo.Sum(seed)[:10]
		if _, err := os.Stat(taskDir); errors.Is(err, os.ErrNotExist) || state.delivered(id) {
			delete(state.DoneNotices, taskDir)
			continue
		}
		if time.Since(n.At) > doneNoticeTTL {
			warn("%s: %s notice not delivered within %s, dropped: %s", filepath.Base(taskDir), what, doneNoticeTTL, n.Text)
			delete(state.DoneNotices, taskDir)
			continue
		}
		ev := watchEvent{id: id, repo: filepath.Base(n.Repo), repoPath: n.Repo, text: n.Text, oneShot: true}
		evs = append(evs, execEvent{event: ev, kind: "done", taskDir: taskDir, repoMain: n.Repo, srcAt: n.At, noForward: n.Info})
	}
	return evs
}
