package horde

import (
	"bytes"
	"strings"
	"testing"
)

// horde menu is dispatched and listed in the usage.
func TestMenuDispatch(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"menu"}, &out, &errOut); code != 64 || !strings.Contains(errOut.String(), "usage: horde menu") {
		t.Fatalf("exit %d: %q", code, errOut.String())
	}
	if !strings.Contains(cliUsage, "horde menu <task dir> [--pick <1-9> | --escape]") {
		t.Errorf("usage lacks horde menu")
	}
}
