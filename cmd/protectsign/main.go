// protectsign 是平台方维护固化清单的小工具：查看开发密钥、生成正式密钥对、
// 签发固化条目、离线校验清单。本工具只依赖标准库与 platform/auth，不接入宿主业务。
//
// 用法：
//
//	go run ./cmd/protectsign <子命令> [参数]
//
// 子命令：devkey / keygen / sign / verify
package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"unionstudio/platform/auth"
)

// devPrivateKeyHex 是内置开发私钥的 hex。
//
// 【仅供本地开发自测】：发布构建必须用 -ldflags
// "-X unionstudio/platform/auth.publicKeyHex=<正式公钥 hex>" 换成正式公钥，
// 严禁把该私钥带进正式产物。对应公钥已写在 platform/auth 包内。
const devPrivateKeyHex = "bea7dd81c686c183d71f425468442ab877d8b35f8925d0cd45b99f7cf9f03b0940711b31c603260d1236392e549334d4f4f9a07f129fe7285ae8c631b9af61cb"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "devkey":
		err = runDevkey()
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
	fmt.Fprintln(os.Stderr, "protectsign 固化清单工具：")
	fmt.Fprintln(os.Stderr, "  devkey                  打印内置开发密钥（仅供本地自测）")
	fmt.Fprintln(os.Stderr, "  keygen                  生成一对新的 ed25519 密钥")
	fmt.Fprintln(os.Stderr, "  sign -key <hex> -id <id> -kind plugin|service [-name X] [-note X] [-sha256 X]")
	fmt.Fprintln(os.Stderr, "  verify -file <protect.json> [-pub <hex>]")
}

// runDevkey 打印内置开发公私钥，并明确提醒仅限本地开发。
func runDevkey() error {
	priv, err := decodePrivate(devPrivateKeyHex)
	if err != nil {
		return err
	}
	pub := priv.Public().(ed25519.PublicKey)

	fmt.Println("【警告】本密钥仅供本地开发自测，发布构建必须用 -ldflags 更换正式公钥。")
	fmt.Println("PRIVATE=" + hex.EncodeToString(priv))
	fmt.Println("PUBLIC=" + hex.EncodeToString(pub))
	return nil
}

// runKeygen 生成一对新密钥，打印公私钥 hex 与对应的 ldflags 构建示例。
func runKeygen() error {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return fmt.Errorf("生成密钥失败: %w", err)
	}
	fmt.Println("PRIVATE=" + hex.EncodeToString(priv))
	fmt.Println("PUBLIC=" + hex.EncodeToString(pub))
	fmt.Println()
	fmt.Println("构建正式产物时注入公钥：")
	fmt.Printf("go build -ldflags \"-X unionstudio/platform/auth.publicKeyHex=%s\" ./cmd/unionstudio\n", hex.EncodeToString(pub))
	return nil
}

// runSign 用给定私钥签发一条固化条目，输出可直接粘进 protect.json pins 数组的 JSON。
func runSign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	key := fs.String("key", "", "私钥 hex")
	id := fs.String("id", "", "条目 id（字母数字下划线连字符，1..64）")
	kind := fs.String("kind", "", "plugin 或 service")
	name := fs.String("name", "", "展示名称（可选）")
	note := fs.String("note", "", "给运维的一句话说明（可选）")
	sha := fs.String("sha256", "", "条目包指纹（可选）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if strings.TrimSpace(*key) == "" {
		return fmt.Errorf("-key 不能为空")
	}
	if *kind != "plugin" && *kind != "service" {
		return fmt.Errorf("-kind 只能是 plugin 或 service")
	}
	if strings.TrimSpace(*id) == "" {
		return fmt.Errorf("-id 不能为空")
	}

	priv, err := decodePrivate(*key)
	if err != nil {
		return err
	}

	pin := auth.Pin{
		ID:     *id,
		Kind:   *kind,
		Name:   *name,
		Note:   *note,
		SHA256: *sha,
	}
	sig, err := auth.Sign(priv, pin)
	if err != nil {
		return err
	}
	pin.Sig = sig

	out, err := json.MarshalIndent(pin, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化条目失败: %w", err)
	}
	fmt.Println(string(out))
	return nil
}

// runVerify 逐条校验清单：运行期公钥逻辑与平台一致，可用 -pub 临时覆盖。
// 存在失败条目时退出码为 1。
func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	file := fs.String("file", "", "protect.json 路径")
	pubHex := fs.String("pub", "", "临时覆盖验签公钥 hex（可选）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if strings.TrimSpace(*file) == "" {
		return fmt.Errorf("-file 不能为空")
	}
	if *pubHex != "" {
		if err := auth.SetPublicKeyHex(*pubHex); err != nil {
			return err
		}
	}

	set, err := auth.Load(*file)
	if err != nil {
		return err
	}

	failed := false
	for _, p := range set.Pins() {
		label := p.Kind + "/" + p.ID
		if p.Name != "" {
			label += "（" + p.Name + "）"
		}
		fmt.Printf("OK    %s\n", label)
	}
	for _, r := range set.Rejected() {
		failed = true
		fmt.Printf("FAIL  %s  %s\n", r.ID, r.Reason)
	}

	if failed {
		return fmt.Errorf("清单存在 %d 条校验失败条目", len(set.Rejected()))
	}
	fmt.Println("全部条目校验通过。")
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
