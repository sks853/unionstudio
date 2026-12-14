// Package host 是「插件能向平台要什么」的唯一出入口。
//
// 插件进程与平台之间只有一条通道：stdout 上一行带 host 字段的 JSON。本包
// 负责把这行帧分发给具体实现，并守住三件事——
//
//  1. 白名单：没注册过的方法一律 UNSUPPORTED，不能因为"参数不对"而漏到内部；
//  2. 越权：插件只能读写自己清单里声明过的东西，读不到别家的参数；
//  3. 保护：插件请求停用/移除别的插件时，受保护项必须被挡住并给出可读原因。
//
// 平台内置了 log/notify/progress/config/secret/download 与插件管理这几组方法；
// 产品通过 Dispatcher.Register 追加自己的方法，不需要改平台代码。
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// 错误码是固定集合，插件按码分支；新增码要同时改协议文档与两侧实现。
const (
	CodeUnsupported = "UNSUPPORTED"
	CodeBadParams   = "BAD_PARAMS"
	CodeNotFound    = "NOT_FOUND"
	CodeRateLimited = "RATE_LIMITED"
	CodeForbidden   = "FORBIDDEN"
	CodeProtected   = "PROTECTED"
	CodeInternal    = "INTERNAL"
)

// ErrProtected 是「目标是受保护项」的哨兵错误。
// 插件管理器与配置层都用它表达拒绝原因，这里据此翻成 PROTECTED 码，
// 这样三条路径（改配置、调接口、插件宿主调用）给出的是同一个结论。
var ErrProtected = errors.New("受保护项，不可修改")

// ErrForbidden 是「调用方没有这个权限」的哨兵错误。
var ErrForbidden = errors.New("没有权限")

// 宿主侧的配额与保留量。
const (
	// notifyPerMinute 是 notify 的每分钟上限，超限回 RATE_LIMITED。
	notifyPerMinute = 10
	// notifyKeep 是内存里保留的最近通知条数，供面板展示。
	notifyKeep = 20
)

// Notice 是一条插件通过宿主发出来的通知。
type Notice struct {
	Level string    `json:"level"`
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
}

// Progress 是插件最近一次上报的进度，只做展示，不参与调度。
type Progress struct {
	Phase string    `json:"phase"`
	Done  int64     `json:"done"`
	Total int64     `json:"total"`
	At    time.Time `json:"at"`
}

// State 是跨调用保留的插件状态：通知、进度与限流窗口。
// 一次调用一个进程，但这些状态属于「这个插件」而不是某一次调用。
type State struct {
	mu       sync.Mutex
	notices  []Notice
	progress Progress
	sends    []time.Time
}

// NewState 返回一个空状态，管理器为每个插件持有一个。
func NewState() *State { return &State{} }

// Notices 返回通知的拷贝，最近的在后面。
func (s *State) Notices() []Notice {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Notice(nil), s.notices...)
}

