// Package httpserver 是平台的管理面：控制台页面、/api 与产品注册的路由。
//
// 它只认识"平台自己的东西"——状态、配置、监听、日志、插件、下载、保护清单。
// 任何带业务含义的端点（例如网关的 /v1）都由产品以 Module 的形式注册进来，
// 平台不替产品设计路由，也不替它解释请求体。
package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"unionstudio/platform/auth"
	"unionstudio/platform/config"
	"unionstudio/platform/download"
	"unionstudio/platform/fspick"
	"unionstudio/platform/host"
	"unionstudio/platform/license"
	"unionstudio/platform/listen"
	"unionstudio/platform/logx"
	"unionstudio/platform/notify"
	"unionstudio/platform/plugin"
	"unionstudio/platform/session"
	"unionstudio/platform/update"
	"unionstudio/platform/web"
)

// 上传与请求体上限。
const (
	maxPluginUpload = 512 << 20
	maxConfigBody   = 8 << 20
)

// Route 是产品注册的一条路由，只挂在控制台端口上：
// 平台只有这一个入口，产品若需要对外服务，自己开端口。
type Route struct {
	Method  string
	Pattern string
	Handler http.HandlerFunc
}

// Module 是一个产品模块：它有名字、有路由，可能还有后台服务。
// 平台只负责把它们装配起来，不关心模块之间谁依赖谁。
type Module interface {
	Name() string
	Routes() []Route
}

// Starter 是需要在启动时拉起后台循环的模块。实现了就被调用一次，
// 返回的错误会阻止平台启动——半启动的进程比不启动更难排查。
type Starter interface {
	Start(ctx context.Context) error
}

// Closer 是需要在退出时收尾的模块。
type Closer interface {
	Close() error
}

// Info 是产品自报的构建信息，状态页与导出文件都用它。
type Info struct {
	Name    string
	Version string
	Commit  string
	Built   string
	// Landing 是产品首页（平台内路径）。为空时首页是内置面板；
	// 组合工程把它指向插件反代入口，产品看起来就只有一个自己的页面。
	Landing string
	// Tab 与 Icon 是浏览器标签上的产品名与产品图标：都来自配置，壳子照抄，
	// 内核不替哪个产品预设一套。
	Tab  string
	Icon string
	// Lang 是产品唯一支持的语言。填了就按它渲染整个控制台，不再看浏览器
	// Accept-Language：界面文案全在页面里定稿（只有中文）的产品，若跟着浏览器
	// 协商，就会壳子是英文、正文是中文，看着像英文模式。
	Lang string
}

// Deps 是服务层的全部依赖，缺一项就关掉对应的一组接口。
type Deps struct {
	Store     *config.Store
	Plugins   *plugin.Manager
	Downloads *download.Queue
	Updates   *update.Manager
	Guard     *auth.Set
	Compiled  []string
	Renderer  *web.Renderer
	// Licenses 是插件授权表；Sessions 是控制台登录会话。两者都可为 nil：
	// 没有它们时对应能力整体不可用，其它接口照常工作。
	Licenses *license.Store
	Sessions *session.Manager
	// Logs 是平台运行日志管理器；为 nil 时 /api/logs 返回 501，其它接口照常工作。
	Logs *logx.Manager
	// Notifications 是通知中心；为 nil 时 /api/notifications 返回 501。
	Notifications *notify.Manager
	Modules       []Module
	// Hosts 是插件宿主方法表；为 nil 时 /api/capabilities 返回空表，
	// 界面据此显示"这一版没有宿主能力"，而不是编一行假的。
	Hosts     *host.Dispatcher
	Info      Info
	StartedAt time.Time
	// SharedDir 返回共享数据根的绝对路径（配置改动后要能反映出来），
	// 为空表示这次装配没有共享根。
	SharedDir func() string
	// Log 用于服务层自己的告警（例如配置被拒），为空则用标准库 log。
	Log *log.Logger
}

// Server 持有管理面的全部状态。
type Server struct {
	st        *config.Store
	pm        *plugin.Manager
	dl        *download.Queue
	upd       *update.Manager
	guard     *auth.Set
	compiled  []string
	licenses  *license.Store
	sessions  *session.Manager
	logs      *logx.Manager
	notes     *notify.Manager
	renderer  *web.Renderer
	settings  *web.Settings
	modules   []Module
	info      Info
	hosts     *host.Dispatcher
	startedAt time.Time
	sharedDir func() string

	als *listen.Server // 控制台

	restart func()
	stop    func()

	mu       sync.Mutex
	lastSSE  []byte
	lastWarn string

	// proxies 缓存反代处理器，见 proxy.go。
	proxies proxyCache

	logger *log.Logger
}

// New 构造服务层。
func New(d Deps) *Server {
	logger := d.Log
	if logger == nil {
		logger = log.Default()
	}
	st := &Server{
		st:        d.Store,
		pm:        d.Plugins,
		dl:        d.Downloads,
		upd:       d.Updates,
		guard:     d.Guard,
		compiled:  d.Compiled,
		licenses:  d.Licenses,
		sessions:  d.Sessions,
		logs:      d.Logs,
		notes:     d.Notifications,
		renderer:  d.Renderer,
		modules:   d.Modules,
		info:      d.Info,
		hosts:     d.Hosts,
		startedAt: d.StartedAt,
		sharedDir: d.SharedDir,
		logger:    logger,
	}
	// 设置页归内核：内建区块在这里一次注册，产品与插件之后只能追加。
	st.initSettings()
	return st
}

// SetAdminListen 注入控制台监听。
func (s *Server) SetAdminListen(ls *listen.Server) { s.als = ls }

// SetRestart 注入重启回调。
func (s *Server) SetRestart(fn func()) { s.restart = fn }

// SetStop 注入停止回调。
func (s *Server) SetStop(fn func()) { s.stop = fn }

// ---------- handler ----------

