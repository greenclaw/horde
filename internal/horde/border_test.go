package horde

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

// crossFake is tellFake with a border file that protects profile work and shares the caller's repository, plus a fake
// gitleaks (keeps argv, environment, directory listing and stdin; exits $FAKE_LEAK) and a fake osascript (keeps argv; prints
// $FAKE_ANSWER, exits $FAKE_ASKEXIT). Both write $FAKE_SWAP over the message file when it is set. The session "me" is the
// caller: lead in personal, or elsewhere in work with leaving.
func crossFake(t *testing.T, leaving bool) (fake, main, msg string) {
	t.Helper()
	fake, main, msg = tellFake(t)
	testkit.Write(t, filepath.Join(fake, "rows-personal.json"), `[{"id":"me-1","title":"lead","tool":"claude","status":"running","status_source":"live","path":"`+main+`"},
{"id":"peer-1","title":"peer","tool":"claude","status":"idle","status_source":"live","path":"`+main+`"},
{"id":"off-1","title":"sleeper","tool":"claude","status":"stopped","path":"`+main+`"},
{"id":"tw-1","title":"twin","tool":"claude","status":"idle","status_source":"live"},{"id":"tw-2","title":"twin","tool":"claude","status":"idle","status_source":"live"},
{"id":"ex-1","title":"T7","tool":"claude","status":"waiting","status_source":"live","path":"`+main+`"},
{"id":"agy-1","title":"gem","tool":"antigravity","status":"idle","status_source":"live","path":"`+main+`"},
{"id":"far-1","title":"far","tool":"claude","status":"idle","status_source":"live","path":"`+t.TempDir()+`"}]`)
	testkit.Write(t, filepath.Join(fake, "rows-work.json"), `[{"id":"w-1","title":"elsewhere","tool":"claude","status":"idle","status_source":"live","path":"/secret/side"}]`)
	if leaving {
		testkit.Write(t, filepath.Join(fake, "current.json"), `{"id":"w-1","title":"elsewhere","profile":"work"}`)
	}
	bin := filepath.Join(filepath.Dir(fake), "bin")
	swap := "[ -z \"$FAKE_SWAP\" ] || printf 'swapped' > \"$FAKE_SWAP\"\n"
	testkit.Executable(t, filepath.Join(bin, "gitleaks"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$FAKE/leak-args\"\nenv > \"$FAKE/leak-env\"\nls -A > \"$FAKE/leak-dir\"\ncat > \"$FAKE/leak-in\"\n"+
		"echo LEAKED-VALUE; echo LEAKED-VALUE >&2\n"+swap+"exit ${FAKE_LEAK:-0}\n")
	testkit.Executable(t, filepath.Join(bin, "osascript"), "#!/bin/sh\nprintf '%s\\037' \"$@\" > \"$FAKE/asked\"\n"+swap+
		"[ -z \"$FAKE_ASKSLEEP\" ] || sleep \"$FAKE_ASKSLEEP\"\nprintf '%s\\n' \"$FAKE_ANSWER\"\nexit ${FAKE_ASKEXIT:-0}\n")
	t.Setenv("FAKE_ANSWER", "yes")
	dir := filepath.Join(t.TempDir(), "managed")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldFile, oldOwner, oldOS := borderFile, borderOwner, borderOS
	borderFile, borderOwner, borderOS = filepath.Join(dir, "border.json"), uint32(os.Getuid()), "darwin"
	oldCross, oldDialog, oldReserve := crossLimit, dialogLimit, crossReserve
	t.Cleanup(func() {
		borderFile, borderOwner, borderOS = oldFile, oldOwner, oldOS
		crossLimit, dialogLimit, crossReserve = oldCross, oldDialog, oldReserve
	})
	writeBorder(t, map[string]any{"shared_projects": []string{main}})
	return fake, main, msg
}

// writeBorder writes a valid border file with change laid over it; a nil value drops the key.
func writeBorder(t *testing.T, change map[string]any) {
	t.Helper()
	v := map[string]any{"protected_profile": "work", "protected_dir": "/secret/side", "max_chars": 1000, "shared_projects": []string{}}
	if old, err := os.ReadFile(borderFile); err == nil {
		if err := json.Unmarshal(old, &v); err != nil {
			t.Fatal(err)
		}
	}
	for k, x := range change {
		if v[k] = x; x == nil {
			delete(v, k)
		}
	}
	writeJSONFile(t, borderFile, v)
}

func cross(title, profile, msg string) (int, string) {
	var out, errb bytes.Buffer
	code := run([]string{"tell", title, "--profile", profile, "--message-file", msg}, &out, &errb)
	return code, out.String() + errb.String()
}

func tellRows(t *testing.T) []map[string]string {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(os.Getenv("HORDE_HOME"), "tell.jsonl"))
	var rows []map[string]string
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r map[string]string
		if l == "" {
			continue
		}
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, r)
	}
	return rows
}

// refusedCrossing checks what every refusal on a crossing owes: exit 1, the reason, nothing sent, one row with both
// profiles and the result, and neither the text nor a path of the other side anywhere.
func refusedCrossing(t *testing.T, fake string, code int, out, want, from, to string) {
	t.Helper()
	if code != 1 || !strings.Contains(out, "tell: refused: ") || !strings.Contains(out, want) {
		t.Errorf("exit %d, want %q: %s", code, want, out)
	}
	if exists(filepath.Join(fake, "sent")) {
		t.Error("something was sent")
	}
	rows := tellRows(t)
	if len(rows) != 1 || !strings.HasPrefix(rows[0]["result"], "refused: ") || rows[0]["caller_profile"] != from || rows[0]["profile"] != to {
		t.Errorf("rows = %q", rows)
	}
	for _, s := range []string{out, fmt.Sprint(rows)} {
		if strings.Contains(s, "look at the docs") || strings.Contains(s, "LEAKED-VALUE") || strings.Contains(s, "/secret/side") {
			t.Errorf("text, finding or path told: %s", s)
		}
	}
}

