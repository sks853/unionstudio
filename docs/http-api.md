# 管理接口全量说明

本篇列出控制台管理面的全部 HTTP 接口：方法、路径、请求体与返回结构。协议与帧格式见 [plugin-api.md](plugin-api.md)，配置字段见 [configuration.md](configuration.md)。

## 1. 通用约定

- 只有一个监听（`admin_listen`）：页面、静态资源、全部 `/api/*`、产品路由与插件反代都在这里，不存在第二个入口。
- 请求与响应均为 JSON，`Content-Type: application/json; charset=utf-8`；响应带 `Cache-Control: no-store`。
- 管理接口默认不做鉴权，只应监听在回环地址或可信网络里；打开访问控制后（见 3.2），除 `/login`、`/assets/*`、`/api/auth/*` 外的请求都需要会话 Cookie，未登录的页面请求跳 `/login?next=<原路径>`。
- JSON 请求体禁止未知字段：含未声明字段直接报错。
- 上传上限：插件包 512 MB；配置请求体 8 MB；`/api/fs/upload` 单次 2 GiB。
- 错误体统一为：

```json
{"error":{"code":"protected","message":"受保护项，不可停用或移除"}}
```

状态码与错误码：

| 状态码 | 典型 `code` | 含义 |
| --- | --- | --- |
| 400 | `bad_json` / `bad_params` / `config_invalid` / `bad_action` / `missing_on` / `bad_file` / `bad_section` / `empty_changes` / `weak_password` | 请求体或参数不合法 |
| 401 | `bad_credentials` / `unauthorized` | 未登录或凭据不对 |
| 403 | `protected` | 受保护项，拒绝操作 |
| 404 | `unknown_plugin` / `not_found` | 插件或任务不存在 |
| 409 | `not_available` / `check_failed` / `verify_failed` / `nothing_to_cancel` | 能力未装配、源不可用或状态冲突 |
| 500 | `plugin_failed` / `rescan_failed` / `save_failed` / `clear_failed` | 服务层内部失败 |
| 501 | `logs_off` / `auth_unsupported` | 本次装配没有该能力 |
| 502 | `plugin_down` | 插件未运行或没有 http 端口 |

能力未装配（本进程没有插件管理器、下载队列、日志管理器或更新能力）时回 409 或 501；受保护相关拒绝固定 403。

## 2. 状态与事件

### `GET /api/status`

返回平台状态快照，字段如下。

| 字段 | 说明 |
| --- | --- |
| `name` / `version` / `commit` / `built` | 产品名、版本、短提交号、构建时间 |
| `uptime_sec` | 本进程已运行秒数 |
| `config_path` | 配置文件绝对路径 |
| `instance_root` | 实例根（配置文件所在目录） |
| `shared_dir` | 跨实例共享根 |
| `log_root` / `log_level` | 日志目录绝对路径、当前记录级别 |
| `admin_listen` | 控制台监听地址 |
| `modules` | 已装配模块名列表 |
| `plugins` | `total` / `enabled` / `protected` / `failed` / `root` |
| `pages` | `[{"plugin":"<id>","ready":true}]`：自带界面的插件此刻能不能看 |
| `downloads` | `total` / `running` / `done` / `failed` / `root` |
| `protected` | `count` / `rejected` |
| `notifications` | `total` / `unread` / `error` / `warn` |
| `warning` | 启动阶段的降级说明，空串表示无 |

`pages` 只覆盖 `ui.mode=custom` 的插件；`ready` 为假表示进程没起或没有 http 端口，侧栏那一格随即隐藏，起来后自动出现。

### `GET /api/events`（SSE）

`text/event-stream`，每 2 秒推送一次与 `/api/status` 相同的快照；状态无变化时发 `: ping` 心跳。

### `GET /api/capabilities`

返回插件可调用的平台方法表：`protocol`（平台回调协议版本，当前 `1`）与 `methods`（`name` / `summary` / `params` 等）。只列本次装配真正注册过的方法，产品没追加的不出现。

## 3. 设置与访问控制

### `POST /api/settings`

设置页唯一的保存端点，按区块分派。内核固定四个区块：`console`、`auth`、`log`、`download`；产品与插件只能追加区块，不另挂端点。

```json
{"section":"log","changes":{"level":"info","keep_days":14}}
```

成功返回 `{"ok":true}`；未知区块或写入非法回 400 `save_failed`。密码留空表示不改，新密码少于 6 位回 400 `weak_password`。

### `GET /api/auth`

返回账号视图：`enabled`、`user`、`has_password`、`session_ttl_sec`。永远不含哈希与盐。

### `POST /api/auth`

请求体 `{"enabled":bool,"user":"","password":"","session_ttl_sec":number}`。写入规则与设置页 `auth` 区块共用一份实现：`password` 留空不改，非空必须 ≥6 位。

### `POST /api/auth/login` / `POST /api/auth/logout`

`login` 请求体 `{"user":"","password":""}`，成功下发会话 Cookie；失败回 401 `bad_credentials`，不区分账号不存在与密码错。`logout` 清除会话，返回 `{"ok":true}`。

