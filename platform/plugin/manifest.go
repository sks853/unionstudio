// Package plugin 实现插件框架：清单解析、一次性进程调用、宿主能力与状态管理。
//
// 协议以引擎侧 docs/plugin-api.md 为唯一契约：一次调用起一个进程，
// stdin 写一行 JSON 请求，stdout 读一行 JSON 响应，插件中途可以用
// 「带 host 字段的行」回调宿主。本包只负责把这份契约落到 US 这一侧，
// 不定义任何新的帧格式。
package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 协议常量与包内上限，取值全部来自 plugin-api.md，不在这里另立标准。
const (
	// ManifestFile 是包内清单的唯一文件名。
	ManifestFile = "plugin.json"
	// ProtocolVersion 是平台发给插件的请求帧版本（请求帧的 v）。
	ProtocolVersion = 1
	// HostProtocol 是插件回调宿主时的帧版本（宿主帧的 v）。
	HostProtocol = 1

	// maxManifestBytes 是清单大小上限。
	maxManifestBytes = 1 << 20
	// defaultTimeout / minTimeout / maxTimeout 对应 timeout_sec 的缺省与夹取区间。
	defaultTimeout = 30 * time.Second
	minTimeout     = 1 * time.Second
	maxTimeout     = 600 * time.Second

	// KindOneshot 是「一次调用一个进程」：平台发一帧、插件回一帧、进程退出。
	// 没有 entry 的 oneshot 是纯页面插件（只出清单与页面，不起进程）。
	KindOneshot = "oneshot"
	// KindService 是「常驻进程」：平台托管生命周期，进程自己监听端口、
	// 自己转发，平台负责注入目录与端口、做反代、收心跳。
	KindService = "service"

	// ModeDeclarative 是清单驱动的声明式界面。
	ModeDeclarative = "declarative"
	// ModeCustom 是自带界面的插件，页面通过 /plugin/<id>/ 反代给插件自己渲染。
	ModeCustom = "custom"

	// ScopeShared 的参数属于「业务知识」：存 <shared>/config/<id>.json，所有实例共用一份。
	ScopeShared = "shared"
	// ScopeInstance 的参数属于「运行参数」：存本实例的 config.json，各实例互不影响。
	ScopeInstance = "instance"

	// DefaultContainer / DefaultLayout 是清单留空时的归属与页面。
	DefaultContainer = "hub"
	DefaultLayout    = "hub"
)

// 参数控件类型，未知类型一律按 text 处理。
const (
	FieldText     = "text"
	FieldPassword = "password"
	FieldNumber   = "number"
	FieldBool     = "bool"
	FieldSelect   = "select"
)

// Option 是 select 控件的一个候选项。
type Option struct {
	Value string `json:"value"`
	Label string `json:"label,omitempty"`
}

// Field 是清单 config 里的一项参数，平台上渲染成一个控件。
// 平台不认识它的语义，只负责收集值并以环境变量传给进程。
type Field struct {
	Key         string   `json:"key"`
	Label       string   `json:"label,omitempty"`
	Type        string   `json:"type,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Hint        string   `json:"hint,omitempty"`
	Default     string   `json:"default,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Options     []Option `json:"options,omitempty"`
	// Scope 决定这一项存哪里：shared 进共享配置（业务知识，改一次全实例生效），
	// instance 进本实例配置（运行参数，例如端口）。缺省 shared。
	Scope string `json:"scope,omitempty"`
}

// PortSpec 声明一个由用户设置、由平台注入的端口。
//
// 端口值本身是一个 scope=instance 的参数，key 固定为 port_<name>；
// 平台在保存与启动时做占用检测，插件只能从 US_PORT_<NAME> 读，不能自选。
type PortSpec struct {
	Name    string `json:"name"`
	Label   string `json:"label,omitempty"`
	Default int    `json:"default,omitempty"`
	// Protocol 是反代方式：http（默认，按 HTTP 反代）或 tcp（裸 TCP 转发）。
	Protocol string `json:"protocol,omitempty"`
}

