package testkit

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	procsEnv = "HORDE_TEST_PROCS"     // how many processes run the tests at a time; 1: all of them in this one
	childEnv = "HORDE_TEST_CHILD_DIR" // set by the parent for a child: the directory it works in

	listsPerProc = 8                // more lists than processes: a slow list does not hold up the end
	killGrace    = 10 * time.Second // a child ends itself at -timeout and prints its stacks; the parent kills it this much later
	outputWait   = 30 * time.Second // for a program a test left behind that still holds the output, as go test does
)

// Main is TestMain for a package whose tests take long: Setup, the tests, the clean-up, exit. The tests change the
// environment and the working directory of their process, so t.Parallel is no way; a plain full run is dealt out to
// several processes instead, copies of this test binary that each run some of the tests one after another. A run with a
// flag that filters, repeats, measures or orders tests stays in this process, as does one with HORDE_TEST_PROCS=1.
//
// The parent believes no exit code alone: every test the binary lists must have come back from the process it was given
// to with exactly one result, else the run fails and names it.
//
// go caches no split run, because no process writes the log of read files and variables go asks for: one merged from the
// children would still miss what the programs read that a test builds and starts. A run in one process keeps go's cache
// and with it that gap: after a change of cmd/horde alone it can answer "ok (cached)".
func Main(m *testing.M) { os.Exit(runTests(m)) }

func runTests(m *testing.M) int {
	flag.Parse()
	if flagValue("test.list") != "" { // only prints names
		return m.Run()
	}
	if os.Getenv(childEnv) == "" && plainFullRun() { // before Setup: the children start with the environment as it is
		procs, err := testProcs()
		if err != nil {
			fmt.Fprintln(os.Stderr, "testkit:", err)
			return 2
		}
		if procs > 1 {
			return split(procs)
		}
		defer keyCacheByProcs()
	}
	defer os.RemoveAll(Setup())
	return m.Run()
}

func flagValue(name string) string { return flag.Lookup(name).Value.String() }

// oneProcess are the flags, without "test.", that keep a run in one process. -count=1 and -shuffle=off change nothing.
var oneProcess = regexp.MustCompile(`^(run|skip|list|bench|fuzz.*|count|cover.*|gocoverdir|cpu|shuffle|.*profile|trace|failfast|parallel)$`)

func plainFullRun() bool {
	plain := flag.NArg() == 0 && testing.CoverMode() == ""
	flag.Visit(func(f *flag.Flag) {
		name, v := strings.TrimPrefix(f.Name, "test."), f.Value.String()
		if oneProcess.MatchString(name) && !(name == "count" && v == "1") && !(name == "shuffle" && v == "off") {
			plain = false
		}
	})
	return plain
}

// testProcs is HORDE_TEST_PROCS. Without it at most 6: several executors run go test side by side on one machine.
func testProcs() (int, error) {
	v := os.Getenv(procsEnv)
	if v == "" {
		return min(6, runtime.NumCPU()), nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s=%s is not a number of processes", procsEnv, v)
	}
	return n, nil
}

// keyCacheByProcs adds HORDE_TEST_PROCS to the variables go keys the cached result by (it was read before m.Run began the
// log), else go would answer a later split run with the result of this one.
func keyCacheByProcs() {
	if f, err := os.OpenFile(flagValue("test.testlogfile"), os.O_APPEND|os.O_WRONLY, 0); err == nil {
		fmt.Fprintln(f, "getenv", procsEnv)
		f.Close()
	}
}

