package horde

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/hooks"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
)

// launchTimeout bounds agent-deck launch. launchProofLimit bounds the wait for the session's Claude transcript
// to hold the task line after a -startup-query launch.
var (
	launchTimeout    = adoptSendTimeout
	launchProofLimit = 60 * time.Second
	launchProofEvery = time.Second
)

const launchUsage = "usage: horde launch <task dir> --harness claude|kimi|agy [--model m] [--effort e] [--profile <agent-deck profile>]"

var (
	briefModelRe  = regexp.MustCompile(`(?m)^Model:[ \t]*(\S+)[ \t]*(?:Effort:[ \t]*(\S+))?[ \t]*$`)
	briefModelAlt = regexp.MustCompile(`(?m)^Model:.* \| .*$`)
)

// runLaunch starts an executor session for a task: the only way a dispatcher launches one. Before creating anything it
// checks hooks.EndedTask, the brief (report.BriefInfo.Problem, ticketRefusal, duplicateTicketRefusal,
// gate.ReviewLineRefusal, gate.CritiqueRefusal), existing stop-check.json
// or report.json, the harness/model/effort (agy checks executor.AgyModelCheck and refuses --effort),
// worktreeBranchPrefix, existingSession, existingWorktree, and launchBranch. For agy it also requires branch
// feature/task/<ID> or task/<ID> and no stale status.json head, trusts the worktree (trustAgyWorkspace), launches
// `-c antigravity` with `--dangerously-skip-permissions -no-wait` and no `-message-file`, and sends launch.txt via
// executor.RunSend after the HEAD check. For claude and kimi it passes `-startup-query <task line>` in place of
// `-message-file`, refuses a full group (removing any branch it created), waits up to launchProofLimit for the line to
// stand in the session's transcript (executor.LaunchTranscript, executor.TranscriptHasLine), and calls
// deck.TransitionNotifyOn only once proven. It builds the agent-deck command itself (always -w task/<ID>, -location
// subdirectory, kimi-k3-env wrapper for kimi, {command} --dangerously-skip-permissions wrapper for agy, -no-transition-notify), writes launch.json
// (writeLaunchRecord) once started/queued or on timeout, prints reportMissingIDs (stdout), reportWriteOverlap and, except for agy, reportDenied (stderr),
// checks the worktree HEAD matches Base (MISMATCH names the cleanup commands with `-p`), and handles queued agy
// launches (resend line only).
func runLaunch(args []string, stdout, stderr io.Writer) int {
	var task, harness, model, effort, profileFlag string
	for i := 0; i < len(args); i++ {
		a := args[i]
		key, val, hasVal := strings.Cut(a, "=")
		if !strings.HasPrefix(a, "--") {
			if task != "" {
				fmt.Fprintln(stderr, launchUsage)
				return 64
			}
			task = a
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, launchUsage)
				return 64
			}
			i++
			val = args[i]
		}
		switch key {
		case "--harness":
			harness = val
		case "--model":
			model = val
		case "--effort":
			effort = val
		case "--profile":
			if val == "" || strings.HasPrefix(val, "-") {
				fmt.Fprintln(stderr, launchUsage)
				return 64
			}
			profileFlag = val
		default:
			fmt.Fprintln(stderr, launchUsage)
			return 64
		}
	}
	if task == "" || harness == "" {
		fmt.Fprintln(stderr, launchUsage)
		return 64
	}
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "launch: refused "+format+"\n", a...)
		return 1
	}
	agy := harness == "agy"
	switch {
	case harness != "claude" && harness != "kimi" && !agy:
		return refuse("harness %q: only claude, kimi and agy are launched here (Codex stays a raw launch)", harness)
	case agy && effort != "":
		return refuse("--effort is not passed to agy: its model id names the effort (agy models)")
	}
	dir, err := report.ResolveTask(task)
	if err != nil {
		return refuse("%v", err)
	}
	id := filepath.Base(dir)
	main, ok := repo.MainCheckout(dir)
	if !ok || !repo.SamePath(dir, filepath.Join(main, ".horde", "tasks", id)) {
		return refuse("task dir is not under .horde/tasks")
	}
	if msg := hooks.EndedTask(dir); msg != "" {
		return refuse("%s", msg)
	}
	briefPath := filepath.Join(dir, "brief.md")
	brief, err := report.ParseBrief(briefPath)
	if err != nil {
		return refuse("%v", err)
	}
	text, _ := os.ReadFile(briefPath)
	switch m := report.ModeRe.FindSubmatch(text); {
	case brief.Problem() != "":
		return refuse("%s", brief.Problem())
	case m == nil || string(m[1]) != "session":
		return refuse("brief Mode must be session: an executor launched here is a child session in its own worktree")
	}
	if why := ticketRefusal(main, text); why != "" {
		return refuse("%s", why)
	}
	if why := duplicateTicketRefusal("launch", main, dir, text, stderr); why != "" {
		return refuse("%s", why)
	}
	for _, name := range []string{"stop-check.json", "report.json"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return refuse("task already has %s", name)
		}
	}
	if why := gate.ReviewLineRefusal(dir); why != "" {
		return refuse("%s", why)
	}
	if why := gate.CritiqueRefusal(dir); why != "" {
		return refuse("%s", why)
	}
	flagModel := model
	if m := briefModelRe.FindStringSubmatch(string(text)); m != nil {
		if model == "" && !briefModelAlt.Match(text) {
			model = m[1]
		}
		if effort == "" && m[2] != "" && !briefModelAlt.Match(text) {
			effort = m[2]
		}
	}
	if effort == "" {
		effort = "high"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return refuse("%v", err)
	}
	wrapper := ""
	if harness == "kimi" {
		if flagModel != "" && flagModel != "k3-256k" {
			return refuse("kimi runs k3-256k, not %q", flagModel)
		}
		model, wrapper = "k3-256k", filepath.Join(home, ".local", "bin", "kimi-k3-env")
	}
	if model == "" {
		return refuse("no model: the brief's Model line offers alternatives or is missing; pass --model")
	}
	if agy {
		if msg := executor.AgyModelCheck(model); msg != "" {
			return refuse("%s", msg)
		}
	}

	profile, err := deck.CallerProfile(profileFlag, main, false, stderr)
	if err != nil {
		return refuse("%v", err)
	}
	// agent-deck reuses a branch of this name made beforehand (probed 2026-12-07); the post-launch check catches a change
	prefix, err := worktreeBranchPrefix(profile)
	if err != nil {
		return refuse("%v", err)
	}
	branch := "task/" + id
	if !strings.HasPrefix(branch, prefix) { // agent-deck adds no prefix the branch already has (probed 2026-12-21)
		branch = prefix + branch
	}
	if agy && branch != "feature/task/"+id && branch != "task/"+id { // the task line goes out through horde send's lookup
		return refuse("agent-deck branch_prefix %q: horde send finds an executor tree only on feature/task/%s or task/%s (deck.WorktreeByTask), so agy's task line could not be sent", prefix, id, id)
	}
	// agent-deck refuses a title only together with the same directory; horde refuses it in the whole profile because its printed commands name a session by title
	if msg := existingSession(profile, main, id); msg != "" {
		return refuse("%s", msg)
	}
	wtPath := filepath.Join(main, ".worktrees", strings.ReplaceAll(branch, "/", "-"))
	if _, err := os.Lstat(wtPath); err == nil {
		return refuse("%s", existingWorktree(main, wtPath))
	}
	tip, create, msg := launchBranch(main, brief.Base, branch, stderr)
	if msg != "" {
		return refuse("%s", msg)
	}
	if agy { // horde send refuses a head the last look did not see: an earlier executor's status.json would stop the task line
		var seen struct{ Head string }
		statusPath := filepath.Join(dir, "status.json")
		if data, err := os.ReadFile(statusPath); err == nil && json.Unmarshal(data, &seen) == nil && seen.Head != "" && seen.Head != "unknown" && seen.Head != tip {
			return refuse("status.json is an earlier executor's look at %.7s, not the new start %.7s, and horde send would refuse the task line on it: move it away (trash %s), then launch again", seen.Head, tip, repo.ShellWord(statusPath))
		}
	}

	launchPath := filepath.Join(dir, "launch.txt")
	launch := fmt.Sprintf("Task %s: implement. Brief: %s", id, briefPath)
	if data, err := os.ReadFile(launchPath); err == nil {
		launch = strings.TrimSpace(string(data))
		if m := hooks.LaunchRe.FindStringSubmatch(launch); strings.Contains(launch, "\n") || m == nil || m[1] != id ||
			!strings.Contains(launch, "/.horde/tasks/"+id+"/brief.md") {
			return refuse("launch.txt is not in the launch form")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return refuse("%v", err)
	} else if err := repo.WriteAtomic(launchPath, []byte(launch+"\n")); err != nil {
		return refuse("cannot write launch.txt: %v", err)
	}

	if agy { // agy asks whether to trust a new folder, and a message typed into that prompt is lost (probed 2026-12-13)
		if err := trustAgyWorkspace(home, agyTrustPaths(main, wtPath)...); err != nil {
			return refuse("cannot trust the worktree for agy: %v", err)
		}
	}
	cleanup := ""
	if create {
		if _, err := repo.GitOut("-C", main, "branch", branch, tip); err != nil {
			return refuse("%v", err)
		}
		cleanup = fmt.Sprintf("; then git -C %s branch -D %s (horde created it at %s)", repo.ShellWord(main), branch, tip)
	}

	// the start stays silent: agent-deck's idle record of a session without its task line reads as a fault to the lead;
	// records go on once the line is proven delivered (below, or horde send of launch.txt)
	argv := []string{"launch", "-c", "claude", "-t", id, "-w", "task/" + id, "-location", "subdirectory",
		"-startup-query", launch}
	if wrapper != "" {
		argv = append(argv, "-wrapper", wrapper+" {command}")
	}
	argv = append(argv, "-model", model, "-effort", effort, "-no-transition-notify", "-json")
	if agy { // agent-deck never sees agy's composer behind a wrapper: a -message-file launch waits out its timeout
		argv = []string{"launch", "-c", "antigravity", "-t", id, "-w", "task/" + id, "-location", "subdirectory",
			"-wrapper", "{command} --dangerously-skip-permissions", "-model", model, "-no-wait", "-no-transition-notify", "-json"}
	}
	// one nesting level: a launch from a sub-session names that session's parent, else completion events reach nobody
	if cur, err := deck.Run(".", deck.DeckArgs(profile, "session", "current", "--json")...); err == nil {
		var s struct {
			Parent string `json:"parent_session_id"`
		}
		if json.Unmarshal([]byte(cur), &s) == nil && s.Parent != "" {
			argv = append(argv, "-parent", s.Parent)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), launchTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agent-deck", deck.DeckArgs(profile, append(argv, main)...)...)
	var seen, errSeen bytes.Buffer
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = ".", deck.Env(), io.MultiWriter(stdout, &seen), io.MultiWriter(stderr, &errSeen), 5*time.Second
	var out struct {
		ID      string `json:"id"`
		Branch  string `json:"worktree_branch"`
		Path    string `json:"worktree_path"`
		Status  string `json:"status"`
		Pending bool   `json:"message_pending"`
	}
	decodeOut := func() {
		if s := seen.String(); strings.Contains(s, "{") { // text agent-deck printed before its JSON is skipped
			_ = json.NewDecoder(strings.NewReader(s[strings.Index(s, "{"):])).Decode(&out)
		}
		if out.ID == "" {
			out.ID = id // the session title: agent-deck takes it wherever an id goes
		}
	}
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) { // the kill can leave the session and its worktree behind
			decodeOut()
			writeLaunchRecord(dir, harness, model, out.ID, id, profile, stderr)
			if out.Branch != "" {
				branch = out.Branch
			}
			return refuse("agent-deck launch timed out after %s; session %s and a worktree for branch %s (under %s/.worktrees) may remain.\n"+
				"check agent-deck list --json -all, then: agent-deck -p %s session stop %s; agent-deck -p %s remove %s; git -C %s worktree list; git -C %s worktree remove <that worktree>%s%s",
				launchTimeout, id, branch, main, profile, id, profile, id, repo.ShellWord(main), repo.ShellWord(main), cleanup, ownerNote())
		}
		if !agy && strings.Contains(seen.String()+errSeen.String(), "startup query cannot be queued") {
			wtText := ""
			if _, wtErr := os.Lstat(wtPath); wtErr == nil {
				wtText = fmt.Sprintf("worktree %s remains: git -C %s worktree remove %s", wtPath, repo.ShellWord(main), repo.ShellWord(wtPath))
			} else if !errors.Is(wtErr, os.ErrNotExist) {
				wtText = fmt.Sprintf("cannot check worktree %s: %v", wtPath, wtErr)
			}
			if create {
				if _, derr := repo.GitOut("-C", main, "branch", "-D", branch); derr != nil {
					if wtText == "" {
						wtText = fmt.Sprintf("git -C %s worktree list; remove any worktree on it", repo.ShellWord(main))
					}
					return refuse("the group is full: launch again when a session has ended (branch %s could not be removed: %v; %s%s%s)", branch, derr, wtText, cleanup, ownerNote())
				}
			}
			if wtText != "" {
				return refuse("the group is full: launch again when a session has ended (%s%s)", wtText, ownerNote())
			}
			return refuse("the group is full: launch again when a session has ended")
		}
		if cleanup != "" {
			cleanup = fmt.Sprintf("\nbranch %s may remain: git -C %s worktree list; remove any worktree on it%s%s", branch, repo.ShellWord(main), cleanup, ownerNote())
		}
		return refuse("agent-deck launch: %v%s", err, cleanup)
	}
	reportMissingIDs("launch", main, briefPath, brief.Base, stdout, stderr) // only once a session exists: a refusal prints none
	reportWriteOverlap("launch", main, dir, wtPath, text, stderr)
	if !agy { // the rules are Claude Code's own
		reportDenied("launch", main, wtPath, brief.Base, text, stderr)
	}
	decodeOut()
	if out.Path != "" && !filepath.IsAbs(out.Path) {
		out.Path = filepath.Join(main, out.Path)
	}
	writeLaunchRecord(dir, harness, model, out.ID, id, profile, stderr)
	queued := agy && (out.Status == "queued" || out.Pending)
	head := "unknown"
	if _, err := os.Stat(out.Path); queued && (out.Path == "" || err != nil) {
		head, out.Branch = tip, branch // ponytail: a queued session may have no worktree yet, nothing to check
	} else if out.Path != "" {
		if h, err := repo.GitOut("-C", out.Path, "rev-parse", "HEAD"); err == nil {
			head = h
		}
	}
	if head != tip || out.Branch != branch {
		remove := fmt.Sprintf("git -C %s worktree remove %s", repo.ShellWord(main), repo.ShellWord(out.Path))
		if out.Path == "" {
			remove = fmt.Sprintf("git -C %s worktree list; git -C %s worktree remove <that worktree>", repo.ShellWord(main), repo.ShellWord(main))
		}
		state := "live with its message"
		if agy { // its task line is sent only after this check
			state = "live without its message"
		}
		if queued {
			state = "queued without its message"
		}
		fmt.Fprintf(stderr, "launch: MISMATCH: worktree %q of session %s is on branch %q at %s, not on %s at %s; the session is %s. "+
			"Clean up: agent-deck -p %s session stop %s; agent-deck -p %s remove %s; %s%s%s\n",
			out.Path, out.ID, out.Branch, head, branch, tip, state, profile, out.ID, profile, out.ID, remove, cleanup, ownerNote())
		return 1
	}
	if queued { // unchanged: agy gets its line from horde send only (its transcript is not Claude's)
		fmt.Fprintf(stdout, "launch: queued; agent-deck starts it without its message: when it starts, run horde send %s launch.txt\n", repo.ShellWord(dir))
		return 0
	}
	if agy {
		var sendErr bytes.Buffer
		if executor.RunSend([]string{dir, launchPath}, stdout, io.MultiWriter(stderr, &sendErr)) != 0 {
			if strings.Contains(sendErr.String(), "WAS delivered") {
				fmt.Fprintf(stderr, "launch: session %s started, its task line WAS delivered, but its row is missing from sends.jsonl; "+
					"look at it (horde status %s) and do not run horde send again before checking; "+
					"or clean up: agent-deck -p %s session stop %s; agent-deck -p %s remove %s; git -C %s worktree remove %s%s%s\n",
					out.ID, repo.ShellWord(dir), profile, out.ID, profile, out.ID, repo.ShellWord(main), repo.ShellWord(out.Path), cleanup, ownerNote())
			} else {
				fmt.Fprintf(stderr, "launch: session %s started, its task line is not proven delivered: look at it (horde status %s); "+
					"if the line is not there, run horde send --anyway %s launch.txt; or clean up: agent-deck -p %s session stop %s; agent-deck -p %s remove %s; git -C %s worktree remove %s%s%s\n",
					out.ID, repo.ShellWord(dir), repo.ShellWord(dir), profile, out.ID, profile, out.ID, repo.ShellWord(main), repo.ShellWord(out.Path), cleanup, ownerNote())
			}
			return 1
		}
		fmt.Fprintf(stdout, "launch: ok (agy on %s, task line delivered)\n", model)
		return 0
	}
	if reason := waitForLaunchLine(profile, out.ID, id, launch); reason != "" {
		remove := fmt.Sprintf("git -C %s worktree remove %s", repo.ShellWord(main), repo.ShellWord(out.Path))
		if out.Path == "" {
			remove = fmt.Sprintf("git -C %s worktree list; git -C %s worktree remove <that worktree>", repo.ShellWord(main), repo.ShellWord(main))
		}
		look := "horde status " + repo.ShellWord(dir)
		if branch != "feature/task/"+id && branch != "task/"+id { // horde status finds a tree without stop-check.json only on those branches
			look = fmt.Sprintf("agent-deck -p %s session output %s%s", profile, out.ID, ownerNote())
		}
		fmt.Fprintf(stderr, "launch: session %s started, its task line is not proven delivered (%s): look at it (%s); "+
			"if it stands at an empty prompt and nothing comes, stop and remove it (agent-deck -p %s session stop %s; agent-deck -p %s remove %s; %s%s%s) and launch again; "+
			"otherwise run horde send %s launch.txt (safe in every case: when the line stands in the transcript already it sends nothing and only switches transition records on)\n",
			out.ID, reason, look, profile, out.ID, profile, out.ID, remove, cleanup, ownerNote(), repo.ShellWord(dir))
		return 1
	}
	// waitForLaunchLine proved the line stands in the session's transcript
	if err := deck.TransitionNotifyOn(profile, out.ID, id); err != nil {
		fmt.Fprintf(stderr, "launch: warning: %v\n", err)
	}
	fmt.Fprintf(stdout, "launch: ok (%s on %s, effort %s, task line delivered)\n", harness, model, effort)
	return 0
}

