package instancelock

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcquireRejectsSecondHolder(t *testing.T) {
	root := t.TempDir()
	l, err := Acquire(root, "UnionStudio")
	if err != nil {
		t.Fatalf("第一次取锁应成功: %v", err)
	}
	if l.Holder().PID != os.Getpid() {
		t.Fatalf("锁文件里应记本进程 PID，得到 %d", l.Holder().PID)
	}
	if _, err := os.Stat(filepath.Join(root, LockName)); err != nil {
		t.Fatalf("锁文件没落盘: %v", err)
	}

	// 同一个根再取一次必须被拒，并且原因里要能读到 PID。
	_, err = Acquire(root, "UnionStudio")
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("第二次取锁应回 ErrBusy，得到 %v", err)
	}
	if !strings.Contains(err.Error(), "PID") {
		t.Fatalf("原因里要带 PID: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "已有实例在运行") {
		t.Fatalf("原因要直说已有实例在运行: %q", err.Error())
	}

	if err := l.Release(); err != nil {
		t.Fatalf("释放失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, LockName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("释放后锁文件应删除: %v", err)
	}
	// 释放之后可以重新拿。
	l2, err := Acquire(root, "UnionStudio")
	if err != nil {
		t.Fatalf("释放后应能再取锁: %v", err)
	}
	_ = l2.Release()
	if err := l2.Release(); err != nil {
		t.Fatalf("重复释放不该报错: %v", err)
	}
}

// 进程被强杀会留下锁文件；下次启动必须能自己认出来并接管。
func TestStaleLockIsTakenOver(t *testing.T) {
	root := t.TempDir()
	raw, _ := json.Marshal(Holder{PID: deadPID(), Product: "UnionStudio"})
	if err := os.WriteFile(filepath.Join(root, LockName), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := Acquire(root, "UnionStudio")
	if err != nil {
		t.Fatalf("残留锁应被接管: %v", err)
	}
	if l.Holder().PID != os.Getpid() {
		t.Fatalf("接管后应写本进程 PID，得到 %d", l.Holder().PID)
	}
	_ = l.Release()
}

// 锁文件内容坏了（写了一半、被手改）不能把程序永久挡在门外。
func TestBrokenLockIsTakenOver(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, LockName), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := Acquire(root, "UnionStudio")
	if err != nil {
		t.Fatalf("坏锁文件应被接管: %v", err)
	}
	_ = l.Release()
}

// 两个不同实例根互不影响，这是"两个实例并行"的前提。
func TestDifferentRootsDoNotConflict(t *testing.T) {
	a, err := Acquire(t.TempDir(), "UnionStudio")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	b, err := Acquire(t.TempDir(), "UnionStudio")
	if err != nil {
		t.Fatalf("不同实例根不该冲突: %v", err)
	}
	defer b.Release()
}

// deadPID 找一个确定不在运行的 PID：取一个远超系统进程表的号，
// 再确认 alive 认为是死的，避免测试本身因 PID 复用而不稳。
func deadPID() int {
	for pid := 1 << 22; pid < 1<<22+100; pid++ {
		if !alive(pid) {
			return pid
		}
	}
	return 1 << 22
}
