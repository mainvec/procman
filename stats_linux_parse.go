package procman

import (
	"bytes"
	"encoding/binary"
	"strconv"
	"strings"
)

type linuxStatInfo struct {
	state byte
	ppid  int
	pgrp  int
	utime uint64
	stime uint64
}

// parseLinuxProcStat extracts state, ppid, pgrp, utime, and stime from the
// contents of /proc/<pid>/stat.
func parseLinuxProcStat(data []byte) (linuxStatInfo, bool) {
	// Field 2 is (<comm>), which may contain spaces or parentheses.
	idx := bytes.LastIndexByte(data, ')')
	if idx < 0 || idx+1 >= len(data) {
		return linuxStatInfo{}, false
	}
	fields := strings.Fields(string(data[idx+1:]))
	// fields[0]=state(3), [1]=ppid(4), [2]=pgrp(5), ..., [11]=utime(14), [12]=stime(15).
	if len(fields) < 13 || len(fields[0]) == 0 {
		return linuxStatInfo{}, false
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return linuxStatInfo{}, false
	}
	pgrp, err := strconv.Atoi(fields[2])
	if err != nil {
		return linuxStatInfo{}, false
	}
	utime, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		return linuxStatInfo{}, false
	}
	stime, err := strconv.ParseUint(fields[12], 10, 64)
	if err != nil {
		return linuxStatInfo{}, false
	}
	return linuxStatInfo{
		state: fields[0][0],
		ppid:  ppid,
		pgrp:  pgrp,
		utime: utime,
		stime: stime,
	}, true
}

// parseLinuxSmapsRollup parses Pss and Rss (in bytes) from /proc/<pid>/smaps_rollup.
func parseLinuxSmapsRollup(data []byte) (pssBytes, rssBytes uint64, hasPSS, hasRSS bool) {
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "Pss:") {
			if kb, ok := parseProcKBValue(line[len("Pss:"):]); ok {
				pssBytes = kb * 1024
				hasPSS = true
			}
		} else if strings.HasPrefix(line, "Rss:") {
			if kb, ok := parseProcKBValue(line[len("Rss:"):]); ok {
				rssBytes = kb * 1024
				hasRSS = true
			}
		}
		if hasPSS && hasRSS {
			break
		}
	}
	return pssBytes, rssBytes, hasPSS, hasRSS
}

// parseLinuxStatusVmRSS parses VmRSS (in bytes) from /proc/<pid>/status.
func parseLinuxStatusVmRSS(data []byte) (uint64, bool) {
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			if kb, ok := parseProcKBValue(line[len("VmRSS:"):]); ok {
				return kb * 1024, true
			}
		}
	}
	return 0, false
}

func parseProcKBValue(rest string) (uint64, bool) {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

const linuxATClkTck = 17

// parseLinuxAuxvClkTck parses AT_CLKTCK from /proc/self/auxv given the target
// machine word size (4 or 8) and byte order.
func parseLinuxAuxvClkTck(data []byte, wordSize int, bo binary.ByteOrder) (uint64, bool) {
	if wordSize != 4 && wordSize != 8 {
		return 0, false
	}
	step := wordSize * 2
	for off := 0; off+step <= len(data); off += step {
		var tag, val uint64
		if wordSize == 8 {
			tag = bo.Uint64(data[off : off+8])
			val = bo.Uint64(data[off+8 : off+16])
		} else {
			tag = uint64(bo.Uint32(data[off : off+4]))
			val = uint64(bo.Uint32(data[off+4 : off+8]))
		}
		if tag == 0 {
			break
		}
		if tag == linuxATClkTck && val > 0 {
			return val, true
		}
	}
	return 0, false
}