// waitForLaunchLine polls agent-deck for the session's transcript_path or claude_session_id until launch appears as a
// main-chain user message or launchProofLimit expires. Returns "" when proven, else the reason it could not be proven.
func waitForLaunchLine(profile, sessionID, title, launch string) string {
	deadline := time.Now().Add(launchProofLimit)
	for {
		reason := checkLaunchTranscript(profile, sessionID, title, launch)
		if reason == "" {
			return ""
		}
		if !time.Now().Before(deadline) {
			return reason
		}
		wait := launchProofEvery
		if rem := time.Until(deadline); rem < wait {
			wait = rem
		}
		time.Sleep(wait)
	}
}

func checkLaunchTranscript(profile, sessionID, title, launch string) string {
	data, err := deck.Run(".", deck.DeckArgs(profile, "list", "--json")...)
	var rows []struct {
		ID             string `json:"id"`
		Title          string `json:"title"`
		TranscriptPath string `json:"transcript_path"`
		Claude         string `json:"claude_session_id"`
	}
	if err == nil {
		err = json.Unmarshal([]byte(data), &rows)
	}
	if err == nil {
		var ids []string
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		err = deck.CheckOwnRow(profile, ids)
	}
	if err != nil {
		return "cannot list agent-deck sessions: " + executor.FoldLines(err.Error())
	}
	var trPath, claudeID string
	found := false
	for _, r := range rows {
		if r.ID == sessionID {
			trPath, claudeID, found = r.TranscriptPath, r.Claude, true
			break
		}
	}
	if !found && sessionID == title {
		for _, r := range rows {
			if r.Title == title {
				trPath, claudeID, found = r.TranscriptPath, r.Claude, true
				break
			}
		}
	}
	if !found {
		return fmt.Sprintf("session %s is not listed by agent-deck", sessionID)
	}
	tr, known, err := executor.LaunchTranscript(trPath, claudeID)
	if err != nil {
		return "cannot find transcript: " + executor.FoldLines(err.Error())
	}
	if !known {
		return "agent-deck names neither its transcript nor its Claude session id"
	}
	has, err := executor.TranscriptHasLine(tr, launch)
	if err != nil {
		return "cannot read transcript: " + executor.FoldLines(err.Error())
	}
	if has {
		return ""
	}
	if tr == "" {
		return fmt.Sprintf("its transcript file was not written within %s", launchProofLimit)
	}
	return fmt.Sprintf("the task line was not seen in %s within %s", tr, launchProofLimit)
}

