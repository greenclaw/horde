package repo

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

func unsetAwake(t *testing.T) {
	t.Helper()
	t.Setenv("HORDE_AWAKE", "")
	if err := os.Unsetenv("HORDE_AWAKE"); err != nil {
		t.Fatal(err)
	}
}

func waitForFile(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			return string(b)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
	return ""
}

func TestTestkitSetsHordeAwake(t *testing.T) {
	if got := os.Getenv("HORDE_AWAKE"); got != "1" {
		t.Fatalf("HORDE_AWAKE = %q, want %q", got, "1")
	}
}

func TestKeepAwakeStartsCaffeinateOnceAndSetsEnv(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "args")
	count := filepath.Join(t.TempDir(), "count")
	// Write args and pgid atomically so waitForFile never observes a partial write.
	script := fmt.Sprintf("#!/bin/sh\npgid=$(ps -o pgid= -p $$ | tr -d ' ')\nprintf '%%s\\n' \"$*\" >> %q\ntmp=%q.tmp\nprintf '%%s|%%s|%%s\\n' \"$*\" \"$$\" \"$pgid\" > \"$tmp\" && mv \"$tmp\" %q\n",
		count, log, log)
	testkit.Executable(t, filepath.Join(bin, "caffeinate"), script)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	unsetAwake(t)

	keepAwake("darwin")

	got := strings.TrimSpace(waitForFile(t, log))
	parts := strings.Split(got, "|")
	wantArgs := fmt.Sprintf("-i -w %d", os.Getpid())
	if len(parts) != 3 || parts[0] != wantArgs {
		t.Fatalf("caffeinate record = %q, want %q|<pid>|<pgid>", got, wantArgs)
	}
	if parts[2] == "" || parts[2] != parts[1] || parts[2] == strconv.Itoa(syscall.Getpgrp()) {
		t.Fatalf("caffeinate pid=%s pgid=%s parent_pgid=%d, want own process group (pgid == pid != parent)", parts[1], parts[2], syscall.Getpgrp())
	}
	if got := os.Getenv("HORDE_AWAKE"); got != "1" {
		t.Fatalf("HORDE_AWAKE = %q, want %q", got, "1")
	}

	// Second call must see HORDE_AWAKE=1 and skip starting a second caffeinate.
	keepAwake("darwin")
	time.Sleep(150 * time.Millisecond)
	lines := strings.Split(strings.TrimSpace(testkit.Read(t, count)), "\n")
	if len(lines) != 1 {
		t.Fatalf("caffeinate invoked %d times (%q), want 1", len(lines), lines)
	}
}

func TestKeepAwakeSkipsWhenAlreadySet(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "args")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" > %q\n", log)
	testkit.Executable(t, filepath.Join(bin, "caffeinate"), script)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HORDE_AWAKE", "1")

	keepAwake("darwin")
	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("caffeinate ran despite HORDE_AWAKE=1 (err=%v)", err)
	}
}

func TestKeepAwakeNoopOnOtherOS(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "args")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" > %q\n", log)
	testkit.Executable(t, filepath.Join(bin, "caffeinate"), script)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	unsetAwake(t)

	keepAwake("linux")
	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("caffeinate ran on linux (err=%v)", err)
	}
	if _, ok := os.LookupEnv("HORDE_AWAKE"); ok {
		t.Fatalf("HORDE_AWAKE should stay unset on non-darwin")
	}
}

func TestKeepAwakeIgnoresMissingOrUnexecutableCaffeinate(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		unsetAwake(t)
		keepAwake("darwin")
		if _, ok := os.LookupEnv("HORDE_AWAKE"); ok {
			t.Fatalf("HORDE_AWAKE should stay unset when caffeinate is missing")
		}
	})
	t.Run("not executable", func(t *testing.T) {
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "caffeinate"), []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		unsetAwake(t)
		keepAwake("darwin")
		if _, ok := os.LookupEnv("HORDE_AWAKE"); ok {
			t.Fatalf("HORDE_AWAKE should stay unset when caffeinate fails to start")
		}
	})
}

