# Horde profile for this repository

Project layer of the delegation contract. `horde init` creates this file once and never overwrites it. Replace every placeholder value below; write `none` where a line does not apply.

## Executors
Delegation policy: every ticket goes to an executor; the coordinator does no ticket work
Executor agent types (an Agent call with one of these needs a brief): TODO, e.g. implementer
Board: none <!-- a board name or link: horde launch and adopt then refuse a brief whose Ticket is none, unless it says Ticket: none - <why> -->

## Plan critique
Repository size class: TODO, large or small   <!-- large: plan critics on opus (measured 2026-11-24); small: sonnet is enough -->

## Checks (copied into every brief's "Done when")
Setup: TODO, command or skill the executor runs first in a new worktree, e.g. worktree-setup, or "none"
Tests: TODO, e.g. uv run pytest <path> -q
Lint: TODO, CI's exact command, e.g. uv run ruff check .
Docs: TODO, the project's docs check command an executor can run (e.g. the docs step of its ship script), or none
Migrations: TODO, or "none"
Other: TODO, or delete

## Live smoke
Smoke skill or command: TODO, or "none"

## Ship
Ship command (the lead runs it through `horde ship`; `{pr}` is the pull request number): TODO, or "none" <!-- merge: a repository without a remote; horde ship <task dir> merges the accepted branch into the Base branch checked out in the main checkout itself; pr-merge: a GitHub repository with checks; horde ship waits for them and merges the pull request at the accepted head (horde profile set asks the owner); none: the lead pushes and opens the PR; name the project's own shipping procedure here -->
Ship by gate: off <!-- on: a clean horde gate pushes, opens the PR and runs horde ship itself; the lead is called only for exceptions -->
Lead checks before ship: none <!-- comma-separated names ([a-z0-9-]+) of checks the lead runs before ship, e.g. smoke, docs: a clean horde gate stops for each until horde gate --record <check> <task dir> pass|fail <notes file> --started <head the check began on> holds a pass on the head or, except docs, on one before commits touching only Post-accept paths (a fail is a fix round); the built-in merge and pr-merge refuse without that pass, a command of the project's own reads $HORDE_TASK_DIR/preship/<check>.json -->
Post-accept paths: none <!-- comma-separated globs relative to the repository root the lead may change after acceptance, e.g. docs/**; none keeps every post-acceptance change refused; the lead commits them with horde commit <task dir> -m <message> --from <dir> (<dir>: the edited copies, laid out as the repository) -->
Regenerable: none <!-- <repo-relative path> -> <command>: one generated file the project's command rebuilds; a base conflict only in it is resolved by horde gate (the base side of the whole file, then the command, a merge commit in the executor's tree) instead of a merge round; a result that drops a line the task added to the file goes to the executor as the merge round; none: every conflict goes to the executor -->
Release tags: v <!-- prefix before X.Y.Z on release tags horde remind --on-release watches, e.g. backend-v for backend-v1.2.3; letters, digits, ., _, -, / only, not starting with -, and not ending in a digit or a digit followed by .; none or TODO defaults to v -->

## Dispatcher (experiment)
<!-- Code dirs: comma-separated top-level names or globs (*.go), or sub-paths without a glob (.claude/scripts), a dispatcher may not write; every tracked top-level entry goes in Code dirs or Open dirs, and an untracked or ignored entry Open dirs does not list is closed too. Open dirs: what a dispatcher may write; a sub-path (.claude/sessions) opens only itself inside a closed entry. horde profile set asks the owner in a window before it changes either; Dispatcher is switched by horde dispatcher --on|--off. -->
Dispatcher: off
Code dirs: TODO
Open dirs: docs, .horde
Docker: none <!-- clean-up <pattern>[, <pattern>...]: horde docker list, stop and remove work on the containers and images whose own name (an image's without its tag) matches, e.g. clean-up myapp-*, myapp_*; * is the only wildcard, does not cross a /, and needs at least 4 characters before it; volumes and networks open only by a pattern that holds task- before its first *, e.g. myapp-task-*, and a removed volume cannot be brought back; a removed container takes its unnamed volumes with it; compose puts its project name (by default the directory's name) in front of what it creates, and a task worktree's directory feature-task-<ID> is named alike in every project: a pattern that starts with feature-task- or task- refuses, so give compose a project name with the project's own in front, e.g. myapp-task-7 for myapp-task-*; Docker is shared by every project here, so horde profile set Docker asks the owner in a window; a running dispatcher learns it at its next start, by horde spawn <repo> --restart from another repository's coordinator or by horde dispatcher --on -->

## Review
Reviewer standard (what counts as a defect here): TODO path, e.g. .claude/backend-guides.md

## Boundaries
Shared files only the lead edits: TODO, e.g. settings, root urls