// writeLaunchRecord writes <task dir>/launch.json for every harness once agent-deck started, queued, or may have
// started a session. If the write fails, any existing non-directory launch.json is removed so a stale agy record does
// not survive a relaunch as another harness.
func writeLaunchRecord(dir, harness, model, session, title, profile string, stderr io.Writer) {
	record := map[string]string{
		"harness": harness,
		"model":   model,
		"session": session,
		"title":   title,
		"profile": profile,
		"ts":      time.Now().UTC().Format(time.RFC3339),
	}
	path := filepath.Join(dir, "launch.json")
	if err := repo.WriteJSON(path, record); err != nil {
		extra := ""
		if fi, serr := os.Lstat(path); serr == nil && !fi.IsDir() {
			if rerr := os.Remove(path); rerr != nil {
				extra = fmt.Sprintf("; stale launch.json not removed: %v", rerr)
			} else {
				extra = "; removed stale launch.json"
			}
		}
		fmt.Fprintf(stderr, "launch: warning: launch.json not written: %v%s\n", err, extra)
	}
}

// launchBranch checks the task branch against the brief's Base before anything is created: fetches origin (warning on
// error), verifies Base resolves to a commit, refuses a branch held by a checked-out or stale prunable worktree, and
// returns tip (creating at Base or reusing a branch on Base). msg is a refusal.
func launchBranch(main, base, branch string, stderr io.Writer) (tip string, create bool, msg string) {
	if base == "" {
		return "", false, "brief has no Base commit"
	}
	if _, err := repo.DoneRunFor(ship.NetTimeout, nil, main, "git", "fetch", "origin"); err != nil {
		fmt.Fprintf(stderr, "launch: warning: %v\n", err)
	}
	full, err := repo.GitOut("-C", main, "rev-parse", "--verify", base+"^{commit}")
	if err != nil { // git's text tells an ambiguous short sha from an unknown one
		return "", false, fmt.Sprintf("brief Base %s is not a commit here: %v", base, err)
	}
	wts, err := repo.GitOut("-C", main, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false, err.Error()
	}
	for _, stanza := range strings.Split(wts, "\n\n") {
		wt, _, _ := strings.Cut(strings.TrimPrefix(stanza, "worktree "), "\n")
		if !strings.Contains(stanza+"\n", "\nbranch refs/heads/"+branch+"\n") {
			continue
		}
		if strings.Contains(stanza, "\nprunable") { // its directory is gone, git still holds the branch for it
			return "", false, fmt.Sprintf("branch %s is held by the stale worktree entry %s: git -C %s worktree prune%s", branch, wt, repo.ShellWord(main), ownerNote())
		}
		return "", false, fmt.Sprintf("branch %s is checked out in worktree %s: git -C %s worktree remove %s%s", branch, wt, repo.ShellWord(main), repo.ShellWord(wt), ownerNote())
	}
	tip, err = repo.GitOut("-C", main, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return full, true, ""
	}
	var ee *exec.ExitError
	switch _, err := repo.DoneRun(main, "git", "merge-base", "--is-ancestor", full, tip); {
	case errors.As(err, &ee) && ee.ExitCode() == 1:
		return "", false, fmt.Sprintf("branch %s exists at %s, not on Base %s", branch, tip, full)
	case err != nil:
		return "", false, err.Error()
	}
	return tip, false, ""
}

