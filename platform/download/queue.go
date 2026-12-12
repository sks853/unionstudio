// Package download 实现通用文件下载队列：只关心「URL 落盘到本地文件」，
// 不含模型、仓库、版本等业务语义，供平台内核与上层产品复用。
//
// 设计要点：
//  1. 任务状态持久化到 <root>/queue.json，进程被关闭后重启可恢复未完成任务；
//  2. 同时在跑的任务数不超过 parallel，其余任务保持 queued 在队列里等待；
//  3. 取消或关闭中断时保留 .part 临时文件，下次入队同一 dest 可断点续传。
package download

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// State 描述一个下载任务所处的生命周期阶段。
type State string

const (
	// StateQueued 已入队，等待并发额度。
	StateQueued State = "queued"
	// StateRunning 正在下载。
	StateRunning State = "running"
	// StatePaused 进程退出时正在跑的任务，重启后停在这里，等调用方重新入队或续传。
	StatePaused State = "paused"
	// StateDone 下载完成且（若声明了校验值）校验通过。
	StateDone State = "done"
	// StateFailed 下载或校验失败，错误原因见 Err。
	StateFailed State = "failed"
	// StateCanceled 被调用方主动取消，.part 保留供后续续传。
	StateCanceled State = "canceled"
)

// Job 是一个下载任务的完整快照，字段会随进度更新并落盘。
type Job struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	Dest      string    `json:"dest"`             // 相对 Store 根目录的路径，用 / 分隔
	Origin    string    `json:"origin,omitempty"` // 任务来源：user / plugin / update
	Label     string    `json:"label,omitempty"`  // 界面显示名；空则用 dest 末段
	SHA256    string    `json:"sha256,omitempty"`
	Size      int64     `json:"size,omitempty"`
	Done      int64     `json:"done"`
	Total     int64     `json:"total"`
	State     State     `json:"state"`
	Err       string    `json:"err,omitempty"`
	Attempts  int       `json:"attempts"`
	Files     int       `json:"files,omitempty"` // 预留：多文件包=包内文件数，单文件恒为 1
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// 任务来源。用户主动下载才有「保存到哪」这回事；插件与升级包各自落在固定目录，
// 界面上只报进度。
const (
	OriginUser   = "user"
	OriginPlugin = "plugin"
	OriginUpdate = "update"
)

// Options 是入队时的附加参数；Headers 不落盘、不写日志。
type Options struct {
	SHA256  string            // 期望的 sha256（小写 hex），空表示不校验
	Size    int64             // 期望字节数，0 表示未知；给定时用于进度条和超限保护
	Headers map[string]string // 附加请求头（如 Authorization），不落盘、不写日志
	Origin  string            // 任务来源，空视为 user
	Label   string            // 界面显示名，空则由 dest 末段推导
}

// persistedQueue 是落盘到 queue.json 的结构，单独留出一层便于后续加版本字段。
type persistedQueue struct {
	Jobs []Job `json:"jobs"`
}

// Queue 管理一组下载任务：排队、限流、并发执行、持久化与恢复。
type Queue struct {
	mu sync.Mutex

	root     string
	parallel int

	jobs   map[string]*Job
	byDest map[string]*Job
	active map[string]context.CancelFunc // 正在跑的任务及其取消函数
	// headers 只存内存：附加请求头含凭据，按要求不落盘、不写日志。
	headers map[string]map[string]string

	onChange []func(Job)
	loadErr  string

	closed bool
	wg     sync.WaitGroup
	wake   chan struct{}
	stopCh chan struct{}

	// 防抖落盘：状态高频变化时合并写盘，避免每个字节都刷一次 JSON。
	dirty     bool
	saveTimer *time.Timer
}

// NewQueue 打开下载队列。root 是落盘根目录；parallel<=0 时取 2。
func NewQueue(root string, parallel int) *Queue {
	if parallel <= 0 {
		parallel = 2
	}
	q := &Queue{
		root:     root,
		parallel: parallel,
		jobs:     map[string]*Job{},
		byDest:   map[string]*Job{},
		active:   map[string]context.CancelFunc{},
		headers:  map[string]map[string]string{},
		wake:     make(chan struct{}, 1),
		stopCh:   make(chan struct{}),
	}
	// 根目录可能不存在（首次启动），先建好再读队列文件。
	if err := os.MkdirAll(root, 0o755); err != nil {
		q.loadErr = fmt.Sprintf("创建根目录失败: %v", err)
		return q
	}
	q.load()
	go q.dispatch()
	return q
}

