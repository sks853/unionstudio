package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHSHelperProcess 是握手测试用的插件进程：同一个测试二进制换个环境变量就当插件。
func TestHSHelperProcess(t *testing.T) {
	if os.Getenv("GO_HS_HELPER") != "1" {
		return
	}
	mode := os.Getenv("GO_HS_MODE")
	w := bufio.NewWriter(os.Stdout)
	emit := func(s string) {
		fmt.Fprintln(w, s)
		_ = w.Flush()
	}
	const goods = `{"CoreProtocolVersion":1,"ProtocolVersion":1,"Network":"stdio","Protocol":"json-frames","Mode":"oneshot"}`

	switch mode {
	case "ok":
		// 正常插件：先握手，再读请求，回业务帧。
		emit(goods)
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		var req Request
		_ = json.Unmarshal([]byte(strings.TrimSpace(line)), &req)
		out, _ := json.Marshal(map[string]any{"ok": true, "name": "HS", "data": map[string]string{"op": req.Op}})
		emit(string(out))
	case "burst":
		// 握手行与业务帧一次性写出：宿主不能把紧随其后的帧当成噪声丢掉。
		fmt.Fprintln(w, goods)
		fmt.Fprintln(w, `{"ok":true,"name":"Burst"}`)
		_ = w.Flush()
	case "logline":
		// 首行是普通日志：不再做旧协议兼容，直接拒绝握手。
		emit("starting plugin...")
	case "badcookie":
		emit(`{"Error":"bad magic cookie"}`)
		os.Exit(ExitBadCookie)
	case "silent":
		time.Sleep(5 * time.Second)
	case "badcore":
		emit(`{"CoreProtocolVersion":2,"ProtocolVersion":1,"Network":"stdio","Protocol":"json-frames","Mode":"oneshot"}`)
	case "badprotocol":
		emit(`{"CoreProtocolVersion":1,"ProtocolVersion":2,"Network":"stdio","Protocol":"json-frames","Mode":"oneshot"}`)
	case "badnetwork":
		emit(`{"CoreProtocolVersion":1,"ProtocolVersion":1,"Network":"unix","Protocol":"json-frames","Mode":"oneshot"}`)
	case "badframes":
		emit(`{"CoreProtocolVersion":1,"ProtocolVersion":1,"Network":"stdio","Protocol":"grpc","Mode":"oneshot"}`)
	case "badmode":
		emit(`{"CoreProtocolVersion":1,"ProtocolVersion":1,"Network":"stdio","Protocol":"json-frames","Mode":"weird"}`)
	case "mismatch":
		// 清单声明 oneshot，插件握手申报 service。
		emit(`{"CoreProtocolVersion":1,"ProtocolVersion":1,"Network":"stdio","Protocol":"json-frames","Mode":"service"}`)
	}
	os.Exit(0)
}

// hsRunner 把测试二进制当握手插件入口。
func hsRunner(t *testing.T, mode string) *Runner {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("取测试二进制路径失败: %v", err)
	}
	return &Runner{
		Dir:        filepath.Dir(exe),
		Entry:      filepath.Base(exe),
		Args:       []string{"-test.run=TestHSHelperProcess", "--"},
		Timeout:    20 * time.Second,
		Env:        []string{"GO_HS_HELPER=1", "GO_HS_MODE=" + mode},
		InstanceID: "inst-a",
		Mode:       KindOneshot,
	}
}

// 1. 正常握手：形态与清单一致，业务帧可通。
func TestHandshakeOK(t *testing.T) {
	r := hsRunner(t, "ok")
	if _, ok := os.LookupEnv(EnvMagicCookie); ok {
		t.Skip("环境里已有 cookie，跳过污染检查")
	}
	resp, stderr, err := r.Call(context.Background(), Request{Op: "describe"}, nil)
	if err != nil {
		t.Fatalf("调用失败: %v (stderr=%s)", err, stderr)
	}
	if r.Handshake.ProtocolVersion != ProtocolVersion {
		t.Fatalf("握手协议版本不对: %+v", r.Handshake)
	}
	if r.Handshake.Mode != KindOneshot {
		t.Fatalf("握手申报形态不对: %+v", r.Handshake)
	}
	if !resp.OK || resp.Name != "HS" {
		t.Fatalf("业务帧没通: %+v", resp)
	}
}