var (
	// worktree.branch_prefix in any spelling (dotted, quoted, inline table; agent-deck's TOML reader ignores case), matched on
	// the line behind its table's name, so a comment, a longer key and another table's key never match; an inline table matches
	// on the word alone
	branchPrefixKeyRe = regexp.MustCompile(`(?i)^["']?worktree["']?\s*(?:\.\s*["']?branch_prefix["']?\s*=|=\s*\{.*branch_prefix)`)
	branchPrefixRe    = regexp.MustCompile(`^branch_prefix\s*=\s*(?:"([^"\\]*)"|'([^']*)')\s*(?:#.*)?$`)
)

// worktreeBranchPrefix is agent-deck's [worktree] branch_prefix, "feature/" when unset, from the config file agent-deck
// itself uses: it prints the prefix nowhere, but config get names that file (probed 2026-12-21, v1.16.46). A failed call,
// an answer without the path, a file or a branch_prefix line it cannot read is an error, so the launch stops before horde
// creates a branch of another name; a file that does not exist sets no prefix.
// ponytail: a line scan of one TOML key (basic and literal strings, no escapes; another spelling of the key refuses, and so
// does an inline worktree table with the word branch_prefix anywhere after it, a trailing comment included: a false refusal,
// but never a wrong branch), until agent-deck prints the prefix
func worktreeBranchPrefix(profile string) (string, error) {
	args := deck.DeckArgs(profile, "config", "get", "theme", "--json") // any key does: the answer's path is the file
	out, err := deck.Run(".", args...)
	if err != nil {
		return "", fmt.Errorf("cannot ask agent-deck for its config file: %w", err)
	}
	var answer struct{ Path string }
	// text agent-deck printed before its JSON is skipped, as in its launch answer
	if err := json.NewDecoder(strings.NewReader(out[max(strings.Index(out, "{"), 0):])).Decode(&answer); err != nil || !filepath.IsAbs(answer.Path) {
		return "", fmt.Errorf("agent-deck %s: no config file path in %q", strings.Join(args, " "), repo.OneLine(out, 200))
	}
	path := answer.Path
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("cannot read agent-deck's config file: %w", err)
	}
	section := ""
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			section, _, _ = strings.Cut(strings.NewReplacer("[", "", " ", "", `"`, "", "'", "").Replace(line), "]")
			section += "."
			continue
		}
		if !branchPrefixKeyRe.MatchString(section + line) {
			continue
		}
		m := branchPrefixRe.FindStringSubmatch(line)
		if m == nil { // a dotted or quoted key, an inline table: refused, never taken as unset
			return "", fmt.Errorf("cannot read agent-deck's branch prefix in %s: %s", path, line)
		}
		return os.ExpandEnv(m[1] + m[2]), nil
	}
	return "feature/", nil
}

