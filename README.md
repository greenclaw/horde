<h1>Horde</h1>

<p><b>Parallel Claude Code sessions. Done means committed and reviewed.</b></p>

<p>
  Horde lets one developer run many Claude Code sessions at once: a lead session writes the brief,
  executors work in their own git worktrees, code checks every claim of done, and fresh reviewers gate the merge.
</p>

<p>
  <a href="LICENSE"><img alt="License: AGPL-3.0" src="https://img.shields.io/badge/license-AGPL--3.0-0B7468"></a>
  <img alt="Go version" src="https://img.shields.io/github/go-mod/go-version/greenclaw/horde?color=0B7468">
  <a href="https://github.com/greenclaw/horde/actions/workflows/ci.yml"><img alt="CI status" src="https://img.shields.io/github/actions/workflow/status/greenclaw/horde/ci.yml?branch=main&label=ci"></a>
  <a href="https://github.com/greenclaw/horde/actions/workflows/security.yml"><img alt="Security status" src="https://img.shields.io/github/actions/workflow/status/greenclaw/horde/security.yml?branch=main&label=security"></a>
  <a href="https://github.com/greenclaw/horde/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/greenclaw/horde?color=0B7468"></a>
</p>

<p>
  <a href="#install">Install</a> &middot; <a href="#how-it-works">How it works</a> &middot; <a href="#commands">Commands</a> &middot; <a href="https://greenclaw.github.io/horde/">Site</a>
</p>

<p>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/flow-dark.svg">
    <img alt="How a Horde task moves: the lead writes a brief, horde launch hands work to three executors in their own worktrees, the stop hook refuses one executor's first claim of done until its work is committed, horde gate sends one fix round back to the same executor and then turns clean, and horde ship merges the pull request and removes the worktree." src="docs/assets/flow-light.svg" width="100%">
  </picture>
</p>

With many sessions running at once, two things go wrong: an agent says it is done and nobody looks at the work, and review findings get lost between sessions. Horde writes each hand-off down as a file, lets only committed work with a valid report through, has it reviewed by a fresh session, and sends every review finding back to the session that made the change.

## What Horde guarantees

| Guarantee | Enforced by |
|---|---|
| An executor cannot finish on a claim alone: its report must be valid and its branch must hold a commit of its own; work left uncommitted goes no further. | The Claude Code stop hook, and `horde gate`, which refuses a tree with uncommitted work |
| Only accepted, reviewed work ships, at the commit that was accepted. | `horde ship` refuses a task without acceptance, without a review its brief names, or with a pull request head past the accepted commit (unless the later commits touch only the profile's post-accept paths, or merge the brief's base branch cleanly and otherwise touch only those paths) |
| Every reviewer finding reaches the executor. | `horde gate` sends each one as a fix round; a third round needs the lead's written decision |
| Cleanup never loses work. | `horde done`, run by `horde ship` and `horde close`, removes the session and the worktree only from a clean tree, deletes the branch only once the merge is proven, and leaves anything it cannot prove safe |

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/terminal-dark.svg">
  <img alt="The same task in the lead's terminal: horde launch starts the executor, the stop hook refuses its first claim of done because nothing is committed, horde gate sends one fix round and then reports clean, and horde ship prints DONE." src="docs/assets/terminal-light.svg" width="100%">
</picture>

The terminal shows the same task from the lead's side. The **lead** is the Claude Code session you talk to: it writes specs and ships, and does not write the code. An **executor** is a child session that implements one task in its own worktree. The **brief** is the task file the lead writes; the **report** is the file the executor hands back.

<details>
<summary>The same flow as a diagram</summary>

```mermaid
flowchart LR
    A["Lead writes the brief<br/>.horde/tasks/FIX-1/brief.md"] --> B["horde launch<br/>executor in its own worktree"]
    B --> C["Executor implements,<br/>commits, writes report.json"]
    C --> D{"Stop hook:<br/>report valid,<br/>work committed?"}
    D -- no --> C
    D -- yes --> E["horde gate<br/>risk list, reviewers"]
    E -- findings --> F["Fix round sent<br/>to the same executor"]
    F --> C
    E -- clean --> G["horde ship<br/>push, PR, merge"]
```

</details>

- **Lead.** Writes the brief, accepts the report, runs the gate, ships. It does no ticket work itself.
- **Executor.** Implements, runs the checks the brief lists, commits to its own branch, answers fix rounds. It never pushes or merges.
- **Brief.** `.horde/tasks/<ID>/brief.md` in the main checkout: objective, decisions already made, scope, the commands that prove it is done, and who owns each stage. The launch message carries only the task id and the brief's path.
- **Report.** `report.json` next to the brief: the status, a summary, decisions, deviations, residual risk. A Claude Code stop hook refuses the executor's "done" while the report is missing or invalid, or while its work is not committed.
- **Gate.** `horde gate` accepts the report, sends the executor a risk list from a read-only agent, then runs one fresh headless reviewer per review kind the brief names. Every finding goes back to the same executor as a fix round until the reviews come back clean, or the gate hands the decision to the lead.

