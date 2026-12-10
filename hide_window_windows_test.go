//go:build windows

package procman_test

import (
	"bytes"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	procman "github.com/mainvec/procman"
)

func TestCallerCreateNoWindowStopsCleanly(t *testing.T) {
	pm := procman.NewProcman()
	t.Cleanup(func() { _ = pm.Shutdown() })

	name, args := testSleepCommand(t, 30)
	raw := exec.Command(name, args...)
	raw.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	cmd, err := pm.NewExecCmdFromCmd(raw,
		procman.WithProcessTreeTermination(),
		procman.WithGracePeriod(5*time.Second),
	)
	if err != nil {
		t.Fatalf("NewExecCmdFromCmd: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := cmd.Stop(); err != nil {
		t.Fatalf("Stop() on caller CREATE_NO_WINDOW child = %v, want nil", err)
	}
	if !cmd.IsExited() {
		t.Fatal("expected command to be exited after Stop")
	}
}

// TestNoConsoleHostStopsChildCleanly launches the test binary with
// DETACHED_PROCESS so the child test process has no attached console (matching
// a -H windowsgui host or Windows Service) and verifies that Stop returns nil
// when stopping children without WithHideWindow.
func TestNoConsoleHostStopsChildCleanly(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	var out bytes.Buffer
	helper := exec.Command(self, "-test.v", "-test.run=^TestNoConsoleHostHelper$")
	helper.Env = append(os.Environ(), "PROCMAN_NO_CONSOLE_HELPER=1")
	helper.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS,
	}
	helper.Stdout = &out
	helper.Stderr = &out
	if err := helper.Run(); err != nil {
		t.Fatalf("no-console helper failed: %v\noutput:\n%s", err, out.String())
	}
}

func TestNoConsoleHostHelper(t *testing.T) {
	if os.Getenv("PROCMAN_NO_CONSOLE_HELPER") != "1" {
		t.Skip("not helper mode")
	}

	for _, withTree := range []bool{false, true} {
		name := "direct"
		if withTree {
			name = "process-tree"
		}
		t.Run(name, func(t *testing.T) {
			pm := procman.NewProcman()
			t.Cleanup(func() { _ = pm.Shutdown() })

			bin, args := testSleepCommand(t, 30)
			opts := []procman.ExecCmdOption{procman.WithGracePeriod(5 * time.Second)}
			if withTree {
				opts = append(opts, procman.WithProcessTreeTermination())
			}
			cmd, err := pm.NewExecCmd(bin, args, opts...)
			if err != nil {
				t.Fatalf("NewExecCmd: %v", err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if err := cmd.Stop(); err != nil {
				t.Fatalf("Stop from console-less host = %v, want nil", err)
			}
			if !cmd.IsExited() {
				t.Fatal("expected exited after Stop")
			}
			if !cmd.StopRequested() {
				t.Fatal("expected StopRequested() after Stop")
			}
			select {
			case <-cmd.TreeDone():
			default:
				t.Fatal("expected TreeDone to be closed when Stop returned")
			}
		})
	}
}
