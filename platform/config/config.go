// Package config 负责平台配置的定义、校验、持久化与热加载。
//
// 设计要点：
//  1. 所有可调参数都固化在同一个 JSON 文件里，任何改动立即落盘；
//  2. 外部改动文件也会被监听并热应用；
//  3. 始终保留上一份合法配置作为缓存，外部改动非法时自动回滚到它。
//
// 平台只认识「监听、日志、下载、插件」四类字段：上游、模型、网关这类业务
// 语义属于产品（UnionStudioNode），不进平台配置，否则每个产品都要被平台
// 替它设计一遍配置面。
package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LogConfig 是运行日志的落盘行为。
//
// 这里没有"总开关"：日志是按级别说话的，开关是级别的一种退化写法，
// 而"关掉"会把 error 一起关掉——那才是真正不能丢的东西。
type LogConfig struct {
	Dir       string `json:"dir"`         // 相对配置文件所在目录；绝对路径按原样用
	MaxSizeMB int    `json:"max_size_mb"` // 单个日志文件上限，超过即滚动；0 表示不限制
	KeepDays  int    `json:"keep_days"`   // 保留天数，0 表示不清理
	// Level 是最低记录级别：debug/info/warn/error，空按 error。
	// 与 logx.ParseLevel 的取值对齐：写错一个词宁可落到最保守的 error，也不要开始丢错误。
	Level string `json:"level"`
}

// DownloadConfig 是通用下载队列的行为。
type DownloadConfig struct {
	Dir      string `json:"dir"`      // 落盘根目录，相对配置文件所在目录；插件只能写它之下的相对路径
	Parallel int    `json:"parallel"` // 同时下载数；0 表示按 2
}

// PluginConfig 是一个插件在这台机器上的选择：启用与否、以及清单参数的值。
// 插件本体在 <配置文件所在目录>/plugins/<id>/，这里只存用户在界面上做过的选择，
// 所以换一份插件包升级时参数与停用状态都还在。
type PluginConfig struct {
	ID       string            `json:"id"`
	Disabled bool              `json:"disabled,omitempty"` // 停用只改标志，插件目录与参数都保留
	Values   map[string]string `json:"values,omitempty"`   // 清单声明过的参数值
}

// UpdateConfig 是更新检查的行为。
//
// 只做全量包；不做静默自动安装，必须用户点确认。channel 先留着，
// 目前只有 stable 一个通道。
type UpdateConfig struct {
	FeedURL            string `json:"feed_url"`
	Channel            string `json:"channel"`
	AutoCheck          bool   `json:"auto_check"`
	CheckIntervalHours int    `json:"check_interval_hours"`
	// AllowInsecure 允许 http:// 或自签证书的更新源，界面上必须标注风险。
	AllowInsecure bool `json:"allow_insecure,omitempty"`
	// AllowDowngrade 允许装比当前低的版本（也要验签）。
	AllowDowngrade bool `json:"allow_downgrade,omitempty"`
}

// ProductConfig 是产品身份：组装工程（例如 UnionStudioNode）用它给自己的组合
// 起名并指定首页，平台内核因此不需要为每个产品各编一份二进制。
//
// 两者都留空时按内核默认（UnionStudio、/）。Landing 既可以是插件入口
// /plugin/<id>/——此时插件界面嵌在壳内的插件页里显示，不会整页跳到插件自己
// 的页面；也可以是平台自己的页面路径 /p/<id>。
type ProductConfig struct {
	Name    string `json:"name,omitempty"`
	Landing string `json:"landing,omitempty"`
	// Tab 是浏览器标签上的产品名。留空就用 Name：同一个浏览器开好几个产品时，
	// 标签页只写页面名（插件、日志）会分不清哪个是哪个。
	Tab string `json:"tab,omitempty"`
	// Icon 是产品图标：平台内路径（/assets/...）或 data:image/... 内联图标。
	// 每个产品给各自的一份，标签页与书签里才认得出是谁。
	Icon string `json:"icon,omitempty"`
}

