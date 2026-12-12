// Package update 实现平台自身的更新链路：检查更新源、下载安装包、校验
// 哈希与签名、替换可执行文件、重启实例，并在启动时确认健康或回滚。
//
// 链路状态全部收敛在 State 里，可直接 json.Marshal 回给界面；下载复用既有
// platform/download 队列，断点续传、取消、进度与失败原因都不重复造轮子。
//
// 本包是叶子包：只依赖标准库与 platform/download，
// 不引用 httpserver、app、plugin、relaunch，避免循环依赖。
//
// Windows 替换方式实测结论（go1.26.5，Windows 10.0.19044，windows/amd64）：
// 实测启动一个正在运行的 Go 构建产物 holder.exe，由另一进程调用 os.Rename
// 将其改名为 holder.exe.old：成功，无错误返回，磁盘上确认存在同名 .old 文件，
// 原进程继续运行直到退出。即同目录重命名运行中的可执行文件在本机可行；
// 但实现仍保留 helper 回退路径，以防其它 Windows 配置或杀软锁定占用文件。
package update

import (
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"unionstudio/platform/download"
)

// 默认宽限窗口：新进程启动后超过这个时间仍未确认健康，判定上次更新失败并回滚。
const defaultGraceWindow = 5 * time.Minute

// Options 构造 Manager 的全部可调参数。
type Options struct {
	// FeedURL 更新清单地址，必须是 https；AllowInsecure 为真时才接受 http 与自签证书。
	FeedURL string
	// CurrentVersion 当前运行版本，如 "0.9.0"。
	CurrentVersion string
	// InstanceRoot 实例根目录；更新中间产物落在其下的 update/ 目录。
	InstanceRoot string
	// ExePath 当前可执行文件路径；生产环境传 os.Executable()，测试可给任意文件。
	ExePath string

	// AllowInsecure 允许 http 与自签证书；置真时 State.Insecure 会标注风险。
	AllowInsecure bool
	// AllowDowngrade 允许装比当前版本更旧的包；默认拒绝降级。
	AllowDowngrade bool
	// PubKeyHex 临时覆盖验签公钥 hex（便于测试）；留空用包级编译期注入公钥。
	PubKeyHex string
	// GraceWindow 启动后等待健康确认的最长时间；<=0 取默认 5 分钟。
	GraceWindow time.Duration

	// Queue 注入既有下载队列；留空时 Manager 自建一个根在 update/ 下的队列。
	Queue *download.Queue
}

// DownloadState 是下载任务映射到界面的快照。
type DownloadState struct {
	JobID string `json:"job_id"`
	State string `json:"state"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	Err   string `json:"err,omitempty"`
}

// State 是更新链路的完整快照，字段名用小写下划线，可直接回给界面。
type State struct {
	Current   string         `json:"current"`
	Latest    string         `json:"latest"`
	Channel   string         `json:"channel"`
	CheckedAt time.Time      `json:"checked_at"`
	Available bool           `json:"available"`
	Downgrade bool           `json:"downgrade"`
	Release   *Release       `json:"release,omitempty"`
	Asset     *Asset         `json:"asset,omitempty"`
	Insecure  bool           `json:"insecure"`
	FeedURL   string         `json:"feed_url"`
	LastError string         `json:"last_error,omitempty"`
	Download  *DownloadState `json:"download,omitempty"`
}

// Recovered 是启动时恢复检查的结论。
type Recovered struct {
	RolledBack bool   `json:"rolled_back"`
	Restart    bool   `json:"restart"`
	OldVersion string `json:"old_version,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// Manager 管理一次平台自更新的全部阶段：检查、下载、校验、替换、恢复。
type Manager struct {
	mu       sync.Mutex
	opts     Options
	queue    *download.Queue
	ownQueue bool
	state    State
}

// NewManager 打开一个更新管理器。InstanceRoot 与 ExePath 不能为空。
func NewManager(opts Options) (*Manager, error) {
	if opts.InstanceRoot == "" {
		return nil, fmt.Errorf("InstanceRoot 不能为空")
	}
	if opts.ExePath == "" {
		return nil, fmt.Errorf("ExePath 不能为空")
	}
	if opts.GraceWindow <= 0 {
		opts.GraceWindow = defaultGraceWindow
	}

	m := &Manager{
		opts: opts,
		state: State{
			Current:  opts.CurrentVersion,
			FeedURL:  opts.FeedURL,
			Insecure: opts.AllowInsecure,
		},
	}

	if opts.Queue != nil {
		m.queue = opts.Queue
	} else {
		root := filepath.Join(opts.InstanceRoot, "update")
		q := download.NewQueue(root, 1)
		m.queue = q
		m.ownQueue = true
	}
	return m, nil
}

// Close 释放 Manager 持有的资源；自建的队列在这里关闭，注入的队列由调用方负责。
func (m *Manager) Close() error {
	if m.ownQueue && m.queue != nil {
		return m.queue.Close()
	}
	return nil
}

// Snapshot 返回当前 State 的副本，供界面轮询。
//
// 有下载任务时顺手把队列的最新进度同步进来：界面只轮询这一个接口，
// 不该再去 /api/downloads 里自己找那条任务。
func (m *Manager) Snapshot() State {
	m.mu.Lock()
	jobID := ""
	if m.state.Download != nil {
		jobID = m.state.Download.JobID
	}
	m.mu.Unlock()
	if jobID != "" {
		m.refreshDownload(jobID)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// updateDir 返回更新中间产物目录 <instanceRoot>/update。
func (m *Manager) updateDir() string {
	return filepath.Join(m.opts.InstanceRoot, "update")
}

// versionDir 返回某一版本的暂存目录。
func (m *Manager) versionDir(version string) string {
	return filepath.Join(m.updateDir(), version)
}

// newExePath 返回新版本安装包的落盘路径。
func (m *Manager) newExePath(version string) string {
	return filepath.Join(m.versionDir(version), assetFileName(version, PlatformID()))
}

// pendingPath 返回更新待决记录文件路径。
func (m *Manager) pendingPath() string {
	return filepath.Join(m.updateDir(), "pending.json")
}

// okPath 返回健康确认标记文件路径。
func (m *Manager) okPath() string {
	return filepath.Join(m.updateDir(), "ok")
}

// oldExePath 返回旧版本备份路径（当前 exe 旁的 .old）。
func (m *Manager) oldExePath() string {
	return m.opts.ExePath + ".old"
}

// failedExePath 返回回滚时暂存的失败映像路径（当前 exe 旁的 .failed）。
func (m *Manager) failedExePath() string {
	return m.opts.ExePath + ".failed"
}

// queueState 把下载任务快照映射成界面用的 DownloadState。
func queueState(j download.Job) *DownloadState {
	return &DownloadState{
		JobID: j.ID,
		State: string(j.State),
		Done:  j.Done,
		Total: j.Total,
		Err:   j.Err,
	}
}