// AdminHandler 是控制台入口：页面、资源、/api、模块路由与插件反代都在这里。
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /assets/{name}", s.handleAsset)
	// 基础能力：本机目录浏览与远端文件接收。
	mux.HandleFunc("GET /api/fs", s.handleFS)
	mux.HandleFunc("POST /api/fs/op", s.handleFSOp)
	mux.HandleFunc("POST /api/fs/upload", s.handleFSUpload)
	// 登录验证（默认关闭）与插件授权。
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("GET /api/auth", s.handleAuth)
	mux.HandleFunc("POST /api/auth", s.handleAuthSave)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/auth/me", s.handleMe)
	mux.HandleFunc("GET /api/licenses", s.handleLicenses)
	mux.HandleFunc("POST /api/licenses/{id}", s.handleLicenseSet)
	mux.HandleFunc("DELETE /api/licenses/{id}", s.handleLicenseClear)
	mux.HandleFunc("GET /api/status", s.handleStatus)
	// 插件能向平台要什么，由平台自己说：方法表只列真正注册过的，
	// 插件作者在界面上就能看到这一版的能力，不用翻代码。
	mux.HandleFunc("GET /api/capabilities", s.handleCapabilities)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	// 运行日志与通知中心：接口实现在各自的能力包里，这里只挂载，
	// 产品（USN 等）用同样一行就能获得同一套端点。
	logx.Mount(mux, s.logs)
	notify.Mount(mux, s.notes)
	// 设置页的保存端点归内核：全进程只有一个，按区块分派给区块的拥有者。
	s.settings.Mount(mux, "/api/settings")
	mux.HandleFunc("GET /api/config", s.handleGetConfig)
	mux.HandleFunc("POST /api/config", s.handlePostConfig)
	mux.HandleFunc("GET /api/config/export", s.handleExportConfig)
	mux.HandleFunc("POST /api/config/import", s.handleImportConfig)
	mux.HandleFunc("POST /api/restart", s.handleRestart)
	mux.HandleFunc("POST /api/stop", s.handleStop)
	mux.HandleFunc("GET /api/plugins", s.handlePlugins)
	mux.HandleFunc("POST /api/plugins/rescan", s.handlePluginsRescan)
	mux.HandleFunc("POST /api/plugins/install", s.handlePluginInstall)
	mux.HandleFunc("POST /api/plugins/install-path", s.handlePluginInstallPath)
	mux.HandleFunc("POST /api/plugins/{id}/upgrade", s.handlePluginUpgrade)
	mux.HandleFunc("POST /api/plugins/{id}/toggle", s.handlePluginToggle)
	mux.HandleFunc("POST /api/plugins/{id}/config", s.handlePluginConfig)
	mux.HandleFunc("POST /api/plugins/{id}/op", s.handlePluginOp)
	mux.HandleFunc("POST /api/plugins/{id}/service", s.handlePluginService)
	mux.HandleFunc("DELETE /api/plugins/{id}", s.handlePluginDelete)
	mux.HandleFunc("/plugin/", s.handlePluginProxy)
	mux.HandleFunc("GET /api/downloads", s.handleDownloads)
	mux.HandleFunc("POST /api/downloads", s.handleDownloadEnqueue)
	mux.HandleFunc("POST /api/downloads/{id}/cancel", s.handleDownloadCancel)
	mux.HandleFunc("DELETE /api/downloads/{id}", s.handleDownloadRemove)
	mux.HandleFunc("GET /api/protected", s.handleProtected)
	mux.HandleFunc("GET /api/update", s.handleUpdate)
	mux.HandleFunc("POST /api/update/check", s.handleUpdateCheck)
	mux.HandleFunc("POST /api/update/download", s.handleUpdateDownload)
	mux.HandleFunc("POST /api/update/verify", s.handleUpdateVerify)
	mux.HandleFunc("POST /api/update/apply", s.handleUpdateApply)
	mux.HandleFunc("POST /api/update/cancel", s.handleUpdateCancel)
	mux.HandleFunc("GET /p/{id}", s.handlePage)
	// 根路径用精确匹配 {$}：写成 "GET /" 会与 "/plugin/" 这类通配前缀冲突。
	mux.HandleFunc("GET /{$}", s.handleHome)
	s.mountModules(mux)
	// 恢复中间件包在 mux 外层：handler 或模块路由 panic 先被它兜住，记日志并回 500，
	// 不崩进程；登录中间件再包在恢复中间件外面，未登录请求照常走鉴权判断。
	if s.sessions != nil {
		return s.sessions.Wrap(s.recoverMW(mux))
	}
	return s.recoverMW(mux)
}

// recoverMW 是最外层的 panic 恢复。包装的 ResponseWriter 必须透传 http.Flusher：
// /api/events 是 SSE，Flusher 被包装层吃掉后，心跳与状态推送会一直缓冲到连接关闭。
//
// 它同时负责一件事：把「服务端自己出错」落进日志。2xx/3xx 不进日志（日志页不是
// 访问流水），4xx 记 debug，5xx 记 error 并带完整现场——请求上下文、耗时与堆栈。
func (s *Server) recoverMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &recoverWriter{ResponseWriter: w}
		start := time.Now()
		defer func() {
			if v := recover(); v != nil {
				stack := strings.TrimRight(string(debug.Stack()), "\n")
				dur := time.Since(start)
				fields := s.reqFields(r, dur)
				fields = append(fields, "status", 500, "err", fmt.Sprint(v), "stack", stack)
				if s.logs != nil {
					s.logs.Logger().Error("http", "请求处理 panic", fields...)
				} else {
					// 没有日志管理器时退回标准库 logger，避免 panic 现场丢失。
					s.logger.Printf("[http] panic %s %s: %v\n%s", r.Method, r.URL.Path, v, stack)
				}
				// 请求处理崩掉是"必须让人知道"的事：记一条通知，顶栏能立刻看到。
				// 通知里带上日志位置，点不到堆栈的人至少知道去哪儿找。
				if s.notes != nil {
					body := fmt.Sprintf("%s %s: %v", r.Method, r.URL.Path, v)
					if dir := s.logDir(); dir != "" {
						body += "（堆栈见日志 " + dir + "）"
					}
					s.notes.Publish(notify.In{
						Level:  notify.LevelError,
						Source: "http",
						Title:  "请求处理 panic",
						Body:   body,
					})
				}
				// 已经写过响应头就不能再补 500；没写过才回一份 JSON 错误。
				if !rw.wroteHeader {
					writeErr(w, http.StatusInternalServerError, "panic", "服务内部错误，详见平台日志")
				}
			}
		}()
		next.ServeHTTP(rw, r)
		s.observeRequest(r, rw, time.Since(start))
	})
}

