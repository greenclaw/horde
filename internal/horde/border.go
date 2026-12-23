package horde

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/greenclaw/horde/internal/repo"
)

// borderFile says which messages may cross between two agent-deck profiles. The owner installs it from another repository;
// horde never writes it, and names no profile, folder or project of its own. Tests override it and borderOwner, borderOS.
var (
	borderFile         = "/Library/Application Support/ClaudeCode/horde-shared-projects.json"
	borderOwner uint32 = 0 // root
	borderOS           = runtime.GOOS
)

// ownerWait is how long every window of the owner's stays open (owner, 2026-12-22: 90 s passed unseen in another window).
// The deadline of each command follows from it: the checks before, the writing or the delivery after. All stay under the 7
// minutes the usage lines ask the caller to give: a foreground Bash call past its timeout (2 minutes by default, 10 at
// most) goes on in the background, but stops where background tasks are switched off (Claude Code docs, 2026-12-22).
const (
	ownerWait   = 5 * time.Minute
	timeoutHint = "waits up to 5 minutes for the owner's click: run it with a timeout of 7 minutes"
)

// A crossing has one deadline: the checks, the owner's answer and the delivery wait share it, and crossReserve of it stays
// for the send after a late yes.
var (
	crossLimit   = ownerWait + 110*time.Second
	dialogLimit  = ownerWait
	crossReserve = 60 * time.Second
)

type border struct {
	Profile  string   `json:"protected_profile"`
	Dir      string   `json:"protected_dir"`
	MaxChars int      `json:"max_chars"`
	Projects []string `json:"shared_projects"` // main checkouts
}

// readBorder reads borderFile, which counts only when nobody but root can have written it: rejects a missing, unreadable
// or malformed file, a symlink or other non-regular borderFile, non-root ownership or group/world write bits on
// borderFile or its directory, and checks protected_profile, absolute non-root protected_dir, positive max_chars, and
// absolute shared_projects entries.
func readBorder() (border, error) {
	var b border
	for _, p := range []string{filepath.Dir(borderFile), borderFile} {
		fi, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return b, errors.New("it is missing")
		} else if err != nil {
			return b, errors.New("it cannot be read")
		}
		what := "it"
		if p != borderFile {
			what = "its directory"
		} else if !fi.Mode().IsRegular() {
			return b, errors.New("it is not a regular file")
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != borderOwner {
			return b, errors.New(what + " is not owned by root")
		}
		if fi.Mode().Perm()&0o022 != 0 {
			return b, errors.New(what + " is writable by group or others")
		}
	}
	data, err := os.ReadFile(borderFile)
	if err != nil {
		return b, errors.New("it cannot be read")
	}
	if err := json.Unmarshal(data, &b); err != nil {
		return b, fmt.Errorf("it is not the JSON object horde expects: %v", err)
	}
	switch {
	case b.Profile == "":
		return b, errors.New("protected_profile is missing")
	case !filepath.IsAbs(b.Dir) || filepath.Clean(b.Dir) == "/":
		return b, errors.New("protected_dir is missing or not an absolute directory")
	case b.MaxChars <= 0:
		return b, errors.New("max_chars is missing or not positive")
	case b.Projects == nil:
		return b, errors.New("shared_projects is missing")
	}
	for _, p := range b.Projects {
		if !filepath.IsAbs(p) {
			return b, errors.New("shared_projects holds an entry that is not an absolute path")
		}
	}
	return b, nil
}

