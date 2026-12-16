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
	PageLogs     = "logs"
	PagePlugins  = "plugins"
	PageSettings = "settings"
	// PageGateway 是壳内的插件页：产品把首页指向某个插件时，插件界面装在
	// 这一页里显示。它不进常规导航——侧栏入口由服务层按运行时状态补。
	PageGateway = "gateway"
)

// DefaultLang 是没选过、也协商不出结果时用的语言。平台是中文产品，
// 别的语言都得有人明确选过才算数。
const DefaultLang = "zh"

// Page 是一个可注册的页面。
//
// Template 是片段文件名（不含目录），片段只写 <main> 里的内容，不写 html/head/body。
// FS 为空表示用平台内置的 templates/pages 目录；产品传入自己的 embed.FS。
type Page struct {
	ID       string
	Label    string // 直接文案；给了 LabelKey 时以 LabelKey 为准
	LabelKey string
	// Icon 是侧栏图标。留空按内置页面回落，产品页面只剩一个圆点——
	// 图标和导航文字一样属于壳子，产品只声明，不该自己画侧栏。
	Icon     string
	Order    int
	Template string
	FS       fs.FS
	// Prefix 是片段所在子目录，配合 FS 使用，例如 "templates"。
	Prefix string
	// HideNav 表示这一页可以打开，但不进常规导航。只给壳内的空槽用：
	// 它的侧栏入口由服务层按运行时状态单独补，插件没跑时要能置灰。
	HideNav bool
}

// Builtins 返回平台自带的页面。Order 决定它在导航里的位置。
func Builtins() []Page {
	return []Page{
		// 日志单独占一页：它是最常被打开来"看发生了什么"的地方，
		// 埋在设置页下半屏等于没有。
		{ID: PageLogs, LabelKey: "nav.logs", Order: 40, Template: "logs.html"},
		{ID: PageSettings, LabelKey: "nav.settings", Order: 60, Template: "settings.html"},
		{ID: PagePlugins, LabelKey: "nav.plugins", Order: 90, Template: "plugins.html"},
		// 「插件页」是壳内的一个空槽：产品把首页指向某个插件时，插件页面
		// 嵌在侧栏右边显示，而不是整页跳走换个界面。侧栏入口由服务层按
		// 状态补（插件没起来要置灰），所以它自己不参与常规导航。
		{ID: PageGateway, LabelKey: "nav.gateway", Icon: "⇄", Order: 0, Template: "gateway.html", HideNav: true},
	}
}

// NavItem 是侧栏的一项，由服务层填好再交给壳子。
//
// I18nKey 只在字典里确实有这个键时才填。壳子据此决定要不要写 data-i18n：
// 产品页面直接给了 Label 的，不该再挂一个查不到的键，否则前端填字会把
// 已经正确的文案覆盖成键名（nav.designer 就是这么冒出来的）。
type NavItem struct {
	ID      string
	Href    string
	Label   string
	Icon    string
	Active  bool
	I18nKey string
	// PluginID 标记这一项指向某个插件。前端按状态实时开关它：
	// 插件停了入口立刻变灰，起来了立刻可用，不用等下一次整页刷新。
	PluginID string
	// Disabled 是服务端渲染时的初始状态（插件此刻没在跑）。
	Disabled bool
	// Hidden 表示这一项此刻不该出现：插件没在跑，它就没有页面可看，
	// 侧栏留一个点了只有 502 的格子没有意义。
	Hidden bool
}

// MenuItem 是菜单里的一条。Children 非空时它自己是层叠菜单的头。
// Plugin 是这条动作要发给谁：点击时平台拿它去调 /api/plugins/<id>/op。
type MenuItem struct {
	Label    string
	Icon     string
	Action   string
	Plugin   string
	Children []MenuItem
}

// MenuGroup 是菜单栏上的一组按钮：Items 为空就是普通按钮。
type MenuGroup struct {
	Label  string
	Icon   string
	Action string
	Plugin string
	Items  []MenuItem
}

// StatusItem 是状态栏上的一格。
type StatusItem struct {
	Text   string
	Icon   string
	Tip    string
	Action string
	Plugin string
}