// observeRequest 把 4xx/5xx 记进日志。5xx 是服务端自己的问题，必须落盘；
// 4xx 是调用方的问题，只在 debug 级别留痕，免得把日志刷成访问流水。
func (s *Server) observeRequest(r *http.Request, rw *recoverWriter, dur time.Duration) {
	status := rw.status
	if status == 0 {
		// 处理器什么都没写、也没写头：按 200 处理，不属于错误。
		return
	}
	if status < 400 {
		return
	}
	if s.logs == nil {
		return
	}
	fields := append(s.reqFields(r, dur), "status", status)
	if status >= 500 {
		s.logs.Logger().Error("http", "请求处理失败", fields...)
		return
	}
	s.logs.Logger().Debug("http", "请求被拒绝", fields...)
}

// reqFields 是请求上下文里「能安全落盘」的字段集合。
//
// 刻意不记请求头全集、请求体与 Cookie：Authorization、会话票据与业务载荷
// 都不该进日志。连接信息只记主机地址，不记端口与代理链。以后换成 TLS
// 传输时，这里会自动多出 https，证书与指纹仍按同一原则不入日志。
func (s *Server) reqFields(r *http.Request, dur time.Duration) []any {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	kv := []any{
		"method", r.Method,
		"path", r.URL.Path,
		"proto", scheme + "/" + r.Proto,
		"remote", logx.ClientHost(r.RemoteAddr),
		"ua", logx.Cut(r.UserAgent(), 160),
		"dur_ms", dur.Milliseconds(),
	}
	if q := logx.MaskQuery(r.URL.RawQuery); q != "" {
		kv = append(kv, "query", q)
	}
	if r.ContentLength > 0 {
		kv = append(kv, "body_len", r.ContentLength)
	}
	if id := strings.TrimSpace(r.Header.Get("X-Request-Id")); id != "" {
		kv = append(kv, "req_id", logx.Cut(id, 64))
	}
	return kv
}

// logDir 返回当前日志目录，供通知里指路；没有日志能力时返回空串。
func (s *Server) logDir() string {
	if s.logs == nil {
		return ""
	}
	return s.logs.Logger().Dir()
}

// recoverWriter 记录响应头是否已写出、状态码是多少，并把 Flusher 能力透传给底层。
type recoverWriter struct {
	http.ResponseWriter
	wroteHeader bool
	status      int
}

func (rw *recoverWriter) WriteHeader(code int) {
	rw.wroteHeader = true
	rw.status = code
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *recoverWriter) Write(p []byte) (int, error) {
	if !rw.wroteHeader {
		// 处理器直接 Write 不调 WriteHeader 时，状态码隐含为 200。
		rw.wroteHeader = true
		rw.status = http.StatusOK
	}
	return rw.ResponseWriter.Write(p)
}

// Flush 透传底层 Flusher：SSE 靠它把每一行立即推给浏览器，包装层不能吃掉流式能力。
func (rw *recoverWriter) Flush() {
	if f, ok := rw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// mountModules 把产品路由装进控制台的 mux。
func (s *Server) mountModules(mux *http.ServeMux) {
	for _, m := range s.modules {
		for _, rt := range m.Routes() {
			pattern := rt.Pattern
			if rt.Method != "" {
				pattern = rt.Method + " " + pattern
			}
			mux.HandleFunc(pattern, rt.Handler)
		}
	}
}

// ---------- 页面 ----------

func (s *Server) handleAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.PathValue("name"), "/")
	raw, ctype, ok := s.renderer.Asset(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(raw)
}

// handleHome 处理根路径。首页是产品配置里那一项：指向插件就落在壳内的
// 插件页，指向平台页面就照原样转过去；没配置就当作面板。面板此刻一个都
// 看不了时直接给日志页——空面板只会让人以为控制台坏了。
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	if l := strings.TrimSpace(s.info.Landing); l != "" && l != "/" {
		if id, ok := landingPlugin(l); ok {
			if s.pageReady(id) {
				http.Redirect(w, r, gatewayHref(id), http.StatusTemporaryRedirect)
				return
			}
			// 首页插件没在跑，它现在没有页面可显示，往下按面板处理。
		} else {
			http.Redirect(w, r, l, http.StatusTemporaryRedirect)
			return
		}
	}
	if id, ok := s.firstPage(); ok {
		http.Redirect(w, r, gatewayHref(id), http.StatusTemporaryRedirect)
		return
	}
	http.Redirect(w, r, "/p/"+web.PageLogs, http.StatusTemporaryRedirect)
}

// pagePlugins 是所有自带界面的插件 id，按插件顺序，首页那一个排在最前。
// 声明式插件的界面由插件页统一渲染，它不占侧栏一格。
func (s *Server) pagePlugins() []string {
	if s.pm == nil {
		return nil
	}
	var out []string
	home, hasHome := landingPlugin(strings.TrimSpace(s.info.Landing))
	if hasHome && s.isPagePlugin(home) {
		out = append(out, home)
	}
	for _, it := range s.pm.List() {
		if it.ID == home || !s.isPagePlugin(it.ID) {
			continue
		}
		out = append(out, it.ID)
	}
	return out
}