// MountSpec 把插件端口挂到平台的一个路径上。
//
// path 是平台侧路径前缀（例如 /v1，或面板用的 /plugin/<id>）；
// port 是 PortSpec 的 name。strip 为真时转发前去掉 path 前缀。
type MountSpec struct {
	Path  string `json:"path"`
	Port  string `json:"port"`
	Strip bool   `json:"strip,omitempty"`
}

// ServiceSpec 是 kind=service 的附加声明。
type ServiceSpec struct {
	Ports []PortSpec `json:"ports,omitempty"`
	// Mounts 为空时平台只把 /plugin/<id>/ 反代到第一个 http 端口。
	Mounts []MountSpec `json:"mounts,omitempty"`
	// HeartbeatSec 是心跳超时秒数：超过它没有收到 heartbeat 帧即判定未响应。
	// 0 表示按 15 秒。
	HeartbeatSec int `json:"heartbeat_sec,omitempty"`
}

// Credential 判断这一项是不是凭据：界面上打码显示，日志里打码落盘。
// 判据与协议里 log.write 的字段名清单保持一致。
func (f Field) Credential() bool { return CredentialKey(f.Key) }

// UISection 是清单的 ui 段，决定这一项挂在哪个页面、用哪种渲染方式，
// 以及它在平台菜单栏、状态栏里占哪几个格子。
//
// 菜单栏与状态栏都是「谁声明谁出现」：没写 menus/status 的插件不占版面，
// 平台连这一条栏都不画。
type UISection struct {
	Mode   string `json:"mode"`
	Layout string `json:"layout"`
	// Menus 是菜单栏上的按钮组，side 决定靠左还是靠右。
	Menus []MenuGroup `json:"menus,omitempty"`
	// Status 是状态栏上的条目，side 同上。
	Status []StatusItem `json:"status,omitempty"`
}

// 菜单栏与状态栏的左右两侧。
const (
	SideLeft  = "left"
	SideRight = "right"
)

// MenuItem 是菜单里的一条。Children 非空表示它是个层叠菜单的头，
// 点开往下一层展开；为空则是可直接执行的动作。
type MenuItem struct {
	ID    string `json:"id,omitempty"`
	Label string `json:"label"`
	Icon  string `json:"icon,omitempty"`
	// Action 是绑定的插件动作：点击时平台以 {"op": Action} 调插件。
	Action string `json:"action,omitempty"`
	// Children 是下一层菜单。
	Children []MenuItem `json:"children,omitempty"`
}

// MenuGroup 是菜单栏上的一组按钮。Items 为空时它就是一颗普通按钮，
// 点击直接执行 Action；Items 非空时点击展开菜单。
type MenuGroup struct {
	ID     string     `json:"id,omitempty"`
	Label  string     `json:"label"`
	Icon   string     `json:"icon,omitempty"`
	Side   string     `json:"side,omitempty"`
	Action string     `json:"action,omitempty"`
	Items  []MenuItem `json:"items,omitempty"`
}

// StatusItem 是状态栏上的一格文字，可点则绑定 Action。
type StatusItem struct {
	ID     string `json:"id,omitempty"`
	Text   string `json:"text"`
	Icon   string `json:"icon,omitempty"`
	Tip    string `json:"tip,omitempty"`
	Side   string `json:"side,omitempty"`
	Action string `json:"action,omitempty"`
}

// LicenseSpec 是清单的 license 段：声明这个插件是否收费、需要哪些能力。
// 平台只负责判断「有没有有效授权」，具体校验结果在 license 包里算。
type LicenseSpec struct {
	Required bool     `json:"required"`
	Features []string `json:"features,omitempty"`
}

