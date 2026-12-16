package plugin

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"unionstudio/platform/auth"
	"unionstudio/platform/config"
	"unionstudio/platform/host"
)

// 管理器里的时长与并发上限。
const (
	// describeCap 是探测的时长上限：探测只确认「能跑」，不该按单次调用的 600 秒等。
	describeCap = 15 * time.Second
	// reloadCap 是启停、改参数、装完之后立即探测的上限，用户正等这一步。
	reloadCap = 8 * time.Second
	// describeParallel 是同时探测的插件数。
	describeParallel = 8
	// offlineCooldown 是插件自报连不上上游之后的冷却时间，与协议第 5 节一致。
	offlineCooldown = 20 * time.Second
)

// 管理器对外暴露的几种失败，服务层据此挑 HTTP 状态码。
var (
	// ErrUnknown 表示没有这个插件。
	ErrUnknown = errors.New("没有这个插件")
	// ErrContainer 表示该形态不起进程，不能执行动作。
	ErrContainer = errors.New("该插件形态不起进程")
	// ErrNotLoaded 表示插件没加载起来，错误信息里带原因。
	ErrNotLoaded = errors.New("插件未加载")
	// ErrBadParams 表示请求本身不合法。
	ErrBadParams = errors.New("请求不合法")
	// ErrCapability 表示插件没有声明这个能力。
	ErrCapability = errors.New("插件未声明该能力")
	// ErrProtected 直接复用宿主侧的哨兵：三条路径（改配置、调接口、插件回调）
	// 必须给出同一个结论，各自造一个错误只会让上层的 errors.Is 判不出来。
	ErrProtected = host.ErrProtected
)

// builtinOps 是协议认识的内置操作，其余都是自定义动作。
var builtinOps = map[string]bool{
	"describe": true,
	"search":   true,
	"files":    true,
	"resolve":  true,
	"detail":   true,
	"siblings": true,
	"logo":     true,
}

// FieldInfo 是一项参数的声明加上它的当前值（凭据类只有末四位）。
type FieldInfo struct {
	Field
	Value string `json:"value"`
}

// Info 是一个插件对外的完整描述，服务层原样交给界面。
type Info struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Version     string      `json:"version"`
	Description string      `json:"description"`
	Kind        string      `json:"kind"`
	Container   string      `json:"container"`
	UIMode      string      `json:"ui_mode"`
	UILayout    string      `json:"ui_layout"`
	Enabled     bool        `json:"enabled"`
	Loaded      bool        `json:"loaded"`
	Capable     []string    `json:"capable"`
	Offline     bool        `json:"offline"`
	OfflineMsg  string      `json:"offline_msg"`
	Error       string      `json:"error"`
	Entry       string      `json:"entry"`
	Dir         string      `json:"dir"`
	TimeoutSec  int         `json:"timeout_sec"`
	CheckedAt   time.Time   `json:"checked_at"`
	Fields      []FieldInfo `json:"fields"`
	// Protected 为真时界面必须锁住启停与移除，ProtectedNote 是平台方写下的
	// 原因原文（没有就由平台给一句默认话），直接显示，不折叠。
	Protected     bool   `json:"protected"`
	ProtectedNote string `json:"protected_note"`
	// LicenseRequired 来自清单 license 段：为真表示这个插件需要有效授权码。
	// 平台只做声明透传与拦截，授权判定在 license 包。
	LicenseRequired bool     `json:"license_required"`
	LicenseFeatures []string `json:"license_features,omitempty"`
	// ProtocolVersion 是握手申报的业务协议版本（固定 1）。
	ProtocolVersion int `json:"protocol_version"`
	// Mode 是握手申报的形态，与清单 kind 一致：oneshot 或 service。
	Mode string `json:"mode,omitempty"`
	// Service 只有 kind=service 才有：进程状态、端口、心跳与重启次数。
	Service *ServiceStatus `json:"service,omitempty"`
	// Mounts 是平台给这个插件挂的反代路径（界面用来给出可点入口）。
	Mounts []MountInfo `json:"mounts,omitempty"`
	// Shared 是共享配置的键值（凭据打码），Instance 只给本实例的运行参数。
	Shared   map[string]string `json:"shared,omitempty"`
	Instance map[string]string `json:"instance,omitempty"`
	Notices  []host.Notice     `json:"notices"`
	Progress *host.Progress    `json:"progress,omitempty"`
}

// MountInfo 是一条反代入口。
type MountInfo struct {
	Path string `json:"path"`
	Port string `json:"port"`
}

// Installed 是一次安装的结果。
type Installed struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

// entry 是管理器里一个插件的运行态。清单与探测结果都可能被并发读写，
// 因此由自己的锁保护；items 这张表由管理器的锁保护。
type entry struct {
	mu sync.Mutex

	id       string
	dir      string
	manifest *Manifest
	loadErr  string // 清单层的问题：读不出来、id 与目录名不一致、本期不加载

	enabled bool
	values  map[string]string // 本实例的运行参数（scope=instance）
	shared  map[string]string // 共享配置（scope=shared，来自 <shared>/config/<id>.json）

	loaded       bool
	descErr      string
	name         string
	version      string
	capable      []string
	calls        []string
	checkedAt    time.Time
	offlineUntil time.Time
	offlineMsg   string

	state *host.State
	svc   *service

	// protected 与 protectedNote 在扫描时就定下来，之后不随配置变化，
	// 界面据此锁住启停与移除按钮。
	protected     bool
	protectedNote string

	// protocol 是最近一次成功握手申报的业务版本，mode 是握手申报的形态。
	protocol int
	mode     string
}

// needsDescribe 判断这个插件现在是否该起进程探一次。
func (e *entry) needsDescribe() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.loadErr == "" && e.enabled && e.manifest != nil &&
		e.manifest.Entry != ""
}

