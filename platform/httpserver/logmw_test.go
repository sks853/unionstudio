package httpserver

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unionstudio/platform/logx"
)

// newTestLogs 起一份写临时目录、级别为 lv 的日志管理器。
func newTestLogs(t *testing.T, lv logx.Level) (*logx.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	l, err := logx.Open(logx.Options{Dir: dir, Level: lv, KeepDays: 7})
	if err != nil {
		t.Fatalf("打开日志: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	m := logx.NewManager(l, logx.ManagerOptions{Dir: dir, Level: lv, KeepDays: 7})
	return m, dir
}

// readLog 读出今天那份 JSONL 的全部内容。
func readLog(t *testing.T, dir string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "unionstudio-*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("没有日志文件: %v %v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("读日志: %v", err)
	}
	return string(raw)
}

// TestRecoverMWPersistsPanic 钉住这条：处理请求时 panic，堆栈必须落盘，
// 且上下文里的凭据类查询参数要打码、客户端地址不带端口。
func TestRecoverMWPersistsPanic(t *testing.T) {
	m, dir := newTestLogs(t, logx.Debug)
	s := &Server{logs: m, logger: log.New(io.Discard, "", 0)}

	h := s.recoverMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("空指针")
	}))
	req := httptest.NewRequest(http.MethodPost, "http://host/api/designer/debug/action?token=abc123&x=1", nil)
	req.RemoteAddr = "10.1.2.3:5678"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic 应回 500，实际 %d", rec.Code)
	}
	text := readLog(t, dir)
	for _, want := range []string{
		"请求处理 panic",
		`"query":"token=***&x=1"`,
		`"remote":"10.1.2.3"`,
		`"status":500`,
		`"stack":"`,
		"空指针",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("日志里缺少 %s：\n%s", want, text)
		}
	}
	if strings.Contains(text, "abc123") {
		t.Fatalf("查询串里的令牌不该原样落盘：\n%s", text)
	}
	if strings.Contains(text, "5678") {
		t.Fatalf("客户端端口不该落盘：\n%s", text)
	}
}

// TestObserveRequestRecords5xx 钉住这条：服务端自己回 5xx 也要落盘，
// 而 2xx 不进日志（日志页不是访问流水）。
func TestObserveRequestRecords5xx(t *testing.T) {
	m, dir := newTestLogs(t, logx.Debug)
	s := &Server{logs: m, logger: log.New(io.Discard, "", 0)}

	ok := s.recoverMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	ok.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://host/api/status", nil))
	// 2xx 不进日志，连文件都不该被创建：日志不是访问流水。
	if files, _ := filepath.Glob(filepath.Join(dir, "unionstudio-*.jsonl")); len(files) != 0 {
		t.Fatalf("2xx 不该产生日志文件：%v", files)
	}

	bad := s.recoverMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusServiceUnavailable)
	}))
	bad.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://host/api/plugins", nil))

	text := readLog(t, dir)
	if !strings.Contains(text, "请求处理失败") || !strings.Contains(text, `"status":503`) {
		t.Fatalf("5xx 应落盘并带状态码：\n%s", text)
	}
}

// TestPanicPersistsAtErrorLevel 钉住这条：级别定在 error（默认）时，panic 照样落盘，
// 而常规流水一条不写。
func TestPanicPersistsAtErrorLevel(t *testing.T) {
	m, dir := newTestLogs(t, logx.Error)
	s := &Server{logs: m, logger: log.New(io.Discard, "", 0)}

	h := s.recoverMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("只记错误也要留痕")
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://host/api/x", nil))

	text := readLog(t, dir)
	if !strings.Contains(text, "只记错误也要留痕") {
		t.Fatalf("error 级别下 panic 仍应落盘：\n%s", text)
	}
	if strings.Contains(text, `"level":"info"`) {
		t.Fatalf("error 级别下不该有 info 记录：\n%s", text)
	}
}
