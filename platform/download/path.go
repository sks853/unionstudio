package download

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

// validateDest 校验落盘相对路径：必须是相对路径，不能是绝对路径、不能带盘符、
// 不能含 .. 段、不能为空。不合法时返回可读错误，避免写出根目录之外的文件。
func validateDest(p string) error {
	if strings.TrimSpace(p) == "" {
		return errors.New("dest 不能为空")
	}
	if strings.ContainsRune(p, 0) {
		return errors.New("dest 含非法字符")
	}
	if filepath.IsAbs(p) || filepath.VolumeName(p) != "" ||
		strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return errors.New("dest 不能是绝对路径或带盘符")
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return errors.New("dest 不能包含 .. 段")
		}
	}
	return nil
}

// validateURL 校验下载地址：必须是 http/https 且带主机名。
func validateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("URL 无法解析: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("URL 必须以 http:// 或 https:// 开头")
	}
	if u.Host == "" {
		return errors.New("URL 缺少主机名")
	}
	return nil
}