// Manager 管一个插件目录下的全部插件：扫描、探测、调用、安装与移除。
type Manager struct {
	root  string
	st    *config.Store
	hosts *host.Dispatcher
	now   func() time.Time

	// instance 是实例根（配置文件所在目录），shared 是跨实例共享的数据根。
	// 插件看到的 tmp/data/shared 三个目录都由这两个值派生，见 paths.go。
	instance string
	shared   string
	// product 是产品身份（例如 UnionStudioNode）。插件的页面与自报名称
	// 用它，避免把自己的名字写死在源码里和内核显示的两个名字。
	product string

	// lang 回读控制台当前语言。取函数而不是字符串，是因为语言随时可能被改，
	// 而插件下次启动时才读一次——每次启动都要拿到最新值。
	lang func() string

	// guard 是签名固化清单；compiled 是产品编译进二进制、不受清单影响的 id。
	// 两者取并集才是「受保护」的完整集合——清单可以被删，二进制的声明不能。
	guard    *auth.Set
	compiled map[string]bool

	// logf / noticef 把插件通过宿主写出来的日志与通知交给平台。
	// 没注入时退回标准库日志，绝不假装写进了系统日志或通知中心。
	logf    func(pluginID, level, msg string)
	noticef func(pluginID, level, text string)

	mu      sync.RWMutex
	items   map[string]*entry
	applied string // 上次应用过的配置指纹，用来判断配置文件改动要不要重建
	// conf 是共享配置目录（<shared>/config），业务知识存在这里。
	conf sharedStore
}

// New 构造管理器。root 是全局插件池 <shared>/plugins，所有实例共用一份。
// hosts 为空时插件的一切宿主回调都回 UNSUPPORTED——宁可明确不支持，也不要假装成功。
func New(root string, st *config.Store, hosts *host.Dispatcher) *Manager {
	if hosts == nil {
		hosts = host.New()
	}
	return &Manager{
		root:  root,
		st:    st,
		hosts: hosts,
		now:   time.Now,
		items: map[string]*entry{},
		conf:  sharedStore{dir: filepath.Join(filepath.Dir(root), "config")},
	}
}

// SetGuard 设置固化清单与编译期受保护 id，可重复调用（清单热加载时用）。
func (m *Manager) SetGuard(set *auth.Set, compiled []string) {
	ids := make(map[string]bool, len(compiled))
	for _, id := range compiled {
		if id = strings.TrimSpace(id); id != "" {
			ids[id] = true
		}
	}
	m.mu.Lock()
	m.guard = set
	m.compiled = ids
	m.mu.Unlock()
}

// SetHooks 注入日志与通知的落地方式：日志进平台日志，通知进通知中心。
// 两者都可为 nil，为空时插件日志走标准库、通知只留在插件面板。
func (m *Manager) SetHooks(logf func(pluginID, level, msg string), noticef func(pluginID, level, text string)) {
	m.mu.Lock()
	m.logf = logf
	m.noticef = noticef
	m.mu.Unlock()
}

// Protected 判断一个插件是否受保护，返回可读原因。
func (m *Manager) Protected(id string) (bool, string) {
	m.mu.RLock()
	set, compiled := m.guard, m.compiled
	m.mu.RUnlock()
	if compiled[id] {
		return true, "该插件由平台编译进二进制，固化不可移除"
	}
	if set.Protected("plugin", id) {
		reason := set.Reason("plugin", id)
		if reason == "" {
			reason = "该插件已列入固化清单，不可停用或移除"
		}
		return true, reason
	}
	return false, ""
}

// Root 返回插件目录。
func (m *Manager) Root() string { return m.root }

// SetPaths 设置实例根与共享根，两者都是绝对路径。
// instance 为空时按插件目录的上级推断（root 一般是 <实例根>/plugins）。
// shared 会在配置热加载后重新设置，因此这里不做任何目录创建动作。
// SetProduct 记录产品身份，注入给插件进程（US_PRODUCT_NAME）。
// 插件页面、插件自报名称都读它，产品改名时不用改插件源码。
func (m *Manager) SetProduct(name string) {
	m.mu.Lock()
	m.product = strings.TrimSpace(name)
	m.mu.Unlock()
}

// SetLangProvider 交给管理器一个读当前语言的函数，插件启动时写进 US_LANG。
func (m *Manager) SetLangProvider(fn func() string) {
	m.mu.Lock()
	m.lang = fn
	m.mu.Unlock()
}

func (m *Manager) SetPaths(instance, shared string) {
	if strings.TrimSpace(instance) == "" {
		instance = filepath.Dir(m.root)
	}
	if strings.TrimSpace(shared) == "" {
		shared = filepath.Dir(m.root)
	}
	m.mu.Lock()
	m.instance = instance
	m.shared = shared
	// 共享配置目录跟着共享根走：否则 SetPaths 换了共享根之后，平台读写的
	// config/<id>.json 与注入给插件的 US_CONFIG_FILE 会指向两个不同的文件。
	m.conf.dir = filepath.Join(shared, "config")
	m.mu.Unlock()
}

// Reload 重新扫描目录并逐个探测。
func (m *Manager) Reload(ctx context.Context) error {
	// 常驻插件的进程持有端口与共享配置的句柄：先停掉再重建运行态，
	// 否则新运行态起来时会撞上自己上一次的端口。
	m.StopServices()
	cfgs := m.configMap()
	items, err := m.scan(cfgs)
	if err != nil {
		return err
	}
	m.mu.Lock()
	for id, e := range items {
		if old, ok := m.items[id]; ok {
			// 通知、进度、限流窗口属于插件本身，重新扫描不该把它们清空。
			e.state = old.state
			e.checkedAt = old.checkedAt
		}
	}
	m.items = items
	m.applied = fingerprint(cfgs)
	m.mu.Unlock()

	m.describeAll(ctx, items, describeCap)
	return nil
}

// SyncConfig 在配置文件变化后调用：插件配置没变就什么都不做。
func (m *Manager) SyncConfig(ctx context.Context) {
	cfgs := m.configMap()
	m.mu.RLock()
	same := fingerprint(cfgs) == m.applied
	m.mu.RUnlock()
	if same {
		return
	}
	if err := m.Reload(ctx); err != nil {
		log.Printf("[插件] 重新加载失败: %v", err)
	}
}

// CatalogRev 是插件目录的指纹：谁在、什么版本、哪些操作、健不健康、有没有入口。
// 取的是当下状态而不是缓存，所以它能真实反映「目录刚变过」。
func (m *Manager) CatalogRev() string {
	h := fnv.New64a()
	for _, p := range m.PeerList() {
		_, _ = io.WriteString(h, p.ID)
		_, _ = io.WriteString(h, "\x00"+p.Version)
		_, _ = io.WriteString(h, "\x00"+p.Kind)
		if p.Healthy {
			_, _ = io.WriteString(h, "\x00h")
		}
		for _, op := range p.Ops {
			_, _ = io.WriteString(h, "\x00"+op)
		}
		for _, mt := range p.Mounts {
			_, _ = io.WriteString(h, "\x00"+mt)
		}
		_, _ = io.WriteString(h, "\x01")
	}
	return fmt.Sprintf("%x", h.Sum64())
}