// Manifest 是 plugin.json 解析并归一化之后的结果。
type Manifest struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	Description string    `json:"description"`
	Kind        string    `json:"kind"`
	Container   string    `json:"container"`
	UI          UISection `json:"ui"`
	Entry       string    `json:"entry"`
	Args        []string  `json:"args"`
	TimeoutSec  int       `json:"timeout_sec"`
	// Protocol 是清单声明的业务协议版本，缺省 1。它只用于提前判断兼容性：
	// 真正的版本以插件握手行为准（插件可能被换过）。
	Protocol     int      `json:"protocol"`
	Capabilities []string `json:"capabilities"`
	// Calls 声明这个插件可以调哪些插件（宿主方法 plugin.call）。
	// 空数组表示不调别家；`*` 表示不限。调用是显式放行的，
	// 没写在这里的插件调不动——装进来的插件不该自动获得全网通行证。
	Calls   []string     `json:"calls,omitempty"`
	Config  []Field      `json:"config"`
	Service *ServiceSpec `json:"service,omitempty"`
	License LicenseSpec  `json:"license,omitempty"`
}

// Timeout 返回单次调用超时。normalize 已经夹过区间，这里再兜一次底，
// 免得有人手工构造 Manifest 绕过解析。
func (m *Manifest) Timeout() time.Duration {
	if m == nil {
		return defaultTimeout
	}
	sec := m.TimeoutSec
	if sec < int(minTimeout/time.Second) {
		sec = int(defaultTimeout / time.Second)
	}
	if sec > int(maxTimeout/time.Second) {
		sec = int(maxTimeout / time.Second)
	}
	return time.Duration(sec) * time.Second
}

// HasCapability 判断清单里是否声明了某个能力，比较前归一为小写。
func (m *Manifest) HasCapability(name string) bool {
	name = normalizeCap(name)
	if name == "" {
		return false
	}
	for _, c := range m.Capabilities {
		if c == name {
			return true
		}
	}
	return false
}

// Field 按 key 找参数项，找不到返回 false。
func (m *Manifest) Field(key string) (Field, bool) {
	for _, f := range m.Config {
		if f.Key == key {
			return f, true
		}
	}
	return Field{}, false
}