// 2. cookie 不对：插件退出码 3，宿主提示要能看懂。
func TestHandshakeBadCookie(t *testing.T) {
	r := hsRunner(t, "badcookie")
	_, _, err := r.Call(context.Background(), Request{Op: "describe"}, nil)
	if err == nil {
		t.Fatal("应握手失败")
	}
	msg := err.Error()
	if !strings.Contains(msg, "cookie 不匹配") {
		t.Fatalf("提示要说明 cookie 问题: %s", msg)
	}
	if !strings.Contains(msg, "退出码 3") {
		t.Fatalf("提示要带退出码 3: %s", msg)
	}
}

// 3. 首行不是握手帧：没有旧协议分支，直接按握手失败拒绝。
func TestHandshakeNotHandshake(t *testing.T) {
	r := hsRunner(t, "logline")
	_, _, err := r.Call(context.Background(), Request{Op: "describe"}, nil)
	if err == nil {
		t.Fatal("应握手失败")
	}
	if !errors.Is(err, ErrHandshake) {
		t.Fatalf("应归类为握手失败，得到 %v", err)
	}
	if !strings.Contains(err.Error(), "第一行不是握手帧") {
		t.Fatalf("提示要说明首行不是握手帧: %s", err.Error())
	}
}

// 4. 3 秒不握手：被杀掉并提示超时，而不是等到 timeout_sec。
func TestHandshakeTimeoutKillsProcess(t *testing.T) {
	r := hsRunner(t, "silent")
	start := time.Now()
	_, _, err := r.Call(context.Background(), Request{Op: "describe"}, nil)
	if err == nil {
		t.Fatal("应超时失败")
	}
	if !strings.Contains(err.Error(), "3 秒内完成握手") {
		t.Fatalf("提示要说明握手超时: %s", err)
	}
	if elapsed := time.Since(start); elapsed > 8*time.Second {
		t.Fatalf("应在 3 秒左右失败，实际 %v", elapsed)
	}
}

// 5. 握手行后面紧跟业务帧：不能因为"跳过首行"把结果丢了。
func TestHandshakeThenFrameNotLost(t *testing.T) {
	r := hsRunner(t, "burst")
	resp, stderr, err := r.Call(context.Background(), Request{Op: "describe"}, nil)
	if err != nil {
		t.Fatalf("调用失败: %v (stderr=%s)", err, stderr)
	}
	if resp.Name != "Burst" {
		t.Fatalf("紧随握手行的业务帧丢了: %+v", resp)
	}
}

// 6. 握手各字段不匹配：各自报出可读原因，而不是笼统的"没有输出"。
func TestHandshakeValidationMismatch(t *testing.T) {
	cases := []struct {
		mode string
		want string
	}{
		{"badcore", "握手层版本 2"},
		{"badprotocol", "协议版本 2"},
		{"badnetwork", "传输方式"},
		{"badframes", "帧格式"},
		{"badmode", "Mode"},
		{"mismatch", "plugin.json 声明"},
	}
	for _, c := range cases {
		r := hsRunner(t, c.mode)
		_, _, err := r.Call(context.Background(), Request{Op: "describe"}, nil)
		if err == nil {
			t.Fatalf("%s：应握手失败", c.mode)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：错误信息应提到 %q，得到 %q", c.mode, c.want, err.Error())
		}
	}
}

// ParseHandshake 只认握手帧与拒绝帧，其余形态一律返回 false。
func TestParseHandshakeShapes(t *testing.T) {
	cases := []struct {
		line string
		ok   bool
	}{
		{`{"CoreProtocolVersion":1,"ProtocolVersion":1,"Network":"stdio","Protocol":"json-frames","Mode":"oneshot"}`, true},
		{`{"Error":"bad magic cookie"}`, true},
		{`this is not json`, false},
		{`[1,2,3]`, false},
		{`{}`, false},
		{`{"CoreProtocolVersion":"x"}`, false},
		{`{"error":"boom"}`, false},
	}
	for _, c := range cases {
		_, _, ok := ParseHandshake([]byte(c.line))
		if ok != c.ok {
			t.Fatalf("%q：ok=%v，期望 %v", c.line, ok, c.ok)
		}
	}
}

func TestHandshakeEnvInjection(t *testing.T) {
	env := HandshakeEnv("inst-1")
	joined := strings.Join(env, "\n")
	for _, want := range []string{
		EnvMagicCookie + "=" + MagicCookie,
		EnvTransport + "=" + TransportStdio,
		EnvInstanceID + "=inst-1",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("环境变量里缺少 %s，实际 %v", want, env)
		}
	}
	// 没有实例标识时不注入这一项，避免出现空值。
	if got := strings.Join(HandshakeEnv(""), "\n"); strings.Contains(got, EnvInstanceID) {
		t.Fatalf("空实例标识不该注入 US_INSTANCE_ID: %v", got)
	}
}
