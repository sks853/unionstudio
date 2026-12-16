# UnionStudio

UnionStudio 是平台内核：只提供平台能力（配置、插件、下载、更新、页面与管理接口），业务能力全部由插件提供。插件协议固定为 v1，见 [docs/plugin-api.md](docs/plugin-api.md)。

## 平台内核与产品

本仓库（Go 模块 `unionstudio`）只包含内核：`platform/*` 与 `cmd/unionstudio`。内核不认识任何业务名词，不内置上游、模型、网关之类的业务配置面。

产品是跑在内核上的完整程序，插件只是它的业务实现方式，不等于一组插件：

- `UnionStudioNode`（USN）：路由网关。页面与接口跑在平台上，附带 `product.json` 与打包脚本，自身不带内核代码。
- `UnionStudioEngine`（USE）：本机模型推理服务。模型库扫描、实例托管、下载中心、OpenAI 兼容入口，自带界面与运行时。

USE 目前仍是独立实现，迁到内核属于后续工作，不改变它的定位。

## 内核提供的能力

| 能力 | 说明 |
| --- | --- |
| 插件框架 | 一次性插件（`oneshot`）与常驻插件（`service`）两种形态，清单校验、握手、生命周期托管、心跳判定 |
| 端口与反代 | 端口由用户在插件页面填写，平台检测占用；挂载与控制台同源，`GET /plugin/<id>/*` 反代到插件 http 端口 |
| 下载队列 | 通用文件下载：排队、限流、sha256 校验、取消、断点续传、失败原因落盘 |
| 更新链路 | 平台自身、插件、产品三层共用一条链路：检查 → 下载 → 校验 → 停旧 → 替换 → 启新 → 健康确认 / 回滚 |
| 管理接口 | 状态、配置、插件、下载、保护、更新的全部 `/api/*` 接口，见 [docs/http-api.md](docs/http-api.md) |
| 页面 | 概览、插件、设置三个内置页面，支持注册自定义页面 |

## 代码布局

```
cmd/unionstudio/   内核可执行外壳：只解析参数，装配交给 platform.Run
cmd/updatesign/    更新包签名工具：keygen / sign / verify
cmd/protectsign/   固化清单签名工具：devkey / keygen / sign / verify
platform/          平台内核包（配置、插件、下载、更新、页面、保护、监听等）
examples/          一次性插件、常驻插件与最小产品接入点示例
docs/              协议、插件、接口、配置、开发与使用文档
```

## 快速开始

需要 Go 1.24 或更高。

```powershell
pwsh -File scripts/build.ps1      # 构建，产物在 bin/unionstudio.exe
./bin/unionstudio.exe             # 运行，读工作目录的 config.json
```

首次启动生成一份默认配置：控制台 `127.0.0.1:8081`。打开 `http://127.0.0.1:8081/`，在插件页面安装插件包并填写参数即可。配置项与校验规则见 [docs/configuration.md](docs/configuration.md)。

POSIX 环境用 `make build`；开发时直接 `go run ./cmd/unionstudio`。

## 版本与许可

版本号唯一来源是根目录 `VERSION`，构建时注入产物，当前为 `0.1.0`。构建、测试、签名工具与阶段出口条件见 [docs/development.md](docs/development.md)。

[MIT](LICENSE)
