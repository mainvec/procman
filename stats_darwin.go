//go:build darwin

package procman

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// PROC_INFO_CALL_PIDRUSAGE from XNU bsd/sys/proc_info.h.
	procInfoCallPIDRusage = 9
	// RUSAGE_INFO_V2 from <sys/resource.h>.
	rusageInfoV2 = 2
	// SZOMB from <sys/proc.h>.
	darwinSZOMB = 5
)

// rusageInfoV2Struct mirrors struct rusage_info_v2 in <sys/resource.h>.
type rusageInfoV2Struct struct {
	UUID               [16]byte
	UserTime           uint64
	SystemTime         uint64
	PkgIdleWkups       uint64
	InterruptWkups     uint64
	Pageins            uint64
	WiredSize          uint64
	ResidentSize       uint64
	PhysFootprint      uint64
	ProcStartAbstime   uint64
	ProcExitAbstime    uint64
	ChildUserTime      uint64
	ChildSystemTime    uint64
	ChildPkgIdleWkups  uint64
	ChildInterruptWkup uint64
	ChildPageins       uint64
	ChildElapsedAbs    uint64
	DiskIOBytesRead    uint64
	DiskIOBytesWritten uint64
}

var (
	darwinTimebaseOnce sync.Once
	darwinTimebaseFreq uint64
)

func machTimebaseFrequency() uint64 {
	darwinTimebaseOnce.Do(func() {
		if freq, err := unix.SysctlUint64("hw.tbfrequency"); err == nil && freq > 0 {
			darwinTimebaseFreq = freq
			return
		}
		if runtime.GOARCH == "amd64" {
			darwinTimebaseFreq = 1_000_000_000
		} else {
			darwinTimebaseFreq = 24_000_000
		}
	})
	return darwinTimebaseFreq
}

func darwinPIDRusage(pid int) (rusageInfoV2Struct, syscall.Errno) {
	var info rusageInfoV2Struct
	_, _, errno := unix.Syscall6(
		unix.SYS_PROC_INFO,
		procInfoCallPIDRusage,
		uintptr(pid),
		rusageInfoV2,
		0,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	return info, errno
}

func collectProcessStats(c *ExecCmd, leaderRunning bool) (ProcessStats, error) {
	if !leaderRunning && !treeAlive(c) {
		return ProcessStats{}, nil
	}

	kprocs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return ProcessStats{}, fmt.Errorf("enumerate processes: %w", err)
	}

	entries := make([]procEntry, 0, len(kprocs))
	for i := range kprocs {
		kp := &kprocs[i]
		entries = append(entries, procEntry{
			pid:    int(kp.Proc.P_pid),
			ppid:   int(kp.Eproc.Ppid),
			pgid:   int(kp.Eproc.Pgid),
			zombie: kp.Proc.P_stat == darwinSZOMB,
		})
	}

	pids := selectTreePIDs(entries, c.pid, leaderRunning, c.processTreeTermination)
	if len(pids) == 0 {
		return ProcessStats{}, nil
	}

	freq := machTimebaseFrequency()
	var (
		stats      ProcessStats
		totalTicks uint64
	)
	for _, pid := range pids {
		info, errno := darwinPIDRusage(pid)
		if errno != 0 {
			if errno == syscall.ESRCH || errno == syscall.EPERM || errno == syscall.EACCES {
				continue
			}
			return ProcessStats{}, fmt.Errorf("proc_pid_rusage pid %d: %w", pid, errno)
		}
		mem := info.PhysFootprint
		if info.ResidentSize > mem {
			mem = info.ResidentSize
		}
		stats.MemoryBytes += mem
		stats.RSSBytes += info.ResidentSize
		totalTicks += info.UserTime + info.SystemTime
		stats.ProcessCount++
	}
	stats.CPUTime = ticksToDuration(totalTicks, freq)
	return stats, nil
}
