package plugin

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
	"strings"
	"sync"
	"time"
)

// killGrace 是拿到最终响应后留给进程自己退出的时间，超时强杀。
const killGrace = 2 * time.Second

// handshakeWindow 是插件必须完成握手的时限。规格冻结为 3 秒：
// 插件只是输出一行 JSON，超过这个时间说明它根本不是在按协议说话。
const handshakeWindow = 3 * time.Second

// 调用失败时的分类，管理器据此决定给界面的说法。
var (
	// ErrTimeout 表示整次调用超过清单里的 timeout_sec。
	ErrTimeout = errors.New("插件调用超时")
	// ErrNoOutput 表示进程没给出任何可用响应。
	ErrNoOutput = errors.New("插件没有返回结果")
	// ErrEntryEmpty 表示清单没给 entry，起不了进程。
	ErrEntryEmpty = errors.New("plugin.json 没有给出 entry")
	// ErrHandshake 表示插件没有按约定完成握手。
	ErrHandshake = errors.New("插件握手失败")
	// errLineTooLong 表示单行输出超过协议上限。
	errLineTooLong = errors.New("单行输出超过 16 MB 上限")
)

// Runner 描述「怎么起一个插件进程」。
//
// 协议第 2.2 节：平台每发起一次操作就新起一个进程，stdin 写一行请求，
// stdout 读行，进程退出即结束。整次调用（含插件发起的全部宿主调用）
// 共用一个 deadline，反复调宿主不能续期。
type Runner struct {
	Dir     string
	Entry   string
	Args    []string
	Timeout time.Duration
	Env     []string
	// InstanceID 注入给插件做日志归属，空表示不注入。
	InstanceID string
	// Mode 是清单声明的形态，握手行里的 Mode 必须与之一致。
	Mode string

	// Handshake 是 Call 成功后填回的握手结论，调用方在 Call 之后读。
	Handshake Handshake
}

// Call 执行一次调用，返回插件最终响应帧与 stderr 摘要。
// 返回的 error 只表示「没拿到可用响应」，插件业务失败看 Response.OK。
func (r *Runner) Call(parent context.Context, req Request, host HostHandler) (*Response, string, error) {
	if r.Entry == "" {
		return nil, "", ErrEntryEmpty
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	req.V = ProtocolVersion
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, "", err
	}
	payload = append(payload, '\n')

	// 起进程用的可执行文件路径必须是绝对路径：cmd.Dir 会先切换工作目录，
	// 相对路径在那之后就解析不到了（Linux 上表现为 fork/exec ... no such file）。
	exe := filepath.Join(r.Dir, filepath.FromSlash(r.Entry))
	if abs, aerr := filepath.Abs(exe); aerr == nil {
		exe = abs
	}
	cmd := exec.CommandContext(ctx, exe, r.Args...)
	cmd.Dir = r.Dir
	// 握手环境变量由平台强制注入，插件侧只负责校验，不接受外部覆盖。
	env := append(os.Environ(), r.Env...)
	env = append(env, HandshakeEnv(r.InstanceID)...)
	cmd.Env = env
	hideWindow(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	errBuf := &headBuffer{max: maxStderrBytes}
	cmd.Stderr = errBuf

	if err := cmd.Start(); err != nil {
		return nil, "", fmt.Errorf("无法启动插件进程: %w", err)
	}
	// 兜底回收：任何提前返回的分支都不能漏下一个进程句柄。
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	if _, err := stdin.Write(payload); err != nil {
		return nil, errBuf.String(), fmt.Errorf("写入请求失败: %w", err)
	}

	reader := bufio.NewReaderSize(stdout, 64<<10)
	var (
		total   int64
		lastBad string
		resp    *Response
		readErr error
	)

	// 先握手：3 秒内必须拿到一行握手 JSON，否则按协议杀进程。
	// 没有兼容分支：不是握手帧就拒绝加载，这一行不会被当成业务输出。
	reject, herr := r.awaitHandshake(reader, ctx, cmd)
	if herr != nil {
		_ = stdin.Close()
		_ = reapProcess(cmd)
		reaped = true
		return nil, errBuf.String(), herr
	}
	if reject != nil {
		_ = stdin.Close()
		code := reapProcess(cmd)
		reaped = true
		return nil, errBuf.String(), DescribeReject(*reject, code)
	}

	for resp == nil {
		var line []byte
		line, readErr = readLine(reader, maxLineBytes)
		if int64(len(line)) > 0 {
			total += int64(len(line))
			if total > maxStdoutBytes {
				return nil, errBuf.String(), fmt.Errorf("插件输出超过 %d MB 上限", maxStdoutBytes>>20)
			}
			if err := r.handleLine(trimEOL(line), host, stdin, &resp, &lastBad); err != nil {
				return nil, errBuf.String(), err
			}
		}
		if readErr != nil {
			break
		}
	}

	// 拿到响应就关 stdin；进程 2 秒内不退出则强杀。
	_ = stdin.Close()
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(killGrace):
		_ = cmd.Process.Kill()
		<-done
	}
	reaped = true
	stderrText := errBuf.String()

	if resp != nil {
		return resp, stderrText, nil
	}
	if errors.Is(readErr, errLineTooLong) {
		return nil, stderrText, errLineTooLong
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, stderrText, fmt.Errorf("%w（%s）", ErrTimeout, timeout)
	}
	if lastBad != "" {
		return nil, stderrText, fmt.Errorf("%w：输出的不是合法 JSON：%s", ErrNoOutput, lastBad)
	}
	if s := firstLine(stderrText); s != "" {
		return nil, stderrText, fmt.Errorf("%w：%s", ErrNoOutput, s)
	}
	return nil, stderrText, ErrNoOutput
}