// Root 返回落盘根目录。
func (q *Queue) Root() string { return q.root }

// LoadErr 返回启动时读取/解析 queue.json 遇到的错误；文件损坏时不崩溃，
// 以空队列启动并把原因记录在这里。
func (q *Queue) LoadErr() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.loadErr
}

// OnChange 注册状态变化回调；回调在锁外执行，面板用它做实时刷新。
func (q *Queue) OnChange(fn func(Job)) {
	if fn == nil {
		return
	}
	q.mu.Lock()
	q.onChange = append(q.onChange, fn)
	q.mu.Unlock()
}

// Enqueue 新增一个下载任务。同一 dest 上已有未结束任务时直接返回已有记录；
// 已取消的任务复用记录与保留的 .part 重新入队，实现续传。
func (q *Queue) Enqueue(rawURL, dest string, opt Options) (Job, error) {
	if err := validateURL(rawURL); err != nil {
		return Job{}, err
	}
	if err := validateDest(dest); err != nil {
		return Job{}, err
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return Job{}, errors.New("队列已关闭，不能再入队")
	}

	if old, ok := q.byDest[dest]; ok {
		switch old.State {
		case StateQueued, StateRunning, StatePaused:
			// 已有未结束任务：不重复入队，避免并发写同一文件。
			return *old, nil
		case StateCanceled:
			// 取消时保留了 .part：复用这条记录重新入队，下载时从 .part 末尾续传。
			old.URL = rawURL
			old.SHA256 = opt.SHA256
			old.Size = opt.Size
			old.Origin = originOf(opt.Origin)
			if opt.Label != "" {
				old.Label = opt.Label
			}
			old.State = StateQueued
			old.Err = ""
			old.Attempts = 0
			old.UpdatedAt = time.Now()
			q.headers[old.ID] = copyHeaders(opt.Headers)
			q.scheduleSaveLocked()
			q.fireLocked(old)
			q.wakeDispatchLocked()
			return *old, nil
		}
	}

	now := time.Now()
	j := &Job{
		ID:        newID(),
		URL:       rawURL,
		Dest:      dest,
		Origin:    originOf(opt.Origin),
		Label:     opt.Label,
		SHA256:    opt.SHA256,
		Size:      opt.Size,
		State:     StateQueued,
		Files:     1,
		CreatedAt: now,
		UpdatedAt: now,
	}
	q.jobs[j.ID] = j
	q.byDest[dest] = j
	q.headers[j.ID] = copyHeaders(opt.Headers)
	q.scheduleSaveLocked()
	q.fireLocked(j)
	q.wakeDispatchLocked()
	return *j, nil
}

// List 返回全部任务，按 CreatedAt 倒序；同一时刻创建的按 ID 排序，保证结果稳定。
func (q *Queue) List() []Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Job, 0, len(q.jobs))
	for _, j := range q.jobs {
		out = append(out, *j)
	}
	sort.Slice(out, func(i, k int) bool {
		if !out[i].CreatedAt.Equal(out[k].CreatedAt) {
			return out[i].CreatedAt.After(out[k].CreatedAt)
		}
		return out[i].ID < out[k].ID
	})
	return out
}

// Get 按 ID 取任务；不存在返回 false。
func (q *Queue) Get(id string) (Job, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	j, ok := q.jobs[id]
	if !ok {
		return Job{}, false
	}
	return *j, true
}

// Cancel 取消任务。对 queued/running/paused/canceled 有效；
// 对 done/failed 返回可读错误。取消后 .part 保留，供后续重新入队续传。
func (q *Queue) Cancel(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	j, ok := q.jobs[id]
	if !ok {
		return fmt.Errorf("任务不存在: %s", id)
	}
	switch j.State {
	case StateDone, StateFailed:
		return fmt.Errorf("任务已结束（%s），不能取消", j.State)
	}
	if cancel, ok := q.active[id]; ok {
		cancel()
	}
	j.State = StateCanceled
	j.Err = ""
	j.UpdatedAt = time.Now()
	q.scheduleSaveLocked()
	q.fireLocked(j)
	return nil
}