// AuthConfig 是控制台登录验证。默认关闭：能力在，但不启用。
//
// 密码只以「盐 + 迭代哈希」形式落盘，配置接口读出来时这两项一律打码，
// 免得导出文件或浏览器里出现可被拖库的凭据。
type AuthConfig struct {
	Enabled    bool   `json:"enabled"`
	User       string `json:"user,omitempty"`
	PassHash   string `json:"pass_hash,omitempty"`
	Salt       string `json:"salt,omitempty"`
	SessionTTL int    `json:"session_ttl_sec,omitempty"` // 会话有效期，缺省 12 小时
	// HasPass 只出现在接口回显里：告诉界面「已经设过密码」，
	// 落盘时始终为空，避免把状态字段写进配置文件。
	HasPass bool `json:"has_password,omitempty"`
}

// Mask 返回一份可安全下发的副本：清掉哈希与盐，只留「是否已设密码」。
func (a AuthConfig) Mask() AuthConfig {
	a.HasPass = a.PassHash != "" && a.Salt != ""
	a.PassHash = ""
	a.Salt = ""
	return a
}

// Config 是落盘的完整配置。
type Config struct {
	// AdminListen 是控制台的地址。平台只有这一个监听：页面、/api、插件反代
	// 与产品路由都挂在它上面，不存在第二个对外入口。
	AdminListen string `json:"admin_listen"`
	// Lang 是这台实例的界面语言（zh / en / …）。它是插件能读到的唯一语言来源：
	// 浏览器偏好每个用户不同，插件进程无从得知，只能由平台定下来。
	// 留空表示还没选过，按请求协商，选过之后写回这里。
	Lang string `json:"lang,omitempty"`
	// Product 是产品身份（名称与首页），由组合工程写入；留空按内核默认。
	Product  ProductConfig  `json:"product,omitempty"`
	Log      LogConfig      `json:"log"`
	Download DownloadConfig `json:"download"`
	// Auth 是控制台登录验证，默认关闭。
	Auth AuthConfig `json:"auth"`
	// SharedDir 是所有实例共用的数据根，按插件 id 建子目录（<shared_dir>/<id>/）。
	// 它是唯一不落在实例根下的目录：同一个插件在 A、B 两个实例里看到的是同一份数据，
	// 这种"天生可见"不算串流。任何实例都不许删除它。
	SharedDir string `json:"shared_dir"`
	// Update 是更新检查参数。feed_url 为空表示这台机器不检查更新。
	Update UpdateConfig `json:"update"`
	// Plugins 只记插件在本机的选择，插件本体在 plugins/ 目录里。
	// 目录里没有对应插件的条目会在界面上被标为「目录缺失」，不会被自动删掉。
	Plugins []*PluginConfig `json:"plugins"`
}

// 常量约束，校验与前端提示共用。
const (
	DefaultAdminListen = "127.0.0.1:8081"
	MaxSizeMBLimit     = 1024
	MaxParallelLimit   = 16
	// SchemaVersion 是导出文件的格式版本。平台减法删掉了 upstreams /
	// queue_timeout_sec / probe_interval_sec / recent，属于删字段，因此从 1 升到 2。
	SchemaVersion = 2
)

// DefaultSharedDir 返回共享数据根的默认值。
//
// 优先级：环境变量 US_SHARED_DIR > <用户主目录>/.unionstudio/shared。
// 这里不写死任何盘符：换机器、换系统后默认值仍然可用；要固定到某个具体位置
// （例如跨工程共用的 D:\...\.unionstudio）就在配置里显式写 shared_dir。
func DefaultSharedDir() string {
	if v := strings.TrimSpace(os.Getenv("US_SHARED_DIR")); v != "" {
		return v
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".unionstudio", "shared")
	}
	return filepath.Join(".unionstudio", "shared")
}

// DefaultSessionTTL 是登录会话的默认有效期。
const DefaultSessionTTL = 12 * time.Hour

// Default 返回一份空配置的默认值。
func Default() *Config {
	return &Config{
		AdminListen: DefaultAdminListen,
		SharedDir:   DefaultSharedDir(),
		Log: LogConfig{
			Dir:      "logs",
			KeepDays: 7,
			Level:    "error",
		},
		Download: DownloadConfig{
			Dir:      "downloads",
			Parallel: 2,
		},
		Auth: AuthConfig{
			Enabled:    false,
			SessionTTL: int(DefaultSessionTTL / time.Second),
		},
		Plugins: []*PluginConfig{},
		Update: UpdateConfig{
			Channel:            "stable",
			AutoCheck:          true,
			CheckIntervalHours: 24,
		},
	}
}

