// 内核内建的设置区块：控制台、访问控制、运行日志、下载目录。
//
// 设置页归内核所有，这里只回答「内核有哪些区块、改了往哪写」。产品与插件
// 只能追加自己的区块，不复制这张页，也不另挂保存端点。
package httpserver

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"unionstudio/platform/config"
	"unionstudio/platform/session"
	"unionstudio/platform/web"
)

// initSettings 注册内核内建区块。装配阶段调用一次：注册失败说明接线写错了，
// 直接 panic 比带着半个设置页跑起来更容易发现。
func (s *Server) initSettings() {
	s.settings = web.NewSettings()
	must := func(err error) {
		if err != nil {
			panic("设置区块注册失败: " + err.Error())
		}
	}
	must(s.settings.AddFunc("console", s.consoleSection, s.saveConsole))
	must(s.settings.AddFunc("auth", s.authSection, s.saveAuthSection))
	must(s.settings.AddFunc("log", s.logSection, s.saveLogSection))
	must(s.settings.AddFunc("download", s.downloadSection, s.saveDownloadSection))
}

func (s *Server) consoleSection() web.Section {
	cfg := s.st.Snapshot()
	return web.Section{
		ID:       "console",
		TitleKey: "settings.console_section",
		Column:   0,
		Fields: []web.Field{{
			Key:      "admin_listen",
			LabelKey: "settings.edit_console",
			Kind:     web.KindText,
			Value:    cfg.AdminListen,
		}},
		Actions: []web.Field{
			{LabelKey: "settings.export", URL: "/api/config/export", Method: http.MethodGet, Style: "ghost", Navigate: true},
			{LabelKey: "settings.import", URL: "/api/config/import", Method: http.MethodPost, Style: "ghost", Import: true, ConfirmKey: "settings.import_confirm"},
			{LabelKey: "settings.restart", URL: "/api/restart", Method: http.MethodPost, Style: "ghost"},
			{LabelKey: "settings.stop", URL: "/api/stop", Method: http.MethodPost, Style: "godanger", ConfirmKey: "settings.stop_confirm"},
		},
	}
}

func (s *Server) authSection() web.Section {
	a := s.authView()
	ttl := a.SessionTTL / 60
	if ttl <= 0 {
		ttl = int(config.DefaultSessionTTL.Minutes())
	}
	return web.Section{
		ID:       "auth",
		TitleKey: "settings.access",
		Column:   0,
		Fields: []web.Field{
			{Key: "enabled", LabelKey: "settings.auth.enabled", Kind: web.KindSwitch, Checked: a.Enabled},
			{Key: "user", LabelKey: "settings.auth.user", Kind: web.KindText, Value: a.User, DependsOn: "enabled"},
			{Key: "password", LabelKey: "settings.auth.pass", Kind: web.KindPassword, HasValue: a.HasPass, HintKey: "settings.auth.pass_set", DependsOn: "enabled"},
			{Key: "session_ttl_min", LabelKey: "settings.auth.ttl", Kind: web.KindNumber, Value: fmt.Sprint(ttl), Min: 1, Step: 1, DependsOn: "enabled"},
		},
	}
}

func (s *Server) logSection() web.Section {
	cfg := s.st.Snapshot()
	return web.Section{
		ID:       "log",
		TitleKey: "settings.log_section",
		Column:   1,
		Fields: []web.Field{
			{Key: "enabled", LabelKey: "settings.log.enabled", Kind: web.KindSwitch, Checked: cfg.Log.Enabled},
			{Key: "dir", LabelKey: "settings.log.dir", Kind: web.KindPath, Value: s.absPath(cfg.Log.Dir), DependsOn: "enabled"},
			{Key: "level", LabelKey: "settings.log.level", Kind: web.KindSelect, Value: levelOf(cfg.Log.Level), DependsOn: "enabled", Options: []web.Option{
				{Value: "debug", LabelKey: "settings.log.level_debug"},
				{Value: "info", LabelKey: "settings.log.level_info"},
				{Value: "warn", LabelKey: "settings.log.level_warn"},
				{Value: "error", LabelKey: "settings.log.level_error"},
			}},
			{Key: "max_size_mb", LabelKey: "settings.log.max_size_mb", Kind: web.KindNumber, Value: fmt.Sprint(cfg.Log.MaxSizeMB), Min: 0, Step: 1, HintKey: "settings.log.size_hint", DependsOn: "enabled"},
			{Key: "keep_days", LabelKey: "settings.log.keep_days", Kind: web.KindNumber, Value: fmt.Sprint(cfg.Log.KeepDays), Min: 0, Step: 1, HintKey: "settings.log.days_hint", DependsOn: "enabled"},
		},
		Actions: []web.Field{
			{LabelKey: "logs.open", URL: "/p/logs", Method: http.MethodGet, Style: "ghost", Navigate: true},
		},
	}
}

