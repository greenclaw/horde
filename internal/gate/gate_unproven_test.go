package gate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

const (
	reviewReached   = "gate: no review required by the brief" // Package review: none, so the review phase ends at once
	roundUnanswered = "gate: lead decides (fix round 1 delivery unproven: look, then send it again with horde send)"
	roundNoCommit   = "gate: lead decides (fix round 1 delivery unproven and the claim shows no commit since the send: read the executor's answers; send the round again with horde send only when it is not in its transcript)"
	riskUnanswered  = "gate: lead decides (risk list delivery unproven: look, then send it again with horde send)"
)

// claimAt claims head at a past time; the tree's files are older still, as after a real claim.
func (r *minorRig) claimAt(t *testing.T, at time.Time, head string) {
	t.Helper()
	old := at.Add(-24 * time.Hour)
	for _, f := range []string{"b.txt", "c.txt"} {
		if err := os.Chtimes(filepath.Join(r.worktree, f), old, old); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	testkit.Write(t, filepath.Join(r.taskDir, "stop-check.json"), testkit.JsonLine(t, report.StopCheck{
		OK: true, CheckedAt: at.UTC().Format(time.RFC3339Nano), ReportSHA256: report.FileSum(filepath.Join(r.taskDir, "report.json")),
		Tree: r.worktree, Head: head,
	}))
}

func (r *minorRig) commit(t *testing.T) string {
	t.Helper()
	testkit.Write(t, filepath.Join(r.worktree, "c.txt"), "c\n")
	testkit.Git(t, r.worktree, "add", "c.txt")
	testkit.Git(t, r.worktree, "commit", "-q", "-m", "fix: c")
	return testkit.Git(t, r.worktree, "rev-parse", "HEAD")
}

func (r *minorRig) gate() (code int, out, last string) {
	var stdout, stderr bytes.Buffer
	code = RunGate([]string{r.taskDir}, strings.NewReader(""), &stdout, &stderr)
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	return code, stdout.String() + stderr.String(), lines[len(lines)-1]
}

func TestGateClaimAfterAnUnprovenSend(t *testing.T) {
	const unproven = "submitted: not seen in the transcript within 2m0s"
	sent := time.Now().Add(-time.Hour)
	for name, c := range map[string]struct {
		file, result string
		claim        time.Duration // after the row
		commit       bool
		noHead       bool // the row names no head
		code         int
		last         string
	}{
		"round: later claim, new commit":    {"fix-round-1.md", unproven, time.Minute, true, false, 0, reviewReached},
		"round: later claim, same head":     {"fix-round-1.md", unproven, time.Minute, false, false, 3, roundNoCommit},
		"round: later claim, head unknown":  {"fix-round-1.md", unproven, time.Minute, true, true, 3, roundNoCommit},
		"round: earlier claim":              {"fix-round-1.md", unproven, -time.Second, true, false, 3, roundUnanswered},
		"round: claim in the row's second":  {"fix-round-1.md", unproven, 0, true, false, 3, roundUnanswered},
		"round landed, same head":           {"fix-round-1.md", "landed", time.Minute, false, false, 0, reviewReached},
		"round landed, earlier claim":       {"fix-round-1.md", "landed", -time.Second, true, false, 0, "gate: waiting for the fix round"},
		"risk list: later claim, same head": {riskName, unproven, time.Minute, false, false, 0, reviewReached},
		"risk list: later claim, commit":    {riskName, "uncertain: no result", time.Minute, true, false, 0, reviewReached},
		"risk list: earlier claim":          {riskName, unproven, -time.Second, false, false, 3, riskUnanswered},
	} {
		t.Run(name, func(t *testing.T) {
			r := newMinorRig(t, "none")
			r.fakeDeck(t, `"session send") `+testkit.FakeMailMark("true")+`touch "$FAKE/resent"; echo '{"send_id":"q-1"}' ;;
"session send-status") echo '{"state":"landed"}' ;;`)
			testkit.Write(t, filepath.Join(r.taskDir, riskName), RiskHeader+"a.go: check input\n")
			testkit.Write(t, filepath.Join(r.taskDir, "fix-round-1.md"), "- [review] F1 | minor | b.txt:1 | x\n")
			row := executor.SendRow{At: sent.UTC().Format(time.RFC3339), Kind: "message", File: filepath.Join(r.taskDir, c.file), Head: r.headSHA, Result: c.result}
			if c.noHead {
				row.Head = ""
			}
			if c.file != riskName {
				risk := row
				risk.At, risk.File, risk.Result = sent.Add(-time.Hour).UTC().Format(time.RFC3339), filepath.Join(r.taskDir, riskName), "landed"
				if err := executor.AppendSendRow(r.taskDir, risk); err != nil {
					t.Fatal(err)
				}
			}
			// the compaction before the round, and one before a later send that was refused: neither is a send
			compact := row
			compact.Kind, compact.Result = "compact", "compacted"
			later := compact
			later.At, later.Head = time.Now().UTC().Format(time.RFC3339), "0123456789012345678901234567890123456789"
			for _, s := range []executor.SendRow{compact, row, later} {
				if err := executor.AppendSendRow(r.taskDir, s); err != nil {
					t.Fatal(err)
				}
			}
			head := r.headSHA
			if c.commit {
				head = r.commit(t)
			}
			r.claimAt(t, sent.Truncate(time.Second).Add(c.claim), head)
			before := testkit.Read(t, filepath.Join(r.taskDir, "sends.jsonl"))
			if code, out, last := r.gate(); code != c.code || last != c.last {
				t.Fatalf("%d %s\nwant %d %s", code, out, c.code, c.last)
			}
			if _, err := os.Stat(filepath.Join(r.fake, "resent")); err == nil || testkit.Read(t, filepath.Join(r.taskDir, "sends.jsonl")) != before {
				t.Error("something was sent again")
			}
		})
	}
}

// Any commit since the send answers an unproven round, one of only Post-accept paths too: a docs round has docs answers.
func TestGatePostAcceptCommitAnswersARound(t *testing.T) {
	r := newMinorRig(t, "none")
	profile := filepath.Join(r.mainDir, ".horde", "profile.md")
	testkit.Write(t, profile, testkit.Read(t, profile)+"Post-accept paths: c.txt\n")
	r.sendRow(t, riskName, "landed", -2*time.Hour)
	r.sendRow(t, "fix-round-1.md", "submitted: not seen", -time.Hour)
	r.claimAt(t, time.Now().Add(-time.Minute), r.commit(t))
	if code, out, last := r.gate(); code != 0 || last != reviewReached {
		t.Errorf("%d %s", code, out)
	}
}

// An unproven resend says nothing about a list whose delivery was proven before.
func TestGateUnprovenResendKeepsTheProvenRiskList(t *testing.T) {
	for name, c := range map[string]struct {
		claim time.Duration
		last  string
	}{
		"answered":   {-time.Hour, reviewReached},
		"unanswered": {-3 * time.Hour, "gate: waiting"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newMinorRig(t, "none")
			r.sendRow(t, riskName, "landed", -2*time.Hour)
			r.sendRow(t, riskName, "submitted: not seen", -time.Minute)
			r.claimAt(t, time.Now().Add(c.claim), r.headSHA)
			if code, out, last := r.gate(); code != 0 || last != c.last {
				t.Errorf("%d %s", code, out)
			}
		})
	}
}