// existingSession is the refusal for a session titled id in profile's agent-deck list (the profile the launch names),
// in any state; a list that cannot be read is a refusal too, never a pass.
func existingSession(profile, main, id string) string {
	data, err := deck.Run(".", deck.DeckArgs(profile, "list", "--json")...)
	var rows []struct{ ID, Title, Status, Path string }
	if err == nil {
		err = json.Unmarshal([]byte(data), &rows)
	}
	if err == nil {
		var ids []string
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		err = deck.CheckOwnRow(profile, ids)
	}
	if err != nil {
		return fmt.Sprintf("cannot list agent-deck sessions: %v", err)
	}
	otherStatus, otherPath := "", ""
	for _, r := range rows {
		if r.Title != id {
			continue
		}
		if r.Path != "" {
			if at, _ := repo.MainCheckout(repo.RealPath(r.Path)); at == "" || !repo.SamePath(at, main) {
				if otherPath == "" {
					otherStatus, otherPath = r.Status, r.Path
				}
				continue
			}
		}
		return fmt.Sprintf("session %s exists (state %s): agent-deck -p %s session stop %s; agent-deck -p %s remove %s%s", id, r.Status, profile, r.ID, profile, r.ID, ownerNote())
	}
	if otherPath != "" {
		return fmt.Sprintf("session %s exists (state %s) in %s, not in this repository: leave it alone and give this task another id (rename the task directory and the id in the brief)", id, otherStatus, otherPath)
	}
	return ""
}

