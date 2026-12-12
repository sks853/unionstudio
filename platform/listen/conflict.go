// 端口相关的诊断：把 `bind: address already in use` 翻译成"哪个端口、被谁占着、改哪里"。
//
// 用户看到的报错必须能直接动手解决：只说 address already in use，等于让人自己去猜
// 是哪个端口、被什么程序占着、该改配置还是改启动参数。
package listen

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 排查占用者的命令最多等这么久：查不到也不该把启动卡住。
const ownerLookupTimeout = 2 * time.Second

// IsInUse 判断绑定失败是不是"端口被占"。Windows 与类 Unix 的措辞不同，两种都认。
func IsInUse(err error) bool {
	if err == nil {
		return false
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		// WSAEADDRINUSE(10048) 与 EADDRINUSE(98/48) 都表示端口已被占用。
		switch uintptr(errno) {
		case 10048, 98, 48:
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "address already in use") ||
		strings.Contains(msg, "only one usage of each socket address")
}

// Explain 把监听失败包装成可执行的提示。
// what 是用途（对外服务 / 控制台），field 是配置里对应的字段名，供用户直接去改。
func Explain(what, field, addr string, err error) error {
	if err == nil {
		return nil
	}
	if !IsInUse(err) {
		return fmt.Errorf("%s地址 %s 无法监听：%v", what, addr, err)
	}
	hint := fmt.Sprintf("%s地址 %s 已被占用（端口 %s）", what, addr, portOf(addr))
	if owner := Owner(addr); owner != "" {
		hint += "，占用者 " + owner
	}
	return fmt.Errorf("%s。请把配置里的 %s 改成另一个端口；如果端口是命令行参数给的，启动参数要一起改", hint, field)
}

// Owner 尽力查出监听这个地址的进程，返回形如 "PID 1234 unionstudio.exe"。
// 查不到（权限不够、没有对应命令）时返回空串，绝不因为查不到就报错。
func Owner(addr string) string {
	port := portOf(addr)
	if port == "" {
		return ""
	}
	pid, name := lookupOwner(port)
	if pid == "" {
		return ""
	}
	if name != "" {
		return fmt.Sprintf("PID %s %s", pid, name)
	}
	return "PID " + pid
}

func portOf(addr string) string {
	if _, port, err := splitHostPort(addr); err == nil {
		return port
	}
	return ""
}

// splitHostPort 只是包一层，便于对 addr 做容错处理。
func splitHostPort(addr string) (host, port string, err error) {
	i := strings.LastIndex(addr, ":")
	if i < 0 || i == len(addr)-1 {
		return "", "", errors.New("不是 host:port")
	}
	return addr[:i], addr[i+1:], nil
}

// lookupOwner 按平台取占用端口的进程号与程序名。
func lookupOwner(port string) (pid, name string) {
	if runtime.GOOS == "windows" {
		return ownerWindows(port)
	}
	return ownerUnix(port)
}

// ownerWindows 用 netstat -ano 找 LISTENING 的 PID，再用 tasklist 换程序名。
func ownerWindows(port string) (string, string) {
	out := run("netstat", "-ano", "-p", "TCP")
	suffix := ":" + port
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || !strings.EqualFold(fields[3], "LISTENING") {
			continue
		}
		if !strings.HasSuffix(fields[1], suffix) {
			continue
		}
		pid := fields[4]
		if _, err := strconv.Atoi(pid); err != nil {
			continue
		}
		return pid, processNameWindows(pid)
	}
	return "", ""
}

// processNameWindows 用 tasklist 按 PID 取映像名；取不到就只报 PID。
func processNameWindows(pid string) string {
	out := run("tasklist", "/FI", "PID eq "+pid, "/FO", "CSV", "/NH")
	out = strings.TrimSpace(out)
	if out == "" || strings.HasPrefix(strings.ToUpper(out), "INFO:") {
		return ""
	}
	// 形如 "unionstudio.exe","1234","Console","1","12,345 K"
	if i := strings.Index(out, "\""); i == 0 {
		if j := strings.Index(out[1:], "\""); j > 0 {
			return out[1 : 1+j]
		}
	}
	return ""
}

// ownerUnix 用 ss 或 lsof 取占用者；都不可用时返回空。
func ownerUnix(port string) (string, string) {
	if out := run("ss", "-ltnpH"); out != "" {
		for _, line := range strings.Split(out, "\n") {
			if !strings.Contains(line, ":"+port+" ") && !strings.HasSuffix(strings.TrimSpace(line), ":"+port) {
				continue
			}
			if pid, name := parseSSUsers(line); pid != "" {
				return pid, name
			}
		}
	}
	out := run("lsof", "-nP", "-iTCP:"+port, "-sTCP:LISTEN", "-Fpc")
	var pid, name string
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "p"):
			pid = strings.TrimSpace(line[1:])
		case strings.HasPrefix(line, "c"):
			name = strings.TrimSpace(line[1:])
		}
	}
	return pid, name
}

// parseSSUsers 从 ss 输出里抠出 pid 与进程名：users:(("nginx",pid=123,fd=6))
func parseSSUsers(line string) (string, string) {
	i := strings.Index(line, "pid=")
	if i < 0 {
		return "", ""
	}
	rest := line[i+len("pid="):]
	end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
	pid := rest
	if end >= 0 {
		pid = rest[:end]
	}
	name := ""
	if k := strings.Index(line, "((\""); k >= 0 {
		if j := strings.Index(line[k+3:], "\""); j > 0 {
			name = line[k+3 : k+3+j]
		}
	}
	if pid == "" {
		return "", ""
	}
	return pid, name
}

// run 执行诊断命令并返回标准输出；任何失败都返回空串。
func run(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), ownerLookupTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}
