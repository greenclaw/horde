package executor

// horde model for an Antigravity executor: the model is an id `agy models` lists, sent as /model <id> on agy's own
// route (sendDirect), whose delivery verdict is not the proof: agy answers a slash command with no verdict (7 of 7
// sends on 2026-12-14 read "delivery not proven" while the switch happened). The proof is the pane's status bar
// naming the model's display name, which `agy models` prints beside the id ("gemini-4-neon-high\tGemini 4 Neon (High)";
// the bar reads "… │ Gemini 4 Neon (High) │ 100%q").

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"horde/internal/deck"
	"horde/internal/repo"
)

var (
	// AgyModelsTimeout bounds `agy models`, which fetches the list over the network.
	AgyModelsTimeout = time.Minute
	// agyProofLimit and agyProofEvery: how long and how often the status bar is read after the send.
	agyProofLimit = 20 * time.Second
	agyProofEvery = time.Second
)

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
		if id, name, ok := strings.Cut(line, "\t"); ok && strings.TrimSpace(id) != "" {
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

// agyBarModel is the display name the status bar (the pane's last non-blank line, fields split by │) shows, matched
// against agy's own list; ok false when no such line or field is there.
func agyBarModel(pane string, ms []agyModel) (string, bool) {
	lines := strings.Split(strings.TrimRight(pane, " \n"), "\n")
	last := lines[len(lines)-1]
	for _, f := range strings.Split(last, "│") {
		f = strings.TrimSpace(f)
		if slices.ContainsFunc(ms, func(m agyModel) bool { return m.name != "" && m.name == f }) {
			return f, true
		}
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
		lines := strings.Split(strings.TrimRight(pane, " \n"), "\n")
		return "", fmt.Sprintf("no model agy lists in the status bar (last line %q)", repo.FirstRunes(strings.TrimSpace(lines[len(lines)-1]), 200))
	}
	cur, why := bar()
	switch {
	case why != "":
		return refuse("session %s: %s", sess.ID, why)
	case cur == want:
		return refuse("session %s already runs %s (per its status bar: %s)", sess.ID, model, cur)
	}
	verdict, _ := sendDirect(sess, "/model "+model) // agy gives a slash command no delivery verdict: the bar decides
	seen, why := cur, ""
	for deadline := time.Now().Add(agyProofLimit); ; time.Sleep(agyProofEvery) {
		var name string
		if name, why = bar(); why == "" {
			seen = name
		}
		if seen == want || !time.Now().Before(deadline) {
			break
		}
	}
	row := SendRow{Kind: "model", Model: model, Reason: reason, At: time.Now().UTC().Format(time.RFC3339)}
	if seen == want {
		row.Result = "switched: status bar shows " + want
	} else {
		row.Result = fmt.Sprintf("not proven: status bar still shows %s after %s", seen, agyProofLimit)
		if why != "" {
			row.Result += "; last read: " + why
		}
		row.Result += "; send: " + verdict
	}
	if err := AppendSendRow(dir, row); err != nil {
		fmt.Fprintln(stderr, "horde: sends.jsonl not written:", err)
	}
	if seen != want {
		fmt.Fprintf(stderr, "horde: model switch to %s not proven: %s\n", model, strings.TrimPrefix(row.Result, "not proven: "))
		return 1
	}
	fmt.Fprintf(stdout, "model: session %s switched to %s (status bar: %s)\n", sess.ID, model, want)
	return 0
}