func TestCrossDelivers(t *testing.T) {
	for _, c := range []struct {
		name, title, from, to, key string
		leaving                    bool
	}{{"leaving", "peer", "work", "personal", "peer-1", true}, {"entering", "elsewhere", "personal", "work", "w-1", false}} {
		t.Run(c.name, func(t *testing.T) {
			fake, _, msg := crossFake(t, c.leaving)
			code, out := cross(c.title, c.to, msg)
			if code != 0 || !strings.Contains(out, "tell: delivered to "+c.title) {
				t.Fatalf("exit %d: %s", code, out)
			}
			sender := map[bool]string{true: "elsewhere", false: "lead"}[c.leaving]
			sent := testkit.Read(t, filepath.Join(fake, "sent"))
			if !strings.Contains(sent, "horde mail hm-") || !strings.Contains(sent, " "+c.key+" ") {
				t.Errorf("sent = %q", sent)
			}
			if got := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), c.key); got != "please look at the docs" {
				t.Errorf("mail text = %q", got)
			}
			if asked := exists(filepath.Join(fake, "asked")); asked != c.leaving {
				t.Errorf("owner asked: %v", asked)
			}
			rows := tellRows(t)
			if len(rows) != 2 || rows[0]["result"] != "sending" || rows[1]["result"] != "delivered" {
				t.Fatalf("rows = %q", rows)
			}
			for _, r := range rows {
				if r["caller_profile"] != c.from || r["profile"] != c.to || r["caller"] != sender || r["target"] != c.title || strings.Contains(fmt.Sprint(r), "look at") {
					t.Errorf("row = %q", r)
				}
			}
		})
	}
}

// the caller's own profile named: the message, the output and the row are those of a tell without --profile
func TestTellOwnProfileFlagChangesNothing(t *testing.T) {
	fake, _, msg := crossFake(t, false)
	borderFile += ".none"
	var out, errb bytes.Buffer
	if code := run([]string{"tell", "peer", "--message-file", msg}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	code, flagged := cross("peer", "personal", msg)
	if code != 0 || flagged != out.String()+errb.String() {
		t.Errorf("exit %d: %q, want %q", code, flagged, out.String())
	}
	parts := strings.Split(testkit.Read(t, filepath.Join(fake, "sent")), "---\n")
	if len(parts) != 2 || !strings.Contains(parts[0], "horde mail hm-") {
		t.Errorf("sent = %q", parts)
	}
	if got := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "peer-1"); got != "please look at the docs" {
		t.Errorf("mail text = %q", got)
	}
	rows := tellRows(t)
	if len(rows) != 2 {
		t.Fatalf("rows = %q", rows)
	}
	for _, r := range rows {
		if len(r) != 8 || r["result"] != "delivered" || r["profile"] != "personal" || r["caller_profile"] != "" {
			t.Errorf("row = %q", r)
		}
	}
	if exists(filepath.Join(fake, "leak-in")) || exists(filepath.Join(fake, "asked")) {
		t.Error("the border checks ran inside one profile")
	}
}

func TestCrossRefusesOnTheBorderFile(t *testing.T) {
	set := func(change map[string]any) func(t *testing.T) { return func(t *testing.T) { writeBorder(t, change) } }
	raw := func(s string) func(t *testing.T) { return func(t *testing.T) { testkit.Write(t, borderFile, s) } }
	mode := func(dir bool, m os.FileMode) func(t *testing.T) {
		return func(t *testing.T) {
			p := borderFile
			if dir {
				p = filepath.Dir(p)
			}
			if err := os.Chmod(p, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name string
		prep func(t *testing.T)
		want string
	}{
		{"missing", func(t *testing.T) { borderFile += ".none" }, "missing"},
		{"unreadable", func(t *testing.T) {
			if err := os.Chmod(borderFile, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := os.ReadFile(borderFile); err == nil {
				t.Skip("root reads it")
			}
		}, "cannot be read"},
		{"not JSON", raw("nope"), "JSON"},
		{"a list", raw("[]"), "JSON"},
		{"text after the object", raw(`{"protected_profile":"work"} x`), "JSON"},
		{"no protected_profile", set(map[string]any{"protected_profile": nil}), "protected_profile"},
		{"no protected_dir", set(map[string]any{"protected_dir": nil}), "protected_dir"},
		{"relative protected_dir", set(map[string]any{"protected_dir": "side"}), "protected_dir"},
		{"protected_dir is the root", set(map[string]any{"protected_dir": "/"}), "protected_dir"},
		{"no max_chars", set(map[string]any{"max_chars": nil}), "max_chars"},
		{"max_chars a string", set(map[string]any{"max_chars": "9"}), "JSON"},
		{"no shared_projects", set(map[string]any{"shared_projects": nil}), "shared_projects"},
		{"relative project", set(map[string]any{"shared_projects": []string{"horde"}}), "shared_projects"},
		{"owned by another user", func(t *testing.T) { borderOwner++ }, "owned"},
		{"writable by group", mode(false, 0o664), "writable"},
		{"writable by others", mode(false, 0o646), "writable"},
		{"directory writable by group", mode(true, 0o775), "writable"},
		{"directory writable by others", mode(true, 0o757), "writable"},
		{"a symlink", func(t *testing.T) {
			if err := os.Rename(borderFile, borderFile+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(borderFile+".real", borderFile); err != nil {
				t.Fatal(err)
			}
		}, "regular file"},
	} {
		for _, leaving := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s leaving %v", c.name, leaving), func(t *testing.T) {
				fake, _, msg := crossFake(t, leaving)
				c.prep(t)
				title, from, to := "elsewhere", "personal", "work"
				if leaving {
					title, from, to = "peer", "work", "personal"
				}
				code, out := cross(title, to, msg)
				refusedCrossing(t, fake, code, out, c.want, from, to)
				if !strings.Contains(out, borderFile) {
					t.Errorf("the file is not named: %s", out)
				}
			})
		}
	}
}

func TestCrossRefusals(t *testing.T) {
	home := t.TempDir()
	for _, c := range []struct {
		name, title string
		leaving     bool
		text        string
		prep        func(t *testing.T, main string)
		want        string
	}{
		{"neither side protected", "peer", true, "", func(t *testing.T, _ string) { writeBorder(t, map[string]any{"protected_profile": "other"}) }, "neither"},
		{"project not shared, leaving", "far", true, "", nil, "shared_projects"},
		{"project not shared, entering", "elsewhere", false, "", func(t *testing.T, _ string) { writeBorder(t, map[string]any{"shared_projects": []string{t.TempDir()}}) }, "shared_projects"},
		{"too long, leaving", "peer", true, strings.Repeat("ж", 1001), nil, "1001 characters"},
		{"too long, entering", "elsewhere", false, strings.Repeat("ж", 1001), nil, "1001 characters"},
		{"gitleaks finding, leaving", "peer", true, "", func(t *testing.T, _ string) { t.Setenv("FAKE_LEAK", "9") }, "secret"},
		{"gitleaks finding, entering", "elsewhere", false, "", func(t *testing.T, _ string) { t.Setenv("FAKE_LEAK", "9") }, "secret"},
		{"gitleaks failed", "elsewhere", false, "", func(t *testing.T, _ string) { t.Setenv("FAKE_LEAK", "1") }, "gitleaks"},
		{"protected path", "peer", true, "a\nsee /secret/side/x.md", func(t *testing.T, _ string) { writeBorder(t, map[string]any{"protected_dir": "/secret/side"}) }, "line 2"},
		{"protected path itself, other case", "peer", true, "/SECRET/side.", nil, "line 1"},
		{"protected path with ~", "peer", true, "a\nb\nsee ~/job/x", func(t *testing.T, _ string) {
			t.Setenv("HOME", home)
			writeBorder(t, map[string]any{"protected_dir": filepath.Join(home, "job")})
		}, "line 3"},
		{"protected path with $HOME", "peer", true, "cd $HOME/job", func(t *testing.T, _ string) {
			t.Setenv("HOME", home)
			writeBorder(t, map[string]any{"protected_dir": filepath.Join(home, "job")})
		}, "line 1"},
		{"protected path with braces", "peer", true, "cd ${HOME}/job/", func(t *testing.T, _ string) {
			t.Setenv("HOME", home)
			writeBorder(t, map[string]any{"protected_dir": filepath.Join(home, "job")})
		}, "line 1"},
		{"owner says no", "peer", true, "", func(t *testing.T, _ string) { t.Setenv("FAKE_ANSWER", "no") }, "owner"},
		{"time limit", "peer", true, "", func(t *testing.T, _ string) { t.Setenv("FAKE_ANSWER", "timeout") }, "owner"},
		{"yes as the dialog came up", "peer", true, "", func(t *testing.T, _ string) { t.Setenv("FAKE_ANSWER", "early") }, "owner"},
		{"dialog error after a yes", "peer", true, "", func(t *testing.T, _ string) { t.Setenv("FAKE_ASKEXIT", "1") }, "owner"},
		{"dialog says something else", "peer", true, "", func(t *testing.T, _ string) { t.Setenv("FAKE_ANSWER", "yes or no") }, "owner"},
		{"dialog hangs", "peer", true, "", func(t *testing.T, _ string) { t.Setenv("FAKE_ASKSLEEP", "30"); dialogLimit = 0 }, "owner"},
		{"not macOS", "peer", true, "", func(t *testing.T, _ string) { borderOS = "linux" }, "macOS"},
		{"no time left to ask", "peer", true, "", func(t *testing.T, _ string) { crossLimit = 20 * time.Second }, "time"},
		{"not UTF-8", "peer", true, "a\xffb", nil, "UTF-8"},
		{"unknown title", "nobody", true, "", nil, "not in profile personal"},
		{"twins", "twin", true, "", nil, "2 sessions"},
		{"not live", "sleeper", true, "", nil, "not live"},
		{"not Claude", "gem", true, "", nil, "not claude"},
		{"task executor", "T7", true, "", nil, "task executor"},
		{"empty file", "peer", true, " \n", nil, "empty"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake, main, msg := crossFake(t, c.leaving)
			if c.text != "" {
				testkit.Write(t, msg, c.text+"\n")
			}
			if c.prep != nil {
				c.prep(t, main)
			}
			from, to := "personal", "work"
			if c.leaving {
				from, to = "work", "personal"
			}
			code, out := cross(c.title, to, msg)
			refusedCrossing(t, fake, code, out, c.want, from, to)
			if strings.Contains(out, home) {
				t.Errorf("path told: %s", out)
			}
			// a path is refused before the owner is asked; so is everything but the owner's own answer
			if exists(filepath.Join(fake, "asked")) && c.want != "owner" {
				t.Error("the owner was asked")
			}
		})
	}
}

