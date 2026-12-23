package executor

// horde model for an Antigravity executor: the model is an id `agy models` lists, sent as /model <id> on agy's own
// route (sendDirect), whose delivery verdict is not the proof: agy answers a slash command with no verdict (7 of 7
// sends on 2026-12-14 read "delivery not proven" while the switch happened). The proof is the pane's status bar
// naming the model's display name, which `agy models` prints beside the id ("gemini-4-neon-high\tGemini 4 Neon (High)";
// the bar reads "… │ Gemini 4 Neon (High) │ 100%q").

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
)

var (
	// AgyModelsTimeout bounds `agy models`, which fetches the list over the network.
	AgyModelsTimeout = time.Minute
	// agyProofLimit and agyProofEvery: how long and how often the status bar is read after the send.
	agyProofLimit = 20 * time.Second
	agyProofEvery = time.Second
)

// agyIDRe is an agy model id; a header or any other tabbed line is not one.
var agyIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// agyModel is one line of `agy models`: the id and the display name the status bar shows.
type agyModel struct{ id, name string }

// agyModels lists agy's models, or the refusal for model when the list cannot be read or does not hold it.
func agyModels(model string) ([]agyModel, string) {
	out, err := repo.DoneRunFor(AgyModelsTimeout, nil, ".", "agy", "models")
	if err != nil {
		return nil, fmt.Sprintf("cannot list agy's models to check %q: %v", model, err)
	}
	var ms []agyModel
	for _, line := range strings.Split(out, "\n") {
		if id, name, ok := strings.Cut(line, "\t"); ok && agyIDRe.MatchString(strings.TrimSpace(id)) {
			ms = append(ms, agyModel{strings.TrimSpace(id), strings.TrimSpace(name)})
		}
	}
	if slices.ContainsFunc(ms, func(m agyModel) bool { return m.id == model }) {
		return ms, ""
	}
	if len(ms) == 0 { // a changed output format must not read as "no such model"
		return nil, fmt.Sprintf("agy models printed no model ids (lines of id, tab, name expected): %q", repo.FirstRunes(strings.TrimSpace(out), 200))
	}
	ids := make([]string, len(ms))
	for i, m := range ms {
		ids[i] = m.id
	}
	return nil, fmt.Sprintf("agy has no model %q (its model id names the effort); agy models lists: %s", model, strings.Join(ids, ", "))
}

// AgyModelCheck is the refusal for a model agy does not list, else "". agy runs its default model in place of a name it
// does not know and only warns in its pane (probed on agy 1.5.22, 2026-12-13), so an unknown name never reaches it.
func AgyModelCheck(model string) string {
	_, msg := agyModels(model)
	return msg
}

// agyQuota is the optional last field of the status bar ("100%q"). The bar is the statusLine command of agy's
// settings.json; on the machine it was observed on (2026-12-14) that script prints "<dir> │ <branch> │ … │ <model>" and
// appends " │ <n>%q" only when agy's payload carries a quota.
var agyQuota = regexp.MustCompile(`^[0-9]+%q$`)

// agyBarDepth is how many of the pane's lowest non-blank lines may hold the bar. Both live panes of 2026-12-14 drew it as
// the last line; two more allow for a hint line agy may draw under it. A line higher up, such as a borderless table
// row left in the conversation ("pro │ high │ Orchestrator (Neon)"), is never the bar.
const agyBarDepth = 3

// agyBar is the status bar: among the pane's agyBarDepth lowest non-blank lines, the lowest with at least three │
// fields that does not start with │ (a box or picker row does); "" when there is none.
func agyBar(pane string) string {
	lines := strings.Split(pane, "\n")
	for i, seen := len(lines)-1, 0; i >= 0 && seen < agyBarDepth; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		seen++
		if strings.Count(l, "│") >= 2 && !strings.HasPrefix(l, "│") {
			return l
		}
	}
	return ""
}

// agyBarModel is the display name the status bar shows: its last field once an optional quota field is dropped, trimmed
// of spaces, tmux padding and \r, and equal to a name in agy's own list. Only that position counts, so a row naming a
// model in another field never proves a switch; ok false otherwise.
func agyBarModel(pane string, ms []agyModel) (string, bool) {
	bar := agyBar(pane)
	if bar == "" {
		return "", false
	}
	fs := strings.Split(bar, "│")
	if agyQuota.MatchString(strings.TrimSpace(fs[len(fs)-1])) {
		fs = fs[:len(fs)-1]
	}
	f := strings.TrimSpace(fs[len(fs)-1])
	if slices.ContainsFunc(ms, func(m agyModel) bool { return m.name != "" && m.name == f }) {
		return f, true
	}
	return "", false
}

