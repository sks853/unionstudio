package plugin

import (
	"strings"
	"testing"
	"time"
)

// 清单是唯一入口：解析宽松一点（多一个字段不该装不上），但身份、形态与
// 入口这类决定「装到哪、能不能起」的字段必须卡死。
func TestParseManifestMinimal(t *testing.T) {
	m, err := ParseManifest([]byte(`{
		"id": "demo_1",
		"name": "示例"
	}`))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if m.Kind != KindOneshot {
		t.Fatalf("kind 缺省应为 oneshot，得到 %q", m.Kind)
	}
	if m.Container != DefaultContainer || m.UI.Layout != DefaultLayout || m.UI.Mode != ModeDeclarative {
		t.Fatalf("缺省归属不对: %+v", m)
	}
	if m.TimeoutSec != 30 || m.Timeout() != 30*time.Second {
		t.Fatalf("timeout 缺省应为 30，得到 %d", m.TimeoutSec)
	}
}

func TestParseManifestWithBOM(t *testing.T) {
	raw := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"id":"a","name":"A","entry":"a.exe"}`)...)
	if _, err := ParseManifest(raw); err != nil {
		t.Fatalf("带 BOM 的清单应能解析: %v", err)
	}
}

func TestParseManifestRejects(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"空 id", `{"id":"","name":"A","entry":"a"}`, "id"},
		{"id 带空格", `{"id":"a b","name":"A","entry":"a"}`, "id"},
		{"id 太长", `{"id":"` + strings.Repeat("a", 65) + `","name":"A","entry":"a"}`, "id"},
		{"缺 name", `{"id":"a","entry":"a"}`, "name"},
		{"未知 kind", `{"id":"a","name":"A","kind":"weird","entry":"a"}`, "kind"},
		{"旧形态 repo-source", `{"id":"a","name":"A","kind":"repo-source","entry":"a"}`, "kind"},
		{"绝对 entry", `{"id":"a","name":"A","entry":"/usr/bin/x"}`, "entry"},
		{"上跳 entry", `{"id":"a","name":"A","entry":"../x"}`, "entry"},
		{"非 JSON", `{`, "JSON"},
	}
	for _, c := range cases {
		if _, err := ParseManifest([]byte(c.raw)); err == nil {
			t.Fatalf("%s：应拒绝", c.name)
		} else if !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：错误信息应提到 %q，得到 %q", c.name, c.want, err.Error())
		}
	}
}

// oneshot 纯页面插件不需要 entry：只出清单与页面，不起进程。
func TestParseManifestOneshotWithoutEntry(t *testing.T) {
	m, err := ParseManifest([]byte(`{"id":"c","name":"页面","kind":"oneshot"}`))
	if err != nil {
		t.Fatalf("纯页面插件不应要求 entry: %v", err)
	}
	if m.Kind != KindOneshot {
		t.Fatalf("kind 应为 oneshot，得到 %q", m.Kind)
	}
}

// service 形态：必须有 entry、至少一个端口；挂载点路径要合法且引用存在的端口。
func TestParseManifestService(t *testing.T) {
	// 缺 entry。
	if _, err := ParseManifest([]byte(`{"id":"a","name":"A","kind":"service",
		"service":{"ports":[{"name":"http"}]}}`)); err == nil ||
		!strings.Contains(err.Error(), "entry") {
		t.Fatalf("service 缺 entry 应报错，得到 %v", err)
	}
	// 缺端口。
	if _, err := ParseManifest([]byte(`{"id":"a","name":"A","kind":"service","entry":"a.exe"}`)); err == nil ||
		!strings.Contains(err.Error(), "端口") {
		t.Fatalf("service 缺端口应报错，得到 %v", err)
	}
	// 挂载路径不以 / 开头。
	if _, err := ParseManifest([]byte(`{"id":"a","name":"A","kind":"service","entry":"a.exe",
		"service":{"ports":[{"name":"http"}],"mounts":[{"path":"v1","port":"http"}]}}`)); err == nil ||
		!strings.Contains(err.Error(), "必须以 / 开头") {
		t.Fatalf("挂载路径缺前缀应报错，得到 %v", err)
	}
	// 挂载引用不存在的端口。
	if _, err := ParseManifest([]byte(`{"id":"a","name":"A","kind":"service","entry":"a.exe",
		"service":{"ports":[{"name":"http"}],"mounts":[{"path":"/v1","port":"nope"}]}}`)); err == nil ||
		!strings.Contains(err.Error(), "不存在的端口") {
		t.Fatalf("引用不存在端口应报错，得到 %v", err)
	}

	// 合法 service：端口自动变成 instance 作用域的 number 配置项。
	m, err := ParseManifest([]byte(`{"id":"a","name":"A","kind":"service","entry":"a.exe",
		"service":{"ports":[{"name":"http"}]}}`))
	if err != nil {
		t.Fatalf("合法 service 应通过: %v", err)
	}
	f, ok := m.Field(PortKey("http"))
	if !ok {
		t.Fatal("应自动生成 port_http 配置项")
	}
	if f.Scope != ScopeInstance || f.Type != FieldNumber {
		t.Fatalf("端口配置项应为 instance/number，得到 %+v", f)
	}
}

// scope 缺省 shared，显式写 instance 生效；拼错回落 shared。
func TestNormalizeFieldScope(t *testing.T) {
	m, err := ParseManifest([]byte(`{"id":"a","name":"A","entry":"a","config":[
		{"key":"shared_one"},
		{"key":"inst_one","scope":"instance"},
		{"key":"bad_scope","scope":"weird"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"shared_one": ScopeShared, "inst_one": ScopeInstance, "bad_scope": ScopeShared}
	for _, f := range m.Config {
		if f.Scope != want[f.Key] {
			t.Fatalf("%s 的 scope=%q，期望 %q", f.Key, f.Scope, want[f.Key])
		}
	}
}

func TestParseManifestClamps(t *testing.T) {
	m, err := ParseManifest([]byte(`{"id":"a","name":"A","entry":"a","timeout_sec":9999}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.TimeoutSec != 600 {
		t.Fatalf("超上限应夹到 600，得到 %d", m.TimeoutSec)
	}
	m, err = ParseManifest([]byte(`{"id":"a","name":"A","entry":"a","timeout_sec":-3}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.TimeoutSec != 30 {
		t.Fatalf("非正数应按缺省 30，得到 %d", m.TimeoutSec)
	}
}

func TestNormalizeCapabilities(t *testing.T) {
	m, err := ParseManifest([]byte(`{"id":"a","name":"A","entry":"a",
		"capabilities":[" Search ","FILES","search","", "bulk"]}`))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(m.Capabilities, ",")
	if got != "search,files,bulk" {
		t.Fatalf("能力应归一为小写去重，得到 %q", got)
	}
	if !m.HasCapability("SEARCH") {
		t.Fatal("HasCapability 应忽略大小写")
	}
}

func TestNormalizeFields(t *testing.T) {
	m, err := ParseManifest([]byte(`{"id":"a","name":"A","entry":"a","config":[
		{"key":"token","label":"","type":"password"},
		{"key":"Bad-Key","type":"text"},
		{"key":"token","type":"text"},
		{"key":"mode","type":"select"},
		{"key":"level","type":"select","options":[{"value":"a","label":""},{"value":"a"},{"value":""}]},
		{"key":"count","type":"number","required":true},
		{"key":"weird","type":"textarea"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(m.Config))
	for _, f := range m.Config {
		keys = append(keys, f.Key+":"+f.Type)
	}
	want := "token:password,mode:text,level:select,count:number,weird:text"
	if strings.Join(keys, ",") != want {
		t.Fatalf("字段归一结果不对:\n得到 %v\n期望 %s", keys, want)
	}
	if m.Config[0].Label != "token" {
		t.Fatalf("空 label 应回落到 key，得到 %q", m.Config[0].Label)
	}
	if len(m.Config[2].Options) != 1 || m.Config[2].Options[0].Label != "a" {
		t.Fatalf("选项应去重并补 label: %+v", m.Config[2].Options)
	}
	if !m.Config[3].Required {
		t.Fatal("required 应保留")
	}
}

func TestLoadManifestChecksEntryExists(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "plugin.json", `{"id":"a","name":"A","entry":"missing.exe"}`)
	if _, err := LoadManifest(dir); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("entry 不存在应报错，得到 %v", err)
	}
	writeFile(t, dir, "a.exe", "x")
	writeFile(t, dir, "plugin.json", `{"id":"a","name":"A","entry":"a.exe"}`)
	if _, err := LoadManifest(dir); err != nil {
		t.Fatalf("entry 存在应通过: %v", err)
	}
}
