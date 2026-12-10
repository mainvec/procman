//go:build windows

package procman

import (
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	psapiDLL                = windows.NewLazySystemDLL("psapi.dll")
	procGetProcessMemoryInf = psapiDLL.NewProc("GetProcessMemoryInfo")
)

// processMemoryCounters mirrors PROCESS_MEMORY_COUNTERS from <psapi.h>.
type processMemoryCounters struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
}

func getProcessWorkingSet(h windows.Handle) (uint64, error) {
	pmc := processMemoryCounters{
		cb: uint32(unsafe.Sizeof(processMemoryCounters{})),
	}
	r1, _, err := procGetProcessMemoryInf.Call(
		uintptr(h),
		uintptr(unsafe.Pointer(&pmc)),
		uintptr(pmc.cb),
	)
	if r1 == 0 {
		return 0, err
	}
	return uint64(pmc.workingSetSize), nil
}

func filetimeToDuration(ft windows.Filetime) time.Duration {
	ticks := uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
	return time.Duration(ticks) * 100 * time.Nanosecond
}

// jobProcessIDListHeader mirrors the fixed header of JOBOBJECT_BASIC_PROCESS_ID_LIST.
type jobProcessIDListHeader struct {
	numberOfAssignedProcesses uint32
	numberOfProcessIDsInList  uint32
}

func queryJobProcessIDs(job windows.Handle) ([]uint32, error) {
	const headerSize = unsafe.Sizeof(jobProcessIDListHeader{})
	const elemSize = unsafe.Sizeof(uintptr(0))
	const headerWords = (headerSize + elemSize - 1) / elemSize

	capacity := 64
	for {
		words := make([]uintptr, int(headerWords)+capacity)
		bufPtr := unsafe.Pointer(&words[0])
		err := windows.QueryInformationJobObject(
			job,
			windows.JobObjectBasicProcessIdList,
			uintptr(bufPtr),
			uint32(uintptr(len(words))*elemSize),
			nil,
		)
		hdr := (*jobProcessIDListHeader)(bufPtr)
		if errors.Is(err, windows.ERROR_MORE_DATA) {
			nextCap := capacity * 2
			if int(hdr.numberOfAssignedProcesses)+16 > nextCap {
				nextCap = int(hdr.numberOfAssignedProcesses) + 16
			}
			capacity = nextCap
			continue
		}
		if err != nil {
			return nil, err
		}
		n := int(hdr.numberOfProcessIDsInList)
		if n == 0 {
			return nil, nil
		}
		if n > capacity {
			n = capacity
		}
		pids := make([]uint32, n)
		for i := 0; i < n; i++ {
			pids[i] = uint32(words[int(headerWords)+i])
		}
		return pids, nil
	}
}

func collectProcessStats(c *ExecCmd, leaderRunning bool) (ProcessStats, error) {
	if c.processTreeTermination || c.parentDeathCleanup {
		return collectJobObjectStats(c)
	}
	if !leaderRunning {
		return ProcessStats{}, nil
	}
	return collectSnapshotStats(c.pid)
}

func collectJobObjectStats(c *ExecCmd) (ProcessStats, error) {
	c.platform.mu.Lock()
	job := c.platform.job
	if job == 0 {
		c.platform.mu.Unlock()
		return ProcessStats{}, nil
	}
	var acct jobBasicAccounting
	acctErr := windows.QueryInformationJobObject(
		job,
		windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&acct)),
		uint32(unsafe.Sizeof(acct)),
		nil,
	)
	pids, pidsErr := queryJobProcessIDs(job)
	c.platform.mu.Unlock()

	if acctErr != nil {
		return ProcessStats{}, fmt.Errorf("query Job Object accounting: %w", acctErr)
	}
	if pidsErr != nil {
		return ProcessStats{}, fmt.Errorf("query Job Object process list: %w", pidsErr)
	}

	var stats ProcessStats
	for _, pid := range pids {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			continue
		}
		ws, memErr := getProcessWorkingSet(h)
		_ = windows.CloseHandle(h)
		if memErr != nil {
			continue
		}
		stats.MemoryBytes += ws
		stats.RSSBytes += ws
		stats.ProcessCount++
	}
	if stats.ProcessCount > 0 {
		stats.CPUTime = time.Duration(acct.TotalUserTime+acct.TotalKernelTime) * 100 * time.Nanosecond
	}
	return stats, nil
}

func collectSnapshotStats(rootPID int) (ProcessStats, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return ProcessStats{}, fmt.Errorf("process snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)

	var entries []procEntry
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		entries = append(entries, procEntry{
			pid:  int(entry.ProcessID),
			ppid: int(entry.ParentProcessID),
		})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return ProcessStats{}, fmt.Errorf("walk process snapshot: %w", err)
	}

	pids := selectTreePIDs(entries, rootPID, true, false)
	var stats ProcessStats
	for _, pid := range pids {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err != nil {
			continue
		}
		ws, memErr := getProcessWorkingSet(h)
		var creation, exit, kernel, user windows.Filetime
		timeErr := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user)
		_ = windows.CloseHandle(h)
		if memErr != nil {
			continue
		}
		stats.MemoryBytes += ws
		stats.RSSBytes += ws
		if timeErr == nil {
			stats.CPUTime += filetimeToDuration(kernel) + filetimeToDuration(user)
		}
		stats.ProcessCount++
	}
	return stats, nil
}
