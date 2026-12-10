package procman_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	procman "github.com/mainvec/procman"
)

const (
	testStatsWorkerMode = "--procman-stats-worker"
	testStatsParentMode = "--procman-stats-parent"
)

func init() {
	if len(os.Args) < 2 {
		return
	}

	switch os.Args[1] {
	case testStatsWorkerMode:
		if len(os.Args) < 5 {
			os.Exit(2)
		}
		allocMiB, err := strconv.Atoi(os.Args[2])
		if err != nil {
			os.Exit(2)
		}
		burnMs, err := strconv.Atoi(os.Args[3])
		if err != nil {
			os.Exit(2)
		}
		readyFile := os.Args[4]

		buf := make([]byte, allocMiB*1024*1024)
		for i := 0; i < len(buf); i += 4096 {
			buf[i] = byte(i/4096 + 1)
		}
		burnCPU(time.Duration(burnMs) * time.Millisecond)

		if err := os.WriteFile(readyFile, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			os.Exit(2)
		}
		time.Sleep(30 * time.Second)
		runtime.KeepAlive(buf)
		os.Exit(0)

	case testStatsParentMode:
		if len(os.Args) < 5 {
			os.Exit(2)
		}
		childAllocMiB := os.Args[2]
		childBurnMs := os.Args[3]
		readyFile := os.Args[4]

		self, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		childReady := readyFile + ".child"
		child := exec.Command(self, testStatsWorkerMode, childAllocMiB, childBurnMs, childReady)
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(childReady); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := os.Stat(childReady); err != nil {
			_ = child.Process.Kill()
			os.Exit(2)
		}
		if err := os.WriteFile(readyFile, []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			_ = child.Process.Kill()
			os.Exit(2)
		}
		_ = child.Wait()
		os.Exit(0)
	}
}

func burnCPU(d time.Duration) {
	if d <= 0 {
		return
	}
	start := time.Now()
	var sink uint64
	for time.Since(start) < d {
		for i := range 10000 {
			sink += uint64(i) * 31
		}
	}
	if sink == 0 {
		os.Exit(3)
	}
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("file %s did not appear within %v", path, timeout)
}

func TestStatsBeforeStart(t *testing.T) {
	pm := procman.NewProcman()
	t.Cleanup(func() { _ = pm.Shutdown() })

	name, args := testSleepCommand(t, 5)
	cmd, err := pm.NewExecCmd(name, args)
	if err != nil {
		t.Fatalf("NewExecCmd: %v", err)
	}
	if _, err := cmd.Stats(); !errors.Is(err, procman.ErrExecCmdNotStarted) {
		t.Fatalf("Stats() before Start = %v, want ErrExecCmdNotStarted", err)
	}

	// A command whose Start fails must also report ErrExecCmdNotStarted.
	bad, err := pm.NewExecCmd(filepath.Join(t.TempDir(), "does-not-exist"), nil)
	if err != nil {
		t.Fatalf("NewExecCmd(bad): %v", err)
	}
	if err := bad.Start(); err == nil {
		t.Fatal("expected Start to fail for missing binary")
	}
	if _, err := bad.Stats(); !errors.Is(err, procman.ErrExecCmdNotStarted) {
		t.Fatalf("Stats() after failed Start = %v, want ErrExecCmdNotStarted", err)
	}
}

