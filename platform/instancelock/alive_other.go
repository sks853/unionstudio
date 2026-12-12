//go:build !windows

package instancelock

import (
	"errors"
	"os"
	"syscall"
)

// alive 用信号 0 探活：没报错说明进程在；EPERM 说明进程在但不属于当前用户；
// ESRCH 才是真的不存在。
func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}
