package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestPathsLocateDirs 五个落点：运行态三件套与配置在实例根下，共享数据在共享根下。
func TestPathsLocateDirs(t *testing.T) {
	dir := t.TempDir()
	m := New(filepath.Join(dir, "plugins"), nil, nil)
	m.SetPaths(filepath.Join(dir, "instance"), filepath.Join(dir, "shared"))

	tmp, data, log, shared, configFile := m.Paths("demo")

	wantTmp := filepath.Join(dir, "instance", "tmp", "demo")
	wantData := filepath.Join(dir, "instance", "data", "demo")
	wantLog := filepath.Join(dir, "instance", "log", "demo")
	wantShared := filepath.Join(dir, "shared", "demo")
	wantConfig := filepath.Join(dir, "instance", "config", "demo.json")

	for _, c := range []struct{ got, want string }{
		{tmp, wantTmp}, {data, wantData}, {log, wantLog},
		{shared, wantShared}, {configFile, wantConfig},
	} {
		if c.got != c.want {
			t.Fatalf("路径不对：得到 %q，期望 %q", c.got, c.want)
		}
	}

	// dirsFor 额外给出插件池目录，同样落在共享根下。
	d := m.dirsFor("demo")
	if d.Plugins != filepath.Join(dir, "shared", "plugins") {
		t.Fatalf("插件池目录不对: %q", d.Plugins)
	}
}

// TestWriteConfigLandsFile 环境里给了 US_CONFIG_FILE，就必须真能读到它：
// 平台写实例配置，内容只含清单声明过的键。
func TestWriteConfigLandsFile(t *testing.T) {
	dir := t.TempDir()
	m := New(filepath.Join(dir, "plugins"), nil, nil)
	m.SetPaths(filepath.Join(dir, "instance"), filepath.Join(dir, "shared"))
	fields := []Field{{Key: "端口"}, {Key: "密钥"}}
	if err := m.writeConfig("demo", fields, map[string]string{"端口": "18080", "密钥": "s", "多余": "x"}); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, configFile := m.Paths("demo")
	b, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatalf("读不到配置 %s: %v", configFile, err)
	}
	var got map[string]string
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got["端口"] != "18080" || got["密钥"] != "s" {
		t.Fatalf("配置内容不对: %v", got)
	}
	if _, ok := got["多余"]; ok {
		t.Fatalf("清单没声明的键不该落盘: %v", got)
	}
}

// TestPathEnvCarriesLang 语言必须随启动进环境：插件进程没有别的渠道知道
// 控制台在用哪种语言。没设过语言时不该塞一个空值进去。
func TestPathEnvCarriesLang(t *testing.T) {
	dir := t.TempDir()
	m := New(filepath.Join(dir, "plugins"), nil, nil)
	m.SetPaths(filepath.Join(dir, "instance"), filepath.Join(dir, "shared"))
	m.SetProduct("测试产品")

	env, err := m.pathEnv("demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range env {
		if len(kv) > len(EnvLang) && kv[:len(EnvLang)+1] == EnvLang+"=" {
			t.Fatalf("没设语言却注入了 %q", kv)
		}
	}

	m.SetLangProvider(func() string { return "en" })
	env, err = m.pathEnv("demo")
	if err != nil {
		t.Fatal(err)
	}
	has := func(kv string) bool {
		for _, v := range env {
			if v == kv {
				return true
			}
		}
		return false
	}
	if !has(EnvLang + "=en") {
		t.Fatalf("环境里没有 %s=en: %v", EnvLang, env)
	}
	if !has(EnvProduct + "=测试产品") {
		t.Fatalf("环境里没有产品名: %v", env)
	}
}
