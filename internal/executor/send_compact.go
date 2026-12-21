package executor

// Compaction before a fix round: every call of a round re-reads the executor's whole context, so a Claude executor over
// compactOver tokens gets /compact first (agent-deck's own runner, whose verdict is the proof). A compaction that fails
// never stops the round.

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/greenclaw/horde/internal/deck"
)

const (
	compactOver     = 200000 // tokens; measured 2026-12-21: under 150k a compaction can cost more than it saves
	compactWaitIdle = "2m"
	compactTimeout  = "5m"
	// The brief and the open round need no words here: horde hook session-start names both after a compaction.
	compactCommand = "/compact keep the brief path, the lead's answers and decisions, the files changed and why, the test commands and lab state, the open risks; drop command output and file listings"
)

// compactLimit ends an agent-deck that gives no verdict: above compactWaitIdle and compactTimeout together.
const compactLimit = 8 * time.Minute

// needsCompact returns the session's context and whether sending file must first compact it. An unknown context is not
// compacted.
func needsCompact(file string, sess deck.DeckSession, r StatusProfileRow) (c transcriptContext, yes bool) {
	if r.Tool != "claude" || !FixRoundFile.MatchString(filepath.Base(file)) {
		return c, false
	}
	c, err := readSessionContext(sess, r)
	if err != nil {
		return c, false
	}
	n, known := c.tokens()
	return c, known && n > compactOver
}

// compactSession compacts sess, says how it went and records the attempt with the send's file and head. The end of ctx
// (an interrupt) stops it.
func compactSession(ctx context.Context, dir string, sess deck.DeckSession, meta StatusProfileRow, row SendRow, old transcriptContext, stdout, stderr io.Writer) {
	before, _ := old.tokens()
	why := runSlashCommand(ctx, sess, compactLimit, compactCommand, "--json", "--wait-idle", compactWaitIdle, "--timeout", compactTimeout)
	if ctx.Err() != nil {
		why = "interrupted"
	}
	row.Kind, row.Context, row.Result = "compact", before, "compacted"
	if why != "" {
		row.Result = "failed: " + why
		fmt.Fprintf(stderr, "send: warning: not compacted (%s)\n", why)
	} else {
		size := fmt.Sprintf("%d tokens before", before)
		// only a boundary row this attempt added, no automatic one, tells the size after it
		if now, err := readSessionContext(sess, meta); err == nil && now.boundaries > old.boundaries && now.trigger == "manual" && now.postTokens != nil {
			size = fmt.Sprintf("%d -> %d tokens", before, *now.postTokens)
		}
		fmt.Fprintf(stdout, "send: session %s compacted (context %s)\n", sess.ID, size)
	}
	row.At = time.Now().UTC().Format(time.RFC3339)
	if err := AppendSendRow(dir, row); err != nil {
		fmt.Fprintln(stderr, "horde: sends.jsonl not written:", err)
	}
}
