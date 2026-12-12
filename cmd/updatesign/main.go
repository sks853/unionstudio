// updatesign 是平台自身更新包的签名小工具：生成 Ed25519 密钥对、签发安装包
// 指纹、离线校验签名。只依赖标准库与 platform/update，不接入宿主业务。
//
// 用法：
//
//	go run ./cmd/updatesign <子命令> [参数]
//
// 子命令：keygen / sign / verify
package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"strings"

	"unionstudio/platform/update"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "keygen":
		err = runKeygen()
	case "sign":
		err = runSign(os.Args[2:])
	case "verify":
		err = runVerify(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "updatesign 更新包签名工具：")
	fmt.Fprintln(os.Stderr, "  keygen                                  生成一对新的 ed25519 密钥")
	fmt.Fprintln(os.Stderr, "  sign -key <hex> -version 0.9.1 -sha256 <hex> -size <n>")
	fmt.Fprintln(os.Stderr, "  verify -pub <hex> -version 0.9.1 -sha256 <hex> -size <n> -sig <base64>")
}

// runKeygen 生成一对新密钥，打印 PRIVATE/PUBLIC hex。
func runKeygen() error {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return fmt.Errorf("生成密钥失败: %w", err)
	}
	fmt.Println("PRIVATE=" + hex.EncodeToString(priv))
	fmt.Println("PUBLIC=" + hex.EncodeToString(pub))
	return nil
}

// runSign 用给定私钥对安装包指纹签名，输出 base64 标准编码的签名串。
func runSign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	key := fs.String("key", "", "私钥 hex")
	version := fs.String("version", "", "发布版本号")
	sha := fs.String("sha256", "", "安装包指纹 hex")
	size := fs.Int64("size", 0, "安装包字节数")
	if err := fs.Parse(args); err != nil {
		return err
	}

	priv, err := decodePrivate(*key)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*version) == "" {
		return fmt.Errorf("-version 不能为空")
	}

	msg := []byte(update.CanonicalMessage(*version, *sha, *size))
	sig := ed25519.Sign(priv, msg)
	fmt.Println(base64.StdEncoding.EncodeToString(sig))
	return nil
}

// runVerify 用给定公钥校验签名；失败退出码为 1。
func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	pubHex := fs.String("pub", "", "公钥 hex")
	version := fs.String("version", "", "发布版本号")
	sha := fs.String("sha256", "", "安装包指纹 hex")
	size := fs.Int64("size", 0, "安装包字节数")
	sigB64 := fs.String("sig", "", "base64 签名串")
	if err := fs.Parse(args); err != nil {
		return err
	}

	raw, err := hex.DecodeString(strings.TrimSpace(*pubHex))
	if err != nil {
		return fmt.Errorf("公钥不是合法 hex: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return fmt.Errorf("公钥长度应为 %d 字节，得到 %d", ed25519.PublicKeySize, len(raw))
	}
	pub := ed25519.PublicKey(raw)

	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(*sigB64))
	if err != nil {
		return fmt.Errorf("签名不是合法 base64: %w", err)
	}
	msg := []byte(update.CanonicalMessage(*version, *sha, *size))
	if !ed25519.Verify(pub, msg, sig) {
		return fmt.Errorf("签名无效")
	}
	fmt.Println("OK 签名校验通过")
	return nil
}

// decodePrivate 把私钥 hex 解码成 ed25519.PrivateKey，并校验长度。
func decodePrivate(hexKey string) (ed25519.PrivateKey, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(hexKey))
	if err != nil {
		return nil, fmt.Errorf("私钥不是合法 hex: %w", err)
	}
	if len(raw) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("私钥长度应为 %d 字节，得到 %d", ed25519.PrivateKeySize, len(raw))
	}
	return ed25519.PrivateKey(raw), nil
}