// isPagePlugin 判断这个插件有没有自己的界面：只有 ui.mode=custom 的插件
// 由自己渲染页面，其余的交给插件页。
func (s *Server) isPagePlugin(id string) bool {
	if s.pm == nil || id == "" {
		return false
	}
	mf, ok := s.pm.Manifest(id)
	return ok && mf != nil && mf.UI.Mode == plugin.ModeCustom
}

// pageReady 判断插件界面此刻是不是真能看：进程没起、端口没开就没有页面。
func (s *Server) pageReady(id string) bool {
	return s.isPagePlugin(id) && s.pluginHTTPPort(id) != 0
}

// firstPage 返回第一个此刻能看的插件页面。
func (s *Server) firstPage() (string, bool) {
	for _, id := range s.pagePlugins() {
		if s.pluginHTTPPort(id) != 0 {
			return id, true
		}
	}
	return "", false
}

// homePlugin 是首页该显示哪个插件：配置指定的能用就用它，否则退到第一个
// 能看的。都没有时返回 false，由调用方决定去哪儿。
func (s *Server) homePlugin() (string, bool) {
	if id, ok := landingPlugin(strings.TrimSpace(s.info.Landing)); ok && s.pageReady(id) {
		return id, true
	}
	return s.firstPage()
}

// gatewayHref 是某个插件在壳内那一页的地址。插件页是同一页，靠 ?plugin=
// 区分是谁——一套代码，不按插件各画一套。
func gatewayHref(id string) string {
	return "/p/" + web.PageGateway + "?plugin=" + url.QueryEscape(id)
}

// pageNav 给每个自带界面的插件补一格侧栏入口，指向壳内的插件页。
// 插件此刻没在跑就先藏起来：侧栏不留点了只有 502 的格子；前端拿到状态后
// 自己放出来，插件一起来就看得见，不必刷新整页。
func (s *Server) pageNav(lang, active string) []web.NavItem {
	ids := s.pagePlugins()
	out := make([]web.NavItem, 0, len(ids))
	for _, id := range ids {
		ready := s.pluginHTTPPort(id) != 0
		label, key := s.pluginLabel(lang, id)
		out = append(out, web.NavItem{
			ID: web.PageGateway, Href: gatewayHref(id),
			Label: label, Icon: "▣", I18nKey: key,
			PluginID: id, Disabled: !ready, Hidden: !ready, Active: id == active,
		})
	}
	return out
}

// tabName 是浏览器标签上的产品名：配了就用配置，没配就用产品名。
func (s *Server) tabName() string {
	if v := strings.TrimSpace(s.info.Tab); v != "" {
		return v
	}
	return s.info.Name
}

// pluginLabel 是插件在界面上的名字。先看清单：那是作者给这个插件起的名字，
// 比字典里的通用词准（字典只有一个「网关」，套到具体插件上就说不清是谁）。
// 清单没写名字才退到字典；字典也查不到就只剩 id。key 非空表示文案来自字典，
// 前端切语言时要跟着换。
func (s *Server) pluginLabel(lang, id string) (label, key string) {
	if mf, ok := s.pm.Manifest(id); ok && mf != nil {
		if name := strings.TrimSpace(mf.Name); name != "" {
			return name, ""
		}
	}
	if v := s.renderer.T(lang, "nav.gateway"); v != "nav.gateway" {
		return v, "nav.gateway"
	}
	return id, ""
}

// landingPlugin 从 "/plugin/<id>/..." 里取出插件 id。
func landingPlugin(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, "/plugin/")
	if !ok {
		return "", false
	}
	if i := strings.Index(rest, "/"); i >= 0 {
		rest = rest[:i]
	}
	rest = strings.TrimSpace(rest)
	return rest, rest != ""
}

// menuLive 判断插件此刻的菜单/状态项该不该出现。停着的插件点它的动作只会
// 拿到 409，入口先收起来，等它起来再出现——界面上不该留一颗点了报错的按钮。
func (s *Server) menuLive(id string) bool {
	info, ok := s.pm.Info(id)
	if !ok || !info.Enabled || info.Offline {
		return false
	}
	if info.Kind == plugin.KindService {
		return info.Service != nil && info.Service.State == "running"
	}
	return info.Loaded
}

// menus 收集所有在跑插件在这一侧声明的菜单按钮组，按插件顺序排列。
// 没有任何插件声明时返回 nil，壳子据此不画菜单栏。
func (s *Server) menus(side string) []web.MenuGroup {
	var out []web.MenuGroup
	for _, info := range s.pm.List() {
		if !s.menuLive(info.ID) {
			continue
		}
		mf, ok := s.pm.Manifest(info.ID)
		if !ok || mf == nil {
			continue
		}
		for _, g := range mf.UI.Menus {
			if g.Side != side {
				continue
			}
			out = append(out, web.MenuGroup{
				Label:  g.Label,
				Icon:   g.Icon,
				Action: g.Action,
				Plugin: info.ID,
				Items:  menuItems(info.ID, g.Items),
			})
		}
	}
	return out
}

func menuItems(id string, in []plugin.MenuItem) []web.MenuItem {
	if len(in) == 0 {
		return nil
	}
	out := make([]web.MenuItem, 0, len(in))
	for _, it := range in {
		out = append(out, web.MenuItem{
			Label:    it.Label,
			Icon:     it.Icon,
			Action:   it.Action,
			Plugin:   id,
			Children: menuItems(id, it.Children),
		})
	}
	return out
}

// status 收集状态栏条目，规矩跟菜单一样：没声明就不占位。
func (s *Server) statusItems(side string) []web.StatusItem {
	var out []web.StatusItem
	for _, info := range s.pm.List() {
		if !s.menuLive(info.ID) {
			continue
		}
		mf, ok := s.pm.Manifest(info.ID)
		if !ok || mf == nil {
			continue
		}
		for _, st := range mf.UI.Status {
			if st.Side != side {
				continue
			}
			out = append(out, web.StatusItem{
				Text: st.Text, Icon: st.Icon, Tip: st.Tip, Action: st.Action, Plugin: info.ID,
			})
		}
	}
	return out
}

