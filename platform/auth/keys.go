package auth

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// defaultDevPublicKeyHex 是内置开发公钥，对应只出现在 cmd/protectsign 的
// devkey 子命令里的开发私钥。
//
// 仅供本地开发自测：发布构建必须用 -ldflags
// "-X unionstudio/platform/auth.publicKeyHex=<正式公钥 hex>" 换成正式公钥，
// 否则第三方可以用开发私钥自签清单绕过固化保护。
const defaultDevPublicKeyHex = "40711b31c603260d1236392e549334d4f4f9a07f129fe7285ae8c631b9af61cb"

// publicKeyHex 是当前生效公钥的 hex 文本。变量名与路径拼起来即
// unionstudio/platform/auth.publicKeyHex，可供 -ldflags -X 覆盖注入。
// 注入空串时回退到内置开发公钥。
var publicKeyHex = defaultDevPublicKeyHex

// Canonical 生成签名原文：字段顺序固定为 kind/id/name/sha256/note，
// 用 \n 分隔，末尾无换行。顺序不依赖任何 map 遍历，保证签名可复现。
func Canonical(kind, id, name, sha256, note string) string {
	return strings.Join([]string{kind, id, name, sha256, note}, "\n")
}

// Sign 用给定私钥对 Pin 签名，返回 base64 标准编码的签名串。
// 签名覆盖 kind、id、name、sha256、note 全部字段。
func Sign(priv ed25519.PrivateKey, p Pin) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", fmt.Errorf("私钥长度应为 %d 字节，得到 %d", ed25519.PrivateKeySize, len(priv))
	}
	msg := []byte(Canonical(p.Kind, p.ID, p.Name, p.SHA256, p.Note))
	sig := ed25519.Sign(priv, msg)
	return base64.StdEncoding.EncodeToString(sig), nil
}

// Verify 用当前生效公钥校验一条 Pin：先检查结构性字段，再校验签名。
// 任何一项不通过都返回带中文原因的错误。
func Verify(p Pin) error {
	if reason := validatePin(p); reason != "" {
		return fmt.Errorf("%s", reason)
	}

	pub, err := currentPublicKey()
	if err != nil {
		return err
	}

	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(p.Sig))
	if err != nil {
		return fmt.Errorf("签名不是合法 base64: %w", err)
	}

	msg := []byte(Canonical(p.Kind, p.ID, p.Name, p.SHA256, p.Note))
	if !ed25519.Verify(pub, msg, sig) {
		return fmt.Errorf("签名校验失败：条目内容可能被篡改")
	}
	return nil
}

// PublicKeyHex 返回当前生效公钥的 hex 文本。
func PublicKeyHex() string {
	return publicKeyHex
}

// SetPublicKeyHex 切换当前生效公钥。传入空串回退到内置开发公钥；
// 传入非法 hex 或长度不对的公钥返回错误，不改动现有公钥。
// 该函数同时供测试与 -ldflags 注入后的运行期校验使用。
func SetPublicKeyHex(h string) error {
	if h == "" {
		publicKeyHex = defaultDevPublicKeyHex
		return nil
	}
	raw, err := hex.DecodeString(h)
	if err != nil {
		return fmt.Errorf("公钥不是合法 hex: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return fmt.Errorf("公钥长度应为 %d 字节，得到 %d", ed25519.PublicKeySize, len(raw))
	}
	publicKeyHex = h
	return nil
}

// currentPublicKey 解析当前公钥为 ed25519.PublicKey。
func currentPublicKey() (ed25519.PublicKey, error) {
	raw, err := hex.DecodeString(publicKeyHex)
	if err != nil {
		return nil, fmt.Errorf("公钥 hex 非法: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("公钥长度应为 %d 字节，得到 %d", ed25519.PublicKeySize, len(raw))
	}
	return ed25519.PublicKey(raw), nil
}
