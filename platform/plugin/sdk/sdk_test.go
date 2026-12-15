package sdk

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"unionstudio/platform/plugin"
)

// runServe 用预设输入跑一遍 ServeIO，返回退出码与 stdout 的每一行。
func runServe(t *testing.T, input string, h Handler, mode string) (int, []string) {
	t.Helper()
	var out bytes.Buffer
	code := ServeIO(strings.NewReader(input), &out, h, mode)
	lines := []string{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return code, lines
}

func TestServeRejectsBadCookie(t *testing.T) {
	t.Setenv(plugin.EnvMagicCookie, "someone-else")
	code, lines := runServe(t, "", nil, plugin.KindOneshot)
	if code != plugin.ExitBadCookie {
		t.Fatalf("cookie 不对时退出码应为 %d，得到 %d", plugin.ExitBadCookie, code)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "bad magic cookie") {
		t.Fatalf("应输出拒绝帧，得到 %v", lines)
	}
}

func TestServeHandshakeThenRequest(t *testing.T) {
	t.Setenv(plugin.EnvMagicCookie, plugin.MagicCookie)

	h := func(req plugin.Request, host *Host) plugin.Response {
		return plugin.Response{OK: true, Name: "sdk", Data: json.RawMessage(`{"op":"` + req.Op + `"}`)}
	}
	code, lines := runServe(t, `{"v":1,"op":"describe"}`+"\n", h, plugin.KindOneshot)
	if code != 0 {
		t.Fatalf("正常退出码应为 0，得到 %d", code)
	}
	if len(lines) != 2 {
		t.Fatalf("应有一行握手 + 一行响应，得到 %v", lines)
	}
	var hs plugin.Handshake
	if err := json.Unmarshal([]byte(lines[0]), &hs); err != nil {
		t.Fatalf("握手行不是合法 JSON: %v", err)
	}
	want := plugin.Handshake{CoreProtocolVersion: 1, ProtocolVersion: 1, Network: "stdio", Protocol: "json-frames", Mode: plugin.KindOneshot}
	if hs != want {
		t.Fatalf("握手行字段不对: %+v", hs)
	}
	var resp plugin.Response
	if err := json.Unmarshal([]byte(lines[1]), &resp); err != nil {
		t.Fatalf("响应帧不是合法 JSON: %v", err)
	}
	if !resp.OK || resp.Name != "sdk" {
		t.Fatalf("响应内容不对: %+v", resp)
	}
}

// 握手行必须是第一行，字段顺序不重要但不能多打别的。
func TestServeHandshakeIsFirstLine(t *testing.T) {
	t.Setenv(plugin.EnvMagicCookie, plugin.MagicCookie)
	_, lines := runServe(t, "", nil, plugin.KindOneshot)
	if len(lines) == 0 {
		t.Fatal("没有输出握手行")
	}
	if !strings.HasPrefix(lines[0], "{") || !strings.Contains(lines[0], "CoreProtocolVersion") {
		t.Fatalf("第一行应是握手 JSON，得到 %q", lines[0])
	}
}

// 常驻形态的回复投递：内部读循环把宿主回复交给等待 channel，Host.Call 不再自己读 stdin。
// 注意：ServeIO(service) 目前在 rdr 赋值上存在竞态（见汇报清单），这里直接
// 验证投递链路本身；常驻握手形态由 supervisor 测试里的假进程端到端覆盖。
func TestHostServiceReplyDelivered(t *testing.T) {
	h := &Host{
		waiters: map[string]chan plugin.HostReply{},
		done:    make(chan struct{}),
		service: true,
	}
	ch := make(chan plugin.HostReply, 1)
	h.waiters["h1"] = ch

	line := []byte(`{"v":1,"id":"h1","ok":true,"result":{"value":"x"}}`)
	if !h.deliverReply(line) {
		t.Fatal("应识别为宿主回复并投递")
	}
	select {
	case rep := <-ch:
		if !rep.OK {
			t.Fatalf("回复应为成功: %+v", rep)
		}
	default:
		t.Fatal("回复应投递给等待方")
	}
}

// 插件回调宿主：handler 内的 Host.Call 要能和宿主的回复对上。
func TestHostCallRoundTrip(t *testing.T) {
	t.Setenv(plugin.EnvMagicCookie, plugin.MagicCookie)

	h := func(req plugin.Request, host *Host) plugin.Response {
		raw, err := host.Secret("token")
		if err != nil {
			return plugin.Response{OK: false, Error: err.Error()}
		}
		return plugin.Response{OK: true, Data: json.RawMessage(`{"token":"` + raw + `"}`)}
	}
	// 输入：一条请求 + 宿主对 secret.get 的回复。
	input := `{"v":1,"op":"echo"}` + "\n" +
		`{"v":1,"id":"h1","ok":true,"result":{"value":"abc"}}` + "\n"
	code, lines := runServe(t, input, h, plugin.KindOneshot)
	if code != 0 {
		t.Fatalf("退出码应为 0，得到 %d", code)
	}
	// 期望顺序：握手行、宿主调用帧、最终响应。
	if len(lines) != 3 {
		t.Fatalf("应有三行，得到 %v", lines)
	}
	var hf plugin.HostFrame
	if err := json.Unmarshal([]byte(lines[1]), &hf); err != nil {
		t.Fatalf("宿主调用帧不是合法 JSON: %v", err)
	}
	if hf.Host != "secret.get" || hf.ID != "h1" {
		t.Fatalf("宿主调用帧不对: %+v", hf)
	}
	if !strings.Contains(lines[2], `"token":"abc"`) {
		t.Fatalf("宿主返回值没带回响应: %s", lines[2])
	}
}

// 宿主报错时 Host.Call 返回带错误码的错误，插件可以把它原样回给平台。
func TestHostCallError(t *testing.T) {
	t.Setenv(plugin.EnvMagicCookie, plugin.MagicCookie)

	h := func(req plugin.Request, host *Host) plugin.Response {
		_, err := host.Call("nope.method", nil)
		if err == nil {
			return plugin.Response{OK: true}
		}
		return plugin.Response{OK: false, Error: err.Error()}
	}
	input := `{"v":1,"op":"echo"}` + "\n" +
		`{"v":1,"id":"h1","ok":false,"error":{"code":"UNSUPPORTED","message":"没有这个方法"}}` + "\n"
	_, lines := runServe(t, input, h, plugin.KindOneshot)
	if len(lines) != 3 || !strings.Contains(lines[2], "UNSUPPORTED") {
		t.Fatalf("错误码要带回响应，得到 %v", lines)
	}
}

// 坏请求帧不该让插件退出：回一条失败响应，继续服务。
func TestServeBadRequestFrame(t *testing.T) {
	t.Setenv(plugin.EnvMagicCookie, plugin.MagicCookie)
	_, lines := runServe(t, "not json\n"+`{"v":1,"op":"describe"}`+"\n", func(req plugin.Request, host *Host) plugin.Response {
		return plugin.Response{OK: true, Name: "after-bad"}
	}, plugin.KindOneshot)
	if len(lines) != 3 {
		t.Fatalf("应握手 + 失败响应 + 正常响应，得到 %v", lines)
	}
	if !strings.Contains(lines[1], "不是合法 JSON") {
		t.Fatalf("坏帧要回可读原因: %s", lines[1])
	}
	if !strings.Contains(lines[2], "after-bad") {
		t.Fatalf("坏帧之后应继续处理: %s", lines[2])
	}
}

// fakePlugin 是最小插件实现：Describe 由 SDK 应答，Start / Stop 记录是否被调用。
type fakePlugin struct {
	Base
	created   bool
	started   bool
	stopped   bool
	destroyed bool
	order     []string
}

func (f *fakePlugin) Describe() plugin.Response {
	return plugin.Response{OK: true, Name: "接口插件", Version: "1.2.3", Capabilities: []string{"echo"}}
}

func (f *fakePlugin) Create(host *Host) error {
	f.created = true
	f.order = append(f.order, "create")
	return nil
}

func (f *fakePlugin) Start(host *Host) error {
	f.started = true
	f.order = append(f.order, "start")
	return nil
}

func (f *fakePlugin) Stop(host *Host) error {
	f.stopped = true
	f.order = append(f.order, "stop")
	return nil
}

func (f *fakePlugin) Destroy(host *Host) error {
	f.destroyed = true
	f.order = append(f.order, "destroy")
	return nil
}

func (f *fakePlugin) Handle(req plugin.Request, host *Host) plugin.Response {
	return plugin.Response{OK: true, Data: req.Args}
}

// 入口归平台：作者只实现五个时态和 Handle，不写 main。
func TestRunEntryOwnsMain(t *testing.T) {
	t.Setenv(plugin.EnvMagicCookie, plugin.MagicCookie)
	p := &fakePlugin{}
	var out bytes.Buffer
	code := serveIO(strings.NewReader(`{"v":1,"op":"describe"}`+"\n"), &out, runtimeOf(p), plugin.KindOneshot)
	if code != 0 {
		t.Fatalf("退出码应为 0，得到 %d", code)
	}
	if !p.created || !p.started || !p.stopped || !p.destroyed {
		t.Fatalf("五个时态应各调用一次: %+v", p)
	}
	if got := strings.Join(p.order, ","); got != "create,start,stop,destroy" {
		t.Fatalf("时态顺序应为 create→start→stop→destroy，实际 %s", got)
	}
	var resp plugin.Response
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &resp); err != nil {
		t.Fatalf("响应帧不合法: %v", err)
	}
	if resp.Name != "接口插件" || resp.Version != "1.2.3" {
		t.Fatalf("describe 应由 SDK 用 Describe() 应答，得到 %+v", resp)
	}
}
