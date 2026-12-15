package logx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestErrorLevelWritesOnlyErrors 钉住默认行为：级别定在 error 时只有 error 及以上落盘。
// 这里没有"关掉日志"这种东西——关掉会把错误一起关掉，一次 panic 只剩顶栏通知、
// 堆栈随进程消失，是没法排查的。
func TestErrorLevelWritesOnlyErrors(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(Options{Dir: dir, Level: Error, KeepDays: 7})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer l.Close()

	// 级别够不着的日子不该预先建文件：目录里此刻应当是空的。
	if des, _ := os.ReadDir(dir); len(des) != 0 {
		t.Fatalf("没有够级别的记录时不应预建日志文件，实际有 %d 个", len(des))
	}

	l.Info("app", "这条不该落盘")
	l.Error("http", "这条必须落盘", "path", "/api/x", "status", 500)

	files, err := filepath.Glob(filepath.Join(dir, "unionstudio-*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("应当只生成一个日志文件，得到 %v (%v)", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("读日志: %v", err)
	}
	text := string(raw)
	if strings.Contains(text, "这条不该落盘") {
		t.Fatalf("info 记录不该落盘：%s", text)
	}
	if !strings.Contains(text, "这条必须落盘") {
		t.Fatalf("error 记录必须落盘：%s", text)
	}
}

// TestMaskQuery 覆盖查询串脱敏：凭据类参数打码，普通参数保留，怪串截断。
func TestMaskQuery(t *testing.T) {
	cases := map[string]string{
		"":                         "",
		"a=1&b=2":                  "a=1&b=2",
		"token=abc&a=1":            "token=***&a=1",
		"access_token=x&code=y":    "access_token=***&code=***",
		"q=%E4%B8%AD&sig=deadbeef": "q=%E4%B8%AD&sig=***",
		"path=D%3A%5Cws&page=2":    "path=D%3A%5Cws&page=2",
	}
	for in, want := range cases {
		if got := MaskQuery(in); got != want {
			t.Fatalf("MaskQuery(%q) = %q, want %q", in, got, want)
		}
	}
	if got := MaskQuery(strings.Repeat("x", 400)); len(got) > 210 {
		t.Fatalf("超长查询串应当截断，实际 %d 字符", len(got))
	}
}

// TestClientHost 去掉端口：日志要能定位来源，不必把高位端口一并留下。
func TestClientHost(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:54321": "127.0.0.1",
		"[::1]:8080":      "::1",
		"10.0.0.7":        "10.0.0.7",
		"":                "",
	}
	for in, want := range cases {
		if got := ClientHost(in); got != want {
			t.Fatalf("ClientHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestCut 按字符截断，不切坏多字节字符。
func TestCut(t *testing.T) {
	if got := Cut("abcdef", 3); got != "abc…" {
		t.Fatalf("Cut 英文 = %q", got)
	}
	got := Cut("零一二三四五", 4)
	if got != "零一二三…" {
		t.Fatalf("Cut 中文 = %q", got)
	}
	if strings.Contains(got, "\ufffd") {
		t.Fatalf("Cut 切坏了多字节字符：%q", got)
	}
	if got := Cut("abc", 0); got != "abc" {
		t.Fatalf("n<=0 应当原样返回，得到 %q", got)
	}
}
