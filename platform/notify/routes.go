// 通知中心的 HTTP 接口：列表、已读、删除与清空。
//
// 放在 notify 包里而不是 httpserver 里：谁装配了通知管理器，谁就挂这组路由。
// 与日志接口的区别：日志是可丢弃的流水，通知带着已读状态与业务落点（link），
// 所以这里的写操作都要求客户端给出具体 id，整份清空单独占一个端点。
package notify

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

// 列表默认条数与上限。通知本身只有 200 条上限，这里再挡一次异常的 limit，
// 避免前端传个天文数字来构造大切片。
const (
	defaultLimit = 100
	maxLimit     = 500
)

// view 是 GET /api/notifications 的响应形状。
type view struct {
	Items  []Item `json:"items"`
	Total  int    `json:"total"`
	Unread int    `json:"unread"`
	Error  int    `json:"error"`
	Warn   int    `json:"warn"`
	Limit  int    `json:"limit"`
}

// Mount 把通知接口挂到 mux 上。m 允许为 nil：接口回 501，壳子的铃铛自然没有角标。
func Mount(mux *http.ServeMux, m *Manager) {
	off := func(w http.ResponseWriter) bool {
		if m == nil {
			writeErr(w, http.StatusNotImplemented, "notify_off", "本进程没有装配通知管理器")
			return true
		}
		return false
	}

	// 读取通知列表。unread=1 只看未读，level 按级别筛选；
	// 摘要永远是全量的，顶栏的角标与列表筛选互不影响。
	mux.HandleFunc("GET /api/notifications", func(w http.ResponseWriter, r *http.Request) {
		if off(w) {
			return
		}
		limit := defaultLimit
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				limit = n
			}
		}
		if limit > maxLimit {
			limit = maxLimit
		}
		q := Query{
			Limit:      limit,
			Level:      strings.ToLower(strings.TrimSpace(r.URL.Query().Get("level"))),
			UnreadOnly: r.URL.Query().Get("unread") == "1",
		}
		items, sum := m.List(q)
		writeJSON(w, http.StatusOK, view{
			Items:  items,
			Total:  sum.Total,
			Unread: sum.Unread,
			Error:  sum.Error,
			Warn:   sum.Warn,
			Limit:  limit,
		})
	})

	mux.HandleFunc("POST /api/notifications/read", func(w http.ResponseWriter, r *http.Request) {
		if off(w) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": m.MarkAll()})
	})

	mux.HandleFunc("POST /api/notifications/{id}/read", func(w http.ResponseWriter, r *http.Request) {
		if off(w) {
			return
		}
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			writeErr(w, http.StatusBadRequest, "bad_id", "缺少通知 id")
			return
		}
		if !m.MarkRead(id) {
			writeErr(w, http.StatusNotFound, "not_found", "没有这条通知")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unread": m.Summary().Unread})
	})

	mux.HandleFunc("DELETE /api/notifications/{id}", func(w http.ResponseWriter, r *http.Request) {
		if off(w) {
			return
		}
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			writeErr(w, http.StatusBadRequest, "bad_id", "缺少通知 id")
			return
		}
		if !m.Remove(id) {
			writeErr(w, http.StatusNotFound, "not_found", "没有这条通知")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("POST /api/notifications/clear", func(w http.ResponseWriter, r *http.Request) {
		if off(w) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": m.Clear()})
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