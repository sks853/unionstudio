// 一个最小常驻插件：平台分配端口 → 插件监听 → 平台反代到 /plugin/<id>/。
//
// 它同时演示长驻插件要做的三件事：从 US_PORT_<NAME> 读端口（不自选）、
// 通过 sdk.ServeService 常驻并自动上报心跳、describe 报出能力清单。
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/sdk"
)

func main() {
	port := os.Getenv(plugin.PortEnv("http"))
	if port == "" {
		fmt.Fprintln(os.Stderr, "未注入端口 "+plugin.PortEnv("http")+"：插件只能由平台启动")
		os.Exit(1)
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
	srv := &http.Server{Handler: mux}
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "监听失败: "+err.Error())
		os.Exit(1)
	}
	go func() { _ = srv.Serve(ln) }()

	sdk.ServeService(func(req plugin.Request, host *sdk.Host) plugin.Response {
		switch req.Op {
		case "describe":
			return plugin.Response{OK: true, Name: "回声服务", Version: "1.0.0",
				Capabilities: []string{"echo", "stats"}}
		case "echo":
			sdk.ConnOpened()
			defer sdk.ConnClosed()
			return plugin.Response{OK: true, Data: []byte(`{"echo":true}`)}
		case "stats":
			return plugin.Response{OK: true, Data: []byte(fmt.Sprintf(
				`{"uptime_sec":%d,"port":%s}`, int(time.Since(started).Seconds()), port))}
		}
		return plugin.Response{OK: false, Error: "不支持的操作: " + req.Op}
	})
}

var started = time.Now()
