//go:build linux

package procman

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"syscall"
	"unsafe"
)

var (
	linuxClkTckOnce sync.Once
	linuxClkTckVal  uint64
)

func linuxClkTck() uint64 {
	linuxClkTckOnce.Do(func() {
		linuxClkTckVal = 100
		data, err := os.ReadFile("/proc/self/auxv")
		if err != nil {
			return
		}
		if v, ok := parseLinuxAuxvClkTck(data, int(unsafe.Sizeof(uintptr(0))), binary.NativeEndian); ok {
			linuxClkTckVal = v
		}
	})
	return linuxClkTckVal
}

func readLinuxProcessMemory(pid int) (memBytes, rssBytes uint64, exists bool, err error) {
	prefix := "/proc/" + strconv.Itoa(pid)
	if data, readErr := os.ReadFile(prefix + "/smaps_rollup"); readErr == nil {
		pss, rss, hasPSS, hasRSS := parseLinuxSmapsRollup(data)
		if hasPSS || hasRSS {
			if !hasPSS {
				pss = rss
			}
			return pss, rss, true, nil
		}
	} else if isLinuxProcessGone(readErr) {
		return 0, 0, false, nil
	}

	data, readErr := os.ReadFile(prefix + "/status")
	if readErr != nil {
		if isLinuxProcessGone(readErr) || errors.Is(readErr, os.ErrPermission) {
			return 0, 0, false, nil
		}
		return 0, 0, false, readErr
	}
	rss, _ := parseLinuxStatusVmRSS(data)
	return rss, rss, true, nil
}

func isLinuxProcessGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EINVAL)
}

func collectProcessStats(c *ExecCmd, leaderRunning bool) (ProcessStats, error) {
	if !leaderRunning && !treeAlive(c) {
		return ProcessStats{}, nil
	}

	dirEntries, err := os.ReadDir("/proc")
	if err != nil {
		return ProcessStats{}, fmt.Errorf("read /proc: %w", err)
	}

	entries := make([]procEntry, 0, len(dirEntries))
	cpuTicksByPID := make(map[int]uint64, len(dirEntries))
	for _, de := range dirEntries {
		if !de.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(de.Name())
		if err != nil || pid <= 0 {
			continue
		}
		data, err := os.ReadFile("/proc/" + de.Name() + "/stat")
		if err != nil {
			continue
		}
		st, ok := parseLinuxProcStat(data)
		if !ok {
			continue
		}
		entries = append(entries, procEntry{
			pid:    pid,
			ppid:   st.ppid,
			pgid:   st.pgrp,
			zombie: st.state == 'Z',
		})
		cpuTicksByPID[pid] = st.utime + st.stime
	}

	pids := selectTreePIDs(entries, c.pid, leaderRunning, c.processTreeTermination)
	if len(pids) == 0 {
		return ProcessStats{}, nil
	}

	var (
		stats      ProcessStats
		totalTicks uint64
	)
	for _, pid := range pids {
		mem, rss, exists, err := readLinuxProcessMemory(pid)
		if err != nil {
			return ProcessStats{}, fmt.Errorf("read memory for pid %d: %w", pid, err)
		}
		if !exists {
			continue
		}
		stats.MemoryBytes += mem
		stats.RSSBytes += rss
		totalTicks += cpuTicksByPID[pid]
		stats.ProcessCount++
	}
	stats.CPUTime = ticksToDuration(totalTicks, linuxClkTck())
	return stats, nil
}
