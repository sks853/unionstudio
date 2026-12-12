package auth

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testKeyPair 在测试内临时生成一对密钥，避免把开发私钥写进本包；
// 测试结束即丢弃，不落盘。
func testKeyPair(t *testing.T) (ed25519.PrivateKey, ed25519.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("生成测试密钥失败: %v", err)
	}
	pub := priv.Public().(ed25519.PublicKey)
	if err := SetPublicKeyHex(hex.EncodeToString(pub)); err != nil {
		t.Fatalf("注入测试公钥失败: %v", err)
	}
	return priv, pub
}

// signPin 用测试私钥给条目签名并回填 Sig 字段。
func signPin(t *testing.T, priv ed25519.PrivateKey, p Pin) Pin {
	t.Helper()
	sig, err := Sign(priv, p)
	if err != nil {
		t.Fatalf("签名失败: %v", err)
	}
	p.Sig = sig
	return p
}

// manifestJSON 把条目清单拼成 protect.json 文本。
func manifestJSON(t *testing.T, pins ...Pin) []byte {
	t.Helper()
	body, err := json.Marshal(manifest{Pins: pins})
	if err != nil {
		t.Fatalf("序列化清单失败: %v", err)
	}
	return body
}

func TestSignVerifyRoundTrip(t *testing.T) {
	priv, _ := testKeyPair(t)
	p := Pin{
		ID:     "core-router",
		Kind:   "plugin",
		Name:   "核心路由",
		Note:   "平台核心能力，不可移除",
		SHA256: "abc123",
	}
	p = signPin(t, priv, p)

	if err := Verify(p); err != nil {
		t.Fatalf("签名-验签往返应通过: %v", err)
	}

	s, err := Parse(manifestJSON(t, p))
	if err != nil {
		t.Fatalf("解析清单失败: %v", err)
	}
	if !s.Protected("plugin", "core-router") {
		t.Fatal("签名条目应被判定为受保护")
	}
	if s.Len() != 1 {
		t.Fatalf("Len 应为 1，得到 %d", s.Len())
	}
	if len(s.Rejected()) != 0 {
		t.Fatalf("不应有被拒条目: %+v", s.Rejected())
	}
	if got := s.Reason("plugin", "core-router"); got != "平台核心能力，不可移除" {
		t.Fatalf("Reason 应优先取 Note，得到 %q", got)
	}
}

func TestVerifyRejectsTamper(t *testing.T) {
	priv, _ := testKeyPair(t)
	base := Pin{ID: "svc-a", Kind: "service", Name: "服务A", Note: "勿动", SHA256: "hash-a"}
	base = signPin(t, priv, base)

	cases := []struct {
		name string
		mut  func(*Pin)
	}{
		{"改 id", func(p *Pin) { p.ID = "svc-b" }},
		{"改 sha256", func(p *Pin) { p.SHA256 = "hash-b" }},
		{"改 note", func(p *Pin) { p.Note = "已被替换" }},
		{"改 name", func(p *Pin) { p.Name = "冒名服务" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := base
			tc.mut(&p)
			if err := Verify(p); err == nil {
				t.Fatal("被篡改条目验签应失败")
			}
		})
	}
}

func TestRejectsInvalidKind(t *testing.T) {
	testKeyPair(t)
	p := Pin{ID: "x", Kind: "servicex", Name: "X", Sig: "placeholder"}
	if err := Verify(p); err == nil {
		t.Fatal("kind 非法应被 Verify 拒绝")
	}

	s, err := Parse(manifestJSON(t, p))
	if err != nil {
		t.Fatalf("条目级非法不应让整份清单报错: %v", err)
	}
	if len(s.Rejected()) != 1 {
		t.Fatalf("应有 1 条被拒，得到 %d", len(s.Rejected()))
	}
	if s.Protected("plugin", "x") {
		t.Fatal("非法 kind 条目不应受保护")
	}
}

func TestRejectsInvalidID(t *testing.T) {
	testKeyPair(t)
	for _, id := range []string{"bad id", "bad#id", strings.Repeat("a", 65), ""} {
		p := Pin{ID: id, Kind: "plugin", Sig: "placeholder"}
		if err := Verify(p); err == nil {
			t.Fatalf("id %q 应被拒绝", id)
		}
	}
}

func TestRejectsMissingSig(t *testing.T) {
	testKeyPair(t)
	p := Pin{ID: "no-sig", Kind: "plugin", Name: "未签名"}
	s, err := Parse(manifestJSON(t, p))
	if err != nil {
		t.Fatalf("缺签名条目不应让整份清单报错: %v", err)
	}
	if len(s.Rejected()) != 1 {
		t.Fatalf("应有 1 条被拒，得到 %d", len(s.Rejected()))
	}
	if s.Protected("plugin", "no-sig") {
		t.Fatal("缺签名条目不应受保护")
	}
}

func TestParseBOM(t *testing.T) {
	priv, _ := testKeyPair(t)
	p := signPin(t, priv, Pin{ID: "bom-plugin", Kind: "plugin", Name: "BOM 条目"})
	body := append([]byte{0xEF, 0xBB, 0xBF}, manifestJSON(t, p)...)

	s, err := Parse(body)
	if err != nil {
		t.Fatalf("带 UTF-8 BOM 的清单应能解析: %v", err)
	}
	if !s.Protected("plugin", "bom-plugin") {
		t.Fatal("BOM 清单中的条目应受保护")
	}
}

