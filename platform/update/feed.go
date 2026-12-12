package update

import (
	"fmt"
	"runtime"
	"strings"
)

// Feed 是平台自身更新清单的外层结构，由更新源以 JSON 发布。
type Feed struct {
	Schema   int       `json:"schema"`
	Channel  string    `json:"channel"`
	Releases []Release `json:"releases"`
}

// Release 是一条可安装的发布条目；Assets 按平台标识（如 windows-amd64）索引。
type Release struct {
	Version     string           `json:"version"`
	Date        string           `json:"date"`
	Notes       string           `json:"notes"`
	MinPlatform string           `json:"min_platform,omitempty"`
	Assets      map[string]Asset `json:"assets"`
}

// Asset 是某个平台对应的安装包。Sig 为 base64 标准编码的 Ed25519 签名。
type Asset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256,omitempty"`
	Sig    string `json:"sig,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

// PlatformID 返回当前运行平台的标识，形如 windows-amd64。
func PlatformID() string {
	return runtime.GOOS + "-" + runtime.GOARCH
}

// pickRelease 在清单里挑出匹配当前平台、版本号最高的那条发布。
// 没有任何匹配平台的条目时返回可读错误。
func (f *Feed) pickRelease(platform string) (*Release, error) {
	var best *Release
	bestVer := Version{}
	for i := range f.Releases {
		rel := &f.Releases[i]
		if _, ok := rel.Assets[platform]; !ok {
			continue
		}
		v, err := ParseVersion(rel.Version)
		if err != nil {
			// 清单里版本号写坏的条目跳过，不影响其它条目。
			continue
		}
		if best == nil || Compare(v, bestVer) > 0 {
			best = rel
			bestVer = v
		}
	}
	if best == nil {
		return nil, fmt.Errorf("更新源里没有 %s 的包", platform)
	}
	return best, nil
}

// evaluate 对照当前版本判断一条发布能不能装：返回是否可装、是否降级、拒绝原因。
func (r *Release) evaluate(current Version, allowDowngrade bool) (available bool, downgrade bool, reason string) {
	relVer, err := ParseVersion(r.Version)
	if err != nil {
		return false, false, "发布版本号非法: " + r.Version
	}

	if r.MinPlatform != "" {
		minVer, err := ParseVersion(r.MinPlatform)
		if err != nil {
			return false, false, "min_platform 版本号非法: " + r.MinPlatform
		}
		if Compare(current, minVer) < 0 {
			return false, false, "需要平台 >= " + r.MinPlatform
		}
	}

	cmp := Compare(relVer, current)
	switch {
	case cmp < 0:
		if !allowDowngrade {
			return false, true, "当前版本高于更新源版本，默认拒绝降级（需显式允许）"
		}
		return true, true, ""
	case cmp == 0:
		return false, false, ""
	default:
		return true, false, ""
	}
}

// String 还原版本号文本，便于写回错误信息与日志。
func (v Version) String() string {
	return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
}

// assetFileName 生成安装包落盘文件名。
func assetFileName(version, platform string) string {
	// 平台标识本身由 GOOS/GOARCH 组成，不含路径分隔符；这里再规整一遍兜底。
	safe := strings.NewReplacer("/", "-", "\\", "-", ":", "-").Replace(platform)
	return "unionstudio-" + version + "-" + safe + ".exe.new"
}
