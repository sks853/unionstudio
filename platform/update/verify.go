package update

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"

	"unionstudio/platform/download"
)

// updatePubKeyHex 是编译期注入的验签公钥 hex。可被
// -ldflags "-X unionstudio/platform/update.updatePubKeyHex=<hex>" 覆盖；
// 运行期也可用 Options.PubKeyHex 临时替换（便于测试）。
var updatePubKeyHex = ""

// CanonicalMessage 生成签名原文：version|sha256|size，段序固定，不依赖 map 遍历。
func CanonicalMessage(version, sha256 string, size int64) string {
	return version + "|" + sha256 + "|" + strconv.FormatInt(size, 10)
}

// Verify 单独校验指定版本的安装包：大小、sha256、（有签名时）Ed25519 验签。
// 任一项失败都会删掉 .new 文件并返回可读原因，便于界面上的「校验」按钮调用。
func (m *Manager) Verify(version string) (State, error) {
	m.mu.Lock()
	st := m.state
	m.mu.Unlock()

	if st.Asset == nil || st.Release == nil {
		return st, fmt.Errorf("尚未检查更新，没有可校验的安装包")
	}
	if version != "" && version != st.Latest {
		return st, fmt.Errorf("请求的版本 %s 与检查结果 %s 不一致", version, st.Latest)
	}
	version = st.Latest
	asset := *st.Asset

	path := m.newExePath(version)
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return st, fmt.Errorf("安装包不存在，请先下载：%s", path)
		}
		return st, fmt.Errorf("读取安装包失败: %w", err)
	}

	// 大小比对：feed 声明了 Size 才检查。
	if asset.Size != 0 && info.Size() != asset.Size {
		_ = os.Remove(path)
		err := fmt.Errorf("下载不完整（期望 %d 字节，实际 %d 字节）", asset.Size, info.Size())
		st.LastError = err.Error()
		m.applyState(st)
		return st, err
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return st, fmt.Errorf("读取安装包失败: %w", err)
	}

	// sha256 必验（feed 给了声明值时），大小写无关。
	actualSum := sha256.Sum256(raw)
	actualHex := hex.EncodeToString(actualSum[:])
	if asset.SHA256 != "" {
		if !strings.EqualFold(actualHex, asset.SHA256) {
			_ = os.Remove(path)
			err := fmt.Errorf("校验和不符（期望 %s，实际 %s）", asset.SHA256, actualHex)
			st.LastError = err.Error()
			m.applyState(st)
			return st, err
		}
	}

	// 签名非空时才验签；签名原文用 feed 声明的 sha256 与 size。
	if strings.TrimSpace(asset.Sig) != "" {
		pub, err := m.publicKey()
		if err != nil {
			return st, err
		}
		sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(asset.Sig))
		if err != nil {
			_ = os.Remove(path)
			err := fmt.Errorf("签名不是合法 base64: %w", err)
			st.LastError = err.Error()
			m.applyState(st)
			return st, err
		}
		msg := []byte(CanonicalMessage(version, asset.SHA256, asset.Size))
		if !ed25519.Verify(pub, msg, sig) {
			_ = os.Remove(path)
			err := fmt.Errorf("签名无效")
			st.LastError = err.Error()
			m.applyState(st)
			return st, err
		}
	}

	m.mu.Lock()
	m.state.LastError = ""
	// 校验通过后同步一次下载任务状态，界面上能看到任务已结束。
	if m.state.Download != nil {
		if job, ok := m.queue.Get(m.state.Download.JobID); ok {
			m.state.Download = queueState(job)
		}
	}
	out := m.state
	m.mu.Unlock()
	return out, nil
}

// publicKey 解析生效验签公钥：Options.PubKeyHex 优先，其次包级编译期注入值。
func (m *Manager) publicKey() (ed25519.PublicKey, error) {
	hexText := strings.TrimSpace(m.opts.PubKeyHex)
	if hexText == "" {
		hexText = strings.TrimSpace(updatePubKeyHex)
	}
	if hexText == "" {
		return nil, fmt.Errorf("未配置验签公钥")
	}
	raw, err := hex.DecodeString(hexText)
	if err != nil {
		return nil, fmt.Errorf("公钥不是合法 hex: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("公钥长度应为 %d 字节，得到 %d", ed25519.PublicKeySize, len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

// ensureQueueDone 供 Apply 前确认下载任务已结束；失败时返回任务错误。
func (m *Manager) ensureQueueDone() error {
	m.mu.Lock()
	dl := m.state.Download
	m.mu.Unlock()
	if dl == nil || dl.JobID == "" {
		return nil
	}
	job, ok := m.queue.Get(dl.JobID)
	if !ok {
		return nil
	}
	switch job.State {
	case download.StateDone:
		return nil
	case download.StateFailed:
		return fmt.Errorf("下载失败: %s", job.Err)
	case download.StateCanceled:
		return fmt.Errorf("下载已取消")
	default:
		return fmt.Errorf("下载尚未完成（当前状态 %s）", job.State)
	}
}
