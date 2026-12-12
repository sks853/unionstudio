// Package instancelock 保证同一个实例根下只有一个进程在跑。
//
// 实例根就是配置文件所在目录：plugins、data、tmp、downloads、logs 都在它下面，
// 两个进程同时用同一个根会互相覆盖插件目录、抢同一个端口、把日志写进同一个文件。
// 因此启动前必须先在 <实例根>/instance.lock 上拿到独占权。
//
// 实现用 O_EXCL 建锁文件并写入持有者的 PID：进程被强杀时锁文件会残留，
// 但下一次启动会检查那个 PID 是否还活着，死了就当残留清掉，不需要人工删。
package instancelock

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ErrBusy 表示实例根已被另一个进程占用。
var ErrBusy = errors.New("实例已在运行")

// LockName 是锁文件名，固定放在实例根下。
const LockName = "instance.lock"

// Holder 是锁文件里记录的信息，出问题时用来告诉用户是谁占着。
type Holder struct {
	PID       int       `json:"pid"`
	Product   string    `json:"product,omitempty"`
	StartedAt time.Time `json:"started_at"`
	Exe       string    `json:"exe,omitempty"`
}

// Lock 是已持有的实例锁；Release 之前进程独享这个实例根。
type Lock struct {
	path   string
	f      *os.File
	holder Holder
}

// Acquire 在实例根上取独占锁。拿不到时返回的错误包着 ErrBusy，
// 并且带上是哪个 PID、什么时候启动的，以及人工处理的兜底办法。
func Acquire(root, product string) (*Lock, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("无法创建实例目录 %s: %w", root, err)
	}
	path := filepath.Join(root, LockName)

	// 最多试三轮：并发的另一个进程可能刚好在写锁文件，也可能刚清掉残留。
	for attempt := 0; attempt < 3; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			h := Holder{PID: os.Getpid(), Product: product, StartedAt: time.Now()}
			if exe, err := os.Executable(); err == nil {
				h.Exe = exe
			}
			raw, merr := json.MarshalIndent(h, "", "  ")
			if merr == nil {
				raw = append(raw, '\n')
				if _, werr := f.Write(raw); werr != nil {
					_ = f.Close()
					_ = os.Remove(path)
					return nil, fmt.Errorf("写入实例锁 %s 失败: %w", path, werr)
				}
				_ = f.Sync()
			}
			return &Lock{path: path, f: f, holder: h}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("无法创建实例锁 %s: %w", path, err)
		}

		holder, readErr := read(path)
		// 持有者还活着就拒绝：不管它是另一个进程还是同一进程里的第二个实例，
		// 结果都一样——这个实例根已经有人用了。
		if readErr == nil && holder.PID > 0 && alive(holder.PID) {
			return nil, busyError(path, root, holder)
		}
		// 走到这里说明持有者已经不在了（或锁文件是坏的）：清掉重试。
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("清理残留实例锁 %s 失败: %w", path, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil, fmt.Errorf("%w：实例锁 %s 反复被抢占，请稍后重试", ErrBusy, path)
}

// busyError 组装"已有实例在运行"的完整说明。
func busyError(path, root string, h Holder) error {
	who := h.Product
	if who == "" {
		who = "另一个进程"
	}
	return fmt.Errorf("%w：已有实例在运行（PID %d，%s 于 %s 启动，实例根 %s）。"+
		"同一个实例根只能跑一个进程；如需并行，请用另一份配置指向另一个目录。"+
		"若确认没有实例在运行，删除 %s 后重试",
		ErrBusy, h.PID, who, h.StartedAt.Format("2006-01-02 15:04:05"), root, path)
}

// read 读锁文件；读到半个文件（另一个进程正在写）也算失败。
func read(path string) (Holder, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Holder{}, err
	}
	var h Holder
	if err := json.Unmarshal(raw, &h); err != nil {
		return Holder{}, err
	}
	return h, nil
}

// Path 返回锁文件路径。
func (l *Lock) Path() string { return l.path }

// Holder 返回本进程登记在锁文件里的信息。
func (l *Lock) Holder() Holder { return l.holder }

// Release 关闭句柄并删掉锁文件。可重复调用。
func (l *Lock) Release() error {
	if l == nil || l.path == "" {
		return nil
	}
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
	err := os.Remove(l.path)
	l.path = ""
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