// sendRow adds a message row for name, sent on the rig's head at now+in.
func (r *minorRig) sendRow(t *testing.T, name, result string, in time.Duration) {
	t.Helper()
	path := filepath.Join(r.taskDir, name)
	testkit.Write(t, path, "- [review] F1 | minor | b.txt:1 | x\n")
	if err := executor.AppendSendRow(r.taskDir, executor.SendRow{At: time.Now().Add(in).UTC().Format(time.RFC3339), Kind: "message", File: path, Head: r.headSHA, Result: result}); err != nil {
		t.Fatal(err)
	}
}

// A risk list that agent-deck refused or failed to type reached nobody: the gate sends it again.
func TestGateFailedRiskListIsSentAgain(t *testing.T) {
	for _, result := range []string{"failed: target not running", "refused: the executor waits on a prompt"} {
		r := newMinorRig(t, "none")
		r.fakeDeck(t, `"session send") `+testkit.FakeMailMark("true")+`echo '{"send_id":"q-1"}' ;;
"session send-status") echo '{"state":"landed"}' ;;`)
		risk := filepath.Join(r.taskDir, riskName)
		testkit.Write(t, risk, RiskHeader+"a.go: check input\n")
		if err := executor.AppendSendRow(r.taskDir, executor.SendRow{At: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), Kind: "message", File: risk, Result: result}); err != nil {
			t.Fatal(err)
		}
		if code, out, last := r.gate(); code != 0 || last != "gate: risk list sent" {
			t.Errorf("%s: %d %s", result, code, out)
		}
	}
}

