// 探针插件：一次调用一个进程，用来验证握手、能力门禁与三个目录的注入。
//
// 平台每次操作起一个新进程、写一帧请求、读一帧响应，进程退出。
// 插件没有自己的 main：入口由 UnionStudioDesigner 生成，这里只写五个时态与 Handle。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/sdk"
)

// impl 是一次性插件的全部实现；时态都走 sdk.Base 的空实现。
type impl struct {
	sdk.Base
}

// Describe 回答平台内置的「说明」请求。
func (im *impl) Describe() plugin.Response {
	// 能力清单要与实际能处理的动作一致：平台按它给 op 放行。
	return plugin.Response{OK: true, Name: "探针", Version: "1.0.0",
		Capabilities: []string{"echo", "probe.write", "probe.selfdisable", "plugin.admin"}}
}

// Handle 是响应回调：平台每来一条请求调一次，返回值即响应。
func (im *impl) Handle(req plugin.Request, host *sdk.Host) plugin.Response {
	switch req.Op {
	case "describe":
		return im.Describe()
	case "echo":
		return plugin.Response{OK: true, Data: req.Args}
	case "probe.write":
		return probeWrite(host)
	case "probe.selfdisable":
		// 第三条保护路径：插件自己调宿主接口试图停用自己。
		// 受保护时会拿到 PROTECTED 与可读原因，插件应把它原样回给平台。
		if _, err := host.Call("plugin.set_enabled", map[string]any{"id": "probe", "enabled": false}); err != nil {
			return plugin.Response{OK: false, Error: err.Error()}
		}
		return plugin.Response{OK: true}
	}
	return plugin.Response{OK: false, Error: "不支持的操作: " + req.Op}
}

// probeWrite 往三个目录各写一个文件，内容是实例标识：
// 实例目录应当互不可见，共享目录应当两个实例都看得到。
func probeWrite(host *sdk.Host) plugin.Response {
	written := map[string]string{}
	for _, item := range []struct{ env, name string }{
		{plugin.EnvDataDir, "probe-data.txt"},
		{plugin.EnvTmpDir, "probe-tmp.txt"},
		{plugin.EnvSharedDir, "probe-shared.txt"},
	} {
		dir := os.Getenv(item.env)
		if dir == "" {
			return plugin.Response{OK: false, Error: "未注入 " + item.env}
		}
		path := filepath.Join(dir, item.name)
		content := os.Getenv(plugin.EnvInstanceID)
		if content == "" {
			content = "unknown"
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return plugin.Response{OK: false, Error: "写入 " + path + " 失败: " + err.Error()}
		}
		written[item.name] = path
	}
	_ = host.Log("info", fmt.Sprintf("探针完成一次写入，实例 %s", os.Getenv(plugin.EnvInstanceID)))
	return plugin.Response{OK: true, Data: mustJSON(written)}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte(`{}`)
	}
	return b
}
