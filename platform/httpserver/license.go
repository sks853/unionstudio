// 插件授权：查状态、填授权码、清授权，以及在调用点上拦截未授权的付费插件。
//
// 拦截点只有三处：反代 /plugin/<id>/、自定义动作 /api/plugins/<id>/op、
// 启停服务 /api/plugins/<id>/service。参数读写与卸载不拦——运维需要能看到
// 插件是什么、也要能删掉它。
package httpserver

import (
	"net/http"
	"strings"

	"unionstudio/platform/license"
	"unionstudio/platform/plugin"
)

// licenseView 是界面要的一条授权状态。
type licenseView struct {
	license.Status
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
}

// requirementOf 从插件信息里取授权要求。
func requirementOf(p plugin.Info) license.Requirement {
	return license.Requirement{Required: p.LicenseRequired, Features: p.LicenseFeatures}
}

// licenseStatus 计算单个插件的授权状态；插件不在列表里时按付费处理，
// 避免出现「删掉插件目录就绕过授权」的漏洞。
func (s *Server) licenseStatus(id string) license.Status {
	if s.licenses == nil {
		return license.Status{ID: id, Kind: license.KindFree, Authorized: true}
	}
	req := license.Requirement{}
	if s.pm != nil {
		for _, p := range s.pm.List() {
			if p.ID == id {
				req = requirementOf(p)
				break
			}
		}
	}
	return s.licenses.Status(id, req)
}

// handleLicenses 列出所有插件的授权状态。GET /api/licenses
func (s *Server) handleLicenses(w http.ResponseWriter, r *http.Request) {
	out := make([]licenseView, 0, 8)
	seen := map[string]bool{}
	if s.pm != nil {
		for _, p := range s.pm.List() {
			st := license.Status{ID: p.ID}
			if s.licenses != nil {
				st = s.licenses.Status(p.ID, requirementOf(p))
			} else {
				st = license.Status{ID: p.ID, Kind: license.KindFree, Authorized: true}
			}
			out = append(out, licenseView{Status: st, Name: p.Name, Version: p.Version})
			seen[p.ID] = true
		}
	}
	// 已登记但插件已不在目录里：也列出来，否则运维无法清理这些残留。
	if s.licenses != nil {
		for id := range s.licenses.All() {
			if seen[id] {
				continue
			}
			st := s.licenses.Status(id, license.Requirement{})
			out = append(out, licenseView{Status: st})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":     out,
		"file":      s.licensePath(),
		"enabled":   s.licenses != nil,
	})
}

// handleLicenseSet 填授权码。POST /api/licenses/{id}
func (s *Server) handleLicenseSet(w http.ResponseWriter, r *http.Request) {
	if s.licenses == nil {
		writeErr(w, http.StatusNotImplemented, "license_off", "本次装配没有加载授权模块")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "bad_id", "缺少插件 id")
		return
	}
	var in struct {
		Kind     string   `json:"kind"`
		Key      string   `json:"key"`
		Expires  string   `json:"expires"`
		Holder   string   `json:"holder"`
		Features []string `json:"features"`
		Note     string   `json:"note"`
	}
	if err := decodeBody(w, r, 1<<16, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	it := license.Item{
		Kind:     in.Kind,
		Key:      in.Key,
		Expires:  in.Expires,
		Holder:   in.Holder,
		Features: in.Features,
		Note:     in.Note,
	}
	if err := s.licenses.Set(id, it); err != nil {
		writeErr(w, http.StatusBadRequest, "license_invalid", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.licenseStatus(id)})
}

// handleLicenseClear 清掉登记。DELETE /api/licenses/{id}
func (s *Server) handleLicenseClear(w http.ResponseWriter, r *http.Request) {
	if s.licenses == nil {
		writeErr(w, http.StatusNotImplemented, "license_off", "本次装配没有加载授权模块")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.licenses.Clear(id); err != nil {
		writeErr(w, http.StatusInternalServerError, "license_clear_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.licenseStatus(id)})
}

// requireLicense 在调用点拦截：未授权时写 403 并返回 false。
func (s *Server) requireLicense(w http.ResponseWriter, id string) bool {
	st := s.licenseStatus(id)
	if st.Authorized {
		return true
	}
	writeJSON(w, http.StatusForbidden, map[string]any{
		"error": map[string]any{
			"code":    "license_required",
			"message": "插件 " + id + " 未授权：" + st.Reason,
		},
		"license": st,
	})
	return false
}

func (s *Server) licensePath() string {
	if s.licenses == nil {
		return ""
	}
	return s.licenses.Path()
}