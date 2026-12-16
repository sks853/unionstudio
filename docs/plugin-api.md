# 插件 API 契约（v1）

本篇规定插件进程与平台内核之间的协议、帧格式、环境变量与 Go SDK。协议固定为 v1，不提供旧版本兼容；传输固定 `stdio`，帧编码固定 `json-frames`。

## 1. 协议总览

平台每次调用插件都拉起一个子进程，通过子进程的 `stdin` / `stdout` 交换一行一个 JSON 的帧。两种形态：

- `oneshot`：一次调用一个进程，平台发一帧请求、插件回一帧响应，进程退出。
- `service`：常驻进程，由平台托管生命周期，进程自己监听端口、自己转发；平台注入目录与端口、做反代、用心跳判定健康。

插件清单（`plugin.json`）里的 `kind` 必须与握手帧申报的 `Mode` 一致，规则见 [plugins.md](plugins.md)。

## 2. 握手

### 2.1 注入的环境变量

平台在拉起插件进程前注入以下环境变量，插件必须逐个读取并校验：

| 变量 | 含义 |
| --- | --- |
| `US_MAGIC_COOKIE` | 防误启动的固定契约值，固定为 `unionstudio-plugin-v1`；插件校验不通过就输出拒绝帧并退出 |
| `US_TRANSPORT` | 传输方式，固定 `stdio` |
| `US_INSTANCE_ID` | 实例标识，只用于日志与数据归属，可选；为空时平台不注入 |
| `US_TMP_DIR` | 本实例临时目录 `<instance>/tmp/<id>` |
| `US_DATA_DIR` | 本实例数据目录 `<instance>/data/<id>` |
| `US_LOG_DIR` | 本实例日志目录 `<instance>/log/<id>` |
| `US_SHARED_DIR` | 插件共享数据目录 `<shared>/<id>`，跨实例可见 |
| `US_CONFIG_FILE` | 本实例配置文件绝对路径 `<instance>/config/<id>.json`，扁平 `{"key":"value"}`，平台在每次调用/启动前按合并值写入 |
| `US_PLUGINS_DIR` | 全局插件池只读目录 `<shared>/plugins` |
| `US_LANG` | 当前界面语言（`zh`/`en`/`ru`/`fr`/`de`/`ja`/`ko`），启动时注入 |
| `US_PORT_<NAME>` | 端口值，`<NAME>` 为清单端口名大写、`-` 转 `_`；插件只能读，不能自选端口 |

清单声明的参数另外通过 `HUB_CFG_<KEY>`（键名大写）逐项注入，整包 JSON 放在 `HUB_CONFIG`；清单里有名为 `token` 的键时，额外注入 `HUB_TOKEN`。只注入清单声明过的键。

### 2.2 握手帧

插件 `stdout` 的第一行必须是握手 JSON：

```json
{"CoreProtocolVersion":1,"ProtocolVersion":1,"Network":"stdio","Protocol":"json-frames","Mode":"oneshot"}
```

`Mode` 取值 `oneshot` 或 `service`，必须与清单 `kind` 一致。

校验规则：

- 第一行不是握手帧即判定「不是本平台的插件」并拒绝加载，不做降级解析。
- `CoreProtocolVersion`、`ProtocolVersion` 必须为 `1`；`Network` 必须为 `stdio`；`Protocol` 必须为 `json-frames`；`Mode` 必须为 `oneshot` / `service`。
- `Mode` 与清单 `kind` 不一致直接拒绝启动。
- Cookie 校验失败时，插件输出拒绝帧 `{"Error":"bad magic cookie"}` 并以退出码 `3` 结束；其它拒绝帧形如 `{"Error":"<原因>"}`。

## 3. 业务帧

### 3.1 请求帧（平台 → 插件，`stdin` 一行）

```json
{"v":1,"id":"q1","op":"describe","args":{}}
```

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `v` | number | 协议版本，固定 `1` |
| `id` | string | 常驻插件用于把响应配回请求；`oneshot` 留空 |
| `op` | string | 操作名；内置操作 `describe` / `search` / `files` / `resolve` / `detail` / `siblings` / `logo`，其余为自定义动作 |
| `query` | string | 检索词 |
| `page` | number | 页码 |
| `size` | number | 每页条数 |
| `repo` | string | 仓库标识 |
| `file` | string | 文件标识 |
| `owner` | string | 所有者 |
| `args` | object | 自定义动作的自定义参数，平台不解释 |

### 3.2 响应帧（插件 → 平台，`stdout` 一行）

```json
{"id":"q1","ok":true,"data":{}}
```

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | string | 回填请求帧的 `id`，常驻插件必须回填 |
| `ok` | bool | 是否成功 |
| `error` | string | 失败原因，`ok=false` 时给出 |
| `offline` | bool | 自报连不上上游 |
| `name` | string | 展示名（`describe` 回传） |
| `version` | string | 版本（`describe` 回传） |
| `capabilities` | string[] | 能力清单（`describe` 回传） |
| `data` | raw | 自定义载荷 |
| `models` / `files` / `detail` / `siblings` / `url` / `headers` / `size` / `total` / `logo` | raw | 内置操作对应的载荷，平台透传不解释内部结构 |