// A note sent over a moved head in one call (t:#310) is neither a round nor the risk list: the gate goes on as without it.
func TestGateReadsANoteSentOverAMovedHead(t *testing.T) {
	r := newMinorRig(t, "none")
	r.markRiskDelivered(t)
	r.fakeDeck(t, `"session send") `+testkit.FakeMailMark("true")+`echo '{"send_id":"q-1"}' ;;
"session send-status") echo '{"state":"landed"}' ;;`)
	r.claimAt(t, time.Now(), r.headSHA)
	head := r.commit(t)
	note := filepath.Join(r.taskDir, "note.md")
	testkit.Write(t, note, "one more thing\n")
	var out bytes.Buffer
	if code := executor.RunSend([]string{r.taskDir, note}, &out, &out); code != 0 || !strings.Contains(out.String(), "send: note: the executor committed") {
		t.Fatalf("%d %s", code, out.String())
	}
	r.claimAt(t, time.Now().Add(time.Minute), head)
	if code, out, last := r.gate(); code != 0 || last != reviewReached {
		t.Errorf("%d %s", code, out)
	}
}

// The whole path: a real horde send through the mailbox whose typing is held back, whose submission is never proven
// and whose verdict comes late, then claims made around it before and after the letter is read.
func TestGateClaimDuringTheProofWait(t *testing.T) {
	r := newMinorRig(t, "none")
	r.markRiskDelivered(t)
	status := filepath.Join(r.fake, "status.json")
	testkit.Write(t, status, `{"state":"typing"}`)
	r.fakeDeck(t, `"session send") echo '{"send_id":"q-1"}' ;;
"session send-status") cat "$FAKE/status.json" ;;`)
	every := executor.SendPollEvery
	executor.SendPollEvery = 10 * time.Millisecond
	t.Cleanup(func() { executor.SendPollEvery = every })
	round := filepath.Join(r.taskDir, "fix-round-1.md")
	testkit.Write(t, round, "- [review] F1 | minor | b.txt:1 | x\n")

	var typing, submitted time.Time
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(1500 * time.Millisecond)
		typing = time.Now()
		time.Sleep(1500 * time.Millisecond)
		submitted = time.Now()
		testkit.Write(t, status, `{"state":"submitted","sent_at":"`+typing.Add(-1500*time.Millisecond).UTC().Format(time.RFC3339Nano)+`"}`)
		time.Sleep(5 * time.Second)
		testkit.Write(t, status, `{"state":"submitted","settled":true,"reason":"not seen"}`)
	}()
	var out bytes.Buffer
	if code := executor.RunSend([]string{r.taskDir, round}, &out, &out); code != 1 || !strings.Contains(out.String(), "send: submitted: not seen") {
		t.Fatalf("%d %s", code, out.String())
	}
	<-done
	answered := submitted.Add(3 * time.Second) // inside the proof wait
	head := r.commit(t)
	// Untaken mailbox letter: even a later claim with a new commit cannot answer an unread fix round.
	r.claimAt(t, answered, head)
	if code, out, last := r.gate(); code != 3 || last != roundUnanswered {
		t.Errorf("unread claim with a commit: %d %s", code, out)
	}
	r.claimAt(t, typing, head)
	if code, out, last := r.gate(); code != 3 || last != roundUnanswered {
		t.Errorf("unread claim between send and submission: %d %s", code, out)
	}
	// Once the executor reads the letter, a claim before the read still waits and a claim after it advances.
	mailRoot := filepath.Join(os.Getenv("HORDE_HOME"), "mail")
	sdirs, err := os.ReadDir(mailRoot)
	if err != nil || len(sdirs) != 1 {
		t.Fatalf("mail session dirs = %v, err = %v", sdirs, err)
	}
	sd := filepath.Join(mailRoot, sdirs[0].Name())
	entries, err := os.ReadDir(sd)
	if err != nil {
		t.Fatalf("mail dir read err = %v", err)
	}
	var files []os.DirEntry
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			files = append(files, e)
		}
	}
	if len(files) != 1 {
		t.Fatalf("mail files = %v", entries)
	}
	letterPath := filepath.Join(sd, files[0].Name())
	raw := testkit.Read(t, letterPath)
	readAt := submitted.Add(time.Second)
	raw = strings.Replace(raw, "{", "{\"taken\":\""+readAt.UTC().Format(time.RFC3339)+"\",", 1)
	testkit.Write(t, letterPath, raw)
	r.claimAt(t, typing, head)
	if code, out, last := r.gate(); code != 0 || last != "gate: waiting for the fix round" {
		t.Errorf("read claim before taken time: %d %s", code, out)
	}
	r.claimAt(t, answered, head)
	if code, out, last := r.gate(); code != 0 || last != reviewReached {
		t.Errorf("read claim after taken time: %d %s", code, out)
	}
}

