// Package notify 是平台的通知中心：把"需要人看见一次"的事收成一条条记录，
// 持久化在实例根目录，供控制台顶栏的铃铛与 /api/notifications 读取。
//
// 它刻意不依赖日志：日志是流水，按天滚动、可清空、量大；通知是待办式的，
// 有自己的上限、已读状态与落盘文件。两者可以互相喂数据，但不该共用一套存储。
package notify

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 通知级别：只决定界面上的点色与筛选，不做额外语义推断。
const (
	LevelInfo    = "info"
	LevelSuccess = "success"
	LevelWarn    = "warn"
	LevelError   = "error"
)

const (
	// DefaultLimit 是保留条数：超出后丢最旧的。通知是给人看的，不是归档。
	DefaultLimit = 200
	// fileName 是落盘文件名，位于实例根目录。
	fileName = "notifications.json"
)

// Item 是一条通知。字段名即接口契约，前端与 /api/notifications 依赖它。
type Item struct {
	ID     string            `json:"id"`
	Level  string            `json:"level"`
	Source string            `json:"source"`
	Title  string            `json:"title"`
	// Key 是标题的 i18n 键。有它时界面按当前语言显示标题，Title 只作为
	// 落盘文件里给人看的兜底；旧记录没有这个字段，仍直接显示 Title。
	Key    string            `json:"key,omitempty"`
	Body   string            `json:"body,omitempty"`
	Link   string            `json:"link,omitempty"`
	Fields map[string]string `json:"fields,omitempty"`
	Time   time.Time         `json:"time"`
	Read   bool              `json:"read"`
}

// In 是投递一条通知的入参：Publish 负责补 ID、时间与默认级别。
type In struct {
	Level  string
	Source string
	Title  string
	Key    string
	Body   string
	Link   string
	Fields map[string]string
}

// Summary 是给 /api/status 用的摘要：顶栏只要未读数，不必拉整份列表。
type Summary struct {
	Total  int `json:"total"`
	Unread int `json:"unread"`
	Error  int `json:"error"`
	Warn   int `json:"warn"`
}

// Query 是列表筛选。Limit <= 0 取管理器上限。
type Query struct {
	Limit      int
	Level      string
	UnreadOnly bool
}

// persisted 是落盘结构，单独留一层便于以后加版本字段。
type persisted struct {
	Items []Item `json:"items"`
}

// Manager 持有通知列表与其落盘位置。
//
// 写盘是同步的：通知量级是"一天几十条"，用防抖换来的复杂度不值得，
// 而崩溃丢掉最后一条通知恰好是最需要它的时刻。
type Manager struct {
	mu    sync.Mutex
	path  string
	limit int
	items []Item // 旧 → 新
	seq   uint64
	err   string // 最近一次读写失败的原因，供启动日志说明
}

// Open 打开（或新建）实例的通知文件。文件不存在不算错误；文件坏了返回
// 一个空管理器与原因——通知坏掉不该让平台起不来。
func Open(dir string, limit int) (*Manager, error) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	m := &Manager{path: filepath.Join(dir, fileName), limit: limit}

	raw, err := os.ReadFile(m.path)
	if err != nil {
		if os.IsNotExist(err) {
			return m, nil
		}
		m.err = err.Error()
		return m, err
	}
	var p persisted
	if err := json.Unmarshal(raw, &p); err != nil {
		m.err = err.Error()
		return m, fmt.Errorf("解析 %s 失败: %w", fileName, err)
	}
	m.mu.Lock()
	m.items = m.normalizeLocked(p.Items)
	m.mu.Unlock()
	return m, nil
}

// Err 返回最近一次读写失败的原因；为空表示一切正常。
func (m *Manager) Err() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.err
}

// Path 返回落盘文件的绝对路径。
func (m *Manager) Path() string { return m.path }

