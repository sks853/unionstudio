package update

import (
	"fmt"

	"unionstudio/platform/download"
)

// CancelDownload 取消当前安装包下载任务。任务已结束或不存在时返回可读原因，
// 界面据此保持原状态而不是显示一个假的「已取消」。
func (m *Manager) CancelDownload() (State, error) {
	m.mu.Lock()
	dl := m.state.Download
	m.mu.Unlock()
	if dl == nil || dl.JobID == "" {
		return m.Snapshot(), fmt.Errorf("当前没有进行中的安装包下载")
	}
	if err := m.queue.Cancel(dl.JobID); err != nil {
		return m.Snapshot(), err
	}
	m.refreshDownload(dl.JobID)
	st := m.Snapshot()
	if st.Download != nil && st.Download.State == string(download.StateCanceled) {
		st.LastError = "下载已取消"
	}
	return st, nil
}
