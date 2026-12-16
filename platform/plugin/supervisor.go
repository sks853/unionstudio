package plugin

// 长驻插件（kind=service）的生命周期：拉起、握手、帧循环、心跳、重启、停止。
//
// 与 oneshot 的区别只在「进程活多久」：service 插件握手后不退出，
// 平台把请求帧写进它的 stdin、从 stdout 读回响应，并用心跳判断它还健康。
// 帧格式与 oneshot 完全一致——同一条管道、一行一个 JSON，只是多了一个
// 用于配对请求与响应的 id 字段。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// 长驻插件的运行状态取值。
const (
	ServiceStopped  = "stopped"
	ServiceStarting = "starting"
	ServiceRunning  = "running"
	ServiceFailed   = "failed"
)

// 长驻相关的时长。
const (
	// serviceStopGrace 是关闭 stdin 之后等插件自己退出的时间。
	serviceStopGrace = 4 * time.Second
	// maxRestarts 是连续异常退出时的自动重启次数上限，超过就不再重试，
	// 由用户在界面上手动「启动」，避免一个必然崩溃的插件把日志刷满。
	maxRestarts = 5
	// serviceCallTimeout 是单次调用（不含插件自身处理时间）的兜底上限。
	serviceCallTimeout = 60 * time.Second
)

// ServiceStatus 是对外的长驻状态，直接进 /api/plugins。
type ServiceStatus struct {
	State         string         `json:"state"`
	PID           int            `json:"pid,omitempty"`
	StartedAt     time.Time      `json:"started_at,omitempty"`
	UptimeSec     int64          `json:"uptime_sec,omitempty"`
	Restarts      int            `json:"restarts"`
	LastErr       string         `json:"last_error,omitempty"`
	LastHeartbeat time.Time      `json:"last_heartbeat,omitempty"`
	Healthy       bool           `json:"healthy"`
	Connections   int64          `json:"connections"`
	Jobs          int            `json:"jobs"`
	Ports         map[string]int `json:"ports,omitempty"`
}

// service 是一个长驻插件的运行态。零值可用（表示未启动）。
type service struct {
	mgr *Manager
	id  string

	mu       sync.Mutex
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	writeMu  sync.Mutex
	state    string
	pid      int
	started  time.Time
	restarts int
	lastErr  string
	lastHB   time.Time
	conns    int64
	jobs     int
	ports    map[string]int
	hbLimit  time.Duration
	mode     string
	stopping bool
	cancel   context.CancelFunc
	seq      int
	pending  map[string]chan *Response
	exited   chan struct{}
}

func newService(mgr *Manager, id string) *service {
	return &service{mgr: mgr, id: id, state: ServiceStopped, pending: map[string]chan *Response{}}
}

// Status 返回当前状态快照。
func (s *service) Status() ServiceStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := ServiceStatus{
		State:         s.state,
		PID:           s.pid,
		StartedAt:     s.started,
		Restarts:      s.restarts,
		LastErr:       s.lastErr,
		LastHeartbeat: s.lastHB,
		Connections:   s.conns,
		Jobs:          s.jobs,
		Ports:         map[string]int{},
	}
	for k, v := range s.ports {
		st.Ports[k] = v
	}
	if s.state == ServiceRunning {
		st.UptimeSec = int64(time.Since(s.started).Seconds())
		// 心跳是可选的：插件一次都没发过就只看进程存活，发了就必须按时发。
		st.Healthy = s.lastHB.IsZero() || time.Since(s.lastHB) <= s.hbLimit
		if !st.Healthy {
			st.State = ServiceFailed
			st.LastErr = fmt.Sprintf("超过 %d 秒没有心跳", int(s.hbLimit.Seconds()))
		}
	}
	return st
}

