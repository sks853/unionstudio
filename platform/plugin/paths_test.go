package plugin

import (
	"path/filepath"
	"testing"
)

// TestPathsLocateDirs 五个落点：运行态三件套在实例根下，共享数据与配置在共享根下。
func TestPathsLocateDirs(t *testing.T) {
	dir := t.TempDir()
	m := New(filepath.Join(dir, "plugins"), nil, nil)
	m.SetPaths(filepath.Join(dir, "instance"), filepath.Join(dir, "shared"))

	tmp, data, log, shared, configFile := m.Paths("demo")

	wantTmp := filepath.Join(dir, "instance", "tmp", "demo")
	wantData := filepath.Join(dir, "instance", "data", "demo")
	wantLog := filepath.Join(dir, "instance", "log", "demo")
	wantShared := filepath.Join(dir, "shared", "demo")
	wantConfig := filepath.Join(dir, "shared", "config", "demo.json")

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
