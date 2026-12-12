// Package sdk 是插件侧的握手与帧循环实现，插件作者不用手写协议。
//
// 两种形态各有一个入口：
//
//	// 一次调用一个进程
//	sdk.Serve(func(req plugin.Request, host *sdk.Host) plugin.Response { ... })
//
//	// 常驻进程：自己监听端口、自己转发，平台托管生命周期
//	sdk.ServeService(func(req plugin.Request, host *sdk.Host) plugin.Response { ... })
//
// sdk 负责：校验 US_MAGIC_COOKIE、输出握手行（含 Mode）、逐行读请求、
// 逐行写响应，以及把宿主调用（host.*）的往返封在 Host 里。
// 常驻形态另外自动上报心跳，平台据此判断进程还健康。
package sdk

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"unionstudio/platform/plugin"
)

// Handler 是插件的业务入口：收到一条请求，返回一条响应。
type Handler func(req plugin.Request, host *Host) plugin.Response

const (
	// maxLine 是单行上限，与宿主侧一致（16 MB）。
	maxLine = 16 << 20
	// heartbeatInterval 是常驻插件上报心跳的间隔；平台默认 15 秒没收到就算未响应。
	heartbeatInterval = 5 * time.Second
)

// 常驻插件上报的负载计数，插件在连接建立/关闭时调用。
var (
	connCount int64
	jobCount  int64
)

// ConnOpened / ConnClosed / SetJobs 维护上报给平台的连接数与作业数。
func ConnOpened() { atomic.AddInt64(&connCount, 1) }
func ConnClosed() { atomic.AddInt64(&connCount, -1) }
func SetJobs(n int) {
	atomic.StoreInt64(&jobCount, int64(n))
}

// Serve 完成握手并进入一次性帧循环：处理一条请求、写一条响应，然后等 stdin 关闭。
func Serve(h Handler) {
	os.Exit(ServeIO(os.Stdin, os.Stdout, h, plugin.KindOneshot))
}

// ServeService 完成握手并常驻：持续处理请求，同时按间隔上报心跳。
// 进程只在 stdin 关闭（平台要求停止）或出错时退出。
func ServeService(h Handler) {
	os.Exit(ServeIO(os.Stdin, os.Stdout, h, plugin.KindService))
}

// ServeIO 是可测试的实现：把输入输出换成 reader/writer，返回退出码。
func ServeIO(in io.Reader, out io.Writer, h Handler, mode string) int {
	rd := bufio.NewReaderSize(in, 64<<10)
	var wmu sync.Mutex
	emit := func(v any) error {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		wmu.Lock()
		defer wmu.Unlock()
		if _, err := out.Write(append(raw, '\n')); err != nil {
			return err
		}
		return nil
	}

	// 1. cookie：不匹配说明这个进程不是平台拉起来的，立刻退出。
	if cookie := os.Getenv(plugin.EnvMagicCookie); cookie != plugin.MagicCookie {
		_ = emit(plugin.HandshakeError{Error: "bad magic cookie"})
		return plugin.ExitBadCookie
	}

	// 2. 握手行：一行，字段名冻结。版本固定 1，没有协商。
	if err := emit(plugin.Handshake{
		CoreProtocolVersion: plugin.CoreProtocol,
		ProtocolVersion:     plugin.ProtocolVersion,
		Network:             plugin.TransportStdio,
		Protocol:            plugin.ProtocolJSONFrames,
		Mode:                mode,
	}); err != nil {
		return 1
	}

	host := &Host{emit: emit, waiters: map[string]chan plugin.HostReply{}, done: make(chan struct{}), service: mode == plugin.KindService}
	host.setRead(rd)
	if mode == plugin.KindService {
		host.startHeartbeat()
		host.dispatch(h)
		return 0
	}

	// 3. 一次性形态：一条请求 → 一条响应，宿主调用在 handler 内部同步往返。
	for {
		line, err := readLine(rd)
		if err != nil {
			if err == io.EOF {
				return 0
			}
			return 1
		}
		if len(line) == 0 {
			continue
		}
		var req plugin.Request
		if err := json.Unmarshal(line, &req); err != nil {
			if err := emit(plugin.Response{OK: false, Error: "请求帧不是合法 JSON: " + err.Error()}); err != nil {
				return 1
			}
			continue
		}
		if h == nil {
			if err := emit(plugin.Response{ID: req.ID, OK: false, Error: "插件没有实现 handler"}); err != nil {
				return 1
			}
			continue
		}
		host.setRead(rd)
		resp := h(req, host)
		resp.ID = req.ID
		if err := emit(resp); err != nil {
			return 1
		}
	}
}

// Host 让插件回调宿主。
type Host struct {
	rdr     *bufio.Reader
	readMu  sync.Mutex
	emit    func(any) error
	seq     int
	seqMu   sync.Mutex
	waiters map[string]chan plugin.HostReply
	wmu     sync.Mutex
	done    chan struct{}
	service bool
}

// setRead 绑定一次性形态的读端（只有它需要从 stdin 读宿主回复）。
func (h *Host) setRead(rd *bufio.Reader) {
	h.readMu.Lock()
	h.rdr = rd
	h.readMu.Unlock()
}