// ApplyDefaults 补齐缺失字段，让老配置文件能平滑升级。
func ApplyDefaults(c *Config) {
	if c.AdminListen == "" {
		c.AdminListen = DefaultAdminListen
	}
	if c.Log.Dir == "" {
		c.Log.Dir = "logs"
	}
	// 级别归一：空串回落 error（与 Default、logx.ParseLevel、settings.levelOf 同一口径），
	// 其余转小写，避免大小写或首尾空格把校验卡住。缺级别的老配置宁可少记流水，不可漏掉出错。
	if lv := strings.TrimSpace(c.Log.Level); lv == "" {
		c.Log.Level = "error"
	} else {
		c.Log.Level = strings.ToLower(lv)
	}
	if c.Download.Dir == "" {
		c.Download.Dir = "downloads"
	}
	if c.Download.Parallel <= 0 {
		c.Download.Parallel = 2
	}
	if strings.TrimSpace(c.SharedDir) == "" {
		c.SharedDir = DefaultSharedDir()
	}
	if strings.TrimSpace(c.Update.Channel) == "" {
		c.Update.Channel = "stable"
	}
	if c.Auth.SessionTTL <= 0 {
		c.Auth.SessionTTL = int(DefaultSessionTTL / time.Second)
	}
	c.Auth.User = strings.TrimSpace(c.Auth.User)
	c.Product.Name = strings.TrimSpace(c.Product.Name)
	c.Product.Landing = strings.TrimSpace(c.Product.Landing)
	if c.Update.CheckIntervalHours <= 0 {
		c.Update.CheckIntervalHours = 24
	}
	c.Plugins = normalizePlugins(c.Plugins)
}

// normalizePlugins 丢掉空条目并逐个归一，返回新切片（不与原切片共享底层数组）。
func normalizePlugins(in []*PluginConfig) []*PluginConfig {
	out := make([]*PluginConfig, 0, len(in))
	for _, p := range in {
		if p == nil {
			continue
		}
		cp := *p
		cp.ID = strings.TrimSpace(cp.ID)
		if cp.ID == "" {
			continue
		}
		if cp.Values != nil {
			vs := make(map[string]string, len(cp.Values))
			for k, v := range cp.Values {
				k = strings.TrimSpace(k)
				if k == "" {
					continue
				}
				vs[k] = v
			}
			cp.Values = vs
		}
		out = append(out, &cp)
	}
	return out
}

