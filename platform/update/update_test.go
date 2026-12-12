package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testFeed 造一份清单：releases 由调用方给定，平台标识取当前 GOOS/GOARCH。
func testFeed(channel string, releases []Release) Feed {
	return Feed{Schema: 1, Channel: channel, Releases: releases}
}

// testAsset 造一个指向前端负载服务的 asset。
func testAsset(url, sha string, size int64, sig string) Asset {
	return Asset{URL: url, SHA256: sha, Sig: sig, Size: size}
}

// feedTLSServer 用自签 TLS 服务返回清单 JSON。
func feedTLSServer(t *testing.T, feed Feed) *httptest.Server {
	t.Helper()
	raw, err := json.Marshal(feed)
	if err != nil {
		t.Fatal(err)
	}
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
}

// feedHTTPServer 返回一个明文 http 清单服务，用于校验 http 被拒绝的场景。
func feedHTTPServer(t *testing.T, feed Feed) *httptest.Server {
	t.Helper()
	raw, err := json.Marshal(feed)
	if err != nil {
		t.Fatal(err)
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
}

// payloadServer 返回一段固定字节的下载服务。
func payloadServer(t *testing.T, payload []byte) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
}

// newTestManager 在临时目录里构造一个 Manager：exe 与实例根都落在临时目录。
func newTestManager(t *testing.T, feedURL, current string, opts Options) *Manager {
	t.Helper()
	root := t.TempDir()
	exe := filepath.Join(root, "unionstudio.exe")
	if err := os.WriteFile(exe, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	opts.FeedURL = feedURL
	opts.CurrentVersion = current
	opts.InstanceRoot = root
	opts.ExePath = exe
	m, err := NewManager(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

// signForAsset 用私钥对安装包指纹签名，返回 base64 签名串。
func signForAsset(priv ed25519.PrivateKey, version, sha string, size int64) string {
	msg := []byte(CanonicalMessage(version, sha, size))
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg))
}

// waitDownload 轮询等待下载任务结束；失败或超时直接判失败。
func waitDownload(t *testing.T, m *Manager, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		dl := m.Snapshot().Download
		if dl == nil || dl.JobID == "" {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		job, ok := m.queue.Get(dl.JobID)
		if !ok {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		switch job.State {
		case "done":
			return
		case "failed", "canceled":
			t.Fatalf("下载进入 %s：%s", job.State, job.Err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("等待下载完成超时")
}

func TestCheckAvailable(t *testing.T) {
	payload := []byte("release-binary-body")
	sum := sha256.Sum256(payload)
	sha := hex.EncodeToString(sum[:])

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	payloadSrv := payloadServer(t, payload)
	defer payloadSrv.Close()

	rel := Release{
		Version: "0.9.1",
		Date:    "2026-12-12",
		Notes:   "测试更新",
		Assets: map[string]Asset{
			PlatformID(): testAsset(payloadSrv.URL, sha, int64(len(payload)),
				signForAsset(priv, "0.9.1", sha, int64(len(payload)))),
		},
	}
	feed := testFeed("stable", []Release{rel})
	srv := feedTLSServer(t, feed)
	defer srv.Close()

	m := newTestManager(t, srv.URL, "0.9.0", Options{
		AllowInsecure: true,
		PubKeyHex:     hex.EncodeToString(pub),
	})

	st, err := m.Check(context.Background())
	if err != nil {
		t.Fatalf("Check 不应报错: %v", err)
	}
	if !st.Available {
		t.Fatalf("应当有更新，LastError=%s", st.LastError)
	}
	if st.Downgrade {
		t.Fatal("不应标记为降级")
	}
	if st.Latest != "0.9.1" {
		t.Fatalf("Latest=%s，期望 0.9.1", st.Latest)
	}
	if st.Channel != "stable" {
		t.Fatalf("Channel=%s，期望 stable", st.Channel)
	}
	if st.Asset == nil {
		t.Fatal("Asset 不应为空")
	}
	if st.Asset.URL != payloadSrv.URL {
		t.Fatalf("选中的 asset URL=%s，期望 %s", st.Asset.URL, payloadSrv.URL)
	}
	if st.Asset.Size != int64(len(payload)) {
		t.Fatalf("Size=%d，期望 %d", st.Asset.Size, len(payload))
	}

	// State 必须能直接回给界面：字段名小写下划线。
	out, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("State 序列化失败: %v", err)
	}
	for _, key := range []string{"current", "latest", "channel", "checked_at", "available", "downgrade", "feed_url"} {
		if !strings.Contains(string(out), `"`+key+`"`) {
			t.Fatalf("JSON 缺少字段 %s: %s", key, out)
		}
	}
}

func TestCheckDowngradeRejected(t *testing.T) {
	rel := Release{Version: "0.8.0", Assets: map[string]Asset{
		PlatformID(): testAsset("https://example.com/x", "", 0, ""),
	}}
	feed := testFeed("stable", []Release{rel})
	srv := feedTLSServer(t, feed)
	defer srv.Close()

	m := newTestManager(t, srv.URL, "0.9.0", Options{AllowInsecure: true})
	st, err := m.Check(context.Background())
	if err == nil {
		t.Fatal("降级应被默认拒绝并返回错误")
	}
	if !st.Downgrade {
		t.Fatal("应当标记为降级")
	}
	if st.Available {
		t.Fatal("默认不应允许安装降级包")
	}
	if !strings.Contains(err.Error(), "降级") {
		t.Fatalf("错误应说明降级原因: %v", err)
	}

	// 显式允许降级后可装。
	m2 := newTestManager(t, srv.URL, "0.9.0", Options{AllowInsecure: true, AllowDowngrade: true})
	st2, err2 := m2.Check(context.Background())
	if err2 != nil {
		t.Fatalf("允许降级后不应报错: %v", err2)
	}
	if !st2.Available || !st2.Downgrade {
		t.Fatalf("允许降级后应 Available=true 且 Downgrade=true: %+v", st2)
	}
}

func TestCheckMinPlatformRejected(t *testing.T) {
	rel := Release{
		Version:     "0.9.2",
		MinPlatform: "0.9.5",
		Assets: map[string]Asset{
			PlatformID(): testAsset("https://example.com/x", "", 0, ""),
		},
	}
	feed := testFeed("stable", []Release{rel})
	srv := feedTLSServer(t, feed)
	defer srv.Close()

	m := newTestManager(t, srv.URL, "0.9.0", Options{AllowInsecure: true})
	st, err := m.Check(context.Background())
	if err == nil {
		t.Fatal("min_platform 不满足应拒绝")
	}
	if st.Available {
		t.Fatal("不应可用")
	}
	if !strings.Contains(err.Error(), "需要平台 >= 0.9.5") {
		t.Fatalf("错误应包含要求版本: %v", err)
	}
}

func TestCheckFeedBroken(t *testing.T) {
	// 404 响应。
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("not found"))
	}))
	defer srv404.Close()
	m := newTestManager(t, srv404.URL, "0.9.0", Options{AllowInsecure: true})
	if _, err := m.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("404 应返回可读错误: %v", err)
	}

	// 非法 JSON。
	srvBad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{not-json"))
	}))
	defer srvBad.Close()
	m2 := newTestManager(t, srvBad.URL, "0.9.0", Options{AllowInsecure: true})
	if _, err := m2.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "JSON") {
		t.Fatalf("JSON 解析失败应返回可读错误: %v", err)
	}
}

