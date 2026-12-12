// UnionStudio 是平台内核的可执行外壳：只解析参数，然后把装配交给 platform.Run。
//
// 这里刻意不写任何业务装配：产品（UnionStudioNode）有自己的 cmd，
// 用它自己的模块与页面调用同一个 platform.Run。内核与产品共用一套启动语义，
// 区别只在传进去的接入点，不需要各自维护一份 main。
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"unionstudio/platform"
	"unionstudio/platform/relaunch"
	"unionstudio/platform/update"
)

// 由构建脚本通过 -ldflags 注入，源码里保持可运行的占位值。
var (
	version   = "dev"
	commit    = "none"
	buildTime = "unknown"

	// protectPins 是编译期注入的固化清单（JSON）。平台方不希望把受保护 id
	// 写在随包发布的 protect.json 里时，走这条路：它在二进制里，删不掉。
	protectPins = ""
	// protectedIDs 是编译期注入的受保护 id，逗号分隔，和上面的清单等价，
	// 只是不用签名的短写法。
	protectedIDs = ""
)

// restartDelay 是重启时旧进程退出到新进程启动之间的间隔。
const restartDelay = 5 * time.Second

func main() {
	var (
		listen     = flag.String("listen", "", "对外服务监听地址，留空则用配置文件中的值")
		configPath = flag.String("config", "config.json", "配置文件路径")
		showVer    = flag.Bool("version", false, "打印版本并退出")
		watchPID   = flag.Int("watch-pid", 0, "内部：重启看护进程要等待的旧进程 PID")
		watchAddr  = flag.String("watch-addr", "", "内部：等待释放的监听地址")
		watchDelay = flag.Int("watch-delay", int(restartDelay/time.Second), "内部：旧进程退出后等待多少秒再拉起")
		// 更新 helper 模式：等旧进程退出后把新文件换上去。由 platform/update 拉起。
		replTarget = flag.String("replace", "", "内部：更新 helper 要替换的目标文件")
		replNew    = flag.String("new", "", "内部：更新 helper 要替换成的新文件")
	)
	flag.Parse()

	if *showVer {
		fmt.Printf("unionstudio %s\ncommit: %s\nbuilt:  %s\n", version, commit, buildTime)
		return
	}

	// 更新 helper：旧进程退出后替换可执行文件，然后自己退出。
	if *replTarget != "" && *replNew != "" {
		if err := update.RunHelper(*watchPID, *replTarget, *replNew); err != nil {
			fmt.Fprintf(os.Stderr, "更新替换失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// 看护模式：只等端口释放、延迟几秒、拉起新实例，然后自己退出。
	if *watchPID > 0 {
		if err := relaunch.Watchdog(*watchPID, *watchAddr, time.Duration(*watchDelay)*time.Second, flag.Args()); err != nil {
			fmt.Fprintf(os.Stderr, "重启看护失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	err := platform.Run(platform.Options{
		Name:       "UnionStudio",
		Version:    version,
		Commit:     commit,
		BuildTime:  buildTime,
		ConfigPath: *configPath,
		// 空内核没有业务模块：它证明平台能独立起来，页面完整、接口可用。
		ListenOverride:  *listen,
		Protected:       splitIDs(protectedIDs),
		ProtectPinsJSON: protectPins,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

func splitIDs(v string) []string {
	var out []string
	cur := ""
	for _, r := range v {
		if r == ',' || r == ' ' {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