// View 是壳子拿到的数据。
type View struct {
	Title string
	// Tab 与 Icon 写进浏览器标签：产品名在前，页面名在后。
	Tab     string
	Icon    htmltmpl.URL
	PageID  string
	Product string
	// Mark 是没有配置产品图标时的兜底标记，从产品名取两个字母。
	Mark    string
	Version string
	Lang    string
	Nav     []NavItem
	// Styles / Scripts 是产品注册的附加资源，按注册顺序注入壳子。
	// 壳子自己只有一份 app.css + app.js，产品需要业务脚本时不该另起一套壳。
	Styles  []string
	Scripts []string
	// ShowDownloads 决定左下角的下载入口在不在：没有下载能力的产物不该显示它。
	ShowDownloads bool
	// MenusLeft / MenusRight 是插件菜单栏的左右两段，都为空时整条栏不画。
	MenusLeft  []MenuGroup
	MenusRight []MenuGroup
	// StatusLeft / StatusRight 是插件状态栏的左右两段，都为空时整条栏不画。
	StatusLeft  []StatusItem
	StatusRight []StatusItem
	Content     htmltmpl.HTML
	I18nJSON    htmltmpl.JS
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
	// Tab 是浏览器标签上的产品名，Icon 是产品图标（平台内路径或 data:image）。
	// 两者都来自产品配置：壳子只负责把它们写进 head。
	Tab  string
	Icon string
	// Data 原样交给片段模板，产品的页面可以据此塞初始数据。
	Data any
	// HideDownloads 给没有下载能力的产物用：壳子连入口带浮层都不渲染。
	HideDownloads bool
	// 设置页也不显示语言选择——切了也没东西可切。
	// ExtraNav 是产品额外要挂进侧栏的入口（组合产品把首页指到插件页，
	// 侧栏就得有回去的入口，否则从控制台进得去、出不来）。
	ExtraNav []NavItem
	// MenusLeft / MenusRight / StatusLeft / StatusRight 是插件声明的菜单栏与
	// 状态栏内容；都为空时壳子不画这两条栏，版面跟没有这个能力时一模一样。
	MenusLeft   []MenuGroup
	MenusRight  []MenuGroup
	StatusLeft  []StatusItem
	StatusRight []StatusItem
}

// Renderer 持有已解析的模板与字典，构造一次复用到底。
type Renderer struct {
	shell   *htmltmpl.Template
	pages   map[string]*htmltmpl.Template
	metas   []Page
	dict    map[string]map[string]string
	langs   []string
	assets  map[string]assetFile // 资源名 → 文件位置
	styles  []string
	scripts []string
}

// assetFile 说明一份资源从哪个 FS 读：平台自己的或产品注册的。
type assetFile struct {
	fsys fs.FS
	path string
}

// New 解析内置模板与产品注册的页面。extra 里的 id 与内置冲突时以产品为准，
// 这是有意的：产品要能替换「设置」这类壳内页面，而不必改平台代码。
func New(extra []Page) (*Renderer, error) {
	r := &Renderer{
		pages:  map[string]*htmltmpl.Template{},
		assets: map[string]assetFile{},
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
				r.assets[de.Name()] = assetFile{fsys: builtin, path: "templates/assets/" + de.Name()}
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

// AssetFS 把平台内置的前端资源目录暴露出来，给同生态产品复用。
//
// 资源管理器（explorer.js）与选择器（picker.js）是平台的基础能力：
// 产品页面（比如设计器）不该各抄一份，直接从这里取同名资源即可。
func AssetFS() fs.FS {
	sub, err := fs.Sub(builtin, "templates/assets")
	if err != nil {
		return nil
	}
	return sub
}

// RegisterAsset 把产品自己的一份资源登记进壳子的资源表。
// name 是 URL 里的文件名（如 usn.js），fsys/path 指向产品 embed 里的位置。
// 同名的产品资源覆盖平台资源：产品换掉一份脚本不该改平台代码。
func (r *Renderer) RegisterAsset(name string, fsys fs.FS, p string) {
	if strings.TrimSpace(name) == "" || fsys == nil || strings.TrimSpace(p) == "" {
		return
	}
	r.assets[name] = assetFile{fsys: fsys, path: p}
}

// RegisterStyle / RegisterScript 声明壳子要额外引用的资源地址。
// 地址按原样写进 HTML，产品自己保证 /assets/ 下能取到。
func (r *Renderer) RegisterStyle(url string) {
	if u := strings.TrimSpace(url); u != "" {
		r.styles = append(r.styles, u)
	}
}

func (r *Renderer) RegisterScript(url string) {
	if u := strings.TrimSpace(url); u != "" {
		r.scripts = append(r.scripts, u)
	}
}

// MergeDict 把产品的字典并进平台字典，产品同名 key 优先。
// 产品的文案因此和平台走同一套 data-i18n / window.__i18n 机制，不再自带一份。
func (r *Renderer) MergeDict(extra map[string]map[string]string) {
	if len(extra) == 0 {
		return
	}
	if r.dict == nil {
		r.dict = map[string]map[string]string{}
	}
	for lang, kv := range extra {
		m, ok := r.dict[lang]
		if !ok {
			m = map[string]string{}
			r.dict[lang] = m
		}
		for k, v := range kv {
			if v != "" {
				m[k] = v
			}
		}
	}
	r.langs = r.langs[:0]
	for lang := range r.dict {
		r.langs = append(r.langs, lang)
	}
	sort.Strings(r.langs)
}

// Asset 返回内嵌资源的正文与内容类型。
func (r *Renderer) Asset(name string) ([]byte, string, bool) {
	f, ok := r.assets[name]
	if !ok {
		return nil, "", false
	}
	raw, err := fs.ReadFile(f.fsys, f.path)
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
	nav := r.nav(req.PageID, req.Lang)
	if len(req.ExtraNav) > 0 {
		// 额外入口紧跟概览后面：它是产品自己的主界面，不该沉到最末。
		at := 1
		if len(nav) < at {
			at = len(nav)
		}
		merged := make([]NavItem, 0, len(nav)+len(req.ExtraNav))
		merged = append(merged, nav[:at]...)
		merged = append(merged, req.ExtraNav...)
		merged = append(merged, nav[at:]...)
		nav = merged
	}
	view := View{
		Title:         req.Title,
		Tab:           req.Tab,
		Icon:          htmltmpl.URL(strings.TrimSpace(req.Icon)),
		PageID:        req.PageID,
		Product:       req.Product,
		Mark:          markOf(req.Product),
		Version:       req.Version,
		Lang:          req.Lang,
		Nav:           nav,
		Styles:        append([]string(nil), r.styles...),
		Scripts:       append([]string(nil), r.scripts...),
		ShowDownloads: !req.HideDownloads,
		MenusLeft:     req.MenusLeft,
		MenusRight:    req.MenusRight,
		StatusLeft:    req.StatusLeft,
		StatusRight:   req.StatusRight,
		Content:       htmltmpl.HTML(frag.String()),
		I18nJSON:      htmltmpl.JS(dictRaw),
	}
	if err := r.shell.Execute(w, view); err != nil {
		return fmt.Errorf("渲染模板骨架失败: %w", err)
	}
	return nil
}

// markOf 从产品名取一个两字标记：多词取各词首字母，单词取前两个字母。
// 只在没配产品图标时用；配了图标就显示图标本身。
func markOf(name string) string {
	var words []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			words = append(words, strings.ToUpper(b.String()))
			b.Reset()
		}
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			continue
		}
		flush()
	}
	flush()
	switch len(words) {
	case 0:
		return ""
	case 1:
		if rs := []rune(words[0]); len(rs) > 2 {
			return string(rs[:2])
		}
		return words[0]
	default:
		return string([]rune(words[0])[:1]) + string([]rune(words[1])[:1])
	}
}

