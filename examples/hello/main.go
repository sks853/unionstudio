// 最小的产品接入点示例：注册一个页面、一条路由，其余交给平台。
// 用法：go run ./examples/hello -listen 127.0.0.1:8090 -config ./hello.json
package main

import (
	"embed"
	"net/http"

	"unionstudio/platform"
)

//go:embed page.html
var content embed.FS

func main() {
	_ = platform.Run(platform.Options{
		Name: "Hello Product", Version: "0.1.0",
		Pages:   []platform.Page{{ID: "hello", Label: "示例页", Order: 99, Template: "page.html", FS: content}},
		Modules: []platform.Module{mod{}},
	})
}

type mod struct{}

func (mod) Name() string { return "hello" }

func (mod) Routes() []platform.Route {
	return []platform.Route{{Method: "GET", Pattern: "/api/hello", Public: true,
		Handler: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"hello":"world"}`))
		}}}
}