func TestMergeUnion(t *testing.T) {
	priv, _ := testKeyPair(t)
	signed := signPin(t, priv, Pin{ID: "signed-1", Kind: "plugin", Name: "签名条目", Note: "签名条目备注"})

	a, err := Parse(manifestJSON(t, signed))
	if err != nil {
		t.Fatalf("解析 A 失败: %v", err)
	}
	b := Compiled([]string{"embedded-1", "embedded-2"})

	a.Merge(b)
	if !a.Protected("plugin", "signed-1") {
		t.Fatal("合并后签名条目应仍受保护")
	}
	if !a.Protected("service", "embedded-1") {
		t.Fatal("合并后编译条目应受保护（不区分 kind）")
	}
	if a.Len() != 3 {
		t.Fatalf("合并后 Len 应为 3，得到 %d", a.Len())
	}

	// 同一 id 以已存在者为准：B 里的同名签名条目不得覆盖 A。
	other := Compiled([]string{"signed-1"})
	a.Merge(other)
	if got := a.Reason("plugin", "signed-1"); got != "签名条目备注" {
		t.Fatalf("已存在条目不应被覆盖，Reason=%q", got)
	}
}

func TestNilAndEmptySetSafety(t *testing.T) {
	var nilSet *Set
	// 以下调用都不应 panic。
	_ = nilSet.Protected("plugin", "x")
	_ = nilSet.Reason("plugin", "x")
	_ = nilSet.Pins()
	_ = nilSet.Rejected()
	_ = nilSet.Len()

	empty := Empty()
	if empty.Protected("plugin", "x") {
		t.Fatal("空集不应命中")
	}
	if empty.Reason("plugin", "x") != "" {
		t.Fatal("空集 Reason 应为空串")
	}
	if empty.Len() != 0 || len(empty.Pins()) != 0 || len(empty.Rejected()) != 0 {
		t.Fatal("空集查询应全为空")
	}
}

func TestReasonDefaultWhenNoNote(t *testing.T) {
	priv, _ := testKeyPair(t)
	p := signPin(t, priv, Pin{ID: "plain", Kind: "service", Name: "无备注条目"})
	s, err := Parse(manifestJSON(t, p))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if got := s.Reason("service", "plain"); got != defaultReason {
		t.Fatalf("无 Note 时应给默认中文句，得到 %q", got)
	}
}

func TestParseBadJSON(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("坏 JSON 不应 panic: %v", r)
		}
	}()
	if _, err := Parse([]byte(`{"pins": [`)); err == nil {
		t.Fatal("坏 JSON 应返回错误")
	}
}

func TestCompiledSet(t *testing.T) {
	s := Compiled([]string{"embedded-1", "bad id!", "embedded-2"})
	if !s.Protected("plugin", "embedded-1") || !s.Protected("service", "embedded-2") {
		t.Fatal("编译清单 id 应受保护")
	}
	if s.Protected("plugin", "bad id!") {
		t.Fatal("非法 id 不应进入编译清单")
	}
	if got := s.Reason("plugin", "embedded-1"); got != defaultReason {
		t.Fatalf("编译条目 Reason 应为默认句，得到 %q", got)
	}
	if s.Len() != 2 {
		t.Fatalf("Len 应为 2，得到 %d", s.Len())
	}
}

func TestLoadMissingAndBadFile(t *testing.T) {
	dir := t.TempDir()

	// 文件不存在：返回空集合且 err==nil。
	missing := filepath.Join(dir, "protect.json")
	s, err := Load(missing)
	if err != nil {
		t.Fatalf("清单不存在不应报错: %v", err)
	}
	if s.Len() != 0 {
		t.Fatal("缺失清单应为空集")
	}

	// 坏 JSON：返回错误。
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{oops`), 0o644); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}
	if _, err := Load(bad); err == nil {
		t.Fatal("坏 JSON 清单应返回错误")
	}
}

func TestPinsSorted(t *testing.T) {
	priv, _ := testKeyPair(t)
	p1 := signPin(t, priv, Pin{ID: "b", Kind: "plugin", Name: "B"})
	p2 := signPin(t, priv, Pin{ID: "a", Kind: "plugin", Name: "A"})
	p3 := signPin(t, priv, Pin{ID: "a", Kind: "service", Name: "S"})

	s, err := Parse(manifestJSON(t, p1, p2, p3))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	pins := s.Pins()
	if len(pins) != 3 {
		t.Fatalf("应有 3 条，得到 %d", len(pins))
	}
	// 排序：kind 在前，同 kind 内按 id。
	want := []string{"plugin/a", "plugin/b", "service/a"}
	for i, w := range want {
		if got := pins[i].Kind + "/" + pins[i].ID; got != w {
			t.Fatalf("第 %d 条应为 %s，得到 %s", i, w, got)
		}
	}
}

func TestSetPublicKeyHex(t *testing.T) {
	// 空串回退到内置开发公钥。
	if err := SetPublicKeyHex(""); err != nil {
		t.Fatalf("空串应回退开发公钥: %v", err)
	}
	if PublicKeyHex() != defaultDevPublicKeyHex {
		t.Fatal("回退后应等于内置开发公钥")
	}

	// 非法 hex 报错且不改动现有公钥。
	if err := SetPublicKeyHex("zz"); err == nil {
		t.Fatal("非法 hex 应报错")
	}
	if PublicKeyHex() != defaultDevPublicKeyHex {
		t.Fatal("报错后现有公钥不应被改动")
	}

	// 长度不对的 hex 报错。
	if err := SetPublicKeyHex(hex.EncodeToString([]byte("short"))); err == nil {
		t.Fatal("长度不对的公钥应报错")
	}

	// 合法公钥可注入。
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("生成公钥失败: %v", err)
	}
	if err := SetPublicKeyHex(hex.EncodeToString(pub)); err != nil {
		t.Fatalf("合法公钥应注入成功: %v", err)
	}
}
