// Package web 是平台的控制台外壳：一个 HTML 骨架 + 每个页面一段片段 + 一份
// 内嵌的样式与脚本 + 一份 i18n 字典。
//
// 它刻意不感知业务：壳子只负责侧栏、标题、语言与资源引用，页面内容由谁提供
// 都行——平台内置的页面从这里来，产品注册的页面从产品自己的 embed 里来。
// 产品不需要为加一个页面复制一份几千行的 HTML，也就不会出现两份壳子各自漂移。
package web

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	htmltmpl "html/template"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
)

//go:embed templates
var builtin embed.FS

// 内置页面的 id，服务层据此判断"这个页面是不是平台的"。
// 下载不是页面：它由外壳左下角的入口与浮层承担，队列是全局的，不随页面切换。
// 固化保护也不是页面：保护是平台自身的承诺，不需要占用产品界面。
const (
	PageOverview = "overview"
	PagePlugins  = "plugins"
	PageSettings = "settings"
)

// Page 是一个可注册的页面。
//
// Template 是片段文件名（不含目录），片段只写 <main> 里的内容，不写 html/head/body。
// FS 为空表示用平台内置的 templates/pages 目录；产品传入自己的 embed.FS。
type Page struct {
	ID       string
	Label    string // 直接文案；给了 LabelKey 时以 LabelKey 为准
	LabelKey string
	Order    int
	Template string
	FS       fs.FS
	// Prefix 是片段所在子目录，配合 FS 使用，例如 "templates"。
	Prefix string
}

// Builtins 返回平台自带的页面。Order 决定它在导航里的位置。
func Builtins() []Page {
	return []Page{
		{ID: PageOverview, LabelKey: "nav.overview", Order: 10, Template: "overview.html"},
		{ID: PagePlugins, LabelKey: "nav.plugins", Order: 60, Template: "plugins.html"},
		{ID: PageSettings, LabelKey: "nav.settings", Order: 90, Template: "settings.html"},
	}
}

// NavItem 是侧栏的一项，由服务层填好再交给壳子。
type NavItem struct {
	ID     string
	Href   string
	Label  string
	Icon   string
	Active bool
}

// View 是壳子拿到的数据。
type View struct {
	Title    string
	PageID   string
	Subtitle string
	Product  string
	Version  string
	Lang     string
	Nav      []NavItem
	Content  htmltmpl.HTML
	I18nJSON htmltmpl.JS
}

// pageView 是片段看到的数据。
type pageView struct {
	Title   string
	Product string
	Version string
	Lang    string
	Data    any
}

// Request 是一次页面渲染请求。
type Request struct {
	PageID  string
	Lang    string
	Product string
	Version string
	Title   string
	// Data 原样交给片段模板，产品的页面可以据此塞初始数据。
	Data any
}

// Renderer 持有已解析的模板与字典，构造一次复用到底。
type Renderer struct {
	shell  *htmltmpl.Template
	pages  map[string]*htmltmpl.Template
	metas  []Page
	dict   map[string]map[string]string
	langs  []string
	assets map[string]string // 资源名 → 内嵌路径
}

// New 解析内置模板与产品注册的页面。extra 里的 id 与内置冲突时以产品为准，
// 这是有意的：产品要能替换「设置」这类壳内页面，而不必改平台代码。
func New(extra []Page) (*Renderer, error) {
	r := &Renderer{
		pages:  map[string]*htmltmpl.Template{},
		assets: map[string]string{},
	}
	shellRaw, err := builtin.ReadFile("templates/shell.html")
	if err != nil {
		return nil, fmt.Errorf("读取模板骨架失败: %w", err)
	}
	r.shell, err = htmltmpl.New("shell").Parse(string(shellRaw))
	if err != nil {
		return nil, fmt.Errorf("解析模板骨架失败: %w", err)
	}

	all := mergePages(Builtins(), extra)
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Order != all[j].Order {
			return all[i].Order < all[j].Order
		}
		return all[i].ID < all[j].ID
	})
	r.metas = all

	for _, p := range all {
		raw, err := r.readPage(p)
		if err != nil {
			return nil, err
		}
		t, err := htmltmpl.New(p.ID).Parse(string(raw))
		if err != nil {
			return nil, fmt.Errorf("解析页面 %s 失败: %w", p.ID, err)
		}
		r.pages[p.ID] = t
	}
	if err := r.loadI18n(); err != nil {
		return nil, err
	}
	if des, err := fs.ReadDir(builtin, "templates/assets"); err == nil {
		for _, de := range des {
			if !de.IsDir() {
				r.assets[de.Name()] = "templates/assets/" + de.Name()
			}
		}
	}
	return r, nil
}

