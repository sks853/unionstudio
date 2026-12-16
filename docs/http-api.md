# 管理接口全量说明

本篇列出控制台管理面的全部 HTTP 接口：方法、路径、请求体与返回结构。协议与帧格式见 [plugin-api.md](plugin-api.md)，配置字段见 [configuration.md](configuration.md)。

## 1. 通用约定

- 平台只有控制台一个监听（`admin_listen`）：页面、静态资源、全部 `/api/*`、产品路由与插件反代都在这里，不存在第二个对外端口。
- 请求与响应均为 JSON，`Content-Type: application/json; charset=utf-8`。
- 管理接口不做鉴权，只应监听在回环地址或可信网络里。
- JSON 请求体禁止未知字段：含未声明字段直接报错。
- 上传上限：插件包 512 MB；配置请求体 8 MB。
- 错误体统一为：

```json
{"error":{"code":"protected","message":"受保护项，不可停用或移除"}}
```

状态码与错误码：

| 状态码 | 典型 `code` | 含义 |
| --- | --- | --- |
| 400 | `bad_json` / `bad_params` / `config_invalid` / `bad_action` / `missing_on` | 请求体或参数不合法 |
| 403 | `protected` | 受保护项，拒绝操作 |
| 404 | `unknown_plugin` / `not_found` | 插件或任务不存在 |
| 409 | `not_available` / `not_available` 类 | 能力未装配、未启用或插件未加载 |
| 500 | `plugin_failed` / `rescan_failed` / `plugin_failed` | 服务层内部失败 |

能力未装配（如本进程没有插件管理器、下载队列、更新能力）时回 409；受保护相关拒绝固定 403。

## 2. 状态与配置

### `GET /api/status`

返回平台状态快照：`name`、`version`、`commit`、`built`、`uptime_sec`、`config_path`、`instance_root`、`shared_dir`、`admin_listen`、`log_root`（日志目录绝对路径）、`log_level`（当前记录级别）、`modules`、`plugins`（`total` / `enabled` / `protected` / `failed` / `root`）、`downloads`（`total` / `running` / `done` / `failed` / `root`）、`protected`（`count` / `rejected`）、`warning`。

### `GET /api/events`（SSE）

`text/event-stream`，每 2 秒推送一次与 `/api/status` 相同的快照；状态无变化时发 `: ping` 心跳。

### `GET /api/config`

返回当前配置的深拷贝，结构见 [configuration.md](configuration.md)。

### `POST /api/config`

请求体为完整配置对象；受保护插件的 `disabled` 强制改回 `false`，被忽略的 id 放在响应 `ignored` 数组。成功返回 `{"ok":true}`，可带 `ignored`。

### `GET /api/config/export`

导出配置信封：`export`（`product` / `product_id` / `version` / `commit` / `built` / `schema` / `exported_at`）加 `config`（当前配置）。响应头带 `Content-Disposition` 附件文件名。

### `POST /api/config/import`

请求体为 `/api/config/export` 导出的信封。按 `product_id` 校验来源，来源不符回 `wrong_product`；受保护项同样被强制启用。成功返回 `{"ok":true}`，可带 `ignored`。

### `GET /api/protected`

返回 `compiled`（编译期受保护 id 列表）、`pins`（固化清单条目 `id` / `kind` / `name` / `note` / `sha256`）、`rejected`（被忽略的固化条目及原因）。

## 3. 进程

### `POST /api/restart`

重启实例；应答先返回，150 ms 后由看护进程拉起新实例。未注入重启能力回 409 `no_restart`。

### `POST /api/stop`

停止实例；应答先返回，150 ms 后退出。未注入停止能力回 409 `no_stop`。

## 4. 插件

### `GET /api/plugins`

返回 `{"root":"<插件池目录>","items":[<插件信息>]}`。插件信息字段：`id`、`name`、`version`、`description`、`kind`、`container`、`ui_mode`、`ui_layout`、`enabled`、`loaded`、`capable`、`offline`、`offline_msg`、`error`、`entry`、`dir`、`timeout_sec`、`checked_at`、`fields`（含当前值，凭据打码）、`protected`、`protected_note`、`protocol_version`、`mode`、`service`（常驻状态快照）、`mounts`、`shared`、`instance`、`notices`、`progress`。

### `POST /api/plugins/rescan`

重新扫描插件池并逐个探测。返回 `{"ok":true,"items":[<插件信息>]}`。

### `POST /api/plugins/install`

multipart 表单，字段 `file` 为插件 zip。返回安装结果 `{"id","name","version"}`。

