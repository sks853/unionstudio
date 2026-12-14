package web

import (
	"bytes"
	"strings"
	"testing"
	"testing/fstest"
)

func TestNewLoadsBuiltinPages(t *testing.T) {
	r, err := New(nil)
	if err != nil {
		t.Fatalf("构造渲染器失败: %v", err)
	}
	for _, id := range []string{PageOverview, PageLogs, PagePlugins, PageSettings} {
		if !r.HasPage(id) {
			t.Fatalf("缺少内置页面 %s", id)
		}
	}
	if got := len(r.Metas()); got != len(Builtins()) {
		t.Fatalf("页面数量不对: %d", got)
	}
}

func TestRenderOverview(t *testing.T) {
	r, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	err = r.Render(&buf, Request{PageID: PageOverview, Lang: "zh", Product: "UnionStudio", Version: "9.9.9", Title: "概览"})
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	html := buf.String()
	for _, want := range []string{"<html", "/assets/app.css", "/assets/app.js", "9.9.9", "window.__i18n"} {
		if !strings.Contains(html, want) {
			t.Fatalf("页面里缺少 %q", want)
		}
	}
	// 侧栏要指到根路径与 /p/<id>，这是页面注册能被看见的前提。
	if !strings.Contains(html, `href="/"`) || !strings.Contains(html, `href="/p/plugins"`) {
		t.Fatalf("侧栏链接不对:\n%s", html)
	}
}

// 产品页面覆盖同 id 的内置页面，这是"产品能改壳内页面"的契约。
func TestProductPageOverridesBuiltin(t *testing.T) {
	fsys := fstest.MapFS{
		"page.html": &fstest.MapFile{Data: []byte(`<p id="custom">hi</p>`)},
	}
	r, err := New([]Page{{ID: PageSettings, Label: "自定义设置", Template: "page.html", FS: fsys}})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := r.Render(&buf, Request{PageID: PageSettings, Lang: "zh", Title: "设置"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `id="custom"`) {
		t.Fatalf("产品页面没生效:\n%s", buf.String())
	}
}

func TestResolveLang(t *testing.T) {
	langs := []string{"en", "zh"}
	cases := []struct{ query, stored, accept, want string }{
		{"en", "", "", "en"},
		{"", "", "en-US,en;q=0.9", "en"},
		{"", "", "zh-CN", "zh"},
		{"", "", "", "zh"},           // 默认中文
		{"fr", "", "", "zh"},         // 不支持的语言回落到默认
		{"", "", "fr-FR", "zh"},      // 浏览器偏好不支持时回默认
		{"", "en", "zh-CN", "en"},    // 实例已选语言压过浏览器偏好
		{"zh", "en", "en-US", "zh"},  // 查询参数最优先
		{"", "fr", "en-US", "en"},    // 落盘的语言若已不存在，按浏览器走
	}
	for _, c := range cases {
		if got := ResolveLang(c.query, c.stored, c.accept, langs); got != c.want {
			t.Fatalf("ResolveLang(%q,%q,%q)=%q，期望 %q", c.query, c.stored, c.accept, got, c.want)
		}
	}
}

func TestT_Fallback(t *testing.T) {
	r, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.T("zh", "nav.overview"); got == "" || got == "nav.overview" {
		t.Fatalf("概览文案没取到: %q", got)
	}
	// 缺 key 时原样返回 key，界面上一眼能看出漏翻。
	if got := r.T("zh", "not.a.key"); got != "not.a.key" {
		t.Fatalf("缺 key 应原样返回，得到 %q", got)
	}
}

func TestAssetServing(t *testing.T) {
	r, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app.css", "app.js"} {
		raw, ctype, ok := r.Asset(name)
		if !ok || len(raw) == 0 {
			t.Fatalf("资源 %s 取不到", name)
		}
		if !strings.Contains(ctype, "css") && !strings.Contains(ctype, "javascript") {
			t.Fatalf("资源 %s 的内容类型不对: %s", name, ctype)
		}
	}
}