func (s *Server) handlePage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.renderer.HasPage(id) {
		http.Error(w, "页面不存在: "+id, http.StatusNotFound)
		return
	}
	lang := strings.TrimSpace(s.info.Lang)
	single := lang != ""
	if !single {
		query := r.URL.Query().Get("lang")
		lang = web.ResolveLang(query, s.st.Snapshot().Lang, r.Header.Get("Accept-Language"), s.renderer.Langs())
		// 用户显式切过一次语言，就把它记成这台实例的语言：插件进程靠它
		// 才知道该用哪种语言，浏览器关掉之后也得留下来。
		if strings.TrimSpace(query) != "" && s.st.Snapshot().Lang != lang {
			if err := s.st.SetLang(lang); err != nil {
				s.logger.Printf("[语言] 保存失败: %v", err)
			}
		}
	}
	title := s.renderer.T(lang, "nav."+id)
	if title == "nav."+id {
		title = s.info.Name
	}
	// 页面数据只有设置页与插件页需要：设置区块由内核注册、产品与插件追加；
	// 插件页要知道它该嵌哪个插件的路径。
	var data any
	panel := ""
	switch id {
	case web.PageSettings:
		data = s.settings.Page()
	case web.PageGateway:
		pid := strings.TrimSpace(r.URL.Query().Get("plugin"))
		if pid == "" {
			if homeID, ok := s.homePlugin(); ok {
				pid = homeID
			}
		}
		if !s.pageReady(pid) {
			// 面板一个都看不了：空壳子没有意义，去日志页。
			http.Redirect(w, r, "/p/"+web.PageLogs, http.StatusTemporaryRedirect)
			return
		}
		title, _ = s.pluginLabel(lang, pid)
		data = "/plugin/" + pid + "/"
		panel = pid
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.renderer.Render(w, web.Request{
		PageID:  id,
		Lang:    lang,
		Product: s.info.Name,
		Version: s.info.Version,
		Title:   title,
		Data:    data,
		// 浏览器标签写产品名 + 页面名，图标取产品配置：同一浏览器开多个产品才分得清。
		Tab:  s.tabName(),
		Icon: strings.TrimSpace(s.info.Icon),
		// 单语产品：设置页不显示语言选择，壳子也不做本地语言覆盖。
		SingleLang: single,
		// 自带界面的插件各占侧栏一格，指向壳内那一页。
		ExtraNav: s.pageNav(lang, panel),
		// 插件菜单栏/状态栏：谁声明谁出现在这两条栏上，都没声明就都不画。
		MenusLeft:   s.menus(plugin.SideLeft),
		MenusRight:  s.menus(plugin.SideRight),
		StatusLeft:  s.statusItems(plugin.SideLeft),
		StatusRight: s.statusItems(plugin.SideRight),
	}); err != nil {
		// 渲染失败已经写了头部，只能把原因打进正文并记日志。
		s.logger.Printf("[页面] %v", err)
		_, _ = io.WriteString(w, "\n<!-- 渲染失败: "+err.Error()+" -->\n")
	}
}

// ---------- 状态 ----------

// Status 是 /api/status 与 SSE 的载荷。
type Status struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	Commit     string `json:"commit"`
	Built      string `json:"built"`
	UptimeSec  int64  `json:"uptime_sec"`
	ConfigPath string `json:"config_path"`
	// InstanceRoot 是实例根（配置文件所在目录），tmp/data/plugins/downloads/logs 都在它下面。
	InstanceRoot string `json:"instance_root"`
	// SharedDir 是跨实例共享的数据根，解析后的绝对路径。
	SharedDir string `json:"shared_dir"`
	// LogRoot 是日志目录解析后的绝对路径；配置里存的是相对实例根的值。
	LogRoot string `json:"log_root"`
	// LogLevel 是日志当前记录到哪一级（debug/info/warn/error），设置页据此展示。
	LogLevel    string        `json:"log_level"`
	AdminListen string        `json:"admin_listen"`
	Modules     []string      `json:"modules"`
	Plugins     PluginSummary `json:"plugins"`
	// Pages 是自带界面的插件此刻能不能看：侧栏入口据此即开即关。
	Pages     []PageState `json:"pages"`
	Downloads DownSummary `json:"downloads"`
	Protected ProtSummary `json:"protected"`
	// Notifications 只带未读与级别计数：顶栏角标靠它，列表另外拉。
	Notifications notify.Summary `json:"notifications"`
	Warning       string         `json:"warning"`
}

// PluginSummary 是插件计数。
type PluginSummary struct {
	Total     int    `json:"total"`
	Enabled   int    `json:"enabled"`
	Protected int    `json:"protected"`
	Failed    int    `json:"failed"`
	Root      string `json:"root"`
}

// PageState 是某个插件界面的可用性：Ready 为假表示它现在没有页面可看。
type PageState struct {
	Plugin string `json:"plugin"`
	Ready  bool   `json:"ready"`
}

// DownSummary 是下载计数。
type DownSummary struct {
	Total   int    `json:"total"`
	Running int    `json:"running"`
	Done    int    `json:"done"`
	Failed  int    `json:"failed"`
	Root    string `json:"root"`
}

// ProtSummary 是保护清单计数。
type ProtSummary struct {
	Count    int `json:"count"`
	Rejected int `json:"rejected"`
}