// Validate 检查整份配置是否合法。
func Validate(c *Config) error {
	if err := validateAddr("admin_listen", c.AdminListen); err != nil {
		return err
	}
	if c.Auth.Enabled {
		if c.Auth.User == "" {
			return errors.New("开启登录验证时 auth.user 不能为空")
		}
		if c.Auth.PassHash == "" || c.Auth.Salt == "" {
			return errors.New("开启登录验证时必须先设置密码")
		}
		if c.Auth.SessionTTL < 60 || c.Auth.SessionTTL > 30*24*3600 {
			return fmt.Errorf("auth.session_ttl_sec 必须在 60..%d 之间", 30*24*3600)
		}
	}
	if strings.TrimSpace(c.Log.Dir) == "" {
		return errors.New("log.dir 不能为空")
	}
	if c.Log.MaxSizeMB < 0 || c.Log.MaxSizeMB > MaxSizeMBLimit {
		return fmt.Errorf("log.max_size_mb 必须在 0..%d 之间（0 表示不限制），当前 %d", MaxSizeMBLimit, c.Log.MaxSizeMB)
	}
	if c.Log.KeepDays < 0 || c.Log.KeepDays > 3650 {
		return fmt.Errorf("log.keep_days 必须在 0..3650 之间，当前 %d", c.Log.KeepDays)
	}
	switch c.Log.Level {
	case "", "debug", "info", "warn", "error", "warning":
		// warning 是 warn 的常见写法，与 logx.ParseLevel 一样一并接受。
	default:
		return fmt.Errorf("log.level 只能是 debug/info/warn/error，当前 %q", c.Log.Level)
	}
	if strings.TrimSpace(c.Download.Dir) == "" {
		return errors.New("download.dir 不能为空")
	}
	if c.Download.Parallel < 0 || c.Download.Parallel > MaxParallelLimit {
		return fmt.Errorf("download.parallel 必须在 0..%d 之间（0 表示按默认 2），当前 %d", MaxParallelLimit, c.Download.Parallel)
	}
	if strings.TrimSpace(c.SharedDir) == "" {
		return errors.New("shared_dir 不能为空")
	}
	// 首页只能是平台自己的路径：写完整 URL 会把浏览器带到内核管不到的地方。
	if l := strings.TrimSpace(c.Product.Landing); l != "" && !strings.HasPrefix(l, "/") {
		return fmt.Errorf("product.landing 必须是平台内的路径（以 / 开头），当前 %q", l)
	}
	// 图标要么是平台内路径，要么是内联的 data:image/...：外链图标等于让
	// 浏览器去第三方取图，控制台就不再是自洽的一页了。
	if ic := strings.TrimSpace(c.Product.Icon); ic != "" &&
		!strings.HasPrefix(ic, "/") && !strings.HasPrefix(strings.ToLower(ic), "data:image/") {
		return fmt.Errorf("product.icon 必须是平台内路径（以 / 开头）或 data:image/... 图标，当前 %q", ic)
	}
	// 更新源只允许 https：更新包里是可执行的平台本体，明文或自签证书
	// 等于把替换权交给链路上的任何人。
	if u := strings.TrimSpace(c.Update.FeedURL); u != "" {
		if !c.Update.AllowInsecure && !strings.HasPrefix(strings.ToLower(u), "https://") {
			return fmt.Errorf("update.feed_url 只允许 https://（当前 %q）；确实要用 http 请显式打开 update.allow_insecure", u)
		}
	}
	if c.Update.CheckIntervalHours < 1 || c.Update.CheckIntervalHours > 168 {
		return fmt.Errorf("update.check_interval_hours 必须在 1..168 之间，当前 %d", c.Update.CheckIntervalHours)
	}
	// 插件条目的 id 同时是目录名与接口参数，不能为空也不能重复。
	seen := map[string]bool{}
	for i, p := range c.Plugins {
		if p == nil {
			return fmt.Errorf("plugins[%d] 为空", i)
		}
		if strings.TrimSpace(p.ID) == "" {
			return fmt.Errorf("plugins[%d]: id 不能为空", i)
		}
		if len(p.ID) > 64 {
			return fmt.Errorf("plugins[%d]: id 超过 64 字符", i)
		}
		if seen[p.ID] {
			return fmt.Errorf("插件 id 重复: %s", p.ID)
		}
		seen[p.ID] = true
	}
	return nil
}

// validateAddr 校验 host:port 形式，两个监听字段共用。
func validateAddr(field, v string) error {
	_, port, err := net.SplitHostPort(strings.TrimSpace(v))
	if err != nil {
		return fmt.Errorf("%s 不是合法的 host:port: %q", field, v)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("%s 端口非法: %q", field, port)
	}
	return nil
}

// stripBOM 去掉 UTF-8 BOM。Windows 记事本另存的 JSON 会带 BOM，
// 直接 Unmarshal 会报「invalid character 'ï'」，看起来像配置坏了。
func stripBOM(raw []byte) []byte {
	return bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
}

// Store 持有内存中的配置，并在改动后落盘。
type Store struct {
	mu        sync.RWMutex
	path      string
	cfg       *Config
	lastValid *Config  // 配置缓存：上一份通过校验的配置
	fileHash  [32]byte // 最近一次读写的内容指纹，用来识别自身写入与外部改动
	lastErr   string
	lastErrAt time.Time

	listeners []func(*Config, error)
}

// Load 读取配置；文件不存在时写入一份默认配置。
//
// 路径先转绝对：插件池、下载、日志、插件运行态都从配置文件所在目录派生，
// 而插件进程的工作目录是它自己的安装目录。路径一旦是相对的，同一个
// data/<id> 在内核里和在插件里会指向两个不同的地方。
func Load(path string) (*Store, error) {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	s := &Store{path: path, cfg: Default(), lastValid: Default()}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	cfg := Default()
	if err := json.Unmarshal(stripBOM(raw), cfg); err != nil {
		return nil, fmt.Errorf("配置解析失败: %w", err)
	}
	ApplyDefaults(cfg)
	if err := Validate(cfg); err != nil {
		return nil, fmt.Errorf("配置校验失败: %w", err)
	}
	s.cfg = cfg
	s.lastValid = clone(cfg)
	s.fileHash = sha256.Sum256(raw)
	return s, nil
}

