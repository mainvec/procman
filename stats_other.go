//go:build unix && !linux && !darwin

package procman

func collectProcessStats(*ExecCmd, bool) (ProcessStats, error) {
	return ProcessStats{}, ErrStatsUnsupported
}
