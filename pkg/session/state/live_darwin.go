package state

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

func processStartTime(pid int) (time.Time, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading process %d: %w", pid, err)
	}
	start := info.Proc.P_starttime
	if start.Sec == 0 {
		return time.Time{}, fmt.Errorf("process %d not found", pid)
	}
	return time.Unix(start.Sec, int64(start.Usec)*int64(time.Microsecond)), nil
}
