package plugin

import (
	"os"
	"time"
)

// renameRetry 原子替换目标文件。
//
// Windows 上 os.Rename 覆盖已存在文件时，若杀毒软件或索引服务短暂持有目标
// 文件句柄，会返回 "Access is denied"，因此这里退避重试若干次。
func renameRetry(tmp, dst string) error {
	var err error
	for i := 0; i < 10; i++ {
		if err = os.Rename(tmp, dst); err == nil {
			return nil
		}
		time.Sleep(time.Duration(20*(i+1)) * time.Millisecond)
	}
	return err
}
