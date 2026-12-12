package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 检查阶段的硬性限制：请求总超时 15 秒，响应体上限 2 MiB。
const (
	checkTimeout = 15 * time.Second
	maxFeedBody  = 2 << 20
)

// Check 拉取更新清单并对照当前版本判断是否有可安装的更新。
// 返回的 State 始终带最新结论；拒绝或失败时 LastError 给出可读原因。
func (m *Manager) Check(ctx context.Context) (State, error) {
	m.mu.Lock()
	feedURL := m.opts.FeedURL
	allowInsecure := m.opts.AllowInsecure
	allowDowngrade := m.opts.AllowDowngrade
	currentText := m.opts.CurrentVersion
	m.mu.Unlock()

	current, err := ParseVersion(currentText)
	if err != nil {
		st := State{
			Current:   currentText,
			FeedURL:   feedURL,
			Insecure:  allowInsecure,
			LastError: fmt.Sprintf("当前版本号非法: %v", err),
		}
		m.applyState(st)
		return st, st.LastErrorAsError()
	}

	reqURL, err := url.Parse(strings.TrimSpace(feedURL))
	if err != nil {
		return m.failState(currentText, allowInsecure, fmt.Errorf("更新源地址无法解析: %w", err))
	}
	if reqURL.Scheme != "https" && !allowInsecure {
		return m.failState(currentText, allowInsecure,
			fmt.Errorf("更新源必须使用 https（当前为 %s）；如需接受 http 与自签证书请显式开启 AllowInsecure", reqURL.Scheme))
	}

	httpCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(httpCtx, http.MethodGet, feedURL, nil)
	if err != nil {
		return m.failState(currentText, allowInsecure, fmt.Errorf("构造请求失败: %w", err))
	}

	client := m.httpClient(allowInsecure)
	resp, err := client.Do(req)
	if err != nil {
		return m.failState(currentText, allowInsecure, classifyFeedError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		snippet := readSnippet(resp.Body)
		return m.failState(currentText, allowInsecure,
			fmt.Errorf("更新源返回 HTTP %d：%s", resp.StatusCode, snippet))
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBody+1))
	if err != nil {
		return m.failState(currentText, allowInsecure, fmt.Errorf("读取更新清单失败: %w", err))
	}
	if int64(len(raw)) > maxFeedBody {
		return m.failState(currentText, allowInsecure,
			fmt.Errorf("更新清单超过 %d MiB 上限", maxFeedBody>>20))
	}

	var feed Feed
	if err := json.Unmarshal(raw, &feed); err != nil {
		return m.failState(currentText, allowInsecure, fmt.Errorf("更新清单不是合法 JSON: %w", err))
	}

	platform := PlatformID()
	rel, err := feed.pickRelease(platform)
	if err != nil {
		return m.failState(currentText, allowInsecure, err)
	}

	available, downgrade, reason := rel.evaluate(current, allowDowngrade)
	asset := rel.Assets[platform]

	st := State{
		Current:   currentText,
		Latest:    rel.Version,
		Channel:   feed.Channel,
		CheckedAt: time.Now(),
		Available: available,
		Downgrade: downgrade,
		Release:   rel,
		Asset:     &asset,
		Insecure:  allowInsecure,
		FeedURL:   feedURL,
	}
	if reason != "" {
		st.LastError = reason
	}
	m.applyState(st)

	if reason != "" && !available {
		return st, fmt.Errorf("%s", reason)
	}
	return st, nil
}

// httpClient 按是否允许不安全连接构造客户端；允许时跳过证书校验并在界面标注风险。
func (m *Manager) httpClient(allowInsecure bool) *http.Client {
	if !allowInsecure {
		return http.DefaultClient
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig.InsecureSkipVerify = true
	return &http.Client{Transport: transport}
}

// failState 构造一个带错误结论的 State 并落进内部快照。
func (m *Manager) failState(currentText string, insecure bool, err error) (State, error) {
	st := State{
		Current:   currentText,
		FeedURL:   m.opts.FeedURL,
		Insecure:  insecure,
		CheckedAt: time.Now(),
		LastError: err.Error(),
	}
	m.applyState(st)
	return st, err
}

// applyState 加锁写入内部快照。
func (m *Manager) applyState(st State) {
	m.mu.Lock()
	m.state = st
	m.mu.Unlock()
}

// LastErrorAsError 把 LastError 转成错误，供非法版本这类前置失败路径使用。
func (s State) LastErrorAsError() error {
	if s.LastError == "" {
		return nil
	}
	return fmt.Errorf("%s", s.LastError)
}

// classifyFeedError 把清单请求阶段的网络/TLS 错误归类成可读中文短语。
func classifyFeedError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "x509"), strings.Contains(msg, "certificate"), strings.Contains(msg, "tls:"):
		return fmt.Errorf("TLS/证书错误：%w", err)
	case strings.Contains(msg, "deadline exceeded"), strings.Contains(msg, "timeout"):
		return fmt.Errorf("连接超时：%w", err)
	case strings.Contains(msg, "connection refused"), strings.Contains(msg, "refused"):
		return fmt.Errorf("连接被拒绝：%w", err)
	default:
		return fmt.Errorf("网络错误：%w", err)
	}
}

// readSnippet 读取响应体前 512 字节作为错误摘要。
func readSnippet(r io.Reader) string {
	raw, _ := io.ReadAll(io.LimitReader(r, 512))
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "（响应体为空）"
	}
	return s
}