// borderRefusal says why p's text may not cross from profile p.from to p.to, "" when it may. It is the one place with the
// border checks, all of them before anything is sent, in order: readBorder, protected profile, shared_projects,
// plainTitle, hiddenAt, max_chars, leakRefusal, then (leaving the protected profile only) namedAt on caller title and
// text, and askOwner. No answer holds the text, a finding or a path of the other side. Threat model: a careless agent,
// not a cheating one.
func borderRefusal(p tellPlan, deadline time.Time, stderr io.Writer) string {
	b, err := readBorder()
	if err != nil {
		return fmt.Sprintf("no message crosses agent-deck profiles without %s: %v", borderFile, err)
	}
	leaving := p.from == b.Profile
	if !leaving && p.to != b.Profile {
		return fmt.Sprintf("neither %s nor %s is the protected profile of %s", p.from, p.to, borderFile)
	}
	open, openProfile := p.caller, p.from // the session on the unprotected side
	if leaving {
		open, openProfile = p.target, p.to
	}
	if !b.shares(open.Path) {
		return fmt.Sprintf("the project of session %q (profile %s) is not in shared_projects of %s", open.Title, openProfile, borderFile)
	}
	if !plainTitle(p.caller.Title) || !plainTitle(p.target.Title) { // one leaves in the first line, both stand in the dialog
		return "the title of one of the two sessions is over 200 characters or holds a line break or another control character"
	}
	if line, r := hiddenAt(p.text); line > 0 {
		return fmt.Sprintf("line %d of the message holds an invisible or direction-changing character (U+%04X), which the owner and the receiver would not see: take it out", line, r)
	}
	if n := utf8.RuneCountInString(p.text); n > b.MaxChars {
		return fmt.Sprintf("the message has %d characters, max_chars of %s allows %d", n, borderFile, b.MaxChars)
	}
	if why := leakRefusal(p.signed(), deadline); why != "" {
		return why
	}
	if !leaving {
		return ""
	}
	inTitle, err := b.namedAt(p.caller.Title)
	line, err2 := b.namedAt(p.text)
	switch {
	case err != nil || err2 != nil:
		return fmt.Sprintf("cannot check the message for paths under protected_dir: %v", errors.Join(err, err2))
	case inTitle > 0:
		return fmt.Sprintf("the title of the calling session, which the first line tells, names a path under protected_dir of %s", borderFile)
	case line > 0:
		return fmt.Sprintf("line %d of the message names a path under protected_dir of %s", line, borderFile)
	}
	caption := fmt.Sprintf("From: %s (profile %s)\nTo: %s (profile %s)\n%d characters, %d lines: scroll to read all of it.",
		p.caller.Title, p.from, p.target.Title, p.to, utf8.RuneCountInString(p.text), 1+strings.Count(p.text, "\n"))
	if err := askOwner(stderr, "session "+p.caller.Title, "May this message leave the protected agent-deck profile?", caption, p.text, dialogLimit, crossReserve, deadline); err != nil {
		return fmt.Sprintf("the owner did not say yes to this message: %v", err)
	}
	return ""
}

// plainTitle: at most 200 characters, one line, no control or invisible formatting character (a direction mark reorders
// the line).
func plainTitle(title string) bool {
	return utf8.RuneCountInString(title) <= 200 && !strings.ContainsFunc(title, func(r rune) bool {
		return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) || hidden(r)
	})
}

// joiners are the invisible characters ordinary emoji need: the zero width joiner and the text and emoji styles.
const joiners = "\u200d\ufe0e\ufe0f"

