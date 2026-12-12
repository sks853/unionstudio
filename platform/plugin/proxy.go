package plugin

// 反代：把平台的一个路径前缀接到插件端口上，或把一段裸 TCP 接到插件端口上。
//
// 为什么反代而不是让插件直接对公网监听：入口统一在平台，日志、鉴权、端口占用
// 诊断都只有一处；插件仍然自己处理协议，平台不做任何 HTTP 解析，
// 转发本身是微秒级开销。

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ProxyHTTP 返回把请求转给 127.0.0.1:port 的处理器。
// strip 非空时先去掉这个前缀（例如 /plugin/foo 转给插件时插件看到的是 /）。
func ProxyHTTP(port int, strip string) http.Handler {
	target := &url.URL{Scheme: "http", Host: hostForPort(port)}
	rp := httputil.NewSingleHostReverseProxy(target)
	// 反代自己的错误要可读：插件没起来时别给用户一个空 502。
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprintf(w, `{"error":{"code":"plugin_unreachable","message":%q}}`,
			"插件端口 "+hostForPort(port)+" 没有响应："+err.Error())
	}
	if strip == "" {
		return rp
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, strip) {
			r2 := r.Clone(r.Context())
			r2.URL.Path = strings.TrimPrefix(r.URL.Path, strip)
			if r2.URL.Path == "" {
				r2.URL.Path = "/"
			}
			if r2.URL.RawPath != "" {
				r2.URL.RawPath = strings.TrimPrefix(r.URL.RawPath, strip)
			}
			r = r2
		}
		rp.ServeHTTP(w, r)
	})
}

// TCPRelay 把 listenAddr 上的裸 TCP 连接逐条接到 target 上，返回关闭函数。
// 用于声明了 protocol=tcp 的端口（例如插件的数据库或自定义协议）。
func TCPRelay(ctx context.Context, listenAddr, target string) (func() error, error) {
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("无法监听 %s: %w", listenAddr, err)
	}
	var wg sync.WaitGroup
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				up, err := net.DialTimeout("tcp", target, 3*time.Second)
				if err != nil {
					return
				}
				defer up.Close()
				pipeBoth(c, up)
			}(conn)
		}
	}()
	return func() error {
		err := ln.Close()
		wg.Wait()
		return err
	}, nil
}

// pipeBoth 双向拷贝，任一方向结束就关掉两边。
func pipeBoth(a, b net.Conn) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(a, b); done <- struct{}{} }()
	go func() { _, _ = io.Copy(b, a); done <- struct{}{} }()
	<-done
	_ = a.Close()
	_ = b.Close()
	<-done
}