// Start 拉起进程并完成握手。已在运行时直接返回。
func (s *service) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.state == ServiceStarting || s.state == ServiceRunning {
		s.mu.Unlock()
		return nil
	}
	e := s.mgr.lookup(s.id)
	if e == nil {
		s.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrUnknown, s.id)
	}
	e.mu.Lock()
	mf := e.manifest
	values := mergeScoped(mf, e.values, e.shared)
	dir := e.dir
	e.mu.Unlock()
	if mf == nil || mf.Kind != KindService {
		s.mu.Unlock()
		return fmt.Errorf("%w：%s 不是 service 插件", ErrBadParams, s.id)
	}
	if mf.Entry == "" {
		s.mu.Unlock()
		return fmt.Errorf("%w：plugin.json 没有 entry", ErrEntryEmpty)
	}
	s.state = ServiceStarting
	s.stopping = false
	s.lastErr = ""
	runCtx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.mu.Unlock()

	ports, portEnv, err := s.mgr.resolvePorts(mf, values)
	if err != nil {
		s.fail(err)
		cancel()
		return err
	}
	// 端口占用检测：插件自己 bind 时也会失败，但那时只剩一句 bind error，
	// 平台提前检一次才能给出「被谁占着、建议改哪个」。
	for _, p := range mf.Service.Ports {
		port := ports[p.Name]
		if err := checkFree(hostForPort(port), PortKey(p.Name)); err != nil {
			s.fail(err)
			cancel()
			return err
		}
	}

	pathEnv, err := s.mgr.pathEnv(s.id)
	if err != nil {
		s.fail(err)
		cancel()
		return err
	}
	if err := s.mgr.writeConfig(s.id, mf.Config, values); err != nil {
		s.fail(err)
		cancel()
		return err
	}

	exe := filepath.Join(dir, filepath.FromSlash(mf.Entry))
	if abs, aerr := filepath.Abs(exe); aerr == nil {
		exe = abs
	}
	cmd := exec.Command(exe, mf.Args...)
	cmd.Dir = dir
	env := append(os.Environ(), ConfigEnv(mf.Config, values)...)
	env = append(env, pathEnv...)
	env = append(env, portEnv...)
	env = append(env, HandshakeEnv(s.mgr.instanceID())...)
	cmd.Env = env
	hideWindow(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		s.fail(err)
		cancel()
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		s.fail(err)
		cancel()
		return err
	}
	errBuf := &headBuffer{max: maxStderrBytes}
	cmd.Stderr = errBuf

	if err := cmd.Start(); err != nil {
		s.fail(fmt.Errorf("无法启动插件进程: %w", err))
		cancel()
		return fmt.Errorf("无法启动插件进程: %w", err)
	}

	reader := bufio.NewReaderSize(stdout, 64<<10)
	// 握手窗口与 oneshot 相同：只输出一行 JSON，3 秒足够。
	hb := mf.Service.HeartbeatSec
	if hb <= 0 {
		hb = 15
	}
	hs, herr := readServiceHandshake(reader, KindService)
	if herr != nil {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if s := firstLine(errBuf.String()); s != "" {
			herr = fmt.Errorf("%w · %s", herr, s)
		}
		s.fail(herr)
		cancel()
		return herr
	}

	s.mu.Lock()
	s.cmd = cmd
	s.stdin = stdin
	s.pid = cmd.Process.Pid
	s.started = time.Now()
	s.state = ServiceRunning
	s.ports = ports
	s.hbLimit = time.Duration(hb) * time.Second
	s.lastHB = time.Time{}
	s.exited = make(chan struct{})
	exited := s.exited
	s.mode = hs.Mode
	s.mu.Unlock()

	// 第一帧响应之前不改状态；把读循环放到独立 goroutine 里。
	go s.readLoop(runCtx, reader, stdin, errBuf, exited)

	// 等端口真的监听起来，反代才有意义：声明了几个 http 端口就等几个，
	// 只等第一个会让后面的端口在被访问时还没 bind。非 HTTP 端口不等。
	for _, p := range mf.Service.Ports {
		if p.Protocol == "http" {
			if err := waitPort(s.ports[p.Name], 5*time.Second); err != nil {
				s.Stop()
				s.fail(err)
				return err
			}
		}
	}
	return nil
}

// Call 通过常驻进程执行一次操作，按 id 配对响应。
func (s *service) Call(ctx context.Context, req Request) (*Response, error) {
	s.mu.Lock()
	state, stdin, pending := s.state, s.stdin, s.pending
	if state != ServiceRunning || stdin == nil {
		err := s.lastErr
		s.mu.Unlock()
		if err == "" {
			err = "插件未运行"
		}
		return nil, fmt.Errorf("%w：%s", ErrNotLoaded, err)
	}
	s.seq++
	req.V = ProtocolVersion
	req.ID = fmt.Sprintf("q%d", s.seq)
	ch := make(chan *Response, 1)
	pending[req.ID] = ch
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.pending, req.ID)
		s.mu.Unlock()
	}()

	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	s.writeMu.Lock()
	_, werr := stdin.Write(append(raw, '\n'))
	s.writeMu.Unlock()
	if werr != nil {
		return nil, fmt.Errorf("写入请求失败: %w", werr)
	}

	timer := time.NewTimer(serviceCallTimeout)
	defer timer.Stop()
	select {
	case resp := <-ch:
		return resp, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, fmt.Errorf("%w（%s）", ErrTimeout, serviceCallTimeout)
	}
}

// Stop 停止进程：先关 stdin 让它自己退出，超时强杀。
func (s *service) Stop() error {
	s.mu.Lock()
	if s.state == ServiceStopped && s.cmd == nil {
		s.mu.Unlock()
		return nil
	}
	s.stopping = true
	cancel := s.cancel
	cmd, stdin, exited := s.cmd, s.stdin, s.exited
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(serviceStopGrace):
			_ = cmd.Process.Kill()
			<-done
		}
	}
	if exited != nil {
		<-exited
	}

	s.mu.Lock()
	s.state = ServiceStopped
	s.pid = 0
	s.cmd = nil
	s.stdin = nil
	s.ports = map[string]int{}
	s.started = time.Time{}
	s.mu.Unlock()
	return nil
}

