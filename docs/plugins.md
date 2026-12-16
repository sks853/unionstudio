# 插件形态、目录与安装

本篇说明插件形态、`plugin.json` 清单字段、目录布局、安装 / 升级 / 卸载行为、端口与共享配置。协议层的握手、业务帧与 SDK 见 [plugin-api.md](plugin-api.md)。

## 1. 插件形态

| 形态 | 说明 |
| --- | --- |
| `oneshot` | 一次性插件：一次调用一个进程，发一帧请求、回一帧响应后退出。`entry` 缺省即为纯页面插件，不起进程 |
| `service` | 常驻插件：平台托管生命周期，进程自己监听端口；平台注入目录与端口、做反代、收心跳 |

`plugin.json` 的 `kind` 只有 `oneshot` / `service`；`repo-source` / `repo-container` / `app` 一律拒绝。

## 2. `plugin.json` 字段

### 2.1 顶层字段

| 字段 | 类型 | 必填 | 说明与校验 |
| --- | --- | --- | --- |
| `id` | string | 是 | 字母、数字、`_`、`-`，长度 1..64；必须与目录名一致 |
| `name` | string | 是 | 展示名，不能为空 |
| `version` | string | 否 | 版本号 |
| `description` | string | 否 | 说明 |
| `kind` | string | 否 | `oneshot`（缺省）/ `service` |
| `container` | string | 否 | 归属分组，缺省 `hub` |
| `ui` | object | 否 | `mode`：`declarative`（缺省）/ `custom`；`layout`：页面归属；`menus` / `status`：插件菜单栏与状态栏，见 [plugin-api.md](plugin-api.md) 第 7 节 |
| `entry` | string | `service` 必填 | 包内相对路径；不能是绝对路径、盘符路径或含 `..` 段；落盘后必须真实存在且不是目录 |
| `args` | string[] | 否 | 启动参数，空项丢弃 |
| `timeout_sec` | number | 否 | 单次调用超时，1..600，缺省 30 |
| `protocol` | number | 否 | 必须为 `1`，缺省 `1` |
| `capabilities` | string[] | 否 | 能力清单，归一为小写 |
| `config` | Field[] | 否 | 声明的参数项，见 2.2 |
| `service` | ServiceSpec | 否 | 仅 `kind=service` 可声明，见 2.4 |

### 2.2 参数项（`config` 中的 `Field`）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `key` | string | 小写字母、数字、`_`，长度 1..64；非法或重复键丢弃 |
| `label` | string | 界面标签，缺省取 `key` |
| `type` | string | `text`（缺省）/ `password` / `number` / `bool` / `select`；未知按 `text` |
| `placeholder` | string | 占位提示 |
| `hint` | string | 辅助说明 |
| `default` | string | 缺省值 |
| `required` | bool | 是否必填 |
| `options` | `{value,label}[]` | `select` 候选项；无选项时退回文本输入 |
| `scope` | string | `shared`（缺省，业务知识，全实例共用）/ `instance`（运行参数，按实例保存）；拼错按 `shared` |

键名含 `token` / `key` / `apikey` / `secret` / `password` / `passwd` / `credential` / `auth` 之一视为凭据：界面打码、日志打码、只回显末四位。

### 2.3 端口（`service.ports`）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `name` | string | 小写字母、数字、`_`，不可重复；环境变量名由此派生 |
| `label` | string | 标签，缺省取 `name` |
| `default` | number | 建议端口，0..65535；仅作提示，不自动分配 |
| `protocol` | string | `http`（缺省）/ `tcp`（裸 TCP 转发） |

平台为每个端口自动生成一个配置项 `port_<name>`：`scope=instance`、`type=number`，在插件页面填写。

### 2.4 挂载（`service.mounts`）与心跳

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `path` | string | 平台侧路径前缀，必须以 `/` 开头 |
| `port` | string | 引用 `ports` 里的端口名；缺省取第一个端口 |
| `strip` | bool | 转发前去掉 `path` 前缀 |

`heartbeat_sec`：心跳超时秒数，缺省 15；超过该时长未收到心跳，常驻状态置为 `failed`。

校验规则：

- `kind=service` 必须给 `entry`，且 `service.ports` 至少一项。
- `mounts[].path` 必须以 `/` 开头，引用的端口名必须存在。
- `kind` 不是 `service` 时不能声明 `service` 段。

## 3. 三份示例

### 3.1 一次性插件（`oneshot`）

```json
{
  "id": "probe",
  "name": "探针",
  "version": "1.0.0",
  "description": "一次性插件示例：验证握手、能力门禁与目录注入。",
  "kind": "oneshot",
  "entry": "probe.exe",
  "protocol": 1,
  "capabilities": ["echo", "probe.write", "probe.selfdisable", "plugin.admin"]
}
```

### 3.2 常驻插件（`service`）

```json
{
  "id": "echo-service",
  "name": "回声服务",
  "version": "1.0.0",
  "description": "常驻插件示例：平台分配端口、平台反代到 /plugin/echo-service/。",
  "kind": "service",
  "entry": "echo-service.exe",
  "ui": { "mode": "custom" },
  "capabilities": ["echo", "stats"],
  "service": {
    "ports": [
      { "name": "http", "label": "HTTP 端口", "default": 0 }
    ],
    "mounts": [
      { "path": "/plugin/echo-service", "port": "http" }
    ],
    "heartbeat_sec": 15
  }
}
```

