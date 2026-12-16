// Package app 是平台的启动骨架：把配置、日志、插件、下载、保护、页面与服务
// 按固定顺序装配起来，然后把进程交给信号处理。
//
// 装配顺序是有依赖的：配置先于一切（其它东西都要读它），日志紧跟着配置
// （后面每一步失败都要能记下来），保护清单在插件之前（插件扫描时就要知道
// 谁不能停），页面在服务之前（服务要能渲染）。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"unionstudio/platform/auth"
	"unionstudio/platform/config"
	"unionstudio/platform/download"
	"unionstudio/platform/host"
	"unionstudio/platform/httpserver"
	"unionstudio/platform/instancelock"
	"unionstudio/platform/license"
	"unionstudio/platform/listen"
	"unionstudio/platform/logx"
	"unionstudio/platform/notify"
	"unionstudio/platform/plugin"
	"unionstudio/platform/relaunch"
	"unionstudio/platform/session"
	"unionstudio/platform/update"
	"unionstudio/platform/web"
)

// 常量：配置文件的轮询间隔、重启时旧进程退出到新进程启动之间的间隔。
const (
	watchInterval = time.Second
	restartDelay  = 5 * time.Second
)

// Options 是一个产品的全部接入点。
//
// 产品只需给出名字、版本、自己的模块与页面，以及要固化的 id 列表；
// 平台负责剩下的装配工作。产品不需要、也不应该知道平台内部用了哪些包。
type Options struct {
	Name       string
	Version    string
	Commit     string
	BuildTime  string
	ConfigPath string
	// Lang 是产品唯一支持的语言（如 "zh"）。界面文案全在页面里定稿、
	// 没有多语言版本的产品要填它：否则浏览器 Accept-Language 是英文时，
	// 就会出现壳子英文、正文中文的割裂。留空表示按请求协商。
	Lang string

	// Modules 是产品注册的路由与后台服务。
	Modules []httpserver.Module
	// Pages 是产品注册的页面；与内置页面同 id 时覆盖内置实现。
	Pages []web.Page
	// Dict 是产品自己的词典（语言 → 键 → 文案），与平台词典同机制合并，
	// 产品同名键优先。产品页面要新增导航项或标题，只需在这里补词条，
	// 不必去改壳子，也不必在浏览器里用定时器改文字。
	Dict map[string]map[string]string
	// Protected 是产品编译进二进制的受保护 id，不受 protect.json 影响。
	Protected []string
	// HostMethods 让产品追加自己的宿主方法；传 nil 表示只提供平台内置的那几组。
	HostMethods func(*host.Dispatcher)

	// ProtectPinsJSON 是编译进二进制的固化清单（JSON）。它优先于磁盘上的
	// protect.json：运行时删掉文件也去不掉这些条目。
	ProtectPinsJSON string
}

// App 是装配完成、尚未启动的运行期句柄。
type App struct {
	opts     Options
	cfg      *config.Store
	lock     *instancelock.Lock
	logger   *logx.Logger
	logs     *logx.Manager
	notes    *notify.Manager
	guard    *auth.Set
	dl       *download.Queue
	hosts    *host.Dispatcher
	pm       *plugin.Manager
	upd      *update.Manager
	renderer *web.Renderer
	srv      *httpserver.Server
	admin    *listen.Server
}

// Run 装配并运行平台，直到收到信号或管理接口触发退出。
// 返回 nil 表示正常停止；返回错误表示启动阶段就没起来。
func Run(opts Options) error {
	application, err := New(opts)
	if err != nil {
		return err
	}
	return application.Run()
}