Horde lives in the repository it manages: `.horde/` sits in the main checkout, is kept out of git through `.git/info/exclude`, and is found from any worktree.

## Install

On macOS or Linux, with [Go](https://go.dev/dl/) 1.27.5 or newer:

```bash
go install github.com/greenclaw/horde/cmd/horde@latest
horde install
```

`horde: command not found`? Run `"$(go env GOPATH)/bin/horde" install`. To update, run `go install` again, then `"$(go env GOPATH)/bin/horde" install` (a plain `horde` could still be the old copy) and `horde init --all`.

Horde also needs the programs below. `horde install` names each one it does not find, with its install command.

| Program | Used for |
|---|---|
| git, [gh](https://cli.github.com/) (logged in) | worktrees, branches, pull requests |
| [Claude Code](https://code.claude.com/docs/en/overview) | the lead, executors, reviewers (`claude -p`) |
| [agent-deck](https://github.com/asheshgoplani/agent-deck), tmux | launching and messaging executor sessions |
| sqlite3 | only for Antigravity executors: `horde status`, and the proof that the task line arrived |

`horde install` writes the `delegate` skill to `<claude dir>/skills/delegate` and the two review workflows (`plan-review-gate` critiques a plan before the work, `dev-review-gate` reviews the finished change) to `<claude dir>/workflows/`, and merges the six hooks below into `<claude dir>/settings.json` (`<claude dir>` is `--claude-dir`, else `$CLAUDE_CONFIG_DIR`, else `~/.claude`). A binary that is not on your `PATH` is copied to `~/.local/bin` (or `--dir`). Your other settings and hooks stay, a changed settings file is backed up next to it first, and a skill or workflow you edited is moved to `skill-backup/` or `workflow-backup/` in Horde's data directory before the new one takes its place. It writes no settings, and prints the hooks instead, with `--print-only`, when the settings file is not a JSON object, and when your managed settings set `allowManagedHooksOnly`.

<details>
<summary>The six hooks it registers</summary>

| Claude Code hook | Command | What it does |
|---|---|---|
| `SessionStart` | `horde hook session-start` | points a session in a Horde repository to `.horde/HORDE.md` |
| `PreToolUse` (Agent) | `horde hook pre-tool` | in a Horde repository, refuses an Agent call that starts an executor (its prompt has the launch form's `Brief: <path>/brief.md`, or the profile lists its type in `Executor agent types`) without a model, or with a missing or incomplete brief or an ended task; every other call passes, one that only cites a brief included |
| `PostToolUse`, `PostToolUseFailure` (Bash) | `horde hook post-tool` | marks a mailbox letter as taken once the session has read it |
| `Stop`, `SubagentStop` | `horde hook stop` | refuses an executor's claim of completion without a valid report, or with nothing committed |

</details>

A hook never fails a session: its handler swallows its own errors and exits 0, and it prints only a refused Agent call, a stop decision or the session-start pointer. An Agent call it cannot judge passes, with one line on stderr. The stop check runs only for a session launched as an executor whose last message claims completion with the line `Report: <path>/report.json`.

## Quick start

```bash
cd ~/projects/myapp
horde init
```

This creates `.horde/` in the main checkout (the contract every session reads, the brief form, this project's `profile.md` with what it could detect) and never touches `CLAUDE.md` or `.gitignore`. It ends with the one command that starts a Claude Code session there in agent-deck. Open that session and type one sentence:

```
delegate ticket 12
```

The session asks you once about the choices `horde init` could not make, writes the brief, launches the executor, checks its claim of done and gates it through the reviews. Then it opens the pull request, or ships it when the profile has a `Ship command` (a repository with a GitHub origin starts with `Ship command: none`; set it to `pr-merge` and Horde waits for the checks and merges the accepted pull request itself). You run none of the task commands yourself.

On a new agent-deck install:

- An executor may stop at a permission prompt in its own session: open that session and answer, or set the permission mode you want in agent-deck's config (`[claude] auto_mode` or `dangerous_mode`, both off by default).
- For the lead session to wake when an executor finishes, set `[inbox] wake_parents = true` there.

## Commands

From Launch on, the lead session runs these. `<task>` is a task directory such as `~/projects/myapp/.horde/tasks/FIX-1`. `horde --help` prints the full syntax.

<details>
<summary>All commands, grouped by stage</summary>

| Stage | Command | What it does |
|---|---|---|
| Set up | `horde install` | installs the binary, the `delegate` skill and the two review workflows, writes the hooks into the Claude Code user settings |
| | `horde init [dir]`, `horde init --all` | installs or updates `.horde/` in a repository |
| Launch | `horde launch <task> --harness claude\|kimi` | starts the executor session from the brief |
| | `horde adopt <task> <session>` | makes a fresh Claude session you started the executor; refuses an incomplete brief or a task that already has an executor |
| Watch | `horde status <task>` | session state, last output, commits, report check, fix rounds |
| | `horde tasks [--all] [--lead <title>]` | unfinished tasks, one line each (one lead's with `--lead`) |
| | `horde send <task> <file>` | sends the executor a fix round or a message via the mailbox; prints its status first; a fix round is refused once if it committed since your last look (`--anyway` sends it) |
| | `horde mail read <id> \| list \| ring <id>` | reads, lists, or re-rings mailbox messages for the calling session |
| | `horde model <task> opus\|sonnet\|haiku\|<agy model id>` | switches a running Claude or Antigravity executor's model |
| Accept | `horde report new\|put\|check <task>` | report skeleton, hand-in, validation |
| | `horde gate <task>` | acceptance, risk list, reviewers, fix rounds |
| | `horde review <task> <kind> <file>` | records a review the lead ran itself |
| | `horde critique <task> <run>` | records the plan critique a brief claims |
| Ship | `horde ship <task> [<pr>]` | pushes, opens the PR, runs the ship command, cleans up what it can prove merged |
| | `horde ship --tasks <task> <task>...` | merges several accepted tasks into one integration PR |
| | `horde done <task>` | removes a merged task's session, worktree and branch |
| | `horde close <task> <reason>` | ends a task that will not ship |
| | `horde docker list\|stop\|remove [<name>...]` | cleans up the project's own containers (with their unnamed volumes), images, and task volumes and networks, by the name patterns the profile's `Docker` key allows |
| Improve | `horde feedback <text>` | records a problem with Horde itself |
| | `horde remind <YYYY-MM-DD> <text>` | a dated check, offered when due |
| | `horde watch --repo <dir>` | one tick: delivers feedback, reminders and executor notices to live leads |
| | `horde take <id>` | claims a delivered notice |
| | `horde digest` | recurring problems and fix-round statistics from past sessions |
| Other | `horde dispatcher` | launches an experimental coordinator (the dispatcher) that cannot write product code; `horde beck` is its old name |
| | `horde allow <repo dir>...` | asks you once, in a window, to let the calling session start dispatchers and stopped sessions in those repositories; `--revoke` ends it, `--list` shows what counts |
| | `horde profile set <key> <value>` | sets one key of `.horde/profile.md`; a key that widens what an agent may do or run (`Docker`, `Post-accept paths`, `Regenerable`, `Ship command`, `Code dirs`, `Open dirs`) asks you first, in a window |
| | `horde spawn <repo dir> --message-file <file>` | starts the dispatcher of another repository you allowed, or with `--session <title>` a stopped session there; `--restart` restarts a live idle one with fresh settings |
| | `horde version` | the release or commit the binary was built from |
| | `horde hook pre-tool\|post-tool\|stop\|session-start` | called by Claude Code hooks, not by you |

</details>

## Design principles

- **Code controls what code can control.** A rule that a hook or a command can check is enforced there. A rule left in text names the code that enforces it, or says why code cannot.
- **Each part is temporary.** Every part of Horde names the native Claude Code feature that would replace it. When that feature ships, the part is deleted.
- **Process weight follows risk.** Texts and documents get the executor's checks and the lead's acceptance. Code that acts in every session or cannot be undone gets reviewers and fix rounds. A heavy process on a safe change only costs speed.
- **The checks stop a careless agent, not a cheating one.** Reviewers and the gate read the code itself.

## Status

Horde is early. It is built around one developer's setup: macOS, Claude Code, agent-deck and GitHub. The `--plist` options print macOS LaunchAgents. No hook of Horde checks a raw `agent-deck launch`; `horde launch` checks the brief and the model itself. Commands, file formats and templates change without notice.

## Further reading

- [synthesis.md](synthesis.md) compares ten agent harnesses and how each one delegates work.
- [delegation-recommendation.md](delegation-recommendation.md) is the design Horde is built from.- [internal/horde/templates/HORDE.md](internal/horde/templates/HORDE.md) is the contract installed into each repository, and [skills/delegate/SKILL.md](skills/delegate/SKILL.md) is the lead's procedure.

## Contributing

Issues are welcome; pull requests from outside are not accepted for now. See [CONTRIBUTING.md](CONTRIBUTING.md). To report a vulnerability, see [SECURITY.md](SECURITY.md).

## License

Horde is licensed under the GNU Affero General Public License v3.0 - see [LICENSE](LICENSE).

Copyright (C) 2026 Roman Varnava (@greenclaw)