### 3.3 纯页面插件（`oneshot`，无 `entry`）

```json
{
  "id": "docs-page",
  "name": "说明页面",
  "version": "1.0.0",
  "description": "纯页面插件：只提供清单与页面，不起进程。",
  "kind": "oneshot",
  "protocol": 1,
  "ui": { "mode": "custom" }
}
```

自带界面的插件跑起来之后自动占侧栏一格，点开就是壳内那一页；停掉就收起来，不用另外登记。多个插件可以各有各的页面，但首页只有一个：由产品配置 `product.landing` 指定，插件不声明自己是首页，界面里也没有这个开关。

## 4. 目录布局

`<shared>` 为配置 `shared_dir` 解析后的共享根，全机共用一份；`<instance>` 为实例根（配置文件所在目录）。

| 路径 | 内容 |
| --- | --- |
| `<shared>/plugins/<id>/` | 插件包，所有实例共享，只读 |
| `<shared>/config/<id>.json` | 共享配置，扁平 `{"key":"value"}`，原子写回 |
| `<shared>/<id>/` | 插件自管的共享数据，跨实例可见 |
| `<instance>/tmp/<id>/` | 本实例临时目录 |
| `<instance>/data/<id>/` | 本实例数据目录 |
| `<instance>/log/<id>/` | 本实例日志目录 |

配置不随包替换：升级插件包时保留 `<shared>/config/<id>.json`，停用状态与实例参数也保留。插件只能在上述路径内写文件，不得在路径之外落盘。

## 5. 打包与安装行为

插件包为 zip。平台在包内找层级最浅的 `plugin.json`，只认它所在目录下的内容。

包内限制：

- 文件数不超过 2000；解压后总大小不超过 512 MB。
- 拒绝符号链接、绝对路径与含 `..` 的越界条目。
- 跳过 `.DS_Store`、`._*`、`__MACOSX` 等打包噪声。

### 5.1 安装（`POST /api/plugins/install`）

multipart 字段 `file` 为 zip。解压到暂存目录，落盘后再校验一次清单与 `entry` 真实存在，再整体替换到 `<shared>/plugins/<id>/`。已存在同 id 时整体顶掉；参数与停用状态保留。受保护插件只允许用与固化清单同指纹的包重装。

### 5.2 升级（`POST /api/plugins/{id}/upgrade`）

multipart 字段 `file` 为 zip。流程：校验包内 `id` 与目标一致、版本不同 → 停旧 → 换包 → 起新。新版本起不来（常驻未进入运行态，或一次性 `describe` 失败）整体回滚到旧目录并恢复旧版本。

### 5.3 卸载（`DELETE /api/plugins/{id}`）

先停常驻进程，删除插件目录，再摘除配置条目。受保护项直接拒绝，连目录都不碰。

## 6. 端口

平台不自动分配端口：`port_<name>` 在插件页面填，平台在保存时与启动前各检测一次占用。

- 端口已被占用时提示形如：`端口 8082 已被 <进程名>(PID) 占用，建议改用 8083。请在插件页面把 port_xxx 改成别的端口`。
- 端口未填写时提示：`未配置端口 <标签>（port_xxx）：请在插件页面里填写后重试`。
- 插件只能从 `US_PORT_<NAME>` 读端口，不能自选；插件与平台同机，端口只监听回环 `127.0.0.1`。

## 7. 反代

- 控制台 `GET /plugin/<id>/*` 反代到该插件的第一个 `http` 端口；自带界面的插件在 `Sec-Fetch-Dest: document` 时 307 回壳内 `/p/gateway?plugin=<id>`；插件没起或没有 http 端口时返回 `502`，错误体 `{"error":{"code":"plugin_down","message":"插件 xxx 没有在运行或没有 http 端口：先在插件页启动它"}}`。
- 挂载按 `mounts[]` 的 `path` 转发，全部与控制台同源；平台不提供第二个对外端口，产品若需要独立入口请自己开端口。
- `protocol=tcp` 的端口走裸 TCP 转发，不走 HTTP 反代。

## 8. 扫描、探测与失败判定

- 扫描插件池目录：隐藏目录与点开头目录跳过；清单 `id` 与目录名不一致记为加载失败。
- 探测：`service` 拉起常驻通道后问一次 `describe`；`oneshot` 起进程问一次 `describe`，取回展示名、版本与能力清单。
- 能力门禁：`describe` 恒放行；其余操作必须在 `capabilities` 里声明；未声明任何能力的插件仅放行 `search`。
- 插件自报 `offline` 后进入 20 秒冷却，冷却期内不重复探测。
- 常驻插件连续异常退出上限 5 次，超过后停在 `failed`，在插件页面手动启动；心跳超时同样置为 `failed`。

## 9. 受保护插件

受保护集合 = 编译期注入的 id ∪ 固化清单条目。三条路径都拦截：改配置文件、调管理接口、插件通过回调停用 / 移除。受保护项不能停用、不能移除、不能被新包顶掉；界面锁住启停与移除按钮并显示平台方写下的原因。