// Remove 删除任务记录与对应的 .part 临时文件。removeFile 为 true 时把已经落盘的
// 最终文件也一并删掉；为 false 时只清记录，文件留在原处。
func (q *Queue) Remove(id string, removeFile bool) error {
	q.mu.Lock()
	j, ok := q.jobs[id]
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("任务不存在: %s", id)
	}
	if cancel, ok := q.active[id]; ok {
		cancel()
	}
	delete(q.jobs, id)
	delete(q.byDest, j.Dest)
	delete(q.headers, id)
	q.scheduleSaveLocked()
	partAbs := filepath.Join(q.root, filepath.FromSlash(j.Dest)+".part")
	destAbs := filepath.Join(q.root, filepath.FromSlash(j.Dest))
	q.mu.Unlock()

	// 临时文件可能本来就不存在，不存在不算错误。
	if err := os.Remove(partAbs); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("删除临时文件失败: %w", err)
	}
	if !removeFile {
		return nil
	}
	// 落盘文件同理：没下完就没有最终文件，不算错误。
	if err := os.Remove(destAbs); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("删除文件失败: %w", err)
	}
	return nil
}

// originOf 归一任务来源；未标注的按用户下载处理。
func originOf(origin string) string {
	switch origin {
	case OriginPlugin, OriginUpdate:
		return origin
	default:
		return OriginUser
	}
}

// Close 停止所有在跑任务并把状态落盘为 paused。可重复调用，第二次调用直接返回。
func (q *Queue) Close() error {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return nil
	}
	q.closed = true
	for _, cancel := range q.active {
		cancel()
	}
	// 正在跑的任务退出后恢复为 paused；queued 保持原样，下次启动继续排队。
	for _, j := range q.jobs {
		if j.State == StateRunning {
			j.State = StatePaused
		}
	}
	q.active = map[string]context.CancelFunc{}
	if q.saveTimer != nil {
		q.saveTimer.Stop()
	}
	q.dirty = false
	q.mu.Unlock()

	// 等在跑的 worker 真正退出，避免落盘时任务还在写 .part。
	q.wg.Wait()

	q.mu.Lock()
	close(q.stopCh)
	q.mu.Unlock()

	return q.saveLocked()
}

// dispatch 是调度循环：有排队任务且还有并发额度时拉起 worker。
func (q *Queue) dispatch() {
	for {
		select {
		case <-q.wake:
		case <-q.stopCh:
			return
		}
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return
		}
		for _, j := range q.jobs {
			if j.State != StateQueued {
				continue
			}
			if len(q.active) >= q.parallel {
				continue
			}
			ctx, cancel := context.WithCancel(context.Background())
			q.active[j.ID] = cancel
			q.wg.Add(1)
			go q.runJob(ctx, j.ID)
		}
		q.mu.Unlock()
	}
}

// runJob 执行单个任务：先标记 running，下载结束后按结果落定状态。
func (q *Queue) runJob(ctx context.Context, id string) {
	defer q.wg.Done()

	q.mu.Lock()
	j, ok := q.jobs[id]
	if !ok {
		delete(q.active, id)
		q.mu.Unlock()
		return
	}
	headers := q.headers[id]
	opt := Options{SHA256: j.SHA256, Size: j.Size, Headers: headers}
	j.State = StateRunning
	q.scheduleSaveLocked()
	q.fireLocked(j)
	q.mu.Unlock()

	err := q.download(ctx, j, opt)

	q.mu.Lock()
	delete(q.active, id)
	switch {
	case q.closed:
		j.State = StatePaused
	case j.State == StateCanceled:
		// 被 Cancel 主动取消：保留 canceled 状态与 .part，不覆盖成 failed。
	case err != nil:
		j.State = StateFailed
		j.Err = err.Error()
	default:
		j.State = StateDone
	}
	j.UpdatedAt = time.Now()
	q.scheduleSaveLocked()
	q.fireLocked(j)
	q.mu.Unlock()

	q.wakeDispatch()
}