// New 只装配，不监听端口。测试可以拿到装配结果直接调 handler。
func New(opts Options) (*App, error) {
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = "UnionStudio"
	}
	opts.Name = name
	if strings.TrimSpace(opts.ConfigPath) == "" {
		opts.ConfigPath = "config.json"
	}

	st, err := config.Load(opts.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("加载配置失败: %w", err)
	}
	cfg := st.Snapshot()

	// 组合工程可以在配置里给产品改名：内核二进制不变，产品身份跟着实例走。
	if p := strings.TrimSpace(cfg.Product.Name); p != "" {
		opts.Name = p
		name = p
	}

	// 实例根就是配置文件所在目录：plugins、data、tmp、downloads、logs 全在它下面。
	// 先拿到独占锁，再碰任何一个目录——同一个实例根跑两个进程会互相覆盖插件目录。
	dir := st.Dir()
	lock, err := instancelock.Acquire(dir, name)
	if err != nil {
		return nil, err
	}
	// 从这里开始任何失败路径都要把锁放掉，否则用户只能手工删锁文件。
	fail := func(err error) (*App, error) {
		_ = lock.Release()
		return nil, err
	}

	// 日志目录先解析成绝对路径：子进程与落盘位置都要靠这份路径，相对路径会互相打架。
	logDir := absPath(dir, cfg.Log.Dir)
	logLevel := logx.ParseLevel(cfg.Log.Level)
	logger, logErr := logx.Open(logx.Options{
		Dir:       logDir,
		MaxSizeMB: cfg.Log.MaxSizeMB,
		KeepDays:  cfg.Log.KeepDays,
		Level:     logLevel,
		Ring:      500,
	})
	if logErr != nil {
		// 日志目录不可写不该阻止启动：降级为只写标准输出，并把这个事实说出来。
		logger.Warn("log", "日志目录不可写，本次只输出到标准输出", "dir", logDir, "err", logErr)
	}
	// 管理器把日志器、配置参数与管理面读接口接在一起：热更新走它的 Reconfigure，
	// /api/logs 也从它读内存缓冲与文件清单。
	logs := logx.NewManager(logger, logx.ManagerOptions{
		Dir:       logDir,
		MaxSizeMB: cfg.Log.MaxSizeMB,
		KeepDays:  cfg.Log.KeepDays,
		Level:     logLevel,
		Ring:      500,
	})
	// 标准库与第三方日志仍汇入同一个落盘句柄；级别、前缀全部清空，避免每一行
	// 再套一层重复的时间戳与组件名，结构化记录自己已经带了这些信息。
	log.SetOutput(logger)
	log.SetFlags(0)
	log.SetPrefix("")

	// 通知中心与日志共用实例根，但各自落盘：日志会按天滚动、可以被清空，
	// 通知带着已读状态，不该被日志的滚动与清理带走。
	notes, nerr := notify.Open(dir, notify.DefaultLimit)
	if nerr != nil {
		// 通知文件坏了只是丢掉历史，平台照常启动，并把原因记进日志。
		logger.Warn("notify", "通知记录不可用，本次以空列表启动", "err", nerr)
	}

	guard, err := auth.Load(filepath.Join(dir, "protect.json"))
	if err != nil {
		// 清单坏了要能看见，但不能因此起不来：平台仍然可用，只是少了签名保护。
		logger.Warn("protect", "固化清单不可用", "err", err)
		guard = auth.Empty()
	}
	// 编译期清单优先：它是二进制的一部分，删不掉、改不了。
	if raw := strings.TrimSpace(opts.ProtectPinsJSON); raw != "" {
		builtin, err := auth.Parse([]byte(raw))
		if err != nil {
			logger.Warn("protect", "编译期固化清单解析失败，已忽略", "err", err)
		} else {
			builtin.Merge(guard)
			guard = builtin
		}
	}
	for _, r := range guard.Rejected() {
		logger.Warn("protect", "条目被忽略", "id", r.ID, "reason", r.Reason)
	}

	dlRoot := absPath(dir, cfg.Download.Dir)
	queue := download.NewQueue(dlRoot, cfg.Download.Parallel)
	// 下载失败是用户主动发起、又需要人接手的事：记成通知，而不是只留在浮层里。
	queue.OnChange(func(j download.Job) {
		if j.State != download.StateFailed {
			return
		}
		notes.Publish(notify.In{
			Level:  notify.LevelWarn,
			Source: "download",
			Title:  "下载失败",
			Body:   j.Err,
			Fields: map[string]string{"dest": j.Dest, "id": j.ID},
		})
	})

	hosts := host.New()
	admin := &pluginAdmin{}
	// 插件间通信同样先拿适配器、装配完管理器再回填（管理器构造需要宿主分发器）。
	peers := &peersAdapter{}
	hosts.RegisterCore(host.Core{Download: &downloadAdapter{q: queue}, Plugins: admin, Peers: peers})
	if opts.HostMethods != nil {
		opts.HostMethods(hosts)
	}

	// 插件包与共享配置都在共享根下，所有实例共用一份；
	// 实例只派生运行态（tmp/data/log）。
	sharedRoot := resolveShared(dir, cfg.SharedDir)
	pm := plugin.New(filepath.Join(sharedRoot, "plugins"), st, hosts)
	pm.SetGuard(guard, opts.Protected)
	pm.SetPaths(dir, sharedRoot)
	// 产品名传给插件：插件页面标题与自报名称读它，避免插件里再写死一个名字。
	pm.SetProduct(name)
	// 插件写日志、发通知都落到平台自己的能力上：日志进日志中心（按插件分组件），
	// 通知进通知中心（落盘、进铃铛、右下角弹一下）。插件作者不用自己造一套。
	pm.SetHooks(
		func(pluginID, level, msg string) { logger.Logf(toLogLevel(level), "plugin/"+pluginID, "%s", msg) },
		func(pluginID, level, text string) {
			notes.Publish(notify.In{
				Level:  notifyLevel(level),
				Source: "插件 " + pluginID,
				Title:  text,
				Fields: map[string]string{"plugin": pluginID},
			})
		},
	)
	admin.m = pm
	peers.m = pm

	renderer, err := web.New(opts.Pages)
	if err != nil {
		return fail(err)
	}
	// 产品词典必须在第一次渲染前合进来：导航文案在服务端就要算好，
	// 晚一步就只能靠前端补字，那正是我们要避免的。
	renderer.MergeDict(opts.Dict)

	// 语言管理器：浏览器偏好因人而异，插件进程看不到；实例语言落盘在配置里，
	// 这里把它作为唯一答案交出去——插件启动时进 US_LANG，运行中靠 i18n.get 问。
	// 单语产品钉死自己的语言，插件也就只可能拿到那一种。
	langNow := func() string {
		if l := strings.TrimSpace(opts.Lang); l != "" {
			return l
		}
		if l := strings.TrimSpace(st.Snapshot().Lang); l != "" {
			return l
		}
		return web.DefaultLang
	}
	pm.SetLangProvider(langNow)
	hosts.Register("i18n.get", func(host.Call) host.Reply {
		return host.Reply{OK: true, Result: map[string]any{
			"lang": langNow(), "languages": renderer.Langs(),
		}}
	})

	// 插件授权表与登录会话都是实例级的基础能力：前者读 licenses.json，
	// 后者需要一把落在实例目录的签名密钥。任一项装不起来只是能力缺失，
	// 不该阻止平台启动——面板仍要能用。
	lics, err := license.Open(filepath.Join(dir, "licenses.json"))
	if err != nil {
		logger.Warn("license", "许可证文件不可用，按全部免费处理", "err", err)
		lics = nil
	}
	sess, err := session.Open(dir)
	if err != nil {
		logger.Warn("session", "会话模块不可用", "err", err)
		sess = nil
	}

	// 更新能力只在配置里给了 feed_url 时装配：没有更新源就没有可检查的东西，
	// 界面上该能力整体显示为不可用，而不是留一个永远失败的按钮。
	var upd *update.Manager
	if feed := strings.TrimSpace(cfg.Update.FeedURL); feed != "" {
		exe, err := os.Executable()
		if err != nil {
			logger.Warn("update", "无法定位可执行文件，更新能力已关闭", "err", err)
		} else {
			m, err := update.NewManager(update.Options{
				FeedURL:        feed,
				CurrentVersion: opts.Version,
				InstanceRoot:   dir,
				ExePath:        exe,
				AllowInsecure:  cfg.Update.AllowInsecure,
				// 降级必须同时在配置里放行、并在界面上确认：默认拒绝。
				AllowDowngrade: cfg.Update.AllowDowngrade,
			})
			if err != nil {
				logger.Warn("update", "装配失败，更新能力已关闭", "err", err)
			} else {
				upd = m
			}
		}
	}

	srv := httpserver.New(httpserver.Deps{
		Store:         st,
		Plugins:       pm,
		Downloads:     queue,
		Updates:       upd,
		Guard:         guard,
		Compiled:      opts.Protected,
		Renderer:      renderer,
		Licenses:      lics,
		Sessions:      sess,
		Logs:          logs,
		Notifications: notes,
		Modules:       opts.Modules,
		Hosts:         hosts,
		Info: httpserver.Info{
			Name: opts.Name, Version: opts.Version, Commit: opts.Commit, Built: opts.BuildTime,
			Lang: strings.TrimSpace(opts.Lang),
			// 产品首页由组合工程在配置里指定（通常是插件反代入口），留空按内置面板。
			Landing: strings.TrimSpace(cfg.Product.Landing),
			// 标签文字与图标同样是产品级配置：同一浏览器开多个产品时才分得清。
			Tab:  strings.TrimSpace(cfg.Product.Tab),
			Icon: strings.TrimSpace(cfg.Product.Icon),
		},
		// 闭包读当前配置：shared_dir 改了之后状态页立刻显示新路径。
		SharedDir: func() string { return resolveShared(dir, st.Snapshot().SharedDir) },
		StartedAt: time.Now(),
	})
	if sess != nil {
		// 首次装配后立刻按配置生效；此后配置热更新由 OnChange 推过去。
		acfg := st.Snapshot().Auth
		ttl := time.Duration(acfg.SessionTTL) * time.Second
		if ttl <= 0 {
			ttl = config.DefaultSessionTTL
		}
		sess.Configure(acfg.Enabled, acfg.User, acfg.PassHash, acfg.Salt, ttl)
		st.OnChange(func(c *config.Config, err error) {
			if c == nil || err != nil {
				return
			}
			ttl := time.Duration(c.Auth.SessionTTL) * time.Second
			if ttl <= 0 {
				ttl = config.DefaultSessionTTL
			}
			sess.Configure(c.Auth.Enabled, c.Auth.User, c.Auth.PassHash, c.Auth.Salt, ttl)
		})
	}

	return &App{
		opts: opts, cfg: st, lock: lock, logger: logger, logs: logs, notes: notes, guard: guard,
		dl: queue, hosts: hosts, pm: pm, upd: upd, renderer: renderer, srv: srv,
	}, nil
}