// dispatch 是常驻形态的主循环：读到请求就开一个 goroutine 处理，
// 读到宿主回复就交给等待方。整条 stdin 只有一个读者，避免抢帧。
func (h *Host) dispatch(handler Handler) {
	for {
		line, err := readLine(h.rd())
		if err != nil {
			close(h.done)
			return
		}
		if len(line) == 0 {
			continue
		}
		if h.deliverReply(line) {
			continue
		}
		var req plugin.Request
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		if handler == nil {
			_ = h.emit(plugin.Response{ID: req.ID, OK: false, Error: "插件没有实现 handler"})
			continue
		}
		go func(req plugin.Request) {
			resp := handler(req, h)
			resp.ID = req.ID
			_ = h.emit(resp)
		}(req)
	}
}

// readLoop 是常驻形态内部读循环的别名，保持 ServeIO 的调用点简单。
func (h *Host) readLoop(rd *bufio.Reader) {
	h.readMu.Lock()
	h.rdr = rd
	h.readMu.Unlock()
}

func (h *Host) rd() *bufio.Reader {
	h.readMu.Lock()
	defer h.readMu.Unlock()
	return h.rdr
}

// deliverReply 判断一行是不是宿主回复，是就交给等待方。
func (h *Host) deliverReply(line []byte) bool {
	var probe struct {
		ID   string          `json:"id"`
		OK   *bool           `json:"ok"`
		Host string          `json:"host"`
		Op   string          `json:"op"`
		JSON json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(line, &probe); err != nil {
		return false
	}
	if probe.Op != "" || probe.Host != "" || probe.OK == nil {
		return false
	}
	var rep plugin.HostReply
	if err := json.Unmarshal(line, &rep); err != nil {
		return false
	}
	h.seqMu.Lock()
	ch := h.waiters[rep.ID]
	h.seqMu.Unlock()
	if ch == nil {
		return false
	}
	select {
	case ch <- rep:
	default:
	}
	return true
}

// startHeartbeat 让常驻插件每 5 秒上报一次心跳。
func (h *Host) startHeartbeat() {
	if h.done == nil {
		h.done = make(chan struct{})
	}
	go func() {
		t := time.NewTicker(heartbeatInterval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				_ = h.emit(plugin.Event{
					Event:       plugin.EventHeartbeat,
					Connections: atomic.LoadInt64(&connCount),
					Jobs:        int(atomic.LoadInt64(&jobCount)),
				})
			case <-h.done:
				return
			}
		}
	}()
}

// Call 调用一个宿主方法，返回 result 原文。
func (h *Host) Call(method string, params any) (json.RawMessage, error) {
	if h == nil {
		return nil, fmt.Errorf("这个插件没有宿主通道")
	}
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("参数无法序列化: %w", err)
		}
		raw = b
	}
	h.seqMu.Lock()
	h.seq++
	id := "h" + strconv.Itoa(h.seq)
	ch := make(chan plugin.HostReply, 1)
	h.waiters[id] = ch
	h.seqMu.Unlock()
	defer func() {
		h.seqMu.Lock()
		delete(h.waiters, id)
		h.seqMu.Unlock()
	}()

	if err := h.emit(plugin.HostFrame{V: plugin.HostProtocol, ID: id, Host: method, Params: raw}); err != nil {
		return nil, fmt.Errorf("写宿主调用失败: %w", err)
	}

	// 一次性形态：宿主回复还在这条 stdin 上，必须由调用方自己读；
	// 常驻形态：dispatch 已经把回复投进 ch。
	// 常驻形态：dispatch 已经把回复投进 ch，这里不能再去读 stdin。
	if h.service || h.rd() == nil {
		select {
		case rep := <-ch:
			return replyResult(rep)
		case <-time.After(30 * time.Second):
			return nil, fmt.Errorf("等宿主回复超时")
		}
	}
	// 有读端（oneshot）：同步读，遇到无关行就跳过。
	rd := h.rd()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		line, err := readLine(rd)
		if err != nil {
			return nil, fmt.Errorf("读宿主回复失败: %w", err)
		}
		if len(line) == 0 {
			continue
		}
		var rep plugin.HostReply
		if err := json.Unmarshal(line, &rep); err != nil {
			continue
		}
		if rep.ID != id {
			continue
		}
		return replyResult(rep)
	}
	return nil, fmt.Errorf("等宿主回复超时")
}

func replyResult(rep plugin.HostReply) (json.RawMessage, error) {
	if !rep.OK {
		if rep.Error != nil {
			return nil, fmt.Errorf("%s: %s", rep.Error.Code, rep.Error.Message)
		}
		return nil, fmt.Errorf("宿主调用失败，没有给出原因")
	}
	return rep.Result, nil
}

// Log 往宿主日志写一行。
func (h *Host) Log(level, msg string) error {
	_, err := h.Call("log.write", map[string]any{"level": level, "msg": msg})
	return err
}

// Notify 让宿主弹一条通知（宿主会限流）。
func (h *Host) Notify(text string) error {
	_, err := h.Call("notify", map[string]any{"text": text})
	return err
}

// Secret 取一个清单里声明为凭据的参数值。
func (h *Host) Secret(key string) (string, error) {
	raw, err := h.Call("secret.get", map[string]any{"key": key})
	if err != nil {
		return "", err
	}
	var out struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	return out.Value, nil
}

// readLine 读一行（去掉行尾换行），超过上限报错。
func readLine(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(buf)+len(chunk) > maxLine+1 {
			return nil, fmt.Errorf("单行输出超过 %d MB 上限", maxLine>>20)
		}
		buf = append(buf, chunk...)
		if err == nil {
			break
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if len(buf) == 0 {
			return nil, err
		}
		break
	}
	s := strings.TrimRight(string(buf), "\r\n")
	if s == "" {
		return nil, nil
	}
	return []byte(s), nil
}