// Restart 先停再起。
func (s *service) Restart(ctx context.Context) error {
	if err := s.Stop(); err != nil {
		return err
	}
	s.mu.Lock()
	s.restarts = 0
	s.mu.Unlock()
	return s.Start(ctx)
}

// readLoop 处理插件持续输出的行：宿主回调、心跳、响应。
func (s *service) readLoop(ctx context.Context, reader *bufio.Reader, stdin io.Writer, errBuf *headBuffer, exited chan struct{}) {
	var lastBad string
	for {
		line, err := readLine(reader, maxLineBytes)
		if len(line) > 0 {
			s.handleLine(trimEOL(line), stdin, &lastBad)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && lastBad != "" {
				s.setErr(fmt.Errorf("%w：输出的不是合法 JSON：%s", ErrNoOutput, lastBad))
			}
			break
		}
		if ctx.Err() != nil {
			break
		}
	}

	s.mu.Lock()
	stopping := s.stopping
	if s.state == ServiceRunning {
		s.state = ServiceFailed
		s.pid = 0
	}
	restarts := s.restarts
	lastErr := s.lastErr
	s.mu.Unlock()

	if msg := firstLine(errBuf.String()); msg != "" && lastErr == "" {
		s.setErr(fmt.Errorf("%w：%s", ErrNoOutput, msg))
	}

	close(exited)
	if stopping {
		return
	}
	// 异常退出：连续崩溃到上限就停在 failed，等用户手动启动。
	if restarts >= maxRestarts {
		s.setErr(fmt.Errorf("插件连续 %d 次异常退出，已停止自动重启", restarts))
		return
	}
	s.mu.Lock()
	s.restarts++
	attempt := s.restarts
	s.mu.Unlock()
	delay := time.Duration(1<<uint(minInt(attempt, 5))) * time.Second
	go func() {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return
		}
		if err := s.Start(context.Background()); err != nil {
			s.setErr(err)
		}
	}()
}

// handleLine 处理一行输出。
func (s *service) handleLine(line []byte, stdin io.Writer, lastBad *string) {
	kind, cerr := classify(line)
	if cerr != nil {
		*lastBad = snippet(line)
		return
	}
	switch kind {
	case lineHost:
		var hf HostFrame
		if err := json.Unmarshal(line, &hf); err != nil {
			*lastBad = snippet(line)
			return
		}
		e := s.mgr.lookup(s.id)
		if e == nil {
			return
		}
		host := s.mgr.hostFor(context.Background(), e)
		raw, err := json.Marshal(replyFor(host, hf))
		if err != nil {
			return
		}
		s.writeMu.Lock()
		_, _ = stdin.Write(append(raw, '\n'))
		s.writeMu.Unlock()
	case lineEvent:
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil {
			*lastBad = snippet(line)
			return
		}
		if ev.Event == EventHeartbeat {
			s.mu.Lock()
			s.lastHB = time.Now()
			s.conns = ev.Connections
			s.jobs = ev.Jobs
			s.mu.Unlock()
		}
	case lineFinal:
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			*lastBad = snippet(line)
			return
		}
		s.mu.Lock()
		ch := s.pending[resp.ID]
		s.mu.Unlock()
		if ch != nil {
			select {
			case ch <- &resp:
			default:
			}
		}
	}
}

func (s *service) fail(err error) {
	s.mu.Lock()
	s.state = ServiceFailed
	s.lastErr = err.Error()
	s.pid = 0
	s.mu.Unlock()
}

func (s *service) setErr(err error) {
	s.mu.Lock()
	s.lastErr = err.Error()
	s.mu.Unlock()
}

// readServiceHandshake 读一行并强制校验握手（service 专用，拿不到就报错）。
func readServiceHandshake(reader *bufio.Reader, mode string) (Handshake, error) {
	type result struct {
		line []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := readLine(reader, maxLineBytes)
		ch <- result{line: line, err: err}
	}()
	var res result
	select {
	case res = <-ch:
	case <-time.After(handshakeWindow):
		return Handshake{}, fmt.Errorf("%w：插件未在 %d 秒内完成握手", ErrHandshake, int(handshakeWindow/time.Second))
	}
	line := trimEOL(res.line)
	h, he, ok := ParseHandshake(line)
	if !ok {
		if len(line) == 0 {
			return Handshake{}, fmt.Errorf("%w：插件没有输出握手行", ErrHandshake)
		}
		return Handshake{}, fmt.Errorf("%w：插件第一行不是握手帧（%s）", ErrHandshake, snippet(line))
	}
	if he.Error != "" {
		return Handshake{}, DescribeReject(he, -1)
	}
	if err := h.Validate(mode); err != nil {
		return Handshake{}, fmt.Errorf("%w：%v", ErrHandshake, err)
	}
	return h, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