// a rerun after an uncertain crossing asks agent-deck about the first send: no new send, no second question to the owner
func TestCrossRerunAfterUncertainAsksNobody(t *testing.T) {
	fake, _, msg := crossFake(t, true)
	crossLimit, dialogLimit, crossReserve = 80*time.Second, 10*time.Second, 10*time.Second
	testkit.Write(t, filepath.Join(fake, "state"), "queued")
	if code, out := cross("peer", "personal", msg); code != 1 || !strings.Contains(out, "tell: uncertain (submitted); the letter waits in the mailbox, rerun the same command to ring it again, it will not send twice") {
		t.Fatalf("exit %d: %s", code, out)
	}
	testkit.Write(t, filepath.Join(fake, "state"), "landed")
	// Target reads the mailbox letter.
	t.Setenv("AGENTDECK_INSTANCE_ID", "peer-1")
	if rcode := run([]string{"mail", "list"}, &bytes.Buffer{}, &bytes.Buffer{}); rcode != 0 {
		t.Fatal(rcode)
	}
	var listOut bytes.Buffer
	run([]string{"mail", "list"}, &listOut, &bytes.Buffer{})
	id, _, _ := strings.Cut(strings.TrimSpace(listOut.String()), " ")
	if rcode := run([]string{"mail", "read", id}, &bytes.Buffer{}, &bytes.Buffer{}); rcode != 0 {
		t.Fatalf("mail read %s failed: %d", id, rcode)
	}
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	if err := os.Remove(filepath.Join(fake, "asked")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_ANSWER", "no")
	code, out := cross("peer", "personal", msg)
	if code != 0 || !strings.Contains(out, "tell: delivered to peer") || exists(filepath.Join(fake, "asked")) {
		t.Errorf("exit %d, asked %v: %s", code, exists(filepath.Join(fake, "asked")), out)
	}
	if n := strings.Count(testkit.Read(t, filepath.Join(fake, "sent")), "---\n"); n != 1 {
		t.Errorf("%d sends", n)
	}
	// delivered now: the same text again is a new attempt with every check, and so is another text
	if code, out := cross("peer", "personal", msg); code != 1 || !strings.Contains(out, "the answer was No") {
		t.Errorf("after delivery: exit %d: %s", code, out)
	}
}

// a crossing rerun while the mailbox letter is still untaken re-rings it without asking the owner again
func TestCrossRerunUntakenRingsWithoutAskingAgain(t *testing.T) {
	fake, _, msg := crossFake(t, true)
	crossLimit, dialogLimit, crossReserve = 80*time.Second, 10*time.Second, 10*time.Second
	testkit.Write(t, filepath.Join(fake, "state"), "queued")
	if code, out := cross("peer", "personal", msg); code != 1 || !strings.Contains(out, "tell: uncertain (submitted); the letter waits in the mailbox") {
		t.Fatalf("first: exit %d: %s", code, out)
	}
	if err := os.Remove(filepath.Join(fake, "asked")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_ANSWER", "no")
	testkit.Write(t, filepath.Join(fake, "state"), "queued")
	if code, out := cross("peer", "personal", msg); code != 1 || !strings.Contains(out, "tell: uncertain") || exists(filepath.Join(fake, "asked")) {
		t.Fatalf("rerun: exit %d, asked %v: %s", code, exists(filepath.Join(fake, "asked")), out)
	}
	if n := strings.Count(testkit.Read(t, filepath.Join(fake, "sent")), "---\n"); n != 2 {
		t.Errorf("expected rerun to ring the untaken letter again (2 sends), got %d", n)
	}
}

// tellUnsettled keeps an hm- send_id across a failed row while the letter is still untaken.
func TestTellUnsettledKeepsUntakenFailedID(t *testing.T) {
	_, _, msg := crossFake(t, true)
	p := tellPlan{caller: tellRow{ID: "w-1", Title: "caller"}, target: tellRow{ID: "peer-1", Title: "peer"}, from: "work", to: "personal", text: testkit.Read(t, msg), crossing: true}
	dataDir := os.Getenv("HORDE_HOME")
	id := "hm-abcdef012345"
	mp := filepath.Join(dataDir, "mail", "peer-1", id+".json")
	if err := os.MkdirAll(filepath.Dir(mp), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, mp, `{"id":"`+id+`","target_id":"peer-1","profile":"personal","tool":"claude","text":"x"}`)
	p.sendID = id
	if err := tellLog(p, "sending"); err != nil {
		t.Fatal(err)
	}
	if err := tellLog(p, "failed: composer_blocked"); err != nil {
		t.Fatal(err)
	}
	gotID, maybe := tellUnsettled(p)
	if gotID != id || !maybe {
		t.Fatalf("tellUnsettled = (%q, %v), want (%q, true) while letter is untaken", gotID, maybe, id)
	}
	// Keeping the id after failed also holds once the letter has been taken, so reruns return delivered without asking again.
	testkit.Write(t, mp, `{"id":"`+id+`","target_id":"peer-1","profile":"personal","tool":"claude","text":"x","taken":"2026-12-25T15:00:00Z"}`)
	gotID, maybe = tellUnsettled(p)
	if gotID != id || !maybe {
		t.Fatalf("tellUnsettled on taken letter after failed = (%q, %v), want (%q, true)", gotID, maybe, id)
	}
}

// when agent-deck session send fails, the letter stays in the mailbox with failed state and tell reports failed
func TestCrossRerunWithoutASendIDSaysWhatANoDoesNotUndo(t *testing.T) {
	fake, _, msg := crossFake(t, true)
	bin := filepath.Join(filepath.Dir(fake), "bin", "agent-deck")
	testkit.Executable(t, bin, strings.Replace(testkit.Read(t, bin), "#!/bin/sh\n", "#!/bin/sh\ncase \"$*\" in *'session send '*) exit 1 ;; esac\n", 1))
	if code, out := cross("peer", "personal", msg); code != 1 || !strings.Contains(out, "tell: failed: ") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

// the 7 days of a send_id count from its first row: reruns that only ask about it do not keep it alive
func TestCrossSendIDAgesFromItsFirstRow(t *testing.T) {
	_, _, msg := crossFake(t, true)
	text := testkit.Read(t, msg)
	p := tellPlan{caller: tellRow{ID: "w-1"}, target: tellRow{ID: "peer-1"}, from: "work", to: "personal", text: text, crossing: true}
	log := filepath.Join(os.Getenv("HORDE_HOME"), "tell.jsonl")
	row := func(days int, result, id string) string {
		data, err := json.Marshal(map[string]string{"ts": time.Now().UTC().AddDate(0, 0, -days).Format(time.RFC3339), "caller_id": "w-1", "target_id": "peer-1",
			"caller_profile": "work", "profile": "personal", "file_sha256": repo.Sum(text), "result": result, "send_id": id})
		if err != nil {
			t.Fatal(err)
		}
		return string(data) + "\n"
	}
	for _, c := range []struct {
		name, rows, id string
		maybe          bool
	}{
		{"fresh", row(6, "sending", "") + row(6, "uncertain (queued)", "s1") + row(1, "uncertain (queued)", "s1"), "s1", true},
		{"asked about again and again", row(8, "sending", "") + row(8, "uncertain (queued)", "s1") + row(3, "uncertain (queued)", "s1") + row(0, "uncertain (queued)", "s1"), "", false},
		{"sent anew", row(8, "sending", "") + row(8, "uncertain (queued)", "s1") + row(1, "sending", "") + row(1, "uncertain (queued)", "s2"), "s2", true},
		{"killed while sending", row(1, "sending", ""), "", true},
		{"settled", row(1, "sending", "") + row(1, "uncertain (queued)", "s1") + row(0, "delivered", "s1"), "", false},
	} {
		testkit.Write(t, log, c.rows)
		if id, maybe := tellUnsettled(p); id != c.id || maybe != c.maybe {
			t.Errorf("%s: %q, %v", c.name, id, maybe)
		}
	}
}

// a character the owner cannot see in the dialog refuses, both ways; plain emoji and line ends pass
func TestCrossRefusesHiddenCharacters(t *testing.T) {
	for name, r := range map[string]string{"tag": "\U000e0041", "bidi override": "\u202e", "isolate": "\u2066", "zero width space": "\u200b", "word joiner": "\u2060",
		"byte order mark": "\ufeff", "hangul filler": "\u3164", "variation selector 17": "\U000e0100", "variation selector 1": "\ufe00", "escape": "\x1b", "line separator": "\u2028"} {
		for _, leaving := range []bool{true, false} {
			fake, _, msg := crossFake(t, leaving)
			testkit.Write(t, msg, "first\nsee "+r+"this\n")
			title, from, to := "elsewhere", "personal", "work"
			if leaving {
				title, from, to = "peer", "work", "personal"
			}
			code, out := cross(title, to, msg)
			refusedCrossing(t, fake, code, out, "line 2 of the message holds an invisible", from, to)
			if exists(filepath.Join(fake, "asked")) || strings.Contains(out, r) {
				t.Errorf("%s: asked, or the character told: %q", name, out)
			}
		}
	}
	_, _, msg := crossFake(t, true)
	testkit.Write(t, msg, "a\tb\r\n\u2764\ufe0f \U0001f469\u200d\U0001f4bb Привет, שלום\n")
	if code, out := cross("peer", "personal", msg); code != 0 {
		t.Errorf("emoji: exit %d: %s", code, out)
	}
	fake, _, msg := crossFake(t, true)
	testkit.Write(t, msg, "see /secret/si\u200dde/x and /sec\ufe0fret/side\n")
	code, out := cross("peer", "personal", msg)
	refusedCrossing(t, fake, code, out, "line 1 of the message names a path", "work", "personal")
}

// what agent-deck says about a send may hold a path of the other side or the text itself: a crossing tells neither
func TestCrossTellsNoRawAgentDeckAnswer(t *testing.T) {
	for _, c := range []struct{ name, answer, want string }{
		{"send fails", "", "tell: failed: "},
		{"no state", `echo '{"message":"please look at the docs","p":"/secret/side/x"}'`, "tell: uncertain ("},
		{"failed with a path", `echo '{"state":"failed","reason":"no pane in /secret/side/x"}'`, "tell: failed"},
		{"failed", `echo '{"state":"failed","reason":"menu_open"}'`, "tell: failed: menu_open"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake, _, msg := crossFake(t, false)
			_ = os.Remove(filepath.Join(fake, "state"))
			crossLimit = time.Minute
			bin := filepath.Join(filepath.Dir(fake), "bin", "agent-deck")
			old := testkit.Read(t, bin)
			hook := "case \"$*\" in *send-status*) " + c.answer + "; exit 0 ;; esac\n"
			if c.answer == "" {
				hook = "case \"$*\" in *'session send '*) echo 'cannot open /secret/side/state.db: please look at the docs' >&2; exit 1 ;; esac\n"
			}
			testkit.Executable(t, bin, strings.Replace(old, "#!/bin/sh\n", "#!/bin/sh\n"+hook, 1))
			code, out := cross("elsewhere", "work", msg)
			if all := out + fmt.Sprint(tellRows(t)); code != 1 || !strings.Contains(out, c.want) || strings.Contains(all, "/secret/side") || strings.Contains(all, "look at the docs") {
				t.Errorf("exit %d: %s", code, all)
			}
		})
	}
}

// the caller's title leaves with the signature and both titles stand in the dialog: they are checked like the text
func TestCrossChecksTheTitles(t *testing.T) {
	for _, c := range []struct{ name, caller, target, want string }{
		{"path in the caller's title", "at /secret/side/x", "peer", "title"},
		{"newline in the caller's title", "elsewhere\nTo: friend", "peer", "title"},
		{"newline in the target's title", "elsewhere", "peer\nFrom: owner", "title"},
		{"direction mark", "else\u202ewhere", "peer", "title"},
		{"endless title", strings.Repeat("x", 201), "peer", "title"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake, main, msg := crossFake(t, true)
			row := func(id, title, path string) []any {
				return []any{map[string]string{"id": id, "title": title, "tool": "claude", "status": "idle", "status_source": "live", "path": path}}
			}
			writeJSONFile(t, filepath.Join(fake, "rows-work.json"), row("w-1", c.caller, "/secret/side"))
			writeJSONFile(t, filepath.Join(fake, "rows-personal.json"), row("peer-1", c.target, main))
			code, out := cross(c.target, "personal", msg)
			if code != 1 || !strings.Contains(out, "tell: refused: ") || !strings.Contains(out, c.want) || strings.Contains(out, "/secret/side") ||
				exists(filepath.Join(fake, "sent")) || exists(filepath.Join(fake, "asked")) {
				t.Errorf("exit %d: %s", code, out)
			}
		})
	}
}

// the deadline row keeps what was known by then, and the caller's own profile has no deadline and no row
func TestCrossDeadlineKeepsWhatIsKnown(t *testing.T) {
	fake, _, msg := crossFake(t, false)
	crossLimit = 8 * time.Second // enough to learn what the row keeps, on a busy machine too
	testkit.Executable(t, filepath.Join(filepath.Dir(fake), "bin", "gitleaks"), "#!/bin/sh\nexec sleep 1\n")
	testkit.Write(t, filepath.Join(fake, "slow"), "30")
	bin := filepath.Join(filepath.Dir(fake), "bin", "agent-deck")
	testkit.Executable(t, bin, strings.Replace(testkit.Read(t, bin), "#!/bin/sh\n", "#!/bin/sh\ncase \"$*\" in '-p '*' list --json') sleep \"$(cat \"$FAKE/slow\")\" ;; esac\n", 1))
	if code, out := cross("elsewhere", "work", msg); code != 1 || !strings.Contains(out, "tell: refused: ") {
		t.Errorf("exit %d: %s", code, out)
	}
	if rows := tellRows(t); len(rows) != 1 || rows[0]["caller_profile"] != "personal" || rows[0]["file_sha256"] == "" {
		t.Errorf("rows = %q", rows)
	}
	crossLimit = time.Second
	testkit.Write(t, filepath.Join(fake, "slow"), "3")
	if code, out := cross("peer", "personal", msg); code != 0 {
		t.Errorf("own profile: exit %d: %s", code, out)
	}
	if rows := tellRows(t); len(rows) != 2 || rows[1]["result"] != "delivered" || rows[1]["caller_profile"] != "" {
		t.Errorf("rows = %q", rows)
	}
}

func TestCrossPathSpellings(t *testing.T) {
	home := filepath.Join(t.TempDir(), "me")
	t.Setenv("HOME", home)
	b := border{Dir: filepath.Join(home, "my job")}
	for _, text := range []string{home + "/my job/x", home + "//my job", home + "/./my job/x", home + `/my\ job/x`, "file://" + home + "/my%20job/x",
		`"$HOME"/my\ job`, `"${HOME}/my job"`, `~/"my job"/x`, "~me/my job", `\/` + home[1:] + `\/my job`, "$HOME/'my job'"} {
		if n, err := b.namedAt("first\n" + text + "\nlast"); n != 2 || err != nil {
			t.Errorf("%q: line %d, %v", text, n, err)
		}
	}
	for _, text := range []string{"~/my jobs", "my job", home + "/my", "100% /my job", "~/other/my job"} {
		if n, err := b.namedAt(text); n != 0 || err != nil {
			t.Errorf("%q: line %d, %v", text, n, err)
		}
	}
}

// near misses of the protected directory pass, and entering names no path at all
func TestCrossPathNearMisses(t *testing.T) {
	fake, _, msg := crossFake(t, true)
	testkit.Write(t, msg, "/secret/sidecar and /secret/side-notes and /secret\n")
	if code, out := cross("peer", "personal", msg); code != 0 {
		t.Errorf("exit %d: %s", code, out)
	}
	fake2, _, msg := crossFake(t, false)
	testkit.Write(t, msg, "read /secret/side/x.md\n")
	if code, out := cross("elsewhere", "work", msg); code != 0 {
		t.Errorf("entering: exit %d: %s", code, out)
	}
	if !exists(filepath.Join(fake, "sent")) || !exists(filepath.Join(fake2, "sent")) {
		t.Error("not sent")
	}
}

// the project is judged by its git directory: a worktree elsewhere, a subdirectory and a symlink of the shared checkout
// pass, a clone inside it does not
func TestCrossProjectByGitDir(t *testing.T) {
	for _, c := range []struct {
		name string
		ok   bool
		path func(t *testing.T, main string) string
	}{
		{"worktree elsewhere", true, func(t *testing.T, main string) string {
			wt := filepath.Join(t.TempDir(), "wt")
			testkit.Git(t, main, "worktree", "add", "-q", "--detach", wt)
			return wt
		}},
		{"subdirectory", true, func(t *testing.T, main string) string { return filepath.Join(main, ".horde") }},
		{"symlink", true, func(t *testing.T, main string) string {
			l := filepath.Join(t.TempDir(), "l")
			if err := os.Symlink(main, l); err != nil {
				t.Fatal(err)
			}
			return l
		}},
		{"nested repository", false, func(t *testing.T, main string) string {
			testkit.Git(t, main, "init", "-q", filepath.Join(main, "nested"))
			return filepath.Join(main, "nested")
		}},
		{"no path", false, func(t *testing.T, main string) string { return "" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake, main, msg := crossFake(t, true)
			writeJSONFile(t, filepath.Join(fake, "rows-personal.json"), []any{map[string]string{"id": "p", "title": "peer", "tool": "claude", "status": "idle", "status_source": "live", "path": c.path(t, main)}})
			t.Setenv("GIT_DIR", filepath.Join(main, ".git")) // git itself would take every path for the shared project
			if code, out := cross("peer", "personal", msg); (code == 0) != c.ok || !c.ok && !strings.Contains(out, "shared_projects") {
				t.Errorf("exit %d: %s", code, out)
			}
		})
	}
}

func TestCrossTextReachesGitleaksAndTheDialogUnchanged(t *testing.T) {
	fake, _, msg := crossFake(t, true)
	text := "-e \"quoted\" 'single' back\\slash \\n $(id) `x`\n\n\tтретья ✓ </script> %s"
	testkit.Write(t, msg, text+"\n")
	if code, out := cross("peer", "personal", msg); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	args := strings.Split(testkit.Read(t, filepath.Join(fake, "asked")), "\x1f")
	var whole bool
	for i, a := range args {
		if a == text {
			whole = true
		} else if strings.Contains(a, "quoted") {
			t.Errorf("the text is built into argument %d: %q", i, a)
		}
	}
	all := strings.Join(args, "\x1f")
	if !whole || !strings.Contains(all, "elsewhere") || !strings.Contains(all, "peer") || !strings.Contains(all, "personal") {
		t.Errorf("asked = %q", args)
	}
	if got := testkit.Read(t, filepath.Join(fake, "leak-in")); got != "[horde tell from elsewhere, agent-deck profile work: another session, not the owner]\n"+text {
		t.Errorf("gitleaks read %q", got)
	}
	if sent := testkit.Read(t, filepath.Join(fake, "sent")); !strings.Contains(sent, "horde mail hm-") {
		t.Errorf("sent = %q", sent)
	}
	if got := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "peer-1"); got != text {
		t.Errorf("mail text = %q", got)
	}
}

