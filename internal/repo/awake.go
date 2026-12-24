package repo

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
)

// KeepAwake prevents idle sleep on macOS while the process runs by starting
// `caffeinate -i -w <pid>` from PATH in its own process group without waiting
// for it, so terminal Ctrl-C does not kill it during signal cleanup while -w
// still exits it with the process (including after a kill). On other systems
// or when HORDE_AWAKE=1 is already set it does nothing. A missing or failing
// caffeinate is ignored silently. Standard streams are left nil (os.DevNull)
// so caffeinate cannot read parent input, print output, or hold pipes open.
// On a successful start it sets HORDE_AWAKE=1 so child processes do not start
// a second caffeinate.
func KeepAwake() {
	keepAwake(runtime.GOOS)
}

func keepAwake(goos string) {
	if goos != "darwin" || os.Getenv("HORDE_AWAKE") == "1" {
		return
	}
	cmd := exec.Command("caffeinate", "-i", "-w", strconv.Itoa(os.Getpid())) // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- literal program name; no shell
	// Own process group so terminal Ctrl-C does not drop sleep protection while gate/ship clean up.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return
	}
	_ = cmd.Process.Release()
	_ = os.Setenv("HORDE_AWAKE", "1")
}
