package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func newTestDispatcher() *Dispatcher {
	d := New()
	d.RegisterCore(Core{})
	return d
}

func TestUnknownMethodIsUnsupported(t *testing.T) {
	d := newTestDispatcher()
	r := d.Handle(Call{Method: "no.such", Params: json.RawMessage(`{}`)})
	if r.OK || r.Code != CodeUnsupported {
		t.Fatalf("未知方法应回 UNSUPPORTED，得到 %+v", r)
	}
	if !strings.Contains(r.Message, "no.such") {
		t.Fatalf("原因里应带方法名: %q", r.Message)
	}
}

func TestLogWriteMasksCredentials(t *testing.T) {
	d := newTestDispatcher()
	var got string
	r := d.Handle(Call{
		Method: "log.write",
		Params: json.RawMessage(`{"level":"warn","msg":"连不上","fields":{"api_key":"sk-123456789","host":"a"}}`),
		Fields: []Field{{Key: "api_key", Credential: true}},
		Mask:   func(v string) string { return "***" + v[len(v)-4:] },
		Logf:   func(level, msg string) { got = level + " " + msg },
	})
	if !r.OK {
		t.Fatalf("应成功，得到 %+v", r)
	}
	if strings.Contains(got, "123456789") {
		t.Fatalf("凭据没打码: %q", got)
	}
	// 字段按名排序，输出稳定，便于日志检索。
	if !strings.Contains(got, "api_key=***6789") || !strings.Contains(got, "host=a") {
		t.Fatalf("日志内容不对: %q", got)
	}
}

func TestNotifyRateLimited(t *testing.T) {
	d := newTestDispatcher()
	st := NewState()
	now := time.Now()
	call := func() Reply {
		return d.Handle(Call{
			Method: "notify",
			Params: json.RawMessage(`{"text":"hi"}`),
			State:  st,
			Now:    func() time.Time { return now },
			Logf:   func(string, string) {},
		})
	}
	for i := 0; i < notifyPerMinute; i++ {
		if r := call(); !r.OK {
			t.Fatalf("第 %d 条应成功: %+v", i+1, r)
		}
	}
	r := call()
	if r.OK || r.Code != CodeRateLimited || r.RetryAfter < 1 {
		t.Fatalf("超限应回 RATE_LIMITED 且给出等待秒数，得到 %+v", r)
	}
	// 滑窗过去之后恢复。
	now = now.Add(61 * time.Second)
	if r := call(); !r.OK {
		t.Fatalf("滑窗过后应恢复: %+v", r)
	}
}

func TestSecretGetScopedToDeclaredFields(t *testing.T) {
	d := newTestDispatcher()
	base := Call{
		Fields: []Field{{Key: "token", Credential: true}},
		Values: map[string]string{"token": "abc", "other": "leak"},
	}
	c := base
	c.Method = "secret.get"
	c.Params = json.RawMessage(`{"key":"TOKEN"}`)
	if r := d.Handle(c); !r.OK {
		t.Fatalf("声明过的参数应可取: %+v", r)
	} else if got := r.Result.(map[string]string)["value"]; got != "abc" {
		t.Fatalf("取到的值不对: %q", got)
	}

	c.Params = json.RawMessage(`{"key":"other"}`)
	if r := d.Handle(c); r.OK || r.Code != CodeNotFound {
		t.Fatalf("没声明的参数必须回 NOT_FOUND，得到 %+v", r)
	}

	// config.get 同样只给声明过的键，配置里遗留的别家键不外泄。
	c.Method = "config.get"
	c.Params = nil
	r := d.Handle(c)
	vals := r.Result.(map[string]string)
	if _, ok := vals["other"]; ok || vals["token"] != "abc" {
		t.Fatalf("config.get 泄露了未声明的键: %v", vals)
	}
}

// fakeAdmin 用来验证"受保护项"在宿主这一层的结论。
type fakeAdmin struct {
	err    error
	called bool
}

func (f *fakeAdmin) SetEnabled(string, bool) error { f.called = true; return f.err }
func (f *fakeAdmin) Remove(string) error           { f.called = true; return f.err }

func TestPluginAdminRequiresCapability(t *testing.T) {
	admin := &fakeAdmin{err: fmt.Errorf("%w：平台核心能力", ErrProtected)}
	d := New()
	d.RegisterCore(Core{Plugins: admin})

	r := d.Handle(Call{Method: "plugin.remove", Params: json.RawMessage(`{"id":"core"}`)})
	if r.OK || r.Code != CodeForbidden {
		t.Fatalf("没声明 plugin.admin 应回 FORBIDDEN，得到 %+v", r)
	}
	if admin.called {
		t.Fatal("没有能力时不该真的去动插件")
	}
}

