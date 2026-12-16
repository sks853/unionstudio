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

### 变更

- 界面语言回归平台固定能力：删掉「产品只有一种语言」的单语机制（`Options.Lang`、`Info.Lang`、`web.SingleLang`），设置页的语言项与壳子的语言跳转对所有产品恒定生效，产品不能把语言钉死。插件仍可只写中文，由平台兜底，但语言值（`US_LANG`、`X-UnionStudio-Lang`、`i18n.get`）始终可读（`platform/app/app.go`、`platform/httpserver/{server.go,proxy.go}`、`platform/web/{web.go,templates/shell.html,templates/pages/settings.html}`）。
- `docs/plugin-api.md` 补 `US_LANG` 与 `i18n.get`，写明界面语言的提供方与插件侧读取方式。

- `usbuild` 支持 `-version`：插件构建器与内核用同一套版本与提交变量，构建脚本一并注入。此前它只带 `-s -w`，无法自报版本，出问题时只能靠文件时间和大小猜它是哪一版（`cmd/usbuild/main.go`、`scripts/build.ps1`）。

### 清理

- 测试与注释里的本机路径换成通用值：`logx_test.go` 的临时路径不再带实际用户名，`explorer.js` 的示例路径改成 `D:\code\demo`。
- 删掉启动通知的文案键 `notify.started`（七种语言）：平台早就不在启动时投递通知，这个键没有任何调用方，留在字典里只会让人以为还会弹「平台已启动」。

### 文档

- README「平台内核与产品」改正 USN/USE 的定位：二者都是跑在平台上的完整产品，不是「转发插件」「模型插件集」；USE 写清现有的模型库、实例托管、下载中心与 OpenAI 兼容入口，并注明它目前仍是独立实现、迁到内核属后续工作。

## [0.9.32] - 2026-12-16

控制台地址不再是输入框：区块标题右侧回显当下地址，改它走弹层（地址 + 端口）。

### 变更

- 设置页「平台」区块去掉 `admin_listen` 文本框，改为标题右侧的只读回显加「修改」入口，弹层里分地址与端口两格，点「应用」才落盘（`platform/web/settings.go` 的 `Section.Note`/`NoteDialog`、`platform/httpserver/settings.go`、`platform/web/templates/pages/settings.html`、`assets/{app.js,app.css}`）。
- 应用后如果新地址与当前页面地址不同，页面自己换到新地址；改成 `0.0.0.0` 这类通配地址时沿用当前主机名，不把页面带到 `0.0.0.0`。

## [0.9.31] - 2026-12-16

侧栏品牌位显示产品自己的图标，不再固定写内核的 `US`。

### 变更

- 壳子左上角的标记改为取 `product.icon`，与浏览器标签上是同一张图；没配 `icon` 时按产品名取两个字母兜底（`markOf`，`platform/web/web.go`）。此前这一格写死 `US`，UnionStudio Designer、UnionStudioNode 的产品页上也是一枚 `US`，跟标签页里的图标对不上（`platform/web/templates/shell.html`、`assets/app.css`）。

### 文档

- `docs/configuration.md` 写明 `icon` 同时用于标签、书签与侧栏品牌位，以及没配图标时的兜底规则。

## [0.9.30] - 2026-12-16

行为变更补版本：日志级别口径归一、插件构建入口去重、界面与文案清理。

### 变更

- 配置里缺 `log.level` 时按 `error` 归一，不再回落到 `info`。与「日志只按级别记录、默认只留错误」的口径一致，缺字段的老配置不会突然开始刷全部级别（`platform/config/config.go`）。
- `usbuild` 构建插件时，工程里已有 `package main` 的 `func main` 就不再注入入口。此前对自带 `main` 的插件也注入，编译报 `main redeclared` / `undefined: impl`，组装 UnionStudioNode 直接失败（`platform/plugin/buildx/build.go`）。
- 删掉副标题遗留样式，`/api/status` 去掉被 `log_root` / `log_level` 取代的冗余字段；选择器与文件对话框补齐全套多语言文案（`i18n.json` 176→201 键，七语言同步）。

### 文档

- `config.example.json`、`docs/configuration.md`、`docs/http-api.md` 去掉已删除的 `log.enabled`，补 `log.level`（默认 `error`）与状态快照里的日志字段。

