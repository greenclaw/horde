GATE-1 silent-failure review (read-only)

Findings
1. gate.go:523-534 (claude()), important. Only is_error and an empty result are checked; permission_denials and subtype of the result JSON are never read (claudeResult, digest_triage.go:96, lacks them). In dontAsk mode a refused tool call is not an error. If the reviewer's git/Read/check calls are all refused (a profile command with an env prefix or pipe, a rule that does not match), it answers from guesswork: "no findings, Verdict: ship" -> written to review-<kind>.md, recorded on H, "gate: ok". A run that reviewed nothing is recorded as a review. Fix: add permission_denials to claudeResult; any entry fails that kind, or at least show the count in its summary line.
2. gate.go:157-161, 210-212, minor. A sends.jsonl line that does not parse, or a row with an unparseable at, is skipped silently; the risk list then reads as undelivered and the next run sends it again (duplicate message to the executor, nothing printed). Fix: count and print skipped rows.
3. gate.go:393-396, 406, minor. sentSince returns nil on an unparseable previous ts and ignores a Glob error: the delta reviewer is silently not told which fix-round files were sent. Fix: return the error, fail the kind.
4. gate.go:516-522, minor. The timeout kills claude only, not its Bash children (an allowed go test/make); one can keep writing in the executor tree after "timed out". treeAt (188) ignores untracked files, so it is never seen. Fix: kill the process group.
5. gate.go:489-496, minor. Profile commands become rules verbatim: "Docs: none" gives Bash(none); a value with * becomes a wildcard rule. Skip "none", refuse *.
6. gate.go:382-388, minor. review-<kind>.md is overwritten before recordReview; if recording fails the file looks current but has no record.

Verified, no defect
- Read-only: managed settings here have only deny rules, user settings.json has no permissions.allow, and --setting-sources "" drops them anyway; --tools Read,Grep,Glob,Bash leaves no Edit, Write, Agent or Skill; --strict-mcp-config; argv asserted in gate_test.go:152. git --output is denied; abbreviations (--outpu, --out, --o) are ambiguous, git exits 129 (scratch repo).
- Fail closed: failed exit, timeout, non-JSON, is_error, empty result, no Verdict line, moved tree: no record, exit 2, named in "gate: incomplete". Send failure in the risk phase gives 2. Risk-list answers 1-5 hold on reading.
- Not run: headless claude, go test.

Verdict: fix first (finding 1; 2-6 can follow)
