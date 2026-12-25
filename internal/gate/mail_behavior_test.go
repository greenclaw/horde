package gate

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/testkit"
)

// TestGateContinuesAfterLateMailRead verifies that a fix round recorded as uncertain after SendPollLimit
// still lets the gate proceed once the executor reads the mailbox letter and claims completion after that read.
func TestGateContinuesAfterLateMailRead(t *testing.T) {
	r := newMinorRig(t, "none")
	r.fakeDeck(t, `"session send") echo '{"send_id":"ad-1"}' ;;
"session send-status") echo '{"state":"submitted"}' ;;`)

	origNow := mail.Now
	sentAt := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	mail.Now = func() time.Time { return sentAt }
	t.Cleanup(func() { mail.Now = origNow })

	// Risk list delivered before the fix round.
	riskPath := filepath.Join(r.taskDir, riskName)
	testkit.Write(t, riskPath, RiskHeader+"a.go: check\n")
	if err := executor.AppendSendRow(r.taskDir, executor.SendRow{
		At:     sentAt.Add(-time.Hour).Format(time.RFC3339),
		Kind:   "message",
		File:   riskPath,
		Head:   r.headSHA,
		Result: "landed",
	}); err != nil {
		t.Fatal(err)
	}

	letterID, err := mail.Send(deck.DeckSession{ID: "sess-1", Profile: "personal", Tool: "kimi"}, "fix it", "")
	if err != nil {
		t.Fatalf("mail.Send: %v", err)
	}
	roundPath := filepath.Join(r.taskDir, "fix-round-1.md")
	testkit.Write(t, roundPath, "- [review] F1 | minor | b.txt:1 | x\n")
	if err := executor.AppendSendRow(r.taskDir, executor.SendRow{
		At:     sentAt.Format(time.RFC3339),
		Kind:   "message",
		File:   roundPath,
		Head:   r.headSHA,
		Result: "uncertain: still submitted after 5m0s, it may yet arrive",
		SendID: letterID,
	}); err != nil {
		t.Fatal(err)
	}

	// Executor reads the letter an hour later, commits, and claims completion 10 min after reading.
	readAt := sentAt.Add(time.Hour)
	mail.Now = func() time.Time { return readAt }
	t.Setenv("AGENTDECK_INSTANCE_ID", "sess-1")
	var out, errb bytes.Buffer
	if code := mail.RunMail([]string{"read", letterID}, &out, &errb); code != 0 {
		t.Fatalf("mail read failed: code=%d err=%q", code, errb.String())
	}
	head2 := r.commit(t)
	r.claimAt(t, readAt.Add(10*time.Minute), head2)

	// Gate goes on to review phase without "delivery unproven".
	code, gateOut, last := r.gate()
	if strings.Contains(gateOut, "delivery unproven") {
		t.Fatalf("gate reported delivery unproven after letter was read: code=%d out=\n%s", code, gateOut)
	}
	if code != 0 || last != reviewReached {
		t.Fatalf("gate: code=%d last=%q out=\n%s", code, last, gateOut)
	}
	_ = os.Stderr
}