func TestGateRiskListUnrecordedDeliveryDoesNotClaimSent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	r := newMinorRig(t, "none")
	testkit.Write(t, filepath.Join(r.taskDir, riskName), RiskHeader+"b.txt: check input\n")
	r.fakeDeck(t, `"session send") `+testkit.FakeMailMark("true")+`echo x >> "$FAKE/sent"; echo '{"send_id":"q-1"}' ;;
"session send-status") echo '{"state":"landed"}' ;;`)
	t.Setenv("HORDE_HOME", t.TempDir())

	sendsPath := filepath.Join(r.taskDir, "sends.jsonl")
	if err := os.WriteFile(sendsPath, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sendsPath, 0o600) })

	code, out, last := r.gate()
	if code == 0 || strings.Contains(last, "risk list sent") {
		t.Fatalf("gate exited %d saying %q when sends.jsonl failed to write:\n%s", code, last, out)
	}
	if strings.Contains(out, "not delivered:") {
		t.Errorf("gate falsely said not delivered:\n%s", out)
	}
	for _, want := range []string{"WAS delivered", "row is missing", "do not send it again"} {
		if !strings.Contains(out, want) {
			t.Errorf("gate output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(strings.ToLower(out), "run horde gate again") {
		t.Errorf("gate told the lead to run horde gate again:\n%s", out)
	}
	if sentCount := strings.Count(testkit.Read(t, filepath.Join(r.fake, "sent")), "x"); sentCount != 1 {
		t.Errorf("sentCount = %d, want 1", sentCount)
	}
}

func TestGateRiskListUnrecordedUncertainDoesNotSayNotDelivered(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	r := newMinorRig(t, "none")
	testkit.Write(t, filepath.Join(r.taskDir, riskName), RiskHeader+"b.txt: check input\n")
	r.fakeDeck(t, `"session send") echo '{"send_id":"q-1"}' ;;
"session send-status") echo '{"state":"uncertain","reason":"no verdict"}' ;;`)
	t.Setenv("HORDE_HOME", t.TempDir())

	sendsPath := filepath.Join(r.taskDir, "sends.jsonl")
	if err := os.WriteFile(sendsPath, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sendsPath, 0o600) })

	code, out, last := r.gate()
	if code == 0 || strings.Contains(last, "risk list sent") {
		t.Fatalf("gate exited %d saying %q:\n%s", code, last, out)
	}
	if strings.Contains(out, "not delivered:") {
		t.Errorf("gate falsely said not delivered:\n%s", out)
	}
	for _, want := range []string{"MAY have been delivered", "row is missing", "do not send it again"} {
		if !strings.Contains(out, want) {
			t.Errorf("gate output missing %q:\n%s", want, out)
		}
	}
}

func TestGateSendRoundUnrecordedDeliveryDoesNotSayNotDelivered(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	r := newMinorRig(t, "none")
	r.fakeDeck(t, `"session send") `+testkit.FakeMailMark("true")+`echo '{"send_id":"q-1"}' ;;
"session send-status") echo '{"state":"landed"}' ;;`)
	t.Setenv("HORDE_HOME", t.TempDir())
	roundPath := filepath.Join(r.taskDir, "fix-round-1.md")
	testkit.Write(t, roundPath, "- [review] F1 | minor | b.txt:1 | x\n")
	sendsPath := filepath.Join(r.taskDir, "sends.jsonl")
	if err := os.WriteFile(sendsPath, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sendsPath, 0o600) })

	var stdout, stderr bytes.Buffer
	g := &gateRun{ctx: t.Context(), dir: r.taskDir, stdout: &stdout, stderr: &stderr}
	failed := func(why string) int {
		why = executor.FoldLines(why)
		stdout.WriteString("fix round: failed (" + why + ")\ngate: incomplete (fix round: " + why + ")\n")
		return 2
	}
	code := g.sendRound(roundPath, 1, "fix round 1 sent (1 findings)", failed)
	out := stdout.String() + stderr.String()
	if code != 2 || strings.Contains(out, "fix round 1 sent") {
		t.Fatalf("sendRound exited %d:\n%s", code, out)
	}
	if strings.Contains(out, "not delivered:") {
		t.Errorf("sendRound falsely said not delivered:\n%s", out)
	}
	for _, want := range []string{"WAS delivered", "row is missing", "do not send it again"} {
		if !strings.Contains(out, want) {
			t.Errorf("sendRound output missing %q:\n%s", want, out)
		}
	}
}
