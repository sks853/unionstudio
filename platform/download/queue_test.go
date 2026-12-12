package download

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// waitJob 轮询等待任务进入指定状态；中途进入 failed/canceled 直接判失败。
func waitJob(t *testing.T, q *Queue, id string, want State, timeout time.Duration) Job {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		j, ok := q.Get(id)
		if !ok {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if j.State == want {
			return j
		}
		if j.State == StateFailed || j.State == StateCanceled {
			t.Fatalf("任务进入 %s：%s", j.State, j.Err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	j, _ := q.Get(id)
	t.Fatalf("等待状态 %s 超时，当前 %s（%s）", want, j.State, j.Err)
	return Job{}
}

// testPayload 造一段可重复的确定性内容，便于算 sha256 与比对落盘结果。
func testPayload(blocks int) []byte {
	return []byte(strings.Repeat("abcdefgh", blocks))
}

func TestDownloadOKVerifySHA256(t *testing.T) {
	payload := testPayload(1000)
	sum := sha256.Sum256(payload)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	}))
	defer srv.Close()

	root := t.TempDir()
	q := NewQueue(root, 2)
	defer q.Close()

	j, err := q.Enqueue(srv.URL, "files/a.bin", Options{
		SHA256: hex.EncodeToString(sum[:]),
		Size:   int64(len(payload)),
	})
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	done := waitJob(t, q, j.ID, StateDone, 5*time.Second)
	if done.Done != int64(len(payload)) {
		t.Fatalf("进度不对: 得到 %d，期望 %d", done.Done, len(payload))
	}
	raw, err := os.ReadFile(filepath.Join(root, "files", "a.bin"))
	if err != nil {
		t.Fatalf("读结果文件失败: %v", err)
	}
	if !bytes.Equal(raw, payload) {
		t.Fatalf("落盘内容与原始内容不一致")
	}
}

func TestResumeWith206(t *testing.T) {
	payload := testPayload(1000)
	sum := sha256.Sum256(payload)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rg := r.Header.Get("Range")
		if rg == "" {
			w.Write(payload)
			return
		}
		var start int64
		fmt.Sscanf(rg, "bytes=%d-", &start)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, int64(len(payload))-1, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(payload[start:])
	}))
	defer srv.Close()

	root := t.TempDir()
	// 预先写入前 4000 字节作为断点，模拟上次中断留下的 .part。
	if err := os.WriteFile(filepath.Join(root, "a.bin.part"), payload[:4000], 0o644); err != nil {
		t.Fatalf("写预置 .part 失败: %v", err)
	}

	q := NewQueue(root, 2)
	defer q.Close()
	j, err := q.Enqueue(srv.URL, "a.bin", Options{SHA256: hex.EncodeToString(sum[:])})
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	waitJob(t, q, j.ID, StateDone, 5*time.Second)

	raw, err := os.ReadFile(filepath.Join(root, "a.bin"))
	if err != nil {
		t.Fatalf("读结果文件失败: %v", err)
	}
	if !bytes.Equal(raw, payload) {
		t.Fatalf("续传后落盘内容与原始内容不一致")
	}
}

func TestServerIgnoresRangeFallsBackToFull(t *testing.T) {
	payload := testPayload(500)

	// 服务端不支持 Range：无论请求带不带 Range，都回 200 完整内容。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	}))
	defer srv.Close()

	root := t.TempDir()
	// 预置一段垃圾内容：服务端回 200 时必须丢弃旧 .part 从头写，不能拼到垃圾后面。
	if err := os.WriteFile(filepath.Join(root, "a.bin.part"), []byte("garbage-bytes"), 0o644); err != nil {
		t.Fatalf("写预置 .part 失败: %v", err)
	}

	q := NewQueue(root, 2)
	defer q.Close()
	j, err := q.Enqueue(srv.URL, "a.bin", Options{Size: int64(len(payload))})
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	waitJob(t, q, j.ID, StateDone, 5*time.Second)

	raw, err := os.ReadFile(filepath.Join(root, "a.bin"))
	if err != nil {
		t.Fatalf("读结果文件失败: %v", err)
	}
	if !bytes.Equal(raw, payload) {
		t.Fatalf("不支持 Range 时从头下载，落盘内容应为完整原始内容")
	}
}

