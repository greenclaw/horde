package deck

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/greenclaw/horde/internal/repo"
)

// AgyTimers bound one SendAgy.
type AgyTimers struct {
	Wait   time.Duration // how long an input box may be missing before the send gives up
	Render time.Duration // how long agy may take to show the typed line, and to take it out of the box after Enter
	Every  time.Duration // between two looks at the pane
	Lock   time.Duration // how long another send to the same session is waited for
}

// AgyTiming is a variable for tests that must see a wait run out.
var AgyTiming = AgyTimers{Wait: 20 * time.Second, Render: 5 * time.Second, Every: 200 * time.Millisecond, Lock: time.Minute}

// AgyDraft is SendAgy's reason when somebody's text stands in the input box.
const AgyDraft = "the input box holds text"

// SendAgy types msg, folded into one line (a line break would be an Enter), into the tmux pane of an Antigravity
// session and presses Enter in a second tmux call. The state is one of
//   - "failed": nothing of msg was typed. The box holds text (AgyDraft), or for AgyTiming.Wait there was no input box
//     to type into: a menu, a question, a dialog, a session still starting, or a pane in a tmux mode (somebody
//     scrolled back; the mode swallows keys and horde never leaves it).
//   - "uncertain": msg was typed or may have been, and either got no Enter (the box did not hold exactly that line, a
//     menu opened, the pane went into a mode), or after it still stood in the box, alone or with other text, or no box could be read.
//   - "submitted", without a reason: agy took the line out of the box. A working agy queues it. This is no proof that
//     agy acted on it; the caller has its own.
//
// Between the last look and the key, some milliseconds stay open: a key or dialog of that moment is not noticed.
//
// One send at a time per tmux session (a lock file in the data directory). That file also keeps the last line typed:
// found again alone in the box, without its Enter or put back there by an Esc in a working agy, it is horde's own and
// no draft, so the next send submits it first. Not a slash command: its caller has already said that it did not run.
//
// What the screen looks like was read from agy 1.6.2 (2026-12-25). A new version breaks this when it changes the box
// (two full-width rules of ─ with a "> " line between them), the grey (SGR 90 or 2) of the placeholder, the ● of the
// background task panel or the ↑/↓ hint of a menu under the box. A box it cannot find or read is never typed into.
func SendAgy(s DeckSession, msg string) (state, reason string) {
	return sendAgy(s, msg, AgyTiming.Wait)
}

// SendAgyNow is SendAgy without the wait for an input box, for a caller that comes again by itself.
func SendAgyNow(s DeckSession, msg string) (state, reason string) { return sendAgy(s, msg, 0) }

func sendAgy(s DeckSession, msg string, wait time.Duration) (state, reason string) {
	line := foldSpaces(msg)
	if line == "" {
		return "failed", "empty message"
	}
	if s.Profile == "" {
		return "failed", fmt.Sprintf("agent-deck session %s names no profile", s.ID)
	}
	name, err := TmuxSession(s.Profile, s.ID)
	if err != nil {
		return "failed", foldSpaces(err.Error())
	}
	if name == "" {
		return "failed", fmt.Sprintf("agent-deck names no tmux session for %s", s.ID)
	}
	lock, err := lockAgy(name)
	if err != nil {
		return "failed", foldSpaces(err.Error())
	}
	defer lock.Close() // which unlocks it
	own, err := readOwnLine(lock)
	if err != nil {
		return "failed", foldSpaces(err.Error())
	}
	typed := false
	for deadline := time.Now().Add(wait); ; time.Sleep(AgyTiming.Every) {
		box := lookAgy(name, own)
		if !box.empty() && !box.holds(own) {
			return "failed", AgyDraft
		}
		if box.why != "" {
			if !time.Now().Before(deadline) {
				return "failed", box.why
			}
			continue
		}
		if box.empty() {
			break
		}
		if own == line {
			typed = true
			break
		}
		if strings.HasPrefix(own, "/") { // reported as not run: only its own repeat may run it now
			return "failed", "the input box holds horde's own " + own + ", which got no Enter: clear it there, or give that command again"
		}
		// another line of horde's own
		if state, reason := enterAgy(name, own); state != "submitted" {
			return "failed", "an earlier line of horde's stands in the input box: " + reason
		}
		own = ""
	}
	if !typed {
		if err := writeOwnLine(lock, line); err != nil {
			return "failed", foldSpaces(err.Error())
		}
		if _, err := repo.DoneRunEnv(tmuxEnv(), ".", "tmux", "-u", "send-keys", "-l", "-t", "="+name+":", "--", line); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) || errors.Is(err, exec.ErrNotFound) { // tmux itself said no
				return "failed", foldSpaces(err.Error())
			}
			return "uncertain", foldSpaces(err.Error())
		}
	}
	return enterAgy(name, line)
}