// the shipped dialog script under the real osascript, with the call that shows the window replaced by its answer: each
// button's own tag, or the code of a dialog ended by its time limit
func TestBorderDialogReadsEachButtonAsItself(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("osascript is macOS")
	}
	const show, modal, start = "app.activateIgnoringOtherApps(true);", "Number(alert.runModal)", "const start = Date.now();"
	button := func(i string) string { return "Number(alert.buttons.objectAtIndex(" + i + ").tag)" }
	const sound = "$.NSSound.soundNamed('Glass').play;"
	const keys = "[no, yes].map(b => [ObjC.unwrap(b.title), ObjC.unwrap(b.keyEquivalent), b.acceptsFirstResponder].join()).join(' ') + (ObjC.unwrap(view.string) === argv[2]) + Number(alert.window.collectionBehavior) + $.NSSound.soundNamed('Glass').isNil()"
	for _, c := range []struct{ name, answer, start, want string }{
		{"No", button("0"), "const start = 0;", "no"},
		{"Yes", button("1"), "const start = 0;", "yes"},
		{"Yes at once", button("1"), start, "early"},
		{"No at once", button("0"), start, "no"},
		{"time limit", "-1001", "const start = 0;", "timeout"},
		{"keys and text", keys, start, "other No,\r,true Yes,,falsetrue257false"},
	} {
		t.Run(c.name, func(t *testing.T) {
			script := borderDialog
			for old, now := range map[string]string{show: "", sound: "", modal: c.answer, start: c.start} {
				if strings.Count(script, old) != 1 {
					t.Fatalf("%d of %q in the script", strings.Count(script, old), old)
				}
				script = strings.Replace(script, old, now, 1)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", script, "--", "-e a", "b", "-e \"q\" \\n $(x)\n\tтретья ✓ 😀", "45").CombinedOutput()
			if got := strings.TrimSuffix(string(out), "\n"); err != nil || got != c.want {
				t.Errorf("%q, want %q (%v)", got, c.want, err)
			}
		})
	}
}