// mergePages 合并内置与产品页面，同 id 以产品为准且只留一份。
func mergePages(base, extra []Page) []Page {
	byID := make(map[string]Page, len(base)+len(extra))
	order := make([]string, 0, len(base)+len(extra))
	for _, p := range append(append([]Page{}, base...), extra...) {
		if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.Template) == "" {
			continue
		}
		if _, seen := byID[p.ID]; !seen {
			order = append(order, p.ID)
		}
		byID[p.ID] = p
	}
	out := make([]Page, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	return out
}

func (r *Renderer) readPage(p Page) ([]byte, error) {
	fsys := p.FS
	name := p.Template
	if fsys == nil {
		fsys = builtin
		name = path.Join("templates/pages", p.Template)
	} else if p.Prefix != "" {
		name = path.Join(p.Prefix, p.Template)
	}
	raw, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, fmt.Errorf("读取页面 %s 的片段 %s 失败: %w", p.ID, name, err)
	}
	return raw, nil
}

// loadI18n 读内置字典。缺文件不致命：没字典就是 key 原样显示，平台仍然可用。
func (r *Renderer) loadI18n() error {
	raw, err := builtin.ReadFile("templates/i18n.json")
	if err != nil {
		r.dict = map[string]map[string]string{"zh": {}}
		r.langs = []string{"zh"}
		return nil
	}
	if err := json.Unmarshal(raw, &r.dict); err != nil {
		return fmt.Errorf("解析 i18n.json 失败: %w", err)
	}
	for lang := range r.dict {
		r.langs = append(r.langs, lang)
	}
	sort.Strings(r.langs)
	return nil
}

// Langs 返回字典里有的语言。
func (r *Renderer) Langs() []string { return append([]string(nil), r.langs...) }

// HasPage 判断页面是否存在。
func (r *Renderer) HasPage(id string) bool {
	_, ok := r.pages[id]
	return ok
}

// Metas 返回全部页面的注册信息，服务层据此生成导航。
func (r *Renderer) Metas() []Page { return append([]Page(nil), r.metas...) }

// T 取一条文案。缺 key 时回退到默认语言，再缺就把 key 原样返回——
// 界面上直接看到 key，比看到空白更容易定位漏翻。
func (r *Renderer) T(lang, key string) string {
	if m, ok := r.dict[lang]; ok {
		if v, ok := m[key]; ok && v != "" {
			return v
		}
	}
	for _, fallback := range []string{"zh", "en"} {
		if m, ok := r.dict[fallback]; ok {
			if v, ok := m[key]; ok && v != "" {
				return v
			}
		}
	}
	return key
}

