package plugin

import "unionstudio/platform/host"

// HostHandler 是一行宿主帧的处理器。Runner 只依赖这个窄接口，
// 具体实现由管理器给出（转发给 platform/host 的分发器）。
// 抽成接口是为了让 runner 的测试能塞一个假宿主，而不必起整个平台。
type HostHandler interface {
	Handle(HostFrame) HostReply
}

// hostFunc 把函数适配成 HostHandler。
type hostFunc func(HostFrame) HostReply

func (f hostFunc) Handle(frame HostFrame) HostReply { return f(frame) }

// compile-time 断言：分发器链路始终能装满这个接口。
var _ HostHandler = hostFunc(nil)

// 让 host 包的分发器与插件包的错误码表保持一致，
// 少一处硬编码就少一次两边对不上的机会。
const (
	codeUnsupported = host.CodeUnsupported
	codeBadParams   = host.CodeBadParams
	codeInternal    = host.CodeInternal
)
