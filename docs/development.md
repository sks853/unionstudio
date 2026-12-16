# 构建、测试与验收

本篇说明工程布局、本地构建、版本注入、签名工具与阶段出口条件。运行与页面流程见 [usage.md](usage.md)。

## 1. 工程布局

- Go 模块名 `unionstudio`，`go 1.24`；版本号唯一来源是根目录 `VERSION`（当前 `0.9.30`）。
- `cmd/unionstudio` 只依赖 `platform/*`，不写业务装配；产品通过 `platform.Run` 传入自己的模块与页面。
- `platform/` 内部分包：`app`、`config`、`plugin`（含 `sdk`、`buildx`）、`download`、`update`、`httpserver`、`web`、`host`、`auth`、`session`、`license`、`listen`、`logx`、`notify`、`fspick`、`instancelock`、`relaunch`。
- 更新包是叶子包：`platform/update` 只依赖标准库与 `platform/download`、`platform/relaunch`，不引用 `httpserver`、`app`、`plugin`。

## 2. 本地构建

Windows：

```powershell
pwsh -File scripts/build.ps1 [-OutDir bin] [-UpdatePubKey <hex>]
```

- 产物：`bin/unionstudio.exe`。
- `-OutDir` 缺省 `bin`；`-UpdatePubKey` 为更新包验签公钥（hex，32 字节），留空时二进制不带公钥，带签名的更新包会被拒绝，只适合本地调试。

POSIX：

```sh
make build      # go build -trimpath -ldflags ... -o bin/unionstudio ./cmd/unionstudio
make test       # go test ./...
make vet        # go vet ./...
make fmt-check  # gofmt -l .，有输出即失败
```

## 3. 版本与构建信息注入

构建脚本读取 `VERSION`，通过 `-ldflags` 注入：

- `main.version`、`main.commit`、`main.buildTime`：产品版本、短提交号、UTC 构建时间。
- `unionstudio/platform/update.updatePubKeyHex`：更新包验签公钥 hex。

提交号在存在 `.git` 时取 `git rev-parse --short HEAD`，否则记为 `none`。

## 4. 签名工具

### 4.1 更新包签名（`cmd/updatesign`）

更新包签名密钥与保护清单签名密钥相互独立。

```sh
go run ./cmd/updatesign keygen
go run ./cmd/updatesign sign -key <私钥hex> -version 0.9.1 -sha256 <hex> -size <字节数>
go run ./cmd/updatesign verify -pub <公钥hex> -version 0.9.1 -sha256 <hex> -size <字节数> -sig <base64>
```

- 算法 Ed25519；签名原文为 `version|sha256|size`，段序固定。
- `sign` 输出 base64 标准编码签名串；`verify` 通过打印 `OK 签名校验通过`，失败退出码 1。
- 私钥不进仓库；公钥编译进二进制。

### 4.2 保护清单签名（`cmd/protectsign`）

`devkey` / `keygen` / `sign` / `verify` 子命令维护固化清单密钥，与更新包密钥分开保管。内置开发私钥仅供本地自测，发布构建必须换成正式公钥。

### 4.3 更新包校验、替换与回滚

三层更新（平台自身替换 exe、插件替换插件目录、产品改 `product.json` 与多个插件）共用一条链路：检查 → 下载 → 校验 → 停旧 → 替换 → 启新 → 健康确认 / 回滚。

- 校验：sha256 必验；`sig` 用编译进二进制的公钥验 Ed25519 签名，签名原文 `version|sha256|size`。校验失败删除文件并给出可读原因（下载不完整 / 校验和不符 / 签名无效）。
- 替换前写 `<instance>/update/pending.json` 待决记录。
- Windows 替换（环境：Windows 10.0.19044、windows/amd64、go1.26.5，真机实测）：
  - 同目录重命名运行中的 exe：可行。另一进程对正在运行的映像调用 `os.Rename`，成功返回，磁盘上出现 `.old` 文件，原进程继续运行到退出。
  - 直接覆盖运行中的 exe：本机实测也能成功，未复现 `ERROR_SHARING_VIOLATION`；但这一步在不同 Windows 版本 / 杀软环境下不可依赖，所以实现不走覆盖。
  - 实际替换走两次纯改名：`exe → exe.old`、`新文件 → exe`；任一步失败把 `.old` 挪回并删掉 `pending.json`。
  - 回滚同样走两次改名：先把当前（新版本）映像改名为 `exe.failed`，再把 `.old` 改回 `exe`，避开「覆盖正在运行的映像」这条不可靠路径；回滚后由平台拉起恢复后的版本并退出。
  - 改名在目标短暂占用时退避重试；两次改名都不可行（文件被锁 / 杀软锁定等）时，复制当前 exe 为 `update/updater.exe`，以看护参数 `--wait-pid` / `--replace` / `--new` 拉起，等主进程退出后再完成替换。
