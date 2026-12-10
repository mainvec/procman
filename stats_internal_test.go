package procman

import (
	"encoding/binary"
	"math"
	"os"
	"slices"
	"testing"
	"time"
)

func TestSelectTreePIDs(t *testing.T) {
	procs := []procEntry{
		{pid: 1, ppid: 0, pgid: 1},
		{pid: 10, ppid: 1, pgid: 10},    // supervisor
		{pid: 11, ppid: 10, pgid: 10},   // sibling sharing supervisor's pgid
		{pid: 100, ppid: 10, pgid: 100}, // direct child (tree leader)
		{pid: 101, ppid: 100, pgid: 100},
		{pid: 102, ppid: 101, pgid: 100},
		{pid: 103, ppid: 1, pgid: 100},                 // reparented grandchild still in pgid 100
		{pid: 104, ppid: 100, pgid: 100, zombie: true}, // zombie child
		{pid: 200, ppid: 10, pgid: 10},                 // non-tree child sharing pgid 10
		{pid: 201, ppid: 200, pgid: 10},
		{pid: 300, ppid: 1, pgid: 999}, // unrelated process
	}

	t.Run("leader running with PGID matching", func(t *testing.T) {
		got := selectTreePIDs(procs, 100, true, true)
		slices.Sort(got)
		want := []int{100, 101, 102, 103}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("leader running without PGID matching ignores shared PGID siblings", func(t *testing.T) {
		got := selectTreePIDs(procs, 200, true, false)
		slices.Sort(got)
		want := []int{200, 201}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("tracked orphans ignore recycled leader PID", func(t *testing.T) {
		// Leader PID 500 was reaped and recycled into unrelated pgid 888,
		// while orphaned descendant 501 (and its child 502) remain in pgid 500.
		reused := []procEntry{
			{pid: 500, ppid: 1, pgid: 888},
			{pid: 501, ppid: 1, pgid: 500},
			{pid: 502, ppid: 501, pgid: 500},
			{pid: 503, ppid: 500, pgid: 888},
		}
		got := selectTreePIDs(reused, 500, false, true)
		slices.Sort(got)
		want := []int{501, 502}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("zombie intermediate parent excluded while live child kept", func(t *testing.T) {
		withZombie := []procEntry{
			{pid: 400, ppid: 10, pgid: 400, zombie: true},
			{pid: 401, ppid: 400, pgid: 400},
		}
		got := selectTreePIDs(withZombie, 400, true, false)
		want := []int{401}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("invalid inputs return nil", func(t *testing.T) {
		if got := selectTreePIDs(procs, 0, true, true); len(got) != 0 {
			t.Fatalf("expected empty for pid 0, got %v", got)
		}
		if got := selectTreePIDs(procs, 100, false, false); len(got) != 0 {
			t.Fatalf("expected empty when neither leaderRunning nor matchPGID, got %v", got)
		}
	})
}

func TestTicksToDuration(t *testing.T) {
	tests := []struct {
		name  string
		ticks uint64
		freq  uint64
		want  time.Duration
	}{
		{name: "zero ticks", ticks: 0, freq: 100, want: 0},
		{name: "zero freq", ticks: 100, freq: 0, want: 0},
		{name: "linux 100Hz", ticks: 150, freq: 100, want: 1500 * time.Millisecond},
		{name: "darwin amd64 1GHz", ticks: 123_456_789, freq: 1_000_000_000, want: 123_456_789 * time.Nanosecond},
		{name: "darwin arm64 24MHz 1s", ticks: 24_000_000, freq: 24_000_000, want: time.Second},
		{name: "darwin arm64 24MHz fractional", ticks: 24, freq: 24_000_000, want: time.Microsecond},
		{name: "large ticks no overflow", ticks: 24_000_000 * 86400 * 365, freq: 24_000_000, want: 365 * 24 * time.Hour},
		{name: "saturates at MaxInt64", ticks: math.MaxUint64, freq: 1, want: time.Duration(math.MaxInt64)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ticksToDuration(tc.ticks, tc.freq); got != tc.want {
				t.Fatalf("ticksToDuration(%d, %d) = %v, want %v", tc.ticks, tc.freq, got, tc.want)
			}
		})
	}
}

func TestParseLinuxProcStat(t *testing.T) {
	t.Run("comm with spaces and parentheses", func(t *testing.T) {
		line := []byte("4242 (my (weird) proc) S 100 100 100 0 -1 4194304 10 0 0 0 123 45 0 0 20 0 1 0 999\n")
		st, ok := parseLinuxProcStat(line)
		if !ok {
			t.Fatal("parseLinuxProcStat returned ok=false")
		}
		if st.state != 'S' || st.ppid != 100 || st.pgrp != 100 || st.utime != 123 || st.stime != 45 {
			t.Fatalf("unexpected stat: %+v", st)
		}
	})

	t.Run("zombie process", func(t *testing.T) {
		line := []byte("77 (defunct) Z 1 77 77 0 -1 0 0 0 0 0 5 2 0 0 20 0 1 0 10\n")
		st, ok := parseLinuxProcStat(line)
		if !ok {
			t.Fatal("parseLinuxProcStat returned ok=false")
		}
		if st.state != 'Z' || st.ppid != 1 || st.pgrp != 77 || st.utime != 5 || st.stime != 2 {
			t.Fatalf("unexpected stat: %+v", st)
		}
	})

	t.Run("malformed", func(t *testing.T) {
		if _, ok := parseLinuxProcStat([]byte("no closing paren")); ok {
			t.Fatal("expected failure on malformed stat")
		}
		if _, ok := parseLinuxProcStat([]byte("1 (short) S 0 1")); ok {
			t.Fatal("expected failure on truncated stat")
		}
	})
}

func TestParseLinuxMemoryFiles(t *testing.T) {
	rollup := []byte(`55a6f3c00000-7fff92b00000 ---p 00000000 00:00 0 [rollup]
Rss:               12344 kB
Pss:                8192 kB
Pss_Anon:           6000 kB
`)
	pss, rss, hasPSS, hasRSS := parseLinuxSmapsRollup(rollup)
	if !hasPSS || !hasRSS {
		t.Fatalf("expected hasPSS and hasRSS, got %v %v", hasPSS, hasRSS)
	}
	if pss != 8192*1024 || rss != 12344*1024 {
		t.Fatalf("got pss=%d rss=%d", pss, rss)
	}

	status := []byte("Name:\tworker\nVmPeak:\t   50000 kB\nVmRSS:\t   24576 kB\nThreads:\t4\n")
	vmRSS, ok := parseLinuxStatusVmRSS(status)
	if !ok || vmRSS != 24576*1024 {
		t.Fatalf("parseLinuxStatusVmRSS = (%d, %v), want (%d, true)", vmRSS, ok, 24576*1024)
	}
}

func TestParseLinuxAuxvClkTck(t *testing.T) {
	t.Run("64-bit little-endian", func(t *testing.T) {
		buf := make([]byte, 16*3)
		binary.LittleEndian.PutUint64(buf[0:8], 6) // AT_PAGESZ
		binary.LittleEndian.PutUint64(buf[8:16], 4096)
		binary.LittleEndian.PutUint64(buf[16:24], linuxATClkTck)
		binary.LittleEndian.PutUint64(buf[24:32], 100)
		// final 16 bytes are AT_NULL (0, 0)
		v, ok := parseLinuxAuxvClkTck(buf, 8, binary.LittleEndian)
		if !ok || v != 100 {
			t.Fatalf("got (%d, %v), want (100, true)", v, ok)
		}
	})

	t.Run("32-bit big-endian", func(t *testing.T) {
		buf := make([]byte, 8*2)
		binary.BigEndian.PutUint32(buf[0:4], linuxATClkTck)
		binary.BigEndian.PutUint32(buf[4:8], 250)
		v, ok := parseLinuxAuxvClkTck(buf, 4, binary.BigEndian)
		if !ok || v != 250 {
			t.Fatalf("got (%d, %v), want (250, true)", v, ok)
		}
	})

	t.Run("stops at AT_NULL", func(t *testing.T) {
		buf := make([]byte, 16*2)
		binary.LittleEndian.PutUint64(buf[16:24], linuxATClkTck)
		binary.LittleEndian.PutUint64(buf[24:32], 100)
		if _, ok := parseLinuxAuxvClkTck(buf, 8, binary.LittleEndian); ok {
			t.Fatal("expected parseLinuxAuxvClkTck to stop at AT_NULL")
		}
	})
}

func TestStatsNeverQueriesAfterTreeDone(t *testing.T) {
	// Point an already-finished command at os.Getpid() (a live process) to prove
	// Stats short-circuits without inspecting a recycled PID.
	c := &ExecCmd{
		started:     true,
		status:      ExecCmdStatusExited,
		treeTracked: false,
		pid:         os.Getpid(),
		doneChan:    make(chan struct{}),
		treeDone:    make(chan struct{}),
	}
	close(c.doneChan)
	close(c.treeDone)

	stats, err := c.Stats()
	if err != nil {
		t.Fatalf("Stats() error = %v, want nil", err)
	}
	if stats != (ProcessStats{}) {
		t.Fatalf("Stats() = %+v, want zero ProcessStats", stats)
	}
}