// PeerList 返回「能调谁」：只列启用且加载成功的插件，附带各自声明的操作。
// 插件间通信用它，所以刻意不带配置、目录、授权这些别家不需要的东西。
func (m *Manager) PeerList() []host.Peer {
	m.mu.RLock()
	items := make([]*entry, 0, len(m.items))
	for _, e := range m.items {
		items = append(items, e)
	}
	m.mu.RUnlock()

	out := make([]host.Peer, 0, len(items))
	for _, e := range items {
		e.mu.Lock()
		p := host.Peer{
			ID:      e.id,
			Name:    e.name,
			Version: e.version,
			Ops:     append([]string(nil), e.capable...),
			Healthy: true,
		}
		if e.manifest != nil {
			p.Kind = e.manifest.Kind
			if e.manifest.Service != nil {
				for _, mt := range e.manifest.Service.Mounts {
					p.Mounts = append(p.Mounts, mt.Path)
				}
			}
		}
		ok := e.enabled && e.loaded && e.loadErr == ""
		svc := e.svc
		e.mu.Unlock()
		if !ok {
			continue
		}
		// 常驻插件的「健康」直接问进程管理：进程没了或心跳超时，目录里就不能
		// 还挂着它，否则调用方会以为它活着。
		if svc != nil {
			st := svc.Status()
			p.Kind = KindService
			p.Healthy = st.Healthy && st.State == ServiceRunning
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// List 返回全部插件，按 id 排序。
func (m *Manager) List() []Info {
	m.mu.RLock()
	items := make([]*entry, 0, len(m.items))
	for _, e := range m.items {
		items = append(items, e)
	}
	m.mu.RUnlock()

	now := m.now()
	out := make([]Info, 0, len(items))
	for _, e := range items {
		out = append(out, e.info(now))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Info 返回单个插件的描述。
func (m *Manager) Info(id string) (Info, bool) {
	m.mu.RLock()
	e := m.items[id]
	m.mu.RUnlock()
	if e == nil {
		return Info{}, false
	}
	return e.info(m.now()), true
}

// Manifest 返回插件的清单（只读副本），服务层据此知道端口与挂载声明。
func (m *Manager) Manifest(id string) (*Manifest, bool) {
	e := m.lookup(id)
	if e == nil {
		return nil, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.manifest == nil {
		return nil, false
	}
	cp := *e.manifest
	return &cp, true
}

// Call 把一个操作转给插件执行。
//
// body 是 HTTP 请求体里除 op 之外的字段：内置操作认识的字段进请求帧的
// 固定字段，其余原样塞进 args，平台不解释它们的含义。
func (m *Manager) Call(ctx context.Context, id, op string, body map[string]json.RawMessage) (*Response, error) {
	op = strings.ToLower(strings.TrimSpace(op))
	if op == "" {
		return nil, fmt.Errorf("%w：op 不能为空", ErrBadParams)
	}
	e := m.lookup(id)
	if e == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknown, id)
	}

	e.mu.Lock()
	mf := e.manifest
	enabled := e.enabled
	loaded := e.loaded
	descErr := e.descErr
	loadErr := e.loadErr
	capable := append([]string(nil), e.capable...)
	e.mu.Unlock()

	switch {
	case mf == nil || loadErr != "":
		reason := loadErr
		if reason == "" {
			reason = "plugin.json 不可用"
		}
		return nil, fmt.Errorf("%w：%s", ErrNotLoaded, reason)
	case mf.Entry == "":
		return nil, fmt.Errorf("%w：这是纯页面插件，没有可执行的操作", ErrContainer)
	case !enabled:
		return nil, fmt.Errorf("%w：已停用", ErrNotLoaded)
	case !loaded:
		if descErr == "" {
			descErr = "未探测"
		}
		return nil, fmt.Errorf("%w：%s", ErrNotLoaded, descErr)
	case !opAllowed(op, capable):
		return nil, fmt.Errorf("%w: %s", ErrCapability, op)
	}

	req := Request{Op: op}
	args := make(map[string]json.RawMessage, len(body))
	for k, v := range body {
		if k == "op" || len(v) == 0 {
			continue
		}
		switch k {
		case "query":
			req.Query = rawString(v)
		case "page":
			req.Page = rawInt(v)
		case "size":
			req.Size = rawInt(v)
		case "repo":
			req.Repo = rawString(v)
		case "file":
			req.File = rawString(v)
		case "owner":
			req.Owner = rawString(v)
		default:
			args[k] = v
		}
	}
	if len(args) > 0 {
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, fmt.Errorf("%w：args 无法序列化", ErrBadParams)
		}
		req.Args = raw
	}

	e.mu.Lock()
	values := mergeScoped(mf, e.values, e.shared)
	svc := e.svc
	e.mu.Unlock()

	if mf.Kind == KindService {
		if svc == nil {
			return nil, fmt.Errorf("%w：插件没有运行态", ErrNotLoaded)
		}
		resp, err := svc.Call(ctx, req)
		if err != nil {
			return nil, err
		}
		m.noteOffline(e, resp)
		return resp, nil
	}

	// 三个目录（tmp/data/log）必须存在：插件拿到的环境变量是硬契约，
	// 建不出来就直接报错，别让插件进程拿着不存在的路径去猜。
	pathEnv, err := m.pathEnv(e.id)
	if err != nil {
		return nil, err
	}
	if err := m.writeConfig(e.id, mf.Config, values); err != nil {
		return nil, err
	}
	r := &Runner{
		Dir:        e.dir,
		Entry:      mf.Entry,
		Args:       mf.Args,
		Timeout:    mf.Timeout(),
		Mode:       mf.Kind,
		Env:        append(ConfigEnv(mf.Config, values), pathEnv...),
		InstanceID: m.instanceID(),
	}
	resp, stderr, err := r.Call(ctx, req, m.hostFor(ctx, e))
	e.noteHandshake(r)
	if err != nil {
		if s := firstLine(stderr); s != "" {
			return nil, fmt.Errorf("%w · %s", err, s)
		}
		return nil, err
	}
	m.noteOffline(e, resp)
	return resp, nil
}

// noteOffline 维护「插件自报连不上上游」的冷却窗口。
func (m *Manager) noteOffline(e *entry, resp *Response) {
	if e == nil || resp == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := m.now()
	switch {
	case resp.Offline:
		e.offlineUntil = now.Add(offlineCooldown)
		e.offlineMsg = strings.TrimSpace(resp.Error)
		if e.offlineMsg == "" {
			e.offlineMsg = "插件报告连不上上游"
		}
	case resp.OK:
		e.offlineUntil = time.Time{}
		e.offlineMsg = ""
	}
}

// SetEnabled 启用或停用一个插件：只改配置，插件目录与参数都保留。
// 受保护项只能启用：停用请求一律拒绝，理由原样回给调用方。
func (m *Manager) SetEnabled(ctx context.Context, id string, enabled bool) error {
	if m.lookup(id) == nil {
		return fmt.Errorf("%w: %s", ErrUnknown, id)
	}
	if !enabled {
		if protected, reason := m.Protected(id); protected {
			return fmt.Errorf("%w：%s", ErrProtected, reason)
		}
		// 停用等于停进程：不先停掉，常驻插件会继续占着端口。
		if err := m.StopService(id); err != nil {
			return err
		}
	}
	cfg, ok := m.st.PluginConfig(id)
	if !ok {
		cfg = config.PluginConfig{ID: id}
	}
	cfg.Disabled = !enabled
	if err := m.st.PutPlugin(cfg); err != nil {
		return err
	}
	m.reloadOne(ctx, id)
	return nil
}

// StartService 拉起一个常驻插件。非 service 插件直接报错。
func (m *Manager) StartService(id string) error {
	e := m.lookup(id)
	if e == nil {
		return fmt.Errorf("%w: %s", ErrUnknown, id)
	}
	e.mu.Lock()
	svc := e.svc
	enabled := e.enabled
	mf := e.manifest
	e.mu.Unlock()
	if mf == nil || mf.Kind != KindService {
		return fmt.Errorf("%w：%s 不是 service 插件", ErrBadParams, id)
	}
	if !enabled {
		return fmt.Errorf("%w：插件已停用", ErrNotLoaded)
	}
	if svc == nil {
		return fmt.Errorf("%w：插件没有运行态", ErrNotLoaded)
	}
	return svc.Start(context.Background())
}

// StopService 停止一个常驻插件；非 service 插件什么都不做。
func (m *Manager) StopService(id string) error {
	e := m.lookup(id)
	if e == nil {
		return nil
	}
	e.mu.Lock()
	svc := e.svc
	e.mu.Unlock()
	if svc == nil {
		return nil
	}
	return svc.Stop()
}

// RestartService 重启一个常驻插件。
func (m *Manager) RestartService(id string) error {
	e := m.lookup(id)
	if e == nil {
		return fmt.Errorf("%w: %s", ErrUnknown, id)
	}
	e.mu.Lock()
	svc := e.svc
	mf := e.manifest
	e.mu.Unlock()
	if mf == nil || mf.Kind != KindService {
		return fmt.Errorf("%w：%s 不是 service 插件", ErrBadParams, id)
	}
	if svc == nil {
		return fmt.Errorf("%w：插件没有运行态", ErrNotLoaded)
	}
	return svc.Restart(context.Background())
}

// StartServices 在启动与热加载后把所有启用的 service 插件拉起来。
func (m *Manager) StartServices(ctx context.Context) {
	m.mu.RLock()
	items := make([]*entry, 0, len(m.items))
	for _, e := range m.items {
		items = append(items, e)
	}
	m.mu.RUnlock()
	for _, e := range items {
		e.mu.Lock()
		mf, enabled, svc := e.manifest, e.enabled, e.svc
		e.mu.Unlock()
		if mf == nil || mf.Kind != KindService || !enabled || svc == nil {
			continue
		}
		if err := svc.Start(ctx); err != nil {
			log.Printf("[插件 %s] 启动失败: %v", e.id, err)
		}
	}
}

// StopServices 停止全部常驻插件，进程退出前调用。
func (m *Manager) StopServices() {
	m.mu.RLock()
	items := make([]*entry, 0, len(m.items))
	for _, e := range m.items {
		items = append(items, e)
	}
	m.mu.RUnlock()
	for _, e := range items {
		e.mu.Lock()
		svc := e.svc
		e.mu.Unlock()
		if svc != nil {
			_ = svc.Stop()
		}
	}
}

// SetValues 保存参数：scope=shared 的进共享配置（全实例生效），
// scope=instance 的进本实例配置。空值与打码值表示沿用原值。
func (m *Manager) SetValues(ctx context.Context, id string, in map[string]string) error {
	e := m.lookup(id)
	if e == nil {
		return fmt.Errorf("%w: %s", ErrUnknown, id)
	}
	e.mu.Lock()
	mf := e.manifest
	instValues := copyMap(e.values)
	sharedValues := copyMap(e.shared)
	e.mu.Unlock()
	if mf == nil {
		return fmt.Errorf("%w：plugin.json 不可用", ErrNotLoaded)
	}

	sharedIn := map[string]string{}
	instIn := map[string]string{}
	for k, v := range in {
		f, ok := mf.Field(k)
		if !ok {
			continue // 清单没声明的键直接丢弃，避免配置里长出没人认识的字段
		}
		if f.Scope == ScopeInstance {
			instIn[k] = v
		} else {
			sharedIn[k] = v
		}
	}
	// 端口必须先用再存：存一个已经被占的端口，下次启动必然失败，
	// 那时用户已经离开页面，只能看到一句 bind error。
	for k, v := range instIn {
		if !strings.HasPrefix(k, "port_") {
			continue
		}
		if strings.TrimSpace(v) == "" {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%w：%s 的值 %q 不是 1..65535 的整数", ErrBadParams, k, v)
		}
		if err := checkFree(hostForPort(n), k); err != nil {
			return fmt.Errorf("%w：%v", ErrBadParams, err)
		}
	}

	mergedShared, _ := mergeValues(mf.Config, sharedValues, sharedIn)
	if err := m.conf.save(id, mergedShared); err != nil {
		return err
	}
	cfg, ok := m.st.PluginConfig(id)
	if !ok {
		cfg = config.PluginConfig{ID: id}
	}
	mergedInst, _ := mergeValues(mf.Config, instValues, instIn)
	cfg.ID = id
	cfg.Values = mergedInst
	if err := m.st.PutPlugin(cfg); err != nil {
		return err
	}
	m.reloadOne(ctx, id)
	return nil
}

// Install 从一个插件包（.usp，zip 容器）装入（或升级）插件：解压到 plugins/<id>/，
// 已存在同 id 就整体替换，参数与停用状态保留。
func (m *Manager) Install(ctx context.Context, pkgPath string) (Installed, error) {
	zr, err := zip.OpenReader(pkgPath)
	if err != nil {
		return Installed{}, fmt.Errorf("不是合法的插件包（.usp）: %w", err)
	}
	defer zr.Close()
	pkg, err := ReadPackage(&zr.Reader)
	if err != nil {
		return Installed{}, err
	}
	if err := os.MkdirAll(m.root, 0o755); err != nil {
		return Installed{}, fmt.Errorf("无法创建插件目录: %w", err)
	}
	staging, err := os.MkdirTemp(m.root, ".staging-")
	if err != nil {
		return Installed{}, err
	}
	// 解压目录以点开头，扫描会跳过它；无论如何都在这里清掉。
	defer os.RemoveAll(staging)
	if err := pkg.Extract(staging); err != nil {
		return Installed{}, err
	}
	_ = os.Chmod(staging, 0o755)
	// 落到磁盘后再校验一次：entry 必须真实存在，不能只信包里的声明。
	mf, err := LoadManifest(staging)
	if err != nil {
		return Installed{}, err
	}
	// Windows 上打的包带不齐 POSIX 执行位，落盘后给 entry 补一份，
	// 否则装到 Linux 上会以「无法启动插件进程」告终。
	_ = os.Chmod(filepath.Join(staging, filepath.FromSlash(mf.Entry)), 0o755)

	// 受保护项不允许被新包顶掉：否则先装一个同名包就能把平台固化下来的
	// 能力替换成第三方实现，保护形同虚设。清单里带了 sha256 时，同一个
	// 包重复安装仍然放行（平台自己重装/修复的场景）。
	if protected, reason := m.Protected(mf.ID); protected {
		if err := m.sameAsPinned(mf.ID, pkgPath); err != nil {
			return Installed{}, fmt.Errorf("%w：%s；%v", ErrProtected, reason, err)
		}
	}

	target := filepath.Join(m.root, mf.ID)
	backup := ""
	if _, err := os.Stat(target); err == nil {
		backup = target + ".old"
		_ = os.RemoveAll(backup)
		if err := os.Rename(target, backup); err != nil {
			return Installed{}, fmt.Errorf("无法替换已有插件目录: %w", err)
		}
	}
	if err := os.Rename(staging, target); err != nil {
		if backup != "" {
			_ = os.Rename(backup, target)
		}
		return Installed{}, fmt.Errorf("安装目录落位失败: %w", err)
	}
	if backup != "" {
		_ = os.RemoveAll(backup)
	}
	if _, ok := m.st.PluginConfig(mf.ID); !ok {
		if err := m.st.PutPlugin(config.PluginConfig{ID: mf.ID}); err != nil {
			return Installed{}, fmt.Errorf("写入插件配置失败: %w", err)
		}
	}

	m.reloadOne(ctx, mf.ID)
	if info, ok := m.Info(mf.ID); ok {
		return Installed{ID: mf.ID, Name: info.Name, Version: info.Version}, nil
	}
	return Installed{ID: mf.ID, Name: mf.Name, Version: mf.Version}, nil
}

// Upgrade 用一个插件包把已装插件升到新版本，失败整体回滚。
//
// 与 Install 的区别：Install 是「装上/顶掉」，Upgrade 是「先停旧、再换包、
// 再起新，起不来就退回旧目录」。受保护插件允许升级，但不允许卸载。
func (m *Manager) Upgrade(ctx context.Context, id, pkgPath string) (Installed, error) {
	if !validID(id) {
		return Installed{}, fmt.Errorf("%w：插件 id 不合法", ErrBadParams)
	}
	e := m.lookup(id)
	if e == nil {
		return Installed{}, fmt.Errorf("%w: %s", ErrUnknown, id)
	}
	zr, err := zip.OpenReader(pkgPath)
	if err != nil {
		return Installed{}, fmt.Errorf("不是合法的插件包（.usp）: %w", err)
	}
	defer zr.Close()
	pkg, err := ReadPackage(&zr.Reader)
	if err != nil {
		return Installed{}, err
	}
	if pkg.Manifest.ID != id {
		return Installed{}, fmt.Errorf("%w：包里的 id 是 %s，不是 %s", ErrBadParams, pkg.Manifest.ID, id)
	}
	e.mu.Lock()
	oldVersion := e.version
	e.mu.Unlock()
	if pkg.Manifest.Version == oldVersion {
		return Installed{}, fmt.Errorf("%w：包里的版本与已装版本相同（%s），没有可升级的内容", ErrBadParams, oldVersion)
	}

	if err := m.StopService(id); err != nil {
		return Installed{}, err
	}
	staging, err := os.MkdirTemp(m.root, ".staging-")
	if err != nil {
		return Installed{}, err
	}
	defer os.RemoveAll(staging)
	if err := pkg.Extract(staging); err != nil {
		return Installed{}, err
	}
	_ = os.Chmod(staging, 0o755)
	mf, err := LoadManifest(staging)
	if err != nil {
		return Installed{}, err
	}
	_ = os.Chmod(filepath.Join(staging, filepath.FromSlash(mf.Entry)), 0o755)

	target := filepath.Join(m.root, id)
	backup := target + ".old"
	_ = os.RemoveAll(backup)
	if err := os.Rename(target, backup); err != nil {
		return Installed{}, fmt.Errorf("无法移走旧版本: %w", err)
	}
	if err := os.Rename(staging, target); err != nil {
		_ = os.Rename(backup, target)
		return Installed{}, fmt.Errorf("新版本落位失败: %w", err)
	}

	// 起一次新版本：常驻插件要真的起来，一次性插件要能 describe 成功。
	m.reloadOne(ctx, id)
	info, ok := m.Info(id)
	if !ok || info.Error != "" || (mf.Kind == KindService && (info.Service == nil || info.Service.State != ServiceRunning)) {
		// 回滚：旧目录换回来，再把旧版本拉起来。
		_ = m.StopService(id)
		_ = os.RemoveAll(target)
		if err := os.Rename(backup, target); err != nil {
			return Installed{}, fmt.Errorf("新版本启动失败且回滚失败（旧目录在 %s）: %v", backup, err)
		}
		m.reloadOne(ctx, id)
		reason := ""
		if ok {
			reason = info.Error
		}
		if reason == "" {
			reason = mf.Kind + " 插件没有进入运行状态"
		}
		return Installed{}, fmt.Errorf("%w：新版本启动失败，已回滚到 %s（%s）", ErrNotLoaded, oldVersion, reason)
	}
	_ = os.RemoveAll(backup)
	return Installed{ID: mf.ID, Name: info.Name, Version: info.Version}, nil
}

// Uninstall 移除插件：先摘配置，再删目录。目录不会删到插件目录之外去。
// 受保护项直接拒绝，连目录都不碰。
func (m *Manager) Uninstall(id string) error {
	if !validID(id) {
		return fmt.Errorf("%w：插件 id 不合法", ErrBadParams)
	}
	if protected, reason := m.Protected(id); protected {
		return fmt.Errorf("%w：%s", ErrProtected, reason)
	}
	if err := m.StopService(id); err != nil {
		return err
	}
	target := filepath.Join(m.root, id)
	if !within(m.root, target) {
		return fmt.Errorf("%w：路径越界", ErrBadParams)
	}
	_, statErr := os.Stat(target)
	_, hasCfg := m.st.PluginConfig(id)
	if statErr != nil && !hasCfg {
		return fmt.Errorf("%w: %s", ErrUnknown, id)
	}
	if statErr == nil {
		if err := os.RemoveAll(target); err != nil {
			return fmt.Errorf("删除插件目录失败: %w", err)
		}
	}
	if hasCfg {
		if err := m.st.DeletePlugin(id); err != nil {
			return err
		}
	}
	m.mu.Lock()
	delete(m.items, id)
	m.mu.Unlock()
	return nil
}

// ---------- 内部实现 ----------

func (m *Manager) lookup(id string) *entry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.items[id]
}

func (m *Manager) configMap() map[string]config.PluginConfig {
	out := map[string]config.PluginConfig{}
	if m.st == nil {
		return out
	}
	for _, p := range m.st.PluginConfigs() {
		if p != nil {
			out[p.ID] = *p
		}
	}
	return out
}

// scan 读插件目录，建出运行态表。只读清单，不启动进程。
func (m *Manager) scan(cfgs map[string]config.PluginConfig) (map[string]*entry, error) {
	// 目录不存在时建一个空目录：这是文档里写明的投放位置，
	// 建出来比让用户自己猜路径省事，也是「装了没生效」最常见的坑。
	if err := os.MkdirAll(m.root, 0o755); err != nil {
		return nil, fmt.Errorf("无法创建插件目录 %s: %w", m.root, err)
	}
	des, err := os.ReadDir(m.root)
	if err != nil {
		return nil, fmt.Errorf("无法读取插件目录 %s: %w", m.root, err)
	}
	out := make(map[string]*entry, len(des))
	for _, de := range des {
		if !de.IsDir() || strings.HasPrefix(de.Name(), ".") {
			continue // 暂存目录、隐藏目录都不是插件
		}
		if e, ok := m.loadEntry(de.Name(), cfgs); ok {
			out[e.id] = e
		}
	}
	return out, nil
}

// loadEntry 读一个目录的清单，不是插件目录返回 false。
func (m *Manager) loadEntry(id string, cfgs map[string]config.PluginConfig) (*entry, bool) {
	dir := filepath.Join(m.root, id)
	cfg, hasCfg := cfgs[id]
	// 受保护项忽略配置里的停用标志：改 config.json 这条路径也必须走不通，
	// 否则「编辑文件就能关掉平台核心」比在界面上点一下还容易。
	protected, reason := m.Protected(id)
	shared, sharedErr := m.conf.load(id)
	e := &entry{
		id:      id,
		dir:     dir,
		enabled: protected || !cfg.Disabled || !hasCfg,
		values:  copyMap(cfg.Values),
		shared:  shared,
		state:   host.NewState(),
		svc:     newService(m, id),
	}
	if sharedErr != nil {
		e.loadErr = sharedErr.Error()
		e.descErr = e.loadErr
	}
	if protected {
		e.protected = true
		e.protectedNote = reason
	}
	mf, err := LoadManifest(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, false
	case err != nil:
		e.loadErr = err.Error()
		e.descErr = e.loadErr
	case mf.ID != id:
		e.manifest = mf
		e.loadErr = fmt.Sprintf("plugin.json 的 id 是 %s，与目录名 %s 不一致", mf.ID, id)
		e.descErr = e.loadErr
	default:
		e.manifest = mf
		e.name = mf.Name
		e.version = mf.Version
		e.capable = mf.Capabilities
		e.calls = mf.Calls
		switch {
		case mf.Entry == "" && mf.Kind == KindOneshot:
			// 纯页面插件：只有清单与页面，没有进程可探，装入即算加载。
			e.loaded = true
		case mf.UI.Mode == ModeCustom && mf.Kind == KindOneshot && mf.Entry == "":
			e.loaded = true
		}
	}
	if e.enabled && e.loadErr != "" {
		// 停用的插件不报错，只有启用着却起不来才是问题。
		e.loaded = false
	}
	return e, true
}

func (m *Manager) describeAll(ctx context.Context, items map[string]*entry, limit time.Duration) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, describeParallel)
	for _, e := range items {
		if !e.needsDescribe() {
			continue
		}
		wg.Add(1)
		go func(e *entry) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			m.describe(ctx, e, limit)
		}(e)
	}
	wg.Wait()
}

