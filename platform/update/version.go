package update

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Version 是一个可比较的语义版本号，只保留 major/minor/patch 三段，
// 缺段按 0 处理；不解析预发布、构建元信息等后缀。
type Version struct {
	Major int
	Minor int
	Patch int
}

// ParseVersion 解析形如 "0.9.1" 的版本号，支持一段到三段，缺段按 0。
// 非法输入（空串、非数字段、段数超过三段）返回错误，不会静默当成 0.0.0。
func ParseVersion(s string) (Version, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return Version{}, errors.New("版本号不能为空")
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) > 3 {
		return Version{}, fmt.Errorf("版本号段数过多: %s", trimmed)
	}
	nums := [3]int{}
	for i, p := range parts {
		if p == "" {
			return Version{}, fmt.Errorf("版本号含空段: %s", trimmed)
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return Version{}, fmt.Errorf("版本号非法: %s", trimmed)
		}
		nums[i] = n
	}
	return Version{Major: nums[0], Minor: nums[1], Patch: nums[2]}, nil
}

// Compare 比较两个版本：a<b 返回 -1，相等返回 0，a>b 返回 1。
func Compare(a, b Version) int {
	switch {
	case a.Major != b.Major:
		return intCmp(a.Major, b.Major)
	case a.Minor != b.Minor:
		return intCmp(a.Minor, b.Minor)
	case a.Patch != b.Patch:
		return intCmp(a.Patch, b.Patch)
	}
	return 0
}

// intCmp 返回 -1/0/1 的整数比较结果。
func intCmp(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
