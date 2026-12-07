# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

Horde is a small framework on top of Claude Code for one developer who runs many sessions in parallel: a delegation contract (brief, report, stage owners) and, later, a closed learning loop. Git: default branch `main`. License: AGPL-3.0 (`LICENSE`). Single runtime: Claude Code. Each part names the native Claude Code feature that would replace it; when that ships, the part is deleted.

Whatever code can and should control, code controls, not instructions (owner's founding rule, 2026-12-01). A new rule in a template, the skill or HORDE.md either names the code that enforces it or says why code cannot check it. A text rule that code could check is a debt with a task.

Instructions are chosen carefully. A text rule needs a recorded reason (an incident or an owner decision), a check against the existing rules for overlap or conflict, the length of its neighbours and the place its reader looks. Removing or tightening an existing rule beats adding one.

Nothing pushed to GitHub (code, tests, docs, commit messages, branch names, issues, pull requests) names a work project, a client, a work path or an absolute home path (`/Users/<name>/...`); such mentions live only outside the git index (`.horde/`), and an incident tag is a bare date (owner, 2026-12-05). Enforcement: none by code (the owner rejected a push-time name check, 2026-12-06); the lead greps a diff and its messages before pushing.

## Commands

```bash
go vet ./... && go test ./...        # all checks
go test -run TestBareRepository ./...  # one test
make build                           # builds bin/horde from the working tree
make install                         # tests, build, copy to ~/.local/bin/horde (the `horde` on PATH)
horde init [dir]                     # install or update .horde/ in the main checkout of dir's repository
horde init --all                     # the same for every repository registered by an earlier `horde init` (registry: `<data dir>/repos`)
horde install [--dir <bin-dir>] [--claude-dir <claude-dir>]  # copies the running binary to the bin dir, symlinks the delegate skill, prints the hooks snippet to add
horde report new <task dir>          # skeleton report.json from the brief
horde report put <task dir> [file]   # write report.json from stdin or a file (for executors that cannot write the main checkout)
horde report check <task dir>        # executor self-check; --accept is the lead's acceptance
horde ship <task dir> [<pr>]         # without a number: pushes the task branch and opens the PR (or reuses the open one) first; runs the profile's ship command for accepted work, writes ship.json; refuses without the recorded reviews and plan critique the brief names; --keep (first argument) skips the cleanup, run `horde done <task dir>` later; --no-task <pr> for a PR without a task
horde ship --tasks <task dir> <task dir>...  # merges accepted tasks (one --no-ff merge each, scratch worktree) into integration/<UTC time>, pushes it and opens one PR; ships nothing; CONFLICT <task>: <files> and exit 1 leave nothing
horde ship --tasks <task dir>... <pr> --review <file> --head <sha>  # ships an integration PR however it was built: per-task gates, every tip in the PR head, --head is the reviewed PR head, the review copied to .horde/integrations/<pr>/; ship.json per task
horde review <task dir> <kind> <file>  # records a package review (kind: reviewer, security, performance, silent-failure, dev-review-gate) in reviews.jsonl
horde critique <task dir> <pgate-agy result.json | wf_ run id> [--stats <file>]  # records the plan critique a `Plan critique: lead-done` brief claims
horde gate [--reviewer-model sonnet|opus] <task dir>  # after each executor claim: acceptance, then one phase: the opus risk list written to risk-check.md and sent, waiting for the executor's answers, or one headless read-only reviewer per Package review kind, written to review-<kind>.md and recorded on the accepted head (after a fix round: a review of the change since the last record); exit 2 when something could not run; --risk-delivered <task dir> records a list the lead sent to a subagent
horde version                        # the commit the binary was built from (`make build` sets it; `unknown` otherwise)
horde tasks [--all] [dir]            # unfinished tasks and their state, one line each
horde close <task dir> <reason...>   # ends a task that will not ship
horde beck [--on|--off|--settings-only] [dir] [-- agent-deck flags]  # launch the repository's beck (coordinator that cannot write product code); --off/--on switch the experiment per repository
horde launch <task dir> --harness claude|kimi [--model m] [--effort e]  # launches a task's executor session: brief checks, launch.txt, -w, wrapper, model and effort built by horde; the only launch open to a beck
horde adopt <task dir> <session>     # makes a fresh agent-deck session the executor: checks brief and session, sets the parent, sends the launch line
horde status <task dir>              # read-only view of an executor's session, state, last output, commits, dirty tree, report, fix-rounds and context; writes status.json
horde send <task dir> <file> [--keep-model]  # a fix-round-N.md (N>=2) with a `- [execution]` line first switches a sonnet Claude executor to opus (`--keep-model` opts out); a fix-round-N.md with N>=3 is refused without the lead's decision-round-N.md; collects and prints the executor's status itself and sends unless the executor committed since its last report and the lead's last look (then it refuses once); `--pause <task dir>` always sends; every attempt is a row in sends.jsonl
horde model <task dir> opus|sonnet|haiku [reason...]  # switches a running Claude executor's model in place; a kind=model row with the reason in sends.jsonl
horde done [--into <branch>] <task dir>  # removes a finished session-mode task's agent-deck session, worktree and merged branch; --into names one more branch that proves the merge when no PR does; ship and close call it
horde feedback <text...>             # records what went wrong with horde (`-` reads stdin) in <data dir>/feedback.jsonl
horde feedback list [--all]          # rows newer than the last listing; --all prints everything
horde feedback show <id>             # one event in full (a feedback row or a reminder), text uncut
horde remind <YYYY-MM-DD> <text...>  # dated check in <data dir>/reminders.jsonl; watch offers it on or after its due date
horde remind list [--all]            # open reminders (not done); --all prints every one
horde take <id> | --done <id> | --release <id>  # claim an event (2 h lease) for this agent-deck session, finish it, or give it up; --hold <id> claims with a 7-day lease while waiting for the owner
horde watch [--plist] --repo <main checkout>  # one tick: new or unclaimed feedback notes and due reminders to the repository's live leads, plus one-shot executor completion-claim and stalled-Antigravity notices across registered repos to each brief's lead, plus once a day per registered GitHub repository one `ow-` notice listing its open issues labelled `owner` to its live leads (no seeding); --plist prints the LaunchAgent that runs it every 5 minutes (out of scope: a nested lead's top lead still receives agent-deck's own idle/done records for the nested lead's executors, because of agent-deck parenting, not horde)
horde watch --seed                   # the notes recorded so far are never offered; run once before installing the LaunchAgent
horde digest [--side work|personal] [--since T] [--until T] [--all] [--json] [--prompt]  # recurring problems for one side since the last digest, then the cumulative table of fix rounds, labels and wall time by executor model x size x methodology; --prompt adds the triage instructions for a sonnet agent
horde digest --triage                # personal side: one `claude -p` sonnet run on the digest, candidates recorded as feedback rows (kind digest; a failed run: one digest-error per streak) that horde watch offers; log in <data dir>/digest.log
horde digest --plist                 # the LaunchAgent that runs --triage daily at 09:00
horde hook post-tool|stop|session-start  # called by Claude Code hooks, JSON event on stdin
```

`horde` is the installed copy; it lags the code until `make install`. To try uncommitted changes, run the fresh build as `bin/horde ...`.

## Layout

- `report.go`, `schema.go`: the report schema (version 1) and the rules of `report check`; one validator serves the stop hook and the lead. `ledger.go`: the per-session run ledger (`.horde/ledger/<session>.jsonl`) and the ran-and-passed and freshness rules (one row per tool_use_id: check and append under a non-blocking flock, unlocked after about 5 ms) (`ledger_wrappers.go`: the `(cd <dir> && cmd)`, `go -C` and `make -C` forms of a command; `ledger_fresh.go`: dating of changed files and the waiver of the tree rule; `ledger_closest.go`: the closest recorded command named in a refusal; `ledger_docs.go`: the docs exemption of the freshness rule, from the profile's `Post-accept paths` and `Docs:`). `accept.go`: the `--accept` verdict. `report_put.go`: `report put`. `hooks.go`: `hook post-tool` (appends to the ledger, starts no subprocess, about 5 ms) and `hook stop` (an executor is recognised by the launch form `Task <ID>: ... Brief: <path>`; checked only when its last message claims completion; the brief must be the session's own main checkout's `.horde/tasks/<ID>/brief.md`, symlinks resolved). Hook subcommands never fail and never print except a stop decision. The check resists a careless executor, not a cheating one.
- `ship.go`: `horde ship` and `horde version`. Acceptance at ship time (the `report check --accept` rules minus the clock rule, plus the PR head must equal the `head` the stop check recorded unless `dirty` or every commit from accepted to PR head is a non-merge descendant touching only `Post-accept paths` from `profile.md`, recorded in `ship.json` as `post_accept`), then the profile's one ship command through `sh -c`; the project's script decides, horde records (`ship.json`, last line must be `DONE`). `scripts/ship/` (`make ship-bin`, then `bin/horde-ship <pr>`; built, not `go run`, which flattens exit codes to 1; tested with fake `gh`/`git`/`make`/`horde` on `PATH`) is horde's own ship command: wait for checks by their `bucket`, merge, install from a clean `origin/main` worktree, prove `horde version` equals main.
- `ship_tasks.go`, `ship_integration.go`: the ship forms that build the pull request: `horde ship <task>` without a number (gates, push without force, `gh pr create` or the open PR, then the ship) and `--tasks` (the ship gates applied to each task's branch tip; build: a scratch worktree off origin/<base>, rerere off, no conflict ever resolved; ship: the PR head read and fetched through refs/pull/<pr>/head so a merged PR with a deleted branch re-runs, the integration review recorded in `.horde/integrations/<pr>/reviews.jsonl`, ship.json per task, then the cleanup per task).
- `review.go`, `critique.go`: `horde review` (a copy of the reviewer's report plus a row in `<task dir>/reviews.jsonl`; `horde ship` refuses without the kinds the brief's `Package review:` line names and a record on the accepted head; `horde send` refuses a third fix round without `decision-round-N.md`) and `horde critique` (the record a `Plan critique: lead-done` brief needs at ship time). Both resist a careless lead, not a cheating one.
- `gate.go`, `gate_agent.go`: `horde gate`. Acceptance (the `report check --accept` code), then one phase chosen from sends.jsonl and reviews.jsonl; agents are `claude -p` runs in the executor tree with no settings sources, `--permission-mode dontAsk` and an allow list of read, search, read-only git and the profile's check commands; a refused call, an error, a timeout, an empty answer or a missing Verdict line records nothing; prompts from `templates/risk.md` and `templates/review.md`; a non-blocking flock on `<task dir>/gate.lock`; a signal kills every agent's process group. It writes no fix-round file and ships nothing.
- `feedback.go`: `horde feedback` and the stop hook's own refusals, one append-only `<data dir>/feedback.jsonl` for the machine (`$HORDE_HOME`, else `$XDG_DATA_HOME/horde`, else `~/.local/share/horde`); `feedback.seen` holds the read position.
- `remind.go`: `horde remind`, dated checks in `<data dir>/reminders.jsonl`, offered by `horde watch` on or after their due date when for that repo or empty.
- `watch.go`, `take.go`: `horde watch` (a periodic tick, no daemon: feedback and due reminders go to `--repo`'s live non-executor leads; across every registered repo in `<data dir>/repos`, unfinished tasks without `ship.json`/`closed.json` also emit one-shot `ex-` notices for completion claims via `stop-check.json`—skipping Claude Code children already parented to the recipient—and for Antigravity executors idle >15 min without a newer `stop-check.json`, routed to the brief's `Lead session:` with fallback to that task repo's live leads and per-repo seeding in `<data dir>/watch.json`; the next tick checks each send's delivery; a recipient gets a regular event at most three times and three failed attempts; a corrupt state sends nothing and seeds every current note) and `horde take` (claims in `<data dir>/claims/`, serialized by a file lock; a claim holds while its lease runs and the holder is live: agent-deck's word for a fresh status, tmux's for a cached or stale one).
- `beck.go`, `launch.go`: `horde beck` and `horde launch`. A beck is a Claude session launched with `--settings <data dir>/beck/<repo id>.json` (agent-deck `-extra-arg`) and `-instructions-file`: sandbox `denyWrite` and `Edit(//...)` deny rules on the profile's `Code dirs` in the main checkout and every `.worktrees/*` tree, plus `.claude/settings*.json` of every tree and the user-scope ones (`~/.claude` and `$CLAUDE_CONFIG_DIR`), the profile and `<data dir>/beck` themselves (every Code dirs entry gets both `Edit(//p)` and `Edit(//p/**)`); `horde beck` also refuses (unreadable or invalid files included; user-scope `settings.json` and `.worktrees/<name>/.claude`, one level, are checked like the main tree) a start whose settings already set `sandbox.excludedCommands` or allow Edit/Write; only exact subcommand prefixes run unsandboxed (`beckExcluded`); `horde beck` refuses while `Beck: off`, `Code dirs` is TODO or a tracked top-level entry is in neither `Code dirs` nor `Open dirs`. `--off`/`--on` (optionally `--session <id>`, which needs `--force` unless its title is `<repo>-beck`) flip `Beck:`, clear or set `extra-args` and `instructions-file` of the repository's `<repo>-beck` sessions and force-restart the live ones, and exit 1 without flipping when no session matches; every launch and switch is a row in `<data dir>/beck/log.jsonl`. `horde launch` builds the executor's `agent-deck launch` itself (`-w task/<ID>`, `-location subdirectory`, `-message-file launch.txt`, harness wrapper and model) after the brief checks of `horde adopt`. Known open routes: a clone or worktree outside the main checkout plus `git push`, `gh pr checkout`. Threat model: a careless coordinator, not a cheating one.
- `tasks.go`: `horde tasks` (unfinished tasks and their state) and `horde close`.
- `done.go`: `horde done`: finds the executor's agent-deck session through stop-check.json, refuses whatever it cannot prove safe (subagent mode, own session, dirty tree, unproven merge), removes the session, worktree and merged branch; never pulls. Ship and close call it. Before the cleanup, `done` writes `ship.json` (pr 0, `proof`) for a session task whose stop-check head is proven merged and that has neither `ship.json` nor `closed.json` (`recordMerged`, done_cherry.go), so a project with `Ship command: none` ends its tasks. `done_cherry.go`: `--into` and the merge proof without a PR (ancestry, else `git cherry` patch equivalence, against the brief's Base, `--into`, then origin's default branch).
- `status.go`: `horde status`: read-only summary of a task's executor (session, live/tmux state, last 20 lines of output, commits since Base, dirty tree, report.json check, fix-round-N.md files, and Claude context usage), writing `<task dir>/status.json`.
- `send_model.go`: the model switch of `horde send` (trigger: fix-round-N.md, N>=2, with a `- [execution]` line; switch: `agent-deck session command "/model opus"`, proven by its ok verdict, then `session set model opus`; kind=model rows in sends.jsonl). `model.go`: `horde model`, the same switch on the lead's word, with a reason.
- `send.go`: `horde send`: collects the status (as `horde status`) and refuses a message when the collection fails, when the head equals neither the previous status.json head nor the stop-check.json head, or when the executor session is not live; status.json is written only on delivery or a moved-head refusal (`--pause` needs only the session). Antigravity is sent `--no-wait` and proven by a delivery verdict starting with "delivered" (`submitted` included in the failures); every other tool is queued and proven only by `landed` from `send-status`. Raw `agent-deck session send` is not blocked.
- `digest*.go`: `horde digest`, the learning loop's v1 input (`digest_rounds.go`: the cumulative fix-round table by executor model x size x methodology) (design and acceptance: `.horde/tasks/LOOP-1/`). Read-only over Claude Code transcripts (PreToolUse and Stop-hook refusals, event-time window, cross-file dedup), premise-check state, ledgers, feedback and report lessons, for ONE side of the work/personal boundary (`$HOME/work/**`); on the personal side every printed string that names a work path is hidden. `templates/triage.md` is the triage prompt; the lead acts on its candidates, nothing is applied automatically. The `--triage` run has no tools (`--tools "" --strict-mcp-config`).
- `main.go`: the `horde` CLI, stdlib only. `init` writes `.horde/` into the MAIN checkout (found through the git common dir, so it works from a worktree), excludes it through `.git/info/exclude`, and never touches `CLAUDE.md` or `.gitignore`. Managed files (`HORDE.md`, `brief-template.md`) are replaced only when unedited and not newer; `profile.md` is created once. `install.go`: `horde install`. `repos.go`: the registry `<data dir>/repos`. `adopt.go`: `horde adopt`. `watch_owner.go`: the daily owner-issues notice of `horde watch`.
- External programs the code runs: `git`, `gh` (PR head and state, owner issues), `agent-deck`, `tmux`, `sqlite3` (Antigravity's conversation index, `status.go`), `claude -p` (`digest --triage`, `gate`). Tests fake them on `PATH`.
- `templates/`: embedded into the binary. `HORDE.md` is the per-repo meta-instruction, `profile.md` the project layer, `brief.md` the brief form. A template change must raise its `<!-- horde-version: N -->` first line, or installed copies are not told apart.
- `skills/delegate/SKILL.md`: the lead's procedure; installed by a symlink from `~/.claude/skills/delegate`.
- Hooks are NOT here. They live in `~/projects/claude-managed-settings/hooks` (`guard-agent-model.py` for the model and brief checks, `horde-session.py` for the SessionStart pointer) because managed settings set `allowManagedHooksOnly: true`; the owner installs them with `claude-policy`.
- `.horde/` in this repo is horde installed on itself; task briefs and reports of its own development are in `.horde/tasks/` (not tracked).

Work on this repo follows its own contract: the lead writes the brief and accepts by the report; implementation goes to a sonnet executor, review to a fresh reviewer.

## The two documents

| File | Language | Role |
|---|---|---|
| `synthesis.md` | English | Comparison of ten agent harnesses (Claude Code, Codex, Cursor, Devin, Factory, OpenHands, Amp, Hermes Agent, Gas Town, Gas City): table, per-system flow diagrams, design rules R1–R8, a first recommended setup, the full source index. |
| `delegation-recommendation.md` | Russian | Later and more specific; built on the synthesis plus sources re-checked on 2026-11-24. **This is the spec to implement from.** |

Where they disagree, `delegation-recommendation.md` wins. Known differences:

- Rule numbering differs: R1–R8 in one file are not R1–R8 in the other. Cite as "synthesis R7" or "recommendation R2".
- "Expensive planner, cheaper workers" is *disputed* in synthesis (R7) and *adopted* in the recommendation (R2), on measurements added later (`CU-SWARM`, `DV-FUS`, `A-ADV`).
- Synthesis §6.4 lists Devin Fusion, the Gas Town Witness doc, Cursor Bugbot and Codex best practices as unverified Hermes-only claims; the recommendation has since read most of them (see its §8 for what is still a paraphrase).

Missing inputs, referenced but not in this directory: the four group files (`claude-code.md`, `codex-cursor.md`, `devin-factory-openhands.md`, `amp-hermes-gastown.md`) that hold the verbatim quotes behind every source key, and the two Hermes research files (`agent_distributed_work_2026-11-22.md`, `harness_delegation_2026-11-24.md`). A quote cannot be checked locally; re-fetch the URL from the source index instead.

## Where the implementable design lives (`delegation-recommendation.md`)

Sections 4–6 were rewritten on 2026-11-24 against the user's decisions and the real skills (`ultra-dev`, `/dev`, `plan-review-gate`, `dev-review-gate`).

- §4.0: two layers (global vs project) and two executor modes (child session in its own worktree vs named subagent in the lead's tree). Whoever owns a working tree commits; push, PR and merge stay with the lead.
- §4.1: flow and a stage-owner table keyed to the real `ultra-dev` stages and `/dev` phases. The lead owns plan critique and launches the package reviewer.
- §4.2: model and effort per role; three rows rest on the user's own benchmarks and decisions.
- §4.3: brief template at `.horde/tasks/<ID>/brief.md` in the main checkout; the launch message carries only task id, a neutral verb and the path.
- §4.4: `report.json` schema and the lead's acceptance flow.
- §4.5: the reviewer package (target, claims, reading list, project standard), taken from Elephant-Goldfish Model.
- §4.6: hooks H1–H12 with a status column (step 1–3, deferred, already covered) and the live test of the existing critique hooks on child sessions.
- §4.7–4.9: messaging transport, the indivisibility criteria the `delegate` skill applies, subscription limits.
- §6: what changes in existing skills and what is new. §6.3 is the install model (old-GSD style: `.horde/` in the main checkout, found through the git common dir, no CLAUDE.md edits), shared memory in `~/.claude/rules/horde/`, and the learning loop with three tiers (silent, automatic, needs the owner). It lists the conditions that must hold before the automatic tier is switched on.

Owner's standing decisions for horde: changes apply automatically and only important ones are asked about; horde never writes to the global `~/.claude/CLAUDE.md`; no arbitrary size caps, measure always-loaded text and hook latency instead.
- §8: unverified points that affect implementation, e.g. whether `PreToolUse` on `Agent` sees the `effort` parameter. Check these against current Claude Code docs before building on them.

Hooks cannot be added in a project's `.claude/settings.json` on this machine: managed settings set `allowManagedHooksOnly: true`. They go through `~/projects/claude-managed-settings`.

## Conventions when editing these documents

- Every claim carries a source key in brackets (`[D-sub]`, `[CU-SWARM]`); keys resolve to URL + date in the synthesis "Source index" or the recommendation's "Индекс новых источников". A new source gets a key and an index row that says how it was read (directly, or through a fetch agent's paraphrase).
- One vendor is one source, however many pages it has (all Anthropic docs and posts count once; Gas Town and Gas City count once). A design rule needs at least two independent sources.
- Vendor numbers stay labelled vendor-reported. Anything not confirmed verbatim goes to "Not verified" / «Не проверено» and is not used in the body.
- The author's own decisions are marked `[engineering judgement]` / `[суждение]`.
- Devin keys are `DV-*`; `D-*` is Claude Code docs.
- Diagrams are Mermaid and redraw only what the text states.
- Keep each file in its own language.
