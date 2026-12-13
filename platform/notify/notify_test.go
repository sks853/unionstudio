package notify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newTestManager 在临时目录装配一个通知管理器；不往仓库目录写任何文件。
func newTestManager(t *testing.T, limit int) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	m, err := Open(dir, limit)
	if err != nil {
		t.Fatalf("打开通知管理器失败: %v", err)
	}
	return m, dir
}

// TestPublishListOrder 验证列表按时间倒序返回，摘要统计未读。
func TestPublishListOrder(t *testing.T) {
	m, _ := newTestManager(t, 10)
	m.Publish(In{Level: LevelInfo, Source: "app", Title: "第一条"})
	m.Publish(In{Level: LevelWarn, Source: "plugin", Title: "第二条"})

	items, sum := m.List(Query{})
	if len(items) != 2 {
		t.Fatalf("期望 2 条，实际 %d 条", len(items))
	}
	if items[0].Title != "第二条" {
		t.Fatalf("期望最新的在前，实际第一条是 %q", items[0].Title)
	}
	if sum.Total != 2 || sum.Unread != 2 || sum.Warn != 1 {
		t.Fatalf("摘要不对: %+v", sum)
	}
}

// TestMarkReadAndPersist 验证已读状态落盘，重开管理器后仍然有效。
func TestMarkReadAndPersist(t *testing.T) {
	m, dir := newTestManager(t, 10)
	it := m.Publish(In{Level: LevelError, Source: "http", Title: "请求处理 panic"})
	if it.ID == "" {
		t.Fatal("投递后没有拿到 ID")
	}
	if !m.MarkRead(it.ID) {
		t.Fatal("标记已读失败")
	}
	if got := m.Summary().Unread; got != 0 {
		t.Fatalf("期望 0 条未读，实际 %d", got)
	}

	reopened, err := Open(dir, 10)
	if err != nil {
		t.Fatalf("重开失败: %v", err)
	}
	items, sum := reopened.List(Query{})
	if len(items) != 1 || !items[0].Read || sum.Unread != 0 {
		t.Fatalf("已读状态没落盘: items=%+v sum=%+v", items, sum)
	}
}

// TestLimitDropsOldest 验证超出上限时丢最旧的，保留最新的 limit 条。
func TestLimitDropsOldest(t *testing.T) {
	m, _ := newTestManager(t, 3)
	for _, title := range []string{"a", "b", "c", "d", "e"} {
		m.Publish(In{Title: title})
	}
	items, sum := m.List(Query{})
	if len(items) != 3 {
		t.Fatalf("期望 3 条，实际 %d 条", len(items))
	}
	if items[0].Title != "e" || items[2].Title != "c" {
		t.Fatalf("保留的条目不对: %+v", items)
	}
	if sum.Total != 3 {
		t.Fatalf("摘要总数不对: %d", sum.Total)
	}
}

// TestFilterByLevelAndUnread 验证筛选只影响列表，不改摘要。
func TestFilterByLevelAndUnread(t *testing.T) {
	m, _ := newTestManager(t, 10)
	a := m.Publish(In{Level: LevelWarn, Title: "告警"})
	m.Publish(In{Level: LevelInfo, Title: "信息"})
	m.MarkRead(a.ID)

	items, sum := m.List(Query{Level: LevelInfo, UnreadOnly: true})
	if len(items) != 1 || items[0].Title != "信息" {
		t.Fatalf("筛选结果不对: %+v", items)
	}
	if sum.Total != 2 || sum.Unread != 1 || sum.Warn != 1 {
		t.Fatalf("摘要不该被筛选改写: %+v", sum)
	}
}

// TestLevelNormalizeAndEmptyTitle 验证级别归一与空投递不记账。
func TestLevelNormalizeAndEmptyTitle(t *testing.T) {
	m, _ := newTestManager(t, 10)
	it := m.Publish(In{Level: "WARNING", Title: "  "})
	if it.ID != "" {
		t.Fatalf("空标题不该落成通知: %+v", it)
	}
	it = m.Publish(In{Level: "ok", Title: "完成"})
	if it.Level != LevelSuccess {
		t.Fatalf("级别归一失败: %q", it.Level)
	}
	if items, _ := m.List(Query{}); len(items) != 1 {
		t.Fatalf("有效通知应只有一条，实际 %d 条", len(items))
	}
}

// TestRemoveClearAndBrokenFile 验证删除、清空，以及坏文件不阻止打开。
func TestRemoveClearAndBrokenFile(t *testing.T) {
	m, dir := newTestManager(t, 10)
	it := m.Publish(In{Title: "可删除"})
	if !m.Remove(it.ID) {
		t.Fatal("删除失败")
	}
	m.Publish(In{Title: "再一条"})
	if n := m.Clear(); n != 1 {
		t.Fatalf("清空应删 1 条，实际 %d", n)
	}
	if items, sum := m.List(Query{}); len(items) != 0 || sum.Total != 0 {
		t.Fatalf("清空后仍有数据: %+v %+v", items, sum)
	}

	path := filepath.Join(dir, fileName)
	if err := os.WriteFile(path, []byte("{不是 JSON"), 0o644); err != nil {
		t.Fatalf("写坏文件失败: %v", err)
	}
	broken, err := Open(dir, 10)
	if err == nil || !strings.Contains(err.Error(), "解析") {
		t.Fatalf("坏文件应返回解析错误，实际 %v", err)
	}
	if items, _ := broken.List(Query{}); len(items) != 0 {
		t.Fatalf("坏文件应按空列表启动，实际 %d 条", len(items))
	}
}
