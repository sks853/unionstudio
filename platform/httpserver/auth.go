// 控制台登录验证的接口：读写开关、登录、登出、当前会话。
//
// 这里刻意把「账号配置」与「整份配置」分开：/api/config 是全量覆盖写法，
// 若把密码哈希混进去，任何一次设置页保存都可能把凭据冲掉或泄漏。
package httpserver

import (
	"net/http"
	"strings"
	"time"

	"unionstudio/platform/config"
	"unionstudio/platform/session"
)

// authView 是给界面的账号视图，永远不含哈希与盐。
type authView struct {
	Enabled    bool   `json:"enabled"`
	User       string `json:"user"`
	HasPass    bool   `json:"has_password"`
	SessionTTL int    `json:"session_ttl_sec"`
}

func (s *Server) authView() authView {
	c := s.st.Snapshot().Auth
	return authView{
		Enabled:    c.Enabled,
		User:       c.User,
		HasPass:    c.PassHash != "" && c.Salt != "",
		SessionTTL: c.SessionTTL,
	}
}

// handleAuth 读账号配置。
func (s *Server) handleAuth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.authView())
}

// handleAuthSave 保存账号配置。password 留空表示「不改密码」。
func (s *Server) handleAuthSave(w http.ResponseWriter, r *http.Request) {
	if s.sessions == nil {
		writeErr(w, http.StatusNotImplemented, "auth_unsupported", "本次装配没有登录模块")
		return
	}
	var in struct {
		Enabled    bool   `json:"enabled"`
		User       string `json:"user"`
		Password   string `json:"password"`
		SessionTTL int    `json:"session_ttl_sec"`
	}
	if err := decodeBody(w, r, maxConfigBody, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}

	cfg := *s.st.Snapshot()
	cfg.Auth.Enabled = in.Enabled
	if u := strings.TrimSpace(in.User); u != "" {
		cfg.Auth.User = u
	}
	if in.SessionTTL > 0 {
		cfg.Auth.SessionTTL = in.SessionTTL
	}
	if pw := in.Password; pw != "" {
		if len(pw) < 6 {
			writeErr(w, http.StatusBadRequest, "weak_password", "密码至少 6 位")
			return
		}
		salt, err := session.NewSalt()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "salt_failed", err.Error())
			return
		}
		cfg.Auth.Salt = salt
		cfg.Auth.PassHash = session.HashPassword(pw, salt)
	}
	if err := s.st.Replace(&cfg); err != nil {
		writeErr(w, http.StatusBadRequest, "config_invalid", err.Error())
		return
	}
	s.applyAuth(cfg.Auth)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auth": s.authView()})
}

// handleLogin 校验用户名密码并下发会话。
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.sessions == nil || !s.sessions.Enabled() {
		// 未启用登录时也接受请求，直接告诉调用方「不需要登录」，
		// 免得前端在关闭状态下还要判断 404。
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "enabled": false})
		return
	}
	var in struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if err := decodeBody(w, r, 1<<16, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if !s.sessions.Verify(in.User, in.Password) {
		// 不区分「用户名不存在」与「密码错」：这类工具没有防枚举的必要，
		// 但统一话术能少一条可被试探的信息。
		writeErr(w, http.StatusUnauthorized, "bad_credentials", "用户名或密码不正确")
		return
	}
	token, exp := s.sessions.Issue(strings.TrimSpace(in.User))
	s.sessions.SetCookie(w, token, exp)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": strings.TrimSpace(in.User), "expires": exp})
}

// handleLogout 清掉会话。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.sessions != nil {
		s.sessions.ClearCookie(w)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleMe 返回当前会话。未登录时 200 + authed=false，
// 让前端能区分「没登录」与「服务不可用」。
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"enabled": false, "authed": false, "user": ""}
	if s.sessions == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	out["enabled"] = s.sessions.Enabled()
	if u, ok := s.sessions.FromRequest(r); ok {
		out["authed"] = true
		out["user"] = u
	}
	writeJSON(w, http.StatusOK, out)
}

// loginPage 提供登录页；未启用登录时直接跳回首页。
func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if s.sessions == nil || !s.sessions.Enabled() {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if _, ok := s.sessions.FromRequest(r); ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(session.LoginPage(s.info.Name))
}

// applyAuth 把配置推给会话模块；会话有效期按秒落盘，这里换成 Duration。
func (s *Server) applyAuth(c config.AuthConfig) {
	if s.sessions == nil {
		return
	}
	ttl := time.Duration(c.SessionTTL) * time.Second
	if ttl <= 0 {
		ttl = config.DefaultSessionTTL
	}
	s.sessions.Configure(c.Enabled, c.User, c.PassHash, c.Salt, ttl)
}