func TestSHA256Mismatch(t *testing.T) {
	payload := testPayload(200)
	wrong := sha256.Sum256([]byte("other"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	}))
	defer srv.Close()

	root := t.TempDir()
	q := NewQueue(root, 2)
	defer q.Close()
	j, err := q.Enqueue(srv.URL, "a.bin", Options{SHA256: hex.EncodeToString(wrong[:])})
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	failed := waitJob(t, q, j.ID, StateFailed, 5*time.Second)
	if !strings.Contains(failed.Err, "sha256 不一致") {
		t.Fatalf("错误应说明 sha256 不一致，得到: %s", failed.Err)
	}
	if !strings.Contains(failed.Err, "期望") || !strings.Contains(failed.Err, "实际") {
		t.Fatalf("错误应带期望与实际值，得到: %s", failed.Err)
	}
	// 校验失败后 .part 必须删除，避免下次续传拼进坏片段。
	if _, err := os.Stat(filepath.Join(root, "a.bin.part")); !os.IsNotExist(err) {
		t.Fatalf("校验失败后 .part 应被删除，stat 结果: %v", err)
	}
}

func TestCancelKeepsPartAndResumes(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 先下发一个字节并 flush，让本地 .part 真正落地后再阻塞，
		// 这样取消时保留的是有内容的断点文件。
		w.Write([]byte("x"))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-release
	}))
	defer srv.Close()

	root := t.TempDir()
	q := NewQueue(root, 2)
	j, err := q.Enqueue(srv.URL, "a.bin", Options{})
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	waitJob(t, q, j.ID, StateRunning, 5*time.Second)
	// 等首字节写入本地 .part，避免取消发生在文件创建之前。
	time.Sleep(50 * time.Millisecond)

	if err := q.Cancel(j.ID); err != nil {
		t.Fatalf("取消失败: %v", err)
	}
	waitJob(t, q, j.ID, StateCanceled, 5*time.Second)

	// 取消后 .part 保留，供后续重新入队续传。
	if _, err := os.Stat(filepath.Join(root, "a.bin.part")); err != nil {
		t.Fatalf("取消后 .part 应保留: %v", err)
	}

	// 重新入队同一 dest：应复用原记录并续传保留的 .part。
	j2, err := q.Enqueue(srv.URL, "a.bin", Options{})
	if err != nil {
		t.Fatalf("重新入队失败: %v", err)
	}
	if j2.ID != j.ID {
		t.Fatalf("应复用原任务记录，得到新 ID %s", j2.ID)
	}
	close(release)
	waitJob(t, q, j2.ID, StateDone, 5*time.Second)
	q.Close()
}

func TestConcurrencyLimit(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	root := t.TempDir()
	q := NewQueue(root, 2)
	defer q.Close()

	ids := make([]string, 5)
	for i := range ids {
		j, err := q.Enqueue(srv.URL, fmt.Sprintf("f%d.bin", i), Options{})
		if err != nil {
			t.Fatalf("入队失败: %v", err)
		}
		ids[i] = j.ID
	}

	// 等前两个任务进入阻塞态，再采样同时在跑的数量，验证并发上限。
	time.Sleep(200 * time.Millisecond)
	running := 0
	for _, id := range ids {
		if j, _ := q.Get(id); j.State == StateRunning {
			running++
		}
	}
	if running > 2 {
		t.Fatalf("同时在跑 %d 个，超过并发上限 2", running)
	}

	close(release)
	for _, id := range ids {
		waitJob(t, q, id, StateDone, 5*time.Second)
	}
}

func TestPersistRestoreRunningToPaused(t *testing.T) {
	payload := testPayload(300)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	}))
	defer srv.Close()

	root := t.TempDir()
	q := NewQueue(root, 2)
	j, err := q.Enqueue(srv.URL, "a.bin", Options{Size: int64(len(payload))})
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	waitJob(t, q, j.ID, StateDone, 5*time.Second)
	if err := q.Close(); err != nil {
		t.Fatalf("关闭队列失败: %v", err)
	}

	// 模拟上次进程退出时任务正在跑：把落盘记录里的 done 改成 running 写回。
	queuePath := filepath.Join(root, "queue.json")
	raw, err := os.ReadFile(queuePath)
	if err != nil {
		t.Fatalf("读队列文件失败: %v", err)
	}
	raw = bytes.ReplaceAll(raw, []byte(`"state": "done"`), []byte(`"state": "running"`))
	if err := os.WriteFile(queuePath, raw, 0o644); err != nil {
		t.Fatalf("改写队列文件失败: %v", err)
	}

	q2 := NewQueue(root, 2)
	defer q2.Close()
	got, ok := q2.Get(j.ID)
	if !ok {
		t.Fatalf("恢复后任务记录应存在")
	}
	if got.State != StatePaused {
		t.Fatalf("上次 running 的任务应恢复为 paused，得到 %s", got.State)
	}
}

