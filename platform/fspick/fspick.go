// Package fspick 给控制台提供「浏览本机文件系统」的能力：
// 列盘符、列目录、按扩展名过滤，供本地路径选择器使用。
//
// 它只读不写，也不做任何缓存：每次请求都重新读目录，避免运维在资源管理器里
// 改完文件后界面还看到旧列表。远端（浏览器所在设备）的浏览不在这里——
// 浏览器拿不到用户磁盘路径，那部分只能由前端调用原生选择器完成。
//
// 本包是叶子包：只依赖标准库。
package fspick

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// 单次列目录的条目上限：目录里堆几万个文件时，界面只需要看到一部分，
// 全部序列化会把面板拖住。超限时 Truncated 为真，界面提示继续输入路径。
const DefaultLimit = 2000

// Entry 是列表里的一行。Path 是绝对路径，界面把它当成再次请求的入参。
type Entry struct {
	Name string    `json:"name"`
	Path string    `json:"path"`
	Dir  bool      `json:"dir"`
	Size int64     `json:"size,omitempty"`
	Mod  time.Time `json:"mod,omitempty"`
	Ext  string    `json:"ext,omitempty"`
}

// Listing 是一次浏览的结果。
type Listing struct {
	Path      string  `json:"path"`             // 当前目录的绝对路径；空表示盘符/根列表
	Parent    string  `json:"parent,omitempty"` // 上一级；已到根时为空
	Roots     []Entry `json:"roots,omitempty"`  // Path 为空时给盘符（Windows）或根（其它系统）
	Entries   []Entry `json:"entries"`          // 当前目录下的条目，目录在前
	Truncated bool    `json:"truncated,omitempty"`
	Mode      string  `json:"mode"` // file / dir / both，回显给界面决定能不能点「选择」
	// Home 是当前用户的主目录。界面第一次打开、又没有历史位置时直接用这里，
	// 别让用户先对着一排盘符自己挑。
	Home string `json:"home,omitempty"`
}

// Options 是浏览参数，全部来自查询串，已由调用方归一。
type Options struct {
	Mode string   // file / dir / both，空按 both
	Ext  []string // 允许的扩展名，不带点、小写；空表示不过滤
	// All 为真时把文件和目录都列出来（默认就是这样）；为假时只列目录，
	// 供"只选文件夹"的场景少读一堆无关条目。
	All      bool
	Limit    int
	ShowHide bool // 是否显示隐藏项（Windows 的点前缀/隐藏属性不做区分，只按名字首字符判断）
	// Home 覆盖"主目录"：产品（平台壳、设计器）各有自己认定的家，
	// 传空表示回落到当前用户的主目录。
	Home string
}

// List 列出一个目录。path 为空时返回根列表。
func List(path string, o Options) (Listing, error) {
	if o.Limit <= 0 {
		o.Limit = DefaultLimit
	}
	mode := strings.ToLower(strings.TrimSpace(o.Mode))
	switch mode {
	case "file", "dir", "both":
	default:
		mode = "both"
	}

	path = strings.TrimSpace(path)
	if path == "" {
		out := Listing{Roots: roots(), Mode: mode}
		if home := homeDir(o); home != "" {
			out.Home = home
		}
		return out, nil
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return Listing{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return Listing{}, err
	}
	if !info.IsDir() {
		return Listing{}, errors.New("不是目录: " + abs)
	}

	dirents, err := os.ReadDir(abs)
	if err != nil {
		return Listing{}, err
	}

	out := Listing{Path: abs, Mode: mode, Entries: make([]Entry, 0, len(dirents))}
	if parent := filepath.Dir(abs); parent != abs {
		out.Parent = parent
	}

	exts := normalizeExt(o.Ext)
	// 只选文件夹时连文件都不列，省得界面还要再过滤一遍。
	wantFiles := mode != "dir" || o.All

	for _, d := range dirents {
		name := d.Name()
		// 隐藏项默认不列：点前缀之外，Windows 还有一批"系统保留"名字
		// （$Recycle.Bin、System Volume Information 之类），它们不是给人
		// 挑东西用的，铺在树里只会把真正的目录挤下去。
		if !o.ShowHide && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "$") || sysReserved(name)) {
			continue
		}
		isDir := d.IsDir()
		if !isDir && !wantFiles {
			continue
		}
		full := filepath.Join(abs, name)
		e := Entry{Name: name, Path: full, Dir: isDir}
		if isDir {
			// 目录的扩展名没有意义，也容易让过滤逻辑误判，这里不填。
			e.Ext = ""
		} else {
			e.Ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
			if len(exts) > 0 && !exts[e.Ext] {
				continue
			}
			if fi, err := d.Info(); err == nil {
				e.Size = fi.Size()
				e.Mod = fi.ModTime()
			}
		}
		out.Entries = append(out.Entries, e)
		if len(out.Entries) >= o.Limit {
			out.Truncated = true
			break
		}
	}

	sortEntries(out.Entries)
	return out, nil
}

// sortEntries 目录在前，然后按名称做大小写无关排序：
// 与资源管理器的观感一致，也避免每次刷新顺序乱跳。
func sortEntries(list []Entry) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Dir != list[j].Dir {
			return list[i].Dir
		}
		a, b := strings.ToLower(list[i].Name), strings.ToLower(list[j].Name)
		if a != b {
			return a < b
		}
		return list[i].Name < list[j].Name
	})
}

// homeDir 定"主目录"：调用方给了就用它的，否则用当前用户主目录。
func homeDir(o Options) string {
	if h := strings.TrimSpace(o.Home); h != "" {
		if abs, err := filepath.Abs(h); err == nil {
			return abs
		}
		return h
	}
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}

// normalizeExt 把 "zip, .7z" 这种输入归一成小写无点集合。
func normalizeExt(in []string) map[string]bool {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]bool, len(in))
	for _, s := range in {
		for _, part := range strings.Split(s, ",") {
			part = strings.ToLower(strings.TrimSpace(part))
			part = strings.TrimPrefix(part, ".")
			if part != "" {
				out[part] = true
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// roots 返回可浏览的起点。Windows 只列真实存在的盘符，
// 其它系统给根目录与用户主目录两个入口。
func roots() []Entry {
	if runtime.GOOS != "windows" {
		out := []Entry{{Name: "/", Path: "/", Dir: true}}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			out = append(out, Entry{Name: home, Path: home, Dir: true})
		}
		return out
	}
	out := make([]Entry, 0, 8)
	for c := 'A'; c <= 'Z'; c++ {
		p := string(c) + ":\\"
		if _, err := os.Stat(p); err == nil {
			out = append(out, Entry{Name: string(c) + ":", Path: p, Dir: true})
		}
	}
	return out
}

// sysReserved 判断 Windows 里那批"系统自己用"的目录名。
func sysReserved(name string) bool {
	switch strings.ToLower(name) {
	case "system volume information", "config.msi", "$recycle.bin":
		return true
	}
	return false
}