// Path 返回配置文件路径。
func (s *Store) Path() string { return s.path }

// Dir 返回配置文件所在目录。插件目录、下载目录、固化清单都相对它解析，
// 这样搬机器时整个目录一起拷走即可。
func (s *Store) Dir() string { return filepath.Dir(s.path) }

// Snapshot 返回配置的深拷贝，供只读使用。
func (s *Store) Snapshot() *Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.cfg)
}

// LastError 返回最近一次被拒绝的外部改动。
func (s *Store) LastError() (string, time.Time) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastErr, s.lastErrAt
}

// OnChange 注册配置变更回调，会在热加载成功或回滚后触发。
func (s *Store) OnChange(fn func(*Config, error)) {
	s.mu.Lock()
	s.listeners = append(s.listeners, fn)
	s.mu.Unlock()
}

// PluginConfigs 返回插件配置的深拷贝，调用方可以随意改。
func (s *Store) PluginConfigs() []*PluginConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clonePlugins(s.cfg.Plugins)
}

// PluginConfig 按 id 取一个插件配置；没有返回空值与 false。
func (s *Store) PluginConfig(id string) (PluginConfig, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.cfg.Plugins {
		if p.ID == id {
			return *clonePlugin(p), true
		}
	}
	return PluginConfig{}, false
}

// PutPlugin 新增或按 id 覆盖一个插件配置，并落盘。
func (s *Store) PutPlugin(p PluginConfig) error {
	cp := clonePlugin(&p)
	cp.ID = strings.TrimSpace(cp.ID)
	if cp.ID == "" {
		return errors.New("插件 id 不能为空")
	}
	if len(cp.ID) > 64 {
		return fmt.Errorf("插件 id 超过 64 字符: %s", cp.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := clone(s.cfg)
	for i, old := range s.cfg.Plugins {
		if old.ID == cp.ID {
			s.cfg.Plugins[i] = cp
			return s.saveOrRestore(prev)
		}
	}
	s.cfg.Plugins = append(s.cfg.Plugins, cp)
	return s.saveOrRestore(prev)
}

// DeletePlugin 按 id 摘掉插件配置，并落盘。
// 只动配置，不碰插件目录——目录的删除由插件管理器负责。
func (s *Store) DeletePlugin(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := clone(s.cfg)
	out := make([]*PluginConfig, 0, len(s.cfg.Plugins))
	found := false
	for _, p := range s.cfg.Plugins {
		if p.ID == id {
			found = true
			continue
		}
		out = append(out, p)
	}
	if !found {
		return fmt.Errorf("插件配置不存在: %s", id)
	}
	s.cfg.Plugins = out
	return s.saveOrRestore(prev)
}

// SetLang 记下这台实例的界面语言并落盘。只做长度与字符校验：
// 平台不掌握"有哪些语言"，那是渲染器的事，越权判断只会挡住产品自定义语言。
func (s *Store) SetLang(lang string) error {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if lang != "" && (len(lang) > 16 || strings.ContainsAny(lang, " \t\n/\\")) {
		return fmt.Errorf("语言标识不合法: %s", lang)
	}
	s.mu.Lock()
	if s.cfg.Lang == lang {
		s.mu.Unlock()
		return nil
	}
	prev := clone(s.cfg)
	s.cfg.Lang = lang
	err := s.saveOrRestore(prev)
	next := s.cfg
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.fire(next)
	return nil
}

// Replace 用一份新配置整体替换当前配置，校验通过后落盘。
func (s *Store) Replace(cfg *Config) error {
	next := clone(cfg)
	ApplyDefaults(next)
	if err := Validate(next); err != nil {
		return err
	}
	s.mu.Lock()
	prev := clone(s.cfg)
	s.cfg = next
	err := s.saveOrRestore(prev)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.fire(next)
	return nil
}

// saveOrRestore 落盘失败时把内存配置退回改动前，避免「内存说改了、文件没改」。
func (s *Store) saveOrRestore(prev *Config) error {
	if err := s.saveLocked(); err != nil {
		s.cfg = prev
		return err
	}
	return nil
}

// fire 通知所有监听者，回调在锁外执行。
func (s *Store) fire(c *Config) {
	s.mu.RLock()
	ls := append([]func(*Config, error){}, s.listeners...)
	s.mu.RUnlock()
	for _, fn := range ls {
		fn(clone(c), nil)
	}
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if dir := filepath.Dir(s.path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := replaceFile(tmp, s.path); err != nil {
		_ = os.Remove(tmp) // 别把半成品留在目录里
		return err
	}
	s.fileHash = sha256.Sum256(raw)
	s.lastValid = clone(s.cfg)
	// 自己成功写盘后，之前的非法改动告警就算处理完了。
	s.lastErr = ""
	s.lastErrAt = time.Time{}
	return nil
}

// Watch 开始监听配置文件的外部改动。interval 为轮询间隔。
func (s *Store) Watch(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.reloadIfChanged()
			}
		}
	}()
}