// awaitHandshake 读插件的首行并强制校验握手。
//
// 两种结局：合法握手（记进 r.Handshake，返回 reject=nil）；
// 插件主动拒绝（输出带 Error 的拒绝帧，返回 reject，由调用方补上退出码）。
// 首行不是握手帧时直接报错——平台不猜对面是不是老插件。
//
// 超时未输出任何内容时杀进程并返回 ErrHandshake——不这么做，
// 一个卡住的插件会把整次调用拖到 timeout_sec 才失败，界面只能看到"超时"。
func (r *Runner) awaitHandshake(reader *bufio.Reader, ctx context.Context, cmd *exec.Cmd) (*HandshakeError, error) {
	type readResult struct {
		line []byte
		err  error
	}
	ch := make(chan readResult, 1)
	go func() {
		line, err := readLine(reader, maxLineBytes)
		ch <- readResult{line: line, err: err}
	}()

	var res readResult
	select {
	case res = <-ch:
	case <-time.After(handshakeWindow):
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("%w：插件未在 %d 秒内完成握手", ErrHandshake, int(handshakeWindow/time.Second))
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		// 整次调用的 deadline 比握手窗口还紧：按超时归类，别让界面
		// 把「插件太慢」误报成「插件不守握手协议」。
		return nil, fmt.Errorf("%w（等待握手时已超时）", ErrTimeout)
	}

	line := trimEOL(res.line)
	h, he, ok := ParseHandshake(line)
	if !ok {
		if len(line) == 0 {
			return nil, fmt.Errorf("%w：插件没有输出握手行", ErrHandshake)
		}
		return nil, fmt.Errorf("%w：插件第一行不是握手帧（%s）", ErrHandshake, snippet(line))
	}
	if he.Error != "" {
		return &he, nil
	}
	if err := h.Validate(r.Mode); err != nil {
		return nil, fmt.Errorf("%w：%v", ErrHandshake, err)
	}
	r.Handshake = h
	return nil, nil
}

// reapProcess 收掉子进程并返回退出码；拿不到退出码时返回 -1。
func reapProcess(cmd *exec.Cmd) int {
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(killGrace):
		_ = cmd.Process.Kill()
		<-done
	}
	if cmd.ProcessState == nil {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}

// handleLine 处理 stdout 的一行：宿主调用回一条回复，最终响应急存进 resp，
// 其余（日志行、空行、非 JSON）按协议跳过，但记下最近一次异常内容。
func (r *Runner) handleLine(line []byte, host HostHandler, stdin io.Writer, resp **Response, lastBad *string) error {
	kind, cerr := classify(line)
	if cerr != nil {
		*lastBad = snippet(line)
		return nil
	}
	switch kind {
	case lineHost:
		var hf HostFrame
		if err := json.Unmarshal(line, &hf); err != nil {
			return fmt.Errorf("宿主调用帧解析失败: %w", err)
		}
		raw, err := json.Marshal(replyFor(host, hf))
		if err != nil {
			return err
		}
		if _, err := stdin.Write(append(raw, '\n')); err != nil {
			return fmt.Errorf("写回宿主回复失败: %w", err)
		}
	case lineFinal:
		var out Response
		if err := json.Unmarshal(line, &out); err != nil {
			return fmt.Errorf("响应帧解析失败: %w", err)
		}
		*resp = &out
	}
	return nil
}

// replyFor 在 host 为空时也给出可用的回复，避免一次配置错误让通道卡死。
func replyFor(host HostHandler, f HostFrame) HostReply {
	if host == nil {
		return hostErr(f.ID, CodeUnsupported, "本次调用不允许回调宿主")
	}
	return host.Handle(f)
}

// readLine 读一行，最多 max 字节（不含换行符）。
// 超过上限时返回已读内容与 errLineTooLong，调用方负责中止调用。
func readLine(r *bufio.Reader, max int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(buf)+len(chunk) > max+1 {
			return append(buf, chunk...), errLineTooLong
		}
		buf = append(buf, chunk...)
		if err == nil {
			return buf, nil
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return buf, err
	}
}

// trimEOL 去掉行尾的 \n 与 \r。
func trimEOL(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

// snippet 截断一段输出，避免把整行非 JSON 内容塞进错误信息。
func snippet(b []byte) string {
	const limit = 120
	s := string(b)
	if len(s) > limit {
		return s[:limit] + "…"
	}
	return s
}

func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return snippet([]byte(line))
		}
	}
	return ""
}

// headBuffer 只保留前 max 字节的写入缓冲，供 stderr 摘要使用。
type headBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (h *headBuffer) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if remain := h.max - len(h.buf); remain > 0 {
		if len(p) <= remain {
			h.buf = append(h.buf, p...)
		} else {
			h.buf = append(h.buf, p[:remain]...)
		}
	}
	return len(p), nil
}

func (h *headBuffer) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return string(h.buf)
}