// Progress 返回最近一次进度；没有上报过时 ok 为 false。
func (s *State) Progress() (Progress, bool) {
	if s == nil {
		return Progress{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.progress.At.IsZero() {
		return Progress{}, false
	}
	return s.progress, true
}

// Field 是清单里的一项参数在宿主侧的视图。
// 平台不解释参数的语义，只区分「是不是凭据」——凭据要打码。
type Field struct {
	Key        string
	Credential bool
}

// Call 是一次宿主调用的完整上下文。
type Call struct {
	PluginID     string
	Method       string
	FrameID      string
	Params       json.RawMessage
	Fields       []Field
	Values       map[string]string
	Capabilities []string
	// Calls 是清单里声明的「可以调哪些插件」，`*` 表示不限。
	Calls []string
	// Ctx 是发起这次调用的上下文。插件间调用靠它把「调用链」传下去，
	// 从而挡住 A→B→A 这样的环；为空时按 Background 处理。
	Ctx   context.Context
	State *State
	Now   func() time.Time
	// Mask 给凭据打码，由插件包提供，避免两处各写一份规则。
	Mask func(string) string
	Logf func(level, msg string)
	// Notify 把插件发出的通知交给平台：进了通知中心才会落盘、进铃铛、
	// 弹右下角提示；只存在 State 里的话，用户关掉页面就再也看不到。
	Notify func(level, text string)
}

func (c Call) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c Call) state() *State {
	if c.State != nil {
		return c.State
	}
	return &State{}
}

// HasCapability 判断调用方插件是否声明了某个能力。
func (c Call) HasCapability(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, v := range c.Capabilities {
		if strings.ToLower(strings.TrimSpace(v)) == name {
			return true
		}
	}
	return false
}

// MayCall 判断调用方清单里有没有放行目标插件。`*` 表示不限。
func (c Call) MayCall(id string) bool {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, v := range c.Calls {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "*" || v == id {
			return true
		}
	}
	return false
}

// 调用链深度：插件间调用靠它在同一条 goroutine 上传下去，
// 挡住「A 调 B、B 又调 A」这种环。上限之外直接拒绝，不去猜作者意图。
const (
	maxCallDepth = 3
	depthKey     = ctxKey("us.call.depth")
)

type ctxKey string

// WithDepth 把调用链深度写进上下文。空上下文按 Background 处理，
// 免得调用方为了传个深度先自己造一个。
func WithDepth(ctx context.Context, n int) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, depthKey, n)
}

// Depth 读当前调用链深度，没有就是 0（用户或页面直接发起）。
func Depth(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	if n, ok := ctx.Value(depthKey).(int); ok {
		return n
	}
	return 0
}

// Reply 是分发的结论。帧的组装（v/id 回填）由插件包负责，这里只管语义。
type Reply struct {
	OK         bool
	Code       string
	Message    string
	Retry      bool
	RetryAfter int
	Result     any
}

func ok(result any) Reply { return Reply{OK: true, Result: result} }

func fail(code, msg string) Reply { return Reply{OK: false, Code: code, Message: msg} }

// Handler 是一个宿主方法的实现。
type Handler func(Call) Reply

// Dispatcher 持有方法表。注册是显式的，没有默认放行。
type Dispatcher struct {
	mu      sync.RWMutex
	methods map[string]Handler
}

// New 返回一个只认识内置方法的分发器。
func New() *Dispatcher {
	return &Dispatcher{methods: map[string]Handler{}}
}

// Register 追加一个宿主方法。重复注册会覆盖，产品可以借它替换默认实现。
func (d *Dispatcher) Register(method string, h Handler) {
	method = strings.TrimSpace(method)
	if method == "" || h == nil {
		return
	}
	d.mu.Lock()
	d.methods[method] = h
	d.mu.Unlock()
}

// Methods 返回已注册的方法名，按字母序，供状态页展示"这一版能兑现什么"。
func (d *Dispatcher) Methods() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]string, 0, len(d.methods))
	for m := range d.methods {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// Method 是一条宿主方法给插件作者看的说明。名称是协议里写的字，说明用中文。
type Method struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Params  string `json:"params"`
}

// Catalog 返回当前这一版真正注册了的方法说明，顺序与 Methods 一致。
// 插件作者据此知道"现在能要什么"，不用去翻代码或猜。
func (d *Dispatcher) Catalog() []Method {
	names := d.Methods()
	out := make([]Method, 0, len(names))
	for _, n := range names {
		out = append(out, describe(n))
	}
	return out
}

