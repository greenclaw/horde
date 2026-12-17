<h1>Horde</h1>

<p><b>Parallel Claude Code sessions. Done means the checks passed.</b></p>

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
    <img alt="How a Horde task moves: the lead writes a brief, horde launch hands work to three executors in their own worktrees, the stop hook refuses one executor's first claim of done until its checks pass, horde gate sends one fix round back to the same executor and then turns clean, and horde ship merges the pull request and removes the worktree." src="docs/assets/flow-light.svg" width="100%">
  </picture>
</p>

With many sessions running at once, two things go wrong: an agent reports done when its checks never ran, and review findings get lost between sessions. Horde writes each hand-off down as a file, checks every claim of done with code, and sends every review finding back to the session that made the change.

## What Horde guarantees

| Guarantee | Enforced by |
|---|---|
| An executor cannot finish on a claim alone: its report must be valid, and every check it lists must have run and passed after its last change. | The Claude Code stop hook and a per-session ledger of the commands it ran |
| Only accepted, reviewed work ships, at the commit that was accepted. | `horde ship` refuses a task without acceptance, without a review its brief names, or with a pull request head past the accepted commit (unless the later commits touch only the profile's post-accept paths, or merge the brief's base branch cleanly and otherwise touch only those paths) |
| Every reviewer finding reaches the executor. | `horde gate` sends each one as a fix round; a third round needs the lead's written decision |
| Cleanup never loses work. | `horde done`, run by `horde ship` and `horde close`, removes the session and the worktree only from a clean tree, deletes the branch only once the merge is proven, and leaves anything it cannot prove safe |

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/terminal-dark.svg">
  <img alt="The same task in the lead's terminal: horde launch starts the executor, the stop hook refuses its first claim of done because go test never ran, horde gate sends one fix round and then reports clean, and horde ship prints DONE." src="docs/assets/terminal-light.svg" width="100%">
</picture>

The terminal shows the same task from the lead's side. The **lead** is the Claude Code session you talk to: it writes specs and ships, and does not write the code. An **executor** is a child session that implements one task in its own worktree. The **brief** is the task file the lead writes; the **report** is the file the executor hands back.

<details>
<summary>The same flow as a diagram</summary>

```mermaid
flowchart LR
    A["Lead writes the brief<br/>.horde/tasks/FIX-1/brief.md"] --> B["horde launch<br/>executor in its own worktree"]
    B --> C["Executor implements,<br/>commits, writes report.json"]
    C --> D{"Stop hook:<br/>report valid, checks ran<br/>after the last change?"}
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
- **Report.** `report.json` next to the brief: what changed, which checks ran, decisions, deviations, residual risk. A Claude Code stop hook refuses the executor's "done" while the report is missing, invalid, or names a check that did not run and pass after the last change.
- **Gate.** `horde gate` accepts the report, sends the executor a risk list from a read-only agent, then runs one fresh headless reviewer per review kind the brief names. Every finding goes back to the same executor as a fix round until the reviews come back clean, or the gate hands the decision to the lead.

Horde lives in the repository it manages: `.horde/` sits in the main checkout, is kept out of git through `.git/info/exclude`, and is found from any worktree.

## Install

Horde is built from source. You need:

| Tool | Used for |
|---|---|
| Go 1.27.5 or newer | building (`go.mod`) |
| git, [gh](https://cli.github.com/) | worktrees, branches, pull requests |
| [Claude Code](https://code.claude.com/docs/en/overview) | the lead, executors, reviewers (`claude -p`) |
| [agent-deck](https://github.com/asheshgoplani/agent-deck), tmux | launching and messaging executor sessions |
| sqlite3 | only for `horde status` on Antigravity executors |

```bash
git clone https://github.com/greenclaw/horde.git
cd horde
make install        # runs go test, builds bin/horde, copies it to ~/.local/bin/horde
horde install       # run inside the clone
```

`horde install` copies the running binary to `~/.local/bin` (or `--dir`), links `skills/delegate` into `<claude dir>/skills/delegate` and merges the five hooks below into `<claude dir>/settings.json`, where `<claude dir>` is `--claude-dir`, else `$CLAUDE_CONFIG_DIR`, else `~/.claude`. Your other settings and hooks stay; a changed file is backed up next to it first (`settings.json.horde-backup-<UTC time>`), and a second run changes nothing. A settings file that is not a JSON object is left alone (the snippet is printed, exit 1). When your managed settings (the managed settings files, or on macOS a configuration profile) set `allowManagedHooksOnly`, nothing is written and the snippet is printed for your administrator. `--print-only` prints the snippet and leaves the settings alone.

What `horde install` does not give you: the maintainer's separate guard hook that requires a model on `Agent` calls and raw `agent-deck launch` lines and checks the brief of a subagent-mode executor; `horde launch` still checks the brief of a session executor.

<details>
<summary>The five hooks it registers</summary>

| Claude Code hook | Command | What it does |
|---|---|---|
| `SessionStart` | `horde hook session-start` | points a session in a Horde repository to `.horde/HORDE.md` |
| `PostToolUse`, `PostToolUseFailure` (Bash) | `horde hook post-tool` | records each command and its exit in a per-session ledger |
| `Stop`, `SubagentStop` | `horde hook stop` | refuses an executor's claim of completion without a valid report |

</details>

A hook never fails a session: its handler swallows its own errors and exits 0, and it prints only a stop decision or the session-start pointer. The stop check runs only for a session launched as an executor whose last message claims completion.

## Quick start

```bash
horde init ~/projects/myapp
```

This creates `.horde/` in the main checkout of `~/projects/myapp`: `HORDE.md` (the contract every session reads), `brief-template.md`, `profile.md` (this project's checks, ship command and boundaries) and `tasks/`. It fills what it can detect, such as `go test ./...` for a Go module, and leaves `TODO` lines for the rest. It never touches `CLAUDE.md` or `.gitignore`. Run it again after upgrading Horde; `horde init --all` updates every repository you initialised.

Then, in a Claude Code session in that repository:

1. Ask it to delegate a ticket. The `delegate` skill fills the `TODO` lines of `profile.md` with you once, then writes `.horde/tasks/FIX-1/brief.md`.
2. Launch the executor:
   ```bash
   horde launch ~/projects/myapp/.horde/tasks/FIX-1 --harness claude
   ```
3. Watch it with `horde status ~/projects/myapp/.horde/tasks/FIX-1`.
4. When it claims completion, run `horde gate ~/projects/myapp/.horde/tasks/FIX-1`. Repeat after each claim until the last line reads `gate: clean, ready for the lead's ship`.
5. Ship: `horde ship ~/projects/myapp/.horde/tasks/FIX-1` pushes the branch, opens the pull request, runs the profile's ship command, then removes the executor's session, worktree and branch once the merge is proven. `--keep` skips that cleanup; `horde done` runs it later.

