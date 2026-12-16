# 配置说明

本篇说明 `config.json` 的全部字段、类型、默认值、取值范围与校验规则。接口读写见 [http-api.md](http-api.md)，插件参数的 `scope` 语义见 [plugins.md](plugins.md)。

## 1. 文件位置

- 默认读工作目录下的 `config.json`，启动参数 `-config` 可指定别的路径。
- 文件不存在时首次启动自动写出一份默认配置。
- 配置文件所在目录即实例根：插件运行态、下载目录、日志目录都相对它解析。

## 2. 完整示例

```json
{
  "admin_listen": "127.0.0.1:8081",
  "shared_dir": "D:\\UnionStudio\\shared",
  "log": {
    "dir": "logs",
    "max_size_mb": 0,
    "keep_days": 7,
    "level": "error"
  },
  "download": {
    "dir": "downloads",
    "parallel": 2
  },
  "update": {
    "feed_url": "",
    "channel": "stable",
    "auto_check": true,
    "check_interval_hours": 24,
    "allow_insecure": false,
    "allow_downgrade": false
  },
  "plugins": []
}
```

## 3. 顶层字段

| 字段 | 类型 | 默认值 | 校验规则 |
| --- | --- | --- | --- |
| `admin_listen` | string | `127.0.0.1:8081` | 合法 `host:port`，端口 1..65535；控制台唯一监听 |
| `shared_dir` | string | 见第 6 节 | 不能为空；跨实例共享数据根 |
| `log` | object | 见第 4 节 | 日志落盘行为 |
| `download` | object | 见第 5 节 | 下载队列行为 |
| `update` | object | 见第 7 节 | 更新检查行为 |
| `plugins` | array | `[]` | 本机插件选择，见第 8 节 |
| `product` | object | 见第 11 节 | 产品身份与首页 |

## 4. `log` 字段

| 字段 | 类型 | 默认值 | 取值范围与说明 |
| --- | --- | --- | --- |
| `level` | string | `error` | 最低记录级别：`debug` / `info` / `warn` / `error`，只记这一级及以上；`error` 及以上永远落盘，写错一个词按 `error` 处理 |
| `dir` | string | `logs` | 相对实例根目录；不能为空 |
| `max_size_mb` | number | `0` | 单个日志文件上限，0..1024；0 表示不限制 |
| `keep_days` | number | `7` | 保留天数，0..3650；0 表示不清理 |

这里没有"总开关"：日志按级别记录，`error` 及以上一律落盘，因此也不存在"关掉日志"的配置项。

## 5. `download` 字段

| 字段 | 类型 | 默认值 | 取值范围与说明 |
| --- | --- | --- | --- |
| `dir` | string | `downloads` | 落盘根目录，相对实例根；不能为空 |
| `parallel` | number | `2` | 同时下载数，0..16；0 按 2 处理 |

## 6. `shared_dir` 解析规则

共享根是唯一不落在实例根下的目录：同一插件在多个实例里看到同一份共享数据。

- 启动时环境变量 `US_SHARED_DIR` 非空则优先采用。
- 未设置时缺省为 `<主目录>/.unionstudio/shared`（Windows 上是 `%USERPROFILE%`）。
- 支持 `~` 与 `~/` 展开；相对路径按实例根解析。
- 配置里显式填写绝对路径可固定到具体位置。

## 7. `update` 字段

| 字段 | 类型 | 默认值 | 取值范围与说明 |
| --- | --- | --- | --- |
| `feed_url` | string | `""` | 更新清单地址；为空表示本机不检查更新。非空时必须 `https://`，除非打开 `allow_insecure` |
| `channel` | string | `stable` | 通道；目前只使用 `stable`，字段保留 |
| `auto_check` | bool | `true` | 是否按间隔自动检查；只更新状态提示，不自动安装 |
| `check_interval_hours` | number | `24` | 检查间隔，1..168 小时 |
| `allow_insecure` | bool | `false` | 允许 `http://` 与自签证书的更新源；界面必须标注风险 |
| `allow_downgrade` | bool | `false` | 默认拒绝降级；只有配置里放行且界面上二次确认后才允许安装更旧版本，降级同样验签 |

## 8. `plugins[]` 条目

只存本机对插件的选择，插件本体在共享根的插件池目录里。

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | string | 插件 id，非空、不超过 64 字符，条目间不可重复 |
| `disabled` | bool | 停用标志；停用只改标志，目录与参数保留 |
| `values` | object | 清单声明过的参数值，键值均为字符串 |

目录里没有对应插件的条目标记为「目录缺失」，不会被自动删除。

## 9. 校验规则汇总

- `admin_listen` 必须是可解析的 `host:port`，端口 1..65535。
- `log.dir` 不能为空；`level` 只能是 `debug`/`info`/`warn`/`error`；`max_size_mb` 0..1024；`keep_days` 0..3650。
- `download.dir` 不能为空；`parallel` 0..16。
- `shared_dir` 不能为空。
- `update.feed_url` 非 https 时必须显式打开 `allow_insecure`；`check_interval_hours` 1..168。
- `plugins[]` 条目 `id` 非空、≤64 字符且不可重复。
- `product.landing` 必须是平台内路径（以 `/` 开头）。

校验失败的配置不落地：内存配置退回改动前，文件写回上一份合法配置，界面顶部给出被拒绝的原因。

## 10. 热加载与导入导出

- 配置文件每秒轮询一次；页面改动、手工改动文件都会被监听并热应用。
- 外部改动非法时拒绝应用，写回上一份合法配置；被忽略的受保护插件在响应 `ignored` 中列出。
- 导出文件为信封格式：`export` 元数据加 `config` 段，格式版本 `schema: 2`；导入按 `product_id` 校验来源。

## 11. `product` 字段

| 字段 | 类型 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `name` | string | 内核默认名 | 控制台标题与状态接口里的产品名 |
| `tab` | string | 同 `name` | 浏览器标签上的产品名，见下 |
| `icon` | string | 空 | 浏览器标签、书签与侧栏品牌位的产品图标，见下 |
| `landing` | string | 空 | 首页指向哪里，见下 |

`landing` 是**产品级配置**，只写在配置文件里，界面不提供配置项：

- 指向插件入口 `/plugin/<id>/`：这个插件就是首页。启动时进它，侧栏里它和其他自带界面的插件各占一格，除此之外没有区别。
- 指向平台页面 `/p/<id>`：首页就是那一页。
- 留空：首页是面板（第一个能看的插件页面）；面板一个都看不了时进日志页。

插件自带界面（`ui.mode=custom`）一旦在跑就自动出现在侧栏，停掉就整格收起，不需要额外登记。

`tab` 与 `icon` 同样是**产品级配置**，界面不提供配置项：一个浏览器里同时开着好几个产品时，标签页只写页面名（插件、日志）就分不清谁是谁，所以标签文字按 `产品名 · 页面名` 拼，图标由各产品自带一份。

- `icon` 只接受两种取值：平台内路径（`/assets/...`）或内联图标（`data:image/...`）。外链图标等于让浏览器去第三方取图，控制台就不再是自洽的一页，配置校验会拒绝。
- 同一张 `icon` 也用在侧栏左上角的品牌位：那里显示的是产品自己的图标，不是内核的标记。没配 `icon` 时按产品名取两个字母兜底（`UnionStudio Designer` → `UD`）。
- 组合工程不用改内核：把 `tab` / `icon` 写进 `assembly.json`，组装时原样落到 `config.json` 的 `product` 段。