// Dict 返回一份语言的完整字典（缺项用中文补齐），注入前端给 JS 用。
func (r *Renderer) Dict(lang string) map[string]string {
	out := map[string]string{}
	if m, ok := r.dict["zh"]; ok {
		for k, v := range m {
			out[k] = v
		}
	}
	if m, ok := r.dict[lang]; ok {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// Asset 返回内嵌资源的正文与内容类型。
func (r *Renderer) Asset(name string) ([]byte, string, bool) {
	p, ok := r.assets[name]
	if !ok {
		return nil, "", false
	}
	raw, err := builtin.ReadFile(p)
	if err != nil {
		return nil, "", false
	}
	ctype := "application/octet-stream"
	switch path.Ext(name) {
	case ".css":
		ctype = "text/css; charset=utf-8"
	case ".js":
		ctype = "application/javascript; charset=utf-8"
	case ".json":
		ctype = "application/json; charset=utf-8"
	case ".svg":
		ctype = "image/svg+xml"
	}
	return raw, ctype, true
}

// Render 渲染一个页面：先执行片段拿到正文，再把正文塞进壳子。
// 两步分开是为了让片段能自由使用自己需要的数据，而壳子只关心导航与语言。
func (r *Renderer) Render(w io.Writer, req Request) error {
	t, ok := r.pages[req.PageID]
	if !ok {
		return fmt.Errorf("页面不存在: %s", req.PageID)
	}
	var frag bytes.Buffer
	data := pageView{
		Title:   req.Title,
		Product: req.Product,
		Version: req.Version,
		Lang:    req.Lang,
		Data:    req.Data,
	}
	if err := t.Execute(&frag, data); err != nil {
		return fmt.Errorf("渲染页面 %s 失败: %w", req.PageID, err)
	}

	dictRaw, err := json.Marshal(r.Dict(req.Lang))
	if err != nil {
		return fmt.Errorf("序列化字典失败: %w", err)
	}
	view := View{
		Title:    req.Title,
		PageID:   req.PageID,
		Subtitle: r.T(req.Lang, "page."+req.PageID+".sub"),
		Product:  req.Product,
		Version:  req.Version,
		Lang:     req.Lang,
		Nav:      r.nav(req.PageID, req.Lang),
		Content:  htmltmpl.HTML(frag.String()),
		I18nJSON: htmltmpl.JS(dictRaw),
	}
	if err := r.shell.Execute(w, view); err != nil {
		return fmt.Errorf("渲染模板骨架失败: %w", err)
	}
	return nil
}

// nav 生成侧栏。概览固定在根路径，其余页面走 /p/<id>。
func (r *Renderer) nav(active, lang string) []NavItem {
	out := make([]NavItem, 0, len(r.metas))
	for _, p := range r.metas {
		label := p.Label
		if p.LabelKey != "" {
			label = r.T(lang, p.LabelKey)
		}
		if label == "" {
			label = p.ID
		}
		href := "/p/" + p.ID
		if p.ID == PageOverview {
			href = "/"
		}
		out = append(out, NavItem{ID: p.ID, Href: href, Label: label, Icon: pageIcon(p.ID), Active: p.ID == active})
	}
	return out
}

// pageIcon 给每个内置页面配一个字符图标；产品页面没配就落到一个圆点。
// 与导航文字一样，图标不该让产品去改壳子才能加。
func pageIcon(id string) string {
	switch id {
	case PageOverview:
		return "▦"
	case PagePlugins:
		return "▤"
	case PageSettings:
		return "⚙"
	default:
		return "•"
	}
}

// ResolveLang 按「?lang 覆盖 → Accept-Language → 中文」的顺序定语言。
// 只认字典里真有的语言：白名单比猜用户想要什么更省事，也不会出现半截翻译。
func ResolveLang(query, accept string, langs []string) string {
	has := func(l string) string {
		for _, v := range langs {
			if strings.EqualFold(v, l) {
				return v
			}
		}
		return ""
	}
	if l := has(strings.TrimSpace(query)); l != "" {
		return l
	}
	for _, part := range strings.Split(accept, ",") {
		tag := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
		if tag == "" {
			continue
		}
		if l := has(tag); l != "" {
			return l
		}
		// en-US 这类带地区的标签按主语言匹配。
		if i := strings.IndexAny(tag, "-_"); i > 0 {
			if l := has(tag[:i]); l != "" {
				return l
			}
		}
	}
	if l := has("zh"); l != "" {
		return l
	}
	if len(langs) > 0 {
		return langs[0]
	}
	return "zh"
}