// Run 启动监听、拉起后台循环，并阻塞到进程该退出为止。
func (a *App) Run() error {
	cfg := a.cfg.Snapshot()
	adminAddr := strings.TrimSpace(cfg.AdminListen)
	if adminAddr == "" {
		adminAddr = config.DefaultAdminListen
	}

	ctx, stop := signalContext()
	defer stop()
	// 正常停止、启动失败、收尾异常都要放锁：锁文件残留会挡住下一次启动。
	defer a.release()

	// 上次更新是否成功要在其它东西起来之前判定：回滚失败时宁可这一次带着旧版本
	// 干净启动，也不要让插件与监听挂在半个新版本上。
	if a.upd != nil {
		if rec, err := a.upd.RecoverOnStart(ctx); err != nil {
			a.logger.Error("update", "启动恢复检查失败", "err", err)
		} else if rec.RolledBack {
			a.logger.Warn("update", "已回滚", "old_version", rec.OldVersion, "reason", rec.Reason)
			a.post(notify.In{
				Level:  notify.LevelError,
				Source: "update",
				Title:  "更新失败，已回滚到 " + rec.OldVersion,
				Body:   rec.Reason,
			})
			if rec.Restart {
				// 回滚只换了磁盘上的文件，内存里跑的还是失败的那个版本：
				// 放锁、拉起恢复后的可执行文件、退出，让用户看到的是旧版本。
				a.release()
				_ = a.logger.Close()
				if err := relaunch.Spawn("", restartDelay, os.Args[1:]); err != nil {
					a.logger.Error("update", "回滚后重启失败，请手动启动", "err", err)
					return err
				}
				return nil
			}
		}
	}

	// 配置变化（面板改的或手改文件的）统一在这里分发下去。
	a.cfg.OnChange(func(c *config.Config, cause error) {
		if cause != nil {
			a.logger.Warn("config", "外部改动被拒", "err", cause)
			a.post(notify.In{
				Level:  notify.LevelWarn,
				Source: "config",
				Title:  "配置文件改动被拒绝",
				Body:   cause.Error(),
				Link:   "/p/settings",
			})
		}
		if c == nil {
			return
		}
		// 热更新走管理器：它同时更新自身记录的配置快照，供 Status() 与 /api/logs 读取。
		a.logs.Reconfigure(absPath(a.cfg.Dir(), c.Log.Dir), c.Log.MaxSizeMB, c.Log.KeepDays, logx.ParseLevel(c.Log.Level))
		// 共享根改了就地生效：插件下次启动进程时拿到新路径。
		a.pm.SetPaths(a.cfg.Dir(), resolveShared(a.cfg.Dir(), c.SharedDir))
		go a.pm.SyncConfig(ctx)
	})
	a.cfg.Watch(ctx, watchInterval)

	a.admin = listen.New(a.srv.AdminHandler())
	a.srv.SetAdminListen(a.admin)

	a.srv.SetStop(func() {
		a.logger.Info("stop", "收到停止请求")
		stop()
	})
	a.srv.SetRestart(func() {
		a.logger.Info("restart", "收到重启请求，启动看护进程后退出")
		_ = a.logger.Close()
		// 先把实例锁放掉：看护进程 5 秒后拉起新进程，锁文件还写着本进程 PID，
		// 新进程会以为"已有实例在运行"而拒绝启动。
		a.release()
		if err := relaunch.Spawn(a.admin.Addr(), restartDelay, os.Args[1:]); err != nil {
			a.logger.Error("restart", "看护进程启动失败，放弃重启", "err", err)
			return
		}
		os.Exit(0)
	})

	// 手改配置里的控制台地址同样算数：变了就地切过去，切不动只记一行日志。
	a.cfg.OnChange(func(c *config.Config, cause error) {
		if cause != nil || c == nil {
			return
		}
		if v := strings.TrimSpace(c.AdminListen); v != "" && v != a.admin.Addr() {
			if err := a.admin.Swap(v); err != nil {
				a.logger.Warn("config", "配置里的 admin_listen 未能生效", "addr", v, "err", err)
			}
		}
	})

	// 模块的后台服务先起：它们失败时端口还没开，退出得更干净。
	for _, m := range a.opts.Modules {
		if s, ok := m.(httpserver.Starter); ok {
			if err := s.Start(ctx); err != nil {
				return fmt.Errorf("模块 %s 启动失败: %w", m.Name(), err)
			}
		}
	}

	if err := a.admin.Start(adminAddr); err != nil {
		// 端口被占是最常见的一类启动失败，提示里要带上占用者与要改的字段。
		return listen.Explain("控制台", "admin_listen", adminAddr, err)
	}

	// 能监听上就说明这次启动是健康的：写健康标记，清掉升级前留下的待决记录。
	if a.upd != nil {
		if err := a.upd.ConfirmHealthy(); err != nil {
			a.logger.Warn("update", "写健康确认失败", "err", err)
		}
		go a.autoCheckUpdate(ctx)
	}

	// 插件要逐个起进程探测，放到后台做，别挡住监听。
	go func() {
		// 兜底：扫描与常驻拉起里任何一处 panic 都不能把整个平台进程带走。
		defer a.logger.Catch("plugin", "插件扫描与常驻服务拉起")
		pctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		if err := a.pm.Reload(pctx); err != nil {
			a.logger.Error("plugin", "扫描失败", "root", a.pm.Root(), "err", err)
			a.post(notify.In{
				Level:  notify.LevelError,
				Source: "plugin",
				Title:  "插件扫描失败",
				Body:   err.Error(),
				Link:   "/p/plugins",
			})
		} else {
			a.logger.Info("plugin", "已扫描", "root", a.pm.Root())
			// 扫描成功也可能有插件装不上：把数量汇总成一条通知，别让人逐个翻卡片。
			failed := 0
			for _, it := range a.pm.List() {
				if it.Error != "" || (it.Enabled && !it.Loaded) {
					failed++
				}
			}
			if failed > 0 {
				a.logger.Warn("plugin", "有插件未能加载", "count", failed)
				a.post(notify.In{
					Level:  notify.LevelWarn,
					Source: "plugin",
					Title:  fmt.Sprintf("%d 个插件未能加载", failed),
					Body:   "打开插件页查看每个插件的错误详情",
					Link:   "/p/plugins",
					Fields: map[string]string{"count": fmt.Sprint(failed)},
				})
			}
		}
		// 常驻插件在扫描之后统一拉起：它们的端口、反代都依赖清单里的 service 段。
		a.pm.StartServices(pctx)
	}()

	a.logger.Info("app", "启动",
		"name", a.opts.Name, "version", a.opts.Version,
		"addr", a.admin.Addr(), "root", a.cfg.Dir(),
		"shared", resolveShared(a.cfg.Dir(), a.cfg.Snapshot().SharedDir))
	if !isLoopbackAddr(a.admin.Addr()) {
		a.logger.Warn("app", "控制台监听在非本机回环地址，管理接口没有鉴权，只应在可信网络里部署",
			"addr", a.admin.Addr())
	}
	// 启动只记日志、不推通知：平台是用户自己拉起来的，这条信息没有可操作内容，
	// 每次重启都堆一条只会把真正需要处理的通知淹没。
	<-ctx.Done()
	// 先停常驻插件：它们持有端口与子进程，平台退出后不能留孤儿。
	a.pm.StopServices()
	_ = a.admin.Stop()
	for _, m := range a.opts.Modules {
		if c, ok := m.(httpserver.Closer); ok {
			if err := c.Close(); err != nil {
				a.logger.Warn("app", "模块收尾失败", "module", m.Name(), "err", err)
			}
		}
	}
	if a.upd != nil {
		_ = a.upd.Close()
	}
	if a.dl != nil {
		if err := a.dl.Close(); err != nil {
			a.logger.Error("download", "收尾失败", "err", err)
		}
	}
	a.logger.Info("app", "已停止")
	_ = a.logger.Close()
	return nil
}