func TestPluginAdminMapsProtected(t *testing.T) {
	admin := &fakeAdmin{err: fmt.Errorf("%w：平台核心能力，不可移除", ErrProtected)}
	d := New()
	d.RegisterCore(Core{Plugins: admin})

	r := d.Handle(Call{
		Method:       "plugin.remove",
		Params:       json.RawMessage(`{"id":"core"}`),
		Capabilities: []string{"Plugin.Admin"}, // 大小写不敏感
	})
	if r.OK || r.Code != CodeProtected {
		t.Fatalf("受保护项应回 PROTECTED，得到 %+v", r)
	}
	if !strings.Contains(r.Message, "不可移除") {
		t.Fatalf("原因要能读到: %q", r.Message)
	}
}

// fakeDownloader 只记录调用，验证参数是不是按插件隔离。
type fakeDownloader struct {
	lastPlugin, lastDest string
	jobs                 []Job
	err                  error
}

func (f *fakeDownloader) Enqueue(pluginID, url, dest, sha string, size int64) (Job, error) {
	f.lastPlugin, f.lastDest = pluginID, dest
	if f.err != nil {
		return Job{}, f.err
	}
	return Job{ID: "j1", URL: url, Dest: dest, SHA256: sha, State: "queued"}, nil
}

func (f *fakeDownloader) Status(pluginID, id string) (Job, bool) {
	for _, j := range f.jobs {
		if j.ID == id {
			return j, true
		}
	}
	return Job{}, false
}

func (f *fakeDownloader) List(pluginID string) []Job { return f.jobs }
func (f *fakeDownloader) Cancel(pluginID, id string) error {
	if _, ok := f.Status(pluginID, id); !ok {
		return errors.New("没有这个下载任务: " + id)
	}
	return nil
}

func TestDownloadEnqueuePassesPluginID(t *testing.T) {
	dl := &fakeDownloader{}
	d := New()
	d.RegisterCore(Core{Download: dl})

	r := d.Handle(Call{
		PluginID: "demo",
		Method:   "download.enqueue",
		Params:   json.RawMessage(`{"url":"http://x/f","dest":"a/b.bin","sha256":"ab","size":12}`),
	})
	if !r.OK {
		t.Fatalf("入队应成功: %+v", r)
	}
	if dl.lastPlugin != "demo" || dl.lastDest != "a/b.bin" {
		t.Fatalf("插件 id 或目标路径没透传: %q %q", dl.lastPlugin, dl.lastDest)
	}

	// 队列不可用时明确回 UNSUPPORTED，而不是假装成功。
	d2 := New()
	d2.RegisterCore(Core{})
	if r := d2.Handle(Call{Method: "download.list"}); r.Code != CodeUnsupported {
		t.Fatalf("没装配下载时应回 UNSUPPORTED，得到 %+v", r)
	}
}

func TestMethodsListed(t *testing.T) {
	d := newTestDispatcher()
	methods := d.Methods()
	want := map[string]bool{"log.write": false, "notify": false, "secret.get": false}
	for _, m := range methods {
		if _, ok := want[m]; ok {
			want[m] = true
		}
	}
	for m, seen := range want {
		if !seen {
			t.Fatalf("内置方法 %s 没注册上", m)
		}
	}
}

// 通知必须同时交给平台：只写进 State 的话，用户关掉页面就再也看不到。
func TestNotifyReachesPlatform(t *testing.T) {
	d := newTestDispatcher()
	var gotLevel, gotText string
	r := d.Handle(Call{
		Method: "notify",
		Params: json.RawMessage(`{"level":"warn","text":"磁盘快满了"}`),
		State:  NewState(),
		Notify: func(level, text string) { gotLevel, gotText = level, text },
	})
	if !r.OK {
		t.Fatalf("发通知应成功: %+v", r)
	}
	if gotLevel != "warn" || gotText != "磁盘快满了" {
		t.Fatalf("平台没收到通知: %q %q", gotLevel, gotText)
	}
	if n := d.Catalog(); len(n) == 0 {
		t.Fatal("能力表不该是空的")
	}
}

