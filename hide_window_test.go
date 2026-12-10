package procman_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	procman "github.com/mainvec/procman"
)

func TestWithHideWindowStartsAndStops(t *testing.T) {
	t.Run("direct", func(t *testing.T) {
		pm := procman.NewProcman()
		t.Cleanup(func() { _ = pm.Shutdown() })

		name, args := testSleepCommand(t, 30)
		cmd, err := pm.NewExecCmd(name, args,
			procman.WithHideWindow(),
			procman.WithGracePeriod(5*time.Second),
		)
		if err != nil {
			t.Fatalf("NewExecCmd: %v", err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if err := cmd.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if !cmd.IsExited() {
			t.Fatal("expected command to be exited after Stop")
		}
		if !cmd.StopRequested() {
			t.Fatal("expected StopRequested() to be true")
		}
		awaitTreeDone(t, cmd, time.Second)
	})

	t.Run("default option and process tree", func(t *testing.T) {
		pm, err := procman.NewProcmanWithOptions(
			procman.WithDefaultExecCmdOptions(
				procman.WithHideWindow(),
				procman.WithProcessTreeTermination(),
				procman.WithGracePeriod(5*time.Second),
			),
		)
		if err != nil {
			t.Fatalf("NewProcmanWithOptions: %v", err)
		}
		t.Cleanup(func() { _ = pm.Shutdown() })

		self, err := os.Executable()
		if err != nil {
			t.Fatalf("os.Executable: %v", err)
		}
		readyFile := filepath.Join(t.TempDir(), "ready")
		cmd, err := pm.NewExecCmdFromCmd(exec.Command(self, testStatsParentMode, "1", "1", readyFile))
		if err != nil {
			t.Fatalf("NewExecCmdFromCmd: %v", err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { killPIDFile(readyFile) })
		waitForFile(t, readyFile, 10*time.Second)

		if err := cmd.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		// With a positive grace period and process-tree termination, Stop
		// waits for TreeDone before returning.
		select {
		case <-cmd.TreeDone():
		default:
			t.Fatal("expected TreeDone to be closed when Stop returned")
		}
		if !cmd.StopRequested() {
			t.Fatal("expected StopRequested() to be true")
		}
	})
}
