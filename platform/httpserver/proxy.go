package httpserver

// 反代入口：把控制台的 /plugin/<id>/ 与插件声明的挂载路径（例如 /v1）
// 接到常驻插件的端口上。
//
// 平台不解析业务协议，只做前缀替换与转发；插件没起来时给一条可读的 502，
// 而不是让用户看到空白页。

import (
	"net/http"
	"strings"
	"sync"

	"unionstudio/platform/plugin"
	"unionstudio/platform/web"
)

// HeaderLang 是反代写给插件请求的语言头，值形如 zh / en。
// 它与启动时的 US_LANG 同源，但每个请求都是最新的：插件页面按它选文案。
const HeaderLang = "X-UnionStudio-Lang"

// proxyCache 缓存每个（插件, 端口, 前缀）的处理器：反代对象自带连接池，
// 每次请求重建既慢又会漏掉 keep-alive。
type proxyCache struct {
	mu sync.Mutex
	m  map[string]http.Handler
}

func (c *proxyCache) get(port int, strip string) http.Handler {
	key := strip + "|" + itoa(port)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]http.Handler{}
	}
	if h, ok := c.m[key]; ok {
		return h
	}
	h := plugin.ProxyHTTP(port, strip)
	c.m[key] = h
	return h
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// handlePluginService 控制常驻插件的启停。
func (s *Server) handlePluginService(w http.ResponseWriter, r *http.Request) {
	if s.pm == nil {
		writeErr(w, http.StatusNotImplemented, "plugins_off", "这次装配没有加载插件管理器")
		return
	}
	id := r.PathValue("id")
	var body struct {
		Action string `json:"action"`
	}
	if err := decodeBody(w, r, 1<<20, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	action := strings.ToLower(strings.TrimSpace(body.Action))
	// 启动/重启要先过授权：未授权的付费插件不该被拉起来。
	if action == "start" || action == "restart" {
		if !s.requireLicense(w, id) {
			return
		}
	}
	var err error
	switch action {
	case "start":
		err = s.pm.StartService(id)
	case "stop":
		err = s.pm.StopService(id)
	case "restart":
		err = s.pm.RestartService(id)
	default:
		writeErr(w, http.StatusBadRequest, "bad_action", "action 只能是 start / stop / restart")
		return
	}
	if err != nil {
		writePluginErr(w, err)
		return
	}
	if info, ok := s.pm.Info(id); ok && info.Service != nil {
		writeJSON(w, http.StatusOK, info.Service)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": plugin.ServiceStopped})
}

// handlePluginProxy 是控制台上的 /plugin/<id>/ 入口：转给插件的第一个 http 端口。
func (s *Server) handlePluginProxy(w http.ResponseWriter, r *http.Request) {
	if s.pm == nil {
		writeErr(w, http.StatusNotFound, "plugins_off", "这次装配没有加载插件管理器")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/plugin/")
	id := rest
	if i := strings.Index(rest, "/"); i >= 0 {
		id = rest[:i]
	}
	if id == "" {
		writeErr(w, http.StatusNotFound, "not_found", "缺少插件 id：/plugin/<id>/")
		return
	}
	// 反代是插件对外的实际入口，未授权就不放行。
	if !s.requireLicense(w, id) {
		return
	}
	// 首页那个插件的界面只在壳子里出现，不是能单独打开的站点。地址栏直接
	// 敲 /plugin/<id>/ 属于"绕开壳子自己开一页"，拽回壳内那一页；iframe
	// 拿到的 Sec-Fetch-Dest 是 iframe，照常放行。接口（fetch/XHR）不是
	// document，不受影响。
	if r.Header.Get("Sec-Fetch-Dest") == "document" {
		if pid, ok := landingPlugin(strings.TrimSpace(s.info.Landing)); ok && pid == id {
			if tail := strings.TrimPrefix(rest, id); tail == "" || tail == "/" {
				http.Redirect(w, r, "/p/"+web.PageGateway, http.StatusTemporaryRedirect)
				return
			}
		}
	}
	port := s.pluginHTTPPort(id)
	if port == 0 {
		writeErr(w, http.StatusBadGateway, "plugin_down",
			"插件 "+id+" 没有在运行或没有 http 端口：先在插件页启动它")
		return
	}
	// 反代是插件页面与接口的实际入口：每次请求都带上控制台当前语言，
	// 常驻插件不用重启也能按语言响应。环境变量只是启动时的那一份快照。
	lang := strings.TrimSpace(s.info.Lang)
	if lang == "" && s.st != nil {
		lang = strings.TrimSpace(s.st.Snapshot().Lang)
	}
	if lang == "" {
		lang = web.ResolveLang("", "", r.Header.Get("Accept-Language"), s.renderer.Langs())
	}
	r.Header.Set(HeaderLang, lang)
	s.proxies.get(port, "/plugin/"+id).ServeHTTP(w, r)
}

// pluginHTTPPort 取插件第一个 http 端口的实际值，没有就返回 0。
func (s *Server) pluginHTTPPort(id string) int {
	if s.pm == nil {
		return 0
	}
	info, ok := s.pm.Info(id)
	if !ok || info.Service == nil || info.Service.State != plugin.ServiceRunning {
		return 0
	}
	mf, _ := s.pm.Manifest(id)
	if mf == nil || mf.Service == nil {
		return 0
	}
	for _, p := range mf.Service.Ports {
		if p.Protocol == "" || p.Protocol == "http" {
			if v := info.Service.Ports[p.Name]; v > 0 {
				return v
			}
		}
	}
	return 0
}