// runAgyModel switches an Antigravity session to model and proves it by the status bar. Refusals before the send write
// nothing; a send writes a kind=model row whose result is "switched: ..." (proven) or "not proven: ...".
func runAgyModel(dir string, sess deck.DeckSession, model, reason string, stdout, stderr io.Writer) int {
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: model refused: "+format+"\n", a...)
		return 1
	}
	ms, msg := agyModels(model)
	if msg != "" {
		return refuse("%s", msg)
	}
	want := ""
	for _, m := range ms {
		if m.id == model {
			want = m.name
		}
	}
	if want == "" {
		return refuse("agy models names no display name for %s, so its status bar cannot prove the switch", model)
	}
	var same []string
	for _, m := range ms {
		if m.name == want {
			same = append(same, m.id)
		}
	}
	if len(same) > 1 { // the bar cannot tell them apart: no proof, no "already runs"
		return refuse("agy models gives %s to %s, so its status bar cannot prove the switch", want, strings.Join(same, " and "))
	}
	r, err := readStatusProfileRow(sess)
	switch {
	case err != nil:
		return refuse("session %s cannot be read: %v", sess.ID, err)
	case r.TmuxSession == "":
		return refuse("agent-deck names no tmux session for %s", sess.ID)
	}
	if err := menuOpen(dir, sess, r); err != nil {
		return refuse("%v", err)
	}
	bar := func() (string, string) { // the bar's model, or why none was read
		pane, err := deck.TmuxCapture(r.TmuxSession)
		if err != nil {
			return "", "the pane cannot be read: " + FoldLines(err.Error())
		}
		if name, ok := agyBarModel(pane, ms); ok {
			return name, ""
		}
		if b := agyBar(pane); b != "" {
			return "", fmt.Sprintf("no model agy lists in the status bar %q", repo.FirstRunes(b, 200))
		}
		lines := strings.Split(strings.TrimRight(pane, " \r\n"), "\n")
		return "", fmt.Sprintf("no status bar (a line of three or more │ fields, not starting with │, among the pane's last 3 non-blank lines) in the pane; last line %q; the bar comes from a statusLine command in ~/.gemini/antigravity-cli/settings.json that prints the model's display name as its last field", repo.FirstRunes(strings.TrimSpace(lines[len(lines)-1]), 200))
	}
	cur, why := bar()
	switch {
	case why != "":
		return refuse("session %s: %s", sess.ID, why)
	case cur == want:
		return refuse("session %s already runs %s (per its status bar: %s)", sess.ID, model, cur)
	}
	verdict, _ := sendDirect(sess, "/model "+model) // agy gives a slash command no delivery verdict: the bar decides
	row := SendRow{Kind: "model", Model: model, Reason: reason}
	if strings.HasPrefix(verdict, "refused:") { // nothing went out: no wait, the cause first
		row.Result = "not proven: send " + verdict
		return agyModelEnd(dir, row, false, stdout, stderr, sess.ID, want)
	}
	failed := ""
	if strings.HasPrefix(verdict, "failed:") { // agent-deck failed; the line may still have been typed, so the bar is read
		failed = "send " + verdict + "; "
	}
	seen, why, read := cur, "", false // read: a bar was read after the send
	sent, readAt := time.Now(), time.Duration(0)
	for deadline := sent.Add(agyProofLimit); ; time.Sleep(agyProofEvery) {
		var name string
		if name, why = bar(); why == "" {
			seen, read, readAt = name, true, time.Since(sent).Round(time.Millisecond)
		}
		if seen == want || !time.Now().Before(deadline) {
			break
		}
	}
	if seen == want {
		row.Result = "switched: status bar shows " + want
	} else {
		row.Result = fmt.Sprintf("not proven: %sstatus bar still shows %s after %s", failed, seen, agyProofLimit)
		if read && why != "" { // the last good read is older than the last attempt
			row.Result = fmt.Sprintf("not proven: %sstatus bar showed %s when last read, %s after the send; later reads failed until %s", failed, seen, readAt, agyProofLimit)
		}
		if !read {
			row.Result = fmt.Sprintf("not proven: %sthe status bar was not read after the send in %s (before it: %s)", failed, agyProofLimit, cur)
		}
		if why != "" {
			row.Result += "; last read: " + why
		}
		if failed == "" {
			row.Result += "; send: " + verdict
		}
	}
	return agyModelEnd(dir, row, seen == want, stdout, stderr, sess.ID, want)
}

// agyModelEnd writes the attempt's row and reports it: exit 0 for a proven switch, else 1.
func agyModelEnd(dir string, row SendRow, proven bool, stdout, stderr io.Writer, id, want string) int {
	row.At = time.Now().UTC().Format(time.RFC3339)
	if err := AppendSendRow(dir, row); err != nil {
		fmt.Fprintln(stderr, "horde: sends.jsonl not written:", err)
	}
	if !proven {
		fmt.Fprintf(stderr, "horde: model switch to %s not proven: %s\n", row.Model, strings.TrimPrefix(row.Result, "not proven: "))
		return 1
	}
	fmt.Fprintf(stdout, "model: session %s switched to %s (status bar: %s)\n", id, row.Model, want)
	return 0
}
