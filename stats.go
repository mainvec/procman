package procman

import (
	"math"
	"math/bits"
	"time"
)

// ProcessStats is a point-in-time resource snapshot summed across a supervised
// command's live process tree (the direct child plus any live descendants).
type ProcessStats struct {
	// MemoryBytes is the OS physical memory footprint across the tree:
	//   - darwin:  sum of max(ri_phys_footprint, ri_resident_size) per process
	//              (accounts for both Metal unified GPU allocations and clean mmap files)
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

// Stats returns a point-in-time resource snapshot summed across the command's
// live process tree (the direct child and any live descendants).
//
// Stats returns ErrExecCmdNotStarted before Start succeeds. Once TreeDone has
// closed — meaning the direct child has been reaped and nothing remains in its
// tree — Stats returns a zero ProcessStats and a nil error without querying the
// operating system, so a recycled PID is never inspected.
//
// Between Done and TreeDone, while WithProcessTreeTermination is tracking
// leftover descendants, Stats reports the resource usage of those remaining
// descendants. On platforms without a stats implementation, Stats returns
// ErrStatsUnsupported.
func (c *ExecCmd) Stats() (ProcessStats, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.started {
		return ProcessStats{}, ErrExecCmdNotStarted
	}
	leaderRunning := c.status == ExecCmdStatusRunning
	if !leaderRunning && !c.treeTracked {
		return ProcessStats{}, nil
	}
	return collectProcessStats(c, leaderRunning)
}

type procEntry struct {
	pid    int
	ppid   int
	pgid   int
	zombie bool
}

// selectTreePIDs returns the live (non-zombie) PIDs belonging to a command's
// process tree from a system process snapshot.
//
// When leaderRunning is true, rootPID and all of its PPID descendants are
// included; when matchPGID is also true, all live processes with pgid == rootPID
// (and their descendants) are included as well, catching grandchildren
// reparented after an intermediate parent exits.
//
// When leaderRunning is false (the direct child has been reaped while its tree
// is still tracked), only processes matching pgid == rootPID and their
// descendants are included so a recycled rootPID is never matched.
func selectTreePIDs(procs []procEntry, rootPID int, leaderRunning, matchPGID bool) []int {
	if rootPID <= 0 || (!leaderRunning && !matchPGID) {
		return nil
	}

	children := make(map[int][]int, len(procs))
	alive := make(map[int]bool, len(procs))
	for _, p := range procs {
		if p.pid <= 0 {
			continue
		}
		if !p.zombie {
			alive[p.pid] = true
		}
		if p.ppid > 0 && p.ppid != p.pid {
			children[p.ppid] = append(children[p.ppid], p.pid)
		}
	}

	visited := make(map[int]bool)
	queue := make([]int, 0, 8)
	enqueue := func(pid int) {
		if pid > 0 && !visited[pid] {
			visited[pid] = true
			queue = append(queue, pid)
		}
	}

	if leaderRunning {
		enqueue(rootPID)
	}
	if matchPGID {
		for _, p := range procs {
			if p.pgid == rootPID && !p.zombie {
				enqueue(p.pid)
			}
		}
	}

	var result []int
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if alive[cur] {
			result = append(result, cur)
		}
		for _, child := range children[cur] {
			enqueue(child)
		}
	}
	return result
}

// ticksToDuration converts a tick count at frequency freq (ticks per second)
// into a time.Duration without intermediate uint64 overflow.
func ticksToDuration(ticks, freq uint64) time.Duration {
	if ticks == 0 || freq == 0 {
		return 0
	}
	hi, lo := bits.Mul64(ticks, uint64(time.Second))
	if hi >= freq {
		return time.Duration(math.MaxInt64)
	}
	ns, _ := bits.Div64(hi, lo, freq)
	if ns > math.MaxInt64 {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(ns)
}