func (s *Server) downloadSection() web.Section {
	cfg := s.st.Snapshot()
	return web.Section{
		ID:       "download",
		TitleKey: "settings.dl_section",
		Column:   1,
		Fields: []web.Field{
			{Key: "dir", LabelKey: "settings.dl.dir", Kind: web.KindPath, Value: s.absPath(cfg.Download.Dir)},
		},
	}
}

// absPath 把配置里的相对目录解析成实例根下的绝对路径：界面上只显示
// 「文件到底落在哪」，不让人对着一个 downloads 猜。
func (s *Server) absPath(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return s.st.Dir()
	}
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	return filepath.Join(s.st.Dir(), dir)
}

func levelOf(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "debug", "info", "warn", "error":
		return strings.ToLower(strings.TrimSpace(v))
	default:
		return "info"
	}
}

// 每个区块一个写入口：注册表按区块分派，这里只处理本区块的字段。

func (s *Server) saveConsole(changes map[string]any) error {
	cfg := *s.st.Snapshot()
	addr := strings.TrimSpace(web.AsString(changes["admin_listen"]))
	if addr == "" {
		return fmt.Errorf("控制台地址不能为空")
	}
	cfg.AdminListen = addr
	return s.st.Replace(&cfg)
}

func (s *Server) saveLogSection(changes map[string]any) error {
	cfg := *s.st.Snapshot()
	if v, ok := changes["enabled"]; ok {
		cfg.Log.Enabled = web.AsBool(v)
	}
	if v, ok := changes["dir"]; ok {
		dir := strings.TrimSpace(web.AsString(v))
		if dir == "" {
			return fmt.Errorf("日志目录不能为空")
		}
		cfg.Log.Dir = dir
	}
	if v, ok := changes["level"]; ok {
		lv := strings.ToLower(strings.TrimSpace(web.AsString(v)))
		switch lv {
		case "debug", "info", "warn", "error":
			cfg.Log.Level = lv
		default:
			return fmt.Errorf("未知日志级别: %s", lv)
		}
	}
	if v, ok := changes["max_size_mb"]; ok {
		cfg.Log.MaxSizeMB = web.AsInt(v, 0)
	}
	if v, ok := changes["keep_days"]; ok {
		cfg.Log.KeepDays = web.AsInt(v, 0)
	}
	return s.st.Replace(&cfg)
}

func (s *Server) saveDownloadSection(changes map[string]any) error {
	cfg := *s.st.Snapshot()
	dir := strings.TrimSpace(web.AsString(changes["dir"]))
	if dir == "" {
		return fmt.Errorf("下载目录不能为空")
	}
	cfg.Download.Dir = dir
	return s.st.Replace(&cfg)
}

func (s *Server) saveAuthSection(changes map[string]any) error {
	return s.saveAuthChanges(changes)
}

// saveAuthChanges 落实访问控制的写入规则，/api/auth 与设置页共用：
// 密码留空表示不改；设新密码必须 ≥6 位；会话时长按分钟收、按秒存。
func (s *Server) saveAuthChanges(changes map[string]any) error {
	if s.sessions == nil {
		return fmt.Errorf("本次装配没有登录模块")
	}
	cfg := *s.st.Snapshot()
	if v, ok := changes["enabled"]; ok {
		cfg.Auth.Enabled = web.AsBool(v)
	}
	if v, ok := changes["user"]; ok {
		if u := strings.TrimSpace(web.AsString(v)); u != "" {
			cfg.Auth.User = u
		}
	}
	if v, ok := changes["session_ttl_min"]; ok {
		if m := web.AsInt(v, 0); m > 0 {
			cfg.Auth.SessionTTL = m * 60
		}
	}
	if v, ok := changes["password"]; ok {
		if pw := web.AsString(v); pw != "" {
			if len(pw) < 6 {
				return fmt.Errorf("密码至少 6 位")
			}
			salt, err := session.NewSalt()
			if err != nil {
				return err
			}
			cfg.Auth.Salt = salt
			cfg.Auth.PassHash = session.HashPassword(pw, salt)
		}
	}
	if err := s.st.Replace(&cfg); err != nil {
		return err
	}
	s.applyAuth(cfg.Auth)
	return nil
}
