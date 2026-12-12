// Package platform 是一个产品可以 import 的内核：配置、日志、插件、下载、
// 渲染、通信与固化保护都由它提供，业务由产品以模块与页面的形式接进来。
//
// 它对应 IntelliJ 的 Platform 那一层：CLion 之于 IDEA Platform，UnionStudioNode
// 之于 UnionStudio。平台不认识任何业务名词，产品不认识任何平台内部实现。
package platform

import (
	"unionstudio/platform/app"
	"unionstudio/platform/httpserver"
	"unionstudio/platform/web"
)

// Options 是产品的接入点，字段含义见 app.Options。
type Options = app.Options

// Module 是一个产品模块：注册路由、可选地拉起后台服务。
type Module = httpserver.Module

// Route 是模块注册的一条路由。
type Route = httpserver.Route

// Starter / Closer 是模块可选实现的两个生命周期钩子。
type Starter = httpserver.Starter
type Closer = httpserver.Closer

// Page 是一个可注册的页面。
type Page = web.Page

// Run 装配并运行平台，直到收到信号或管理接口触发退出。
func Run(opts Options) error { return app.Run(opts) }

// New 只装配不运行，供测试与嵌入式场景使用。
func New(opts Options) (*app.App, error) { return app.New(opts) }
