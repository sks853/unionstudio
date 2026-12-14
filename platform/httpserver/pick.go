// 本地路径选择器与远端文件上传的服务端部分。
//
// 浏览本机目录的实现在 platform/fspick；这里只做参数解析、体积限制与错误映射。
// 远端（浏览器所在设备）的目录浏览器在浏览器里，服务端只负责接收用户挑中的文件。
package httpserver

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"unionstudio/platform/fspick"
)

// maxUploadFile 是单个上传文件的体积上限。用户从自己机器上挑的文件通常是
// 配置、模型清单或压缩包，给到 2 GiB 足够；再大应该走下载队列而不是这里。
const maxUploadFile = 2 << 30

// handleFS 列目录：GET /api/fs?path=&mode=file|dir|both&ext=zip,7z&hidden=1&limit=
func (s *Server) handleFS(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := fspick.DefaultLimit
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 20000 {
			limit = n
		}
	}
	ext := splitList(q.Get("ext"))
	out, err := fspick.List(q.Get("path"), fspick.Options{
		Mode:     q.Get("mode"),
		Ext:      ext,
		Limit:    limit,
		ShowHide: q.Get("hidden") == "1",
		// 平台的家是配置目录（run/），不是当前用户的主目录：插件包都在这一带，
		// 选择器第一次打开、或点「主目录」时落这里才对。
		Home: s.st.Dir(),
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, "fs_list_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleFSOp 是资源管理器的写操作：POST /api/fs/op
//
// 请求体是 fspick.OpRequest：{op, path, name, to, scope}。scope 是可选范围根，
// 前端传了它，服务端就只允许落在该目录之下——只让界面上的限制生效是不够的，
// 一个手改的请求就能绕过。
func (s *Server) handleFSOp(w http.ResponseWriter, r *http.Request) {
	var req fspick.OpRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "fs_op_bad_body", "请求体不是合法 JSON")
		return
	}
	e, err := fspick.Apply(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "fs_op_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "entry": e})
}

// handleFSUpload 接收用户在「自己这台设备」上挑中的文件：POST /api/fs/upload（multipart）。
// 落盘位置是 <实例目录>/uploads/<年月日-时分秒-随机>/<原文件名>，
// 返回绝对路径，产品与插件可以直接把它当作本地文件使用。
func (s *Server) handleFSUpload(w http.ResponseWriter, r *http.Request) {
	dir := s.uploadDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "upload_dir_failed", err.Error())
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadFile)
	if err := r.ParseMultipartForm(64 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "upload_failed", err.Error())
		return
	}

	saved := make([]map[string]any, 0, 4)
	for _, fhs := range r.MultipartForm.File["files"] {
		name := filepath.Base(fhs.Filename)
		if name == "" || name == "." || name == string(filepath.Separator) {
			continue
		}
		src, err := fhs.Open()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "upload_failed", err.Error())
			return
		}
		dst := filepath.Join(dir, name)
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			src.Close()
			writeErr(w, http.StatusInternalServerError, "upload_failed", err.Error())
			return
		}
		n, err := io.Copy(out, src)
		src.Close()
		out.Close()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "upload_failed", err.Error())
			return
		}
		saved = append(saved, map[string]any{"name": name, "path": dst, "size": n})
	}
	if len(saved) == 0 {
		writeErr(w, http.StatusBadRequest, "upload_empty", "没有收到文件")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dir": dir, "files": saved})
}

// uploadDir 每次上传开一个新目录，避免同名文件互相覆盖。
func (s *Server) uploadDir() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	stamp := time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
	return filepath.Join(s.st.Dir(), "uploads", stamp)
}

// splitList 把逗号/分号分隔的字符串切成切片，空串返回 nil。
func splitList(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	parts := strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ';' || r == ' ' })
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}