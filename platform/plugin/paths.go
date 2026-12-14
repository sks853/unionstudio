package plugin

// 插件的目录与环境变量：业务知识共享、运行参数按实例。
//
// 规则（docs/plugin-api.md 与 docs/plugins.md 有同一份说明）：
//   - 插件包：<shared>/plugins/<id>/，所有实例共享，只读；
//   - 插件配置：<实例根>/config/<id>.json，按实例落盘（合并后的最终值），
//     由平台在调用/启动前写入；要跨实例生效的参数声明 scope=shared，
//     它的值仍在实例配置里按实例保存，只是各实例读到的是同一份答案；
//   - 共享数据：<shared>/<id>/，跨实例可见，插件自管；
//   - 运行态：<实例根>/{tmp,data,log}/<id>/，各实例独立。
//
// 平台自动建目录、不接管读写；插件不得在这些路径之外写文件，
// 否则两个实例（甚至两台机器上的实例）就会互相踩。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 注入给插件进程的环境变量名。
const (
	EnvTmpDir    = "US_TMP_DIR"
	EnvDataDir   = "US_DATA_DIR"
	EnvLogDir    = "US_LOG_DIR"
	EnvSharedDir = "US_SHARED_DIR"
	// EnvConfigFile 是实例配置文件的绝对路径（JSON 对象，键值对）。
	// 平台在调用/启动前按合并后的最终值写一遍；插件也可以只读，
	// 或通过宿主 config.get / config.set 走平台读写。
	EnvConfigFile = "US_CONFIG_FILE"
	// EnvPluginsDir 是全局插件池，只读。
	EnvPluginsDir = "US_PLUGINS_DIR"
	// EnvProduct 是产品身份（配置里的 product.name）。插件页面上的标题
	// 用它，而不是把自己的名字写死。
	EnvProduct = "US_PRODUCT_NAME"
	// EnvLang 是控制台当前语言（zh / en / …）。插件启动时拿到的是一份快照：
	// 用户之后切换语言，要靠宿主方法 i18n.get 再问，或者重启才换。
	EnvLang = "US_LANG"
)

// dirs 是一个插件拿到的落点，全部为绝对路径。
type dirs struct {
	Tmp        string
	Data       string
	Log        string
	Shared     string
	ConfigFile string
	Plugins    string
}

// dirsFor 计算某个插件的目录。它只算路径，不碰磁盘。
func (m *Manager) dirsFor(id string) dirs {
	m.mu.RLock()
	instance, shared := m.instance, m.shared
	m.mu.RUnlock()

	if strings.TrimSpace(instance) == "" {
		instance = filepath.Dir(m.root)
	}
	if strings.TrimSpace(shared) == "" {
		// 没有配置共享根时退化到实例内的 shared/：宁可让插件跑起来，
		// 也不要因为一个可选配置缺失就拒绝启动。app 装配时总会传入配置里的值。
		shared = filepath.Join(instance, "shared")
	}
	return dirs{
		Tmp:        filepath.Join(instance, "tmp", id),
		Data:       filepath.Join(instance, "data", id),
		Log:        filepath.Join(instance, "log", id),
		Shared:     filepath.Join(shared, id),
		ConfigFile: filepath.Join(instance, "config", id+".json"),
		Plugins:    filepath.Join(shared, "plugins"),
	}
}

// create 按 0700 建好实例侧目录，共享侧建插件目录与配置目录。
func (d dirs) create() error {
	for _, p := range []string{d.Tmp, d.Data, d.Log, d.Shared, filepath.Dir(d.ConfigFile), d.Plugins} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			return fmt.Errorf("创建目录 %s 失败: %w", p, err)
		}
	}
	return nil
}

// pathEnv 返回注入给插件进程的环境变量，并确保目录已存在。
func (m *Manager) pathEnv(id string) ([]string, error) {
	d := m.dirsFor(id)
	m.mu.RLock()
	product, lang := m.product, m.lang
	m.mu.RUnlock()
	if lang == nil {
		lang = func() string { return "" }
	}
	env := []string{
		EnvTmpDir + "=" + d.Tmp,
		EnvDataDir + "=" + d.Data,
		EnvLogDir + "=" + d.Log,
		EnvSharedDir + "=" + d.Shared,
		EnvConfigFile + "=" + d.ConfigFile,
		EnvPluginsDir + "=" + d.Plugins,
		EnvProduct + "=" + product,
	}
	if l := strings.TrimSpace(lang()); l != "" {
		env = append(env, EnvLang+"="+l)
	}
	return env, d.create()
}

// writeConfig 把合并后的最终参数写到实例配置文件：US_CONFIG_FILE 指向的
// 必须是真的能读到的文件，不能只给一条路径。只写清单声明过的键，别的键不落盘。
func (m *Manager) writeConfig(id string, fields []Field, values map[string]string) error {
	d := m.dirsFor(id)
	if err := os.MkdirAll(filepath.Dir(d.ConfigFile), 0o700); err != nil {
		return fmt.Errorf("创建配置目录 %s 失败: %w", filepath.Dir(d.ConfigFile), err)
	}
	all := make(map[string]string, len(fields))
	for _, f := range fields {
		all[f.Key] = values[f.Key]
	}
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}
	if err := os.WriteFile(d.ConfigFile, append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("写配置 %s 失败: %w", d.ConfigFile, err)
	}
	return nil
}

// Paths 返回某个插件的落点，供界面展示与排查使用。只算路径，不创建。
func (m *Manager) Paths(id string) (tmpDir, dataDir, logDir, sharedDir, configFile string) {
	d := m.dirsFor(id)
	return d.Tmp, d.Data, d.Log, d.Shared, d.ConfigFile
}

// instanceID 是注入给插件的实例标识：取实例根的最后一段目录名。
// 只用于插件日志与数据归属，不参与任何路径拼接。
func (m *Manager) instanceID() string {
	m.mu.RLock()
	instance := m.instance
	m.mu.RUnlock()
	if strings.TrimSpace(instance) == "" {
		instance = filepath.Dir(m.root)
	}
	return filepath.Base(filepath.Clean(instance))
}

// noteHandshake 把一次调用的握手结论记到插件上，供界面显示形态与协议版本。
func (e *entry) noteHandshake(r *Runner) {
	if r == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if r.Handshake.ProtocolVersion > 0 {
		e.protocol = r.Handshake.ProtocolVersion
		e.mode = r.Handshake.Mode
	}
}
