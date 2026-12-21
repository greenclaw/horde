package hooks

import (
	"os"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestMain(m *testing.M) {
	root := testkit.Setup()
	os.Unsetenv("HORDE_HEADLESS") // it would silence the session-start hook under test
	code := m.Run()
	os.RemoveAll(root)
	os.Exit(code)
}