## 历史补记（0.9.29 → 0.8.0）

以下小节按提交补记：每条对应当时升版本的那一次提交，主题取自提交首行。0.9.24 未单独发布，跳过。
## [0.9.29] - 2026-12-15

- 插件入口改为构建时注入：不落工程目录（`9713fc4`）。

## [0.9.28] - 2026-12-15

- 插件生命周期收敛为五个时态：create/start/stop/destroy/heartbeat（`3596f49`）。

## [0.9.27] - 2026-12-15

- 0.9.27 选择器：选文件模式下点到文件夹时说明原因；地址栏 Esc 只撤回手打内容不回退弹层（`bfd034d`）。

## [0.9.26] - 2026-12-15

- 0.9.26 选择器：路径栏跟随焦点，单击选中项也同步路径并作为确定结果（`e194023`）。

## [0.9.25] - 2026-12-15

- 0.9.25 选择器切换过滤条件时留在当前目录并保留选中项（`4bdda12`）。

## [0.9.23] - 2026-12-15

- 0.9.23 选择器：关闭按钮放大到 30x30、去掉树上方缝隙、插件包可多选批量安装（`d1bd4fa`）。

## [0.9.22] - 2026-12-15

- 0.9.22 选择器支持文件或目录模式：打开工程可直接选 .uspp（`6ae0d75`）。

## [0.9.21] - 2026-12-15

- 0.9.21 目录读不出来时给短原因并可点重试；资源地址带版本号避免吃旧脚本（`798b7e0`）。

## [0.9.20] - 2026-12-15

- 0.9.20 选择器：主目录认产品根/调用方指定，底栏明说确定取什么（`3dc739f`）。

## [0.9.19] - 2026-12-15

- 0.9.19 插件包统一 .usp：安装入口只认 .usp，图标与文案同步（`44f0549`）。

## [0.9.18] - 2026-12-15

- 树的交互修正：双击展开、三角热区、错误提示不再露出对象（`5430457`）。

## [0.9.17] - 2026-12-15

- 选择器改成编辑器的打开对话框：盘符树、图标工具条、路径补全（`fba02f1`）。

## [0.9.16] - 2026-12-15

- feat(explorer): 资源管理器改成编辑器式工程树（类型图标、缩进引导线、主目录起步）（`c7159b9`）。

## [0.9.15] - 2026-12-15

- feat(plugins): 安装插件改用资源管理器选包，不再走系统文件对话框（`1d2622c`）。

## [0.9.14] - 2026-12-14

- feat(fs): 资源管理器成为平台基础能力（面板组件 + 写操作 + 选择器复用，范围可选，兼容 Linux 根目录）（`e4fe246`）。

## [0.9.13] - 2026-12-14

- fix(plugin): US_CONFIG_FILE 落到实例目录并由平台写入，插件包仍全局共享（`f350fd1`）。

## [0.9.12] - 2026-12-14

- feat(plugin): plugin.list 加目录指纹 rev，便于判断目录变化（`e182334`）。

## [0.9.11] - 2026-12-14

- feat(plugin): plugin.list 补健康与页面入口，成为可用服务目录（`495e1f1`）。

## [0.9.10] - 2026-12-14

- feat(plugin): 插件间通信：清单 calls 放行 + 宿主 plugin.list/plugin.call，调用链限 3 层（`f3c169e`）。

## [0.9.9] - 2026-12-14

- fix(buildx): 构建时入口程序被占用给出中文归因，不再透出 CreateFile 原文（`5cf2f76`）。

## [0.9.8] - 2026-12-14

- feat(platform): 语言管理器——实例语言落盘、插件注入 US_LANG、宿主 i18n.get、反代带语言头（`a6a7392`）。

## [0.9.7] - 2026-12-14

- 平台：插件通知进通知中心、日志进日志中心、右下角提示条与能力表接口（`1067327`）。

## [0.9.6] - 2026-12-14

- 平台：单语产品钉死界面语言（`7d5831f`）。

## [0.9.5] - 2026-12-14

- 通知标题跟随界面语言，并去掉重复的元信息（`73a5d76`）。