// describe 起一次进程发 describe，拿到展示名、版本与能力清单。
func (m *Manager) describe(ctx context.Context, e *entry, limit time.Duration) {
	e.mu.Lock()
	mf := e.manifest
	values := mergeScoped(e.manifest, e.values, e.shared)
	dir := e.dir
	enabled := e.enabled
	e.mu.Unlock()
	if mf == nil || !enabled || mf.Entry == "" {
		return
	}
	if mf.Kind == KindService {
		m.describeService(ctx, e, limit)
		return
	}
	timeout := mf.Timeout()
	if timeout > limit {
		timeout = limit
	}
	// 探测阶段同样注入目录：插件常把"数据目录能不能写"当成自检项。
	pathEnv, pathErr := m.pathEnv(e.id)
	if pathErr != nil {
		log.Printf("[插件] %s 的目录准备失败: %v", e.id, pathErr)
	}
	r := &Runner{Dir: dir, Entry: mf.Entry, Args: mf.Args, Timeout: timeout, Mode: mf.Kind,
		Env: append(ConfigEnv(mf.Config, values), pathEnv...), InstanceID: m.instanceID()}
	resp, stderr, err := r.Call(ctx, Request{Op: "describe"}, m.hostFor(ctx, e))
	e.noteHandshake(r)
	m.applyDescribe(e, resp, stderr, err, m.now())
}

