# CLAUDE.md

Guidance for Claude Code when working in this repository.

## What this is

Horde is a small framework on top of Claude Code for one developer who runs many sessions in parallel: a delegation contract (brief, report, stage owners) and, later, a closed learning loop. Git: default branch `main`. License: AGPL-3.0 (`LICENSE`). Each part names the native Claude Code feature that would replace it; when that ships, the part is deleted.

Whatever code can and should control, code controls, not instructions (owner's founding rule, 2026-12-01). Order (owner, 2026-12-14): a check in the tool's own code (the command refuses, or does the right thing itself, so the wrong path is never needed) beats a hook, and a hook beats a text rule; a hook only for what no code horde owns can see (a raw call of another tool), and for a tool horde does not own an issue upstream comes first. A new rule in a template, the skill or HORDE.md either names the code that enforces it or says why code cannot check it. A text rule that code could check is a debt with a task.

Instructions are chosen carefully. A text rule needs a recorded reason (an incident or an owner decision), a check against the existing rules for overlap or conflict, the length of its neighbours and the place its reader looks. Removing or tightening an existing rule beats adding one.

Nothing pushed to GitHub (code, tests, docs, commit messages, branch names, issues, pull requests) names a work project, a client, a work path or an absolute home path (`/Users/<name>/...`); such mentions live only outside the git index (`.horde/`), and an incident tag is a bare date (owner, 2026-12-05). Enforcement: none by code (the owner rejected a push-time name check, 2026-12-06); the lead greps a diff and its messages before pushing.

## Checks and build

```bash
go vet ./... && go test ./...  # tests + vet (.horde/profile.md has full lint)
go test -run TestBareRepository ./...  # one test
make test-full  # all tests, no skips
make build                     # builds bin/horde from ./cmd/horde
make install                   # tests, build, copy to ~/.local/bin/horde
```

`horde` lags uncommitted code until `make install`; test changes with `bin/horde ...` (`horde --help` in `internal/horde/main.go`).

## Conventions and boundaries

- `cmd/horde/main.go`: the entry point, calls `horde.Main`. Stdlib only (`go.mod`). No other package under `internal/` imports `internal/horde`. `internal/buildinfo` and `internal/repo` import no other horde package; `internal/deck` imports `internal/repo` only; only `_test.go` files import `internal/testkit`. `scripts/ship/` and `skills/` stay at the root. Module `github.com/greenclaw/horde` (`go install github.com/greenclaw/horde/cmd/horde@latest`); `-X` sets `github.com/greenclaw/horde/internal/buildinfo.Version` and `.Commit`.
- External programs: tests fake them on `PATH`. Only `gh`'s stdout is parsed, and strictly: the first whole JSON value that starts a line with `{` or `[` (`ghJSON` in `internal/ship`, `internal/watch` and `scripts/ship`), or the line a `-q` answer must hold (`ghLine` in `scripts/ship`, which asks again for an answer without that line as for a failed call); anything else is an error naming the call and the first 200 bytes of its output. `gh` prints a multi-line `hint: ...` block on stderr when it runs under an agent; the fake `gh` of the ship, done, watch-owner and scripts/ship tests prints it around every answer on both streams.
- Cross-package runtime rules: every `agent-deck` call horde makes names a profile with `-p` (`deck.CallerProfile`, owner 2026-12-13: never agent-deck's default by silence, never create an unknown profile) and runs without `AGENTDECK_PROFILE` in its environment (`deck.Run`, `deck.Env`). Every `claude -p` horde starts uses `repo.ClaudeEnv` (without `AGENTDECK_*` variables and with `COGSCRIBE_DISABLE=1`, `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1` and `HORDE_HEADLESS=1`). Commands that run outside the dispatcher's sandbox read file arguments through `repo.ReadCheckedFile`.
- `internal/horde/templates/`: embedded into the binary (`HORDE.md`, `profile.md`, `brief.md`). A template change must raise its `<!-- horde-version: N -->` first line, or installed copies are not told apart.
- `docs/index.html` and `docs/site/` (CSS with the inlined font, one vanilla JS file): the GitHub Pages site, static, no build step, no external requests; `docs/assets/` holds the README pictures it reuses.
- `skills/delegate/SKILL.md`: the lead's procedure; symlinked from `~/.claude/skills/delegate` in a clone, else copied from the binary (`skills/skills.go` embeds it); `oneshot-before.sh` and `oneshot-after.sh` beside it check one-shot agents writing outside a repo (disjoint file lists, snapshot to undo from, no removed line lost).
- Horde's own hooks (session-start, post-tool, stop) are written by `horde install`. Hooks cannot be added in a project's `.claude/settings.json` on this machine: managed settings set `allowManagedHooksOnly: true`. The maintainer's other hooks are NOT here: they live in `~/projects/claude-managed-settings/hooks` (`guard-agent-model.py` for model/brief checks); the owner installs them with `claude-policy`. An outside user does not get the model-required check on Agent calls and raw agent-deck launches, nor the brief check for subagent executors; `horde launch` still checks session executors' briefs.
- `.horde/` in this repo is horde installed on itself (its contract applies: lead briefs and accepts by report; executor implements, fresh reviewer reviews); `.horde/tasks/` is not tracked.
- Owner's standing decisions for horde: changes apply automatically and only important ones are asked about; horde never writes to the global `~/.claude/CLAUDE.md`; no arbitrary size caps, measure always-loaded text and hook latency instead.
- Design documents (`synthesis.md`, `delegation-recommendation.md`): where they disagree, `delegation-recommendation.md` wins; check its §8 unverified points against current Claude Code docs before building on them. Rule numbering differs: R1–R8 in one file are not R1–R8 in the other (cite as "synthesis R7" or "recommendation R2"). Four group files and two Hermes files are not here; a quote cannot be checked locally, re-fetch the URL from the source index instead. Editing rules are in `synthesis.md` ("Method and rules of this file") and `delegation-recommendation.md` (top rules); diagrams are Mermaid and redraw only what the text states.

## Package guides

Put package notes in that package's `CLAUDE.md` and routine behaviour in Go doc comments; this file stays <= 8192 characters (`TestCoreClaudeMD`, `internal/horde/claude_md_test.go`).
Read each package's guide when touching, reviewing, or calling it (gate reviewers and other harnesses do not load nested files):

- `internal/horde/CLAUDE.md`: `init`, `install`, `dispatcher`/`beck`, `profile set`, `launch`, `spawn`, `tell`, `sync`, `adopt`, `commit`.
- `internal/repo/CLAUDE.md`: git, profile, checked-file, effective-base, semver, merge/carry, process helpers.
- `internal/deck/CLAUDE.md`: `agent-deck`/`tmux`, `-p` profiles, liveness, queued sends, transition notify, worktrees.
- `internal/report/CLAUDE.md`: `report`, ledger, wrappers, freshness, docs exemption, bg rows, `--accept`.
- `internal/hooks/CLAUDE.md`: `hook post-tool|stop|session-start` and compact/resume task block.
- `internal/feedback/CLAUDE.md`: feedback store (`feedback.jsonl`, 4000-byte cut, `<id>.txt`).
- `internal/executor/CLAUDE.md`: `status` (`sqlite3`), `send`, `model`, `menu`, fix-round rules, Antigravity limits.
- `internal/gate/CLAUDE.md`: `gate`, `--record`, `review`, `critique`, agents, schema, base/regen merge, `Ship by gate`.
- `internal/ship/CLAUDE.md`: `ship`, `--tasks`, `ship_merge`, PR text checks, `done`, `tasks`, `close`, `version`.
- `internal/watch/CLAUDE.md`: `watch`, `take`, `remind`, `feedback` CLI, `ask`/`answer`/`reject`/`withdraw`/`questions`, `handover`.
- `internal/digest/CLAUDE.md`: `digest`, `--triage`, `--plist`, refusals, work/personal boundary, fix-round table.
- `scripts/ship/CLAUDE.md`: `bin/horde-ship` (`<pr>`, `--release`), `ghLine`/`ghJSON`, fake `gh`.