### `POST /api/plugins/{id}/upgrade`

multipart 表单，字段 `file` 为新版插件 zip。停旧 → 换包 → 起新；起不来整体回滚。返回安装结果 `{"id","name","version"}`。

### `POST /api/plugins/{id}/toggle`

请求体 `{"enabled":true|false}`：启用或停用插件。受保护项停用回 403 `protected`。成功返回 `{"ok":true}`。

### `POST /api/plugins/{id}/config`

请求体 `{"values":{"<key>":"<value>"}}`：保存参数。`scope=shared` 进共享配置，`scope=instance` 进本实例配置；端口类参数保存前检测占用。成功返回 `{"ok":true}`。

### `POST /api/plugins/{id}/op`

请求体 `{"op":"<操作名>", ...其余字段}`。内置字段 `query` / `page` / `size` / `repo` / `file` / `owner` 进请求帧固定字段，其余进 `args`。返回插件响应帧。

### `POST /api/plugins/{id}/service`

请求体 `{"action":"start"|"stop"|"restart"}`，仅对 `service` 插件有效。返回常驻状态快照：`state`（`stopped` / `starting` / `running` / `failed`）、`pid`、`started_at`、`uptime_sec`、`restarts`、`last_error`、`last_heartbeat`、`healthy`、`connections`、`jobs`、`ports`。

### `DELETE /api/plugins/{id}`

卸载插件：停常驻进程、删目录、摘配置。受保护项回 403 `protected`。成功返回 `{"ok":true}`。

## 5. 下载队列

### `GET /api/downloads`

返回 `{"root":"<下载根目录>","items":[<任务>]}`。任务字段：`id`、`url`、`dest`、`name`、`sha256`、`size`、`done`、`total`、`state`（`queued` / `running` / `done` / `failed` / `canceled`）、`err`、`attempts`、`files`、`origin`（`user` / `plugin` / `update`）、`created_at`、`updated_at`。

### `POST /api/downloads`

请求体 `{"url":"","dest":"","name":"","sha256":"","size":0}`：入队一个用户下载。`dest` 为相对下载根的路径，`name` 是显示名。声明 `sha256` 时完成后校验。返回任务快照。插件与升级包不走这条接口，它们有各自的固定目录。

### `POST /api/downloads/{id}/cancel`

取消进行中的任务，`.part` 保留供续传。成功返回 `{"ok":true}`。

### `DELETE /api/downloads/{id}`

移除一条已结束的任务记录；带 `?file=1` 时连已落盘的文件一起删除。成功返回 `{"ok":true}`。

## 6. 更新

更新能力仅在配置填了 `update.feed_url` 时装配；未装配时以下接口回 409 `not_available`。

### `GET /api/update`

返回更新链路快照 `State`：`current`、`latest`、`channel`、`checked_at`、`available`、`downgrade`、`release`、`asset`、`insecure`、`feed_url`、`last_error`、`download`（`job_id` / `state` / `done` / `total` / `err`）。

### `POST /api/update/check`

拉取更新清单并判断有无可安装版本。成功返回 `State`；源不可用回 409 `check_failed`，响应仍带 `state`。

### `POST /api/update/download`

请求体 `{"version":"<可选>"}`：把安装包交给下载队列。返回 `State`。

### `POST /api/update/verify`

请求体 `{"version":"<可选>"}`：复验已下载包的大小、sha256 与签名。失败回 409 `verify_failed`，响应带 `state`。

### `POST /api/update/apply`

请求体 `{"version":"<可选>"}`：替换可执行文件并重启；重启后由启动流程确认健康或回滚。成功返回 `{"ok":true,"restarting":true}`，随后连接断开。

### `POST /api/update/cancel`

取消进行中的安装包下载；没有进行中下载时回 409 `nothing_to_cancel`。返回 `State`。

## 7. 页面与静态资源

### `GET /`

控制台首页：`product.landing` 指向插件就进 `/p/gateway?plugin=<id>`，指向平台页面就转过去；没配置时首页是面板，面板没有可看的插件时进 `/p/logs`。

### `GET /p/{id}`

按页面 id 打开内置或注册的页面：`logs` / `plugins` / `settings`；`gateway?plugin=<id>` 是壳内嵌着某个插件界面的那一页。

### `GET /assets/{name}`

返回内置静态资源（`app.css` / `app.js`）。

### `GET /plugin/<id>/*`（控制台反代）

反代到该插件第一个 `http` 端口，前缀 `/plugin/<id>` 转发前去掉。插件未运行或无 http 端口时回 502 `plugin_down`。