## [0.9.4] - 2026-12-14

- 设置页依赖字段联动、插件入口随启停开关、探活严格化（`9221a5b`）。

## [0.9.3] - 2026-12-14

- fix: 0.9.3 侧栏插件入口走字典；插件自报名称改读清单（`b26be06`）。

## [0.9.2] - 2026-12-14

- feat: 0.9.2 副标题改中性词，首页指向插件时侧栏补网关入口（`e6cecf1`）。

## [0.9.1] - 2026-12-14

- fix: 0.9.1 配置路径绝对化、插件数据落实例目录、首页回落到内置面板、产品名注入插件（`07c6c22`）。

## [0.9.0] - 2026-12-14

- 0.9.0 产品身份入配置 + 插件构建进内核（`276dfce`）。

## [0.8.0] - 2026-12-14

- 0.8.0 设置页收归内核（`5109b59`）。

## [0.7.0] - 2026-12-13

这一版把设置页收成「一页实现」：页面只在 platform/web，产品只声明数据与保存端点。

### 变更

- `platform/web` 新增 schema 驱动的设置页：`SettingsPage` / `Section` / `Field`（text、number、switch、select、password、path、action），`MountSettings` 提供 `POST /api/settings`，产品只给 `Sections`、`Save` 与 `SaveURL`。页面 HTML、布局、「改动即保存」的交互（开关/下拉立即提交、文本/数字失焦后 400ms 防抖、密码 ≥6 位才提交且成功后清空、无已存密码时不提交启用、目录选择器选中即存）都只有这一份。
- `platform/logx` 新增 `Mount`：`GET /api/logs`、`POST /api/logs/clear` 从 httpserver 抽出，装配了日志管理器的产品一行接入。
- `platform/notify` 新增 `Mount`：五个 `/api/notifications*` 端点同样抽出，路由实现不再复制。
- US 设置页改为 schema 声明：平台（控制台地址 + 导出/导入/重启/停止）、访问控制（开关/用户名/密码/会话时长）、日志（开关/目录/级别/单文件上限/保留天数 + 查看日志入口）、下载（目录）。`/api/config` 与 `/api/auth` 保留，写入规则与设置页共用同一份实现。
- 日志页补一行说明：本页是平台运行日志，请求级日志在各产品设置里单独配置；新增 `logs.note_runtime`。
- 词条：新增 `settings.auth.weak`、`settings.import_confirm`、`settings.log.size_hint`、`settings.log.days_hint`，删除已无引用的 `settings.edit`、`settings.modal_console`、`settings.auth.on`、`settings.auth.off`，七语言同步。

### 保持不变

- 重启/停止、导入/导出、插件「重新扫描」「安装」、日志「清空」仍是动作按钮，语义与确认规则不变。
- 登录与密码、监听切换、受保护插件的行为未回退。

## [0.6.0] - 2026-12-13

这一版收掉控制台里的「刷新」「保存」按钮：日志自己刷，设置改完即存。

### 变更

- 日志页 `/p/logs`：删除「刷新」按钮与「自动刷新」开关，进入页面即按 3 秒节奏自动拉取（仅页面可见时请求，切回可见立刻补一次）；保留向上翻看时的滚动位置、停在底部时跟随最新。控件只剩级别/文件/条数筛选、清空（带确认）与「参数设置」入口。
- 设置页 `/p/settings`：会话控制与日志参数两处「保存」按钮删除，改为改动即保存——开关与下拉在 `change` 时立即提交，文本与数字在失焦后 400ms 防抖提交；保存失败仍用页首错误位展示，成功不加提示、不弹 toast。
- 会话控制防半截输入：启用登录时若尚未保存密码且密码为空，只聚焦密码输入框、不提交；密码满 6 位或已有密码才提交，成功后密码框清空、占位恢复为「留空表示不修改」。
- 目录选择器确认后直接保存并关闭弹层，不再要求再点一次；弹层的确认按钮改为「确定」。
- 删除已无引用的词条 `settings.log.refresh`、`settings.log.auto`、`settings.log_viewer`，七语言同步；`settings.log_viewer_hint` 与 `logs.open_settings` 文案随新交互改写；新增 `common.ok`。