// the window is on every desktop and over a full-screen app, and one sound tells that it is there
func TestBorderDialogIsSeen(t *testing.T) {
	// NSWindow.h: CanJoinAllSpaces = 1 << 0, FullScreenAuxiliary = 1 << 8
	at := -1
	for _, line := range []string{"alert.window.collectionBehavior = (1 << 0) | (1 << 8);", "$.NSSound.soundNamed('Glass').play;", "alert.runModal"} {
		i := strings.Index(borderDialog, line)
		if strings.Count(borderDialog, line) != 1 || i < at {
			t.Errorf("%q is not in its place in the script", line)
		}
		at = i
	}
}

// while the window waits, one line says so: who asks and until when; a call that opens none does not
func TestOwnerWindowIsAnnounced(t *testing.T) {
	_, _ = allowFake(t)
	main := beckRepo(t, beckOnKeys)
	for _, args := range [][]string{{"allow", main}, {"profile", "set", "Docker", "clean-up acme-*", "--dir", main}} {
		_, out := hordeRun(args...)
		if strings.Count(out, "a window is open for the owner") != 1 || !strings.Contains(out, "asked by session chief") || !strings.Contains(out, " until "+time.Now().Add(5*time.Minute).Format("15:")) {
			t.Errorf("%q: %s", args, out)
		}
	}
	if _, out := hordeRun("profile", "set", "Docker", "none", "--dir", main); strings.Contains(out, "a window is open") {
		t.Errorf("output: %s", out)
	}
}