### `GET /api/auth/me`

返回当前会话：`{"user":"<名>","enabled":bool}`；未登录时 `user` 为空。

### `GET /api/licenses` / `POST /api/licenses/{id}` / `DELETE /api/licenses/{id}`

插件授权。`GET` 返回各插件的授权状态（`id` / `name` / `version` / `kind` / `state` / `expires` / `note`）；`POST` 请求体 `{"key":"","expires":"","holder":"","features":[],"note":""}` 写入一份授权；`DELETE` 清空。授权只影响 `license.required=true` 的插件，反代、`/op`、`/service` 三个入口会拦。

## 4. 配置

### `GET /api/config`

返回当前配置的深拷贝，结构见 [configuration.md](configuration.md)。

### `POST /api/config`

请求体为完整配置对象；受保护插件的 `disabled` 强制改回 `false`，被忽略的 id 放在响应 `ignored` 数组。成功返回 `{"ok":true}`，可带 `ignored`。

### `GET /api/config/export`

导出配置信封：`export`（`product` / `product_id` / `version` / `commit` / `built` / `schema` / `exported_at`）加 `config`（当前配置）。响应头带 `Content-Disposition` 附件文件名。

### `POST /api/config/import`

请求体为 `/api/config/export` 导出的信封。按 `product_id` 校验来源，来源不符回 400 `wrong_product`；受保护项同样被强制启用。成功返回 `{"ok":true}`，可带 `ignored`。

### `GET /api/protected`

返回 `compiled`（编译期受保护 id 列表）、`pins`（固化清单条目 `id` / `kind` / `name` / `note` / `sha256`）、`rejected`（被忽略的固化条目及原因）。

## 5. 进程

### `POST /api/restart`

重启实例；应答先返回，150 ms 后由看护进程拉起新实例。未注入重启能力回 409 `no_restart`。

### `POST /api/stop`

停止实例；应答先返回，150 ms 后退出。未注入停止能力回 409 `no_stop`。

## 6. 插件

### `GET /api/plugins`

返回 `{"root":"<插件池目录>","items":[<插件信息>]}`。插件信息字段：`id`、`name`、`version`、`description`、`kind`、`container`、`ui_mode`、`ui_layout`、`enabled`、`loaded`、`capable`、`offline`、`offline_msg`、`error`、`entry`、`dir`、`timeout_sec`、`checked_at`、`fields`（含当前值，凭据打码）、`protected`、`protected_note`、`protocol_version`、`mode`、`service`（常驻状态快照）、`mounts`、`shared`、`instance`、`notices`、`progress`。

### `POST /api/plugins/rescan`

重新扫描插件池并逐个探测。返回 `{"ok":true,"items":[<插件信息>]}`。

### `POST /api/plugins/install`

multipart 表单，字段 `file` 为插件 zip。返回安装结果 `{"id","name","version"}`。

### `POST /api/plugins/install-path`

请求体 `{"path":"<本机插件包绝对路径>"}`：直接读本机文件安装，用于插件包已在磁盘上的场景。校验与返回同 `install`。

### `POST /api/plugins/{id}/upgrade`

multipart 表单，字段 `file` 为新版插件 zip。停旧 → 换包 → 起新；起不来整体回滚。返回安装结果 `{"id","name","version"}`。

### `POST /api/plugins/{id}/toggle`

请求体 `{"enabled":true|false}`：启用或停用插件。受保护项停用回 403 `protected`。成功返回 `{"ok":true}`。

### `POST /api/plugins/{id}/config`

请求体 `{"values":{"<key>":"<value>"}}`：保存参数。`scope=shared` 进共享配置，`scope=instance` 进本实例配置；端口类参数保存前检测占用，占用时回 400 并给出占用进程与建议端口。成功返回 `{"ok":true}`。

### `POST /api/plugins/{id}/op`

请求体 `{"op":"<操作名>", ...其余字段}`。内置字段 `query` / `page` / `size` / `repo` / `file` / `owner` 进请求帧固定字段，其余进 `args`。返回插件响应帧。插件没声明该操作对应能力时回 403 `forbidden`（`describe` 恒放行）。

### `POST /api/plugins/{id}/service`

请求体 `{"action":"start"|"stop"|"restart"}`，仅对 `service` 插件有效。返回常驻状态快照：`state`（`stopped` / `starting` / `running` / `failed`）、`pid`、`started_at`、`uptime_sec`、`restarts`、`last_error`、`last_heartbeat`、`healthy`、`connections`、`jobs`、`ports`。

### `DELETE /api/plugins/{id}`

卸载插件：停常驻进程、删目录、摘配置。受保护项回 403 `protected`。成功返回 `{"ok":true}`。

## 7. 日志与通知

### `GET /api/logs`

查询参数：`limit`（缺省 200，上限 2000）、`level`（`debug` / `info` / `warn` / `error`，非法值回落当前级别）、`comp`（按组件过滤）、`file`（读历史文件，只接受日志目录下的已知文件名）。返回：

