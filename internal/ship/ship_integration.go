package ship

// Form 3 of the ship forms: `horde ship --tasks <task>... <pr> --review <file> --head <sha>` ships an integration pull
// request, however it was built (ship_tasks.go builds one).

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

var reviewedHeadRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// shipIntegration ships an integration pull request, however it was built. Nothing here needs the pull request open or
// its branch present, so a re-run after a failure works unless a task has a post-accept base merge and its tip is
// already in base (checkBaseMerge then refuses because it can no longer tell base commits from side branches).
func shipIntegration(args []string, pr int, review, reviewed string, keep bool, stdout, stderr io.Writer) int {
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: "+format+"\n", a...)
		return code
	}
	content, err := os.ReadFile(review)
	if err != nil {
		return notAccepted(stdout, fmt.Sprintf("cannot read the review file: %v", err))
	}
	if len(bytes.TrimSpace(content)) == 0 {
		return notAccepted(stdout, review+" is empty; give the report of the review of the integrated result")
	}
	if !reviewedHeadRe.MatchString(reviewed) {
		return notAccepted(stdout, "--head needs at least 7 characters of the reviewed commit id")
	}
	tasks, err := gateTasks(args, pr, stderr)
	if err != nil {
		return notAccepted(stdout, err)
	}
	main := tasks[0].main
	profile := filepath.Join(main, ".horde", "profile.md")
	command := ShipCommand(profile)
	if command == "" {
		return fail(1, "this project has no ship command: set the Ship command line in %s", profile)
	}
	if command == mergeCommand {
		return fail(1, "%s", mergeRefusal(main, ""))
	}
	if command == prMergeCommand {
		for _, t := range tasks {
			whys, notes := leadCheckRefusals(t.dir, main, t.stop, t.tip, t.postAccept)
			if len(whys) > 0 {
				return notAccepted(stdout, "task "+t.id+":"+reasonList(whys))
			}
			printLines(stdout, "task "+t.id+": ", notes)
		}
	}
	head, waited, refuse, err := readPRHead(main, pr, stderr)
	if err != nil {
		return fail(3, "the head of pull request pr:#%d is unknown (%v); refusing to ship on a guess", pr, err)
	}
	if refuse != "" {
		fmt.Fprintln(stdout, refuse)
		return 1
	}
	if why, err := prTextRefusal(main, pr); why != "" || err != nil {
		return notAccepted(stdout, cmp.Or(why, fmt.Sprint(err)))
	}
	if why, _ := prTarget(main, pr, tasks[0].base); why != "" {
		return notAccepted(stdout, why)
	}
	if !strings.HasPrefix(head, reviewed) {
		return notAccepted(stdout, fmt.Sprintf("--head %s does not match the head of pull request pr:#%d, %s; review that head", reviewed, pr, head))
	}
	// the pull ref outlives a merged and deleted branch
	if _, err := repo.DoneRunFor(NetTimeout, nil, main, "git", "fetch", "origin", "refs/pull/"+strconv.Itoa(pr)+"/head"); err != nil {
		return fail(3, "%v", err)
	}
	// GitHub moves the pull ref after the head it reports; a lagging one would read as every tip missing
	if fetched, err := repo.DoneRun(main, "git", "rev-parse", "--verify", "FETCH_HEAD^{commit}"); err != nil {
		return fail(3, "%v", err)
	} else if fetched != head {
		return notAccepted(stdout, fmt.Sprintf("refs/pull/%d/head is at %s but GitHub shows %s; the pull ref lags, run the command again in a minute", pr, fetched, head))
	}
	var ids []string
	for _, t := range tasks {
		if err := (leftover{main: main}).ancestor(t.tip, head); err != nil {
			return notAccepted(stdout, fmt.Sprintf("task %s: its tip %s is not in pull request pr:#%d: %v", t.id, t.tip, pr, err))
		}
		ids = append(ids, t.id)
	}
	beforeMerge := func() string {
		for _, t := range tasks {
			if why := closedRefusal(t.dir); why != "" {
				return "task " + t.id + ": " + why
			}
		}
		if command == prMergeCommand {
			for _, t := range tasks {
				if whys, _ := leadCheckRefusals(t.dir, main, t.stop, t.tip, t.postAccept); len(whys) > 0 {
					return "task " + t.id + ": " + strings.Join(whys, "; ")
				}
			}
		}
		return ""
	}
	if why := beforeMerge(); why != "" {
		return notAccepted(stdout, why)
	}
	if err := recordIntegrationReview(main, pr, head, content); err != nil {
		return fail(1, "the review was not recorded: %v", err)
	}

	rec, out := runShipCommand(main, command, tasks[0].base, pr, head, stdout, stderr, beforeMerge)
	rec.Waited = waited
	code := rec.Exit
	written := true
	for _, t := range tasks {
		one := integrationShip{ShipRecord: rec, Tasks: ids, Tip: t.tip}
		one.PostAccept = t.postAccept
		path := filepath.Join(t.dir, "ship.json")
		if err := repo.WriteJSONMode(path, one, 0o600); err != nil { // last_line is the ship command's own output
			fmt.Fprintf(stderr, "horde: cannot write %s: %v\n", path, err)
			written = false
		}
	}
	switch {
	case code != 0:
		return code
	case !rec.OK:
		return fail(1, "the ship command exited 0 but its last line is %q, not DONE: not shipped", rec.LastLine)
	case !written:
		return 1
	}
	for _, t := range tasks {
		if keep {
			fmt.Fprintf(stdout, "cleanup skipped (--keep): run horde done %s when the worktree is no longer needed\n", repo.ShellWord(t.dir))
			continue
		}
		fmt.Fprintf(stdout, "task %s:\n", t.id)
		cleanup(t.dir, stdout) // what it leaves behind is printed and never changes the result of the ship
	}
	out.release() // the held DONE: after the cleanup lines
	return 0
}