// describe 是方法说明表。产品追加的方法不在这张表里，就照实说"产品自定义"，
// 不编一段听起来合理的假说明。
func describe(name string) Method {
	m := Method{Name: name, Title: name}
	switch name {
	case "log.write":
		m.Title, m.Summary, m.Params = "写日志", "写进平台日志中心，按插件分组，可在「日志」页按级别查看。", "level, msg, fields"
	case "notify":
		m.Title, m.Summary, m.Params = "发通知", "进通知中心：落盘、进铃铛、右下角弹一下；每分钟最多 10 条。", "level, text"
	case "progress.report":
		m.Title, m.Summary, m.Params = "上报进度", "给界面显示当前阶段与完成量，只做展示，不参与调度。", "phase, done, total"
	case "config.get":
		m.Title, m.Summary, m.Params = "读配置", "读本插件清单里声明过的参数；凭据类只返回打码后的值。", "无"
	case "secret.get":
		m.Title, m.Summary, m.Params = "读凭据", "按 key 取一项凭据原文，只能取自己清单里声明过的。", "key"
	case "download.enqueue":
		m.Title, m.Summary, m.Params = "排下载", "把下载交给平台队列，落盘路径被限制在本插件自己的目录。", "url, dest, sha256, size"
	case "download.status":
		m.Title, m.Summary, m.Params = "查下载", "查一个下载任务的进度与状态。", "id"
	case "download.list":
		m.Title, m.Summary, m.Params = "列下载", "列本插件发起的全部下载任务。", "无"
	case "download.cancel":
		m.Title, m.Summary, m.Params = "取消下载", "取消一个下载任务并清理临时文件。", "id"
	case "plugin.set_enabled":
		m.Title, m.Summary, m.Params = "启停插件", "需要自己声明 plugin.admin 能力；受保护项会被拒绝。", "id, enabled"
	case "plugin.remove":
		m.Title, m.Summary, m.Params = "移除插件", "需要自己声明 plugin.admin 能力；受保护项会被拒绝。", "id"
	case "plugin.list":
		m.Title, m.Summary, m.Params = "列插件", "列当前启用中的插件：标识、名称、版本、各自声明的操作、是否健康、页面入口；同时给目录指纹 rev，变了才需要重看。不含别家配置。", "无"
	case "plugin.call":
		m.Title, m.Summary, m.Params = "调插件", "调另一个插件的一次操作并等结果：要走对方清单里声明过的 op；只能调自己清单 calls 里放行的插件；调用链最多 3 层。", "id, op, args"
	case "i18n.get":
		m.Title, m.Summary, m.Params = "读语言", "返回控制台当前语言与该实例可选语言；插件按它决定是否换文案，换不换由插件自己定。", "无"
	default:
		m.Summary = "产品自定义的宿主方法，参数与语义见该产品的文档。"
	}
	return m
}

// Handle 分发一次调用。未注册的方法回 UNSUPPORTED——插件据此知道是平台
// 不支持，而不是自己的参数写错了。
func (d *Dispatcher) Handle(c Call) Reply {
	method := strings.TrimSpace(c.Method)
	d.mu.RLock()
	h := d.methods[method]
	d.mu.RUnlock()
	if h == nil {
		return fail(CodeUnsupported, "平台不认识这个方法: "+method)
	}
	return h(c)
}

// ---------- 内置方法 ----------

// Downloader 是下载队列在宿主侧的接口，由 app 注入。
// pluginID 用来给插件的落盘路径加沙箱前缀：插件只能写自己那份目录。
type Downloader interface {
	Enqueue(pluginID, url, dest, sha256 string, size int64) (Job, error)
	Status(pluginID, id string) (Job, bool)
	List(pluginID string) []Job
	Cancel(pluginID, id string) error
}

// Job 是下载任务在宿主侧的视图。
type Job struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	Dest      string    `json:"dest"`
	SHA256    string    `json:"sha256,omitempty"`
	Done      int64     `json:"done"`
	Total     int64     `json:"total"`
	State     string    `json:"state"`
	Err       string    `json:"err,omitempty"`
	Attempts  int       `json:"attempts"`
	CreatedAt time.Time `json:"created_at"`
}

// PluginAdmin 是插件管理在宿主侧的接口，受保护项的拒绝由实现方返回
// host.ErrProtected，这里统一翻成 PROTECTED 码。
type PluginAdmin interface {
	SetEnabled(id string, enabled bool) error
	Remove(id string) error
}