// autoCheckUpdate 按配置的间隔检查更新，只更新状态供界面提示，不自动安装。
//
// 首次检查等到一次心跳之后再发：启动瞬间网络与磁盘都在忙，这时候失败一次
// 会让人以为更新源坏了。之后按 check_interval_hours 走，配置改了下次就生效。
func (a *App) autoCheckUpdate(ctx context.Context) {
	// 兜底：后台检查循环 panic 不该把平台进程带走，记下来即可。
	defer a.logger.Catch("update", "自动检查更新")
	first := true
	for {
		c := a.cfg.Snapshot().Update
		if !c.AutoCheck {
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Minute):
				continue // 开关可能被改回来，隔一段时间再看一眼配置。
			}
		}
		hours := c.CheckIntervalHours
		if hours <= 0 {
			hours = 24
		}
		wait := time.Duration(hours) * time.Hour
		if first {
			wait = 10 * time.Second
			first = false
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		st, err := a.upd.Check(cctx)
		cancel()
		if err != nil {
			a.logger.Warn("update", "检查失败", "err", err)
			continue
		}
		if st.Available {
			a.logger.Info("update", "发现新版本，可在「关于」页下载", "latest", st.Latest, "current", st.Current)
			a.post(notify.In{
				Level:  notify.LevelSuccess,
				Source: "update",
				Title:  "发现新版本 " + st.Latest,
				Body:   "当前版本 " + st.Current + "，可在设置页检查更新",
				Link:   "/p/settings",
			})
		}
	}
}

