# 变更记录

本文件遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 结构，
版本号遵循 [语义化版本](https://semver.org/lang/zh-CN/)。

## 版本与提交约定

- 版本号唯一来源是仓库根目录的 `VERSION`，构建时注入，产物 `-version` 输出必须与之一致。
- 含代码、行为、界面变化的批次升版本，并在本文件新增对应小节；纯文档、注释、工程化调整记在 `Unreleased` 下，不虚增版本号。
- 每轮改动落地即提交，不攒跨轮改动；提交信息首行用 `release:` / `feat:` / `fix:` / `perf:` / `docs:` / `chore:` 开头，正文写清"改了什么、为什么"。
- 一轮结束时工作区应为空。若确实无法拆分（改动相互交织、拆开会得到不可构建的中间态），合并为一个提交并在正文说明。
- 提交默认只落本地；需要对外发布时才配置远程并推送，推送前先自查敏感信息与构建产物。
- 提交前确认没有把 `config.json`、日志、密钥与本机路径带进仓库。

## [Unreleased]

### 移除

- 平台不再有第二个监听：`listen` 配置项、`-listen` 参数、对外 Handler 与 `/api/listen` 一并删除，`/api/status` 不再返回 `service_listen` / `service_on`。平台只有控制台一个端口，产品若要对外服务就自己开端口。
- 插件挂载去掉 `public` 字段与对外反代：挂载全部与控制台同源。旧清单里写了 `public` 会被忽略。

### 修复

- 控制台地址弹层此前引用了不存在的文案键（标签显示成 `settings.console`），改用 `settings.edit_console`；弹层标题键统一为 `settings.modal_console`。

## [0.1.0] - 2026-12-12

这一版把 UnionStudio 从"聚合网关"改造成"平台内核"：上游管理、网关路由、模型池、模型列表全部移出，只留启动、配置、插件、渲染外壳、通信、下载与保护；产品（UnionStudioNode）用 `platform.Run` 组合自己的模块与页面。

### 变更

- 目录结构按 IntelliJ 模式重排：`internal/*` 提升为顶层可 import 的 `platform/*`（`app`、`config`、`logx`、`plugin`、`plugin/sdk`、`host`、`httpserver`、`web`、`download`、`auth`、`instancelock`、`listen`、`relaunch`），`cmd/unionstudio/main.go` 只做参数解析后调 `platform.Run`。
- 产品接入点三个：`Modules`（注册路由与后台服务）、`Pages`（注册页面，与内置页同 id 即覆盖）、`Protected`（编译进二进制的受保护 id）。
- 配置面减法：删除 `upstreams`、`queue_timeout_sec`、`probe_interval_sec`、`recent`、`log.max_body_bytes`；新增 `download.{dir,parallel}`、`log.{enabled,dir,max_size_mb,keep_days}`、`shared_dir`、`update.{feed_url,channel,auto_check,check_interval_hours,allow_insecure,allow_downgrade}`；导出格式 `SchemaVersion` 升到 2。

### 新增

- 实例锁：以配置文件所在目录为实例根，启动时对 `<实例根>/instance.lock` 加独占锁，拿不到就拒绝启动并报出「已有实例在运行（PID …）」；进程被强杀留下的锁按 PID 存活情况自动接管。
- 路径全部派生自实例根：`plugins/`（旧布局，现为共享池）、`data/<id>/`、`tmp/<id>/`、`downloads/`、`logs/`、`update/` 都在实例根下，两个实例用不同配置即天然隔离。
- 共享数据目录 `shared_dir`：跨实例可见、按插件 id 隔离、权限 0700，任何实例都不删除；插件进程通过 `US_TMP_DIR` / `US_DATA_DIR` / `US_SHARED_DIR` 拿到三个目录。
- 插件包与共享配置改为全局共享：插件装在 `<shared>/plugins/<id>`、共享配置在 `<shared>/config/<id>.json`，运行态（`data`/`tmp`/`log`）仍按实例派生。面板参数按 `shared` / `instance` 两个作用域分流保存。
- 插件协议 v1 收紧为**不向后兼容**：握手行 `{"CoreProtocolVersion":1,"ProtocolVersion":1,"Network":"stdio","Protocol":"json-frames","Mode":"oneshot|service"}` 必须是插件 stdout 第一行，`Mode` 与清单 `kind` 不一致即拒绝；删除版本协商与「首行当业务帧」的兼容分支，cookie 不匹配走拒绝帧并以退出码 3 结束。
- 插件形态只剩两种：`oneshot`（一次调用一个进程，可无 entry 的纯页面插件）与 `service`（常驻，`service.ports` 至少一个、`entry` 必填）。常驻形态有完整生命周期：启动握手、`Call` 按帧 id 配对、心跳超时判 `failed`、异常退出按指数退避最多重启 5 次；`POST /api/plugins/{id}/service` 提供 start/stop/restart。
- 端口不做自动分配：由用户在插件页面填 `port_<name>`，平台启动前检测占用并注入 `US_PORT_<NAME>`；占用时提示带占用者进程名与 PID 与建议端口，未填时提示要去哪个字段填。
- 反代：控制台 `GET /plugin/<id>/*` 转到插件 http 端口（插件没起时回 `plugin_down` 与可执行提示），对外监听按清单 `mounts[]` 里 `public=true` 的路径转发。
- 插件升级：`POST /api/plugins/{id}/upgrade` 收 zip 包，停旧 → 换包（旧目录先改名 `.old`）→ 起新；新版本起不来（常驻未 running、一次性 describe 失败）整体回滚到旧目录并报原因。配置不随包替换。
- 更新包能力：三层（平台自身 exe、插件包、产品清单）共用「检查 → 下载 → 校验 → 替换/重启 → 健康确认 / 回滚」；清单 `update.json`（`schema:1`、`releases[].assets` 按 `os-arch` 索引）要求 HTTPS，sha256 必验并用编译进二进制的 Ed25519 公钥验 `version|sha256|size`；替换前写 `update/pending.json`，新进程监听成功后写 `update/ok` 并清理，超 5 分钟未确认则回滚到 `exe.old` 并记「已回滚到 0.1.0，原因：更新后未成功启动」。只做全量包、不静默安装、只 `stable` 通道；`cmd/updatesign` 提供 keygen/sign/verify，密钥独立于保护清单密钥。
- `platform/plugin/sdk`：`Serve`（一次性）、`ServeService`（常驻）、`ServeIO(in,out,handler,mode)`，把 cookie 校验、握手行、帧循环、心跳与宿主调用往返全部包掉。
- 通用下载：队列持久化、并发上限、断点续传、sha256 校验、取消、失败原因可读；插件通过宿主方法 `download.enqueue/status/list/cancel` 使用，只能写自己 `plugins/<id>/` 下的相对路径。
- 保护能力：`platform/auth` 固化清单（签名校验，字段名冻结）+ 编译期 `Protected` id，两条来源取并集；受保护项在三条路径上都会被拦——改 `config.json` 的 `disabled`、调 `toggle`/`remove` 接口、插件自己调 `plugin.set_enabled`/`plugin.remove`，统一回 `PROTECTED` 并带可读原因。受保护插件允许升级与启停重启，只禁止停用与移除。
- `cmd/protectsign`：`devkey`/`keygen`/`sign`/`verify` 四个子命令，用来给固化清单签发条目。
- 端口冲突提示改成可执行的话：写明哪个地址、哪个端口、占用者 PID 与进程名，以及该改 `listen` 还是 `admin_listen`。
- 控制台按"零冗余"重做：内置页概览/插件/下载/设置/固化保护可注册，说明收敛成问号，id、版本、状态、失败原因直接可见，空列表只写「暂无」；新增中英文案字典 `i18n.json`。插件页展示形态与运行态、启停重启、反代入口、共享/本实例两组参数；设置页新增「关于」区块（检查更新、下载进度、重启并安装）。
- 示例：`examples/hello`（20 行内的最小产品，注册一页 + 一条路由）、`examples/probe`（一次性插件）、`examples/echo-service`（常驻插件，声明 http 端口与 `/plugin/echo-service` mount）。
- 通用下载：队列持久化、并发上限、断点续传、sha256 校验、取消、失败原因可读；插件通过宿主方法 `download.enqueue/status/list/cancel` 使用，只能写自己 `plugins/<id>/` 下的相对路径。
- 保护能力：`platform/auth` 固化清单（签名校验，字段名冻结）+ 编译期 `Protected` id，两条来源取并集；受保护项在三条路径上都会被拦——改 `config.json` 的 `disabled`、调 `toggle`/`remove` 接口、插件自己调 `plugin.set_enabled`/`plugin.remove`，统一回 `PROTECTED` 并带可读原因。
- `cmd/protectsign`：`devkey`/`keygen`/`sign`/`verify` 四个子命令，用来给固化清单签发条目。
- 端口冲突提示改成可执行的话：写明哪个地址、哪个端口、占用者 PID 与进程名，以及该改 `listen` 还是 `admin_listen`。
- 控制台按"零冗余"重做：内置页概览/插件/下载/设置/固化保护可注册，说明收敛成问号，id、版本、状态、失败原因直接可见，空列表只写「暂无」；新增中英文案字典 `i18n.json`。
- 示例：`examples/hello`（20 行内的最小产品，注册一页 + 一条路由）、`examples/probe`（用 sdk 写的探针插件，覆盖握手与三个目录）。

### 移除

- 上游管理、网关路由、模型代理、模型池与模型列表相关代码与配置字段全部删除，这些能力由 UnionStudioNode 承接。

