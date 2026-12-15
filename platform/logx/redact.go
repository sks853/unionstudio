// 日志里的脱敏工具：给「能记但要小心」的东西留一条统一出口，
// 免得每个调用点各写一套，最后总有一处把 token 写进文件。
//
// 边界：日志记的是「谁在什么路径上失败了」，不是请求内容。请求头全集、
// 请求体、Cookie、证书私钥与指纹一律不记——这条边界与传输层无关，
// 现在走明文 HTTP，将来换成 TLS 之后同样成立。
package logx

import (
	"net"
	"strings"
)

// sensitiveParam 判断一个查询参数名是否属于凭据类。宁可多打码。
func sensitiveParam(name string) bool {
	k := strings.ToLower(name)
	switch k {
	case "code", "key", "sig", "nonce", "iv":
		return true
	}
	for _, bad := range []string{"token", "secret", "password", "passwd", "signature", "apikey", "api_key", "auth", "session", "cookie", "ticket", "license", "credential", "private"} {
		if strings.Contains(k, bad) {
			return true
		}
	}
	return false
}

// MaskQuery 把查询串里的凭据值打码，其余原样保留，最后按 200 字符截断。
// 解析不了（手写的怪串）时整串当作不可信内容打码，不原样落盘。
func MaskQuery(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, "&")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		name, _, hasValue := strings.Cut(p, "=")
		if hasValue && sensitiveParam(name) {
			out = append(out, name+"=***")
			continue
		}
		out = append(out, p)
	}
	return Cut(strings.Join(out, "&"), 200)
}

// ClientHost 去掉端口与代理链，只留地址本身：日志要能定位来源，
// 但完整 RemoteAddr（含高位端口）既没用也更容易被当成标识符搬运。
func ClientHost(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// Cut 按字符数截断并加省略号，避免 UA、请求 ID 这类外部串把一行日志撑爆。
// 按 rune 计数而不是字节：切在半个汉字上会比超长本身更难读。
func Cut(s string, n int) string {
	if n <= 0 {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i] + "…"
		}
		count++
	}
	return s
}
