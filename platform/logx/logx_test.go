package logx

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParseLevel 覆盖配置里可能出现的写法：大小写、warning 别名与非法值。
func TestParseLevel(t *testing.T) {
	cases := map[string]Level{
		"":        Info,
		" INFO ":  Info,
		"debug":   Debug,
		"Warning": Warn,
		"warn":    Warn,
		"error":   Error,
		"trace":   Info, // 写错一个词宁可回落 info，也不要静默丢掉整段日志
	}
	for in, want := range cases {
		if got := ParseLevel(in); got != want {
			t.Fatalf("ParseLevel(%q) = %v, want %v", in, got, want)
		}
	}
}

// TestSanitize 覆盖敏感键与形似令牌的值：前者整键打码，后者按前缀/长度打码。
func TestSanitize(t *testing.T) {
	got := sanitize([]any{
		"token", "whatever",
		"api_key", "k",
		"Authorization", "Bearer abc",
		"addr", "127.0.0.1:8081",
		"note", "ghp_deadbeef",
		"raw", strings.Repeat("a", 41),
		"num", 42,
	})
	for _, k := range []string{"token", "api_key", "Authorization", "note", "raw"} {
		if got[k] != "***" {
			t.Fatalf("%s 应被打码，得到 %v", k, got[k])
		}
	}
	if got["addr"] != "127.0.0.1:8081" {
		t.Fatalf("普通字段不该被改动: %v", got["addr"])
	}
	if got["num"] != 42 {
		t.Fatalf("非字符串字段应原样保留: %v", got["num"])
	}
}

// TestLoggerWritesJSONL 验证落盘是合法 JSONL、字段完整且敏感值已打码：
// 这是设置页「查看文件」与外部 jq 消费的前提。
func TestLoggerWritesJSONL(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(Options{Dir: dir, Enabled: true, Level: Debug, Ring: 10})
	if err != nil {
		t.Fatalf("打开日志器失败: %v", err)
	}
	l.Info("app", "启动", "addr", "127.0.0.1:8081", "token", "secret-value")
	l.Warn("plugin", "插件未加载", "id", "demo")
	if err := l.Close(); err != nil {
		t.Fatalf("关闭日志器失败: %v", err)
	}

	path := filepath.Join(dir, "unionstudio-"+l.ring[0].Time.Format("2006-01-02")+".jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取日志文件失败: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("应写入 2 行，得到 %d", len(lines))
	}
	var e Entry
	if err := json.Unmarshal([]byte(lines[0]), &e); err != nil {
		t.Fatalf("首行不是合法 JSON: %v", err)
	}
	if e.Comp != "app" || e.Msg != "启动" || e.Level != "info" {
		t.Fatalf("条目字段错误: %+v", e)
	}
	if e.Fields["addr"] != "127.0.0.1:8081" {
		t.Fatalf("普通字段丢失: %+v", e.Fields)
	}
	if e.Fields["token"] != "***" {
		t.Fatalf("敏感字段未打码: %+v", e.Fields)
	}
}

// TestMaskLongWindowsPath 验证长 Windows 路径不被打码：反斜杠是路径分隔符，
// 不是「无空白的超长令牌」。打码过宽会让 root/shared 这类关键字段变成 ***。
func TestMaskLongWindowsPath(t *testing.T) {
	p := `C:\Users\demo\AppData\Local\Temp\us-logtest\inst`
	if got := maskValue(p); got != p {
		t.Fatalf("路径不该被打码: %v", got)
	}
	if got := maskValue(strings.Repeat("a", 41)); got != "***" {
		t.Fatalf("超长无分隔符的串应打码: %v", got)
	}
}

// TestSanitizeErrorValue 验证 error 落成字符串：json.Marshal(error) 只会给 {}，
// 失败原因必须能出现在 JSONL 与界面上。
func TestSanitizeErrorValue(t *testing.T) {
	got := sanitize([]any{"err", errors.New("连接被拒绝"), "code", 500})
	if got["err"] != "连接被拒绝" {
		t.Fatalf("error 应落成字符串，得到 %#v", got["err"])
	}
	if got["code"] != 500 {
		t.Fatalf("普通字段被改动: %#v", got["code"])
	}
}
