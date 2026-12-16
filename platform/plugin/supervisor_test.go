package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"unionstudio/platform/config"
)

// TestServiceHelperProcess 是常驻插件的假进程：同一个测试二进制换环境变量进来。
// 按 GO_SVC_MODE 决定握手形态、是否监听注入端口、是否上报心跳。
func TestServiceHelperProcess(t *testing.T) {
	if os.Getenv("GO_SVC_HELPER") != "1" {
		return
	}
	mode := os.Getenv("GO_SVC_MODE")
	w := bufio.NewWriter(os.Stdout)
	var wmu sync.Mutex
	emit := func(v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			return
		}
		wmu.Lock()
		fmt.Fprintln(w, string(raw))
		_ = w.Flush()
		wmu.Unlock()
	}

	handshakeMode := KindService
	if mode == "mismatch" {
		handshakeMode = KindOneshot
	}
	emit(Handshake{
		CoreProtocolVersion: CoreProtocol,
		ProtocolVersion:     ProtocolVersion,
		Network:             TransportStdio,
		Protocol:            ProtocolJSONFrames,
		Mode:                handshakeMode,
	})

	// 正常形态：监听注入的回环端口，并每 100ms 上报一次心跳。
	if mode == "ok" {
		if port := os.Getenv(PortEnv("http")); port != "" {
			if ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port)); err == nil {
				defer ln.Close()
			}
		}
		go func() {
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for range ticker.C {
				emit(Event{Event: EventHeartbeat, Connections: 3, Jobs: 1})
			}
		}()
	}

	rd := bufio.NewReader(os.Stdin)
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			os.Exit(0)
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var req Request
		if json.Unmarshal([]byte(line), &req) != nil {
			continue
		}
		emit(Response{ID: req.ID, OK: true, Name: "Svc", Version: "1.0.0"})
	}
}

// setupServicePlugin 造一个 service 插件目录，并把实例参数写进配置存储。
func setupServicePlugin(t *testing.T, m *Manager, st *config.Store, id, mode string, values map[string]string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("取不到测试二进制路径: %v", err)
	}
	entry := "svc" + filepath.Ext(exe)
	copyFile(t, exe, filepath.Join(m.Root(), id, entry))
	manifest := `{
		"id":"` + id + `","name":"常驻","kind":"service","entry":"` + entry + `",
		"args":["-test.run=TestServiceHelperProcess","--"],
		"service":{"ports":[{"name":"http","protocol":"http"}],"heartbeat_sec":15}
	}`
	writePlugin(t, m, id, manifest, nil)
	if values != nil {
		if err := st.PutPlugin(config.PluginConfig{ID: id, Values: values}); err != nil {
			t.Fatalf("写实例配置失败: %v", err)
		}
	}
	t.Setenv("GO_SVC_HELPER", "1")
	t.Setenv("GO_SVC_MODE", mode)
}

