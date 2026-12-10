# #034: Cross-platform process-tree resource stats (`ExecCmd.Stats`)

**Type**: feature
**GitHub Issue**: [#34](https://github.com/mainvec/procman/issues/34)
**Branch**: feat/34-process-tree-stats

## Progress

- [x] T1: Export `ProcessStats`, `ErrStatsUnsupported`, `ExecCmd.Stats()`, and portable tree selection
- [x] T2: macOS (`darwin`) implementation via `SysctlKinfoProcSlice` and `SYS_PROC_INFO` (`RUSAGE_INFO_V2`)
- [x] T3: Linux (`linux`) implementation via `/proc` (`stat`, `smaps_rollup`, `status`, `auxv`)
- [x] T4: Windows (`windows`) implementation via Job Objects / Toolhelp snapshot and `psapi.dll`
- [x] T5: Cross-platform unit, tree, post-exit, and `-race` tests
- [x] T6: Update `README.md` and `doc.go`

## Problem / Goal

Callers supervising long-running child process trees (such as LLM servers where a launcher
process spawns engine worker processes) need live memory and CPU usage across the supervised
process tree. Implementing this outside `procman` forces every consumer to duplicate fragile
OS-specific process walking, spawn slow subprocesses (`ps`/`top`), miss Apple Silicon Metal
unified GPU allocations, or risk PID-reuse races once a command exits.

`procman` already owns process-tree identity and lifecycle across platforms
(`WithProcessTreeTermination`, `TreeDone`, Unix process groups, Windows Job Objects), so it can
provide accurate, PID-reuse-safe resource snapshots directly on `ExecCmd`.

Success looks like: `ExecCmd.Stats()` returns summed `MemoryBytes`, `RSSBytes`, `CPUTime`, and
`ProcessCount` across the direct child and live descendants on `darwin`, `linux`, and `windows`
with `CGO_ENABLED=0`, zero subprocesses, and no additional module dependencies.

## Goals

- Point-in-time `ProcessStats` summed across the direct child and its live descendants on
  `darwin`, `linux`, and `windows`.
- Pure Go (`CGO_ENABLED=0`), zero subprocesses per call, and no new external dependencies
  beyond `golang.org/x/sys`.
- Accurate Apple Silicon unified memory accounting covering both anonymous Metal/IOKit GPU
  buffers (`ri_phys_footprint`) and clean `mmap`-backed files (`ri_resident_size`).
- Concurrency-safe (`-race`) and PID-reuse-safe: returns `ErrExecCmdNotStarted` before start,
  tracks leftover descendants until `TreeDone`, and returns `(ProcessStats{}, nil)` once
  `TreeDone` is closed without querying the OS.

## Non-goals

- **CPU percentage calculation.** `Stats()` reports cumulative `CPUTime`; callers compute CPU%
  by diffing `CPUTime` across their own sampling interval.
- **Descendants that leave the tree** (`setsid`, `setpgid`, Job Object breakaway) after the
  direct child has exited, consistent with `TreeDone` and `WithProcessTreeTermination`.
- **Unsupported Unix targets** (BSDs, Solaris, etc.). They compile cleanly and return
  `ErrStatsUnsupported`.

## Proposed Design

### Public API

```go
// ProcessStats is a point-in-time resource snapshot summed across a supervised
// command's live process tree (the direct child plus any live descendants).
type ProcessStats struct {
	// MemoryBytes is the OS physical memory footprint across the tree:
	//   - darwin:  sum of max(ri_phys_footprint, ri_resident_size) per process
	//   - linux:   sum of PSS (falling back to RSS) across the tree
	//   - windows: sum of WorkingSetSize across the tree
	MemoryBytes uint64

	// RSSBytes is the resident set size across the tree.
	RSSBytes uint64

	// CPUTime is cumulative user + system CPU time across the tree.
	// Callers compute CPU% by diffing CPUTime across their sampling interval.
	CPUTime time.Duration

	// ProcessCount is the number of live processes currently in the tree.
	ProcessCount int
}

var ErrStatsUnsupported = errors.New("process stats are unsupported on this platform")

func (c *ExecCmd) Stats() (ProcessStats, error)
```

### Lifecycle & PID-Reuse Safety

`Stats()` holds `c.mu.RLock()` across the state check and OS snapshot so concurrent `Stats()`
calls execute in parallel while `trackTree` and platform cleanup cannot tear down a tracked
tree or Job Object underneath an in-flight call:

1. **Before `Start` succeeds** (`!c.started`): returns `ProcessStats{}, ErrExecCmdNotStarted`.
2. **After `TreeDone`** (`c.status != ExecCmdStatusRunning && !c.treeTracked`): returns
   `ProcessStats{}, nil` immediately without issuing any OS query.
3. **Direct child running** (`c.status == ExecCmdStatusRunning`): `cmd.Wait()` has not reaped
   `c.pid`, so `c.pid` cannot be reused.
   - Unix with `WithProcessTreeTermination`: selects all live non-zombie processes matching
     `pgid == c.pid` or reachable via PPID from `c.pid` (or from any matched PGID member).
     Matching `pgid` retains grandchildren reparented to PID 1 when an intermediate parent
     exits.
   - Unix without `WithProcessTreeTermination`: selects `c.pid` and its live non-zombie PPID
     descendants only (never by PGID, which is shared with the supervisor).
   - Windows with a Job Object (`WithProcessTreeTermination` or `WithParentDeathCleanup`):
     queries the Job Object directly. If the job handle has already been closed, returns zero
     stats rather than falling back to PID walking.
   - Windows without a Job Object: walks the PPID tree from `c.pid` via a Toolhelp process
     snapshot.
4. **Direct child reaped, descendants still tracked** (`c.status != ExecCmdStatusRunning &&
   c.treeTracked`):
   - Unix: verifies `treeAlive(c)` first and selects **only** by `pgid == c.pid` (and their
     PPID descendants), never matching `pid == c.pid` or `ppid == c.pid`, because the reaped
     leader's PID may already have been reused while POSIX protects the populated PGID.
   - Windows: queries the still-open Job Object under `c.platform.mu`.

### Platform Implementations

#### macOS (`stats_darwin.go`)

- Enumerate all processes via `unix.SysctlKinfoProcSlice("kern.proc.all")` (`P_pid`, `Ppid`,
  `Pgid`, `P_stat`), skipping zombies (`P_stat == 5`).
- Query each selected PID via `unix.Syscall6(unix.SYS_PROC_INFO, procInfoCallPIDRusage,
  uintptr(pid), rusageInfoV2, 0, uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))` using
  a locally defined `rusageInfoV2` matching `<sys/resource.h>`'s `struct rusage_info_v2`.
- Skip PIDs returning `ESRCH`, `EPERM`, or `EACCES` (process vanished mid-scan or inaccessible).
- Sum `RSSBytes += info.ResidentSize`, `MemoryBytes += max(info.PhysFootprint,
  info.ResidentSize)`, and `CPUTime += machTicksToDuration(info.UserTime + info.SystemTime)`.
- Convert Mach absolute time ticks to `time.Duration` using `hw.tbfrequency` cached via
  `unix.SysctlUint64("hw.tbfrequency")` (1 GHz on `amd64`, 24 MHz on `arm64`) with
  overflow-safe 128-bit arithmetic (`math/bits`).

#### Linux (`stats_linux.go`)

- Scan numeric entries in `/proc` and read `/proc/<pid>/stat` once per entry, parsing from the
  last `')'` to safely handle spaces or parentheses in `comm`. Extract `state`, `ppid`, `pgrp`,
  `utime`, and `stime`; skip zombies (`state == 'Z'`).
- For each selected PID, parse `Pss:` and `Rss:` (kB) from `/proc/<pid>/smaps_rollup`, falling
  back to `VmRSS:` in `/proc/<pid>/status` when `smaps_rollup` is unavailable or unreadable.
  Skip PIDs that vanish mid-scan.
- Convert `utime + stime` ticks using `CLK_TCK` read once from `/proc/self/auxv` (`AT_CLKTCK`,
  fallback 100).

#### Windows (`stats_windows.go`)

- Load `GetProcessMemoryInfo` from `psapi.dll` via `windows.NewLazySystemDLL("psapi.dll")`.
- With a Job Object: under `c.platform.mu`, query `JobObjectBasicProcessIdList` (growing the
  buffer on `ERROR_MORE_DATA`) and `JobObjectBasicAccountingInformation` (`TotalUserTime +
  TotalKernelTime` in 100 ns units). For each PID, `OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION)`
  and `GetProcessMemoryInfo` for `WorkingSetSize`.
- Without a Job Object: walk `CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS, 0)` from `c.pid`
  and query `GetProcessMemoryInfo` + `windows.GetProcessTimes` per PID.

#### Other Unix (`stats_other.go`)

- Build tag `//go:build unix && !linux && !darwin`. Returns `ProcessStats{}, ErrStatsUnsupported`.

## Affected Modules

- `procman.go`: `ErrStatsUnsupported`.
- `stats.go`: `ProcessStats`, `ExecCmd.Stats()`, shared tree-selection and tick-conversion helpers.
- `stats_darwin.go`: macOS implementation.
- `stats_linux.go`: Linux implementation.
- `stats_windows.go`: Windows implementation.
- `stats_other.go`: stub for unsupported Unix targets.
- `stats_test.go`, `stats_internal_test.go`: portable unit, tree, tracked-orphan, post-exit,
  parser/selector, and `-race` tests.
- `README.md`, `doc.go`: document `ProcessStats` and `ExecCmd.Stats()`.

## Tasks

### T1: Export `ProcessStats`, `ErrStatsUnsupported`, `ExecCmd.Stats()`, and portable tree selection

**Outcome**: `ProcessStats`, `ErrStatsUnsupported`, `ExecCmd.Stats()`, and shared pure-Go tree
selection (`selectTreePIDs`) and tick conversion (`ticksToDuration`) exist with full
lifecycle/PID-reuse gating.

**Verification**: `stats_internal_test.go` covers `selectTreePIDs` (single process, multi-level
PPID tree, reparented grandchild in PGID, tracked orphan tree ignoring reused leader PID,
non-tree mode ignoring shared PGID, zombies excluded) and `ticksToDuration`.

**Notes.** Done. Added `stats.go` and `ErrStatsUnsupported` in `procman.go`.

### T2: macOS (`darwin`) implementation via `SysctlKinfoProcSlice` and `SYS_PROC_INFO` (`RUSAGE_INFO_V2`)

**Outcome**: `processStats` on `darwin` enumerates processes via `kern.proc.all`, queries
`RUSAGE_INFO_V2` via `SYS_PROC_INFO`, computes `max(ri_phys_footprint, ri_resident_size)` per
PID, and converts Mach ticks via `hw.tbfrequency`.

**Verification**: `stats_test.go` passes on macOS with `CGO_ENABLED=0` and `-race`.

**Notes.** Done. Verified `SYS_PROC_INFO` (`PROC_INFO_CALL_PIDRUSAGE = 9`, `RUSAGE_INFO_V2 = 2`)
with buffer passed in arg 5 (`a5`) and size in arg 6 (`a6`), and verified `hw.tbfrequency`
conversion matches `getrusage` on Apple Silicon (`arm64`) with zero new dependencies.

### T3: Linux (`linux`) implementation via `/proc`

**Outcome**: `processStats` on `linux` scans `/proc/<pid>/stat`, reads `smaps_rollup` with
`status` fallback, and converts ticks via `AT_CLKTCK`.

**Verification**: Parser unit tests in `stats_internal_test.go` (runnable on all OSes) plus
`GOOS=linux go build ./...` and Linux CI.

**Notes.** Done. Pure-Go `/proc` parsers live in `stats_linux_parse.go` so they are unit-tested
on every platform.

### T4: Windows (`windows`) implementation via Job Objects / Toolhelp snapshot and `psapi.dll`

**Outcome**: `processStats` on `windows` queries Job Objects when present and Toolhelp +
`GetProcessTimes` otherwise, using `psapi.dll` `GetProcessMemoryInfo` for `WorkingSetSize`.

**Verification**: `GOOS=windows go build ./...` and Windows CI (`stats_test.go`).

**Notes.** Done. Uses `windows.NewLazySystemDLL("psapi.dll")` and `[]uintptr` backing storage
for `JOBOBJECT_BASIC_PROCESS_ID_LIST` to guarantee alignment on 32-bit and 64-bit Windows.

### T5: Cross-platform unit, tree, post-exit, and `-race` tests

**Outcome**: Tests verify not-started (`ErrExecCmdNotStarted`), running single process (memory,
RSS, CPU, `ProcessCount == 1`), running parent+child tree (child memory included,
`ProcessCount >= 2`), tracked descendants between `Done` and `TreeDone`, post-`TreeDone` zero
stats, and concurrent `Stats()` calls across process exit under `-race`.

**Verification**: `go test ./... -race -count=1` and `CGO_ENABLED=0 go test ./... -count=1`.

**Notes.** Done.

### T6: Update `README.md` and `doc.go`

**Outcome**: Document `ExecCmd.Stats()` and `ProcessStats` semantics, platform memory
definitions, and lifecycle guarantees in `README.md` and `doc.go`.

**Verification**: `go vet ./...` and documentation review.

**Notes.** Done.
