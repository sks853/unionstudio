// 平台运行日志的查看与清空接口。放在 logx 里而不是 httpserver 里：
// 谁装配了日志管理器，谁就挂这两条路由；产品不复制一份实现。
package logx

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// 日志查看器的条数边界：默认 200 条，单次最多回 2000 条，避免一次把界面
// 与内存都压垮。
const (
	defaultLogLimit = 200
	maxLogLimit     = 2000
)

// View 是 GET /api/logs 的响应形状，字段名与前端、契约固定对齐，不要随意改。
type View struct {
	Enabled   bool   `json:"enabled"`
	Dir       string `json:"dir"`
	Level     string `json:"level"`
	MaxSizeMB int    `json:"max_size_mb"`
	KeepDays  int    `json:"keep_days"`
	Ring      int    `json:"ring"`
	Source    string `json:"source"`
	File      string `json:"file"`
	Truncated bool   `json:"truncated"`
	// ErrorsOnly 表示常规日志关闭、只有 error 及以上落盘，界面据此提示。
	ErrorsOnly bool       `json:"errors_only"`
	Comps      []string   `json:"comps"`
	Files      []FileInfo `json:"files"`
	Entries    []Entry    `json:"entries"`
}

// Mount 把日志接口挂到 mux 上：GET /api/logs、POST /api/logs/clear。
// m 允许为 nil：那次装配没开日志能力，接口回 501，前端据此隐藏查看器。
func Mount(mux *http.ServeMux, m *Manager) {
	mux.HandleFunc("GET /api/logs", func(w http.ResponseWriter, r *http.Request) {
		if m == nil {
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
		min := m.Level()
		switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("level"))) {
		case "debug":
			min = Debug
		case "info":
			min = Info
		case "warn", "warning":
			min = Warn
		case "error":
			min = Error
		}
		comp := strings.TrimSpace(r.URL.Query().Get("comp"))

		view := View{
			Source:  "ring",
			Comps:   []string{},
			Files:   []FileInfo{},
			Entries: []Entry{},
		}

		if name := strings.TrimSpace(r.URL.Query().Get("file")); name != "" {
			// 防目录穿越：只接受当前目录下、已知前缀的日志文件名，
			// ../ 与绝对路径一律挡在这一层；名字不合法是请求错误（400），不是读失败。
			if !IsLogFile(name) {
				writeErr(w, http.StatusBadRequest, "bad_file", "非法日志文件名")
				return
			}
			entries, truncated, err := m.ReadFile(name, limit, min)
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
			view.Entries = m.Tail(limit, min, comp)
			view.Comps = m.Comps()
		}

		// files 永远返回：前端下拉要靠它区分内存缓冲与历史文件。
		view.Files = m.Files()
		st := m.Status()
		view.Enabled = st.Enabled
		view.Dir = st.Dir
		view.Level = st.Level
		view.MaxSizeMB = st.MaxSizeMB
		view.KeepDays = st.KeepDays
		view.Ring = st.Ring
		view.ErrorsOnly = st.ErrorsOnly

		writeJSON(w, http.StatusOK, view)
	})

	mux.HandleFunc("POST /api/logs/clear", func(w http.ResponseWriter, r *http.Request) {
		if m == nil {
			writeErr(w, http.StatusNotImplemented, "logs_off", "本进程没有装配日志管理器")
			return
		}
		removed, err := m.Clear()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "clear_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
	})
}

type errBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, kind, msg string) {
	var body errBody
	body.Error.Code = kind
	body.Error.Message = msg
	writeJSON(w, code, body)
}