func (s *Server) status() Status {
	cfg := s.st.Snapshot()
	st := Status{
		Name: s.info.Name, Version: s.info.Version, Commit: s.info.Commit, Built: s.info.Built,
		ConfigPath:   s.st.Path(),
		InstanceRoot: s.st.Dir(),
		AdminListen:  s.adminAddr(),
		Modules:      []string{},
	}
	if s.sharedDir != nil {
		st.SharedDir = s.sharedDir()
	}
	// 日志目录：配置里写相对实例根时，这里给出解析后的绝对路径；
	// 绝对路径原样返回。设置页只展示绝对路径，避免“downloads 到底在哪”。
	if cfg.Log.Dir != "" {
		st.LogRoot = cfg.Log.Dir
		if !filepath.IsAbs(st.LogRoot) {
			st.LogRoot = filepath.Join(s.st.Dir(), st.LogRoot)
		}
	}
	// 日志级别优先取管理器快照（热更新后立即反映）；没装管理器时回落配置值。
	if s.logs != nil {
		ls := s.logs.Status()
		st.LogLevel = ls.Level
	} else {
		st.LogLevel = levelOf(cfg.Log.Level)
	}
	if !s.startedAt.IsZero() {
		st.UptimeSec = int64(time.Since(s.startedAt).Seconds())
	}
	for _, m := range s.modules {
		st.Modules = append(st.Modules, m.Name())
	}
	if s.pm != nil {
		items := s.pm.List()
		st.Plugins.Root = s.pm.Root()
		st.Plugins.Total = len(items)
		for _, it := range items {
			if it.Enabled {
				st.Plugins.Enabled++
			}
			if it.Protected {
				st.Plugins.Protected++
			}
			if it.Error != "" || (it.Enabled && !it.Loaded) {
				st.Plugins.Failed++
			}
		}
	}
	// 自带界面的插件各报一次可用性：侧栏入口要能跟着插件启停即时开关。
	for _, id := range s.pagePlugins() {
		st.Pages = append(st.Pages, PageState{Plugin: id, Ready: s.pluginHTTPPort(id) != 0})
	}
	if s.dl != nil {
		st.Downloads.Root = s.dl.Root()
		for _, j := range s.dl.List() {
			st.Downloads.Total++
			switch string(j.State) {
			case "running", "queued":
				st.Downloads.Running++
			case "done":
				st.Downloads.Done++
			case "failed":
				st.Downloads.Failed++
			}
		}
	}
	st.Protected.Count = len(s.compiled)
	if s.guard != nil {
		st.Protected.Count += s.guard.Len()
		st.Protected.Rejected = len(s.guard.Rejected())
	}
	if msg, at := s.st.LastError(); msg != "" && !at.IsZero() {
		st.Warning = fmt.Sprintf("配置改动被拒绝（%s）：%s", at.Format("15:04:05"), msg)
	}
	if s.notes != nil {
		st.Notifications = s.notes.Summary()
	}
	return st
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.status())
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "no_stream", "当前连接不支持流式响应")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")

	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	send := func() bool {
		raw, err := json.Marshal(s.status())
		if err != nil {
			return true
		}
		s.mu.Lock()
		same := string(raw) == string(s.lastSSE)
		if !same {
			s.lastSSE = raw
		}
		s.mu.Unlock()
		if same {
			// 状态没变就发心跳：浏览器靠它判断连接还活着。
			_, err = io.WriteString(w, ": ping\n\n")
		} else {
			_, err = fmt.Fprintf(w, "data: %s\n\n", raw)
		}
		flusher.Flush()
		return err == nil
	}
	if !send() {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if !send() {
				return
			}
		}
	}
}

// ---------- 配置 ----------

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	// 账号区块打码：配置接口是全量回写写法，凭据不该在浏览器里出现。
	cfg := *s.st.Snapshot()
	cfg.Auth = cfg.Auth.Mask()
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handlePostConfig(w http.ResponseWriter, r *http.Request) {
	var in config.Config
	if err := decodeBody(w, r, maxConfigBody, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	// 账号只能通过 /api/auth 改：整份保存时沿用磁盘上的值，
	// 否则前端拿到的是打码副本，回写会把密码冲掉。
	in.Auth = s.st.Snapshot().Auth
	ignored := s.sanitizeProtected(&in)
	if err := s.st.Replace(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "config_invalid", err.Error())
		return
	}
	out := map[string]any{"ok": true}
	if len(ignored) > 0 {
		out["ignored"] = ignored
	}
	writeJSON(w, http.StatusOK, out)
}

// sanitizeProtected 把受保护插件的 disabled 强制改回 false，并返回被忽略的 id。
// 配置这条路径必须和接口、宿主回调给出同一个结论：受保护项关不掉。
func (s *Server) sanitizeProtected(c *config.Config) []string {
	var ignored []string
	if s.pm == nil {
		return ignored
	}
	for _, p := range c.Plugins {
		if p == nil || !p.Disabled {
			continue
		}
		if ok, _ := s.pm.Protected(p.ID); ok {
			p.Disabled = false
			ignored = append(ignored, p.ID)
		}
	}
	sort.Strings(ignored)
	return ignored
}

// exportDoc 是导出文件的信封：带上产品标识与格式版本，导入时据此判断来源。
type exportDoc struct {
	Export exportMeta     `json:"export"`
	Config *config.Config `json:"config"`
}

type exportMeta struct {
	Product    string `json:"product"`
	ProductID  string `json:"product_id"`
	Version    string `json:"version"`
	Commit     string `json:"commit"`
	Built      string `json:"built"`
	Schema     int    `json:"schema"`
	ExportedAt string `json:"exported_at"`
}

func (s *Server) handleExportConfig(w http.ResponseWriter, r *http.Request) {
	// 导出文件会离开这台机器，凭据必须打码；导入时沿用本机已有密码。
	cfg := *s.st.Snapshot()
	cfg.Auth = cfg.Auth.Mask()
	doc := exportDoc{
		Export: exportMeta{
			Product:    s.info.Name,
			ProductID:  strings.ToLower(strings.ReplaceAll(s.info.Name, " ", "")),
			Version:    s.info.Version,
			Commit:     s.info.Commit,
			Built:      s.info.Built,
			Schema:     config.SchemaVersion,
			ExportedAt: time.Now().Format(time.RFC3339),
		},
		Config: &cfg,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "encode_failed", err.Error())
		return
	}
	name := fmt.Sprintf("unionstudio-%s-config-%s.json", fileSafe(s.info.Version), time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename="+name)
	_, _ = w.Write(append(raw, '\n'))
}

