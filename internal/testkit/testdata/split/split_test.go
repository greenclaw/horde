// Package split is the package split_test.go of testkit runs with the real go test: a few tests that log which process ran
// them (SPLIT_LOG) and misbehave as SPLIT_MODE says. go ignores it in ./... since it is under testdata.
package split

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

func mode(s string) bool { return os.Getenv("SPLIT_MODE") == s }

func ran(name string) { record(name, os.Getpid()) }

func record(name string, pid int) {
	path := os.Getenv("SPLIT_LOG")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %d %s\n", name, pid, testkit.TestRoot)
}

func Test01Passes(t *testing.T) {
	ran(t.Name())
	fmt.Println("stdout of a passing test")
	t.Log("log of a passing test")
}

func Test02Skips(t *testing.T) { ran(t.Name()); t.Skip("why it skips") }

func Test03Fails(t *testing.T) {
	ran(t.Name())
	t.Run("good", func(t *testing.T) { t.Log("log of a good subtest") })
	t.Run("bad", func(t *testing.T) {
		if mode("fail") {
			t.Error("what went wrong\nsecond line")
		}
	})
	fmt.Println("--- FAIL: TestForged (0.00s)") // text of a test is no result
}

// Test04RealEnv: a child sees the environment as the run found it, not what the parent or testkit made of it.
func Test04RealEnv(t *testing.T) {
	ran(t.Name())
	env := map[string]string{}
	for _, kv := range testkit.RealEnv {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
		if k == "HORDE_TEST_CHILD_DIR" {
			t.Errorf("RealEnv holds the parent's mark %s", kv)
		}
	}
	for _, k := range []string{"HOME", "TMPDIR", "HORDE_HOME"} {
		if want := os.Getenv("SPLIT_" + k); env[k] != want {
			t.Errorf("RealEnv has %s=%q, the run was started with %q", k, env[k], want)
		}
	}
	if home, _ := os.UserHomeDir(); !strings.HasPrefix(home, filepath.Dir(testkit.TestRoot)) {
		t.Errorf("the home %s is not under the root of Setup", home)
	}
}

func Test05Crashes(t *testing.T) {
	ran(t.Name())
	switch {
	case mode("exit"):
		fmt.Print("last words")
		os.Exit(3)
	case mode("exit0"):
		os.Exit(0)
	case mode("panic"):
		panic("boom")
	case mode("killed"):
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		time.Sleep(time.Minute) // the signal may arrive a moment later
	case mode("twice"):
		fmt.Println("\x16--- PASS: Test05Crashes (0.00s)")
	case mode("hang"):
		c := exec.Command("sleep", "60")
		c.Stdout = os.Stdout // it holds the output of this process open
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		record("program", c.Process.Pid)
		time.Sleep(time.Minute)
	case mode("stopped"): // its own time limit cannot end it
		syscall.Kill(os.Getpid(), syscall.SIGSTOP)
		time.Sleep(time.Minute)
	}
}

// Test06Binary fails when the horde binary holds SPLIT_MARKER: a change of horde that this test binary does not import.
func Test06Binary(t *testing.T) {
	ran(t.Name())
	if !mode("binary") {
		return
	}
	b, err := os.ReadFile(testkit.Binary(t))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("SPLIT_"+"MARKER")) {
		t.Error("the binary holds the marker")
	}
}

func Test07LeavesAProgram(t *testing.T) {
	ran(t.Name())
	if mode("background") {
		if err := exec.Command("sleep", "1").Start(); err != nil { // holds no output of ours
			t.Fatal(err)
		}
	}
}

func Test08(t *testing.T) { ran(t.Name()) }
func Test09(t *testing.T) { ran(t.Name()) }
func Test10(t *testing.T) { ran(t.Name()) }
func Test11(t *testing.T) { ran(t.Name()) }
func Test12(t *testing.T) { ran(t.Name()) }
func Test13(t *testing.T) { ran(t.Name()) }
func Test14(t *testing.T) { ran(t.Name()) }
func Test15(t *testing.T) { ran(t.Name()) }
func Test16(t *testing.T) { ran(t.Name()) }
func Test17(t *testing.T) { ran(t.Name()) }
func Test18(t *testing.T) { ran(t.Name()) }
func Test19(t *testing.T) { ran(t.Name()) }
func Test20(t *testing.T) { ran(t.Name()) }
func Test21(t *testing.T) { ran(t.Name()) }

func FuzzSeeds(f *testing.F) {
	ran(f.Name())
	f.Add(1)
	f.Fuzz(func(t *testing.T, i int) {})
}

func Example() {
	ran("Example")
	fmt.Println("example")
	// Output: example
}

func BenchmarkNever(b *testing.B) { ran(b.Name()) }