// Peer 是一个可供调用的插件在宿主侧的视图。只列启用中的插件。
// 这里同时承担「服务目录」的角色：谁能提供服务（Ops）、还在不在（Healthy）、
// 页面从哪个路径进（Mounts）。不列配置、目录与授权——那属于平台自己。
type Peer struct {
	ID      string   `json:"id"`
	Name    string   `json:"name,omitempty"`
	Version string   `json:"version,omitempty"`
	Kind    string   `json:"kind,omitempty"`
	Ops     []string `json:"ops,omitempty"`
	// Healthy 只对常驻插件有意义：进程在、心跳没超时才算健康；
	// 一次性插件没有常驻状态，这里恒为 true（能列出来就说明可用）。
	Healthy bool     `json:"healthy"`
	Mounts  []string `json:"mounts,omitempty"`
}

// Peers 是插件间通信在宿主侧的两个动作：看看有谁、调一下谁。
// 权限由清单里的 calls 决定，实现方只管执行。
type Peers interface {
	List() []Peer
	// Rev 是目录的指纹：内容（谁、什么版本、哪些操作、健不健康）变了它就变。
	// 插件据此轮询「有没有变化」，不用每次自己比一遍。
	Rev() string
	Call(ctx context.Context, id, op string, args map[string]json.RawMessage) (any, error)
}

// Core 是内置方法需要的依赖，缺哪一项就关掉哪一组方法——不假装成功。
type Core struct {
	Download Downloader
	Plugins  PluginAdmin
	Peers    Peers
}

// RegisterCore 注册平台内置的宿主方法。
func (d *Dispatcher) RegisterCore(c Core) {
	d.Register("log.write", logWrite)
	d.Register("notify", notify)
	d.Register("progress.report", progressReport)
	d.Register("config.get", configGet)
	d.Register("secret.get", secretGet)
	if c.Download != nil {
		d.Register("download.enqueue", downloadEnqueue(c.Download))
		d.Register("download.status", downloadStatus(c.Download))
		d.Register("download.list", downloadList(c.Download))
		d.Register("download.cancel", downloadCancel(c.Download))
	}
	if c.Plugins != nil {
		d.Register("plugin.set_enabled", pluginSetEnabled(c.Plugins))
		d.Register("plugin.remove", pluginRemove(c.Plugins))
	}
	if c.Peers != nil {
		d.Register("plugin.list", pluginList(c.Peers))
		d.Register("plugin.call", pluginCall(c.Peers))
	}
}

func logWrite(c Call) Reply {
	var p struct {
		Level  string         `json:"level"`
		Msg    string         `json:"msg"`
		Fields map[string]any `json:"fields"`
	}
	if err := decode(c.Params, &p); err != nil {
		return fail(CodeBadParams, err.Error())
	}
	if strings.TrimSpace(p.Msg) == "" {
		return fail(CodeBadParams, "msg 必填")
	}
	level := normalizeLevel(p.Level)
	var extra string
	if len(p.Fields) > 0 {
		keys := make([]string, 0, len(p.Fields))
		for k := range p.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		for _, k := range keys {
			b.WriteString(" " + k + "=" + fmt.Sprint(maskValue(c, k, p.Fields[k])))
		}
		extra = b.String()
	}
	if c.Logf != nil {
		c.Logf(level, p.Msg+extra)
	}
	return ok(struct{}{})
}

