//go:build windows

package update

import (
	"fmt"
	"syscall"
)

// waitProcess 等待指定 PID 退出；进程已不存在时直接返回。
func waitProcess(pid int) error {
	if pid <= 0 {
		return nil
	}
	const (
		processQueryLimitedInformation = 0x1000
		waitObject0                    = 0x00000000
		waitFailed                     = 0xFFFFFFFF
	)
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		// 进程已退出时打开句柄会失败，按等待结束处理。
		return nil
	}
	defer syscall.CloseHandle(h)

	for {
		w, err := syscall.WaitForSingleObject(h, 500)
		if err != nil {
			return err
		}
		switch w {
		case waitObject0:
			return nil
		case waitFailed:
			return fmt.Errorf("等待进程 %d 失败", pid)
		}
	}
}
