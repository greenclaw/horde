package digest

import (
	"io"
	"os"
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
func run(args []string, stdout, stderr io.Writer) int {
	if args[0] == "digest" {
		return RunDigest(args[1:], stdout, stderr)
	}
	panic("no such subcommand in internal/digest: " + args[0])
}
