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
)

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
	var err error
	switch strings.ToLower(strings.TrimSpace(body.Action)) {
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
	port := s.pluginHTTPPort(id)
	if port == 0 {
		writeErr(w, http.StatusBadGateway, "plugin_down",
			"插件 "+id+" 没有在运行或没有 http 端口：先在插件页启动它")
		return
	}
	s.proxies.get(port, "/plugin/"+id).ServeHTTP(w, r)
}

// handleExternalProxy 在对外监听上按插件声明的 mounts 转发。
// 返回 false 表示这条路径不属于任何插件，由调用方给默认响应。
func (s *Server) handleExternalProxy(w http.ResponseWriter, r *http.Request) bool {
	if s.pm == nil {
		return false
	}
	for _, it := range s.pm.List() {
		if it.Service == nil || len(it.Mounts) == 0 {
			continue
		}
		for _, mt := range it.Mounts {
			if !mt.Public {
				continue
			}
			if r.URL.Path != mt.Path && !strings.HasPrefix(r.URL.Path, mt.Path+"/") {
				continue
			}
			port := it.Service.Ports[mt.Port]
			if port == 0 {
				writeErr(w, http.StatusBadGateway, "plugin_down",
					"插件 "+it.ID+" 的端口 "+mt.Port+" 没有在监听")
				return true
			}
			s.proxies.get(port, "").ServeHTTP(w, r)
			return true
		}
	}
	return false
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