func (s *Store) reloadIfChanged() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.reject(errors.New("配置文件被删除"))
		}
		return
	}
	h := sha256.Sum256(raw)
	s.mu.RLock()
	same := h == s.fileHash
	s.mu.RUnlock()
	if same {
		return
	}

	next := Default()
	if err := json.Unmarshal(stripBOM(raw), next); err != nil {
		s.reject(fmt.Errorf("配置语法错误: %w", err))
		return
	}
	ApplyDefaults(next)
	if err := Validate(next); err != nil {
		s.reject(err)
		return
	}

	s.mu.Lock()
	s.cfg = next
	s.lastValid = clone(next)
	s.fileHash = h
	s.lastErr = ""
	s.lastErrAt = time.Time{}
	listeners := append([]func(*Config, error){}, s.listeners...)
	s.mu.Unlock()

	log.Printf("[配置] 外部改动已生效")
	for _, fn := range listeners {
		fn(clone(next), nil)
	}
}

// reject 丢弃非法的外部改动，并把文件写回上一份合法配置。
func (s *Store) reject(cause error) {
	s.mu.Lock()
	// 同样的错误反复出现（例如文件一直被写坏、又写不回去）就只记一次，
	// 否则每秒一条日志会把日志文件刷满。
	repeated := s.lastErr == cause.Error()
	restore := clone(s.lastValid)
	raw, err := json.MarshalIndent(restore, "", "  ")
	if err != nil {
		s.mu.Unlock()
		return
	}
	raw = append(raw, '\n')
	s.cfg = restore
	s.fileHash = sha256.Sum256(raw)
	s.lastErr = cause.Error()
	s.lastErrAt = time.Now()
	listeners := append([]func(*Config, error){}, s.listeners...)
	s.mu.Unlock()

	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		if !repeated {
			log.Printf("[配置] 非法改动已拒绝（%v），但回写失败: %v", cause, err)
		}
		return
	}
	if err := replaceFile(tmp, s.path); err != nil {
		if !repeated {
			log.Printf("[配置] 非法改动已拒绝（%v），但回写失败: %v", cause, err)
		}
		return
	}
	if !repeated {
		log.Printf("[配置] 非法改动已拒绝（%v），已回滚到上一份合法配置", cause)
	}
	for _, fn := range listeners {
		fn(clone(restore), cause)
	}
}

// replaceFile 原子替换目标文件。
// Windows 上 os.Rename 覆盖已存在文件时，若杀毒软件或索引服务短暂持有目标
// 文件句柄，会返回 "Access is denied"，因此这里退避重试若干次。
func replaceFile(tmp, dst string) error {
	var err error
	for i := 0; i < 10; i++ {
		if err = os.Rename(tmp, dst); err == nil {
			return nil
		}
		time.Sleep(time.Duration(20*(i+1)) * time.Millisecond)
	}
	return err
}

func clone(c *Config) *Config {
	if c == nil {
		return Default()
	}
	out := *c
	out.Plugins = clonePlugins(c.Plugins)
	return &out
}

// clonePlugins 深拷贝插件配置切片，values 不与原对象共享。
func clonePlugins(in []*PluginConfig) []*PluginConfig {
	out := make([]*PluginConfig, 0, len(in))
	for _, p := range in {
		if p == nil {
			continue
		}
		out = append(out, clonePlugin(p))
	}
	return out
}

func clonePlugin(p *PluginConfig) *PluginConfig {
	if p == nil {
		return nil
	}
	cp := *p
	if p.Values != nil {
		vs := make(map[string]string, len(p.Values))
		for k, v := range p.Values {
			vs[k] = v
		}
		cp.Values = vs
	}
	return &cp
}
