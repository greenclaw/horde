# LOOP-2 fix round 1

Package review (opus risk list + sonnet reviewer at effort high). Fix 1, 2, 3, 5; 4 is accepted as is. Then rerun go vet / go test, rebuild, and `horde report check`. No new real claude run is needed: cover 5 with a fake-claude test.

- [execution] digest_triage.go:129-137 + :279-280: logf writes digest.log and stderr, and the plist points StandardErrorPath at the same digest.log, so under launchd every line lands twice. Send the plist's StandardOutPath/StandardErrorPath to <data dir>/digest-launchd.log; logf stays the only writer of digest.log. Quote the new --plist output.
- [brief] failed(): the digest-error row text can carry claude's stderr, res.Result or a raw collectDigest error, none filtered for work paths. Replace the reason with hiddenText when workPathRe(home) matches it (C3 unconditional). Test with a fake claude whose stderr names ~/work/x.
- [brief] window cap: when the mark is older than 7 days the dropped span is not logged. Log since, and "window cut to 7 days (mark was <T>)" in the ok line (and the error line) when that happens. Test.
- [execution] runClaude (digest_triage.go:119-124): on a non-zero exit, claude -p --output-format json may print {"is_error":true,"result":"..."} on stdout with empty stderr; the row then says only "exit status 1". On error with empty stderr, parse stdout as the result JSON and use its result text (else the first 200 chars of stdout). Fake-claude test: is_error JSON on stdout, exit 1 -> the row names the result text.
- Accepted, no change: partial write (recordFeedback fails on row k, or the seen write fails after rows) can duplicate candidates next day. Needs a disk failure; the design keeps "advance seen only after rows". Mention it in residual_risk.