// ---------- 适配器 ----------

// downloadAdapter 把下载队列接到宿主接口上，并给插件加一层沙箱：
// 插件只能把文件写进自己那份 plugins/<id>/ 目录，靠 dest 前缀越界会被队列拒掉。
type downloadAdapter struct {
	q *download.Queue
}

func (d *downloadAdapter) Enqueue(pluginID, url, dest, sha256 string, size int64) (host.Job, error) {
	if pluginID != "" {
		dest = "plugins/" + pluginID + "/" + dest
	}
	job, err := d.q.Enqueue(url, dest, download.Options{
		SHA256: sha256,
		Size:   size,
		Origin: download.OriginPlugin,
		Label:  pluginID,
	})
	if err != nil {
		return host.Job{}, err
	}
	return toHostJob(job), nil
}

func (d *downloadAdapter) Status(pluginID, id string) (host.Job, bool) {
	job, ok := d.q.Get(id)
	if !ok {
		return host.Job{}, false
	}
	if pluginID != "" && !strings.HasPrefix(job.Dest, "plugins/"+pluginID+"/") {
		// 别家的任务对插件不可见：能登到 id 也不能查、更不能取消。
		return host.Job{}, false
	}
	return toHostJob(job), true
}

func (d *downloadAdapter) List(pluginID string) []host.Job {
	out := []host.Job{}
	prefix := ""
	if pluginID != "" {
		prefix = "plugins/" + pluginID + "/"
	}
	for _, job := range d.q.List() {
		if prefix != "" && !strings.HasPrefix(job.Dest, prefix) {
			continue
		}
		out = append(out, toHostJob(job))
	}
	return out
}

