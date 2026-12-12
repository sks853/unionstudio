package plugin

// 共享配置：<shared>/config/<id>.json。
//
// 这一层放「业务知识」——上游表、模型清单、密钥、路由规则。它不属于任何一个
// 实例：改一次，同一台机器上所有实例同时生效；插件进程通过 US_CONFIG_FILE
// 拿到它的绝对路径，也可以走宿主 config.get 读。
//
// 文件格式就是一个扁平 JSON 对象 {"key":"value"}，只存清单声明过的键的值；
// 插件想存结构化数据就自己往 <shared>/<id>/ 里写，那是插件自管的数据目录。

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// sharedStore 是一个共享配置目录的读写器。
type sharedStore struct {
	dir string
}

// pathOf 返回某个插件的共享配置文件路径。
func (s sharedStore) pathOf(id string) string {
	return filepath.Join(s.dir, id+".json")
}

// load 读一个插件的共享配置。文件不存在返回空表而不是错误：
// 插件刚装上时本来就没有配置。
func (s sharedStore) load(id string) (map[string]string, error) {
	raw, err := os.ReadFile(s.pathOf(id))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return map[string]string{}, fmt.Errorf("读取共享配置失败: %w", err)
	}
	raw = stripBOM(raw)
	out := map[string]string{}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]string{}, fmt.Errorf("共享配置 %s 不是合法 JSON 对象: %w", s.pathOf(id), err)
	}
	return out, nil
}

// save 原子写回一个插件的共享配置。
func (s sharedStore) save(id string, values map[string]string) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("创建共享配置目录失败: %w", err)
	}
	if values == nil {
		values = map[string]string{}
	}
	raw, err := json.MarshalIndent(values, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	path := s.pathOf(id)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("写入共享配置失败: %w", err)
	}
	if err := renameRetry(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("替换共享配置失败: %w", err)
	}
	return nil
}

// fingerprint 是共享配置的稳定指纹，用来判断外部改动是否需要重建插件。
func (s sharedStore) fingerprint(id string) string {
	values, err := s.load(id)
	if err != nil {
		return "err:" + err.Error()
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(values[k])
		b.WriteByte(';')
	}
	return b.String()
}