// ownerNote follows commands that a dispatcher (HORDE_BECK_REPO set) cannot run outside its sandbox: git worktree
// (beckGitDeny) and agent-deck -p commands in launch, existingSession, spawnWoke and adopt.
func ownerNote() string {
	if os.Getenv(beckRepoEnv) != "" {
		return " (a dispatcher cannot run this: ask the owner to run it)"
	}
	return ""
}

// existingWorktree is the refusal for the path agent-deck would create the task's worktree at, already present. It lists
// git worktrees first, printing `git worktree remove` with ownerNote for a registered worktree or `trash` for a
// non-worktree path.
func existingWorktree(main, path string) string {
	wts, err := repo.GitOut("-C", main, "worktree", "list", "--porcelain")
	if err != nil { // never call a path "not a git worktree" unproven: it may hold uncommitted work
		return fmt.Sprintf("cannot list git worktrees: %v", err)
	}
	for _, line := range strings.Split(wts, "\n") {
		if wt, ok := strings.CutPrefix(line, "worktree "); ok && repo.SamePath(wt, path) { // git lists resolved paths
			return fmt.Sprintf("worktree %s exists: git -C %s worktree remove %s%s", wt, repo.ShellWord(main), repo.ShellWord(wt), ownerNote())
		}
	}
	return fmt.Sprintf("worktree path %s exists and is not a git worktree: move it away (trash %s)", path, repo.ShellWord(path))
}
