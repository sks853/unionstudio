//go:build !windows

package update

import (
	"os"
	"syscall"
	"time"
)

// waitProcess 等待指定 PID 退出；信号 0 探测不到进程时直接返回。
func waitProcess(pid int) error {
	if pid <= 0 {
		return nil
	}
	for {
		p, err := os.FindProcess(pid)
		if err != nil {
			return nil
		}
		if err := p.Signal(syscall.Signal(0)); err != nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
}