- 新进程监听成功后由 `ConfirmHealthy()` 写 `update/ok`，清掉 `pending.json` 与 `exe.old`。
- 宽限窗口 5 分钟；到期未确认健康，`RecoverOnStart()` 自动回滚到旧版本，记录原因「更新后未成功启动」，回滚不碰配置与数据目录。
- 只做全量包；必须点确认才应用；通道目前只使用 `stable`；更新源只允许 `https`，除非配置 `allow_insecure`；低于当前版本的包默认拒绝降级，显式确认后才允许，降级同样验签。

更新清单（`update.json`）格式：

```json
{
  "schema": 1,
  "channel": "stable",
  "releases": [
    {
      "version": "0.9.1",
      "date": "2026-12-12",
      "notes": "本次更新说明",
      "assets": {
        "windows-amd64": {
          "url": "https://example.com/unionstudio-0.9.1-windows-amd64.zip",
          "sha256": "<hex>",
          "size": 12345678,
          "sig": "<base64>"
        }
      }
    }
  ]
}
```

release 另有可选字段 `min_platform`（要求的最低平台版本）；`assets` 的键为 `GOOS-GOARCH`。

## 5. 目录与共享根

- 共享根默认 `<主目录>/.unionstudio/shared`，可用配置 `shared_dir` 或环境变量 `US_SHARED_DIR` 覆盖；不放在任何 git 仓库内。
- 构建产物只留在 `bin/`；测试后立即清理临时进程与临时文件，还原被改动的配置与环境变量。

## 6. 阶段一出口条件

逐条验收：

1. **构建与测试全过**：`go build` 成功，`go test ./...`、`go vet ./...`、`gofmt -l .` 全部通过。
2. **空平台独立启动**：不带任何业务模块的内核可以独立启动，页面完整、接口可用。
3. **插件全链路**：安装、握手、参数注入、调用、常驻生命周期、心跳判定、卸载整条链路可用。
4. **通用下载**：单文件下载、sha256 校验、取消、断点续传、失败原因落盘均可用。
5. **保护三条路径**：改配置、调管理接口、插件回调三条路径都能拦住受保护项并给出原因。
6. **UI 规范**：页面布局、文案与交互符合规范；没有解释平台内部规则的说明小字，没有点了就报错的按钮。
7. **文档一致**：本文档与代码中的字段、接口、环境变量逐项一致。
8. **版本与产物**：版本号取 `VERSION`，工作区提交干净，构建产物只出现在 `bin/`。
9. **更新与回滚**：能从 `0.1.0` 更新到 `0.1.1` 并成功回滚一次；升级方向与回滚方向都要有截图或命令输出为证。

### 本机验收记录

两个方向均已真机跑过，可复现的观察点如下：

- **升级方向**：`0.1.0` 实例执行 `check → download → verify → apply` 后，日志出现 `UnionStudio 0.1.1 启动`；`GET /api/status` 的 `version` 变为 `0.1.1`；`update/pending.json` 与 `unionstudio.exe.old` 已被清掉，`update/ok` 存在。
- **回滚方向**：把 `update/ok` 变成不可写（或删掉），使新版本写健康标记失败，`pending.json` 保留；把 `pending.json` 的 `started_at` 改成早于宽限窗口后启动，日志出现 `[更新] 已回滚到 0.1.0，原因：更新后未成功启动`，随后新进程 `version` 为 `0.1.0`，`pending.json` 消失。
- **容易踩的点**：`ok` 标记只认普通文件——`update/ok` 若是同名目录，不能当成「已确认健康」，否则会把一次未确认的更新误判为成功。这条逻辑已在 `RecoverOnStart` 里按此实现。

补充条件：

- `cmd/unionstudio` 只依赖 `platform/*`。
- 示例产品接入点不超过 20 行（参考 `examples/hello/main.go`）。
