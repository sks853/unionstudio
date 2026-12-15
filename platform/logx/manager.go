package logx

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// readBackLimit 是单次回读日志文件的上限：界面只看尾部，把整份历史文件读进内存
// 会被一个跑了很久的日志目录拖垮，所以超过 8 MiB 时只读最后 8 MiB，并把
// truncated 告诉调用方「前面的内容没拿到」。
const readBackLimit int64 = 8 << 20

// ManagerOptions 是一次装配的初始参数；Dir 必须是解析后的绝对路径。
type ManagerOptions struct {
	Dir       string
	Enabled   bool
	MaxSizeMB int
	KeepDays  int
	Level     Level
	Ring      int // 内存保留条数；<=0 用 logx 默认 500
}

// FileInfo 是一个日志文件在界面上的样子。
type FileInfo struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	Current bool      `json:"current"` // 是否是今天正在写的那个文件
}

// Status 是日志能力的当前状态。
type Status struct {
	Enabled   bool   `json:"enabled"`
	Dir       string `json:"dir"`
	Level     string `json:"level"`
	MaxSizeMB int    `json:"max_size_mb"`
	KeepDays  int    `json:"keep_days"`
	Ring      int    `json:"ring"`
	Files     int    `json:"files"`
	// ErrorsOnly 表示常规日志关掉了，但 error 及以上仍会落盘。
	ErrorsOnly bool `json:"errors_only"`
}

// Manager 把 Logger、配置参数、文件清单与管理面读接口接在一起。
//
// 它自己的锁只保护自身配置字段；需要读 Logger 内部字段时再取 l.mu。
// 锁顺序固定为 Manager → Logger，绝不能反向：先拿 Logger 锁再申请 Manager 锁
// 会与 Reconfigure 这条路径形成交叉死锁。
type Manager struct {
	mu        sync.Mutex
	logger    *Logger
	dir       string
	enabled   bool
	maxSizeMB int
	keepDays  int
	level     Level
	ring      int
}

// NewManager 装配一个管理器。Ring <=0 时回落默认容量，与 Logger 的内存环形缓冲对齐。
func NewManager(l *Logger, o ManagerOptions) *Manager {
	ring := o.Ring
	if ring <= 0 {
		ring = defaultRing
	}
	return &Manager{
		logger:    l,
		dir:       o.Dir,
		enabled:   o.Enabled,
		maxSizeMB: o.MaxSizeMB,
		keepDays:  o.KeepDays,
		level:     o.Level,
		ring:      ring,
	}
}

// Logger 返回内部日志器，供同包内需要直接写日志的调用方使用。
func (m *Manager) Logger() *Logger { return m.logger }

// Reconfigure 在配置热加载后调用：先记住新值供 Status 使用，再转交 Logger
// 完成句柄与滚动参数的切换。Logger 切不过去时内部会降级为只写标准输出，
// 这里不额外报错。
func (m *Manager) Reconfigure(enabled bool, dir string, maxSizeMB, keepDays int, level Level) {
	m.mu.Lock()
	m.enabled = enabled
	m.dir = dir
	m.maxSizeMB = maxSizeMB
	m.keepDays = keepDays
	m.level = level
	m.mu.Unlock()

	// 锁顺序：Manager 已释放，Logger.Reconfigure 内部自取 l.mu。
	m.logger.Reconfigure(enabled, dir, maxSizeMB, keepDays, level)
}

// Level 返回当前级别。
func (m *Manager) Level() Level {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.level
}

// Status 返回日志能力的当前快照。Files 计数取自 Files()；目录不可读时按 0，
// 不把读目录的错误抛给状态页。
func (m *Manager) Status() Status {
	m.mu.Lock()
	st := Status{
		Enabled:   m.enabled,
		Dir:       m.dir,
		Level:     m.level.String(),
		MaxSizeMB: m.maxSizeMB,
		KeepDays:  m.keepDays,
		Ring:      m.ring,
	}
	m.mu.Unlock()

	// 不持 m.mu 调 Files：Files 内部也要取 m.mu，Go 的互斥锁不可重入。
	st.Files = len(m.Files())
	if !m.enabled {
		// 开关关掉并不等于完全无记录：error 及以上仍会落盘。
		st.ErrorsOnly = true
	}
	return st
}

