// Package logx 是平台的运行日志：一份写到标准输出，一份按天落盘。
//
// 它只承担「进程自己的日志」——谁在什么时候启动、配置被谁改了、插件探测
// 为什么失败。业务级审计（每个请求的输入输出）不属于平台：平台不知道产品
// 在代理什么，写出来的东西也只能靠猜。
//
// 落盘失败不能拖垮服务：日志写不进去时降级为只写标准输出，进程继续跑。
package logx

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Logger 是进程级日志器，实现 io.Writer，可以直接交给 log.SetOutput。
type Logger struct {
	mu       sync.Mutex
	dir      string
	maxBytes int64
	keepDays int
	enabled  bool

	file *os.File
	size int64
	day  string
	// failed 记录连续失败次数：第一次失败时喊一声，之后静默，
	// 免得磁盘满的时候每一行日志都跟着一条"日志写入失败"。
	failed int
	out    io.Writer
}

// Open 创建日志器。dir 为空或 enabled=false 时只写标准输出。
// maxSizeMB<=0 表示不限制单文件大小；keepDays<=0 表示不清理历史文件。
func Open(dir string, enabled bool, maxSizeMB, keepDays int) (*Logger, error) {
	l := &Logger{
		dir:      dir,
		maxBytes: int64(maxSizeMB) << 20,
		keepDays: keepDays,
		enabled:  enabled,
		out:      os.Stdout,
	}
	if err := l.rotateLocked(); err != nil {
		// 连目录都建不出来时不返回错误：调用方拿到一个「只写标准输出」的
		// 日志器仍然能启动，比因为日志目录不可写而起不来要好。
		l.enabled = false
		return l, err
	}
	return l, nil
}

// Reconfigure 在配置热加载后调用，切换开停、目录与保留策略。
func (l *Logger) Reconfigure(enabled bool, dir string, maxSizeMB, keepDays int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.enabled = enabled
	l.dir = dir
	l.maxBytes = int64(maxSizeMB) << 20
	l.keepDays = keepDays
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	l.size = 0
	l.day = ""
	l.failed = 0
	// 这里不返回错误：切不过去就保持只写标准输出，下一次 Write 会再试。
	_ = l.rotateLocked()
}

// Write 实现 io.Writer。标准输出始终写，文件按配置写。
func (l *Logger) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.out.Write(p)
	l.writeFileLocked(p)
	return n, err
}

// Printf 是给不方便改 log 包的调用点用的便捷方法。
func (l *Logger) Printf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if !strings.HasSuffix(line, "\n") {
		line += "\n"
	}
	_, _ = l.Write([]byte(line))
}

// Close 关闭文件句柄，可重复调用。
func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

// Dir 返回当前日志目录，供状态页展示。
func (l *Logger) Dir() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dir
}

// writeFileLocked 负责按天分文件与按大小滚动。
func (l *Logger) writeFileLocked(p []byte) {
	if !l.enabled || strings.TrimSpace(l.dir) == "" {
		return
	}
	day := time.Now().Format("2006-01-02")
	if l.file == nil || l.day != day {
		if err := l.rotateLocked(); err != nil {
			l.noteFailureLocked(err)
			return
		}
	}
	if l.maxBytes > 0 && l.size+int64(len(p)) > l.maxBytes {
		if err := l.rollLocked(); err != nil {
			l.noteFailureLocked(err)
			return
		}
	}
	n, err := l.file.Write(p)
	l.size += int64(n)
	if err != nil {
		l.noteFailureLocked(err)
		return
	}
	l.failed = 0
}

// rotateLocked 打开当天文件并清理过期文件。
func (l *Logger) rotateLocked() error {
	if !l.enabled || strings.TrimSpace(l.dir) == "" {
		return nil
	}
	if err := os.MkdirAll(l.dir, 0o755); err != nil {
		return err
	}
	day := time.Now().Format("2006-01-02")
	path := filepath.Join(l.dir, "unionstudio-"+day+".log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if l.file != nil {
		_ = l.file.Close()
	}
	l.file = f
	l.day = day
	if info, err := f.Stat(); err == nil {
		l.size = info.Size()
	} else {
		l.size = 0
	}
	l.cleanupLocked()
	return nil
}

// rollLocked 把当前文件改名成 .1 再新建，只保留一份历史。
func (l *Logger) rollLocked() error {
	if l.file == nil {
		return l.rotateLocked()
	}
	path := l.file.Name()
	_ = l.file.Close()
	l.file = nil
	_ = os.Remove(path + ".1")
	if err := os.Rename(path, path+".1"); err != nil {
		// 改名失败（文件被占用）时直接截断续写，总比丢日志好。
		if f, err2 := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644); err2 == nil {
			l.file = f
			l.size = 0
			return nil
		}
		return err
	}
	return l.rotateLocked()
}

// cleanupLocked 删掉超过保留天数的日志文件。按文件名里的日期判断，
// 而不是 mtime：拷贝过的文件 mtime 会变，日期不会。
func (l *Logger) cleanupLocked() {
	if l.keepDays <= 0 {
		return
	}
	des, err := os.ReadDir(l.dir)
	if err != nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -l.keepDays)
	var stale []string
	for _, de := range des {
		name := de.Name()
		if de.IsDir() || !strings.HasPrefix(name, "unionstudio-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		day := strings.TrimSuffix(strings.TrimPrefix(name, "unionstudio-"), ".log")
		t, err := time.Parse("2006-01-02", day)
		if err != nil {
			continue
		}
		if t.Before(cutoff) {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	for _, name := range stale {
		_ = os.Remove(filepath.Join(l.dir, name))
	}
}

// noteFailureLocked 只在第一次失败时把原因写到标准输出。
func (l *Logger) noteFailureLocked(err error) {
	if l.failed == 0 {
		fmt.Fprintf(l.out, "[日志] 写入 %s 失败，后续只写标准输出: %v\n", l.dir, err)
	}
	l.failed++
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
}
