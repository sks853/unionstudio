//go:build windows

package instancelock

import (
	"errors"
	"syscall"
)

// alive 判断 PID 对应的进程是否还在。Windows 上没有信号 0，
// 用 OpenProcess 探一下：能拿到句柄说明活着；被拒绝说明进程在但权限不够；
// 只有"进程不存在"才判定为已退出。
func alive(pid int) bool {
	const (
		queryLimitedInformation = 0x1000
		accessDenied            = syscall.Errno(5)
		invalidParameter        = syscall.Errno(87)
	)
	h, err := syscall.OpenProcess(queryLimitedInformation, false, uint32(pid))
	if err != nil {
		if errors.Is(err, accessDenied) {
			return true // 存在但无权查询，按活着处理，宁可让用户手工清锁
		}
		var errno syscall.Errno
		if errors.As(err, &errno) && errno == invalidParameter {
			return false
		}
		return false
	}
	_ = syscall.CloseHandle(h)
	return true
}