// split runs all tests of this binary in procs processes at a time and returns the exit code.
func split(procs int) int {
	verbose, frame := flagValue("test.v"), ""
	if verbose == "test2json" {
		frame = framing
	}
	failed := false
	fail := func(format string, a ...any) {
		if frame != "" {
			fmt.Printf("%s=== NAME  \n", frame) // what follows belongs to no test
		}
		failed = true
		fmt.Printf("testkit: "+format+"\n", a...)
	}
	dir, err := os.MkdirTemp("", "horde-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "testkit:", err)
		return 2
	}
	defer func() { // with what a killed child left in it; a program it had started may still write there for a moment
		for end := time.Now().Add(5 * time.Second); os.RemoveAll(dir) != nil && time.Now().Before(end); {
			time.Sleep(50 * time.Millisecond)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var deadline time.Time
	if d, _ := time.ParseDuration(flagValue("test.timeout")); d > 0 {
		deadline = time.Now().Add(d)
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadlineCause(ctx, deadline.Add(killGrace), fmt.Errorf("killed %v after the time limit", killGrace))
		defer cancel()
	}

	out, err := exec.CommandContext(ctx, os.Args[0], "-test.list=.").Output() // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- this very test binary
	if err != nil {
		fmt.Fprintln(os.Stderr, "testkit: listing the tests:", err)
		return 2
	}
	names := slices.DeleteFunc(strings.Fields(string(out)), func(n string) bool { return strings.HasPrefix(n, "Benchmark") })
	procs = min(procs, len(names))
	lists := make([][]string, min(procs*listsPerProc, len(names)))
	for i, n := range names {
		lists[i%len(lists)] = append(lists[i%len(lists)], n)
	}

	var args []string
	flag.Visit(func(f *flag.Flag) {
		if !slices.Contains([]string{"test.v", "test.timeout", "test.testlogfile"}, f.Name) {
			args = append(args, "-"+f.Name+"="+f.Value.String())
		}
	})
	type ended struct {
		list int
		out  string
		err  error
	}
	next, done := make(chan int, len(lists)), make(chan ended)
	for i := range lists {
		next <- i
	}
	close(next)
	for range procs {
		go func() {
			for i := range next {
				out, err := runList(ctx, filepath.Join(dir, strconv.Itoa(i)), args, lists[i], deadline)
				done <- ended{i, out, err}
			}
		}()
	}
	for range lists {
		e := <-done
		r := readResults(e.out, verbose)
		fmt.Print(r.text)
		if r.failed {
			failed = true
		}
		var never []string
		for _, n := range lists[e.list] {
			switch c := r.count[n]; {
			case c == 1:
			case c > 1:
				fail("reported %d times: %s", c, n)
			case slices.Contains(r.unfinished, n):
				fail("no result: %s (its process ended while it ran)", n)
			default:
				never = append(never, n)
			}
			delete(r.count, n)
		}
		if len(never) > 0 {
			fail("never started: %s", strings.Join(never, " "))
		}
		for n := range r.count {
			fail("a result of a test this process was not given: %s", n)
		}
		if e.err != nil && !(r.failed && e.err.Error() == "exit status 1") {
			fail("a test process ended with: %v", e.err)
		}
	}
	if failed {
		fmt.Printf("%sFAIL\n", frame)
		return 1
	}
	fmt.Printf("%sPASS\n", frame)
	return 0
}

// runList runs the named tests in a process of its own, in the process group of this one, and returns all it printed.
func runList(ctx context.Context, dir string, args, names []string, deadline time.Time) (string, error) {
	args = append(slices.Clip(args), "-test.v=test2json", "-test.run=^("+strings.Join(names, "|")+")$")
	if !deadline.IsZero() {
		left := time.Until(deadline)
		if left <= 0 {
			return "", fmt.Errorf("not started: the time limit was reached")
		}
		args = append(args, "-test.timeout="+left.String())
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, os.Args[0], args...) // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- this very test binary
	cmd.Env = append(os.Environ(), childEnv+"="+dir)
	cmd.Stdout, cmd.Stderr = &out, &out
	var psErr error
	cmd.Cancel = func() error { psErr = killTree(cmd.Process.Pid); return nil }
	cmd.WaitDelay = outputWait
	err := cmd.Run()
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("%w (%w)", err, context.Cause(ctx))
	}
	if err != nil && psErr != nil {
		err = fmt.Errorf("%w; the programs its tests started may still run: ps: %w", err, psErr)
	}
	return out.String(), err
}

// killTree kills pid and the programs started below it: they would go on and hold its output open. They share the process
// group of this process, so the group cannot be killed; one whose own parent has ended is not found. The error is that of ps:
// then only pid is sure to be killed.
func killTree(pid int) error {
	syscall.Kill(pid, syscall.SIGSTOP) // it starts nothing more meanwhile
	below := map[int][]int{}
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
	for line := range strings.Lines(string(out)) {
		var p, parent int
		if n, _ := fmt.Sscan(line, &p, &parent); n == 2 {
			below[parent] = append(below[parent], p)
		}
	}
	var kill func(int)
	kill = func(p int) {
		syscall.Kill(p, syscall.SIGKILL)
		for _, c := range below[p] {
			kill(c)
		}
	}
	kill(pid)
	return err
}

// framing begins every line of the testing package itself under -test.v=test2json, so that a test that prints
// "--- FAIL: TestX" reports nothing. Two more marks frame the text of t.Error.
const framing = "\x16"

var (
	errorMarks = strings.NewReplacer("\x0f", "", "\x0e", "")
	startRe    = regexp.MustCompile(`^=== (RUN|PAUSE|CONT|NAME) +(\S*) *\n`)
	resultRe   = regexp.MustCompile(`^--- (PASS|FAIL|SKIP): (\S+) \(`)
)

type results struct {
	text       string         // what to show of the output
	count      map[string]int // results per test, without subtests
	unfinished []string       // started tests without a result, without subtests
	failed     bool
}

// readResults reads the output of a child. For -v (true or test2json) the text is that output without the child's own
// PASS or FAIL line; for a plain -v the results of subtests, which test2json reports at once, stand indented below that of
// their test, as go test -v prints them. Without -v it is what the testing package prints then: the failed tests, each result line followed
// by the test's log and its failed subtests, one level deeper. The output of a test that passed is left out, that of one
// that did not finish is shown.
func readResults(out, verbose string) results {
	r := results{count: map[string]int{}}
	var all, quiet strings.Builder
	logs := map[string]*strings.Builder{} // of the tests that run
	subs := map[string]string{}           // for a plain -v: the result lines of their ended subtests
	var started []string
	to := &quiet // the log the next text belongs to
	for line := range strings.Lines(out) {
		text, event, framed := strings.Cut(line, framing)
		if !framed {
			all.WriteString(line)
			to.WriteString(line)
			continue
		}
		start, result := startRe.FindStringSubmatch(event), resultRe.FindStringSubmatch(event)
		if event == "PASS\n" || event == "FAIL\n" || verbose == "true" && start != nil && start[2] == "" {
			line = text
		} else if result != nil && verbose == "true" {
			line = text
			name := result[2]
			if up := parentOf(name, logs); up != "" {
				if subs[up] += "    " + event + indent(subs[name]); text != "" {
					line += "\n"
				}
			} else {
				line += event + subs[name]
			}
			delete(subs, name)
		}
		all.WriteString(line)
		if text != "" { // a test printed no newline
			to.WriteString(text + "\n")
		}
		switch {
		case start != nil:
			name := start[2]
			if start[1] == "RUN" {
				started = append(started, name)
				logs[name] = &strings.Builder{}
			}
			if to = logs[name]; to == nil {
				to = &quiet
			}
		case result != nil:
			name := result[2]
			block := event
			if l := logs[name]; l != nil {
				block += l.String()
			}
			delete(logs, name)
			if to = logs[parentOf(name, logs)]; to == nil {
				to = &quiet
				r.count[name]++
				r.failed = r.failed || result[1] == "FAIL"
			} else {
				block = indent(block)
			}
			if result[1] == "FAIL" {
				to.WriteString(block)
			}
		}
	}
	for _, name := range started {
		if l := logs[name]; l != nil {
			all.WriteString(indent(subs[name]))
			fmt.Fprintf(&quiet, "=== RUN   %s\n%s", name, l)
			if !strings.Contains(name, "/") {
				r.unfinished = append(r.unfinished, name)
			}
		}
	}
	switch verbose {
	case "test2json":
		r.text = all.String()
	case "true":
		r.text = errorMarks.Replace(strings.ReplaceAll(all.String(), framing, ""))
	default:
		r.text = errorMarks.Replace(quiet.String())
	}
	if r.text != "" && !strings.HasSuffix(r.text, "\n") {
		r.text += "\n"
	}
	return r
}

// parentOf is the running test that name is a subtest of, "" for none. The name of a subtest may hold a slash itself.
func parentOf(name string, running map[string]*strings.Builder) string {
	for i := strings.LastIndex(name, "/"); i >= 0; i = strings.LastIndex(name, "/") {
		if name = name[:i]; running[name] != nil {
			return name
		}
	}
	return ""
}

func indent(lines string) string {
	if lines == "" {
		return ""
	}
	return strings.TrimSuffix("    "+strings.ReplaceAll(lines, "\n", "\n    "), "    ")
}