// hidden tells whether r shows nothing or reorders what is around it: such text reaches a model but not the owner's eye.
func hidden(r rune) bool {
	return !strings.ContainsRune("\t\r\n"+joiners, r) && unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp,
		unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// hiddenAt is the first line of text with a hidden character and that character, 0 when there is none.
func hiddenAt(text string) (int, rune) {
	i := strings.IndexFunc(text, hidden)
	if i < 0 {
		return 0, 0
	}
	r, _ := utf8.DecodeRuneInString(text[i:])
	return 1 + strings.Count(text[:i], "\n"), r
}

// shares tells whether path lies in a shared main checkout or a worktree of it, by the git directory it belongs to, read
// from the .git entry and not by a git process, which GIT_DIR in the environment would mislead.
func (b border) shares(path string) bool {
	main, _ := repo.MainCheckout(repo.RealPath(path)) // its second answer (a .horde/ there) does not matter here
	for _, p := range b.Projects {
		if main != "" && repo.SamePath(main, p) {
			return true
		}
	}
	return false
}

// leakRefusal runs gitleaks on text. An allow comment in the text, a config or an ignore file in the working directory and
// a config in the environment each switched it off, and its default exit 1 means a finding or a failure (gitleaks 8.30.1,
// 2026-12-22): so a flag, an empty directory, a cleaned environment and an exit code of its own. Its output is dropped.
func leakRefusal(text string, deadline time.Time) string {
	const found = 9
	dir, err := os.MkdirTemp("", "horde-border-")
	if err != nil {
		return "the gitleaks check did not run: no temporary directory"
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gitleaks", "stdin", "--no-banner", "--redact", "--ignore-gitleaks-allow", "--exit-code", strconv.Itoa(found))
	cmd.Dir, cmd.Stdin, cmd.WaitDelay = dir, strings.NewReader(text), time.Second
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "GITLEAKS_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	err = cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return ""
	case errors.Is(err, exec.ErrNotFound):
		return "the gitleaks check did not run: gitleaks is not installed"
	case errors.As(err, &ee) && ee.ExitCode() == found:
		return "gitleaks found a secret in the message"
	case errors.As(err, &ee):
		return fmt.Sprintf("the gitleaks check failed (exit code %d)", ee.ExitCode())
	}
	return "the gitleaks check failed"
}

// namedAt is the first line of text that names protected_dir or a path under it, 0 when none does: the directory as
// written and with symlinks resolved, absolute or from ~, ~user, $HOME or ${HOME}, in any case (macOS file names ignore it),
// also when the line quotes, escapes or percent-encodes parts of it or holds // or /./.
// ponytail: a path through .. or another variable passes; the owner reads the text after this check.
func (b border) namedAt(text string) (int, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return 0, err
	}
	var names []string
	for _, d := range []string{filepath.Clean(b.Dir), repo.RealPath(b.Dir)} {
		names = append(names, regexp.QuoteMeta(d))
		for _, h := range []string{filepath.Clean(home), repo.RealPath(home)} {
			if rel, err := filepath.Rel(h, d); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
				for _, v := range []string{"~", "~" + filepath.Base(h), "$HOME", "${HOME}"} {
					names = append(names, regexp.QuoteMeta(filepath.Join(v, rel)))
				}
			}
		}
	}
	re, err := regexp.Compile("(?i)(?:" + strings.Join(names, "|") + `)(?:$|[^\p{L}\p{N}_-])`)
	if err != nil {
		return 0, err
	}
	for i, line := range strings.Split(text, "\n") {
		if re.MatchString(line) || re.MatchString(plainPath(line)) {
			return i + 1, nil
		}
	}
	return 0, nil
}

var percentRe, slashRe = regexp.MustCompile("%[0-9a-fA-F]{2}"), regexp.MustCompile("/(\\.?/)+")

// plainPath is line with percent codes decoded, quotes, backslashes and joiners dropped, and // and /./ read as one slash.
func plainPath(line string) string {
	line = percentRe.ReplaceAllStringFunc(line, func(c string) string {
		n, _ := strconv.ParseUint(c[1:], 16, 8)
		return string([]byte{byte(n)})
	})
	return slashRe.ReplaceAllString(strings.Map(func(r rune) rune {
		if strings.ContainsRune("\"'`\\"+joiners, r) {
			return -1
		}
		return r
	}, line), "/")
}