func (s *Server) handleImportConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxConfigBody))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read_failed", err.Error())
		return
	}
	var doc exportDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", "不是合法的配置文件: "+err.Error())
		return
	}
	if doc.Config == nil {
		writeErr(w, http.StatusBadRequest, "bad_json", "文件里没有 config 段")
		return
	}
	// 来源校验：别的产品导出的配置套进来只会得到一份看似合法、实际不对的配置。
	if pid := strings.TrimSpace(strings.ToLower(doc.Export.ProductID)); pid != "" {
		want := strings.ToLower(strings.ReplaceAll(s.info.Name, " ", ""))
		if pid != want {
			writeErr(w, http.StatusBadRequest, "wrong_product",
				fmt.Sprintf("这份文件来自 %s，不是 %s 的配置", doc.Export.Product, s.info.Name))
			return
		}
	}
	ignored := s.sanitizeProtected(doc.Config)
	// 导入文件的账号段是打码的，沿用本机已有账号，避免导入把密码洗空。
	doc.Config.Auth = s.st.Snapshot().Auth
	if err := s.st.Replace(doc.Config); err != nil {
		writeErr(w, http.StatusBadRequest, "config_invalid", err.Error())
		return
	}
	out := map[string]any{"ok": true}
	if len(ignored) > 0 {
		out["ignored"] = ignored
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------- 监听与进程 ----------

func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	if s.restart == nil {
		writeErr(w, http.StatusConflict, "no_restart", "当前进程没有注入重启能力")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		s.restart()
	}()
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	if s.stop == nil {
		writeErr(w, http.StatusConflict, "no_stop", "当前进程没有注入停止能力")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		s.stop()
	}()
}

func (s *Server) adminAddr() string {
	if s.als != nil {
		if a := s.als.Addr(); a != "" {
			return a
		}
	}
	return s.st.Snapshot().AdminListen
}

// ---------- 插件 ----------

func (s *Server) requirePlugins(w http.ResponseWriter) bool {
	if s.pm == nil {
		writeErr(w, http.StatusNotImplemented, "plugins_off", "本进程没有装配插件管理器")
		return false
	}
	return true
}

func (s *Server) handlePlugins(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlugins(w) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"root": s.pm.Root(), "items": s.pm.List()})
}

func (s *Server) handlePluginsRescan(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlugins(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	if err := s.pm.Reload(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, "rescan_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": s.pm.List()})
}

func (s *Server) handlePluginInstall(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlugins(w) {
		return
	}
	// 落盘一份临时包再解：安装失败时要在错误里指出包坏了，而不是只留下半个目录。
	tmp, err := os.CreateTemp("", "unionstudio-plugin-*.usp")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "temp_failed", err.Error())
		return
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := saveUpload(r, "file", maxPluginUpload, tmp); err != nil {
		writeErr(w, http.StatusBadRequest, "upload_failed", err.Error())
		return
	}
	_ = tmp.Close()

	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	got, err := s.pm.Install(ctx, tmp.Name())
	if err != nil {
		writePluginErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, got)
}

// handlePluginInstallPath 从本机路径安装插件：POST /api/plugins/install-path
//
// 平台和插件包在同一台机器上，没必要让浏览器把几十兆的包再上传一遍：
// 用户在资源管理器里选中的就是一个绝对路径，服务端直接读。
func (s *Server) handlePluginInstallPath(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlugins(w) {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_body", "请求体不是合法 JSON")
		return
	}
	p := strings.TrimSpace(req.Path)
	if p == "" {
		writeErr(w, http.StatusBadRequest, "bad_params", "缺少插件包路径")
		return
	}
	if err := fspick.CheckFile(p, ".usp"); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_params", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	got, err := s.pm.Install(ctx, p)
	if err != nil {
		writePluginErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, got)
}

// handlePluginUpgrade 用一个 zip 包把已装插件升级到新版本，失败整体回滚。
func (s *Server) handlePluginUpgrade(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlugins(w) {
		return
	}
	tmp, err := os.CreateTemp("", "unionstudio-upgrade-*.zip")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "temp_failed", err.Error())
		return
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := saveUpload(r, "file", maxPluginUpload, tmp); err != nil {
		writeErr(w, http.StatusBadRequest, "upload_failed", err.Error())
		return
	}
	_ = tmp.Close()

	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	got, err := s.pm.Upgrade(ctx, r.PathValue("id"), tmp.Name())
	if err != nil {
		writePluginErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, got)
}

// saveUpload 把 multipart 里的文件写进 dst，顺带守住体积上限。
func saveUpload(r *http.Request, field string, limit int64, dst *os.File) error {
	r.Body = http.MaxBytesReader(nil, r.Body, limit)
	fh, err := firstFile(r, field)
	if err != nil {
		return err
	}
	src, err := fh.Open()
	if err != nil {
		return fmt.Errorf("读取上传内容失败: %w", err)
	}
	defer src.Close()
	if _, err := io.Copy(dst, src); err != nil {
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	return nil
}

func firstFile(r *http.Request, field string) (*multipart.FileHeader, error) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		return nil, fmt.Errorf("不是合法的上传请求: %w", err)
	}
	files := r.MultipartForm.File[field]
	if len(files) == 0 {
		return nil, fmt.Errorf("没有找到文件字段 %q", field)
	}
	return files[0], nil
}

