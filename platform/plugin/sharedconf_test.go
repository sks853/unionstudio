package plugin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestSharedStoreRoundTrip 保存后再读回，键值一致。
func TestSharedStoreRoundTrip(t *testing.T) {
	s := sharedStore{dir: t.TempDir()}
	want := map[string]string{"upstream": "hf-mirror", "limit": "10"}
	if err := s.save("demo", want); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	got, err := s.load("demo")
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("读回的键数不对: %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("键 %s=%q，期望 %q", k, got[k], v)
		}
	}
}

// TestSharedStoreMissing 文件不存在返回空表而不是错误。
func TestSharedStoreMissing(t *testing.T) {
	s := sharedStore{dir: t.TempDir()}
	got, err := s.load("nope")
	if err != nil {
		t.Fatalf("文件不存在不该报错: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("应返回空表，得到 %v", got)
	}
}

// TestSharedStoreBadJSON 坏 JSON 要报错，不能静默当成空配置。
func TestSharedStoreBadJSON(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "demo.json"), []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := sharedStore{dir: dir}
	if _, err := s.load("demo"); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
}

// TestManagerSetValuesSplitsScope shared 进共享配置，instance 进本实例配置。
func TestManagerSetValuesSplitsScope(t *testing.T) {
	m, st := newTestManager(t)
	writePlugin(t, m, "demo", `{"id":"demo","name":"示例","kind":"oneshot","config":[
		{"key":"token","type":"password"},
		{"key":"rows","scope":"instance"}]}`, nil)
	if err := m.Reload(context.Background()); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}

	if err := m.SetValues(context.Background(), "demo", map[string]string{
		"token": "abcdef123456", "rows": "7",
	}); err != nil {
		t.Fatalf("保存参数失败: %v", err)
	}

	shared, err := m.conf.load("demo")
	if err != nil {
		t.Fatalf("读共享配置失败: %v", err)
	}
	if shared["token"] != "abcdef123456" {
		t.Fatalf("shared 参数应落共享配置，得到 %v", shared)
	}
	if _, ok := shared["rows"]; ok {
		t.Fatal("instance 参数不该进共享配置")
	}

	cfg, ok := st.PluginConfig("demo")
	if !ok {
		t.Fatal("应存在本实例配置条目")
	}
	if cfg.Values["rows"] != "7" {
		t.Fatalf("instance 参数应落本实例配置，得到 %+v", cfg.Values)
	}
	if _, ok := cfg.Values["token"]; ok {
		t.Fatal("shared 参数不该进本实例配置")
	}
}
