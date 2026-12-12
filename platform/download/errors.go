package download

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
)

// classifyNetError 把底层网络错误归类成可读的中文短语，原始错误串接在后面，
// 便于面板直接展示，也保留排查所需的细节。
func classifyNetError(err error) error {
	if err == nil {
		return nil
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return fmt.Errorf("域名解析失败：%w", err)
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("连接超时：%w", err)
	}
	if os.IsTimeout(err) {
		return fmt.Errorf("连接超时：%w", err)
	}

	msg := err.Error()
	// x509 包的证书错误类型分散（签名不受信、有效期不符、主机名不符等），
	// 按错误串归类更稳，避免漏掉其中某一种。
	if strings.Contains(msg, "x509") ||
		strings.Contains(msg, "certificate") ||
		strings.Contains(msg, "tls:") {
		return fmt.Errorf("TLS/证书错误：%w", err)
	}
	if strings.Contains(msg, "refused") {
		return fmt.Errorf("连接被拒绝：%w", err)
	}

	return fmt.Errorf("网络错误：%w", err)
}