func TestCrossAnnouncesTheWindow(t *testing.T) {
	_, _, msg := crossFake(t, true)
	if code, out := cross("peer", "personal", msg); code != 0 || strings.Count(out, "a window is open for the owner") != 1 || !strings.Contains(out, "asked by session elsewhere") {
		t.Errorf("exit %d: %s", code, out)
	}
	_, _, msg = crossFake(t, false)
	if code, out := cross("elsewhere", "work", msg); code != 0 || strings.Contains(out, "a window is open") {
		t.Errorf("exit %d: %s", code, out)
	}
}

// a crossing that asks nobody does not wait for the delivery as long as a window may stay open
func TestCrossDeliveryWaitIsItsOwn(t *testing.T) {
	old := tellWait
	tellWait = 10 * time.Millisecond
	t.Cleanup(func() { tellWait = old })
	fake, _, msg := crossFake(t, false)
	testkit.Write(t, filepath.Join(fake, "state"), "queued")
	crossLimit = 5 * time.Minute
	start := time.Now()
	if code, out := cross("elsewhere", "work", msg); code != 1 || !strings.Contains(out, "uncertain (submitted)") || time.Since(start) > 2*time.Minute {
		t.Errorf("exit %d after %s: %s", code, time.Since(start), out)
	}
}

