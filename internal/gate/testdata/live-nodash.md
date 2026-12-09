F1 | minor | internal/gate/ship_by_gate.go:65 | A shipped task can be reported as a failure. `horde ship` exits 0 with DONE last, but a background child of the ship command keeps the stdout or stderr pipe open: `cmd.Run` returns `ErrWaitDelay` after 10 s. `err != nil` skips the success case and the message is `lead decides (ship: DONE)`. Nothing is hidden, but the text doesn't say it shipped. Treat `errors.Is(err, exec.ErrWaitDelay)` with exit 0 as success, or say so in the message.
F2 | minor | internal/gate/ship_by_gate.go:76 | When `horde ship` fails, the reason is stderr's last line whenever stderr is non-empty, even if the real cause is on stdout. Example: `not accepted, nothing was run: ...` goes to stdout with exit 1, while an unrelated warning is the last stderr line. The lead then sees `ship: <the warning>`. The full output was streamed, so the cause isn't lost, only the summary line is wrong.
F3 | minor | internal/gate/ship_by_gate.go:31 | With the key off, the clean path now also depends on `repo.CommonDir(g.dir)` and the profile read. If either fails (an odd layout, or git erroring), the old `gate: clean` exit 0 becomes `lead decides (profile: ...)` exit 3. The brief says the key-off gate behaves exactly as today. I did not trigger this in a run, so it is a possible difference, not a measured one. The failure is loud, and `RunGate` already reads the profile in a similar way.
F4 | minor | internal/gate/ship_by_gate.go:40 | The `on` check is case-sensitive and exact. `Ship by gate: On` or `yes` silently reads as off, and the gate prints the normal clean line with no note. The brief allows this ("anything but on is off"), but a typo is invisible to the lead.

Verdict: ship

Verified: I read the brief, `ship_by_gate.go`, the gate_agent.go, templates, HORDE.md and SKILL.md diff, `RunGate`, `treeAt`, `repo.ProfileLine`/`ProfileValue`/`CommonDir`, and `shipOpen`/`pushAndOpen`. I checked these points:
- `horde ship` prints `pull request #N` on both the reuse and the open path, before the ship command runs.
- DONE is held until after the cleanup lines, so it is the last stdout line.
- The ctx is always set by `signal.NotifyContext`, and the group SIGTERM, `WaitDelay` and interrupt branch are correct.
- The gate.lock fd is close-on-exec, so it doesn't leak into the child.
- `ship` doesn't take `gate.lock`, so there is no deadlock.
- Claims 1–5 hold against the code. I did not read the new tests line by line, and I ran nothing.
- The critique-gate hook asked for an independent fact-check agent. This headless review has only Read, Grep, Glob and git, so none ran, and I added no critique line because the output format allows none.
