Reviewed the diff against the brief and the merge code. I found one minor issue and nothing blocking.

No findings beyond:
- F1 | minor | internal/ship/ship_merge.go:117 | `mergeFailure` aborts any merge it finds in progress, including one that was already there before `horde ship` ran. The clean-tree check (line 65) can't see that merge when it changes no tracked file, for example `git merge -s ours --no-commit`.
  - Scenario: the owner has such a merge staged in main, so `MERGE_HEAD` exists but `git status --porcelain` is empty. `horde ship` runs `git merge`, git refuses with "You have not concluded your merge", and `mergeFailure` then sees `MERGE_HEAD` and runs `git merge --abort`.
  - Result: the owner's pending merge is discarded, and the message claims main is "unchanged".
  - The brief's wording ("abort only if `MERGE_HEAD` exists") allows this. A cheap fix is to refuse in `shipMerge` when `MERGE_HEAD` exists before the merge starts. The case is rare, so the owner may reasonably leave it.

Verdict: ship

Verified: I read `ship_merge.go`, the `gateTask` change and `shipOpen`, `ship.go` and `ship_integration.go`, `checkClean`, and `deleteBranch` with `inBase`. I did not read the tests, so I have only the report's word that the tests described in claims 7–10 exist and pass.
- **Merge failures:** each one stops with exit 1 and writes no `ship.json`. That covers a failed `rev-parse`, a failed `ship.json` write after a successful merge, an unknown `MERGE_HEAD` state, and a failed abort, and all of them say what happened.
- **Exact-tip checks:** in merge mode, `exact` refuses a missing head, a dirty stop check and a tip that differs from the accepted head. That path never reaches `checkPostAccept`, so it never fetches.
- **Refusals before any change:** an origin remote, a detached HEAD, a wrong branch, a dirty tracked tree, and a dirty executor tree. A missing executor tree passes, because `os.Stat` returns not-exist.
- **Both `ship.json` writers:** `Proof` holds the base name with `PR` 0, so `deleteBranch` takes the `inBase` path against the advanced local base.
- **PR forms:** `RunShip` and `shipIntegration` refuse merge mode.
- **Gate:** the regex requires the `merged <hex> into <base>` line plus a last line of `DONE`. The `DONE`-without-line message names both forms.
