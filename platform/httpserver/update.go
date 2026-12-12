package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

// 检查与入队的请求超时：检查是拉一份清单，下载只是入队，两者都不该长时间占着连接。
const (
	updateCheckTimeout = 30 * time.Second
	updateQueueTimeout = 15 * time.Second
)

// handleUpdate 返回更新链路的当前快照，界面轮询它画进度。
func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.requireUpdate(w) {
		return
	}
	writeJSON(w, http.StatusOK, s.upd.Snapshot())
}

// handleUpdateCheck 拉取更新清单并给出有无新版本、能否降级的结论。
func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if !s.requireUpdate(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), updateCheckTimeout)
	defer cancel()
	st, err := s.upd.Check(ctx)
	if err != nil {
		// 结论仍要回给界面（含 last_error），状态码用 409 表示「源不可用」。
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": map[string]string{"code": "check_failed", "message": err.Error()},
			"state": st,
		})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleUpdateDownload 把安装包交给下载队列，进度走同一个队列。
func (s *Server) handleUpdateDownload(w http.ResponseWriter, r *http.Request) {
	if !s.requireUpdate(w) {
		return
	}
	var body struct {
		Version string `json:"version"`
	}
	if err := decodeOptional(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), updateQueueTimeout)
	defer cancel()
	st, err := s.upd.Download(ctx, body.Version)
	if err != nil {
		writeErr(w, http.StatusConflict, "download_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleUpdateVerify 复验已下载的安装包：大小、sha256 与签名。
func (s *Server) handleUpdateVerify(w http.ResponseWriter, r *http.Request) {
	if !s.requireUpdate(w) {
		return
	}
	var body struct {
		Version string `json:"version"`
	}
	if err := decodeOptional(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	st, err := s.upd.Verify(body.Version)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": map[string]string{"code": "verify_failed", "message": err.Error()},
			"state": st,
		})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleUpdateApply 替换可执行文件并重启；重启后由启动流程确认健康或回滚。
func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	if !s.requireUpdate(w) {
		return
	}
	var body struct {
		Version string `json:"version"`
	}
	if err := decodeOptional(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.upd.Apply(r.Context(), body.Version); err != nil {
		writeErr(w, http.StatusConflict, "apply_failed", err.Error())
		return
	}
	if s.restart == nil {
		writeErr(w, http.StatusConflict, "restart_unavailable",
			"安装包已替换，但本进程没有重启能力，请手动重启以完成更新")
		return
	}
	// 先把响应发出去再重启：客户端要看得到「已开始重启」，而不是一个断连。
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarting": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		s.restart()
	}()
}

// handleUpdateCancel 取消正在进行的安装包下载。
func (s *Server) handleUpdateCancel(w http.ResponseWriter, r *http.Request) {
	if !s.requireUpdate(w) {
		return
	}
	st := s.upd.Snapshot()
	if st.Download == nil || st.Download.JobID == "" {
		writeErr(w, http.StatusConflict, "nothing_to_cancel", "当前没有进行中的安装包下载")
		return
	}
	out, err := s.upd.CancelDownload()
	if err != nil {
		writeErr(w, http.StatusConflict, "cancel_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// requireUpdate 在没装配更新管理器时统一回 409，与其他能力的门禁保持一致。
func (s *Server) requireUpdate(w http.ResponseWriter) bool {
	if s.upd == nil {
		writeErr(w, http.StatusConflict, "not_available", "本进程没有启用更新能力（配置里没有填 update.feed_url）")
		return false
	}
	return true
}

// decodeOptional 解析可选请求体：空体不算错误，未知字段照旧报错。
func decodeOptional(r *http.Request, out any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
