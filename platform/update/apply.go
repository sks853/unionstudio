package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// pendingRecord 是替换前写入的待决记录，启动时据此判断上次更新是否成功。
type pendingRecord struct {
	OldVersion string    `json:"old_version"`
	NewVersion string    `json:"new_version"`
	OldExe     string    `json:"old_exe"`
	NewExe     string    `json:"new_exe"`
	StartedAt  time.Time `json:"started_at"`
	PID        int       `json:"pid"`
}

// Apply 校验通过后替换可执行文件。替换前先写 pending.json，启动时由
// RecoverOnStart 确认健康或回滚；回滚不碰配置与数据目录。
//
// 注意：本方法只做文件替换，不负责重启实例。重启由调用方走平台既有的看护
// 进程路径（放锁 → 等端口释放 → 拉起新进程），更新包不自己发明第二套重启；
// 替换成功返回 nil 后，旧进程是否退出、何时拉起新实例都由平台侧控制。
func (m *Manager) Apply(ctx context.Context, version string) error {
	if _, err := m.Verify(version); err != nil {
		return err
	}
	if err := m.ensureQueueDone(); err != nil {
		return err
	}

	m.mu.Lock()
	st := m.state
	m.mu.Unlock()
	if version != "" && version != st.Latest {
		return fmt.Errorf("请求的版本 %s 与检查结果 %s 不一致", version, st.Latest)
	}
	version = st.Latest

	newExe := m.newExePath(version)
	oldExe := m.opts.ExePath
	backup := m.oldExePath()

	rec := pendingRecord{
		OldVersion: st.Current,
		NewVersion: version,
		OldExe:     oldExe,
		NewExe:     newExe,
		StartedAt:  time.Now(),
		PID:        os.Getpid(),
	}
	if err := m.writePending(rec); err != nil {
		return err
	}

	if err := m.replaceExecutable(oldExe, backup, newExe); err != nil {
		// 替换没换成：删掉 pending.json，避免下次启动误判成「未确认健康」
		// 而回滚一个其实没替换成功的版本。
		_ = os.Remove(m.pendingPath())
		return fmt.Errorf("替换可执行文件失败: %w", err)
	}
	return nil
}

// helperStarter 拉起 helper 的注入点；测试里可替换成假实现，避免真的起子进程。
var helperStarter = func(m *Manager, oldExe, newExe string) error {
	return m.launchHelper(oldExe, newExe)
}

// replaceExecutable 先尝试同目录直接重命名；失败则拉起 helper 等主进程退出后替换。
func (m *Manager) replaceExecutable(oldExe, backup, newExe string) error {
	// 旧备份先清掉，避免重命名时目标已存在。
	_ = os.Remove(backup)

	if err := renameWithRetry(oldExe, backup); err == nil {
		if rerr := renameWithRetry(newExe, oldExe); rerr != nil {
			// 第二步失败：把备份挪回去，尽量恢复现场。
			_ = renameWithRetry(backup, oldExe)
			return rerr
		}
		return nil
	}

	// 直接重命名不可行（文件被占用/杀软锁定等）：复制当前 exe 为 helper，
	// 由 helper 等待本进程退出后再完成替换。
	return helperStarter(m, oldExe, newExe)
}

// launchHelper 把当前可执行文件复制成 updater.exe，以看护参数拉起。
// helper 只负责等主进程退出后完成文件替换，不会再拉起新实例；新实例由
// 平台侧重启路径负责。入口参数 --wait-pid/--replace/--new 需由主程序入口映射到 RunHelper。
func (m *Manager) launchHelper(oldExe, newExe string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("定位可执行文件失败: %w", err)
	}
	updater := filepath.Join(m.updateDir(), "updater.exe")
	if err := copyFile(self, updater); err != nil {
		return fmt.Errorf("复制 helper 失败: %w", err)
	}
	cmd := exec.Command(updater,
		"--wait-pid", fmt.Sprintf("%d", os.Getpid()),
		"--replace", oldExe,
		"--new", newExe,
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("拉起 helper 失败: %w", err)
	}
	return nil
}

// RunHelper 是 helper 模式入口：等待指定 PID 退出后，把 new 替换到 old。
// 主程序入口应把 --wait-pid/--replace/--new 参数解析后调用本函数。
func RunHelper(waitPID int, oldExe, newExe string) error {
	if err := waitProcess(waitPID); err != nil {
		return fmt.Errorf("等待旧进程退出失败: %w", err)
	}
	backup := oldExe + ".old"
	_ = os.Remove(backup)
	if err := renameWithRetry(oldExe, backup); err != nil {
		return fmt.Errorf("helper 备份旧文件失败: %w", err)
	}
	if err := renameWithRetry(newExe, oldExe); err != nil {
		_ = renameWithRetry(backup, oldExe)
		return fmt.Errorf("helper 替换新文件失败: %w", err)
	}
	return nil
}