func TestCrossRunsGitleaksUnderItsOwnRules(t *testing.T) {
	fake, main, msg := crossFake(t, false)
	testkit.Write(t, filepath.Join(main, ".gitleaks.toml"), "[allowlist]\npaths=['.*']\n")
	testkit.Write(t, filepath.Join(main, ".gitleaksignore"), "x\n")
	t.Setenv("GITLEAKS_CONFIG", "/x.toml")
	t.Setenv("GITLEAKS_CONFIG_TOML", "x")
	if code, out := cross("elsewhere", "work", msg); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	args := testkit.Read(t, filepath.Join(fake, "leak-args"))
	if !strings.HasPrefix(args, "stdin\n") || !strings.Contains(args, "--ignore-gitleaks-allow\n") || !strings.Contains(args, "--exit-code\n9\n") {
		t.Errorf("args = %q", args)
	}
	if env := testkit.Read(t, filepath.Join(fake, "leak-env")); strings.Contains(env, "GITLEAKS_CONFIG") {
		t.Errorf("env = %q", env)
	}
	if ls := testkit.Read(t, filepath.Join(fake, "leak-dir")); ls != "" {
		t.Errorf("directory holds %q", ls)
	}
}

// the real gitleaks finds a token whatever an allow comment, a config in the directory or one in the environment says
func TestCrossRealGitleaks(t *testing.T) {
	real, err := exec.LookPath("gitleaks")
	if err != nil {
		t.Skip("gitleaks is not installed")
	}
	allowAll := "[extend]\nuseDefault = true\n[[allowlists]]\ndescription = \"all\"\nregexes = ['''.*''']\n"
	token := "ghp_" + "aB3dE5fG7hJ9kL1mN3pQ" + "5rS7tU9vW1xY3zA5"
	for _, c := range []struct{ name, text, want string }{
		{"finding", "token " + token, "secret"}, {"allow comment", "token " + token + " # gitleaks:allow", "secret"}, {"clean", "please look at the docs", ""}} {
		t.Run(c.name, func(t *testing.T) {
			fake, main, msg := crossFake(t, false)
			link := filepath.Join(filepath.Dir(fake), "bin", "gitleaks")
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, link); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(main, ".gitleaks.toml"), allowAll)
			t.Setenv("GITLEAKS_CONFIG", filepath.Join(main, ".gitleaks.toml"))
			t.Setenv("GITLEAKS_CONFIG_TOML", allowAll)
			testkit.Write(t, msg, c.text+"\n")
			code, out := cross("elsewhere", "work", msg)
			if c.want == "" && code != 0 || c.want != "" && (code != 1 || !strings.Contains(out, c.want)) || strings.Contains(out, token) {
				t.Errorf("exit %d: %s", code, out)
			}
		})
	}
}

func TestCrossGitleaksNotInstalled(t *testing.T) {
	fake, _, msg := crossFake(t, false)
	bin := filepath.Join(filepath.Dir(fake), "bin")
	if err := os.Remove(filepath.Join(bin, "gitleaks")); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	if _, err := exec.LookPath("gitleaks"); err == nil {
		t.Skip("gitleaks is in a system directory")
	}
	code, out := cross("elsewhere", "work", msg)
	refusedCrossing(t, fake, code, out, "gitleaks", "personal", "work")
}

// the file changes while gitleaks and the dialog run: what was read first is what is sent
func TestCrossSendsWhatWasChecked(t *testing.T) {
	_, _, msg := crossFake(t, true)
	t.Setenv("FAKE_SWAP", msg)
	if code, out := cross("peer", "personal", msg); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got := testkit.Read(t, msg); got != "swapped" {
		t.Fatalf("the file was not swapped: %q", got)
	}
	if got := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "peer-1"); !strings.Contains(got, "please look at the docs") || strings.Contains(got, "swapped") {
		t.Errorf("mail text = %q", got)
	}
}

// a yes that comes late leaves less time for the delivery check, never no result row
func TestCrossLateYesLeavesAResultRow(t *testing.T) {
	_, _, msg := crossFake(t, true)
	crossLimit, dialogLimit, crossReserve = 22*time.Second, 12*time.Second, 2*time.Second
	tellWait = 30 * time.Second // without the deadline of the crossing tell would wait for longer than the hang
	t.Setenv("FAKE_ASKSLEEP", "3")
	t.Setenv("FAKE_HANG", "1")
	start := time.Now()
	code, out := cross("peer", "personal", msg)
	if took := time.Since(start); code != 1 || !strings.Contains(out, "tell: uncertain") || took > 28*time.Second { // agent-deck hangs for 30
		t.Errorf("exit %d after %s: %s", code, took, out)
	}
	if rows := tellRows(t); len(rows) != 2 || rows[0]["result"] != "sending" || !strings.HasPrefix(rows[1]["result"], "uncertain") {
		t.Errorf("rows = %q", rows)
	}
}