func TestKeepAwakeShipBehaviour(t *testing.T) {
	hordeBin := testkit.Binary(t)
	shipBin := filepath.Join(t.TempDir(), "horde-ship")
	if out, err := exec.Command("go", "build", "-o", shipBin, "github.com/greenclaw/horde/scripts/ship").CombinedOutput(); err != nil {
		t.Fatalf("go build scripts/ship: %v\n%s", err, out)
	}
	_, taskDir := testkit.TaskFixture(t)

	fakeBin := t.TempDir()
	log := filepath.Join(t.TempDir(), "args")
	script := fmt.Sprintf("#!/bin/sh\n"+
		"printf 'CAFE-OUT\\n'\n"+
		"printf 'CAFE-ERR\\n' >&2\n"+
		"n=$(cat | wc -c | tr -d ' ')\n"+
		"tmp=%q.tmp\n"+
		"printf '%%s|%%s\\n' \"$*\" \"$n\" > \"$tmp\" && mv \"$tmp\" %q\n"+
		"exit 1\n",
		log, log)
	testkit.Executable(t, filepath.Join(fakeBin, "caffeinate"), script)

	envWithoutAwake := func(extraPath string) []string {
		var env []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "HORDE_AWAKE=") {
				continue
			}
			if strings.HasPrefix(kv, "PATH=") && extraPath != "" {
				kv = "PATH=" + extraPath + string(os.PathListSeparator) + strings.TrimPrefix(kv, "PATH=")
			}
			env = append(env, kv)
		}
		return env
	}

	runCmd := func(bin string, env []string, stdin string, args ...string) (stdout, stderr string, code, pid int) {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		var o, e bytes.Buffer
		cmd.Stdout, cmd.Stderr = &o, &e
		err := cmd.Run()
		if cmd.Process != nil {
			pid = cmd.Process.Pid
		}
		if err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatalf("exec %s %v: %v", bin, args, err)
			}
			code = ee.ExitCode()
		}
		return o.String(), e.String(), code, pid
	}

	cases := []struct {
		name     string
		bin      string
		args     []string
		wantCode int
	}{
		{name: "wrong args", bin: hordeBin, args: []string{"ship", "--bogus"}, wantCode: 64},
		{name: "refusal", bin: hordeBin, args: []string{"ship", taskDir, "1"}, wantCode: 1},
		{name: "gate wrong args", bin: hordeBin, args: []string{"gate", "--bogus"}, wantCode: 64},
		{name: "horde-ship wrong args", bin: shipBin, args: []string{"--bogus"}, wantCode: 64},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(log)
			baseEnv := append(envWithoutAwake(""), "HORDE_AWAKE=1")
			wantOut, wantErr, wantCode, _ := runCmd(tc.bin, baseEnv, "parent-stdin\n", tc.args...)
			if wantCode != tc.wantCode {
				t.Fatalf("baseline exit = %d, want %d (stdout=%q stderr=%q)", wantCode, tc.wantCode, wantOut, wantErr)
			}

			gotOut, gotErr, gotCode, pid := runCmd(tc.bin, envWithoutAwake(fakeBin), "parent-stdin\n", tc.args...)
			if gotCode != wantCode || gotOut != wantOut || gotErr != wantErr {
				t.Fatalf("with fake caffeinate:\n  got  code=%d out=%q err=%q\n  want code=%d out=%q err=%q",
					gotCode, gotOut, gotErr, wantCode, wantOut, wantErr)
			}
			if runtime.GOOS == "darwin" {
				want := "-i -w " + strconv.Itoa(pid) + "|0\n"
				if got := waitForFile(t, log); got != want {
					t.Fatalf("caffeinate record = %q, want %q", got, want)
				}
			} else {
				time.Sleep(150 * time.Millisecond)
				if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("caffeinate ran on %s (err=%v)", runtime.GOOS, err)
				}
			}
		})
	}
}