// enterAgy presses Enter once the box holds exactly line, and looks until line is out of it.
func enterAgy(name, line string) (state, reason string) {
	for deadline := time.Now().Add(AgyTiming.Render); ; time.Sleep(AgyTiming.Every) {
		box := lookAgy(name, line)
		if box.why == "" && box.holds(line) {
			break
		}
		if time.Now().Before(deadline) {
			continue
		}
		switch {
		case box.why != "":
			return "uncertain", "typed, no Enter: " + box.why
		case box.empty():
			return "uncertain", "typed, no Enter: the line did not appear in the input box"
		}
		return "uncertain", "typed, no Enter: the input box holds other text" // never that text: reasons are stored
	}
	if err := TmuxSendKey(name, "Enter"); err != nil {
		return "uncertain", "typed, Enter failed: " + foldSpaces(err.Error())
	}
	for deadline := time.Now().Add(AgyTiming.Render); ; time.Sleep(AgyTiming.Every) {
		box := lookAgy(name, line)
		if box.why == "" && !box.contains(line) {
			return "submitted", ""
		}
		if !time.Now().Before(deadline) {
			if box.why != "" { // a dialog may have eaten the Enter and hide the line
				return "uncertain", "after Enter: " + box.why
			}
			return "uncertain", "the line still stands in the input box after Enter"
		}
	}
}

// agyBox is one look at the pane.
type agyBox struct {
	why  string   // why nothing may be typed or entered now; empty when the box is certain
	text []string // the box's lines without prompt and placeholder; nil when it is empty or not found
}

func (b agyBox) empty() bool { return b.text == nil }

// holds: the box's text, wrapped by agy at a space (which it drops) or inside a long word, is line and nothing else.
func (b agyBox) holds(line string) bool {
	if line == "" || b.text == nil {
		return false
	}
	rest := line
	for _, t := range b.text {
		var ok bool
		if rest, ok = strings.CutPrefix(strings.TrimPrefix(rest, " "), strings.TrimSpace(t)); !ok {
			return false
		}
	}
	return rest == ""
}

// contains: line stands in the box, maybe with other text around it. Spaces do not count: agy wraps at them.
func (b agyBox) contains(line string) bool {
	bare := func(s string) string { return strings.Join(strings.Fields(s), "") }
	return strings.Contains(bare(strings.Join(b.text, "")), bare(line))
}

// lookAgy reads the pane once. line is what the box is expected to hold: under a slash command agy shows its
// completions, which Enter passes; under anything else such a list is a menu.
func lookAgy(name, line string) agyBox {
	mode, err := repo.DoneRunEnv(tmuxEnv(), ".", "tmux", "-u", "display-message", "-p", "-t", "="+name+":", "#{pane_in_mode}")
	if err != nil {
		return agyBox{why: foldSpaces(err.Error())}
	}
	pane, err := repo.DoneRunEnv(tmuxEnv(), ".", "tmux", "-u", "capture-pane", "-e", "-p", "-t", "="+name+":")
	if err != nil {
		return agyBox{why: foldSpaces(err.Error())}
	}
	box := parseAgyBox(pane, strings.HasPrefix(line, "/"))
	if mode = strings.TrimSpace(mode); mode != "0" {
		box.why = "the pane is in a tmux mode (somebody scrolled back)"
	}
	return box
}

// agyBelow is how many lines under the box may be something unknown: the status bar (a command of the user's own
// settings prints it) and a hint such as "press esc again to rewind". The smallest menu seen there had six.
const agyBelow = 3