// LoadManifest 读取并校验一个插件目录里的清单。
//
// 清单不存在返回 os.ErrNotExist（调用方据此跳过该目录），
// 其余情况返回带结论的错误，原样进界面的「未加载原因」。
func LoadManifest(dir string) (*Manifest, error) {
	path := filepath.Join(dir, ManifestFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(raw) > maxManifestBytes {
		return nil, fmt.Errorf("%s 超过 %d 字节上限", ManifestFile, maxManifestBytes)
	}
	m, err := ParseManifest(raw)
	if err != nil {
		return nil, err
	}
	if err := checkEntry(dir, m); err != nil {
		return nil, err
	}
	return m, nil
}

// ParseManifest 解析清单正文并做归一化与校验，不碰文件系统。
func ParseManifest(raw []byte) (*Manifest, error) {
	raw = stripBOM(raw)
	m := &Manifest{}
	if err := json.Unmarshal(raw, m); err != nil {
		return nil, fmt.Errorf("plugin.json 不是合法 JSON: %w", err)
	}
	if err := normalizeManifest(m); err != nil {
		return nil, err
	}
	return m, nil
}

// stripBOM 去掉 UTF-8 BOM：Windows 记事本另存的 JSON 会带 BOM，
// 直接 Unmarshal 会报「invalid character 'ï'」，看起来像清单写坏了。
func stripBOM(raw []byte) []byte {
	return bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
}

func normalizeManifest(m *Manifest) error {
	m.ID = strings.TrimSpace(m.ID)
	if !validID(m.ID) {
		return fmt.Errorf("id 只能由字母、数字、_ 或 - 组成，长度 1..64，当前 %q", m.ID)
	}
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		return errors.New("name 不能为空")
	}
	m.Version = strings.TrimSpace(m.Version)
	m.Description = strings.TrimSpace(m.Description)

	m.Kind = strings.ToLower(strings.TrimSpace(m.Kind))
	if m.Kind == "" {
		m.Kind = KindOneshot
	}
	switch m.Kind {
	case KindOneshot, KindService:
	default:
		return fmt.Errorf("kind 只能是 %s 或 %s，当前 %q", KindOneshot, KindService, m.Kind)
	}

	m.Container = strings.ToLower(strings.TrimSpace(m.Container))
	if m.Container == "" {
		m.Container = DefaultContainer
	}

	// ui.mode 只有 custom 是显式可选值，其余（含拼错）按缺省的声明式处理：
	// 协议只承诺「custom 能装但本期不加载」，没承诺未知值要拒绝。
	m.UI.Mode = strings.ToLower(strings.TrimSpace(m.UI.Mode))
	if m.UI.Mode != ModeCustom {
		m.UI.Mode = ModeDeclarative
	}
	m.UI.Layout = strings.TrimSpace(m.UI.Layout)
	if m.UI.Layout == "" {
		m.UI.Layout = DefaultLayout
	}
	m.UI.Menus = normalizeMenus(m.UI.Menus)
	m.UI.Status = normalizeStatus(m.UI.Status)

	m.Entry = strings.TrimSpace(m.Entry)
	if m.Entry == "" {
		if m.Kind == KindService {
			return errors.New("kind=service 时 entry 必填")
		}
	} else if !safeRelPath(m.Entry) {
		return fmt.Errorf("entry 必须是包内相对路径，不能是绝对路径或含 .. 段: %q", m.Entry)
	}

	args := make([]string, 0, len(m.Args))
	for _, a := range m.Args {
		if a == "" {
			continue // 空项丢弃，免得进程收到一个空参数
		}
		args = append(args, a)
	}
	m.Args = args

	if m.TimeoutSec <= 0 {
		m.TimeoutSec = int(defaultTimeout / time.Second)
	}
	if m.TimeoutSec < int(minTimeout/time.Second) {
		m.TimeoutSec = int(minTimeout / time.Second)
	}
	if m.TimeoutSec > int(maxTimeout/time.Second) {
		m.TimeoutSec = int(maxTimeout / time.Second)
	}

	// 协议版本只有 1：没有协商，声明别的版本就别装，免得等到第一次调用才失败。
	if m.Protocol <= 0 {
		m.Protocol = ProtocolVersion
	}
	if m.Protocol != ProtocolVersion {
		return fmt.Errorf("plugin.json 声明 protocol=%d，本平台固定 %d", m.Protocol, ProtocolVersion)
	}

	m.Capabilities = normalizeCaps(m.Capabilities)
	m.Config = normalizeFields(m.Config)
	if err := normalizeService(m); err != nil {
		return err
	}
	return nil
}

// maxMenuDepth 是层叠菜单的最大层数：菜单栏 → 第一层 → 第二层，再多就该
// 回到插件页面里做，而不是在菜单里挖坑。
const maxMenuDepth = 3

// normalizeMenus 清掉没有文字的按钮组，并把 side 归一成 left/right。
func normalizeMenus(in []MenuGroup) []MenuGroup {
	out := make([]MenuGroup, 0, len(in))
	for _, g := range in {
		g.ID = strings.TrimSpace(g.ID)
		g.Label = strings.TrimSpace(g.Label)
		g.Icon = strings.TrimSpace(g.Icon)
		g.Action = strings.TrimSpace(g.Action)
		g.Side = normalizeSide(g.Side)
		g.Items = normalizeMenuItems(g.Items, 1)
		// 既没有动作也没有子项的组点了没反应，不如不画。
		if g.Label == "" || (g.Action == "" && len(g.Items) == 0) {
			continue
		}
		out = append(out, g)
	}
	return out
}