// describeService 用常驻通道做一次 describe：先把服务拉起来（握手即验证形态），
// 再在已经建立的管道上问一次。
func (m *Manager) describeService(ctx context.Context, e *entry, limit time.Duration) {
	e.mu.Lock()
	svc := e.svc
	e.mu.Unlock()
	if svc == nil {
		return
	}
	if err := svc.Start(ctx); err != nil {
		e.mu.Lock()
		e.loaded = false
		e.descErr = err.Error()
		e.checkedAt = m.now()
		e.mu.Unlock()
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	resp, err := svc.Call(callCtx, Request{Op: "describe"})
	m.applyDescribe(e, resp, "", err, m.now())
}

// applyDescribe 把探测结论写进 entry，两种形态共用。
func (m *Manager) applyDescribe(e *entry, resp *Response, stderr string, err error, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.checkedAt = now
	switch {
	case err != nil:
		e.loaded = false
		e.descErr = err.Error()
		if s := firstLine(stderr); s != "" {
			e.descErr += " · " + s
		}
	case resp == nil:
		e.loaded = false
		e.descErr = "describe 没有返回结果"
	case !resp.OK:
		e.loaded = false
		e.descErr = strings.TrimSpace(resp.Error)
		if e.descErr == "" {
			e.descErr = "describe 返回失败"
		}
		if resp.Offline {
			e.offlineUntil = now.Add(offlineCooldown)
			e.offlineMsg = e.descErr
		}
	default:
		e.loaded = true
		e.descErr = ""
		if s := strings.TrimSpace(resp.Name); s != "" {
			e.name = s
		}
		if s := strings.TrimSpace(resp.Version); s != "" {
			e.version = s
		}
		if caps := normalizeCaps(resp.Capabilities); len(caps) > 0 {
			e.capable = caps
		}
	}
}

// reloadOne 只重建一个插件：启停、改参数、装完之后用。
func (m *Manager) reloadOne(ctx context.Context, id string) {
	// 先停旧进程：改参数往往就是改端口，旧进程不退出新端口起不来。
	if old := m.lookup(id); old != nil {
		old.mu.Lock()
		svc := old.svc
		old.mu.Unlock()
		if svc != nil {
			_ = svc.Stop()
		}
	}
	cfgs := m.configMap()
	e, ok := m.loadEntry(id, cfgs)
	if !ok {
		m.mu.Lock()
		delete(m.items, id)
		m.applied = fingerprint(cfgs)
		m.mu.Unlock()
		return
	}
	m.mu.Lock()
	if old, exists := m.items[id]; exists {
		e.state = old.state
		// 启停/改参数不该抹掉“最近探测”时间，否则界面会跳回零值。
		e.checkedAt = old.checkedAt
	}
	m.items[id] = e
	m.applied = fingerprint(cfgs)
	m.mu.Unlock()
	if e.needsDescribe() {
		m.describe(ctx, e, reloadCap)
	}
}

// hostFor 为一次调用准备宿主回调。分发器是共享的，每次调用只换上下文，
// 这样产品注册的宿主方法对所有插件一视同仁。
func (m *Manager) hostFor(ctx context.Context, e *entry) hostFunc {
	e.mu.Lock()
	var fields []host.Field
	if e.manifest != nil {
		for _, f := range e.manifest.Config {
			fields = append(fields, host.Field{Key: f.Key, Credential: f.Credential()})
		}
	}
	values := copyMap(e.values)
	state := e.state
	id := e.id
	caps := append([]string(nil), e.capable...)
	calls := append([]string(nil), e.calls...)
	e.mu.Unlock()

	m.mu.RLock()
	logf, noticef := m.logf, m.noticef
	m.mu.RUnlock()

	base := host.Call{
		PluginID:     id,
		Fields:       fields,
		Values:       values,
		Capabilities: caps,
		Calls:        calls,
		Ctx:          ctx,
		State:        state,
		Now:          m.now,
		Mask:         MaskSecret,
		Logf: func(level, msg string) {
			if logf != nil {
				logf(id, level, msg)
				return
			}
			log.Printf("[插件 %s][%s] %s", id, level, msg)
		},
		Notify: func(level, text string) {
			if noticef != nil {
				noticef(id, level, text)
			}
		},
	}
	return func(f HostFrame) HostReply {
		base.Method = f.Host
		base.FrameID = f.ID
		base.Params = f.Params
		reply := m.hosts.Handle(base)
		return toHostReply(f.ID, reply)
	}
}

// toHostReply 把分发结论组装成协议帧。帧结构与错误码属于协议，
// 留在插件包里，宿主包只管语义。
func toHostReply(id string, r host.Reply) HostReply {
	if !r.OK {
		return HostReply{V: HostProtocol, ID: id, OK: false, Error: &HostError{
			Code: r.Code, Message: r.Message, Retry: r.Retry, RetryAfter: r.RetryAfter,
		}}
	}
	raw, err := json.Marshal(r.Result)
	if err != nil {
		return HostReply{V: HostProtocol, ID: id, OK: false, Error: &HostError{
			Code: host.CodeInternal, Message: "无法序列化宿主结果: " + err.Error(),
		}}
	}
	return HostReply{V: HostProtocol, ID: id, OK: true, Result: raw}
}

// sameAsPinned 校验重装的包与固化清单里的指纹一致；清单没写指纹时视为不一致，
// 因为「平台自己重装」的前提是能证明包没换过。
func (m *Manager) sameAsPinned(id, pkgPath string) error {
	m.mu.RLock()
	set := m.guard
	m.mu.RUnlock()
	var want string
	if set != nil {
		for _, p := range set.Pins() {
			if p.Kind == "plugin" && p.ID == id {
				want = strings.ToLower(strings.TrimSpace(p.SHA256))
				break
			}
		}
	}
	if want == "" {
		return errors.New("固化清单没有登记该插件的包指纹，拒绝覆盖安装")
	}
	f, err := os.Open(pkgPath)
	if err != nil {
		return fmt.Errorf("无法读取待安装的包: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("计算包指纹失败: %w", err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		return fmt.Errorf("包指纹与固化清单不一致：期望 %s，实际 %s", want, got)
	}
	return nil
}

// info 组装对外的描述，凭据类参数只给末四位。
func (e *entry) info(now time.Time) Info {
	e.mu.Lock()
	defer e.mu.Unlock()

	info := Info{
		ID:              e.id,
		Name:            e.name,
		Version:         e.version,
		Kind:            KindOneshot,
		Container:       DefaultContainer,
		UIMode:          ModeDeclarative,
		UILayout:        DefaultLayout,
		Enabled:         e.enabled,
		Loaded:          e.loaded,
		Capable:         append([]string{}, e.capable...),
		Error:           e.descErr,
		Dir:             e.dir,
		TimeoutSec:      int(defaultTimeout / time.Second),
		CheckedAt:       e.checkedAt,
		Fields:          []FieldInfo{},
		Protected:       e.protected,
		ProtectedNote:   e.protectedNote,
		Notices:         []host.Notice{},
		ProtocolVersion: e.protocol,
		Mode:            e.mode,
		Shared:          map[string]string{},
		Instance:        map[string]string{},
	}
	if e.mode == "" && e.manifest != nil {
		info.Mode = e.manifest.Kind
	}
	if e.manifest != nil {
		info.LicenseRequired = e.manifest.License.Required
		info.LicenseFeatures = append([]string{}, e.manifest.License.Features...)
	}
	if e.name == "" {
		info.Name = e.id
	}
	if e.manifest != nil {
		mf := e.manifest
		info.Description = mf.Description
		info.Kind = mf.Kind
		info.Container = mf.Container
		info.UIMode = mf.UI.Mode
		info.UILayout = mf.UI.Layout
		info.Entry = mf.Entry
		info.TimeoutSec = mf.TimeoutSec
		if info.Name == "" || info.Name == e.id && mf.Name != "" {
			info.Name = mf.Name
		}
		if info.Version == "" {
			info.Version = mf.Version
		}
		info.Fields = make([]FieldInfo, 0, len(mf.Config))
		for _, f := range mf.Config {
			v := e.values[f.Key]
			if f.Scope == ScopeShared {
				v = e.shared[f.Key]
				if v != "" && f.Credential() {
					info.Shared[f.Key] = MaskSecret(v)
				} else if v != "" {
					info.Shared[f.Key] = v
				}
				if f.Credential() {
					v = MaskSecret(v)
				}
			} else if v != "" {
				info.Instance[f.Key] = v
				if f.Credential() {
					v = MaskSecret(v)
				}
			}
			info.Fields = append(info.Fields, FieldInfo{Field: f, Value: v})
		}
		if mf.Service != nil {
			for _, mt := range mf.Service.Mounts {
				info.Mounts = append(info.Mounts, MountInfo{Path: mt.Path, Port: mt.Port})
			}
		}
	}
	if e.svc != nil {
		e.mu.Unlock()
		st := e.svc.Status()
		e.mu.Lock()
		// 常驻插件进程报错时，把原因摆到 Error 上：界面上卡片只显示一个字段。
		if st.State == ServiceFailed && st.LastErr != "" && info.Error == "" {
			info.Error = st.LastErr
		}
		info.Service = &st
	}
	if e.loadErr != "" && info.Error == "" {
		info.Error = e.loadErr
	}
	if !e.offlineUntil.IsZero() && now.Before(e.offlineUntil) {
		info.Offline = true
		info.OfflineMsg = e.offlineMsg
	}
	if notices := e.state.Notices(); len(notices) > 0 {
		info.Notices = notices
	}
	if p, ok := e.state.Progress(); ok {
		info.Progress = &p
	}
	return info
}

// opAllowed 判断插件声明的能力能否放行这个操作。
// 没声明任何能力的老插件按「至少支持检索」处理，其余动作由插件自己报不支持。
func opAllowed(op string, capable []string) bool {
	if op == "describe" {
		return true
	}
	for _, c := range capable {
		if c == op {
			return true
		}
	}
	if len(capable) == 0 && op == "search" {
		return true
	}
	return false
}

func rawString(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func rawInt(raw json.RawMessage) int {
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0
	}
	return n
}

func copyMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// mergeScoped 把共享配置与本实例配置合成一份完整参数：共享打底、实例覆盖。
// 同一个键在两边都有值时以实例为准（清单里一个键只有一个 scope，
// 这里只是防御性地允许迁移期间两边都写着）。
func mergeScoped(mf *Manifest, instance, shared map[string]string) map[string]string {
	out := make(map[string]string, len(instance)+len(shared))
	for k, v := range shared {
		out[k] = v
	}
	for k, v := range instance {
		out[k] = v
	}
	if mf == nil {
		return out
	}
	// 清单声明了默认值而两边都没配时，用默认值补上：端口不做这件事（端口必须显式配置）。
	for _, f := range mf.Config {
		if _, ok := out[f.Key]; ok {
			continue
		}
		if f.Default != "" && !strings.HasPrefix(f.Key, "port_") {
			out[f.Key] = f.Default
		}
	}
	return out
}

// fingerprint 是插件配置的稳定指纹，用来判断配置改动是否需要重建。
func fingerprint(cfgs map[string]config.PluginConfig) string {
	ids := make([]string, 0, len(cfgs))
	for id := range cfgs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var b strings.Builder
	for _, id := range ids {
		c := cfgs[id]
		fmt.Fprintf(&b, "%s|%t|", id, c.Disabled)
		keys := make([]string, 0, len(c.Values))
		for k := range c.Values {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s=%s;", k, c.Values[k])
		}
		b.WriteByte('\n')
	}
	return b.String()
}