// nav 生成侧栏。每个页面都走 /p/<id>：根路径属于首页，
// 不在这里另开一个指向 "/" 的入口。
func (r *Renderer) nav(active, lang string) []NavItem {
	out := make([]NavItem, 0, len(r.metas))
	for _, p := range r.metas {
		if p.HideNav {
			continue
		}
		// 文案优先字典，字典里没有就用产品给的直接文案，最后才是 id。
		// 绝不把 key 当文案交给界面。
		label := p.Label
		key := ""
		if p.LabelKey != "" {
			if v := r.T(lang, p.LabelKey); v != p.LabelKey {
				label, key = v, p.LabelKey
			}
		}
		if label == "" {
			label = p.ID
		}
		// 导航一律给带页名的地址：产品把首页让给插件时，根路径属于插件页，
		// 指向 "/" 的「面板」会落进插件页里去。
		href := "/p/" + p.ID
		icon := strings.TrimSpace(p.Icon)
		if icon == "" {
			icon = pageIcon(p.ID)
		}
		out = append(out, NavItem{ID: p.ID, Href: href, Label: label, Icon: icon, Active: p.ID == active, I18nKey: key})
	}
	return out
}

// 标题下面不摆副标题：页面叫什么上面已经写了，再补一句"这是什么"的
// 说明文字只是噪音。这里没有 subtitle() 这类钩子，产品也别想加回来。

// pageIcon 给每个内置页面配一个字符图标；产品页面没配就落到一个圆点。
// 与导航文字一样，图标不该让产品去改壳子才能加。
func pageIcon(id string) string {
	switch id {
	case PageLogs:
		return "☰"
	case PagePlugins:
		return "▤"
	case PageSettings:
		return "⚙"
	default:
		return "•"
	}
}

// ResolveLang 按「?lang 覆盖 → 实例已选语言 → Accept-Language → 中文」定语言。
// 只认字典里真有的语言：白名单比猜用户想要什么更省事，也不会出现半截翻译。
// 实例语言排在浏览器偏好之前，是因为它已经落盘，必须对插件、页面、接口
// 给出一致的答案；否则同一个实例换个浏览器就是另一种语言。
func ResolveLang(query, stored, accept string, langs []string) string {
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
	if l := has(strings.TrimSpace(stored)); l != "" {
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
	if l := has(DefaultLang); l != "" {
		return l
	}
	if len(langs) > 0 {
		return langs[0]
	}
	return DefaultLang
}
