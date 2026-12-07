GATE-1 delta review of fix round 1 (reviewer lens: correctness against the brief)

Findings
- gate_agent.go claude (Setpgid), minor: the agent leaves horde's process group and horde has no signal handler. Ctrl-C or a kill of horde gate mid-review ends horde but not claude or its go test child, which keep writing in the executor tree with no timeout. Fix: signal.NotifyContext(SIGINT, SIGTERM) as the exec context's parent, so Cancel kills the group.
- gate_agent.go gateCounts, minor (residual): a finding line with neither "severity" nor a file:line start still parses as nothing, so counts can be silently low when other lines parse. The brief fixes the format; acceptable.
No important findings.

Round items
1 refused calls: resolved (claude: permission_denials and non-success subtype fail the kind, calls named; tests "refused calls", "max turns"). The field name rests on the fake claude; the live run had no denial.
2 stale review file: resolved (review: remove at start, write .tmp, record, rename; recordReview names its copy from kind and time, not src, so .tmp never reaches reviews/). A rename failure after the record reports failure while the record stands; the next run skips that kind, fine.
3 counts: resolved (dashes accepted; file:line without severity gives unknown; echoed format line not counted).
4 unreadable sends rows: resolved (counted, printed; undelivered list with bad rows exits 2, never resent).
5 sentSince: resolved (error fails the kind before its agent).
6 process group: resolved (Setpgid, Cancel kills the group, killed again after Run; timeout test).
7 toolRules: resolved (none and empty skipped, backtick span, * refused before any agent, named).

Verdict: ship

Verified: full 537b21e..cae7b1f diff read; 1943a12..537b21e is empty for gate.go, gate_test.go, review.go, main.go (merge dropped nothing); gate_agent.go is a move plus the listed fixes; go vet clean and go test -run Gate passes (go -C, nothing written).