func notify(c Call) Reply {
	var p struct {
		Level string `json:"level"`
		Text  string `json:"text"`
	}
	if err := decode(c.Params, &p); err != nil {
		return fail(CodeBadParams, err.Error())
	}
	text := strings.TrimSpace(p.Text)
	if text == "" {
		return fail(CodeBadParams, "text 必填")
	}
	now := c.now()
	st := c.state()
	st.mu.Lock()
	// 滑窗：只保留一分钟内的发送记录，超限时给出还需等待的秒数。
	cut := now.Add(-time.Minute)
	kept := st.sends[:0]
	for _, t := range st.sends {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	st.sends = kept
	if len(st.sends) >= notifyPerMinute {
		wait := int(st.sends[0].Add(time.Minute).Sub(now).Seconds()) + 1
		st.mu.Unlock()
		if wait < 1 {
			wait = 1
		}
		return Reply{OK: false, Code: CodeRateLimited, Message: "调用过于频繁", Retry: true, RetryAfter: wait}
	}
	st.sends = append(st.sends, now)
	st.notices = append(st.notices, Notice{Level: normalizeLevel(p.Level), Text: text, At: now})
	if len(st.notices) > notifyKeep {
		st.notices = append([]Notice(nil), st.notices[len(st.notices)-notifyKeep:]...)
	}
	st.mu.Unlock()

	if c.Logf != nil {
		c.Logf(normalizeLevel(p.Level), text)
	}
	// 通知中心是给人看的那一份，State 是给插件面板看的那一份：两边都要写。
	if c.Notify != nil {
		c.Notify(normalizeLevel(p.Level), text)
	}
	return ok(struct{}{})
}

func progressReport(c Call) Reply {
	var p struct {
		Phase string `json:"phase"`
		Done  int64  `json:"done"`
		Total int64  `json:"total"`
	}
	if err := decode(c.Params, &p); err != nil {
		return fail(CodeBadParams, err.Error())
	}
	phase := strings.TrimSpace(p.Phase)
	if phase == "" {
		phase = "working"
	}
	st := c.state()
	st.mu.Lock()
	st.progress = Progress{Phase: phase, Done: p.Done, Total: p.Total, At: c.now()}
	st.mu.Unlock()
	return ok(struct{}{})
}

func configGet(c Call) Reply {
	out := make(map[string]string, len(c.Fields))
	for _, f := range c.Fields {
		out[f.Key] = c.Values[f.Key]
	}
	return ok(out)
}

func secretGet(c Call) Reply {
	var p struct {
		Key string `json:"key"`
	}
	if err := decode(c.Params, &p); err != nil {
		return fail(CodeBadParams, err.Error())
	}
	key := strings.ToLower(strings.TrimSpace(p.Key))
	if key == "" {
		return fail(CodeBadParams, "key 必填")
	}
	for _, f := range c.Fields {
		if strings.ToLower(f.Key) == key {
			return ok(map[string]string{"value": c.Values[f.Key]})
		}
	}
	return fail(CodeNotFound, "这份清单没有声明该参数: "+p.Key)
}

func downloadEnqueue(dl Downloader) Handler {
	return func(c Call) Reply {
		var p struct {
			URL    string `json:"url"`
			Dest   string `json:"dest"`
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		}
		if err := decode(c.Params, &p); err != nil {
			return fail(CodeBadParams, err.Error())
		}
		job, err := dl.Enqueue(c.PluginID, p.URL, p.Dest, p.SHA256, p.Size)
		if err != nil {
			return fail(CodeBadParams, err.Error())
		}
		return ok(job)
	}
}

func downloadStatus(dl Downloader) Handler {
	return func(c Call) Reply {
		var p struct {
			ID string `json:"id"`
		}
		if err := decode(c.Params, &p); err != nil {
			return fail(CodeBadParams, err.Error())
		}
		job, found := dl.Status(c.PluginID, p.ID)
		if !found {
			return fail(CodeNotFound, "没有这个下载任务: "+p.ID)
		}
		return ok(job)
	}
}

func downloadList(dl Downloader) Handler {
	return func(c Call) Reply {
		return ok(map[string]any{"items": dl.List(c.PluginID)})
	}
}

func downloadCancel(dl Downloader) Handler {
	return func(c Call) Reply {
		var p struct {
			ID string `json:"id"`
		}
		if err := decode(c.Params, &p); err != nil {
			return fail(CodeBadParams, err.Error())
		}
		if err := dl.Cancel(c.PluginID, p.ID); err != nil {
			if errors.Is(err, ErrProtected) {
				return fail(CodeProtected, err.Error())
			}
			return fail(CodeNotFound, err.Error())
		}
		return ok(struct{}{})
	}
}

func pluginSetEnabled(pa PluginAdmin) Handler {
	return func(c Call) Reply {
		var p struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		}
		if err := decode(c.Params, &p); err != nil {
			return fail(CodeBadParams, err.Error())
		}
		// 改别人的启停是管理动作，必须自己声明过这个能力。
		// 否则任意插件都能把平台的其他能力关停。
		if !c.HasCapability("plugin.admin") {
			return fail(CodeForbidden, "插件没有声明 plugin.admin 能力，不能改其它插件的启停")
		}
		if err := pa.SetEnabled(p.ID, p.Enabled); err != nil {
			return mapErr(err)
		}
		return ok(struct{}{})
	}
}