## [0.5.1] - 2026-12-13

### 修复

- 通知浮层头部在 0 条未读时与右侧按钮重复显示「全部已读」：头部改为只承担状态（有未读才写「N 条未读」，读完留空），动作只留右侧按钮。
- 删除已无引用的 `notify.all_read` 词条（七语言同步）。

## [0.5.0] - 2026-12-13

这一版补上通知中心，并把日志查看从设置页下半屏拿出来单独成页：顶栏铃铛看未读，侧栏「日志」看流水。

### 新增

- 通知中心 `platform/notify.Manager`：`info / success / warn / error` 四级，条目带来源组件、标题、正文、业务落点与键值字段；落盘到实例根 `notifications.json`（原子替换写），默认保留 200 条，已读状态持久化。
- 接口：`GET /api/notifications`（`limit` / `level` / `unread` 筛选，返回全量摘要）、`POST /api/notifications/{id}/read`、`POST /api/notifications/read`（全部已读）、`DELETE /api/notifications/{id}`、`POST /api/notifications/clear`。`/api/status` 增加 `notifications` 摘要（总数、未读、错误数、告警数）。
- 接入生产点：平台启动、配置改动被拒、下载失败、插件扫描失败与插件加载失败、发现新版本、更新回滚、请求处理 panic。
- 控制台顶栏通知入口：未读角标随 `/api/status` 刷新，浮层展示时间线（相对时间）、级别点色、来源与字段，可单条删除、全部已读、清空，带 `link` 的通知点击后跳转到对应页面。
- 日志独立成页（`/p/logs`，侧栏「日志」）：内存 / 文件切换、级别与条数筛选、刷新与自动刷新、清空，附当前生效的目录、级别、单文件上限与保留天数。设置页保留参数编辑，并加「查看日志」入口。

### 变更

- 设置页不再内嵌日志查看器：两处各拉一份日志没有意义，查看统一走日志页，配置留在设置页。
- 新增导航词条 `nav.logs` 与通知、日志页文案，七语言同步补齐。

## [0.4.0] - 2026-12-13

这一版把平台自身的运行日志做成可管、可查的一块能力：分级、组件分类、按天落盘、内存回溯，设置页直接能看。

### 新增

- 日志引擎重写：`debug / info / warn / error` 四级，级别可热改；每条带组件名与键值字段，落盘为 JSON 行（`unionstudio-YYYY-MM-DD.jsonl`）；标准输出保留人类可读的单行格式。
- 日志管理器 `platform/logx.Manager`：状态、文件列表（按天倒序、标记当前文件）、内存尾部查询、组件列表、按文件回读（最多回读尾部 8 MiB，`truncated` 标明不全）、清空（先关句柄再删，Windows 下才删得掉）。
- 读取接口 `GET /api/logs`：`limit` 默认 200、上限 2000，支持 `level`、`comp`、`file`；返回开关、目录、级别、滚动与保留参数、组件列表、文件列表与条目。`POST /api/logs/clear` 清空当日文件与内存缓冲。
- 设置页日志区新增级别下拉与「日志查看」面板：内存 / 文件切换、级别与条数筛选、手动刷新、页面可见时 3 秒自动刷新、停在底部时跟随最新、清空前确认。七语言各补词条。

### 变更

- 平台内 26 处 `log.Printf` 全部换成带组件名的结构化调用（app / config / plugin / update / download / restart / stop / protect / license / session / log），插件扫描与更新检查 goroutine 加 panic 兜底。
- `/api/status` 增加 `log_enabled` 与 `log_level`。
- 配置新增 `log.level`，空值按 info；`Default / ApplyDefaults / Validate` 同步，老配置自动补齐。

### 修复

- `Tail` 先截断再过滤导致按组件查询丢记录，改为从新到旧取满再翻转。
- 清空按后缀匹配会误删日志目录里其它 `*.jsonl`，统一要求 `unionstudio-` 前缀。
- 超长 Windows 路径被当成令牌打码，反斜杠计入分隔符。
- `error` 字段被 JSON 编成 `{}`，改为 `.Error()` 字符串。
- 非日志后缀文件名返回 500，改为 400 `bad_file`，并加文件名白名单挡目录穿越。