func TestCheckHTTPRejected(t *testing.T) {
	rel := Release{Version: "0.9.1", Assets: map[string]Asset{
		PlatformID(): testAsset("https://example.com/x", "", 0, ""),
	}}
	feed := testFeed("stable", []Release{rel})
	srv := feedHTTPServer(t, feed)
	defer srv.Close()

	// 默认拒绝 http。
	m := newTestManager(t, srv.URL, "0.9.0", Options{})
	if _, err := m.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("http 应被拒绝: %v", err)
	}

	// 开启 AllowInsecure 后接受，且 State 标注风险。
	m2 := newTestManager(t, srv.URL, "0.9.0", Options{AllowInsecure: true})
	st, err := m2.Check(context.Background())
	if err != nil {
		t.Fatalf("AllowInsecure 下不应报错: %v", err)
	}
	if !st.Insecure {
		t.Fatal("Insecure 应标记为 true")
	}

	// 自签 TLS 默认被拒；AllowInsecure 下放行。
	tlsSrv := feedTLSServer(t, feed)
	defer tlsSrv.Close()
	m3 := newTestManager(t, tlsSrv.URL, "0.9.0", Options{})
	if _, err := m3.Check(context.Background()); err == nil {
		t.Fatal("自签证书默认应被拒绝")
	}
	m4 := newTestManager(t, tlsSrv.URL, "0.9.0", Options{AllowInsecure: true})
	if _, err := m4.Check(context.Background()); err != nil {
		t.Fatalf("AllowInsecure 下自签证书应放行: %v", err)
	}
}