// Publish 投递一条通知并立即落盘。标题与正文都为空时视为无效投递，
// 返回零值 Item（ID 为空）——调用方据此判断有没有记下来。
func (m *Manager) Publish(in In) Item {
	item := Item{
		Level:  normalizeLevel(in.Level),
		Source: strings.TrimSpace(in.Source),
		Title:  strings.TrimSpace(in.Title),
		Key:    strings.TrimSpace(in.Key),
		Body:   strings.TrimSpace(in.Body),
		Link:   strings.TrimSpace(in.Link),
		Fields: in.Fields,
		Time:   time.Now(),
	}
	if item.Title == "" {
		item.Title, item.Body = item.Body, ""
	}
	if item.Title == "" {
		return Item{}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	item.ID = "n" + strconv.FormatInt(item.Time.UnixNano(), 36) + "-" + strconv.FormatUint(m.seq%1000, 10)
	m.items = append(m.items, item)
	m.trimLocked()
	m.saveLocked()
	return item
}

// List 返回按时间倒序的通知与整份摘要。筛选只影响返回的列表，
// 摘要始终统计全部条目——顶栏的未读数不该被筛选条件改写。
func (m *Manager) List(q Query) ([]Item, Summary) {
	m.mu.Lock()
	defer m.mu.Unlock()

	sum := m.summaryLocked()
	limit := q.Limit
	if limit <= 0 || limit > m.limit {
		limit = m.limit
	}
	level := strings.ToLower(strings.TrimSpace(q.Level))
	out := make([]Item, 0, limit)
	for i := len(m.items) - 1; i >= 0 && len(out) < limit; i-- {
		it := m.items[i]
		if level != "" && it.Level != level {
			continue
		}
		if q.UnreadOnly && it.Read {
			continue
		}
		out = append(out, it)
	}
	return out, sum
}

// Summary 返回整份摘要。
func (m *Manager) Summary() Summary {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.summaryLocked()
}

// MarkRead 把一条通知标记为已读；ID 不存在返回 false。
func (m *Manager) MarkRead(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.items {
		if m.items[i].ID != id {
			continue
		}
		if m.items[i].Read {
			return true
		}
		m.items[i].Read = true
		m.saveLocked()
		return true
	}
	return false
}

// MarkAll 把全部通知标记为已读，返回本次改变状态的条数。
func (m *Manager) MarkAll() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := 0
	for i := range m.items {
		if !m.items[i].Read {
			m.items[i].Read = true
			changed++
		}
	}
	if changed > 0 {
		m.saveLocked()
	}
	return changed
}

// Remove 删除一条通知；ID 不存在返回 false。
func (m *Manager) Remove(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.items {
		if m.items[i].ID != id {
			continue
		}
		m.items = append(m.items[:i], m.items[i+1:]...)
		m.saveLocked()
		return true
	}
	return false
}

// Clear 清空全部通知，返回删除条数。
func (m *Manager) Clear() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.items)
	if n == 0 {
		return 0
	}
	m.items = []Item{}
	m.saveLocked()
	return n
}

// ---------- 内部 ----------

func normalizeLevel(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case LevelSuccess, "ok":
		return LevelSuccess
	case LevelWarn, "warning":
		return LevelWarn
	case LevelError, "err":
		return LevelError
	default:
		return LevelInfo
	}
}

// normalizeLocked 修好从磁盘读回来的条目：补 ID、补时间、校正级别。
// 文件是手也可能改的，坏一条不该让整份列表不可用。
func (m *Manager) normalizeLocked(items []Item) []Item {
	out := make([]Item, 0, len(items))
	now := time.Now()
	for _, it := range items {
		if strings.TrimSpace(it.Title) == "" && strings.TrimSpace(it.Body) == "" {
			continue
		}
		it.Level = normalizeLevel(it.Level)
		if it.Time.IsZero() {
			it.Time = now
		}
		if strings.TrimSpace(it.ID) == "" {
			m.seq++
			it.ID = "n" + strconv.FormatInt(it.Time.UnixNano(), 36) + "-" + strconv.FormatUint(m.seq%1000, 10)
		}
		out = append(out, it)
	}
	return m.trimCopy(out)
}

func (m *Manager) trimLocked() { m.items = m.trimCopy(m.items) }

// trimCopy 把列表截到上限，返回新切片：上层可能还持有旧切片的视图，
// 原地截断会把它们一起改掉。
func (m *Manager) trimCopy(items []Item) []Item {
	if len(items) <= m.limit {
		return items
	}
	out := make([]Item, m.limit)
	copy(out, items[len(items)-m.limit:])
	return out
}

func (m *Manager) summaryLocked() Summary {
	sum := Summary{Total: len(m.items)}
	for _, it := range m.items {
		if !it.Read {
			sum.Unread++
		}
		switch it.Level {
		case LevelError:
			sum.Error++
		case LevelWarn:
			sum.Warn++
		}
	}
	return sum
}

// saveLocked 原子落盘：先写同目录临时文件再替换，读到半截文件的窗口为零。
// 失败只记原因，不回滚内存：界面上的通知仍然要能用，重启后才丢。
func (m *Manager) saveLocked() {
	raw, err := json.MarshalIndent(persisted{Items: m.items}, "", "  ")
	if err != nil {
		m.err = err.Error()
		return
	}
	raw = append(raw, '\n')
	tmp := m.path + ".tmp"
	if err := os.MkdirAll(filepath.Dir(m.path), 0o755); err != nil {
		m.err = err.Error()
		return
	}
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		m.err = err.Error()
		return
	}
	if err := os.Rename(tmp, m.path); err != nil {
		// Windows 上目标被占用时 Rename 会失败，退一步用直接覆盖，别留 .tmp。
		if werr := os.WriteFile(m.path, raw, 0o644); werr != nil {
			m.err = werr.Error()
			_ = os.Remove(tmp)
			return
		}
		_ = os.Remove(tmp)
	}
	m.err = ""
}