### 3.3 平台回调帧（插件 → 平台，`stdout` 一行）

插件需要回调平台方法时输出一行带非空 `host` 字段的帧：

```json
{"v":1,"id":"h1","host":"log.write","params":{"level":"info","msg":"probe 完成"}}
```

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `v` | number | 回调帧版本，固定 `1` |
| `id` | string | 本次调用的序号标识 |
| `host` | string | 平台方法名，见第 4 节 |
| `params` | raw | 方法参数对象 |

### 3.4 平台回复帧（平台 → 插件，`stdin` 一行）

```json
{"v":1,"id":"h1","ok":true,"result":{}}
```

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `v` | number | 回调帧版本，固定 `1` |
| `id` | string | 回填回调帧的 `id` |
| `ok` | bool | 调用是否成功 |
| `result` | raw | 成功结果 |
| `error` | object | 失败时为 `{"code","message","retry","retry_after"}` |

### 3.5 事件帧（常驻插件 → 平台，`stdout` 一行）

```json
{"event":"heartbeat","connections":0,"jobs":0}
```

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `event` | string | 目前唯一取值 `heartbeat` |
| `connections` | number | 当前连接数 |
| `jobs` | number | 当前在跑作业数 |
| `note` | string | 备注 |

常驻插件每 5 秒自动上报一次心跳。平台按清单 `service.heartbeat_sec`（缺省 15 秒）判定：超时未收到心跳，常驻状态置为 `failed`。

### 3.6 帧大小上限

- 单行 16 MB；`oneshot` 单次调用 `stdout` 总量 64 MB；stderr 保留前 64 KB。

## 4. 平台方法清单

| 方法 | 参数 | 说明 |
| --- | --- | --- |
| `log.write` | `level`, `msg`, 可选 `fields` | 写平台日志；凭据类字段名自动打码 |
| `notify` | `level`, `text` | 发一条通知；每分钟 10 条上限，超限回 `RATE_LIMITED` |
| `progress.report` | `phase`, `done`, `total` | 上报最近一次进度，仅用于展示 |
| `config.get` | 无 | 回传本清单声明参数的当前值 |
| `secret.get` | `key` | 取清单里声明为凭据的参数值；未声明回 `NOT_FOUND` |
| `download.enqueue` | `url`, `dest`, `sha256`, `size` | 入队一个下载任务，落盘被沙箱限制在本插件目录内 |
| `download.status` | `id` | 查一个下载任务；别家任务不可见 |
| `download.list` | 无 | 列出本插件的下载任务 |
| `download.cancel` | `id` | 取消一个下载任务 |
| `plugin.set_enabled` | `id`, `enabled` | 改其它插件启停；必须声明 `plugin.admin` 能力 |
| `plugin.remove` | `id` | 移除其它插件；必须声明 `plugin.admin` 能力；受保护项回 `PROTECTED` |
| `i18n.get` | 无 | 回 `{lang, languages}`：当前界面语言与本实例可选的七种语言 |

未注册的方法回 `UNSUPPORTED`。平台错误码：`UNSUPPORTED` / `BAD_PARAMS` / `NOT_FOUND` / `RATE_LIMITED` / `FORBIDDEN` / `PROTECTED` / `INTERNAL`。

界面语言是平台固定能力：语言选择器在每个产品的设置页都在，不会因为某个产品只写中文而消失。插件可以不翻译，平台按中文兜底显示，但语言值始终可读——启动时看 `US_LANG`，运行中看反代头 `X-UnionStudio-Lang`，或调 `i18n.get` 取最新值。三者在同一次切换后一致：切换语言即落盘为实例语言，之后的请求都带新值。

## 5. Go SDK

SDK 位于 `platform/plugin/sdk`，插件作者不用手写协议。

### 5.1 入口

| 函数 | 说明 |
| --- | --- |
| `sdk.Run(p Plugin)` | 一次性形态：握手 → 逐条处理请求 → 退出 |
| `sdk.RunService(p Plugin)` | 常驻形态：握手 → `Start` → 常驻循环并自动心跳 → `Stop` |
| `sdk.Serve(h Handler)` / `sdk.ServeService(h Handler)` | 只要一个处理函数的简写，等价于把函数包成插件对象 |
| `sdk.ServeIO(in, out, h, mode)` | 可测试实现：替换输入输出，返回退出码；`mode` 为 `oneshot` / `service` |

`Handler` 类型为 `func(req plugin.Request, host *sdk.Host) plugin.Response`。

用设计器建工程时，入口文件由设计器生成并每次构建重写，里面就是 `sdk.Run` / `sdk.RunService`；作者不写 `main`，也不拼协议。

### 5.2 插件对象