// parseAgyBox finds the input box in a capture with escapes: the lowest two rules of one width with a "> " line right
// under the first. Under it agy may draw a panel of background tasks closed by a third rule, the status bar, and, with
// the box still drawn and empty, a menu that has the keyboard (/model, /permissions).
func parseAgyBox(pane string, slash bool) agyBox {
	lines := strings.Split(pane, "\n")
	top, bottom := -1, -1
	for i := len(lines) - 1; i >= 0; i-- {
		w := agyRule(lines[i])
		if w == 0 {
			continue
		}
		if bottom >= 0 && w == agyRule(lines[bottom]) && strings.HasPrefix(agyPlain(lines[i+1]), ">") {
			top = i
			break
		}
		bottom = i
	}
	if top < 0 {
		return agyBox{why: "no input box on the screen"}
	}
	var box agyBox
	cells, ok := agyCells(strings.Join(lines[top+1:bottom], "\n"))
	if !ok {
		return agyBox{why: "the input box cannot be read: an unknown escape sequence in it"}
	}
	var text strings.Builder
	draft := false
	for _, c := range cells[1:] { // after the prompt
		text.WriteRune(c.r)
		draft = draft || !c.grey && !unicode.IsSpace(c.r)
	}
	if draft {
		box.text = strings.Split(text.String(), "\n")
	}
	unknown := 0
	for _, l := range lines[bottom+1:] {
		p := strings.TrimSpace(agyPlain(l))
		switch {
		case p == "" && !strings.Contains(l, "\x1b]") || strings.HasPrefix(p, "●") || agyRule(l) > 0:
		case strings.Contains(p, "↑/↓") && !(slash && strings.Contains(p, "Complete")):
			box.why = "a menu is open under the input box"
			return box
		case strings.Contains(p, "↑/↓"):
			return box
		default:
			unknown++
		}
	}
	if unknown > agyBelow {
		box.why = "something is open under the input box"
	}
	return box
}

// agyRule is the width of a line that is one rule of ─ from the first column on, else 0. The model picker draws a
// short indented one.
func agyRule(line string) int {
	p := strings.TrimRight(agyPlain(line), " ")
	if n := utf8.RuneCountInString(p); n >= 20 && strings.Trim(p, "─") == "" {
		return n
	}
	return 0
}

// agyPlain is the line without its colours, up to another escape sequence.
func agyPlain(line string) string {
	cells, _ := agyCells(line)
	var b strings.Builder
	for _, c := range cells {
		b.WriteRune(c.r)
	}
	return b.String()
}

type agyCell struct {
	r    rune
	grey bool
}

// agyCells splits a capture into runes, each with whether it is grey, the colour of agy's placeholder. tmux carries a
// colour over a line break. ok is false on an escape sequence other than a colour.
func agyCells(s string) (cells []agyCell, ok bool) {
	black, dim := false, false
	for s != "" {
		if seq, found := strings.CutPrefix(s, "\x1b["); found {
			end := strings.IndexFunc(seq, func(r rune) bool { return r != ';' && !unicode.IsDigit(r) })
			if end < 0 || seq[end] != 'm' {
				return cells, false
			}
			codes := strings.Split(seq[:end], ";")
			for i := 0; i < len(codes); i++ {
				n, _ := strconv.Atoi(codes[i]) // an empty code is 0
				switch {
				case n == 0:
					black, dim = false, false
				case n == 2:
					dim = true
				case n == 22:
					dim = false
				case n == 38 || n == 48:
					if n == 38 {
						black = false
					}
					if i+1 < len(codes) && codes[i+1] == "5" {
						i += 2
					} else {
						i += 4
					}
				case n >= 30 && n <= 39 || n >= 90 && n <= 97:
					black = n == 90
				}
			}
			s = seq[end+1:]
			continue
		}
		r, size := utf8.DecodeRuneInString(s)
		if r == '\x1b' {
			return cells, false
		}
		if r != '\r' {
			cells = append(cells, agyCell{r, black || dim})
		}
		s = s[size:]
	}
	return cells, true
}

func foldSpaces(s string) string { return strings.Join(strings.Fields(s), " ") }

// lockAgy opens and locks the session's file in the data directory. Closing it unlocks it.
// ponytail: one file of a few bytes per tmux session stays behind; sweep them if they ever count.
func lockAgy(tmuxName string) (*os.File, error) {
	data, err := repo.DataDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(data, "typing")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(tmuxName))
	f, err := os.OpenFile(filepath.Join(dir, hex.EncodeToString(sum[:8])), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(AgyTiming.Lock); ; time.Sleep(25 * time.Millisecond) {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", f.Name(), err)
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, fmt.Errorf("another send to this session did not end within %s", AgyTiming.Lock)
		}
	}
}

func readOwnLine(f *os.File) (string, error) {
	data, err := io.ReadAll(io.NewSectionReader(f, 0, 1<<20))
	return string(data), err
}

func writeOwnLine(f *os.File, line string) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.WriteAt([]byte(line), 0)
	return err
}
