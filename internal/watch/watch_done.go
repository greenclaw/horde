package watch

// Merged tasks of a repository whose profile says Ship command: none. The lead merges the pull request itself and
// nothing else runs horde done, so each tick runs done's merge proof for such a task (at most once per doneRetry, as it
// may call gh and git fetch) and done's cleanup only once that proof wrote ship.json (ship.CleanupIfMerged): an unproven
// task keeps its session, worktree and branch. The lead gets one ex- notice per closed task.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"horde/internal/repo"
	"horde/internal/report"
	"horde/internal/ship"
)

const doneRetry = 30 * time.Minute

// doneNotice is the ex- notice of a task this watch closed, kept in the state until one delivery is proven (the task
// has ship.json by then, so the scan no longer lists it).
type doneNotice struct {
	Repo string    `json:"repo"`
	Text string    `json:"text"`
	At   time.Time `json:"at"` // when the task was closed: a notice not delivered within doneNoticeTTL is dropped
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

// doneCandidate: a session-mode task whose stop check names a head (the scan already left out ship.json and closed.json).
func doneCandidate(taskDir string) bool {
	brief, err := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	if err != nil {
		return false
	}
	if m := report.ModeRe.FindSubmatch(brief); m == nil || string(m[1]) != "session" {
		return false
	}
	sc, err := report.ReadStopCheck(taskDir)
	return err == nil && sc.Head != ""
}

// closeMerged runs horde done for the merged tasks of Ship command none repositories and takes the closed ones out of
// repoTasks; it returns how many it took out.
func closeMerged(repoTasks map[string][]string, state *watchState, say, warn func(string, ...any)) int {
	for taskDir := range state.DoneTried { // the task ended or went: no more tries
		if _, err := os.Stat(taskDir); errors.Is(err, os.ErrNotExist) || repo.FileExists(filepath.Join(taskDir, "ship.json")) || repo.FileExists(filepath.Join(taskDir, "closed.json")) {
			delete(state.DoneTried, taskDir)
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
			if !doneCandidate(taskDir) || time.Since(state.DoneTried[taskDir]) < doneRetry {
				open = append(open, id)
				continue
			}
			if state.DoneTried == nil {
				state.DoneTried = map[string]time.Time{}
			}
			state.DoneTried[taskDir] = time.Now()
			var out strings.Builder
			recorded, clean := ship.CleanupIfMerged(taskDir, &out)
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if !recorded {
				open = append(open, id)
				if why := lineWith(lines, "done: record not written: "); why != "" {
					warn("%s: merge proven but ship.json not written, tried again in %s: %s", id, doneRetry, why)
				} else if why := lineWith(lines, "done: no record: "); why != "" {
					say("%s: merge not proven, tried again in %s: %s", id, doneRetry, why)
				}
				continue
			}
			delete(state.DoneTried, taskDir)
			closed++
			proof := lineWith(lines, "done: recorded as merged into ")
			text := fmt.Sprintf("%s: merged into %s; horde watch ran horde done: session, worktree and branch removed", id, proof)
			if !clean {
				text = fmt.Sprintf("%s: merged into %s; horde watch ran horde done, which %s; finish it: horde done %s",
					id, proof, strings.TrimPrefix(lines[len(lines)-1], "done: "), shellWord(taskDir))
			}
			if state.DoneNotices == nil {
				state.DoneNotices = map[string]doneNotice{}
			}
			state.DoneNotices[taskDir] = doneNotice{Repo: repoCanon, Text: text, At: time.Now()}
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
		id := "ex-" + repo.Sum(taskDir + "\nwatch-done")[:10]
		if _, err := os.Stat(taskDir); errors.Is(err, os.ErrNotExist) || state.delivered(id) {
			delete(state.DoneNotices, taskDir)
			continue
		}
		if time.Since(n.At) > doneNoticeTTL {
			warn("%s: closed-task notice not delivered within %s, dropped: %s", filepath.Base(taskDir), doneNoticeTTL, n.Text)
			delete(state.DoneNotices, taskDir)
			continue
		}
		ev := watchEvent{id: id, repo: filepath.Base(n.Repo), repoPath: n.Repo, text: n.Text, oneShot: true}
		evs = append(evs, execEvent{event: ev, kind: "done", taskDir: taskDir, repoMain: n.Repo})
	}
	return evs
}