func TestPersistRestoresQueuedAndTerminal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("x"))
	}))
	defer srv.Close()

	root := t.TempDir()
	q := NewQueue(root, 1)
	done, _ := q.Enqueue(srv.URL, "done.bin", Options{})
	waitJob(t, q, done.ID, StateDone, 5*time.Second)
	// 入队一个 queued 任务后直接关闭，验证 queued 原样恢复。
	pending, _ := q.Enqueue(srv.URL, "pending.bin", Options{})
	if err := q.Close(); err != nil {
		t.Fatalf("关闭队列失败: %v", err)
	}

	q2 := NewQueue(root, 1)
	defer q2.Close()
	if got, ok := q2.Get(done.ID); !ok || got.State != StateDone {
		t.Fatalf("done 任务应原样恢复，得到 %+v", got)
	}
	if got, ok := q2.Get(pending.ID); !ok || got.State != StateQueued {
		t.Fatalf("queued 任务应原样恢复，得到 %+v", got)
	}
}

func TestPathSafetyRejected(t *testing.T) {
	q := NewQueue(t.TempDir(), 2)
	defer q.Close()

	cases := []struct {
		dest string
		want string
	}{
		{"", "不能为空"},
		{"/etc/passwd", "绝对路径"},
		{`C:\Windows\system32`, "盘符"},
		{"../escape.bin", ".. 段"},
		{"a/../../escape.bin", ".. 段"},
		{`a\..\..\escape.bin`, ".. 段"},
	}
	for _, c := range cases {
		_, err := q.Enqueue("http://example.com/x", c.dest, Options{})
		if err == nil {
			t.Fatalf("dest %q 应被拒绝", c.dest)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Fatalf("dest %q 错误应包含 %q，得到: %v", c.dest, c.want, err)
		}
	}
}

func TestHTTPErrorClassification(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantCode string
	}{
		{"404", http.StatusNotFound, "not-found-snippet", "404"},
		{"500", http.StatusInternalServerError, "boom-500", "500"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			}))
			defer srv.Close()

			root := t.TempDir()
			q := NewQueue(root, 2)
			defer q.Close()
			j, err := q.Enqueue(srv.URL, "a.bin", Options{})
			if err != nil {
				t.Fatalf("入队失败: %v", err)
			}
			failed := waitJob(t, q, j.ID, StateFailed, 5*time.Second)
			if !strings.Contains(failed.Err, c.wantCode) {
				t.Fatalf("错误应带状态码 %s，得到: %s", c.wantCode, failed.Err)
			}
			if !strings.Contains(failed.Err, c.body) {
				t.Fatalf("错误应带响应体摘要，得到: %s", failed.Err)
			}
		})
	}
}

func TestCorruptQueueJSON(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "queue.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatalf("写损坏文件失败: %v", err)
	}
	q := NewQueue(root, 2)
	defer q.Close()
	if q.LoadErr() == "" {
		t.Fatalf("损坏的队列文件应记录 LoadErr")
	}
	if list := q.List(); len(list) != 0 {
		t.Fatalf("损坏文件应以空队列启动，得到 %d 条", len(list))
	}
}

func TestCloseIdempotent(t *testing.T) {
	q := NewQueue(t.TempDir(), 2)
	if err := q.Close(); err != nil {
		t.Fatalf("首次 Close 失败: %v", err)
	}
	if err := q.Close(); err != nil {
		t.Fatalf("重复 Close 应无错误，得到: %v", err)
	}
}

func TestListOrderDescending(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("x"))
	}))
	defer srv.Close()

	root := t.TempDir()
	q := NewQueue(root, 1)
	defer q.Close()
	first, _ := q.Enqueue(srv.URL, "first.bin", Options{})
	time.Sleep(5 * time.Millisecond)
	second, _ := q.Enqueue(srv.URL, "second.bin", Options{})

	list := q.List()
	if len(list) != 2 {
		t.Fatalf("应有 2 条任务，得到 %d", len(list))
	}
	if list[0].ID != second.ID || list[1].ID != first.ID {
		t.Fatalf("List 应按创建时间倒序，得到 %s, %s", list[0].ID, list[1].ID)
	}
}