// RecoverOnStart 在新进程启动时调用：有 pending 记录时，按健康确认标记与
// 宽限窗口判断上次更新是否成功；失败则还原 .old 备份，不碰配置与数据目录。
func (m *Manager) RecoverOnStart(ctx context.Context) (Recovered, error) {
	rec, err := m.readPending()
	if err != nil {
		return Recovered{}, err
	}
	if rec == nil {
		return Recovered{}, nil
	}

	// 新进程已确认健康：清掉待决记录与旧备份、失败映像。
	//
	// 只认「普通文件」：ok 路径上如果有同名目录或其它东西，说明健康标记没写成，
	// 这时候清 pending 会把一次未确认的更新当成成功。
	if info, err := os.Stat(m.okPath()); err == nil && info.Mode().IsRegular() {
		_ = os.Remove(m.pendingPath())
		_ = os.Remove(m.oldExePath())
		_ = os.Remove(m.failedExePath())
		return Recovered{}, nil
	}

	elapsed := time.Since(rec.StartedAt)
	if elapsed <= m.opts.GraceWindow {
		// 还在宽限窗口内：留给新进程完成启动，暂不回滚。
		return Recovered{}, nil
	}

	// 超过宽限窗口仍未确认健康：判定上次更新失败，还原旧版本。
	backup := rec.OldExe + ".old"
	failed := rec.OldExe + ".failed"
	if _, err := os.Stat(backup); err != nil {
		return Recovered{RolledBack: false},
			fmt.Errorf("更新后未成功启动，且旧版本备份不存在（%s），无法自动回滚: %w", backup, err)
	}

	// Windows 上直接用 .old 覆盖正在运行的映像会因共享冲突失败；这里拆成两次
	// 纯改名：先把当前（新版本）映像改名为 .failed，再把 .old 改名回 exe 路径，
	// 第二步目标路径已空，是新建文件而不是覆盖。
	if err := renameWithRetry(rec.OldExe, failed); err != nil {
		// 第一步失败：不动 .old，错误文案里带上备份路径便于人工处理。
		return Recovered{RolledBack: false},
			fmt.Errorf("回滚第一步失败（旧版本备份仍在 %s）: %w", backup, err)
	}
	if err := renameWithRetry(backup, rec.OldExe); err != nil {
		// 第二步失败：把 .failed 挪回去尽量恢复现场。
		_ = renameWithRetry(failed, rec.OldExe)
		return Recovered{RolledBack: false},
			fmt.Errorf("回滚还原旧版本失败: %w", err)
	}
	_ = os.Remove(m.pendingPath())

	return Recovered{
		RolledBack: true,
		Restart:    true,
		OldVersion: rec.OldVersion,
		Reason:     "更新后未成功启动",
	}, nil
}

// ConfirmHealthy 由启动成功的新进程调用：写健康标记并清掉待决记录。
func (m *Manager) ConfirmHealthy() error {
	if err := os.MkdirAll(m.updateDir(), 0o755); err != nil {
		return fmt.Errorf("创建更新目录失败: %w", err)
	}
	if err := os.WriteFile(m.okPath(), []byte(time.Now().Format(time.RFC3339)), 0o644); err != nil {
		return fmt.Errorf("写健康标记失败: %w", err)
	}
	_ = os.Remove(m.pendingPath())
	_ = os.Remove(m.oldExePath())
	_ = os.Remove(m.failedExePath())
	return nil
}

// writePending 原子写入 pending.json：先写临时文件再同目录重命名。
func (m *Manager) writePending(rec pendingRecord) error {
	if err := os.MkdirAll(m.updateDir(), 0o755); err != nil {
		return fmt.Errorf("创建更新目录失败: %w", err)
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化待决记录失败: %w", err)
	}
	path := m.pendingPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("写待决记录失败: %w", err)
	}
	if err := renameWithRetry(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("落盘待决记录失败: %w", err)
	}
	return nil
}

// readPending 读取待决记录；文件不存在返回 (nil, nil)。
func (m *Manager) readPending() (*pendingRecord, error) {
	raw, err := os.ReadFile(m.pendingPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取待决记录失败: %w", err)
	}
	var rec pendingRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("待决记录解析失败: %w", err)
	}
	return &rec, nil
}

// renameWithRetry 同目录重命名；Windows 上目标被短暂占用时退避重试若干次。
func renameWithRetry(from, to string) error {
	var err error
	for i := 0; i < 10; i++ {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		time.Sleep(time.Duration(20*(i+1)) * time.Millisecond)
	}
	return err
}

// copyFile 复制文件内容，用于生成 helper 副本。
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	defer out.Close()
	buf := make([]byte, 32<<10)
	for {
		n, rerr := in.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return rerr
		}
	}
	return out.Sync()
}
