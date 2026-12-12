//go:build windows

package instancelock

import (
	"errors"
	"syscall"
)

// alive 判断 PID 对应的进程是否还在。Windows 上没有信号 0，
// 先 OpenProcess 探句柄，再用 GetExitCodeProcess 看是否仍是 STILL_ACTIVE：
// 刚被强杀的进程会短暂留在进程表里，只凭 OpenProcess 成功会把残留锁判成"还有人用"，
// 导致下次启动必须人工删锁。
func alive(pid int) bool {
	const (
		processQueryInformation = 0x0400
		stillActive             = 259
		accessDenied            = syscall.Errno(5)
	)
	h, err := syscall.OpenProcess(processQueryInformation, false, uint32(pid))
	if err != nil {
		if errors.Is(err, accessDenied) {
			return true // 存在但无权查询，按活着处理，宁可让用户手工清锁
		}
		return false
	}
	defer syscall.CloseHandle(h)

	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return true // 拿不到退出码时保守处理，别误清别人的锁
	}
	return code == stillActive
}