func TestDownloadAndVerifyOK(t *testing.T) {
	payload := []byte("download-and-verify-ok")
	sum := sha256.Sum256(payload)
	sha := hex.EncodeToString(sum[:])

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	payloadSrv := payloadServer(t, payload)
	defer payloadSrv.Close()

	rel := Release{
		Version: "0.9.1",
		Assets: map[string]Asset{
			PlatformID(): testAsset(payloadSrv.URL, sha, int64(len(payload)),
				signForAsset(priv, "0.9.1", sha, int64(len(payload)))),
		},
	}
	srv := feedTLSServer(t, testFeed("stable", []Release{rel}))
	defer srv.Close()

	m := newTestManager(t, srv.URL, "0.9.0", Options{
		AllowInsecure: true,
		PubKeyHex:     hex.EncodeToString(pub),
	})
	if _, err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}

	if _, err := m.Download(context.Background(), "0.9.1"); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	waitDownload(t, m, 5*time.Second)

	st, err := m.Verify("0.9.1")
	if err != nil {
		t.Fatalf("校验应通过: %v", err)
	}
	if st.LastError != "" {
		t.Fatalf("不应有错误: %s", st.LastError)
	}
	if _, err := os.Stat(m.newExePath("0.9.1")); err != nil {
		t.Fatalf("安装包应已落盘: %v", err)
	}
}

