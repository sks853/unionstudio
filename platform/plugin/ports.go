package plugin

// 端口：用户在插件页面上设置，平台检测占用、注入给插件。
//
// 为什么不让插件自己挑端口：多实例是同一个产品的多个副本，插件自选端口
// 必然撞车；而且端口一旦写死在插件里，用户就没法在界面上改。平台的做法是
// 把端口声明成 scope=instance 的配置项（key 固定为 port_<name>），
// 保存与启动时各检一次占用，注入 US_PORT_<NAME>，插件只负责读。

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"unionstudio/platform/listen"
)

// checkFree 检查地址当前是否可绑定。返回的错误直接能进界面：
// 「端口 8082 已被 <进程名>(PID) 占用，建议改用 8083」。
func checkFree(addr, field string) error {
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		_ = ln.Close()
		return nil
	}
	if !listen.IsInUse(err) {
		return fmt.Errorf("端口 %s 无法监听：%v", addr, err)
	}
	port := portNumber(addr)
	hint := fmt.Sprintf("端口 %d 已被占用", port)
	if owner := listen.Owner(addr); owner != "" {
		hint = fmt.Sprintf("端口 %d 已被 %s 占用", port, owner)
	}
	if next := suggestPort(port); next > 0 {
		hint += fmt.Sprintf("，建议改用 %d", next)
	}
	return fmt.Errorf("%s。请在插件页面把 %s 改成别的端口", hint, field)
}

// portNumber 取地址里的端口数字，取不到返回 0。
func portNumber(addr string) int {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return 0
	}
	n, err := strconv.Atoi(addr[i+1:])
	if err != nil {
		return 0
	}
	return n
}

// suggestPort 从 port+1 起找第一个能绑上的端口，最多试 20 个；找不到返回 0。
func suggestPort(port int) int {
	for i := 1; i <= 20; i++ {
		next := port + i
		if next > 65535 {
			return 0
		}
		addr := fmt.Sprintf("127.0.0.1:%d", next)
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			_ = ln.Close()
			return next
		}
	}
	return 0
}

// resolvePorts 按清单的 service.ports 读取用户配置值，校验后返回注入用的环境变量。
//
// 值来自本实例配置（scope=instance）；没有值就报「未配置端口」，
// 不去猜一个默认值——猜错的表现是插件监听在用户不知道的端口上。
func (m *Manager) resolvePorts(mf *Manifest, values map[string]string) (map[string]int, []string, error) {
	if mf == nil || mf.Service == nil || len(mf.Service.Ports) == 0 {
		return map[string]int{}, nil, nil
	}
	out := make(map[string]int, len(mf.Service.Ports))
	env := make([]string, 0, len(mf.Service.Ports))
	for _, p := range mf.Service.Ports {
		key := PortKey(p.Name)
		raw := strings.TrimSpace(values[key])
		if raw == "" {
			return nil, nil, fmt.Errorf("未配置端口 %s（%s）：请在插件页面里填写后重试", p.Label, key)
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 65535 {
			return nil, nil, fmt.Errorf("端口 %s 的值 %q 不是 1..65535 的整数", p.Label, raw)
		}
		out[p.Name] = n
		env = append(env, PortEnv(p.Name)+"="+strconv.Itoa(n))
	}
	return out, env, nil
}

// hostForPort 是端口绑定地址：插件与平台同机，只监听回环。
func hostForPort(port int) string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

// waitPort 等插件把端口监听起来。服务插件握手后可能还要加载资源，
// 这段时间内反代请求会打到空端口，所以启动时给一个短暂的等待窗口。
func waitPort(port int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	addr := hostForPort(port)
	for {
		conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("插件没有在 %s 内监听端口 %d", timeout, port)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
