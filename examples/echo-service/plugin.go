// 一个最小常驻插件：平台分配端口 → 插件监听 → 平台反代到 /plugin/<id>/。
//
// 它同时演示常驻插件要做的三件事：从 US_PORT_<NAME> 读端口（不自选）、
// 在 Start 里起监听并在 Stop 里收尾、describe 报出能力清单。
// 插件没有自己的 main：入口由 UnionStudioDesigner 生成，这里只写五个时态与 Handle。
package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/sdk"
)

// impl 是插件的全部实现；没用到的时态由 sdk.Base 兜底。
type impl struct {
	sdk.Base
	srv *http.Server
}

var started = time.Now()

// Describe 回答平台内置的「说明」请求：展示名、版本与能力清单。
func (im *impl) Describe() plugin.Response {
	return plugin.Response{OK: true, Name: "回声服务", Version: "1.0.0",
		Capabilities: []string{"echo", "stats"}}
}

// Start 在平台注入的端口上起监听：端口只能来自平台，插件不能自选。
func (im *impl) Start(host *sdk.Host) error {
	port := os.Getenv(plugin.PortEnv("http"))
	if port == "" {
		return fmt.Errorf("未注入端口 %s：插件只能由平台启动", plugin.PortEnv("http"))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprintf(w, `{"ok":true,"plugin":"echo-service","port":%s}`, port)
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "echo %s %s\n", r.Method, r.URL.Path)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		return fmt.Errorf("监听失败: %w", err)
	}
	im.srv = &http.Server{Handler: mux}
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

// Handle 是响应回调：能力清单要和这里的分支一致。
func (im *impl) Handle(req plugin.Request, host *sdk.Host) plugin.Response {
	switch req.Op {
	case "describe":
		return im.Describe()
	case "echo":
		sdk.ConnOpened()
		defer sdk.ConnClosed()
		return plugin.Response{OK: true, Data: []byte(`{"echo":true}`)}
	case "stats":
		port := os.Getenv(plugin.PortEnv("http"))
		return plugin.Response{OK: true, Data: []byte(fmt.Sprintf(
			`{"uptime_sec":%d,"port":%q}`, int(time.Since(started).Seconds()), port))}
	}
	return plugin.Response{OK: false, Error: "不支持的操作: " + req.Op}
}