| 接口 | 方法 | 说明 |
| --- | --- | --- |
| `Plugin` | `Handle(req, host) plugin.Response` | 必实现：每条请求调一次，返回值即响应帧 |
| `Lifecycle` | `Create` / `Start` / `Stop` / `Destroy` / `Heartbeat` | 五个时态，按 create → start →（运行）→ stop → destroy 顺序调用 |
| `Describer` | `Describe() plugin.Response` | 可选：实现后由 SDK 直接应答 `describe`，不必在 `Handle` 里分支 |
| `Base` | 五个时态的空实现 | 嵌进插件结构体，只覆盖用得上的回调 |

### 5.3 `Host` 方法

| 方法 | 说明 |
| --- | --- |
| `host.Call(method, params)` | 调用一个平台方法，返回 `result` 原文；30 秒等不到回复超时 |
| `host.Log(level, msg)` | 等价 `log.write` |
| `host.Notify(text)` | 等价 `notify` |
| `host.Secret(key)` | 等价 `secret.get` |

### 5.4 连接与作业计数

常驻插件在连接建立 / 关闭时调用 `sdk.ConnOpened()` / `sdk.ConnClosed()`，用 `sdk.SetJobs(n)` 设置当前作业数；计数随心跳上报给平台。

常驻形态由单一读循环 dispatch，`Host.Call` 走 channel 配对；`oneshot` 形态的平台回复由调用方在同一条 `stdin` 上同步读取。

## 6. 最小示例

一次性插件（入口由设计器生成，这里只写业务）：

```go
package main

import (
    "unionstudio/platform/plugin"
    "unionstudio/platform/plugin/sdk"
)

type impl struct{ sdk.Base }

func (i *impl) Describe() plugin.Response {
    return plugin.Response{OK: true, Name: "探针", Version: "1.0.0", Capabilities: []string{"echo"}}
}

func (i *impl) Handle(req plugin.Request, host *sdk.Host) plugin.Response {
    if req.Op == "echo" {
        return plugin.Response{OK: true, Data: req.Args}
    }
    return plugin.Response{OK: false, Error: "不支持的操作: " + req.Op}
}

func main() { sdk.Run(&impl{}) }
```

常驻插件：从 `US_PORT_<NAME>` 读端口，监听回环，入口用 `sdk.RunService(&impl{})`，参考 `examples/echo-service/main.go`。

## 7. 清单 `ui` 段的菜单栏与状态栏

平台有两条属于插件的栏位：页头下面的**菜单栏**、贴底的**状态栏**。谁声明谁出现，
没写 `menus` / `status` 的插件不占版面，两条栏都不会被画出来。

```json
"ui": {
  "mode": "custom",
  "menus": [
    { "label": "上游", "side": "left", "items": [
        { "label": "新建上游", "icon": "＋", "action": "upstream.add" },
        { "label": "分组", "children": [
            { "label": "按模型", "action": "group.model" },
            { "label": "按权重", "action": "group.weight" } ] } ] },
    { "label": "清空", "side": "right", "action": "recent.clear" }
  ],
  "status": [
    { "text": "上游 0/0", "side": "left" },
    { "text": "v0.14.3", "side": "right", "tip": "版本" }
  ]
}
```

- `side` 取 `left` 或 `right`，缺省靠左。
- 带 `items` 的组是菜单：点击展开，隔一层就多一层 `children`（最多三层）。
  不带 `items` 的组就是一颗普通按钮，点击直接执行 `action`。
- `action` 是插件自己的动作名：点下去平台发 `POST /api/plugins/<id>/op`，
  请求体 `{"op": "<action>"}`，走的还是第 3 节的业务帧，不新增协议。
- `status` 的条目只有 `text` 是必填；带 `action` 时可点，`tip` 是悬停提示。
- 插件没在跑（服务型未 running、一次性未装载）时，它的菜单与状态项一并收起，
  不留点了报错的按钮。

## 8. 自带界面的插件（`ui.mode=custom`）

`ui.mode=custom` 的插件自己画内容区，外壳由平台出：侧栏、页头、通知、下载入口、设置页都是同一份。

- 页面地址就是 `/plugin/<id>/`，由平台反代到插件的第一个 `http` 端口；插件只画内容区，不要再自带产品名、第二套导航或第二个侧栏。
- 地址栏直接打开 `/plugin/<id>/` 会被 307 拽回壳内的 `/p/gateway?plugin=<id>`；iframe、`fetch` / `XHR` 与子资源照常代理。也就是说，同一份页面只有一种画法，没有「独立模式」与「内嵌模式」两套。
- 插件没在跑时，侧栏那一格与菜单栏、状态栏一起收起；起来后自动出现，不需要刷新整页。
- 样式可直接引用平台的 `/assets/app.css`，颜色、圆角、间距沿用平台变量，界面才不会一半一个样。
- 想在页头下面加自己的菜单、在底部加状态项，用第 7 节的 `ui.menus` / `ui.status` 声明，不要自己在页面里画一条工具栏。
