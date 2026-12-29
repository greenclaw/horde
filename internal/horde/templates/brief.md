<!-- horde-version: 27 -->
# Task <ID>: <one-line objective>
Ticket: <board link or t:#N, or none; with a Board in the profile: none - <why>>     Lead session: <agent-deck title>     Base: <branch> @ <short sha>

## Run config
Mode: session | subagent
Methodology: ultra-dev | dev | research | review
Model: sonnet | opus | haiku | fable          Effort: low | medium | high
Model-justification: <required for fable>
Isolation: own worktree, a branch of its own (agent-deck names it from `-w`) | lead's tree
Setup: <command or skill from .horde/profile.md Setup, or none>
Commit: own branch | none (lead commits)
Budget: none | <time or turns>; at the limit report what is done and what remains, never stop blocked (never a count of check or test runs)
Not your job: any stage not assigned to executor below, session-log entry, /handover, /retro, plan critique, package review, the review gate on the integrated branch, PR, merge

## Stage owners
Spec:               lead (below)
Plan critique:      lead-done (plan-review-gate run <run id>) (do not repeat) | none
Fact-check:         lead (do not spawn checkers) | executor
Spec-vs-code check: executor
Implement:          executor
Completeness:       executor
Checks:             executor (every "Done when" line)
Package review:     lead (dev-review-gate) | lead (fresh reviewer + the matching specialist: security, performance or silent-failure) | none   <!-- by change class: delegate skill, section 3 -->
Fix rounds:         executor (same one)
Live smoke:         lead after integration | lead before ship (horde gate waits for horde gate --record smoke) | executor (the Smoke line below) | none

## Objective
<What must be true when done. 1-3 sentences, not steps.>
Decision this informs: <decision> - <which result changes it>
<Research or measurement: the question to answer, the stop condition ("done when you can say ..."), the list of configurations or cases to measure, each planned run with the hypothesis it isolates, report after each stage; anything beyond that needs the lead's ok.>

## Decisions already made (do not revisit; if one is wrong, stop and report)
- ... <!-- a decision that lets work go on after an error, or refuses earlier than usual: name what must still stop it (lost database connection, lost lock, time limit) and what the refusal itself tells an outsider; for work with several steps that each record something: step 1 succeeded, step 2 failed: what is recorded, and what does the next run do (2026-12-22: a claiming rule rewritten three times in one day); for data the task stores in a place that did not hold it before (a table, a file, a queue, a log): which secrets it can contain (password, token, personal link, key) and what the owner decided on each (2026-12-22: a temporary password in an outbox table passed every check because the brief stated it as a decision); code cannot judge a decision (2026-12-21: a "one row fails, go on" rule swallowed lost database sessions; a refusal before the password check showed that a login exists); a rule that matches or classifies text, paths or states names the real inputs it was tried on (at least 3, one that must not match), else it says "unverified - check first" (2026-12-23: 4 fix rounds) -->

## Scope
Placement: <layer or module that owns the change; what it imports; what changes in the core and why> | none (no code, or a project without layers)   <!-- decided by the lead before the first line of code; code cannot judge it (2026-12-22) -->
Write: <paths>
Docs: the docs that name a file or symbol this task changes are in Write scope; update them before claiming completion
Read-only: ...
Migrations: allowed in <app> only | forbidden
Stands: none (no access to any dev or production stand or its data; ask the lead for any measurement there)
Shared files: forbidden - list needed changes in the report
Scratch: only under `.horde/tasks/<ID>/`; delete nothing you did not create; never `git stash` (one stash serves every tree of the repository); to run tests on Base, `git worktree add --detach <main checkout>/.horde/tasks/<ID>/base <Base sha>` (the main checkout's task dir, not your own tree's), copy the new test files in, run them there, then `git worktree remove --force` it (after a crash, `git worktree prune`); a Docker container you started by hand goes with `docker rm -f -v <its exact name>`, which takes its unnamed volumes too <!-- enforcement: none by code; a hook would live in the managed hooks (2026-12-10: two stalls on a stash drop) -->
Out of scope: pre-existing failures elsewhere

## Done when
- `<a check command from .horde/profile.md, narrowed to the touched paths>` passes   <!-- start the bullet with the command in backticks; research: check that the artifact exists, not the measured value; a `.horde/` path is absolute; a bug fix may add the red run: `go -C <main checkout>/.horde/tasks/<ID>/base test -run <Test> ./pkg` exits 1 (worktree at Base; run it from your own tree; a build failure exits 1 too, so the report quotes the failing line) -->
- `<the profile's Docs: command>` passes   <!-- omit when the profile says Docs: none -->
- Behaviour: <observable result>
- Smoke: <command the smoke owner runs, or none>

## If blocked
Stop and report what is missing. Do not mock, substitute or guess.

## Context
<only what the executor cannot find itself: links, prior reports, error text>

## Report
Run `horde report new <task dir>` for the skeleton and fill it in a file of your own; hand it in with `horde report put <task dir> < <your file>` (or edit `<task dir>/report.json` directly when you can write there). `success` means that every Done-when line holds on the last commit (a passed command holds until a later commit can change its result: do not run it again before that) and every stage of the executor is done; otherwise the status is `partial_success` and `deviations` names what does not hold or was not run. Run `horde report check <task dir>` before you say you are done. Put any lessons or proposed rules in the report's "lessons" array (do not run /handover or /retro and do not write a session-log entry). End your final message with `Report: <path to report.json>`. A claim of completion without a valid report is refused.