| 字段 | 说明 |
| --- | --- |
| `dir` / `level` / `max_size_mb` / `keep_days` | 当前日志配置 |
| `ring` | 内存缓冲条数 |
| `source` | `ring`（内存尾巴）或 `file`（历史文件） |
| `file` / `truncated` | 文件名、文件源是否被截断 |
| `comps` | 内存里出现过的组件名 |
| `files` | 历史文件列表（`name` / `size` / `mod`） |
| `entries` | 日志条目数组（`t` / `lvl` / `comp` / `msg` / `fields`） |

未装配日志管理器时回 501 `logs_off`。

### `POST /api/logs/clear`

清空内存缓冲并删除全部日志文件，返回 `{"ok":true,"removed":n}`。

### 通知

| 接口 | 说明 |
| --- | --- |
| `GET /api/notifications?limit=&level=&unread=1` | 返回 `items` / `total` / `unread` / `error` / `warn` / `limit`；摘要始终是全量，与列表筛选无关 |
| `POST /api/notifications/read` | 全部标为已读，返回 `{"ok":true,"changed":n}` |
| `POST /api/notifications/{id}/read` | 单条标为已读，返回 `{"ok":true,"unread":n}` |
| `DELETE /api/notifications/{id}` | 删除单条通知 |
| `POST /api/notifications/clear` | 清空全部，返回 `{"ok":true,"removed":n}` |

## 8. 文件

### `GET /api/fs`

列目录：`path`（缺省落实例根）、`mode`（`file` / `dir` / `both`）、`ext`（逗号分隔的扩展名白名单）、`hidden=1`、`limit`（缺省 500，上限 20000）。返回 `path` / `parent` / `home` / `entries`（`name` / `path` / `dir` / `size` / `mod`）等字段。

### `POST /api/fs/op`

资源管理器的写操作。请求体 `{"op":"mkdir|rename|copy|move|delete","path":"","name":"","to":"","scope":"<范围根>"}`。传了 `scope` 时只允许落在该目录之下，手改请求也绕不过去。成功返回 `{"ok":true,"entry":{...}}`。

### `POST /api/fs/upload`

multipart 表单，字段 `files`（可多份）。落盘到 `<实例根>/uploads/<年月日-时分秒-随机>/<原文件名>`，返回 `{"ok":true,"files":[{"name":"","path":""}]}`，`path` 为绝对路径，插件与产品可直接当本地文件用。

## 9. 下载队列

### `GET /api/downloads`

返回 `{"root":"<下载根目录>","items":[<任务>]}`。任务字段：`id`、`url`、`dest`、`name`、`sha256`、`size`、`done`、`total`、`state`（`queued` / `running` / `done` / `failed` / `canceled`）、`err`、`attempts`、`files`、`origin`（`user` / `plugin` / `update`）、`created_at`、`updated_at`。

### `POST /api/downloads`

请求体 `{"url":"","dest":"","name":"","sha256":"","size":0}`：入队一个手动下载（`origin=user`）。`dest` 为相对下载根的路径，`name` 是显示名。声明 `sha256` 时完成后校验。返回任务快照。插件与升级包不走这条接口，它们有各自的固定目录。

### `POST /api/downloads/{id}/cancel`

取消进行中的任务，`.part` 保留供续传。成功返回 `{"ok":true}`。

### `DELETE /api/downloads/{id}`

移除一条已结束的任务记录；带 `?file=1` 时连已落盘的文件一起删除。成功返回 `{"ok":true}`。

## 10. 更新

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

## 11. 页面与静态资源

### `GET /`

首页由产品配置 `product.landing` 决定：

1. `landing` 指向插件入口（`/plugin/<id>/`）且该插件此刻有页面 → 307 到 `/p/gateway?plugin=<id>`；
2. `landing` 指向平台内其它路径（如 `/p/logs`）→ 307 到该路径；
3. `landing` 为空或指向的插件没有页面 → 退到第一个能看的插件页面；
4. 一个能看的插件页面都没有 → 307 到 `/p/logs`。

### `GET /p/{id}`

按页面 id 打开内置页面：`logs` / `plugins` / `settings`；`gateway?plugin=<id>` 是壳内嵌着某个插件界面的那一页（隐藏页，不在侧栏里单独占位）。

### `GET /assets/{name}`

返回内置静态资源（`app.css` / `app.js` / `explorer.*` / `picker.*`）。

### `GET /plugin/<id>/*`（控制台反代）

反代到该插件第一个 `http` 端口，前缀 `/plugin/<id>` 转发前去掉。插件未运行或无 http 端口时回 502 `plugin_down`。

对自带界面的插件，`/plugin/<id>/` 与 `/plugin/<id>` 在 `Sec-Fetch-Dest: document`（地址栏、书签、新标签页直接打开）时 307 回 `/p/gateway?plugin=<id>`，避免出现壳外的第二套页面；iframe、`fetch` / `XHR` 与子资源不受影响，照常代理。