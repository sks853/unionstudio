// 通知中心的管理接口：列表、已读、删除与清空。
//
// 与日志接口的区别：日志是可丢弃的流水，通知带着已读状态与业务落点（link），
// 所以这里的写操作都要求客户端给出具体 id，整份清空单独占一个端点。
package httpserver

import (
	"net/http"
	"strconv"
	"strings"

	"unionstudio/platform/notify"
)

// notifyLimit 是列表默认条数与上限。通知本身只有 200 条上限，这里再挡一次
// 异常的 limit，避免前端传个天文数字来构造大切片。
const (
	defaultNotifyLimit = 100
	maxNotifyLimit     = 500
)

// notifyView 是 GET /api/notifications 的响应形状。
type notifyView struct {
	Items  []notify.Item `json:"items"`
	Total  int           `json:"total"`
	Unread int           `json:"unread"`
	Error  int           `json:"error"`
	Warn   int           `json:"warn"`
	Limit  int           `json:"limit"`
}

// handleNotifications 读取通知列表。unread=1 只看未读，level 按级别筛选；
// 摘要永远是全量的，顶栏的角标与列表筛选互不影响。
func (s *Server) handleNotifications(w http.ResponseWriter, r *http.Request) {
	if s.notes == nil {
		writeErr(w, http.StatusNotImplemented, "notify_off", "本进程没有装配通知管理器")
		return
	}

	limit := defaultNotifyLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > maxNotifyLimit {
		limit = maxNotifyLimit
	}

	q := notify.Query{
		Limit:      limit,
		Level:      strings.ToLower(strings.TrimSpace(r.URL.Query().Get("level"))),
		UnreadOnly: r.URL.Query().Get("unread") == "1",
	}
	items, sum := s.notes.List(q)
	writeJSON(w, http.StatusOK, notifyView{
		Items:  items,
		Total:  sum.Total,
		Unread: sum.Unread,
		Error:  sum.Error,
		Warn:   sum.Warn,
		Limit:  limit,
	})
}

// handleNotificationRead 把一条通知标记为已读。
func (s *Server) handleNotificationRead(w http.ResponseWriter, r *http.Request) {
	if s.notes == nil {
		writeErr(w, http.StatusNotImplemented, "notify_off", "本进程没有装配通知管理器")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "bad_id", "缺少通知 id")
		return
	}
	if !s.notes.MarkRead(id) {
		writeErr(w, http.StatusNotFound, "not_found", "没有这条通知")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unread": s.notes.Summary().Unread})
}

// handleNotificationsReadAll 把全部通知标记为已读。
func (s *Server) handleNotificationsReadAll(w http.ResponseWriter, r *http.Request) {
	if s.notes == nil {
		writeErr(w, http.StatusNotImplemented, "notify_off", "本进程没有装配通知管理器")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": s.notes.MarkAll()})
}

// handleNotificationRemove 删除一条通知。
func (s *Server) handleNotificationRemove(w http.ResponseWriter, r *http.Request) {
	if s.notes == nil {
		writeErr(w, http.StatusNotImplemented, "notify_off", "本进程没有装配通知管理器")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "bad_id", "缺少通知 id")
		return
	}
	if !s.notes.Remove(id) {
		writeErr(w, http.StatusNotFound, "not_found", "没有这条通知")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleNotificationsClear 清空全部通知。
func (s *Server) handleNotificationsClear(w http.ResponseWriter, r *http.Request) {
	if s.notes == nil {
		writeErr(w, http.StatusNotImplemented, "notify_off", "本进程没有装配通知管理器")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": s.notes.Clear()})
}