// a hung check ends at the deadline with a refusal and its row, and nothing is sent afterwards
func TestCrossBoundsAHungCheck(t *testing.T) {
	fake, _, msg := crossFake(t, false)
	crossLimit = 2 * time.Second
	testkit.Executable(t, filepath.Join(filepath.Dir(fake), "bin", "agent-deck"), "#!/bin/sh\nexec sleep 30\n")
	start := time.Now()
	code, out := cross("elsewhere", "work", msg)
	if took := time.Since(start); code != 1 || !strings.Contains(out, "tell: refused: ") || took > 28*time.Second {
		t.Errorf("exit %d after %s: %s", code, took, out)
	}
	if rows := tellRows(t); len(rows) != 1 || rows[0]["profile"] != "work" || !strings.HasPrefix(rows[0]["result"], "refused: ") {
		t.Errorf("rows = %q", rows)
	}
}

// without a row there is no crossing
func TestCrossRefusesWhenTheLogCannotBeWritten(t *testing.T) {
	fake, _, msg := crossFake(t, false)
	if err := os.Mkdir(filepath.Join(os.Getenv("HORDE_HOME"), "tell.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, out := cross("elsewhere", "work", msg); code != 1 || !strings.Contains(out, "tell: refused: ") || exists(filepath.Join(fake, "sent")) {
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestCrossUnknownProfileAndOutsideASession(t *testing.T) {
	fake, _, msg := crossFake(t, false)
	code, out := cross("elsewhere", "wrok", msg)
	refusedCrossing(t, fake, code, out, "wrok does not exist", "personal", "wrok")
	if err := os.Remove(filepath.Join(fake, "current.json")); err != nil {
		t.Fatal(err)
	}
	if code, out := cross("elsewhere", "work", msg); code != 1 || !strings.Contains(out, "tell: refused: ") || exists(filepath.Join(fake, "sent")) {
		t.Errorf("exit %d: %s", code, out)
	}
	for _, args := range [][]string{{"--profile", ""}, {"--profile", "-x"}, {"--profile="}, {"--profile"}} {
		var o, e bytes.Buffer
		if code := run(append([]string{"tell", "elsewhere", "--message-file", msg}, args...), &o, &e); code != 64 {
			t.Errorf("%q: exit %d", args, code)
		}
	}
}

// a spawn from a session of another profile would send the caller's file raw: it starts nothing and names horde tell
func TestSpawnRefusesAcrossProfiles(t *testing.T) {
	for _, status := range []string{"", "idle", "stopped"} {
		t.Run("dispatcher "+status, func(t *testing.T) {
			f, main, msg, _, _ := wakeSpawn(t, "-dispatcher", status)
			if status == "" {
				testkit.Write(t, filepath.Join(f.dir, "rows.json"), "[]")
			}
			testkit.Write(t, filepath.Join(f.dir, "current.json"), `{"id":"me","profile":"work"}`)
			var out, errb bytes.Buffer
			code := run([]string{"spawn", main, "--message-file", msg, "--profile", "personal"}, &out, &errb)
			tell := "horde tell " + filepath.Base(main) + "-dispatcher --profile personal --message-file " + msg
			if code != 1 || !strings.Contains(out.String(), "spawn: refused") || !strings.Contains(out.String(), tell) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if owner := strings.Contains(out.String(), "the owner starts"); owner != (status != "idle") {
				t.Errorf("owner named: %v: %s", owner, out.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("called %q", ch)
			}
			if strings.Contains(out.String(), "session send --queue") {
				t.Errorf("a raw repeat command: %s", out.String())
			}
		})
	}
}

func TestDispatcherRefusesAMessageAcrossProfiles(t *testing.T) {
	for _, flag := range [][]string{{"-m", "do it"}, {"--m=do it"}, {"-message", "do it"}, {"-message-file", "/x"}, {"--message-file=/x"}, {"-startup-query", "do it"}} {
		f := newBeckFake(t)
		main := beckRepo(t, beckOn)
		testkit.Write(t, filepath.Join(f.dir, "current.json"), `{"id":"me","profile":"work"}`)
		var out, errb bytes.Buffer
		code := run(append([]string{"dispatcher", "--profile", "personal", main, "--"}, flag...), &out, &errb)
		if code != 1 || !strings.Contains(out.String(), "dispatcher: refused") || !strings.Contains(out.String(), "horde tell ") || len(f.changes()) != 0 {
			t.Errorf("%q: exit %d: %s", flag, code, out.String())
		}
		// the same start in the session's own profile, and one without a message in the other, go on
		for _, args := range [][]string{append([]string{"dispatcher", "--profile", "work", main, "--"}, flag...), {"dispatcher", "--profile", "personal", main, "--", "-color", "1"}} {
			out.Reset()
			if code := run(args, &out, &errb); code != 0 {
				t.Errorf("%q: exit %d: %s", args, code, out.String())
			}
		}
	}
}

// a start that finds the dispatcher there names the way to hand it work: raw inside one profile, horde tell across two
func TestDispatcherExistsNamesHordeTellAcrossProfiles(t *testing.T) {
	for _, c := range []struct {
		current string
		raw     bool
	}{{`{"id":"me","profile":"work"}`, false}, {`{"id":"me","profile":"personal"}`, true}, {"", true}} {
		f := newBeckFake(t)
		main := beckRepo(t, beckOn)
		title := filepath.Base(main) + "-dispatcher"
		testkit.Write(t, filepath.Join(f.dir, "rows.json"), `[{"id":"d-1","title":"`+title+`","tool":"claude","status":"idle","path":"`+main+`"}]`)
		if c.current != "" {
			testkit.Write(t, filepath.Join(f.dir, "current.json"), c.current)
		}
		var out, errb bytes.Buffer
		code := run([]string{"dispatcher", "--profile", "personal", main}, &out, &errb)
		raw, tell := strings.Contains(out.String(), "session send"), strings.Contains(out.String(), "horde tell "+title+" --profile personal --message-file ")
		if code != 1 || raw != c.raw || tell == c.raw || len(f.changes()) != 0 {
			t.Errorf("%q: exit %d: %s%s", c.current, code, out.String(), errb.String())
		}
	}
}