func TestVerifySHA256Mismatch(t *testing.T) {
	payload := []byte("actual-binary")
	sum := sha256.Sum256(payload)
	actualHex := hex.EncodeToString(sum[:])
	wrongSHA := strings.Repeat("0", 64)

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	rel := Release{
		Version: "0.9.1",
		Assets: map[string]Asset{
			PlatformID(): testAsset("https://example.com/x", wrongSHA, int64(len(payload)),
				signForAsset(priv, "0.9.1", wrongSHA, int64(len(payload)))),
		},
	}
	srv := feedTLSServer(t, testFeed("stable", []Release{rel}))
	defer srv.Close()

	m := newTestManager(t, srv.URL, "0.9.0", Options{
		AllowInsecure: true,
		PubKeyHex:     hex.EncodeToString(pub),
	})
	if _, err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 直接把内容写进 .new，绕过队列，专门验证 Verify 的哈希比对与清理。
	path := m.newExePath("0.9.1")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = m.Verify("0.9.1")
	if err == nil {
		t.Fatal("哈希不符应报错")
	}
	if !strings.Contains(err.Error(), "校验和不符") ||
		!strings.Contains(err.Error(), wrongSHA) ||
		!strings.Contains(err.Error(), actualHex) {
		t.Fatalf("错误应包含期望/实际哈希: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("校验失败应删除 .new 文件")
	}
}

func TestVerifySignatureInvalid(t *testing.T) {
	payload := []byte("signed-binary")
	sum := sha256.Sum256(payload)
	sha := hex.EncodeToString(sum[:])

	// 用另一对密钥验签，必然失败。
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, otherPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	rel := Release{
		Version: "0.9.1",
		Assets: map[string]Asset{
			PlatformID(): testAsset("https://example.com/x", sha, int64(len(payload)),
				signForAsset(otherPriv, "0.9.1", sha, int64(len(payload)))),
		},
	}
	srv := feedTLSServer(t, testFeed("stable", []Release{rel}))
	defer srv.Close()

	m := newTestManager(t, srv.URL, "0.9.0", Options{
		AllowInsecure: true,
		PubKeyHex:     hex.EncodeToString(pub),
	})
	if _, err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}

	path := m.newExePath("0.9.1")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = m.Verify("0.9.1")
	if err == nil {
		t.Fatal("签名无效应报错")
	}
	if !strings.Contains(err.Error(), "签名无效") {
		t.Fatalf("错误应为签名无效: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("签名失败应删除 .new 文件")
	}
}

func TestRecoverNoPending(t *testing.T) {
	m := newTestManager(t, "https://example.com/feed.json", "0.9.0", Options{
		GraceWindow: 50 * time.Millisecond,
	})
	recov, err := m.RecoverOnStart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if recov.RolledBack || recov.Restart {
		t.Fatal("没有 pending 记录时不应回滚")
	}
}

func TestRecoverConfirmedHealth(t *testing.T) {
	m := newTestManager(t, "https://example.com/feed.json", "0.9.0", Options{
		GraceWindow: 50 * time.Millisecond,
	})

	rec := pendingRecord{
		OldVersion: "0.9.0",
		NewVersion: "0.9.1",
		OldExe:     m.opts.ExePath,
		NewExe:     m.newExePath("0.9.1"),
		StartedAt:  time.Now(),
		PID:        os.Getpid(),
	}
	if err := m.writePending(rec); err != nil {
		t.Fatal(err)
	}
	backup := m.oldExePath()
	if err := os.WriteFile(backup, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 新进程启动成功后确认健康，再走恢复检查：应清掉 pending、.old 与 .failed。
	if err := m.ConfirmHealthy(); err != nil {
		t.Fatal(err)
	}
	recov, err := m.RecoverOnStart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if recov.RolledBack || recov.Restart {
		t.Fatal("健康确认后不应回滚")
	}
	if _, err := os.Stat(m.pendingPath()); !os.IsNotExist(err) {
		t.Fatal("pending.json 应被清理")
	}
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatal("exe.old 应被清理")
	}
	if _, err := os.Stat(m.failedExePath()); !os.IsNotExist(err) {
		t.Fatal("exe.failed 应被清理")
	}
}

func TestRecoverWithinGrace(t *testing.T) {
	m := newTestManager(t, "https://example.com/feed.json", "0.9.0", Options{
		GraceWindow: time.Hour,
	})
	rec := pendingRecord{
		OldVersion: "0.9.0",
		NewVersion: "0.9.1",
		OldExe:     m.opts.ExePath,
		NewExe:     m.newExePath("0.9.1"),
		StartedAt:  time.Now(),
		PID:        os.Getpid(),
	}
	if err := m.writePending(rec); err != nil {
		t.Fatal(err)
	}
	recov, err := m.RecoverOnStart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if recov.RolledBack || recov.Restart {
		t.Fatal("宽限窗口内不应回滚")
	}
	if _, err := os.Stat(m.pendingPath()); err != nil {
		t.Fatal("宽限窗口内 pending 应保留")
	}
}

// TestRecoverRollbackWhileExeRunning 用当前测试进程自身的可执行文件做回滚：
// 该文件正处于运行状态，验证两次纯改名方案在真机上可行，并返回 Restart 结论。
func TestRecoverRollbackWhileExeRunning(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	m, err := NewManager(Options{
		InstanceRoot:   root,
		ExePath:        exe,
		CurrentVersion: "0.9.0",
		GraceWindow:    50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	backup := exe + ".old"
	failed := exe + ".failed"
	oldContent := []byte("old-binary-v0.9.0")
	if err := os.WriteFile(backup, oldContent, 0o755); err != nil {
		t.Fatal(err)
	}

	rec := pendingRecord{
		OldVersion: "0.9.0",
		NewVersion: "0.9.1",
		OldExe:     exe,
		NewExe:     m.newExePath("0.9.1"),
		StartedAt:  time.Now().Add(-time.Hour),
		PID:        os.Getpid(),
	}
	if err := m.writePending(rec); err != nil {
		t.Fatal(err)
	}

	// 收尾：把 exe 路径上的合成备份清掉，再把仍在运行的映像 .failed 挪回 exe。
	t.Cleanup(func() {
		_ = os.Remove(exe)
		_ = renameWithRetry(failed, exe)
		_ = os.Remove(backup)
	})

	recov, err := m.RecoverOnStart(context.Background())
	if err != nil {
		t.Fatalf("回滚不应报错: %v", err)
	}
	if !recov.RolledBack {
		t.Fatal("超时未确认应回滚")
	}
	if !recov.Restart {
		t.Fatal("回滚后应标记 Restart=true，由调用方拉起恢复后的 exe")
	}
	if recov.OldVersion != "0.9.0" {
		t.Fatalf("OldVersion=%s，期望 0.9.0", recov.OldVersion)
	}
	if !strings.Contains(recov.Reason, "更新后未成功启动") {
		t.Fatalf("Reason=%s", recov.Reason)
	}

	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("读取回滚后的 exe 失败: %v", err)
	}
	if !bytes.Equal(got, oldContent) {
		t.Fatal("exe 内容应等于 .old 备份内容")
	}
	if _, err := os.Stat(failed); err != nil {
		t.Fatal("第一步改名产生的 .failed 应存在")
	}
	if _, err := os.Stat(m.pendingPath()); !os.IsNotExist(err) {
		t.Fatal("回滚后 pending.json 应被清理")
	}
}

// TestReplaceExecutableRenamesRunningImage 是给文档用的实测证据：对当前进程自身
// 的 exe 做一次改名再改回，证明「运行中映像可以纯改名」这一前提成立。
func TestReplaceExecutableRenamesRunningImage(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	renamed := exe + ".renamed"
	if err := os.Rename(exe, renamed); err != nil {
		t.Fatalf("改名运行中 exe 失败: %v", err)
	}
	if err := os.Rename(renamed, exe); err != nil {
		t.Fatalf("改回 exe 失败: %v", err)
	}
}

func TestApply(t *testing.T) {
	payload := []byte("apply-swapped-binary")
	sum := sha256.Sum256(payload)
	sha := hex.EncodeToString(sum[:])

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	payloadSrv := payloadServer(t, payload)
	defer payloadSrv.Close()

	rel := Release{
		Version: "0.9.1",
		Assets: map[string]Asset{
			PlatformID(): testAsset(payloadSrv.URL, sha, int64(len(payload)),
				signForAsset(priv, "0.9.1", sha, int64(len(payload)))),
		},
	}
	srv := feedTLSServer(t, testFeed("stable", []Release{rel}))
	defer srv.Close()

	m := newTestManager(t, srv.URL, "0.9.0", Options{
		AllowInsecure: true,
		PubKeyHex:     hex.EncodeToString(pub),
	})
	if _, err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Download(context.Background(), "0.9.1"); err != nil {
		t.Fatal(err)
	}
	waitDownload(t, m, 5*time.Second)

	if err := m.Apply(context.Background(), "0.9.1"); err != nil {
		t.Fatalf("Apply 应成功: %v", err)
	}

	got, err := os.ReadFile(m.opts.ExePath)
	if err != nil {
		t.Fatalf("读取替换后的 exe 失败: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("exe 应已替换为新版本内容")
	}
	if _, err := os.Stat(m.pendingPath()); err != nil {
		t.Fatal("pending.json 应保留，等待新进程健康确认")
	}
	// 成功路径只做文件替换，不应生成 helper 或拉起任何子进程。
	updater := filepath.Join(m.updateDir(), "updater.exe")
	if _, err := os.Stat(updater); !os.IsNotExist(err) {
		t.Fatal("成功路径不应生成 helper 副本")
	}
}

func TestApplyFailureClearsPending(t *testing.T) {
	payload := []byte("failed-binary")
	sum := sha256.Sum256(payload)
	sha := hex.EncodeToString(sum[:])

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	rel := Release{
		Version: "0.9.1",
		Assets: map[string]Asset{
			PlatformID(): testAsset("https://example.com/x", sha, int64(len(payload)),
				signForAsset(priv, "0.9.1", sha, int64(len(payload)))),
		},
	}
	asset := rel.Assets[PlatformID()]

	root := t.TempDir()
	// ExePath 指向不存在的文件：第一步改名必然失败，走到 helper 兜底。
	exePath := filepath.Join(root, "missing", "unionstudio.exe")
	m, err := NewManager(Options{
		InstanceRoot:   root,
		ExePath:        exePath,
		CurrentVersion: "0.9.0",
		PubKeyHex:      hex.EncodeToString(pub),
	})
	if err != nil {
		t.Fatal(err)
	}
	// 不经过网络检查，直接把检查结果填进状态，专门验证替换失败的清理路径。
	m.mu.Lock()
	m.state = State{
		Current: "0.9.0",
		Latest:  "0.9.1",
		Release: &rel,
		Asset:   &asset,
	}
	m.mu.Unlock()

	// 手工把安装包落到暂存路径，让 Verify 通过；不经过下载队列。
	newExe := m.newExePath("0.9.1")
	if err := os.MkdirAll(filepath.Dir(newExe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newExe, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	// 用假实现替换 helper 启动点，记录是否被调用，但不真的起子进程。
	called := false
	origStarter := helperStarter
	defer func() { helperStarter = origStarter }()
	helperStarter = func(m *Manager, oldExe, newExe string) error {
		called = true
		return fmt.Errorf("helper disabled in test")
	}

	err = m.Apply(context.Background(), "0.9.1")
	if err == nil {
		t.Fatal("替换应失败并返回错误")
	}
	if !called {
		t.Fatal("直接改名失败后应走到 helper 兜底")
	}
	if _, err := os.Stat(m.pendingPath()); !os.IsNotExist(err) {
		t.Fatal("替换失败后 pending.json 应被清理，避免误回滚")
	}
}

func TestVersionCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.9.1", "0.9.0", 1},
		{"0.9.0", "0.9.1", -1},
		{"0.9.0", "0.9.0", 0},
		{"1.0.0", "0.9.9", 1},
		{"0.9", "0.9.0", 0},
		{"0.9.0.1", "0.9.0", 0}, // 段数过多，下方非法用例单独覆盖
	}
	// 最后一条按非法输入处理，这里单独跑比较用例。
	for _, c := range cases[:len(cases)-1] {
		va, err := ParseVersion(c.a)
		if err != nil {
			t.Fatalf("ParseVersion(%q) 不应报错: %v", c.a, err)
		}
		vb, err := ParseVersion(c.b)
		if err != nil {
			t.Fatalf("ParseVersion(%q) 不应报错: %v", c.b, err)
		}
		if got := Compare(va, vb); got != c.want {
			t.Errorf("Compare(%s,%s)=%d，期望 %d", c.a, c.b, got, c.want)
		}
	}

	invalid := []string{"", "dev", "0.a.1", ".9.0", "0..1", "-1.0.0", "1.2.3.4"}
	for _, s := range invalid {
		if _, err := ParseVersion(s); err == nil {
			t.Errorf("ParseVersion(%q) 应返回错误", s)
		}
	}
}
