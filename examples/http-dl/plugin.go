// http-dl 是一个常驻插件：把 URL 交给平台下载队列，落盘被平台限制在本插件目录内。
//
// 它自己不存任务、不写盘：入队、进度、取消全部走宿主方法 download.*，
// 所以控制台的下载浮层能看到同一批任务（来源标为「插件」）。
// 插件没有自己的 main：入口由 UnionStudioDesigner 生成，这里只写五个时态与 Handle。
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/sdk"
)

//go:embed page.html
var pageHTML string

// hostRef 在 Create 拿到 Host 后存下：HTTP 请求处理要靠它回调宿主。
var hostRef atomic.Pointer[sdk.Host]

// impl 是插件的全部实现；没用到的时态由 sdk.Base 兜底。
type impl struct {
	sdk.Base
	srv *http.Server
}

// Describe 回答平台内置的「说明」请求。
func (im *impl) Describe() plugin.Response {
	return plugin.Response{OK: true, Name: "HTTP 下载", Version: "1.0.0",
		Capabilities: []string{"download"}}
}

// Create 在握手完成后拿到宿主通道：页面请求靠它回调平台。
func (im *impl) Create(host *sdk.Host) error {
	hostRef.Store(host)
	return nil
}

// Start 在平台注入的端口上起监听：端口只能来自平台，插件不能自选。
func (im *impl) Start(host *sdk.Host) error {
	port := os.Getenv(plugin.PortEnv("http"))
	if port == "" {
		return fmt.Errorf("未注入端口 %s：插件只能由平台启动", plugin.PortEnv("http"))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", servePage)
	mux.HandleFunc("GET /api/jobs", listJobs)
	mux.HandleFunc("POST /api/jobs", enqueueJob)
	mux.HandleFunc("POST /api/jobs/{id}/cancel", cancelJob)

	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		return fmt.Errorf("监听失败: %w", err)
	}
	im.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = im.srv.Serve(ln) }()
	return nil
}

// Stop 停止接新请求，给在途请求 3 秒收尾。
func (im *impl) Stop(host *sdk.Host) error {
	if im.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return im.srv.Shutdown(ctx)
}

// Handle 是响应回调。
func (im *impl) Handle(req plugin.Request, host *sdk.Host) plugin.Response {
	switch req.Op {
	case "describe":
		return im.Describe()
	}
	return plugin.Response{OK: false, Error: "不支持的操作: " + req.Op}
}

// host 取宿主通道；平台拉起后 Create 就会存下，页面请求一般不用等。
func host() (*sdk.Host, error) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if h := hostRef.Load(); h != nil {
			return h, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil, fmt.Errorf("宿主通道还没就绪")
}

func servePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, pageHTML)
}

// listJobs 原样转出宿主返回的 {"items":[...]}，页面自己排版。
func listJobs(w http.ResponseWriter, r *http.Request) {
	h, err := host()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	raw, err := h.Call("download.list", nil)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(raw)
}

func enqueueJob(w http.ResponseWriter, r *http.Request) {
	var p struct {
		URL    string `json:"url"`
		Name   string `json:"name"`
		SHA256 string `json:"sha256"`
		Size   int64  `json:"size"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&p); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	rawURL := strings.TrimSpace(p.URL)
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeErr(w, http.StatusBadRequest, "只接受 http / https 的完整地址")
		return
	}
	name, err := fileName(p.Name, u)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h, err := host()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	raw, err := h.Call("download.enqueue", map[string]any{
		"url":    rawURL,
		"dest":   name,
		"sha256": strings.ToLower(strings.TrimSpace(p.SHA256)),
		"size":   p.Size,
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(raw)
}

func cancelJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少任务 id")
		return
	}
	h, err := host()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if _, err := h.Call("download.cancel", map[string]any{"id": id}); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

// fileName 只留文件名：插件落盘路径由平台加沙箱前缀，这里不接受任何目录层级。
func fileName(given string, u *url.URL) (string, error) {
	name := strings.TrimSpace(given)
	if name == "" && u != nil {
		if tail := path.Base(u.Path); tail != "." && tail != "/" {
			name = tail
		}
	}
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(name)
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || name == "/" {
		return "", fmt.Errorf("文件名不能为空：请在地址里带上文件名，或单独填写")
	}
	return name, nil
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	body, _ := json.Marshal(map[string]string{"error": msg})
	_, _ = w.Write(body)
}