func normalizeMenuItems(in []MenuItem, depth int) []MenuItem {
	if depth > maxMenuDepth {
		return nil
	}
	out := make([]MenuItem, 0, len(in))
	for _, it := range in {
		it.ID = strings.TrimSpace(it.ID)
		it.Label = strings.TrimSpace(it.Label)
		it.Icon = strings.TrimSpace(it.Icon)
		it.Action = strings.TrimSpace(it.Action)
		it.Children = normalizeMenuItems(it.Children, depth+1)
		if it.Label == "" || (it.Action == "" && len(it.Children) == 0) {
			continue
		}
		out = append(out, it)
	}
	return out
}

// normalizeStatus 清掉没有文字的条目：状态栏是纯读的地方，空格子没有意义。
func normalizeStatus(in []StatusItem) []StatusItem {
	out := make([]StatusItem, 0, len(in))
	for _, st := range in {
		st.ID = strings.TrimSpace(st.ID)
		st.Text = strings.TrimSpace(st.Text)
		st.Icon = strings.TrimSpace(st.Icon)
		st.Tip = strings.TrimSpace(st.Tip)
		st.Action = strings.TrimSpace(st.Action)
		st.Side = normalizeSide(st.Side)
		if st.Text == "" {
			continue
		}
		out = append(out, st)
	}
	return out
}

func normalizeSide(side string) string {
	if strings.EqualFold(strings.TrimSpace(side), SideRight) {
		return SideRight
	}
	return SideLeft
}

// normalizeService 校验 service 段：端口名要能变成环境变量名，
// 挂载点要声明前缀且引用的端口必须存在，kind=service 至少要有一个 http 端口。
func normalizeService(m *Manifest) error {
	if m.Kind != KindService {
		if m.Service != nil && (len(m.Service.Ports) > 0 || len(m.Service.Mounts) > 0) {
			return errors.New("只有 kind=service 才能声明 service 段")
		}
		return nil
	}
	spec := m.Service
	if spec == nil {
		spec = &ServiceSpec{}
		m.Service = spec
	}
	ports := make([]PortSpec, 0, len(spec.Ports))
	seen := make(map[string]bool, len(spec.Ports))
	for _, p := range spec.Ports {
		p.Name = strings.ToLower(strings.TrimSpace(p.Name))
		if !validKey(p.Name) {
			return fmt.Errorf("service.ports 里的 name 只能是小写字母、数字、_，当前 %q", p.Name)
		}
		if seen[p.Name] {
			return fmt.Errorf("service.ports 端口名重复: %s", p.Name)
		}
		seen[p.Name] = true
		switch p.Protocol {
		case "", "http", "tcp":
			if p.Protocol == "" {
				p.Protocol = "http"
			}
		default:
			return fmt.Errorf("端口 %s 的 protocol 只能是 http 或 tcp，当前 %q", p.Name, p.Protocol)
		}
		if p.Label == "" {
			p.Label = p.Name
		}
		if p.Default < 0 || p.Default > 65535 {
			return fmt.Errorf("端口 %s 的 default 超出 0..65535", p.Name)
		}
		ports = append(ports, p)
	}
	spec.Ports = ports
	if len(ports) == 0 {
		return errors.New("kind=service 至少要声明一个端口（service.ports）")
	}

	mounts := make([]MountSpec, 0, len(spec.Mounts))
	for _, mt := range spec.Mounts {
		mt.Path = strings.TrimSpace(mt.Path)
		if !strings.HasPrefix(mt.Path, "/") {
			return fmt.Errorf("service.mounts 的 path 必须以 / 开头，当前 %q", mt.Path)
		}
		mt.Port = strings.ToLower(strings.TrimSpace(mt.Port))
		if mt.Port == "" {
			mt.Port = ports[0].Name
		}
		if !seen[mt.Port] {
			return fmt.Errorf("service.mounts 引用了不存在的端口 %q", mt.Port)
		}
		mounts = append(mounts, mt)
	}
	spec.Mounts = mounts

	if spec.HeartbeatSec <= 0 {
		spec.HeartbeatSec = 15
	}
	// 端口同时是配置项：key 固定为 port_<name>，存本实例配置。
	for _, p := range ports {
		m.Config = append(m.Config, Field{
			Key:   PortKey(p.Name),
			Label: p.Label,
			Type:  FieldNumber,
			Scope: ScopeInstance,
			Default: func() string {
				if p.Default > 0 {
					return strconv.Itoa(p.Default)
				}
				return ""
			}(),
			Placeholder: "例如 8082",
			Hint:        "由用户设置，平台检测占用；插件不从命令行自选端口",
		})
	}
	m.Config = normalizeFields(m.Config)
	return nil
}