func pluginRemove(pa PluginAdmin) Handler {
	return func(c Call) Reply {
		var p struct {
			ID string `json:"id"`
		}
		if err := decode(c.Params, &p); err != nil {
			return fail(CodeBadParams, err.Error())
		}
		if !c.HasCapability("plugin.admin") {
			return fail(CodeForbidden, "插件没有声明 plugin.admin 能力，不能移除其它插件")
		}
		if err := pa.Remove(p.ID); err != nil {
			return mapErr(err)
		}
		return ok(struct{}{})
	}
}

// pluginList 列出启用中的插件，并给一个内容指纹。
//
// 指纹是给调用方判断「目录有没有变」用的：插件可以隔一会儿取一次，
// rev 没变就不用重画。这里只做轮询，不推送——平台主动发帧要另加协议。
func pluginList(p Peers) Handler {
	return func(c Call) Reply {
		all := p.List()
		out := make([]Peer, 0, len(all))
		for _, it := range all {
			if strings.EqualFold(it.ID, c.PluginID) {
				continue // 自己不用出现在「能调谁」里
			}
			out = append(out, it)
		}
		return ok(map[string]any{"rev": p.Rev(), "items": out})
	}
}

// pluginCall 调另一个插件的一次操作。
//
// 三道闸：清单 calls 放行、调用链不超深、目标把这次 op 声明成自己的能力
// （第三道由插件管理器在真正调用时拒绝）。目标没起来就直说是没起来，
// 不糊成「调用失败」。
func pluginCall(p Peers) Handler {
	return func(c Call) Reply {
		var req struct {
			ID   string                     `json:"id"`
			Op   string                     `json:"op"`
			Args map[string]json.RawMessage `json:"args"`
		}
		if err := decode(c.Params, &req); err != nil {
			return fail(CodeBadParams, err.Error())
		}
		id := strings.ToLower(strings.TrimSpace(req.ID))
		op := strings.TrimSpace(req.Op)
		if id == "" || op == "" {
			return fail(CodeBadParams, "id 与 op 必填")
		}
		if id == strings.ToLower(c.PluginID) {
			return fail(CodeBadParams, "不能调自己")
		}
		if !c.MayCall(id) {
			return fail(CodeForbidden, "清单没有放行这个插件："+id+"；要调它就在清单的 calls 里写上")
		}
		ctx := c.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		depth := Depth(ctx)
		if depth >= maxCallDepth {
			return fail(CodeForbidden, "插件间调用最多 "+fmt.Sprint(maxCallDepth)+" 层，这一层已经到底了")
		}
		res, err := p.Call(WithDepth(ctx, depth+1), id, op, req.Args)
		if err != nil {
			return fail(CodeInternal, err.Error())
		}
		return ok(res)
	}
}

// mapErr 把实现方的哨兵错误翻成协议码，其余原样当内部错误。
func mapErr(err error) Reply {
	switch {
	case errors.Is(err, ErrProtected):
		return fail(CodeProtected, err.Error())
	case errors.Is(err, ErrForbidden):
		return fail(CodeForbidden, err.Error())
	default:
		return fail(CodeInternal, err.Error())
	}
}

func decode(raw json.RawMessage, out any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("params 不是合法 JSON: %w", err)
	}
	return nil
}

func normalizeLevel(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "debug", "warn", "error", "info":
		return strings.ToLower(strings.TrimSpace(v))
	}
	return "info"
}

// maskValue 按字段名给日志字段打码：凭据类的值只留末四位。
func maskValue(c Call, key string, v any) any {
	for _, f := range c.Fields {
		if strings.EqualFold(f.Key, key) && f.Credential && c.Mask != nil {
			return c.Mask(fmt.Sprint(v))
		}
	}
	return v
}