func (d *downloadAdapter) Cancel(pluginID, id string) error {
	if _, ok := d.Status(pluginID, id); !ok && pluginID != "" {
		return fmt.Errorf("没有这个下载任务: %s", id)
	}
	return d.q.Cancel(id)
}

func toHostJob(j download.Job) host.Job {
	return host.Job{
		ID: j.ID, URL: j.URL, Dest: j.Dest, SHA256: j.SHA256,
		Done: j.Done, Total: j.Total, State: string(j.State), Err: j.Err,
		Attempts: j.Attempts, CreatedAt: j.CreatedAt,
	}
}

// pluginAdmin 把插件管理接到宿主接口上。指针在装配完成后再填，
// 因为管理器本身要拿到宿主分发器才能构造。
type pluginAdmin struct {
	m *plugin.Manager
}

func (p *pluginAdmin) ready() error {
	if p == nil || p.m == nil {
		return errors.New("本进程没有装配插件管理器")
	}
	return nil
}

func (p *pluginAdmin) SetEnabled(id string, enabled bool) error {
	if err := p.ready(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return p.m.SetEnabled(ctx, id, enabled)
}

func (p *pluginAdmin) Remove(id string) error {
	if err := p.ready(); err != nil {
		return err
	}
	return p.m.Uninstall(id)
}

// peersAdapter 把插件管理器接到插件间通信的宿主接口上。
// 权限（清单 calls）与调用链深度在宿主层判，这里只负责真的去调。
type peersAdapter struct {
	m *plugin.Manager
}

func (p *peersAdapter) List() []host.Peer {
	if p == nil || p.m == nil {
		return nil
	}
	return p.m.PeerList()
}

func (p *peersAdapter) Rev() string {
	if p == nil || p.m == nil {
		return ""
	}
	return p.m.CatalogRev()
}

func (p *peersAdapter) Call(ctx context.Context, id, op string, args map[string]json.RawMessage) (any, error) {
	if p == nil || p.m == nil {
		return nil, errors.New("本进程没有装配插件管理器")
	}
	resp, err := p.m.Call(ctx, id, op, args)
	if err != nil {
		return nil, err
	}
	// 原样带回对方的结论：ok/data/error 是它自己的答复，不在这里改写。
	return map[string]any{
		"ok":    resp.OK,
		"data":  resp.Data,
		"error": resp.Error,
	}, nil
}

// post 投递一条通知。管理器缺失（文件坏了或没装配）时静默丢弃：
// 通知是附属能力，任何调用点都不该因为它失败而改变主流程。
func (a *App) post(in notify.In) {
	if a.notes == nil {
		return
	}
	a.notes.Publish(in)
}

// release 放掉实例锁。可重复调用：restart 与正常退出都可能走到这里。
func (a *App) release() {
	if a.lock == nil {
		return
	}
	_ = a.lock.Release()
	a.lock = nil
}

// ---------- 小工具 ----------

// toLogLevel 把插件协议的日志级别翻成平台日志级别；认不出的按 info。
func toLogLevel(v string) logx.Level {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "debug":
		return logx.Debug
	case "warn", "warning":
		return logx.Warn
	case "error", "err":
		return logx.Error
	default:
		return logx.Info
	}
}

