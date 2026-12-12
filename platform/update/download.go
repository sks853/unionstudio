package update

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"unionstudio/platform/download"
)

// Download 把指定版本的安装包交给下载队列，入队后返回当前 State（含任务 ID、
// 进度与状态）。真正的下载完成、失败与取消都由队列回调驱动，这里不自行实现
// HTTP 下载；断点续传、进度与失败原因全部复用 platform/download。
func (m *Manager) Download(ctx context.Context, version string) (State, error) {
	m.mu.Lock()
	st := m.state
	m.mu.Unlock()

	if st.Asset == nil || st.Release == nil {
		return st, fmt.Errorf("尚未检查更新，没有可下载的安装包")
	}
	if version != "" && version != st.Latest {
		return st, fmt.Errorf("请求的版本 %s 与检查结果 %s 不一致", version, st.Latest)
	}
	version = st.Latest
	asset := *st.Asset

	dir := m.versionDir(version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return st, fmt.Errorf("创建暂存目录失败: %w", err)
	}

	// dest 相对队列根目录：<version>/<文件名>，最终落到
	// <instanceRoot>/update/<version>/unionstudio-<version>-<os>-<arch>.exe.new。
	dest := filepath.ToSlash(filepath.Join(version, assetFileName(version, PlatformID())))
	job, err := m.queue.Enqueue(asset.URL, dest, download.Options{
		SHA256: asset.SHA256,
		Size:   asset.Size,
		Origin: download.OriginUpdate,
		Label:  "v" + version,
	})
	if err != nil {
		st.LastError = err.Error()
		m.applyState(st)
		return st, err
	}

	m.mu.Lock()
	m.state.Download = queueState(job)
	m.state.LastError = ""
	out := m.state
	m.mu.Unlock()
	return out, nil
}

// refreshDownload 按任务 ID 把队列最新状态映射进 State；任务不存在时保留原样。
func (m *Manager) refreshDownload(jobID string) {
	if jobID == "" {
		return
	}
	job, ok := m.queue.Get(jobID)
	if !ok {
		return
	}
	m.mu.Lock()
	m.state.Download = queueState(job)
	if job.State == download.StateFailed {
		m.state.LastError = job.Err
	}
	m.mu.Unlock()
}