// 能力表只列真正注册的方法，并且带中文说明——插件作者要能当文档看。
func TestCatalogDescribesMethods(t *testing.T) {
	d := newTestDispatcher()
	byName := map[string]Method{}
	for _, m := range d.Catalog() {
		byName[m.Name] = m
	}
	n, ok := byName["notify"]
	if !ok {
		t.Fatal("能力表里没有 notify")
	}
	if n.Title == "notify" || n.Summary == "" {
		t.Fatalf("notify 缺说明: %+v", n)
	}
	if _, ok := byName["nope.method"]; ok {
		t.Fatal("没注册的方法不该出现在能力表里")
	}
}

// 插件间调用：清单没放行就拒绝，放行了就真的调过去，调用链超深就停手。
func TestPluginCallNeedsDeclarationAndPassesThrough(t *testing.T) {
	p := &fakePeers{}
	d := New()
	d.RegisterCore(Core{Peers: p})

	// 没声明 calls：一律 FORBIDDEN，且不能调到目标。
	r := d.Handle(Call{PluginID: "a", Method: "plugin.call", Params: json.RawMessage(`{"id":"b","op":"echo"}`)})
	if r.OK || r.Code != CodeForbidden {
		t.Fatalf("未放行应被拒，得到 %+v", r)
	}
	if p.called != "" {
		t.Fatalf("被拒之后不该真的去调: %q", p.called)
	}

	// 声明了 b：调过去，并把对方的结论原样带回。
	r = d.Handle(Call{
		PluginID: "a", Method: "plugin.call",
		Calls:  []string{"b"},
		Params: json.RawMessage(`{"id":"b","op":"echo","args":{"x":"1"}}`),
	})
	if !r.OK {
		t.Fatalf("应成功，得到 %+v", r)
	}
	if p.called != "b/echo" {
		t.Fatalf("没调到目标: %q", p.called)
	}

	// 调自己不行：环的起点就在这里。
	r = d.Handle(Call{PluginID: "a", Method: "plugin.call", Calls: []string{"*"}, Params: json.RawMessage(`{"id":"a","op":"echo"}`)})
	if r.OK || r.Code != CodeBadParams {
		t.Fatalf("调自己应被拒，得到 %+v", r)
	}
}

// 调用链最多 3 层：第 4 层直接拒绝，而不是等它自己绕回来。
func TestPluginCallDepthLimited(t *testing.T) {
	p := &fakePeers{}
	d := New()
	d.RegisterCore(Core{Peers: p})
	ctx := WithDepth(nil, 0)
	for i := 0; i < maxCallDepth; i++ {
		r := d.Handle(Call{
			PluginID: "a", Method: "plugin.call", Calls: []string{"*"},
			Params: json.RawMessage(`{"id":"b","op":"echo"}`), Ctx: ctx,
		})
		if !r.OK {
			t.Fatalf("第 %d 层应放行，得到 %+v", i+1, r)
		}
		ctx = WithDepth(nil, i+1)
	}
	r := d.Handle(Call{
		PluginID: "a", Method: "plugin.call", Calls: []string{"*"},
		Params: json.RawMessage(`{"id":"b","op":"echo"}`), Ctx: ctx,
	})
	if r.OK || r.Code != CodeForbidden {
		t.Fatalf("超过 %d 层应被拒，得到 %+v", maxCallDepth, r)
	}
}

// plugin.list 不列自己：插件发现自己没有意义，还容易写成自调。
func TestPluginListSkipsSelf(t *testing.T) {
	p := &fakePeers{items: []Peer{{ID: "a"}, {ID: "b", Name: "乙"}}, rev: "v1"}
	d := New()
	d.RegisterCore(Core{Peers: p})
	r := d.Handle(Call{PluginID: "a", Method: "plugin.list", Params: json.RawMessage(`{}`)})
	if !r.OK {
		t.Fatalf("应成功，得到 %+v", r)
	}
	items, _ := r.Result.(map[string]any)["items"].([]Peer)
	if rev, _ := r.Result.(map[string]any)["rev"].(string); rev != "v1" {
		t.Fatalf("指纹应原样带回，得到 %q", rev)
	}
	if len(items) != 1 || items[0].ID != "b" {
		t.Fatalf("只该剩下 b，得到 %+v", items)
	}
}

type fakePeers struct {
	items  []Peer
	rev    string
	called string
}

func (f *fakePeers) List() []Peer { return f.items }

func (f *fakePeers) Rev() string { return f.rev }

func (f *fakePeers) Call(ctx context.Context, id, op string, args map[string]json.RawMessage) (any, error) {
	f.called = id + "/" + op
	return map[string]any{"ok": true}, nil
}




