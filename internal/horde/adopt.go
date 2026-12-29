package horde

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/hooks"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const adoptUsage = "usage: horde adopt [--profile <agent-deck profile>] <task dir> <session id or title>"

// agent-deck session send may wait ten minutes for readiness; horde must not kill it first.
var adoptSendTimeout = 11 * time.Minute

type adoptSession struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Path           string `json:"path"`
	Claude         string `json:"claude_session_id"`
	Profile        string `json:"profile"`
	Tool           string `json:"tool"`
	TranscriptPath string `json:"transcript_path"`
	Parent         string `json:"parent_session_id"`
}

func adoptProfile(s string) string {
	if s == "" {
		return "default"
	}
	return s
}

// runAdopt makes a fresh, owner-started Claude session the executor of a task. It runs the same brief checks as
// runLaunch (except Mode), refuses a target outside the lead's own agent-deck profile or a --profile other than
// it (cross-profile parents do not work), checks the session is fresh (adoptFresh), calls target commands with the
// target's `-p` profile, sets the parent (or the lead's parent), writes launch.txt if absent, sends the launch line via
// adoptSend, and prints reportMissingIDs, reportWriteOverlap and, for a session in this
// repository, reportDenied on stdout with prefix `adopt:`.
func runAdopt(args []string, stdout, stderr io.Writer) int {
	var profileFlag string
	var pos []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--profile" && i+1 < len(args) && args[i+1] != "" && !strings.HasPrefix(args[i+1], "-"):
			i++
			profileFlag = args[i]
		case strings.HasPrefix(a, "--profile=") && a != "--profile=" && !strings.HasPrefix(a, "--profile=-"):
			profileFlag = strings.TrimPrefix(a, "--profile=")
		case strings.HasPrefix(a, "-"):
			fmt.Fprintln(stderr, adoptUsage)
			return 64
		default:
			pos = append(pos, a)
		}
	}
	if args = pos; len(args) != 2 {
		fmt.Fprintln(stderr, adoptUsage)
		return 64
	}
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stdout, "adopt: refused "+format+"\n", a...)
		return 1
	}
	task, err := report.ResolveTask(args[0])
	if err != nil {
		return refuse("%v", err)
	}
	id := filepath.Base(task)
	main, ok := repo.MainCheckout(task)
	if !ok || !repo.SamePath(task, filepath.Join(main, ".horde", "tasks", id)) {
		return refuse("task dir is not under .horde/tasks")
	}
	if msg := hooks.EndedTask(task); msg != "" {
		return refuse("%s", msg)
	}
	briefPath := filepath.Join(task, "brief.md")
	brief, err := report.ParseBrief(briefPath)
	if err != nil {
		return refuse("%v", err)
	}
	if why := brief.Problem(); why != "" {
		return refuse("%s", why)
	}
	briefText, err := os.ReadFile(briefPath)
	if err != nil {
		return refuse("%v", err)
	}
	if why := ticketRefusal(main, briefText); why != "" {
		return refuse("%s", why)
	}
	if why := duplicateTicketRefusal("adopt", main, task, briefText, stderr); why != "" {
		return refuse("%s", why)
	}
	for _, name := range []string{"stop-check.json", "report.json"} {
		if _, err := os.Lstat(filepath.Join(task, name)); err == nil {
			return refuse("task already has %s", name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return refuse("%v", err)
		}
	}

	if why := gate.ReviewLineRefusal(task); why != "" {
		return refuse("%s", why)
	}

	if why := gate.CritiqueRefusal(task); why != "" {
		return refuse("%s", why)
	}

	launchPath := filepath.Join(task, "launch.txt")
	launch := fmt.Sprintf("Task %s: implement. Brief: %s", id, briefPath)
	launchExists := false
	if data, err := os.ReadFile(launchPath); err == nil {
		launchExists = true
		launch = strings.TrimSpace(string(data))
		m := hooks.LaunchRe.FindStringSubmatch(launch)
		if strings.Contains(launch, "\n") || m == nil || m[1] != id ||
			!strings.Contains(launch, "/.horde/tasks/"+id+"/brief.md") {
			return refuse("launch.txt is not in the launch form")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return refuse("%v", err)
	}

	profile, err := deck.CallerProfile(profileFlag, main, false, stderr)
	if err != nil {
		return refuse("%v", err)
	}
	current, err := deck.Run(".", deck.DeckArgs(profile, "session", "current", "--json")...)
	if err != nil {
		return refuse("not inside an agent-deck session: %v", err)
	}
	var lead adoptSession
	if err := json.Unmarshal([]byte(current), &lead); err != nil || lead.ID == "" {
		return refuse("agent-deck session current returned no calling session")
	}
	if profileFlag != "" && profileFlag != adoptProfile(lead.Profile) {
		return refuse("--profile %s is not the lead's agent-deck profile %s: adopt links the session to the lead, and cross-profile parents do not work", profileFlag, adoptProfile(lead.Profile))
	}
	list, err := deck.Run(".", deck.DeckArgs(profile, "list", "--json", "-all")...)
	if err != nil {
		return refuse("%v", err)
	}
	var all []adoptSession
	if err := json.Unmarshal([]byte(list), &all); err != nil {
		return refuse("agent-deck list --json: %v", err)
	}
	var matches, sameProfile []adoptSession
	for _, s := range all {
		if s.ID == args[1] || s.Title == args[1] {
			matches = append(matches, s)
			if adoptProfile(s.Profile) == adoptProfile(lead.Profile) { // cross-profile parents do not work (ADOPT-1)
				sameProfile = append(sameProfile, s)
			}
		}
	}
	if len(sameProfile) == 0 {
		if len(matches) > 0 {
			return refuse("session %s is in another agent-deck profile (%s, not the lead's %s): cross-profile parents do not work", matches[0].ID, adoptProfile(matches[0].Profile), adoptProfile(lead.Profile))
		}
		return refuse("agent-deck session %q not found", args[1])
	}
	if len(sameProfile) > 1 {
		return refuse("agent-deck session title %q is ambiguous", args[1])
	}
	target := sameProfile[0]
	if target.ID == lead.ID {
		return refuse("session %s is the calling session", target.ID)
	}
	// the calls about the target name its own profile, as deck.DeckSession.Run does
	tp := adoptProfile(target.Profile)
	if target.Tool != "claude" {
		return refuse("session %s is not claude (tool %q)", target.ID, target.Tool)
	}
	shown, err := deck.Run(".", deck.DeckArgs(tp, "session", "show", target.ID, "--json")...)
	if err != nil {
		return refuse("%v", err)
	}
	var detail adoptSession
	if err := json.Unmarshal([]byte(shown), &detail); err != nil {
		return refuse("agent-deck session show: %v", err)
	}
	transcript := detail.TranscriptPath
	if transcript == "" {
		transcript = target.TranscriptPath
	}
	if transcript == "" && target.Claude != "" && target.Path != "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return refuse("cannot locate the Claude transcript: %v", err)
		}
		project := strings.Map(func(r rune) rune {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
				return r
			default:
				return '-'
			}
		}, filepath.Clean(target.Path))
		dir := filepath.Join(home, ".claude", "projects", project)
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return refuse("cannot find the session transcript")
		}
		transcript = filepath.Join(dir, target.Claude+".jsonl")
	}
	fresh, err := adoptFresh(transcript)
	if err != nil {
		return refuse("cannot read Claude transcript: %v", err)
	}
	if !fresh {
		has, err := executor.TranscriptHasLine(transcript, launch)
		if err != nil {
			return refuse("cannot read Claude transcript: %v", err)
		}
		if has {
			return refuse("session already has this task's launch message; inspect it with horde status %s and send further messages with horde send %s <file>", repo.ShellWord(task), repo.ShellWord(task))
		}
		return refuse("session already has a user message; run /clear in that session (or launch a new one) and adopt again")
	}

	fmt.Fprintf(stdout, "adopt: checked task %s and session %s\n", id, target.ID)
	parent := lead.ID
	if lead.Parent != "" {
		parent = lead.Parent
	}
	if _, err := deck.Run(".", deck.DeckArgs(tp, "session", "set-parent", target.ID, parent)...); err != nil {
		return refuse("%v", err)
	}
	fmt.Fprintf(stdout, "adopt: parent set to %s\n", parent)
	if !launchExists {
		if err := repo.WriteAtomic(launchPath, []byte(launch+"\n")); err != nil {
			return refuse("cannot write launch.txt: %v; parent is already set", err)
		}
	}
	if err := adoptSend(tp, target.ID, launch); err != nil {
		// horde status finds a session without stop-check.json only via feature/task/<ID> or task/<ID>
		// (deck.WorktreeByTask); a session in the main checkout or another branch gets session output.
		look := fmt.Sprintf("agent-deck -p %s session output %s%s", tp, target.ID, ownerNote())
		if wts, werr := deck.ListWorktrees(main); werr == nil {
			if wt, berr := deck.WorktreeByTask(wts, id); berr == nil && repo.SamePath(wt.Path, target.Path) {
				look = "horde status " + repo.ShellWord(task)
			}
		}
		return refuse("%v; parent is already set; check whether the launch message arrived (%s) before adopting again", err, look)
	}
	fmt.Fprintln(stdout, "adopt: launch sent")
	reportMissingIDs("adopt", main, briefPath, brief.Base, stdout, stdout)
	tree := linkedWorktree(target.Path)
	reportWriteOverlap("adopt", main, task, tree, briefText, stdout)
	if tree == "" { // a session in the main checkout
		tree = main
	}
	if m, ok := repo.MainCheckout(target.Path); ok && repo.SamePath(m, main) { // elsewhere other rules hold
		reportDenied("adopt", main, tree, brief.Base, briefText, stdout)
	}
	fmt.Fprintln(stdout, "adopt: ok")
	return 0
}

// adoptSend sends the launch line to target via `agent-deck -p <profile> session send` under adoptSendTimeout.
func adoptSend(profile, target, launch string) error {
	ctx, cancel := context.WithTimeout(context.Background(), adoptSendTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agent-deck", deck.DeckArgs(profile, "session", "send", target, launch)...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = ".", deck.Env(), 5*time.Second
	_, err := cmd.Output()
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	return fmt.Errorf("agent-deck -p %s session send %s: %w", profile, target, err)
}

// adoptFresh matches executorTask's definition of a user message. A transcript that does not exist yet is fresh.
func adoptFresh(path string) (bool, error) {
	if path == "" {
		return true, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		var d struct {
			Type   string
			IsMeta bool
		}
		if json.Unmarshal(line, &d) == nil && d.Type == "user" && !d.IsMeta {
			return false, nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return true, nil
			}
			return false, err
		}
	}
}
