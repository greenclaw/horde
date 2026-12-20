package watch

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestMain(m *testing.M) {
	root := testkit.Setup()
	code := m.Run()
	os.RemoveAll(root)
	os.Exit(code)
}

// run dispatches a subcommand to its entry as internal/horde's run does.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	switch args[0] {
	case "feedback":
		return RunFeedback(args[1:], stdin, stdout, stderr)
	case "remind":
		return RunRemind(args[1:], stdout, stderr)
	case "take":
		return RunTake(args[1:], stdout, stderr)
	case "watch":
		return RunWatch(args[1:], stdout, stderr)
	case "ask", "answer", "reject", "withdraw", "questions":
		return RunQuestions(args[0], args[1:], stdout, stderr)
	}
	panic("no such subcommand in internal/watch: " + args[0])
}

// horde runs a subcommand and returns exit code and stdout followed by stderr.
func horde(t *testing.T, args ...string) (int, string) {
	t.Helper()
	return hordeIn(t, "", args...)
}

// hordeIn is horde with stdinText as the input.
func hordeIn(t *testing.T, stdinText string, args ...string) (int, string) {
	t.Helper()
	var out, errb strings.Builder
	code := run(args, strings.NewReader(stdinText), &out, &errb)
	return code, out.String() + errb.String()
}