// borderDialog shows argv (title, caption, text, seconds) in a macOS alert and prints yes, no or timeout. The text is an
// argument, never part of the script, in a scrolling view: display dialog has none. No comes first, so it is the
// default. Only a click reaches Yes: it takes no keyboard focus (Tab and Space) and no shortcut; and a Yes as the window
// comes up (1.5 s from the call, about a second of it visible) is a click meant for something else: early, not a yes. It
// shows on every desktop and over a full-screen app (NSWindow.h: NSWindowCollectionBehaviorCanJoinAllSpaces = 1 << 0,
// FullScreenAuxiliary = 1 << 8), and one sound tells that it is there.
const borderDialog = `
ObjC.import('Cocoa');
function run(argv) {
  const app = $.NSApplication.sharedApplication;
  app.setActivationPolicy($.NSApplicationActivationPolicyAccessory);
  const alert = $.NSAlert.alloc.init;
  alert.messageText = argv[0];
  alert.informativeText = argv[1];
  alert.addButtonWithTitle('No');
  alert.addButtonWithTitle('Yes');
  const frame = $.NSMakeRect(0, 0, 640, 360);
  const scroll = $.NSScrollView.alloc.initWithFrame(frame);
  scroll.hasVerticalScroller = true;
  scroll.autohidesScrollers = false;
  const view = $.NSTextView.alloc.initWithFrame(frame);
  view.string = argv[2];
  view.editable = false;
  view.font = $.NSFont.userFixedPitchFontOfSize(12);
  scroll.documentView = view;
  alert.accessoryView = scroll;
  alert.window.level = Number($.NSFloatingWindowLevel);
  alert.window.collectionBehavior = (1 << 0) | (1 << 8);
  alert.layout;
  const no = alert.buttons.objectAtIndex(0), yes = alert.buttons.objectAtIndex(1);
  yes.keyEquivalent = '';
  yes.refusesFirstResponder = true;
  alert.window.initialFirstResponder = no;
  app.activateIgnoringOtherApps(true);
  app.performSelectorWithObjectAfterDelayInModes('abortModal', $(), Number(argv[3]), $([$.NSModalPanelRunLoopMode]));
  $.NSSound.soundNamed('Glass').play;
  const start = Date.now();
  const answer = Number(alert.runModal);
  if (answer === 1001 && Date.now() - start < 1500) return 'early';
  return answer === 1001 ? 'yes' : answer === 1000 ? 'no' : answer === -1001 ? 'timeout' : 'other ' + answer;
}
`

// askOwner is nil only when the owner pressed Yes in a macOS dialog that shows the whole text: outside the terminal, since
// an agent can type into any tmux pane. No answer within limit, a closed dialog, no GUI session and any error are a no; so
// is a deadline that leaves less than limit and reserve, the time the caller needs after a late yes. Before the wait one line
// on stderr says that the window is open, who asks and until when.
func askOwner(stderr io.Writer, who, title, caption, text string, limit, reserve time.Duration, deadline time.Time) error {
	switch {
	case borderOS != "darwin":
		return errors.New("the dialog needs macOS")
	case !utf8.ValidString(title + caption + text):
		return errors.New("the text is not valid UTF-8, the dialog would show another one")
	case time.Until(deadline) < limit+reserve:
		return errors.New("the checks left too little time to ask")
	}
	// the dialog ends itself at limit; the context is for one that does not
	ctx, cancel := context.WithTimeout(context.Background(), limit+3*time.Second)
	defer cancel()
	fmt.Fprintf(stderr, "horde: a window is open for the owner (asked by %s), waiting for their click until %s\n", who, time.Now().Add(limit).Format("15:04:05"))
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", borderDialog, "--",
		title, caption, text, strconv.Itoa(int(limit.Seconds())))
	cmd.Stdout, cmd.WaitDelay = &out, time.Second
	err := cmd.Run()
	switch answer := strings.TrimSpace(out.String()); {
	case ctx.Err() != nil || err == nil && answer == "timeout":
		return fmt.Errorf("no answer within %s", limit)
	case err != nil:
		return errors.New("the dialog failed")
	case answer == "yes":
		return nil
	case answer == "no":
		return errors.New("the answer was No")
	case answer == "early":
		return errors.New("Yes was pressed the moment the dialog came up, which does not count: run the command again")
	}
	return errors.New("the dialog gave no clear answer")
}
