package deck

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/greenclaw/horde/internal/repo"
)

// Tunable timers for SendAgy; tests shorten them.
var (
	AgyWaitLimit      = 20 * time.Second
	AgyWaitEvery      = 250 * time.Millisecond
	AgyRenderWait     = time.Second
	AgyRenderEvery    = 50 * time.Millisecond
	AgyAfterEnterWait = 250 * time.Millisecond
	AgyLockTimeout    = 30 * time.Second
)

const (
	agyMinBorderRunes = 20
	agyBelowBoxLimit  = 12
	agyMaxBoxHeight   = 16
	agyLockEvery      = 25 * time.Millisecond
)

type agyBoxState int

const (
	boxNone agyBoxState = iota
	boxUnknown
	boxEmpty
	boxDraft
)

// SendAgy types msg as one line into an Antigravity session's tmux pane on agent-deck's server (tmuxEnv) and sends
// Enter as a second tmux call. Returns state ("submitted", "failed", or "uncertain") and reason (empty when submitted).
//
// Before typing, it waits up to AgyWaitLimit for an input box when none is visible (a menu, permission prompt, dialog,
// startup screen, or a pane in a tmux mode such as copy-mode; horde never leaves a tmux mode). If the box holds
// non-placeholder text, it returns ("failed", "the input box holds text") immediately without typing. If the pane
// cannot be read for certain, it does not type.
//
// Between send-keys -l and Enter, it captures again: Enter goes only when the pane is in no tmux mode, the box holds
// exactly the typed line, and (for non-slash lines) no menu navigation bar opened below the box; otherwise it sends no
// Enter and returns "uncertain" with what it saw. A window of some milliseconds remains between the last pane check and
// tmux sending Enter; a keystroke or dialog arriving in that window is not prevented. After Enter, it waits
// AgyAfterEnterWait and captures once more: the typed line still standing in the box returns "uncertain", else
// "submitted".
//
// A per-tmux-session flock under the horde data directory serializes concurrent sends so two lines never interleave.
//
// What a newer Antigravity CLI version could break (observed on agy 1.6.2): the input box border rune ('─'), prompt
// marker ('>'), placeholder styling (SGR 90 bright black or SGR 2 dim), continuation line indent ("  "), queued-line
// marker ('▸' above the box), slash-command highlight (SGR 94) and autocomplete footer ("↑/↓ Navigate").
func SendAgy(s DeckSession, msg string) (state, reason string) {
	if s.Profile == "" {
		return "failed", fmt.Sprintf("agent-deck session %s names no profile", s.ID)
	}
	tmuxName, err := TmuxSession(s.Profile, s.ID)
	if err != nil {
		return "failed", fmt.Sprintf("cannot read tmux session for %s: %s", s.ID, foldSpaces(err.Error()))
	}
	if tmuxName == "" {
		return "failed", fmt.Sprintf("agent-deck names no tmux session for %s", s.ID)
	}
	oneLine := foldSpaces(msg)
	if oneLine == "" {
		return "failed", "empty message"
	}

	unlock, err := lockTmuxSession(tmuxName)
	if err != nil {
		return "failed", fmt.Sprintf("cannot lock tmux session %s: %s", tmuxName, foldSpaces(err.Error()))
	}
	defer unlock()

	// Wait up to AgyWaitLimit for an empty/placeholder input box; a draft fails immediately.
	deadline := time.Now().Add(AgyWaitLimit)
	lastWhy := "no input box on screen"
	for {
		mode, merr := tmuxPaneInMode(tmuxName)
		if merr != nil {
			lastWhy = "cannot read tmux pane mode: " + foldSpaces(merr.Error())
		} else if mode != "0" {
			lastWhy = fmt.Sprintf("pane is in tmux mode (%s)", mode)
		} else {
			pane, cerr := tmuxCaptureANSI(tmuxName)
			if cerr != nil {
				lastWhy = "cannot capture pane: " + foldSpaces(cerr.Error())
			} else {
				st, _, why := parseAgyInputBox(pane)
				switch st {
				case boxEmpty:
					goto readyToType
				case boxDraft:
					return "failed", "the input box holds text"
				case boxNone:
					lastWhy = "no input box on screen"
				default:
					lastWhy = "cannot read input box: " + why
				}
			}
		}
		if !time.Now().Before(deadline) {
			return "failed", lastWhy
		}
		time.Sleep(AgyWaitEvery)
	}

readyToType:
	if err := tmuxSendLiteral(tmuxName, oneLine); err != nil {
		msg := err.Error()
		if errors.Is(err, errDeadline(msg)) || strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, "signal: killed") {
			return "uncertain", "send-keys -l interrupted: " + foldSpaces(msg)
		}
		return "failed", "send-keys -l failed: " + foldSpaces(msg)
	}

	// Between literal text and Enter: wait briefly for agy to render the typed line, but stop immediately on any
	// draft/mismatch, disappeared box, menu, or tmux mode.
	renderDeadline := time.Now().Add(AgyRenderWait)
	isSlash := strings.HasPrefix(oneLine, "/")
	for {
		mode, merr := tmuxPaneInMode(tmuxName)
		if merr != nil {
			return "uncertain", "cannot read tmux pane mode before Enter: " + foldSpaces(merr.Error())
		}
		if mode != "0" {
			return "uncertain", fmt.Sprintf("pane entered tmux mode (%s) before Enter", mode)
		}
		pane, cerr := tmuxCaptureANSI(tmuxName)
		if cerr != nil {
			return "uncertain", "cannot capture pane before Enter: " + foldSpaces(cerr.Error())
		}
		st, lines, why := parseAgyInputBox(pane)
		switch st {
		case boxNone:
			return "uncertain", "input box disappeared (menu or dialog opened) before Enter"
		case boxUnknown:
			return "uncertain", "cannot read input box before Enter: " + why
		case boxEmpty:
			if !time.Now().Before(renderDeadline) {
				return "uncertain", "typed line did not appear in input box before Enter"
			}
			time.Sleep(AgyRenderEvery)
			continue
		case boxDraft:
			if !boxMatchesTyped(lines, oneLine) {
				return "uncertain", "input box holds different text before Enter: " + repo.FirstRunes(strings.Join(lines, " "), 120)
			}
			if !isSlash && agyMenuBelowBox(pane) {
				return "uncertain", "menu opened below input box before Enter"
			}
			goto readyToEnter
		}
	}