// freePort 要一个当前空闲的回环端口，用完即放，交给插件进程去绑。
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("取空闲端口失败: %v", err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// TestServiceStartOK 正常拉起：握手通过、状态 running、端口来自注入环境、describe 可通。
func TestServiceStartOK(t *testing.T) {
	m, st := newTestManager(t)
	port := freePort(t)
	setupServicePlugin(t, m, st, "svc1", "ok", map[string]string{"port_http": strconv.Itoa(port)})
	defer m.StopService("svc1")

	if err := m.Reload(context.Background()); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	info, ok := m.Info("svc1")
	if !ok {
		t.Fatal("插件不在列表里")
	}
	if info.Service == nil {
		t.Fatal("常驻插件应带运行态")
	}
	if info.Service.State != ServiceRunning {
		t.Fatalf("状态应为 running，得到 %s（%s）", info.Service.State, info.Service.LastErr)
	}
	if info.Service.Ports["http"] != port {
		t.Fatalf("端口应来自实例配置，得到 %v", info.Service.Ports)
	}

	resp, err := m.Call(context.Background(), "svc1", "describe", nil)
	if err != nil {
		t.Fatalf("常驻通道调用失败: %v", err)
	}
	if !resp.OK || resp.Name != "Svc" {
		t.Fatalf("describe 响应不对: %+v", resp)
	}
}

// TestServiceModeMismatch 清单声明 oneshot/service 与插件握手形态不一致：启动失败。
func TestServiceModeMismatch(t *testing.T) {
	m, st := newTestManager(t)
	setupServicePlugin(t, m, st, "svc2", "mismatch", map[string]string{"port_http": strconv.Itoa(freePort(t))})
	defer m.StopService("svc2")

	if err := m.Reload(context.Background()); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	info, _ := m.Info("svc2")
	if info.Loaded {
		t.Fatalf("形态不一致不该加载成功: %+v", info)
	}
	if !strings.Contains(info.Error, "plugin.json 声明") {
		t.Fatalf("错误应说明清单与握手形态不一致: %q", info.Error)
	}
}

// TestServicePortNotConfigured 实例配置里没有端口值：启动失败，提示未配置端口。
func TestServicePortNotConfigured(t *testing.T) {
	m, st := newTestManager(t)
	setupServicePlugin(t, m, st, "svc3", "ok", nil)
	defer m.StopService("svc3")

	if err := m.Reload(context.Background()); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	info, _ := m.Info("svc3")
	if !strings.Contains(info.Error, "未配置端口") {
		t.Fatalf("错误应提示未配置端口: %q", info.Error)
	}
}

// TestServicePortBusy 端口已被占用：启动失败，给出占用结论与建议端口。
func TestServicePortBusy(t *testing.T) {
	m, st := newTestManager(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占用端口监听失败: %v", err)
	}
	defer ln.Close()
	busy := ln.Addr().(*net.TCPAddr).Port

	setupServicePlugin(t, m, st, "svc4", "ok", map[string]string{"port_http": strconv.Itoa(busy)})
	defer m.StopService("svc4")

	if err := m.Reload(context.Background()); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	info, _ := m.Info("svc4")
	if !strings.Contains(info.Error, "占用") {
		t.Fatalf("错误应说明端口被占用: %q", info.Error)
	}
	if !strings.Contains(info.Error, "建议改用") {
		t.Fatalf("错误应给出建议端口: %q", info.Error)
	}
}

// TestServiceHeartbeat 心跳推进最后心跳时间，连接数按上报值更新。
func TestServiceHeartbeat(t *testing.T) {
	m, st := newTestManager(t)
	setupServicePlugin(t, m, st, "svc5", "ok", map[string]string{"port_http": strconv.Itoa(freePort(t))})
	defer m.StopService("svc5")

	if err := m.Reload(context.Background()); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	time.Sleep(250 * time.Millisecond)

	info, _ := m.Info("svc5")
	if info.Service == nil || info.Service.LastHeartbeat.IsZero() {
		t.Fatalf("应已收到心跳: %+v", info.Service)
	}
	if info.Service.Connections != 3 {
		t.Fatalf("连接数应按心跳上报值更新，得到 %d", info.Service.Connections)
	}
	if info.Service.Jobs != 1 {
		t.Fatalf("作业数应按心跳上报值更新，得到 %d", info.Service.Jobs)
	}
}

// TestServiceStopExitsProcess 停止后状态回到 stopped，子进程真的退出。
func TestServiceStopExitsProcess(t *testing.T) {
	m, st := newTestManager(t)
	setupServicePlugin(t, m, st, "svc6", "ok", map[string]string{"port_http": strconv.Itoa(freePort(t))})

	if err := m.Reload(context.Background()); err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	info, _ := m.Info("svc6")
	if info.Service == nil || info.Service.State != ServiceRunning {
		t.Fatalf("应处于运行态: %+v", info.Service)
	}
	pid := info.Service.PID

	if err := m.StopService("svc6"); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
	info, _ = m.Info("svc6")
	if info.Service.State != ServiceStopped {
		t.Fatalf("停止后状态应为 stopped，得到 %s", info.Service.State)
	}
	if pidAlive(pid) {
		t.Fatalf("子进程 %d 仍在运行", pid)
	}
}

// pidAlive 判断一个 PID 是否还活着；找不到进程视为已退出。
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if runtime.GOOS == "windows" {
		out, err := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/FO", "CSV", "/NH").Output()
		if err != nil {
			return false
		}
		return strings.Contains(string(out), strconv.Itoa(pid))
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer p.Release()
	return p.Signal(syscall.Signal(0)) == nil
}