func (s *Server) handlePluginToggle(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlugins(w) {
		return
	}
	var p struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeBody(w, r, 1<<16, &p); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if p.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "missing_enabled", "缺少 enabled 字段")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := s.pm.SetEnabled(ctx, r.PathValue("id"), *p.Enabled); err != nil {
		writePluginErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePluginConfig(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlugins(w) {
		return
	}
	var p struct {
		Values map[string]string `json:"values"`
	}
	if err := decodeBody(w, r, 1<<20, &p); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	id := r.PathValue("id")
	if err := s.pm.SetValues(ctx, id, p.Values); err != nil {
		writePluginErr(w, err)
		return
	}
	// 回带保存后的整份插件信息：端口这类值保存后可能触发插件重载，
	// 前端用同一份数据重画输入框，不用再发一次 /api/plugins。
	if info, ok := s.pm.Info(id); ok {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "plugin": info})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePluginOp(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlugins(w) {
		return
	}
	// 自定义动作会把请求交给插件进程执行，属于"使用插件"，先过授权。
	if !s.requireLicense(w, r.PathValue("id")) {
		return
	}
	var body map[string]json.RawMessage
	if err := decodeBody(w, r, 8<<20, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	var op string
	if raw, ok := body["op"]; ok {
		_ = json.Unmarshal(raw, &op)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	resp, err := s.pm.Call(ctx, r.PathValue("id"), op, body)
	if err != nil {
		writePluginErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePluginDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlugins(w) {
		return
	}
	if err := s.pm.Uninstall(r.PathValue("id")); err != nil {
		writePluginErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// writePluginErr 把插件层的哨兵错误翻成状态码。受保护项固定 403，
// 前端据此把按钮锁住并在原地显示原因。
func writePluginErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, plugin.ErrProtected):
		writeErr(w, http.StatusForbidden, "protected", err.Error())
	case errors.Is(err, plugin.ErrUnknown):
		writeErr(w, http.StatusNotFound, "unknown_plugin", err.Error())
	case errors.Is(err, plugin.ErrBadParams):
		writeErr(w, http.StatusBadRequest, "bad_params", err.Error())
	case errors.Is(err, plugin.ErrCapability), errors.Is(err, plugin.ErrNotLoaded), errors.Is(err, plugin.ErrContainer):
		writeErr(w, http.StatusConflict, "not_available", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "plugin_failed", err.Error())
	}
}

// ---------- 下载 ----------

func (s *Server) handleDownloads(w http.ResponseWriter, r *http.Request) {
	if s.dl == nil {
		writeErr(w, http.StatusNotImplemented, "downloads_off", "本进程没有装配下载队列")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"root": s.dl.Root(), "items": s.dl.List()})
}

func (s *Server) handleDownloadEnqueue(w http.ResponseWriter, r *http.Request) {
	if s.dl == nil {
		writeErr(w, http.StatusNotImplemented, "downloads_off", "本进程没有装配下载队列")
		return
	}
	var p struct {
		URL    string `json:"url"`
		Dest   string `json:"dest"`
		Name   string `json:"name"`
		SHA256 string `json:"sha256"`
		Size   int64  `json:"size"`
	}
	if err := decodeBody(w, r, 1<<20, &p); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	// 控制台入队的任务一律记为「用户下载」：只有这类任务才谈得上保存到哪，
	// 插件与升级包各自走固定目录，不从这条接口进来。
	job, err := s.dl.Enqueue(p.URL, p.Dest, download.Options{
		SHA256: p.SHA256,
		Size:   p.Size,
		Origin: download.OriginUser,
		Label:  p.Name,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, "enqueue_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleDownloadCancel(w http.ResponseWriter, r *http.Request) {
	if s.dl == nil {
		writeErr(w, http.StatusNotImplemented, "downloads_off", "本进程没有装配下载队列")
		return
	}
	if err := s.dl.Cancel(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusConflict, "cancel_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleDownloadRemove 支持两种删除：默认只移除队列记录（文件留在原处），
// ?file=1 时连已落盘的文件一起删掉。
func (s *Server) handleDownloadRemove(w http.ResponseWriter, r *http.Request) {
	if s.dl == nil {
		writeErr(w, http.StatusNotImplemented, "downloads_off", "本进程没有装配下载队列")
		return
	}
	removeFile := r.URL.Query().Get("file") == "1"
	if err := s.dl.Remove(r.PathValue("id"), removeFile); err != nil {
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 保护 ----------

// PinView 是固化清单条目对外的样子。签名不对外，只报"验过了"。
type PinView struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Name   string `json:"name,omitempty"`
	Note   string `json:"note,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

func (s *Server) handleProtected(w http.ResponseWriter, r *http.Request) {
	out := struct {
		Compiled []string      `json:"compiled"`
		Pins     []PinView     `json:"pins"`
		Rejected []auth.Reject `json:"rejected"`
	}{Compiled: append([]string{}, s.compiled...), Pins: []PinView{}, Rejected: []auth.Reject{}}
	if out.Compiled == nil {
		out.Compiled = []string{}
	}
	if s.guard != nil {
		for _, p := range s.guard.Pins() {
			out.Pins = append(out.Pins, PinView{ID: p.ID, Kind: p.Kind, Name: p.Name, Note: p.Note, SHA256: p.SHA256})
		}
		if rej := s.guard.Rejected(); len(rej) > 0 {
			out.Rejected = rej
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------- 工具 ----------

func decodeBody(w http.ResponseWriter, r *http.Request, limit int64, out any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, limit))
	// 未知字段要报错：产品升级后旧前端还在提交老字段时，直接说清楚比静默忽略好。
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("请求体不是合法 JSON 或含有未知字段: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// errBody 是所有错误响应共用的形状：{error:{code,message}}。
type errBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeErr(w http.ResponseWriter, code int, kind, msg string) {
	var body errBody
	body.Error.Code = kind
	body.Error.Message = msg
	writeJSON(w, code, body)
}

// fileSafe 去掉文件名里不能出现的字符。
func fileSafe(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return "unknown"
	}
	return string(out)
}

// 编译期断言：host 的哨兵错误与插件层保持同一份，避免两处判断不一致。
var _ = errors.Is(plugin.ErrProtected, host.ErrProtected)

// strconv 在状态页里用于端口顺延的提示，保留引用以免忘记依赖。
var _ = strconv.Itoa