// notifyLevel 把同一个级别翻成通知中心那套：通知没有 debug 档，降到 info。
func notifyLevel(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "warn", "warning":
		return notify.LevelWarn
	case "error", "err":
		return notify.LevelError
	case "success", "ok":
		return notify.LevelSuccess
	default:
		return notify.LevelInfo
	}
}

// resolveShared 把配置里的共享根解析成绝对路径：支持 ~ 展开，
// 相对路径按实例根解析（这样整份实例目录搬走时共享根不会指到别处）。
func resolveShared(instanceDir, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		p = config.DefaultSharedDir()
	}
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = home
		}
	} else if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = filepath.Join(home, strings.TrimLeft(p[1:], `/\`))
		}
	}
	return absPath(instanceDir, p)
}

// absPath 把配置里的相对路径按配置文件所在目录解析。
// 一律取绝对路径：相对路径会让子进程的工作目录与文件位置互相打架。
func absPath(base, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return base
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	abs, err := filepath.Abs(filepath.Join(base, p))
	if err != nil {
		return filepath.Join(base, p)
	}
	return abs
}

// isLoopbackAddr 判断监听地址是否只对本机开放。
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	switch strings.ToLower(host) {
	case "localhost":
		return true
	case "":
		return false // 空 host 等于监听全部网卡
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// signalContext 把 Ctrl+C 与 SIGTERM 统一成一个 context。
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}
