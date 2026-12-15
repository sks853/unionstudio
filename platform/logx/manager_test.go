package logx

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newTestManager 用临时目录装配一个级别 Debug 的管理器；
// 日志目录走 t.TempDir()，不往仓库目录写任何文件。
func newTestManager(t *testing.T) (*Manager, *Logger, string) {
	t.Helper()
	dir := t.TempDir()
	l, err := Open(Options{Dir: dir, Level: Debug, Ring: 100})
	if err != nil {
		t.Fatalf("打开日志器失败: %v", err)
	}
	m := NewManager(l, ManagerOptions{Dir: dir, Level: Debug, Ring: 100})
	// 测试结束关闭句柄：Windows 上打开着的文件删不掉，不Close 会让 TempDir 清理失败。
	t.Cleanup(func() { _ = l.Close() })
	return m, l, dir
}

// writeJSONL 在日志目录下写一份给定名字的 JSONL 历史文件，供文件读取用例。
func writeJSONL(t *testing.T, dir, name string, msgs []string) {
	t.Helper()
	var b strings.Builder
	for i, msg := range msgs {
		e := Entry{
			Time:  time.Now().Add(time.Duration(i) * time.Second),
			Level: "info",
			Comp:  "test",
			Msg:   msg,
		}
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatalf("编码条目失败: %v", err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("写历史日志文件失败: %v", err)
	}
}

// TestManagerTailLevelFilter 验证 Tail 按最低级别过滤：低于 min 的不进结果。
func TestManagerTailLevelFilter(t *testing.T) {
	m, l, _ := newTestManager(t)
	l.Debug("app", "debug 一条")
	l.Info("app", "info 一条")
	l.Warn("app", "warn 一条")
	l.Error("app", "error 一条")

	got := m.Tail(100, Warn, "")
	if len(got) != 2 {
		t.Fatalf("Warn 及以上应剩 2 条，得到 %d", len(got))
	}
	for _, e := range got {
		if ParseLevel(e.Level) < Warn {
			t.Fatalf("结果里混入了低于 warn 的级别: %s", e.Level)
		}
	}
}

// TestManagerTailCompFilter 验证 comp 精确过滤：comp 非空时只留同名组件。
func TestManagerTailCompFilter(t *testing.T) {
	m, l, _ := newTestManager(t)
	l.Info("app", "应用条目")
	l.Info("config", "配置条目")
	l.Warn("app", "应用告警")

	app := m.Tail(100, Debug, "app")
	if len(app) != 2 {
		t.Fatalf("app 组件应剩 2 条，得到 %d", len(app))
	}
	for _, e := range app {
		if e.Comp != "app" {
			t.Fatalf("结果里混入了其它组件: %s", e.Comp)
		}
	}

	// comp 为空表示不过滤，四个级别下都应能取回全部。
	all := m.Tail(100, Debug, "")
	if len(all) != 3 {
		t.Fatalf("不过滤应剩 3 条，得到 %d", len(all))
	}

	comps := m.Comps()
	if len(comps) != 2 || comps[0] != "app" || comps[1] != "config" {
		t.Fatalf("组件名去重排序错误: %v", comps)
	}
}

// TestManagerReadFileTail 验证从历史文件回读尾部，并只保留最后 limit 条。
func TestManagerReadFileTail(t *testing.T) {
	m, _, dir := newTestManager(t)
	name := "unionstudio-2026-12-12.jsonl"
	writeJSONL(t, dir, name, []string{"一", "二", "三", "四", "五"})

	entries, truncated, err := m.ReadFile(name, 2, Info)
	if err != nil {
		t.Fatalf("读取历史文件失败: %v", err)
	}
	if truncated {
		t.Fatal("小文件不应标记 truncated")
	}
	if len(entries) != 2 {
		t.Fatalf("应回读最后 2 条，得到 %d", len(entries))
	}
	if entries[0].Msg != "四" || entries[1].Msg != "五" {
		t.Fatalf("尾部条目顺序错误: %q / %q", entries[0].Msg, entries[1].Msg)
	}

	// 级别过滤同样作用于文件回读：写入一条 warn，用 error 级别读应拿不到。
	warnName := "unionstudio-2026-12-11.jsonl"
	var b strings.Builder
	for _, lv := range []string{"warn", "error"} {
		raw, _ := json.Marshal(Entry{Time: time.Now(), Level: lv, Comp: "t", Msg: lv})
		b.Write(raw)
		b.WriteByte('\n')
	}
	_ = os.WriteFile(filepath.Join(dir, warnName), []byte(b.String()), 0o644)

	entries, _, err = m.ReadFile(warnName, 10, Error)
	if err != nil {
		t.Fatalf("第二次读取失败: %v", err)
	}
	if len(entries) != 1 || entries[0].Level != "error" {
		t.Fatalf("文件级别过滤错误: %+v", entries)
	}
}

// TestManagerReadFileRejectsTraversal 验证目录穿越与非日志名被拒，不能拼路径越界读。
func TestManagerReadFileRejectsTraversal(t *testing.T) {
	m, _, dir := newTestManager(t)
	writeJSONL(t, dir, "unionstudio-2026-12-12.jsonl", []string{"正常"})

	for _, bad := range []string{
		"../escape.jsonl",
		"sub/escape.jsonl",
		"..\\escape.jsonl",
		"unionstudio-2026-12-12.jsonl/../../etc/passwd",
		"other.txt",
	} {
		if _, _, err := m.ReadFile(bad, 10, Debug); err == nil {
			t.Fatalf("越界或非法文件名应被拒: %q", bad)
		}
	}
}

// TestManagerClear 验证 Clear 后 ring 清空、历史文件删除，句柄先关再删。
func TestManagerClear(t *testing.T) {
	m, l, dir := newTestManager(t)
	l.Info("app", "清空前一条")

	old := "unionstudio-2026-12-12.jsonl"
	writeJSONL(t, dir, old, []string{"旧文件条目"})

	if len(m.Files()) == 0 {
		t.Fatal("清空前应能列出日志文件")
	}

	removed, err := m.Clear()
	if err != nil {
		t.Fatalf("Clear 失败: %v", err)
	}
	if removed < 1 {
		t.Fatalf("应至少删除旧文件，removed=%d", removed)
	}

	if got := m.Tail(100, Debug, ""); len(got) != 0 {
		t.Fatalf("Clear 后内存 ring 应为空，得到 %d 条", len(got))
	}
	if _, err := os.Stat(filepath.Join(dir, old)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("旧日志文件应被删除，err=%v", err)
	}
}

// TestManagerFilesOrderAndCurrent 验证 Files 按文件名倒序，且只有当天在写的文件标 Current。
func TestManagerFilesOrderAndCurrent(t *testing.T) {
	m, _, dir := newTestManager(t)
	writeJSONL(t, dir, "unionstudio-2026-12-11.jsonl", []string{"前天"})
	writeJSONL(t, dir, "unionstudio-2026-12-12.jsonl", []string{"昨天"})
	// 当天文件是懒创建的：写一条才落到磁盘上。
	m.Logger().Info("test", "创建当天文件")

	files := m.Files()
	if len(files) < 3 {
		t.Fatalf("应列出三份文件，得到 %d", len(files))
	}
	for i := 1; i < len(files); i++ {
		if files[i-1].Name < files[i].Name {
			t.Fatalf("文件名应倒序：%s 排在 %s 之前", files[i].Name, files[i-1].Name)
		}
	}

	today := "unionstudio-" + time.Now().Format("2006-01-02") + ".jsonl"
	var currentCount int
	for _, f := range files {
		if f.Name == today {
			if !f.Current {
				t.Fatalf("当天文件应标 Current: %s", f.Name)
			}
			currentCount++
		} else if f.Current {
			t.Fatalf("历史文件不应标 Current: %s", f.Name)
		}
	}
	if currentCount != 1 {
		t.Fatalf("当天文件应恰好标记一次，count=%d", currentCount)
	}
}

// TestManagerTailLimitAfterFilter 验证 limit 作用于过滤后的结果：
// 最近若干条是别的组件时，仍要凑够 limit 条匹配记录。
func TestManagerTailLimitAfterFilter(t *testing.T) {
	m, l, _ := newTestManager(t)
	for i := 0; i < 5; i++ {
		l.Info("app", "应用")
		l.Info("config", "配置")
	}

	got := m.Tail(3, Debug, "app")
	if len(got) != 3 {
		t.Fatalf("过滤后应凑够 3 条，得到 %d", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i].Time.Before(got[i-1].Time) {
			t.Fatalf("结果应按时间从旧到新: %v", got)
		}
	}
}

// TestManagerIgnoresForeignFiles 验证「清空」不会顺手删掉同目录下别人的 .jsonl。
func TestManagerIgnoresForeignFiles(t *testing.T) {
	m, _, dir := newTestManager(t)
	foreign := filepath.Join(dir, "other.jsonl")
	if err := os.WriteFile(foreign, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("写外部文件失败: %v", err)
	}

	for _, f := range m.Files() {
		if f.Name == "other.jsonl" {
			t.Fatal("不属于平台的日志文件不应被列出")
		}
	}
	if _, err := m.Clear(); err != nil {
		t.Fatalf("Clear 失败: %v", err)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("Clear 不应删除其它产品的文件: %v", err)
	}
}
