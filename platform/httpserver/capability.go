package httpserver

import (
	"net/http"

	"unionstudio/platform/host"
	"unionstudio/platform/plugin"
)

// Capability 是 /api/capabilities 的载荷：协议版本 + 真正注册了的方法表。
// 只列已注册的，产品没追加的方法不会出现在这里——能力表要能当文档用。
type Capability struct {
	Protocol int           `json:"protocol"`
	Methods  []host.Method `json:"methods"`
}

func (s *Server) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	out := Capability{Protocol: plugin.HostProtocol, Methods: []host.Method{}}
	if s.hosts != nil {
		out.Methods = s.hosts.Catalog()
	}
	writeJSON(w, http.StatusOK, out)
}