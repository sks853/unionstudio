// 插件握手：形状对齐 hashicorp/go-plugin，传输固定 stdio，版本固定 1。
//
// 这是一套新协议，没有旧版本需要兼容：插件的第一行输出必须是握手 JSON，
// 否则平台直接判定「不是本平台的插件」并拒绝加载，不做任何降级解析。
// 这样平台永远不会把某个插件的普通业务输出误当成握手，反过来也不会
// 把老插件的一次正常响应当成握手行吞掉。
//
// 字段名保持 go-plugin 的 PascalCase 且已冻结（docs/plugin-api.md「握手」节）：
// 以后要换成 go-plugin 的客户端或 gRPC，只换 Network/Protocol 的取值，
// 业务帧与这套环境变量都不用动。
package plugin

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// 握手相关的环境变量名（宿主 → 插件）。这些名字同样冻结。
const (
	// EnvMagicCookie 是防误启动的固定契约值，插件必须校验。
	EnvMagicCookie = "US_MAGIC_COOKIE"
	// EnvTransport 是传输方式，本期只有 stdio。
	EnvTransport = "US_TRANSPORT"
	// EnvInstanceID 是实例标识，只用于插件日志与数据归属，可选。
	EnvInstanceID = "US_INSTANCE_ID"
)

// 握手契约值。
const (
	// MagicCookie 是宿主的固定标识；插件不校验就等于允许被别人随手双击运行。
	MagicCookie = "unionstudio-plugin-v1"
	// TransportStdio 是本期的传输方式。
	TransportStdio = "stdio"
	// ProtocolJSONFrames 是本期的业务帧编码：一行一个 JSON。
	ProtocolJSONFrames = "json-frames"
	// CoreProtocol 是握手与传输层版本，固定 1。
	CoreProtocol = 1
)

// 插件握手被拒时约定的退出码。版本只有一个，没有「无公共版本」这一档。
const (
	// ExitBadCookie 表示 cookie 不匹配（多半是被手动启动了）。
	ExitBadCookie = 3
)

// Handshake 是插件输出的那一行握手 JSON。
//
// Mode 是插件自己申报的形态：oneshot 表示「一次调用一个进程」，
// service 表示「常驻、由平台托管生命周期」。平台会拿它和清单里的 kind 比对，
// 不一致直接拒绝启动——清单说常驻而插件跑完就退，界面只会看到反复重启。
type Handshake struct {
	CoreProtocolVersion int    `json:"CoreProtocolVersion"`
	ProtocolVersion     int    `json:"ProtocolVersion"`
	Network             string `json:"Network"`
	Protocol            string `json:"Protocol"`
	Mode                string `json:"Mode"`
}

// HandshakeError 是插件拒绝握手时输出的那一行。
type HandshakeError struct {
	Error string `json:"Error"`
}

// HandshakeEnv 返回注入给插件进程的握手环境变量。
// instanceID 为空时不注入 US_INSTANCE_ID（它是可选项）。
func HandshakeEnv(instanceID string) []string {
	env := []string{
		EnvMagicCookie + "=" + MagicCookie,
		EnvTransport + "=" + TransportStdio,
	}
	if instanceID != "" {
		env = append(env, EnvInstanceID+"="+instanceID)
	}
	return env
}

// ParseHandshake 解析一行握手输出。
//
// 只认两种行：合法握手（带 CoreProtocolVersion）、拒绝帧（带 Error）。
// 其余一律返回 ok=false——调用方据此报「插件第一行不是握手帧」，
// 这是唯一的分支，不存在「按旧协议继续」这条路。
func ParseHandshake(line []byte) (Handshake, HandshakeError, bool) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(line, &probe); err != nil {
		return Handshake{}, HandshakeError{}, false
	}
	if _, ok := probe["CoreProtocolVersion"]; ok {
		var h Handshake
		if err := json.Unmarshal(line, &h); err != nil {
			return Handshake{}, HandshakeError{}, false
		}
		return h, HandshakeError{}, true
	}
	if _, ok := probe["Error"]; ok {
		var he HandshakeError
		if err := json.Unmarshal(line, &he); err != nil {
			return Handshake{}, HandshakeError{}, false
		}
		return Handshake{}, he, true
	}
	return Handshake{}, HandshakeError{}, false
}

// Validate 校验握手结果在本平台是否可用，错误信息直接进界面的「未加载原因」。
// wantMode 是清单声明的形态；不一致说明这份包与清单对不上，不能放它跑。
func (h Handshake) Validate(wantMode string) error {
	if h.CoreProtocolVersion != CoreProtocol {
		return fmt.Errorf("握手层版本 %d 不受支持（本平台固定 %d）", h.CoreProtocolVersion, CoreProtocol)
	}
	if h.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("协议版本 %d 不受支持（本平台固定 %d）", h.ProtocolVersion, ProtocolVersion)
	}
	if h.Network != TransportStdio {
		return fmt.Errorf("传输方式 %q 不受支持（本平台固定 %s）", h.Network, TransportStdio)
	}
	if h.Protocol != ProtocolJSONFrames {
		return fmt.Errorf("帧格式 %q 不受支持（本平台固定 %s）", h.Protocol, ProtocolJSONFrames)
	}
	switch h.Mode {
	case KindOneshot, KindService:
	default:
		return fmt.Errorf("握手行没有申报形态（Mode 只能是 %s 或 %s），当前 %q", KindOneshot, KindService, h.Mode)
	}
	if wantMode != "" && h.Mode != wantMode {
		return fmt.Errorf("plugin.json 声明 kind=%s，插件申报的形态是 %s，两者必须一致", wantMode, h.Mode)
	}
	return nil
}

// String 给日志与界面用的一行摘要。
func (h Handshake) String() string {
	return fmt.Sprintf("core=%d protocol=%d network=%s frames=%s mode=%s",
		h.CoreProtocolVersion, h.ProtocolVersion, h.Network, h.Protocol, h.Mode)
}

// DescribeReject 把插件的拒绝帧翻成宿主能直接显示的一句话。
func DescribeReject(he HandshakeError, exitCode int) error {
	switch he.Error {
	case "bad magic cookie":
		return fmt.Errorf("插件拒绝握手：cookie 不匹配（%s 未注入或值不对），退出码 %s。"+
			"插件只能由平台启动，不能手动运行", EnvMagicCookie, exitOrUnknown(exitCode))
	default:
		return fmt.Errorf("插件拒绝握手：%s，退出码 %s", he.Error, exitOrUnknown(exitCode))
	}
}

func exitOrUnknown(code int) string {
	if code < 0 {
		return "未知"
	}
	return strconv.Itoa(code)
}
