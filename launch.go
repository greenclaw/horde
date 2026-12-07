package main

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
)

// launchTimeout bounds agent-deck launch, which waits for the session to be ready before it sends the message.
var launchTimeout = adoptSendTimeout

const launchUsage = "usage: horde launch <task dir> --harness claude|kimi [--model m] [--effort e]"

var (
	briefModelRe  = regexp.MustCompile(`(?m)^Model:[ \t]*(\S+)[ \t]*(?:Effort:[ \t]*(\S+))?[ \t]*$`)
	briefModelAlt = regexp.MustCompile(`(?m)^Model:.* \| .*$`)
)

// endedTask is the refusal text for a task dir whose task already ended (closed, or shipped with ok true), else "".
// A failed ship is not ended. Shared by launch and adopt.
func endedTask(dir string) string {
	state, detail, file, finished := taskState(dir)
	if !finished {
		return ""
	}
	if detail != "" {
		state += " " + detail
	}
	return fmt.Sprintf("task %s already ended (%s, %s); write the new brief under a new task id", filepath.Base(dir), state, file)
}

// runLaunch starts an executor session for a task: the only way a beck launches one. It builds the agent-deck command
// itself (always -w task/<ID>, -location subdirectory, the launch line as -message-file, the harness's wrapper and model),
// so the beck cannot start an unbriefed or unconfined session through it.
func runLaunch(args []string, stdout, stderr io.Writer) int {
	var task, harness, model, effort string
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
	if harness != "claude" && harness != "kimi" {
		return refuse("harness %q: only claude and kimi are launched here (agy stays an owner or lead launch)", harness)
	}
	dir, err := resolveTask(task)
	if err != nil {
		return refuse("%v", err)
	}
	id := filepath.Base(dir)
	main, ok := mainCheckout(dir)
	if !ok || !samePath(dir, filepath.Join(main, ".horde", "tasks", id)) {
		return refuse("task dir is not under .horde/tasks")
	}
	if msg := endedTask(dir); msg != "" {
		return refuse("%s", msg)
	}
	briefPath := filepath.Join(dir, "brief.md")
	brief, err := parseBrief(briefPath)
	if err != nil {
		return refuse("%v", err)
	}
	text, _ := os.ReadFile(briefPath)
	switch m := modeRe.FindSubmatch(text); {
	case brief.methodology == "" || strings.Contains(brief.methodology, " | "):
		return refuse("brief Methodology must have one chosen value")
	case !brief.hasStageOwners:
		return refuse("brief has no ## Stage owners section")
	case !brief.hasDoneWhen:
		return refuse("brief has no ## Done when section")
	case m == nil || string(m[1]) != "session":
		return refuse("brief Mode must be session: an executor launched here is a child session in its own worktree")
	}
	for _, name := range []string{"stop-check.json", "report.json"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return refuse("task already has %s", name)
		}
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
	wrapper := filepath.Join(home, ".local", "bin", "ctx-500k")
	if harness == "kimi" {
		if flagModel != "" && flagModel != "k3-256k" {
			return refuse("kimi runs k3-256k, not %q", flagModel)
		}
		model, wrapper = "k3-256k", filepath.Join(home, ".local", "bin", "kimi-k3-env")
	}
	if model == "" {
		return refuse("no model: the brief's Model line offers alternatives or is missing; pass --model")
	}

	launchPath := filepath.Join(dir, "launch.txt")
	launch := fmt.Sprintf("Task %s: implement. Brief: %s", id, briefPath)
	if data, err := os.ReadFile(launchPath); err == nil {
		launch = strings.TrimSpace(string(data))
		if m := launchRe.FindStringSubmatch(launch); strings.Contains(launch, "\n") || m == nil || m[1] != id ||
			!strings.Contains(launch, "/.horde/tasks/"+id+"/brief.md") {
			return refuse("launch.txt is not in the launch form")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return refuse("%v", err)
	} else if err := writeAtomic(launchPath, []byte(launch+"\n")); err != nil {
		return refuse("cannot write launch.txt: %v", err)
	}

	argv := []string{"launch", "-c", "claude", "-t", id, "-w", "task/" + id, "-location", "subdirectory",
		"-message-file", launchPath, "-wrapper", wrapper + " {command}", "-model", model, "-effort", effort, "-json"}
	// one nesting level: a launch from a sub-session names that session's parent, else completion events reach nobody
	if cur, err := doneRun(".", "agent-deck", "session", "current", "--json"); err == nil {
		var s struct {
			Parent string `json:"parent_session_id"`
		}
		if json.Unmarshal([]byte(cur), &s) == nil && s.Parent != "" {
			argv = append(argv, "-parent", s.Parent)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), launchTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agent-deck", append(argv, main)...)
	var seen bytes.Buffer
	cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = ".", io.MultiWriter(stdout, &seen), stderr, 5*time.Second
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) { // the kill can leave the session and its worktree behind
			branch := "feature/task/" + id + " or task/" + id // agent-deck may prefix the -w name; its JSON names the real one
			var out struct {
				Branch string `json:"worktree_branch"`
			}
			if json.NewDecoder(&seen).Decode(&out) == nil && out.Branch != "" {
				branch = out.Branch
			}
			return refuse("agent-deck launch timed out after %s; session %s and a worktree for branch %s (under %s/.worktrees) may remain.\n"+
				"check agent-deck list --json -all, then: agent-deck session stop %s; agent-deck remove %s; git -C %s worktree list; git -C %s worktree remove <that worktree>",
				launchTimeout, id, branch, main, id, id, main, main)
		}
		return refuse("agent-deck launch: %v", err)
	}
	fmt.Fprintf(stdout, "launch: ok (%s on %s, effort %s)\n", harness, model, effort)
	return 0
}