### 安全

- 最外层 panic 恢复中间件：记录 error 日志（method / path / err / stack），未写响应头时回 500 JSON，并透传 `http.Flusher`，SSE 不受影响。
- 日志字段按键名脱敏（password / token / secret / cookie / authorization 等），形似令牌的值一律打码。

## [0.3.0] - 2026-12-13

这一版把平台从「能跑」推到「能被产品与插件完整使用」：路径选择、授权验证、登录会话三块基础能力补齐，监听面收敛到只剩控制台，控制台按 USN 骨架重做。

### 新增

- 路径选择器：`platform/fspick` 列盘符与目录（扩展名过滤、单次上限 2000 条），接口 `GET /api/fs`、`POST /api/fs/upload`（上传落 `<实例根>/uploads/<时间戳-随机>/` 并回绝对路径）；前端 `picker.js` / `picker.css` 提供 `USPicker.open / pickDir / pickFile / local / remote`，覆盖文件与目录、单选与多选、远端浏览器原生选择与上传进度。
- 授权验证：`platform/license` 支持免费 / 付费 / 试用、到期时间、能力位与自校验授权码（末组为前三组 CRC32 后 4 位）；`GET /api/licenses` 与增删接口；未授权插件在反代、启动、重启三处被拦（`license_required`），参数读写、停用、卸载不拦。
- 登录会话：`platform/session` 提供开关、sha256 迭代 12 万次加盐、HMAC 会话 cookie、中间件与自带登录页；默认关闭，接口 `GET/POST /api/auth`、`POST /api/auth/login|logout`、`GET /api/auth/me`。
- 页面与产品资源：`Page.Icon` 让导航图标归壳子；`RegisterAsset / RegisterStyle / RegisterScript` 让产品只声明资源；`app.Options.Dict` + `MergeDict` 在首次渲染前合并产品词典。
- 示例插件 `http-dl`：把 URL 交给宿主下载队列，页面与接口走 `/plugin/http-dl/`，落盘限制在插件目录。

### 变更

- 平台只保留控制台一个监听：删除 `listen` 配置项、`-listen` 参数、对外 Handler 与 `/api/listen`，`/api/status` 不再返回 `service_listen` / `service_on`；插件挂载去掉 `public` 字段与对外反代，挂载全部与控制台同源。
- 控制台按 USN 骨架重做：236px 侧栏、顶栏标题与副标题、状态 chips、左下角下载浮层；概览只留插件与下载统计卡；设置页两列（平台置顶、外观、界面语言、日志、下载、进程）。
- 下载中心按来源分流：用户下载显示保存路径，插件与升级包只报来源与百分比；删除拆成「移除记录」与「删除文件」两条语义，`DELETE /api/downloads/{id}?file=1` 连文件一起删；浮层支持全选、批量取消 / 移除记录 / 删除文件与行内动作。
- 皮肤从侧栏撤掉，只在设置里改；下载目录改称「默认下载目录」。
- 配置接口回显打码（`AuthConfig.Mask()` 只回 `has_password`），整份保存与导入沿用磁盘账号，避免把密码冲掉。

### 修复

- 产品页面没有字典条目时不再把键名当文案：`NavItem.I18nKey` 只在字典确有该键时输出，文案按字典 → `Page.Label` → id 回落；`Page.Sub` 直接给副标题；壳子仅在键非空时输出 `data-i18n`；前端 `applyI18n` 缺键且节点已有文本时不覆盖。
- 控制台地址弹层引用不存在的文案键（标签显示成 `settings.console`），改用 `settings.edit_console`，弹层标题键统一为 `settings.modal_console`。
- Windows 实例锁改按进程退出码判断持有者存活，强杀后不再残留死锁。
- 界面全站文案失效（`t()` 改读后端注入的 `window.__i18n`）与设置页保存丢失 `shared_dir` / `update`（以已加载配置为基线，只覆盖界面可编辑字段）。
- 全局 `[hidden]` 兜底，避免组件 `display` 压过 `hidden`。

### 说明

- 0.2.0 / 0.2.1 / 0.2.2 是同一轮内的内部迭代（骨架资源、选择器与授权、导航文案），未单独对外发布，已合并进本节。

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