// Files 列出日志目录下的 unionstudio-*.jsonl、*.jsonl.1、*.log、*.log.1，
// 按文件名倒序（新的在前）。返回空切片而不是 nil，避免 JSON 输出成 null。
func (m *Manager) Files() []FileInfo {
	m.mu.Lock()
	dir := m.dir
	l := m.logger
	m.mu.Unlock()

	out := []FileInfo{}
	if strings.TrimSpace(dir) == "" {
		return out
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	current := m.currentBase(l)
	for _, de := range des {
		if de.IsDir() || !isLogFile(de.Name()) {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		out = append(out, FileInfo{
			Name:    de.Name(),
			Size:    info.Size(),
			ModTime: info.ModTime(),
			Current: de.Name() == current,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out
}

// Tail 返回内存里最近 limit 条，只保留 >= min 级别、且 comp 等于 comp 的记录；
// comp 为空表示不过滤。结果顺序与环形缓冲一致（旧 → 新）。
func (m *Manager) Tail(limit int, min Level, comp string) []Entry {
	l := m.logger
	l.mu.Lock()
	defer l.mu.Unlock()

	if limit <= 0 {
		limit = len(l.ring)
	}
	out := make([]Entry, 0, limit)
	// 从最新往旧取，凑够 limit 条就停。先按 limit 截断再过滤是错的：
	// 最近 N 条如果全是别的组件，过滤后明明还有匹配记录却只返回几条。
	for i := len(l.ring) - 1; i >= 0 && len(out) < limit; i-- {
		e := l.ring[i]
		if ParseLevel(e.Level) < min {
			continue
		}
		if comp != "" && e.Comp != comp {
			continue
		}
		out = append(out, e)
	}
	// 倒序取出来的结果翻回旧 → 新，与环形缓冲本身的顺序一致。
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Comps 返回内存缓冲里出现过的组件名（去重、排序），供「分类」下拉使用。
func (m *Manager) Comps() []string {
	l := m.logger
	l.mu.Lock()
	defer l.mu.Unlock()

	seen := make(map[string]struct{}, len(l.ring))
	for _, e := range l.ring {
		if e.Comp != "" {
			seen[e.Comp] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// ReadFile 读取指定日志文件的尾部：最多回读 8 MiB，返回其中最后 limit 条
// >= min 的记录。truncated 表示因为回读上限只拿到了文件尾部。
//
// name 只允许 Base 名，且必须匹配日志文件名模式，否则返回错误——调用方
// 可能从界面或接口拿到任意字符串，../ 与绝对路径都必须在这一层挡掉，
// 不能直接拼路径去读。
func (m *Manager) ReadFile(name string, limit int, min Level) (entries []Entry, truncated bool, err error) {
	if name == "" || name != filepath.Base(name) || strings.Contains(name, "..") {
		return nil, false, fmt.Errorf("非法日志文件名: %q", name)
	}
	if !isLogFile(name) {
		return nil, false, fmt.Errorf("不是日志文件: %q", name)
	}

	m.mu.Lock()
	dir := m.dir
	m.mu.Unlock()
	if strings.TrimSpace(dir) == "" {
		return nil, false, fmt.Errorf("日志目录未配置")
	}

	path := filepath.Join(dir, name)
	info, err := os.Stat(path)
	if err != nil {
		return nil, false, err
	}
	size := info.Size()
	truncated = size > readBackLimit

	f, err := os.Open(path)
	if err != nil {
		return nil, truncated, err
	}
	defer f.Close()

	var buf []byte
	if truncated {
		// 只回读尾部 8 MiB：前面的记录本查看器不展示，由 truncated 标明不全。
		if _, err = f.Seek(size-readBackLimit, io.SeekStart); err != nil {
			return nil, truncated, err
		}
		buf, err = io.ReadAll(f)
	} else {
		buf, err = io.ReadAll(f)
	}
	if err != nil {
		return nil, truncated, err
	}

	out := []Entry{}
	for _, line := range strings.Split(string(buf), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e Entry
		// 坏行跳过而不是报错：历史文件里可能混进截断行或手写内容，
		// 一行坏数据不该让整份文件读不出来。
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		if ParseLevel(e.Level) < min {
			continue
		}
		out = append(out, e)
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, truncated, nil
}

// Clear 清空内存缓冲并删除日志目录下所有日志文件，返回删除的文件数。
//
// 句柄顺序：先在 Logger 锁内关闭当前句柄、清空 ring、重置 size/day，再释放
// 锁去删文件——Windows 上打开着的文件删不掉，必须先关句柄。删完重新打开
// 当天文件，让后续写入仍有落盘位置。
func (m *Manager) Clear() (removed int, err error) {
	l := m.logger

	// 第一步：持 Logger 锁收尾内存状态与句柄。
	l.mu.Lock()
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	l.ring = l.ring[:0]
	l.size = 0
	l.day = ""
	dir := l.dir
	l.mu.Unlock()

	// 第二步：锁外删文件（删除是阻塞系统调用，不该占着 Logger 锁）。
	if strings.TrimSpace(dir) != "" {
		if des, readErr := os.ReadDir(dir); readErr == nil {
			for _, de := range des {
				if de.IsDir() || !isLogFile(de.Name()) {
					continue
				}
				if os.Remove(filepath.Join(dir, de.Name())) == nil {
					removed++
				}
			}
		}
	}

	// 第三步：重新打开当天文件；目录不可写时 rotateLocked 内部降级，不判 Clear 失败。
	_ = l.rotateLocked()
	return removed, nil
}

// currentBase 返回当前正在写的日志文件名（不含目录）。打开着就用句柄名，
// 没打开时回退到按当天日期拼出的名字。
func (m *Manager) currentBase(l *Logger) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		return filepath.Base(l.file.Name())
	}
	if l.day != "" {
		return "unionstudio-" + l.day + ".jsonl"
	}
	return ""
}

// IsLogFile 判断一个名字是否属于平台的日志文件。管理面在把名字交给 ReadFile
// 之前先用它做一次白名单校验，非法名字直接回 400，而不是落到 500 的读失败。
func IsLogFile(name string) bool {
	return name != "" && name == filepath.Base(name) && isLogFile(name)
}

// isLogFile 判断一个名字是否属于本管理器负责清理/列出的日志文件。
// 与 Logger 落盘的命名保持一致：按天 JSONL、大小滚动的 .1 副本，以及旧版 .log。
// 前提是 unionstudio- 前缀：日志目录是用户可配的，同目录下别人的 foo.jsonl
// 不该被列出来，更不该被「清空」顺手删掉。
func isLogFile(name string) bool {
	if !strings.HasPrefix(name, "unionstudio-") {
		return false
	}
	switch {
	case strings.HasSuffix(name, ".jsonl"):
		return true
	case strings.HasSuffix(name, ".jsonl.1"):
		return true
	case strings.HasSuffix(name, ".log"):
		return true
	case strings.HasSuffix(name, ".log.1"):
		return true
	}
	return false
}