// prTarget refuses a pull request into another branch than the tasks' base, or one from a fork; unknown: GitHub
// could not be read (worth a re-run).
func prTarget(main string, pr int, base string) (why string, unknown bool) {
	args := []string{"pr", "view", strconv.Itoa(pr), "--json", "baseRefName,isCrossRepository"}
	out, err := repo.DoneRunFor(shipCallTimeout, nil, main, "gh", args...)
	var info struct {
		BaseRefName       string
		IsCrossRepository bool
	}
	if err == nil {
		err = ghJSON(out, &info, args...)
	}
	switch {
	case err != nil:
		return fmt.Sprintf("the base branch of pull request pr:#%d is unknown (%v)", pr, err), true
	case info.IsCrossRepository:
		return fmt.Sprintf("pull request pr:#%d comes from another repository", pr), false
	case info.BaseRefName != base:
		return fmt.Sprintf("pull request pr:#%d targets %s, not %s, the base of the tasks", pr, info.BaseRefName, base), false
	}
	return "", false
}

// recordIntegrationReview keeps the review of the integrated result: a copy and a row under .horde/integrations/<pr>/.
func recordIntegrationReview(main string, pr int, head string, content []byte) error {
	dir := filepath.Join(main, ".horde", "integrations", strconv.Itoa(pr))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	now := time.Now().UTC()
	name, err := repo.CreateUnique(dir, now.Format("20060102T150405Z")+"-review", content)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(content)
	row, err := json.Marshal(struct {
		TS     string `json:"ts"`
		Head   string `json:"head"`
		File   string `json:"file"`
		SHA256 string `json:"sha256"`
	}{now.Format(time.RFC3339), head, name, hex.EncodeToString(sum[:])})
	if err != nil {
		return err
	}
	return repo.AppendLine(filepath.Join(dir, "reviews.jsonl"), append(row, '\n'))
}