// PortKey 是端口参数的配置键。
func PortKey(name string) string { return "port_" + strings.ToLower(strings.TrimSpace(name)) }

// PortEnv 是端口注入给插件的环境变量名：US_PORT_<NAME>（大写）。
func PortEnv(name string) string {
	return "US_PORT_" + strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(name), "-", "_"))
}

// checkEntry 确认 entry 在包内真实存在，避免「装上了但起不来」只在调用时才暴露。
func checkEntry(dir string, m *Manifest) error {
	if m.Entry == "" {
		return nil
	}
	info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(m.Entry)))
	if err != nil {
		return fmt.Errorf("entry 指向的文件不存在: %s", m.Entry)
	}
	if info.IsDir() {
		return fmt.Errorf("entry 指向的是目录而不是可执行文件: %s", m.Entry)
	}
	return nil
}

func normalizeFields(in []Field) []Field {
	out := make([]Field, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, f := range in {
		f.Key = strings.TrimSpace(f.Key)
		// 空键、非法键、重复键直接丢弃：它们没法变成合法的环境变量名。
		if !validKey(f.Key) || seen[f.Key] {
			continue
		}
		seen[f.Key] = true

		f.Type = strings.ToLower(strings.TrimSpace(f.Type))
		switch f.Type {
		case FieldText, FieldPassword, FieldNumber, FieldBool, FieldSelect:
		default:
			f.Type = FieldText
		}
		f.Options = normalizeOptions(f.Options)
		if f.Type == FieldSelect && len(f.Options) == 0 {
			f.Type = FieldText // 没有选项就没有可选项，退回文本输入
		}
		f.Label = strings.TrimSpace(f.Label)
		if f.Label == "" {
			f.Label = f.Key
		}
		f.Placeholder = strings.TrimSpace(f.Placeholder)
		f.Default = strings.TrimSpace(f.Default)
		f.Scope = strings.ToLower(strings.TrimSpace(f.Scope))
		if f.Scope != ScopeInstance {
			// 缺省与拼错都按 shared：业务知识是常态，运行参数是少数。
			f.Scope = ScopeShared
		}
		out = append(out, f)
	}
	return out
}

func normalizeOptions(in []Option) []Option {
	out := make([]Option, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, o := range in {
		o.Value = strings.TrimSpace(o.Value)
		if o.Value == "" || seen[o.Value] {
			continue
		}
		seen[o.Value] = true
		o.Label = strings.TrimSpace(o.Label)
		if o.Label == "" {
			o.Label = o.Value
		}
		out = append(out, o)
	}
	return out
}

func normalizeCaps(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, c := range in {
		c = normalizeCap(c)
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	return out
}

func normalizeCap(c string) string {
	return strings.ToLower(strings.TrimSpace(c))
}

// validID 校验插件 id：仅字母、数字、_、-，1..64 字符。
func validID(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// validKey 校验参数名：小写字母、数字、_。它同时是环境变量名的一部分。
func validKey(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
		default:
			return false
		}
	}
	return true
}

// safeRelPath 判断一段路径是否是可接受的包内相对路径：
// 不能是绝对路径、不能带盘符、不能有 .. 段。
func safeRelPath(p string) bool {
	if p == "" || strings.ContainsRune(p, 0) {
		return false
	}
	if filepath.IsAbs(p) || filepath.VolumeName(p) != "" {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return false
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return false
		}
	}
	return true
}
