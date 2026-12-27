# internal/horde

CLI router, repository setup, dispatcher sandbox, owner consent windows, cross-profile messaging, and executor launch/adoption. Command behaviour and refusal lists live in the Go doc comments of each file; this guide is the package map, the rules that must not be broken, and the globals tests override.

## Map

- `main.go`: CLI router, `init` core, embedded templates (`HORDE.md`, `profile.md`, `brief.md`); `Main`, `run`, `initRepo`, `initRepoAsk`.
- `repos.go`, `init_profile.go`: `horde init [dir] | --all`, `<data dir>/repos` registry, profile derivation, terminal questions; `runInit`, `initAll`, `beckRefresh`, `register`, `deriveLines`, `topLevelOpen`, `askProfile`.
- `install.go`, `install_skill.go`, `install_check.go`, `install_settings.go`: `horde install`, binary copy/keep, `delegate` skill and review workflow install (`shippedItems`: one list, one set of rules), program checks, user `settings.json` hook merge; `runInstall`, `installShipped`, `checkPrograms`, `planSettings`.
- `commit.go`, `commit_from.go`: `horde commit`, post-accept edits or `--from <dir>` committed in the task's tree with safe git config; `runCommit`, `planFrom`.
- `profile_cmd.go`: `horde profile set`, rewrites one profile key (guarded keys through the owner's window); `runProfile`, `profileAsk`.
- `docker.go`: `horde docker list | stop | remove`, project-scoped Docker cleanup by profile patterns; `runDocker`, `dockerDo`, `dockerPatterns`.
- `sync.go`: `horde sync [dir]`, safe fast-forward of the main checkout to origin's default branch; `runSync`, `syncMain`.
- `beck.go`, `beck_paths.go`: `horde dispatcher` (old alias `horde beck`), sandboxed coordinator launch, `--on`/`--off`, settings/role generation, path/command checks; `runBeck`, `beckStart`, `beckSwitch`, `beckPlanFirst`, `beckDenies`, `beckOthers`, `beckCommandCheck`.
- `spawn.go`: `horde spawn`, starts another repo's dispatcher or stopped plain session with a first message and `--restart`; `runSpawn`, `spawnSession`, `spawnExisting`, `spawnWake`, `beckConsented`.
- `allow.go`: `horde allow`, owner window granting consent for `horde spawn`, `--revoke`, `--list`; `runAllow`, `allowAsk`, `beckConsents`.
- `tell.go`: `horde tell`, delivers `-m` or `--message-file` to a live non-executor Claude session; `runTell`, `tellPrepare`, `tellExecutor`.
- `border.go`: cross-profile checks and the shared macOS owner dialog (`askOwner`, `borderDialog`); `borderRefusal`, `readBorder`, `leakRefusal`, `namedAt`.
- `launch.go`, `launch_agy.go`: `horde launch`, starts `claude`, `kimi`, or `agy` executor sessions in their task worktree; `runLaunch`, `writeLaunchRecord`, `launchBranch`, `worktreeBranchPrefix`, `trustAgyWorkspace`.
- `brief_ticket.go`, `brief_ids.go`, `brief_overlap.go`, `brief_deny.go`: shared brief checks and post-launch warnings for `launch` and `adopt`; `ticketRefusal`, `duplicateTicketRefusal`, `reportMissingIDs`, `reportWriteOverlap`, `reportDenied`.
- `adopt.go`: `horde adopt`, attaches a fresh owner-started Claude session to a task; `runAdopt`, `adoptSend`, `adoptFresh`.

## Rules

- `horde init` writes `.horde/` into the main checkout and excludes it in `.git/info/exclude`; it never touches `CLAUDE.md` or `.gitignore`.
- `horde init` removes retired keys (`Default executor model`, `Use opus for`) and renames `Beck:` to `Dispatcher:` when no `Dispatcher:` line exists; internal names keep `beck` (`<data dir>/beck/`, `HORDE_BECK_REPO`, Go identifiers).
- `horde install` validates `settings.json` and installs the `delegate` skill and the workflows before copying the binary; it writes no settings under `--print-only` or when managed settings or macOS plists set `allowManagedHooksOnly` true.
- `horde commit` refuses while `HORDE_BECK_REPO` is set before any git call; every git process disables hooks, fsmonitor, pager and signing (`commitGitConfig`, `repo.SafeGit`, `--no-verify`), and it never pushes.
- `horde commit --from` validates all targets before writing, writes only through `os.Root` by temp file and rename, verifies `git add` staged exact paths, and updates `executor.RecordSeenHead` only when the parent was already seen.
- Commands that run outside the dispatcher sandbox read file arguments through `repo.ReadCheckedFile` (`profile set --value-file`, `tell --message-file`, `spawn --session --message-file`).
- `horde profile set` runs outside the sandbox (`beckExcluded`), so a dispatcher (`HORDE_BECK_REPO` set) may write only its own repo's unguarded keys; guarded keys (`Docker`, `Post-accept paths`, `Regenerable`, `Ship command`, `Code dirs`, `Open dirs`) always open `askOwner`, except `none` (not `Code dirs`/`Open dirs`) and `Ship command: merge` in the caller's own repo.
- `horde profile set` refuses `Dispatcher` and `Beck`, logs `profile-set` to `<data dir>/beck/log.jsonl` when the repo has a dispatcher settings file, and after Yes re-runs every check and requires unchanged profile bytes before writing.
- Only exact subcommand prefixes run outside the dispatcher sandbox (`beckExcluded`): never add bare `horde *`, `agent-deck *`, `gh *`, `git *`, or `git -C`; `horde dispatcher`, `horde commit`, raw `docker`, and `agent-deck -p <p> session send` stay sandboxed. A new binary's `beckExcluded` entries and role text reach a dispatcher's files at its next start, `horde dispatcher --on` or `horde init --all` (`beckRefresh`: opens nothing a start would not, never classifies or restarts, keeps config-directory denies); a running session takes them for certain after a restart.
- `beckSettings` denies closed entries in the main checkout and every `.worktrees/*` tree, `.claude/settings*.json` (every tree and user scope), `.git/hooks`, `.git/config`, `.git/config.worktree`, `.git/worktrees/*/config.worktree`, `.horde/profile.md`, and `<data dir>/beck`; `beckOthers` denies other registered repos and sibling directories to file tools (`Edit(//<dir>/**)`).
- `beckSettings` reopens only `~/.ssh` (`allowRead`), `~/.local/share/claude-managed-settings/premise-check.json` (`allowWrite`), and `/private/tmp/claude/horde-dispatcher-<id>/{uv,go-build}` (`UV_CACHE_DIR`, `GOCACHE`); `enableWeakerNetworkIsolation` stays true for macOS TLS (`gh`).
- `beckProjectSettings` refuses starts whose user, main, or `.worktrees/*` settings already set `sandbox.excludedCommands` or allow `Edit`, `Write`, or `NotebookEdit`.
- `beckCommandCheck` requires every path inside the main checkout named by `Ship command`, `Regenerable`, `core.hooksPath`, or implicit runner files (`beckImplicit`) to be closed together with its parent directory.
- `beckPlanFirst` runs all checks before `beckWriteClassified` writes the profile; `beckWriteClassified` and `writeSettings` refuse while `window` is true without `yes`, and `beckWriteClassified` refuses when `HORDE_BECK_REPO` is set unless `yes` is true.
- Dispatcher threat model: a careless coordinator, not a cheating one; known open routes are a clone or worktree outside the main checkout plus `git push`, and `gh pr checkout`.
- `horde spawn` requires owner consent in `<data dir>/beck/log.jsonl` with no later `revoke` (`spawn`/`wake`/`restart` rows never grant consent): the dispatcher form needs `launch`, `on`, or `allow` with scope `dispatcher`, while `--session` accepts either scope (`dispatcher` or `sessions`); both refuse the caller's own repo (`HORDE_BECK_REPO` or cwd).
- `horde spawn` never starts, wakes, or restarts a dispatcher in another agent-deck profile than the caller's (`spawnCrossing`), never passes `--force` to restart, and checks `spawnUnrestricted` before waking or restarting a dispatcher.
- `horde allow` refuses the whole call before the window for a non-repo, duplicate, own repo, caller outside a session, or a repo with a session in another agent-deck profile; after Yes it re-runs `look` and skips any repo whose state drifted.
- `horde sync` updates only the main checkout (never an executor worktree), checks `repo.RepoDriver` and `access(2)` writability (`syncUnwritable`) before `git merge --ff-only`, and runs git with `repo.SafeGit`.
- `horde docker` trusts names only (never labels), opens volumes/networks only for literal `task-` patterns (`dockerTaskPatterns`), refuses foreign names before calling docker, withholds `dockerSaid` on non-container removals, never passes force/prune flags, `-v` only to `container rm` (its unnamed volumes go too), and logs every `stop`/`remove` (refused ones included) to `<data dir>/beck/log.jsonl`.
- `horde tell` delivers through `internal/mail` (`mail.SendWithOptions`/`mail.Status`), refuses task executors (use `horde send`), logs attempts to `<data dir>/tell.jsonl` without text, and keys by caller/target/text hash.
- Cross-profile `horde tell --profile` refuses `-m`, runs `borderRefusal` before sending, writes a `tell.jsonl` `sending` row before handing text to agent-deck, trusts `borderFile` (`/Library/Application Support/ClaudeCode/horde-shared-projects.json`, never written by horde) only when root-owned and not group/world-writable, fails closed on `gitleaks`, withholds foreign paths and raw agent-deck errors (`tellPlainRe`), and asks via `askOwner` when leaving the protected profile (never stored).
- `border.shares` and `repo.MainCheckout` read `.git` directly, not via git, so `GIT_DIR` cannot mislead them.
- `askOwner` (`borderDialog`) runs `osascript` on macOS only with text as an argument (never in script source), No default, Yes click-only after 1.5 s, and `ownerWait` = 5 min (callers need a 7 min timeout).
- `horde launch` is the only launch open to a dispatcher; it checks `hooks.EndedTask`, `report.BriefInfo.Problem`, `ticketRefusal`, `duplicateTicketRefusal`, `gate.ReviewLineRefusal` and `gate.CritiqueRefusal` before creating a branch or session, writes `launch.json` before the HEAD check (`MISMATCH` names `-p`), passes `-startup-query <line>` (not `-message-file`) for `claude`/`kimi` (full group deletes the created branch and exits 1), waits up to `launchProofLimit` for the line in the transcript (`executor.LaunchTranscript`, `executor.TranscriptHasLine`), and calls `deck.TransitionNotifyOn` only once proven.
- `horde launch --harness agy` checks `executor.AgyModelCheck`, trusts the worktree in `~/.gemini/antigravity-cli/settings.json` before branch creation, launches without `-message-file`, and sends `launch.txt` via `executor.RunSend` after the HEAD check (typed by tmux, proven by agy's own record).
- `horde adopt` refuses cross-profile targets and `--profile` differing from the lead's profile; every target command and refusal output names the target's `-p` profile.
- `horde launch` and `horde adopt` print `reportMissingIDs` only after session creation/adoption; `reportWriteOverlap` and `reportDenied` (not for `agy`) go to stderr for `launch` and stdout for `adopt`.
- `ownerNote` appends a dispatcher-only note when `HORDE_BECK_REPO` is set: `launch` uses it on cleanup chains and `existingSession`, `adopt` on `agent-deck -p ... session output` for non-task-branch sessions, and `spawn` on `spawnWoke`'s `agent-deck -p ... session output` hint (`horde mail ring <id>` is open to dispatchers since `beckExcluded` includes `horde mail *`).

## Tests

`TestMain` is `testkit.Main`: a plain full run deals the tests out to several processes side by side (`HORDE_TEST_PROCS`), so no test may count on another one having run before it or on a path or name outside its own temporary directories. The machine is busy then: a test that measures time sets its own limit with a margin of many seconds, or counts calls instead.

## Names tests override

- `stdin` (`main.go`)
- `executablePath` (`install.go`)
- `managedSettingsDir`, `managedPlists` (`install_settings.go`)
- `profileChecks` (`profile_cmd.go`: tests call `Wait()` before removing temp dirs)
- `allowLimit`, `allowDialog`, `allowReserve` (`allow.go`)
- `tellWait` (`tell.go`)
- `borderFile`, `borderOwner`, `borderOS`, `crossLimit`, `dialogLimit`, `crossReserve` (`border.go`)
- `launchTimeout`, `launchProofLimit`, `launchProofEvery` (`launch.go`)
- `adoptSendTimeout` (`adopt.go`)
- `ticketSSHHostname` (`brief_ticket.go`)
