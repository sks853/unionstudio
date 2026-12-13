// 平台运行日志的查看与清空接口：读取内存环形缓冲或日志文件尾部，供设置页
// 的日志查看器使用。这里只读平台自身日志，不做业务请求级审计。
package httpserver

import (
	"net/http"
	"os"
	"strconv"
	"strings"

	"unionstudio/platform/logx"
)

// 日志查看器的条数边界：默认 200 条，单次最多回 2000 条，避免一次把界面
// 与内存都压垮。
const (
	defaultLogLimit = 200
	maxLogLimit     = 2000
)

// logsView 是 GET /api/logs 的响应形状，字段名与前端、契约固定对齐，不要随意改。
type logsView struct {
	Enabled   bool            `json:"enabled"`
	Dir       string          `json:"dir"`
	Level     string          `json:"level"`
	MaxSizeMB int             `json:"max_size_mb"`
	KeepDays  int             `json:"keep_days"`
	Ring      int             `json:"ring"`
	Source    string          `json:"source"`
	File      string          `json:"file"`
	Truncated bool            `json:"truncated"`
	Comps     []string        `json:"comps"`
	Files     []logx.FileInfo `json:"files"`
	Entries   []logx.Entry    `json:"entries"`
}

// handleLogs 读取日志：不带 file 时读内存环形缓冲，带 file 时回读指定日志文件尾部。
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	// 管理器为 nil 表示这次装配没开日志能力：前端按 501 隐藏查看器，而不是当成普通错误。
	if s.logs == nil {
		writeErr(w, http.StatusNotImplemented, "logs_off", "本进程没有装配日志管理器")
		return
	}

	limit := defaultLogLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > maxLogLimit {
		limit = maxLogLimit
	}

	// 级别过滤：空串或非法取值回落当前日志器级别，宁可多记也不要把记录滤空。
	min := s.logs.Level()
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("level"))) {
	case "debug":
		min = logx.Debug
	case "info":
		min = logx.Info
	case "warn", "warning":
		min = logx.Warn
	case "error":
		min = logx.Error
	}
	comp := strings.TrimSpace(r.URL.Query().Get("comp"))

	view := logsView{
		Source:  "ring",
		Comps:   []string{},
		Files:   []logx.FileInfo{},
		Entries: []logx.Entry{},
	}

	if name := strings.TrimSpace(r.URL.Query().Get("file")); name != "" {
		// 防目录穿越：只接受当前目录下、unionstudio- 前缀的已知日志文件名，
		// ../ 与绝对路径一律挡在这一层；名字不合法是请求错误（400），不是读失败。
		if !logx.IsLogFile(name) {
			writeErr(w, http.StatusBadRequest, "bad_file", "非法日志文件名")
			return
		}
		entries, truncated, err := s.logs.ReadFile(name, limit, min)
		if err != nil {
			if os.IsNotExist(err) {
				writeErr(w, http.StatusBadRequest, "bad_file", "日志文件不存在")
			} else {
				writeErr(w, http.StatusInternalServerError, "read_failed", err.Error())
			}
			return
		}
		view.Source = "file"
		view.File = name
		view.Truncated = truncated
		view.Entries = entries
		// file 源拿的是历史文件，内存里出现过的组件名列表对不上，留空给前端。
		view.Comps = []string{}
	} else {
		view.Entries = s.logs.Tail(limit, min, comp)
		view.Comps = s.logs.Comps()
	}

	// files 永远返回：前端下拉要靠它区分内存缓冲与历史文件。
	view.Files = s.logs.Files()
	st := s.logs.Status()
	view.Enabled = st.Enabled
	view.Dir = st.Dir
	view.Level = st.Level
	view.MaxSizeMB = st.MaxSizeMB
	view.KeepDays = st.KeepDays
	view.Ring = st.Ring

	writeJSON(w, http.StatusOK, view)
}

// handleLogsClear 清空内存缓冲并删除日志目录下的日志文件。
func (s *Server) handleLogsClear(w http.ResponseWriter, r *http.Request) {
	if s.logs == nil {
		writeErr(w, http.StatusNotImplemented, "logs_off", "本进程没有装配日志管理器")
		return
	}
	removed, err := s.logs.Clear()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "clear_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}