readyToEnter:
	if err := tmuxSendEnter(tmuxName); err != nil {
		return "uncertain", "Enter failed: " + foldSpaces(err.Error())
	}
	if AgyAfterEnterWait > 0 {
		time.Sleep(AgyAfterEnterWait)
	}
	pane, cerr := tmuxCaptureANSI(tmuxName)
	if cerr != nil {
		return "uncertain", "cannot capture pane after Enter: " + foldSpaces(cerr.Error())
	}
	if st, lines, _ := parseAgyInputBox(pane); st == boxDraft && boxMatchesTyped(lines, oneLine) {
		return "uncertain", "typed line is still in the input box after Enter"
	}
	return "submitted", ""
}

func errDeadline(msg string) error {
	if strings.Contains(msg, "deadline exceeded") {
		return os.ErrDeadlineExceeded
	}
	return nil
}

func foldSpaces(s string) string { return strings.Join(strings.Fields(s), " ") }

func tmuxPaneInMode(name string) (string, error) {
	out, err := repo.DoneRunEnv(tmuxEnv(), ".", "tmux", "-u", "display-message", "-p", "-t", "="+name+":", "#{pane_in_mode}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func tmuxCaptureANSI(name string) (string, error) {
	return repo.DoneRunEnv(tmuxEnv(), ".", "tmux", "-u", "capture-pane", "-e", "-p", "-t", "="+name+":")
}

func tmuxSendLiteral(name, text string) error {
	_, err := repo.DoneRunEnv(tmuxEnv(), ".", "tmux", "-u", "send-keys", "-l", "-t", "="+name+":", "--", text)
	return err
}

func tmuxSendEnter(name string) error {
	_, err := repo.DoneRunEnv(tmuxEnv(), ".", "tmux", "-u", "send-keys", "-t", "="+name+":", "Enter")
	return err
}

func lockTmuxSession(tmuxName string) (func(), error) {
	dataDir, err := repo.DataDir()
	if err != nil {
		return nil, err
	}
	lockDir := filepath.Join(dataDir, "locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(tmuxName))
	lockPath := filepath.Join(lockDir, "tmux-"+hex.EncodeToString(sum[:8])+".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(AgyLockTimeout)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, err
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("timed out after %s waiting for lock", AgyLockTimeout)
		}
		time.Sleep(agyLockEvery)
	}
}

type styledSpan struct {
	text string
	gray bool // SGR 90 (bright black) or SGR 2 (dim)
}

// scanANSI parses CSI SGR sequences in s into styled spans. It reports unknown=true on any non-SGR escape sequence
// (OSC, DCS, or unknown CSI final byte) so the caller fails closed rather than misreading a styled box.
func scanANSI(s string) (spans []styledSpan, unknown bool) {
	var buf strings.Builder
	fgGray, dim := false, false
	flush := func() {
		if buf.Len() > 0 {
			spans = append(spans, styledSpan{text: buf.String(), gray: fgGray || dim})
			buf.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		if s[i] != 0x1b {
			buf.WriteByte(s[i])
			continue
		}
		if i+1 >= len(s) || s[i+1] != '[' {
			return nil, true
		}
		j := i + 2
		for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f {
			j++
		}
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
			j++
		}
		if j >= len(s) || s[j] != 'm' {
			return nil, true
		}
		flush()
		params := s[i+2 : j]
		applySGR(params, &fgGray, &dim)
		i = j
	}
	flush()
	return spans, false
}

func applySGR(params string, fgGray, dim *bool) {
	if params == "" {
		*fgGray, *dim = false, false
		return
	}
	parts := strings.Split(params, ";")
	for k := 0; k < len(parts); k++ {
		p := parts[k]
		switch p {
		case "", "0":
			*fgGray, *dim = false, false
		case "2":
			*dim = true
		case "22":
			*dim = false
		case "90":
			*fgGray = true
		case "39", "30", "31", "32", "33", "34", "35", "36", "37", "91", "92", "93", "94", "95", "96", "97":
			*fgGray = false
		case "38":
			// Extended foreground: 38;5;n or 38;2;r;g;b — never treat as placeholder gray.
			*fgGray = false
			if k+1 < len(parts) && parts[k+1] == "5" {
				k += 2
			} else if k+1 < len(parts) && parts[k+1] == "2" {
				k += 4
			}
		case "48":
			if k+1 < len(parts) && parts[k+1] == "5" {
				k += 2
			} else if k+1 < len(parts) && parts[k+1] == "2" {
				k += 4
			}
		}
	}
}

func stripPlain(s string) (string, bool) {
	spans, unknown := scanANSI(s)
	if unknown {
		return "", true
	}
	var b strings.Builder
	for _, sp := range spans {
		b.WriteString(sp.text)
	}
	return b.String(), false
}

func isBorderLine(line string) bool {
	plain, unknown := stripPlain(line)
	if unknown {
		return false
	}
	trimmed := strings.TrimSpace(plain)
	if utf8.RuneCountInString(trimmed) < agyMinBorderRunes {
		return false
	}
	for _, r := range trimmed {
		if r != '─' {
			return false
		}
	}
	return true
}

func findAgyBoxBounds(lines []string) (top, bottom int, ok bool) {
	bottom = -1
	below := 0
	for i := len(lines) - 1; i >= 0; i-- {
		plain, _ := stripPlain(lines[i])
		if isBorderLine(lines[i]) {
			bottom = i
			break
		}
		if strings.TrimSpace(plain) != "" {
			below++
			if below > agyBelowBoxLimit {
				return 0, 0, false
			}
		}
	}
	if bottom <= 0 {
		return 0, 0, false
	}
	for i := bottom - 1; i >= 0 && bottom-i <= agyMaxBoxHeight; i-- {
		if isBorderLine(lines[i]) {
			return i, bottom, true
		}
	}
	return 0, 0, false
}

// agyMenuBelowBox reports whether a selection/navigation footer ("↑/↓ Navigate") appears below the input box.
// For slash commands (/model <id>), agy renders an inline completion footer that still submits on Enter.
func agyMenuBelowBox(ansiPane string) bool {
	rawLines := strings.Split(ansiPane, "\n")
	for i := range rawLines {
		rawLines[i] = strings.TrimRight(rawLines[i], "\r")
	}
	_, bottom, ok := findAgyBoxBounds(rawLines)
	if !ok {
		return false
	}
	for _, l := range rawLines[bottom+1:] {
		plain, _ := stripPlain(l)
		if strings.Contains(plain, "↑/↓") && strings.Contains(plain, "Navigate") {
			return true
		}
	}
	return false
}

// parseAgyInputBox inspects an ANSI-encoded capture of an agy pane and classifies its input box.
func parseAgyInputBox(ansiPane string) (state agyBoxState, contentLines []string, reason string) {
	rawLines := strings.Split(ansiPane, "\n")
	for i := range rawLines {
		rawLines[i] = strings.TrimRight(rawLines[i], "\r")
	}
	top, bottom, ok := findAgyBoxBounds(rawLines)
	if !ok {
		return boxNone, nil, "no bordered input box near the bottom of the pane"
	}
	if bottom-top < 2 {
		return boxUnknown, nil, "input box has no prompt line"
	}
	inner := rawLines[top+1 : bottom]
	firstSpans, unknown := scanANSI(inner[0])
	if unknown {
		return boxUnknown, nil, "unknown escape sequence on prompt line"
	}
	// Locate '>' prompt marker after optional leading spaces.
	sawPrompt := false
	var restSpans []styledSpan
	for _, sp := range firstSpans {
		if sawPrompt {
			restSpans = append(restSpans, sp)
			continue
		}
		for idx, r := range sp.text {
			if unicode.IsSpace(r) {
				continue
			}
			if r != '>' {
				return boxUnknown, nil, "prompt line does not start with '>'"
			}
			sawPrompt = true
			tail := sp.text[idx+utf8.RuneLen(r):]
			if tail != "" {
				restSpans = append(restSpans, styledSpan{text: tail, gray: sp.gray})
			}
			break
		}
	}
	if !sawPrompt {
		return boxUnknown, nil, "prompt line has no '>'"
	}
	var firstPlain strings.Builder
	hasNonSpace := false
	allGray := true
	for _, sp := range restSpans {
		firstPlain.WriteString(sp.text)
		for _, r := range sp.text {
			if !unicode.IsSpace(r) {
				hasNonSpace = true
				if !sp.gray {
					allGray = false
				}
			}
		}
	}
	lines := []string{strings.TrimPrefix(firstPlain.String(), " ")}
	for _, l := range inner[1:] {
		plain, unk := stripPlain(l)
		if unk {
			return boxUnknown, nil, "unknown escape sequence on continuation line"
		}
		lines = append(lines, strings.TrimPrefix(plain, "  "))
		if strings.TrimSpace(plain) != "" {
			hasNonSpace = true
			allGray = false
		}
	}
	if !hasNonSpace {
		return boxEmpty, nil, ""
	}
	if len(inner) == 1 && allGray {
		return boxEmpty, nil, ""
	}
	return boxDraft, lines, ""
}

// boxMatchesTyped reports whether the (possibly wrapped) plain text lines inside the agy input box equal want.
// At each wrap boundary, either one space in want was replaced by the wrap or the line wrapped mid-word.
func boxMatchesTyped(lines []string, want string) bool {
	if len(lines) == 0 {
		return false
	}
	rem := want
	for i, l := range lines {
		seg := strings.TrimRight(l, " ")
		if i > 0 {
			seg = strings.TrimLeft(seg, " ")
		} else {
			seg = strings.TrimLeft(seg, " ")
		}
		if seg == "" {
			continue
		}
		if i > 0 && len(rem) < len(want) && strings.HasPrefix(rem, " ") {
			rem = rem[1:]
		}
		if !strings.HasPrefix(rem, seg) {
			return false
		}
		rem = rem[len(seg):]
	}
	return rem == ""
}
