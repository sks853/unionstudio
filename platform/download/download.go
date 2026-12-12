package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// errRestartFromZero 表示服务端返回的 206 起始偏移与本地 .part 大小对不上，
// 不能往旧文件后追加，必须丢弃 .part 从头拉取。
var errRestartFromZero = errors.New("断点偏移不一致，从头下载")

// download 执行一次完整下载。最多两轮：第二轮专门用于偏移不一致时的从头重拉。
func (q *Queue) download(ctx context.Context, j *Job, opt Options) error {
	destAbs := filepath.Join(q.root, filepath.FromSlash(j.Dest))
	partAbs := destAbs + ".part"

	if err := os.MkdirAll(filepath.Dir(destAbs), 0o755); err != nil {
		return fmt.Errorf("写入磁盘失败：创建目录失败: %w", err)
	}

	start := partSize(partAbs)
	j.Done = start

	var err error
	for round := 0; round < 2; round++ {
		err = q.attempt(ctx, j, opt, destAbs, partAbs, start)
		if !errors.Is(err, errRestartFromZero) {
			return err
		}
		// 偏移对不上：丢弃旧 .part，清零进度后第二轮从头拉取。
		start = 0
		j.Done = 0
	}
	return err
}

// attempt 执行一轮下载：按服务端响应决定续传还是从头写，边下边算哈希，结束后校验落盘。
func (q *Queue) attempt(ctx context.Context, j *Job, opt Options, destAbs, partAbs string, start int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, j.URL, nil)
	if err != nil {
		return fmt.Errorf("构造请求失败: %w", err)
	}
	if start > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", start))
	}
	for k, v := range opt.Headers {
		req.Header.Set(k, v)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return classifyNetError(err)
	}
	defer resp.Body.Close()

	var f *os.File
	switch resp.StatusCode {
	case http.StatusOK:
		// 服务端忽略 Range：旧 .part 内容不可信，截断后从头写。
		f, err = os.OpenFile(partAbs, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			return fmt.Errorf("写入磁盘失败: %w", err)
		}
		start = 0
		j.Done = 0
		// 总大小优先取响应头，服务端不给时退回入队时声明的字节数；
		// 拿不到就只能按已下载字节数展示，不编一个假总数。
		j.Total = 0
		if resp.ContentLength > 0 {
			j.Total = resp.ContentLength
		} else if opt.Size > 0 {
			j.Total = opt.Size
		}
	case http.StatusPartialContent:
		total, cStart, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || cStart != start {
			// 起始偏移对不上：继续追加会把文件写坏，先删掉旧 .part 再从头请求。
			_ = os.Remove(partAbs)
			return errRestartFromZero
		}
		if total >= 0 {
			j.Total = total
		} else if opt.Size > 0 {
			j.Total = opt.Size
		}
		f, err = os.OpenFile(partAbs, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return fmt.Errorf("写入磁盘失败: %w", err)
		}
	default:
		// 4xx/5xx：把响应体前 512 字节带在错误里，方便定位是参数问题还是服务端故障。
		snippet := readSnippet(resp.Body)
		return fmt.Errorf("HTTP %d：%s", resp.StatusCode, snippet)
	}
	defer f.Close()

	h := sha256.New()
	if start > 0 {
		// 续传时旧 .part 的内容也要计入哈希，否则最终校验值只覆盖后半段。
		if err := hashFile(partAbs, h); err != nil {
			return fmt.Errorf("写入磁盘失败: %w", err)
		}
	}

	buf := make([]byte, 32<<10)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if opt.Size > 0 && j.Done+int64(n) > opt.Size {
				return fmt.Errorf("文件大小超过声明值：期望 %d 字节，实际已超过", opt.Size)
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return fmt.Errorf("写入磁盘失败: %w", werr)
			}
			h.Write(buf[:n])
			j.Done += int64(n)
			q.noteProgress(j)
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			return fmt.Errorf("读取响应失败: %w", rerr)
		}
	}

	// Windows 下占用中的文件不能 rename/删除，必须先关闭句柄再做收尾动作；
	// defer 里的二次 Close 只返回 ErrClosed，不影响结果。
	if err := f.Close(); err != nil {
		return fmt.Errorf("写入磁盘失败: %w", err)
	}

	if opt.SHA256 != "" {
		actual := hex.EncodeToString(h.Sum(nil))
		if actual != strings.ToLower(opt.SHA256) {
			// 校验不通过必须删掉 .part，否则下次续传会把坏片段拼进新文件。
			_ = os.Remove(partAbs)
			return fmt.Errorf("sha256 不一致：期望 %s，实际 %s", opt.SHA256, actual)
		}
	}
	if opt.Size > 0 && j.Done != opt.Size {
		_ = os.Remove(partAbs)
		return fmt.Errorf("文件大小不一致：期望 %d 字节，实际 %d 字节", opt.Size, j.Done)
	}

	// 同目录 rename 是原子操作：要么旧文件在，要么新文件在，不会出现半截目标文件。
	if err := os.Rename(partAbs, destAbs); err != nil {
		return fmt.Errorf("写入磁盘失败：落盘重命名: %w", err)
	}
	return nil
}

// partSize 返回临时文件大小；不存在或 stat 失败时按 0 处理。
func partSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// hashFile 把已有临时文件内容喂给哈希器，续传时用于补齐前段的哈希。
func hashFile(path string, h io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(h, f)
	return err
}

// readSnippet 读取响应体前 512 字节作为错误摘要，去掉首尾空白便于展示。
func readSnippet(r io.Reader) string {
	raw, _ := io.ReadAll(io.LimitReader(r, 512))
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "（响应体为空）"
	}
	return s
}

// parseContentRange 解析 Content-Range，形如 "bytes 0-1023/2048" 或 "bytes 0-1023/*"。
// 返回 total（-1 表示未知）、起始偏移与是否解析成功。
func parseContentRange(cr string) (total, start int64, ok bool) {
	cr = strings.TrimSpace(cr)
	if !strings.HasPrefix(cr, "bytes ") {
		return 0, 0, false
	}
	rest := strings.TrimPrefix(cr, "bytes ")
	seg := strings.Split(rest, "/")
	if len(seg) != 2 {
		return 0, 0, false
	}
	rangePart := strings.Split(seg[0], "-")
	if len(rangePart) != 2 {
		return 0, 0, false
	}
	s, err := strconv.ParseInt(rangePart[0], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	if seg[1] == "*" {
		total = -1
	} else {
		t, err := strconv.ParseInt(seg[1], 10, 64)
		if err != nil {
			return 0, 0, false
		}
		total = t
	}
	return total, s, true
}