`horde tasks` lists unfinished tasks; `horde close <task dir> <reason>` ends one that will not ship.

## Commands

`<task>` is a task directory such as `~/projects/myapp/.horde/tasks/FIX-1`. `horde --help` prints the full syntax.

<details>
<summary>All commands, grouped by stage</summary>

| Stage | Command | What it does |
|---|---|---|
| Set up | `horde install` | installs the binary and the `delegate` skill, writes the hooks into the Claude Code user settings |
| | `horde init [dir]`, `horde init --all` | installs or updates `.horde/` in a repository |
| Launch | `horde launch <task> --harness claude\|kimi` | starts the executor session from the brief |
| | `horde adopt <task> <session>` | makes a fresh Claude session you started the executor; refuses an incomplete brief or a task that already has an executor |
| Watch | `horde status <task>` | session state, last output, commits, report check, fix rounds |
| | `horde tasks [--all] [--lead <title>]` | unfinished tasks, one line each (one lead's with `--lead`) |
| | `horde send <task> <file>` | sends the executor a fix round or a message; prints its status first and refuses once if it committed since your last look |
| | `horde model <task> opus\|sonnet\|haiku\|<agy model id>` | switches a running Claude or Antigravity executor's model |
| Accept | `horde report new\|put\|check <task>` | report skeleton, hand-in, validation |
| | `horde gate <task>` | acceptance, risk list, reviewers, fix rounds |
| | `horde review <task> <kind> <file>` | records a review the lead ran itself |
| | `horde critique <task> <run>` | records the plan critique a brief claims |
| Ship | `horde ship <task> [<pr>]` | pushes, opens the PR, runs the ship command, cleans up what it can prove merged |
| | `horde ship --tasks <task> <task>...` | merges several accepted tasks into one integration PR |
| | `horde done <task>` | removes a merged task's session, worktree and branch |
| | `horde close <task> <reason>` | ends a task that will not ship |
| Improve | `horde feedback <text>` | records a problem with Horde itself |
| | `horde remind <YYYY-MM-DD> <text>` | a dated check, offered when due |
| | `horde watch --repo <dir>` | one tick: delivers feedback, reminders and executor notices to live leads |
| | `horde take <id>` | claims a delivered notice |
| | `horde digest` | recurring problems and fix-round statistics from past sessions |
| Other | `horde dispatcher` | launches an experimental coordinator (the dispatcher) that cannot write product code; `horde beck` is its old name |
| | `horde version` | the commit the binary was built from |
| | `horde hook post-tool\|stop\|session-start` | called by Claude Code hooks, not by you |

</details>

## Design principles

- **Code controls what code can control.** A rule that a hook or a command can check is enforced there. A rule left in text names the code that enforces it, or says why code cannot.
- **Each part is temporary.** Every part of Horde names the native Claude Code feature that would replace it. When that feature ships, the part is deleted.
- **Process weight follows risk.** Texts and documents get the executor's checks and the lead's acceptance. Code that acts in every session or cannot be undone gets reviewers and fix rounds. A heavy process on a safe change only costs speed.
- **The checks stop a careless agent, not a cheating one.** Reviewers and the gate read the code itself.

## Status

Horde is early. It is built around one developer's setup: macOS, Claude Code, agent-deck and GitHub. The `--plist` options print macOS LaunchAgents. The hook that blocks a launch without a model or a brief lives outside this repository and is not installed by `horde install`. Commands, file formats and templates change without notice.

## Further reading

- [synthesis.md](synthesis.md) compares ten agent harnesses and how each one delegates work.
- [delegation-recommendation.md](delegation-recommendation.md) is the design Horde is built from.- [internal/horde/templates/HORDE.md](internal/horde/templates/HORDE.md) is the contract installed into each repository, and [skills/delegate/SKILL.md](skills/delegate/SKILL.md) is the lead's procedure.

## Contributing

Issues are welcome. Pull requests from outside are not accepted yet, because a contributor agreement is not set up. To report a vulnerability, see [SECURITY.md](SECURITY.md).

## License

Horde is licensed under the GNU Affero General Public License v3.0 - see [LICENSE](LICENSE).

Copyright (C) 2026 Roman Varnava (@greenclaw)