// wakeDispatch 通知调度循环有新任务可尝试拉起。
func (q *Queue) wakeDispatch() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *Queue) wakeDispatchLocked() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// noteProgress 更新进度并触发一次防抖落盘与回调，由下载循环高频调用。
func (q *Queue) noteProgress(j *Job) {
	q.mu.Lock()
	j.UpdatedAt = time.Now()
	q.scheduleSaveLocked()
	listeners := append([]func(Job){}, q.onChange...)
	snap := *j
	q.mu.Unlock()
	for _, fn := range listeners {
		fn(snap)
	}
}

// fireLocked 触发所有变更回调。调用方必须持有 q.mu：这里临时释放锁执行回调，
// 回调在锁外运行，避免回调里再调用队列接口造成死锁。
func (q *Queue) fireLocked(j *Job) {
	listeners := append([]func(Job){}, q.onChange...)
	snap := *j
	q.mu.Unlock()
	defer q.mu.Lock()
	for _, fn := range listeners {
		fn(snap)
	}
}

// scheduleSaveLocked 标记脏并重置防抖定时器；200ms 内的多次变化合并成一次写盘。
func (q *Queue) scheduleSaveLocked() {
	q.dirty = true
	if q.saveTimer == nil {
		q.saveTimer = time.AfterFunc(200*time.Millisecond, q.flushSave)
	} else {
		q.saveTimer.Reset(200 * time.Millisecond)
	}
}

// flushSave 到点后把脏数据落盘；没有脏数据就直接返回。
func (q *Queue) flushSave() {
	q.mu.Lock()
	if !q.dirty {
		q.mu.Unlock()
		return
	}
	q.dirty = false
	q.mu.Unlock()
	_ = q.saveLocked()
}

// queuePath 返回队列持久化文件路径。
func (q *Queue) queuePath() string {
	return filepath.Join(q.root, "queue.json")
}

// load 启动时读取 queue.json；文件损坏时记录错误并以空队列启动，不让进程崩溃。
func (q *Queue) load() {
	raw, err := os.ReadFile(q.queuePath())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		q.loadErr = fmt.Sprintf("读取队列文件失败: %v", err)
		return
	}
	var p persistedQueue
	if err := json.Unmarshal(raw, &p); err != nil {
		q.loadErr = fmt.Sprintf("队列文件解析失败: %v", err)
		return
	}
	for i := range p.Jobs {
		j := &p.Jobs[i]
		if j.ID == "" {
			continue
		}
		// 上次进程退出时正在跑的任务无法判断现场，统一恢复为 paused，等重新入队或续传。
		if j.State == StateRunning {
			j.State = StatePaused
		}
		// 老队列没有来源字段：插件下载落在 plugins/<id>/ 下，其余按用户下载算。
		if j.Origin == "" {
			if strings.HasPrefix(j.Dest, "plugins/") {
				j.Origin = OriginPlugin
			} else {
				j.Origin = OriginUser
			}
		}
		q.jobs[j.ID] = j
		q.byDest[j.Dest] = j
	}
}

// saveLocked 把当前队列原子写盘。先写临时文件再 rename，避免进程中途退出留下半截 JSON。
func (q *Queue) saveLocked() error {
	out := persistedQueue{Jobs: make([]Job, 0, len(q.jobs))}
	for _, j := range q.jobs {
		out.Jobs = append(out.Jobs, *j)
	}
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化队列失败: %w", err)
	}
	raw = append(raw, '\n')

	path := q.queuePath()
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建队列目录失败: %w", err)
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("写临时文件失败: %w", err)
	}
	if err := replaceFile(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("替换队列文件失败: %w", err)
	}
	return nil
}

// replaceFile 原子替换目标文件。Windows 上目标文件被短暂占用时 rename 会失败，
// 退避重试若干次后再报错，与平台其它持久化逻辑保持一致。
func replaceFile(tmp, dst string) error {
	var err error
	for i := 0; i < 10; i++ {
		if err = os.Rename(tmp, dst); err == nil {
			return nil
		}
		time.Sleep(time.Duration(20*(i+1)) * time.Millisecond)
	}
	return err
}

// copyHeaders 复制请求头 map，避免入队后调用方继续改动原 map 影响队列。
func copyHeaders(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// newID 生成 12 字节随机十六进制任务 ID，避免多任务 ID 碰撞。
func newID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		// rand.Read 失败极罕见；退化为时间戳序列，保证 ID 仍可用且不重复。
		return fmt.Sprintf("id-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