func TestStatsSingleProcess(t *testing.T) {
	for _, withTree := range []bool{false, true} {
		name := "direct"
		if withTree {
			name = "process-tree"
		}
		t.Run(name, func(t *testing.T) {
			pm := procman.NewProcman()
			t.Cleanup(func() { _ = pm.Shutdown() })

			self, err := os.Executable()
			if err != nil {
				t.Fatalf("os.Executable: %v", err)
			}
			readyFile := filepath.Join(t.TempDir(), "ready")
			var opts []procman.ExecCmdOption
			opts = append(opts, procman.WithGracePeriod(2*time.Second))
			if withTree {
				opts = append(opts, procman.WithProcessTreeTermination())
			}
			cmd, err := pm.NewExecCmd(self, procman.Args(testStatsWorkerMode, "24", "60", readyFile), opts...)
			if err != nil {
				t.Fatalf("NewExecCmd: %v", err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatalf("Start: %v", err)
			}
			waitForFile(t, readyFile, 10*time.Second)

			stats, err := cmd.Stats()
			if err != nil {
				t.Fatalf("Stats: %v", err)
			}
			if stats.ProcessCount != 1 {
				t.Errorf("ProcessCount = %d, want 1", stats.ProcessCount)
			}
			const minExpectedMem = 16 * 1024 * 1024
			if stats.MemoryBytes < minExpectedMem {
				t.Errorf("MemoryBytes = %d, want >= %d", stats.MemoryBytes, minExpectedMem)
			}
			if stats.RSSBytes < minExpectedMem {
				t.Errorf("RSSBytes = %d, want >= %d", stats.RSSBytes, minExpectedMem)
			}
			if runtime.GOOS == "darwin" && stats.MemoryBytes < stats.RSSBytes {
				t.Errorf("darwin MemoryBytes (%d) < RSSBytes (%d)", stats.MemoryBytes, stats.RSSBytes)
			}
			if stats.CPUTime <= 0 {
				t.Errorf("CPUTime = %v, want > 0", stats.CPUTime)
			}

			if err := cmd.Stop(); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			awaitTreeDone(t, cmd, 5*time.Second)

			post, err := cmd.Stats()
			if err != nil {
				t.Fatalf("post-exit Stats: %v", err)
			}
			if post != (procman.ProcessStats{}) {
				t.Errorf("post-exit Stats = %+v, want zero", post)
			}
		})
	}
}

func TestStatsProcessTreeIncludesChild(t *testing.T) {
	for _, withTree := range []bool{false, true} {
		name := "direct"
		if withTree {
			name = "process-tree"
		}
		t.Run(name, func(t *testing.T) {
			pm := procman.NewProcman()
			t.Cleanup(func() { _ = pm.Shutdown() })

			self, err := os.Executable()
			if err != nil {
				t.Fatalf("os.Executable: %v", err)
			}
			readyFile := filepath.Join(t.TempDir(), "ready")
			opts := []procman.ExecCmdOption{procman.WithGracePeriod(2 * time.Second)}
			if withTree {
				opts = append(opts, procman.WithProcessTreeTermination())
			}
			cmd, err := pm.NewExecCmd(self, procman.Args(testStatsParentMode, "32", "60", readyFile), opts...)
			if err != nil {
				t.Fatalf("NewExecCmd: %v", err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatalf("Start: %v", err)
			}
			t.Cleanup(func() {
				killPIDFile(readyFile)
			})
			waitForFile(t, readyFile, 10*time.Second)

			stats, err := cmd.Stats()
			if err != nil {
				t.Fatalf("Stats: %v", err)
			}
			if stats.ProcessCount < 2 {
				t.Errorf("ProcessCount = %d, want >= 2 (parent + child)", stats.ProcessCount)
			}
			const minExpectedMem = 24 * 1024 * 1024
			if stats.MemoryBytes < minExpectedMem {
				t.Errorf("MemoryBytes = %d, want >= %d (must include child's 32 MiB)", stats.MemoryBytes, minExpectedMem)
			}
			if stats.RSSBytes < minExpectedMem {
				t.Errorf("RSSBytes = %d, want >= %d (must include child's 32 MiB)", stats.RSSBytes, minExpectedMem)
			}
			if stats.CPUTime <= 0 {
				t.Errorf("CPUTime = %v, want > 0", stats.CPUTime)
			}

			if err := cmd.Stop(); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			awaitTreeDone(t, cmd, 5*time.Second)

			post, err := cmd.Stats()
			if err != nil {
				t.Fatalf("post-exit Stats: %v", err)
			}
			if post != (procman.ProcessStats{}) {
				t.Errorf("post-exit Stats = %+v, want zero", post)
			}
		})
	}
}

func TestStatsTrackedDescendantsAfterLeaderExits(t *testing.T) {
	pm := procman.NewProcman()
	t.Cleanup(func() { _ = pm.Shutdown() })

	cmd := startLeavingDescendant(t, pm, 30,
		procman.WithProcessTreeTermination(),
		procman.WithGracePeriod(5*time.Second),
	)
	assertTreeTracked(t, cmd)

	stats, err := cmd.Stats()
	if err != nil {
		t.Fatalf("Stats while tracked: %v", err)
	}
	if stats.ProcessCount < 1 {
		t.Errorf("ProcessCount = %d, want >= 1 for tracked descendant", stats.ProcessCount)
	}
	if stats.MemoryBytes == 0 || stats.RSSBytes == 0 {
		t.Errorf("expected non-zero memory for tracked descendant, got %+v", stats)
	}

	if err := cmd.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	awaitTreeDone(t, cmd, 5*time.Second)

	post, err := cmd.Stats()
	if err != nil {
		t.Fatalf("Stats after TreeDone: %v", err)
	}
	if post != (procman.ProcessStats{}) {
		t.Errorf("Stats after TreeDone = %+v, want zero", post)
	}
}

func TestStatsConcurrentAcrossExit(t *testing.T) {
	pm := procman.NewProcman()
	t.Cleanup(func() { _ = pm.Shutdown() })

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	readyFile := filepath.Join(t.TempDir(), "ready")
	cmd, err := pm.NewExecCmd(
		self,
		procman.Args(testStatsParentMode, "8", "10", readyFile),
		procman.WithProcessTreeTermination(),
		procman.WithGracePeriod(2*time.Second),
	)
	if err != nil {
		t.Fatalf("NewExecCmd: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { killPIDFile(readyFile) })
	waitForFile(t, readyFile, 10*time.Second)

	stopPolling := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopPolling:
					return
				default:
					if _, err := cmd.Stats(); err != nil {
						select {
						case errs <- err:
						default:
						}
						return
					}
				}
			}
		}()
	}

	time.Sleep(50 * time.Millisecond)
	if err := cmd.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	awaitTreeDone(t, cmd, 5*time.Second)
	time.Sleep(50 * time.Millisecond)
	close(stopPolling)
	wg.Wait()

	select {
	case err := <-errs:
		t.Fatalf("concurrent Stats error: %v", err)
	default:
	}

	post, err := cmd.Stats()
	if err != nil {
		t.Fatalf("post-exit Stats: %v", err)
	}
	if post != (procman.ProcessStats{}) {
		t.Errorf("post-exit Stats = %+v, want zero", post)
	}
}
