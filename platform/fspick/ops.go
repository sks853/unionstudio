// 资源管理器的写操作：新建、建目录、重命名、删除、移动。
//
// 与 List 一样，这里是叶子能力：只管路径，不感知业务。所有操作都可以带一个
// 可选的 scope（范围根），带了就只允许落在该目录之下——工程树锁在工程里，
// 选择器不传 scope 就可以浏览整台机器。
//
// 生产环境的教训写在参数里：删除只删空目录，不做递归删除。递归删除一旦被
// 前端传错路径（比如把工程根传进来），代价是不可逆的。

package fspick

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 操作名。前端只能传这几个，别的直接拒。
const (
	OpNew    = "new"    // 新建空文件
	OpMkdir  = "mkdir"  // 新建目录
	OpRename = "rename" // 重命名（同一目录内改名）
	OpDelete = "delete" // 删除（目录必须为空）
	OpMove   = "move"   // 移动到另一个目录
)

// OpRequest 是一次写操作的入参。
type OpRequest struct {
	Op    string `json:"op"`
	Path  string `json:"path"`  // 目标（rename/delete/move 是源）
	Name  string `json:"name"`  // new/mkdir/rename 的新名字
	To    string `json:"to"`    // move 的目标目录
	Scope string `json:"scope"` // 可选范围根；空表示不限制
}

// Apply 执行一次写操作，返回操作后的条目（delete 返回空条目）。
func Apply(req OpRequest) (Entry, error) {
	op := strings.ToLower(strings.TrimSpace(req.Op))
	if op == "" {
		return Entry{}, errors.New("缺少 op")
	}
	if op != OpNew && op != OpMkdir && op != OpRename && op != OpDelete && op != OpMove {
		return Entry{}, fmt.Errorf("不认识的操作: %s", op)
	}

	scope, err := scopeRoot(req.Scope)
	if err != nil {
		return Entry{}, err
	}

	switch op {
	case OpNew, OpMkdir:
		dir, err := checkDir(req.Path, scope)
		if err != nil {
			return Entry{}, err
		}
		name, err := checkName(req.Name)
		if err != nil {
			return Entry{}, err
		}
		dst := filepath.Join(dir, name)
		if err := mustWithin(scope, dst); err != nil {
			return Entry{}, err
		}
		if _, err := os.Lstat(dst); err == nil {
			return Entry{}, fmt.Errorf("已经存在同名条目: %s", name)
		}
		if op == OpMkdir {
			err = os.Mkdir(dst, 0o755)
		} else {
			var f *os.File
			f, err = os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
			if err == nil {
				_ = f.Close()
			}
		}
		if err != nil {
			return Entry{}, err
		}
		return statEntry(dst)

	case OpRename:
		src, err := checkExisting(req.Path, scope)
		if err != nil {
			return Entry{}, err
		}
		name, err := checkName(req.Name)
		if err != nil {
			return Entry{}, err
		}
		dst := filepath.Join(filepath.Dir(src), name)
		if err := mustWithin(scope, dst); err != nil {
			return Entry{}, err
		}
		if dst != src {
			if _, err := os.Lstat(dst); err == nil {
				return Entry{}, fmt.Errorf("已经存在同名条目: %s", name)
			}
		}
		if err := os.Rename(src, dst); err != nil {
			return Entry{}, err
		}
		return statEntry(dst)

	case OpDelete:
		src, err := checkExisting(req.Path, scope)
		if err != nil {
			return Entry{}, err
		}
		info, err := os.Lstat(src)
		if err != nil {
			return Entry{}, err
		}
		if info.IsDir() {
			// 只删空目录：这里刻意不用 RemoveAll。
			if err := os.Remove(src); err != nil {
				return Entry{}, fmt.Errorf("目录不是空的，先清空再删: %s", filepath.Base(src))
			}
			return Entry{}, nil
		}
		if err := os.Remove(src); err != nil {
			return Entry{}, err
		}
		return Entry{}, nil

	case OpMove:
		src, err := checkExisting(req.Path, scope)
		if err != nil {
			return Entry{}, err
		}
		dir, err := checkDir(req.To, scope)
		if err != nil {
			return Entry{}, err
		}
		dst := filepath.Join(dir, filepath.Base(src))
		if err := mustWithin(scope, dst); err != nil {
			return Entry{}, err
		}
		if dst == src {
			return statEntry(src)
		}
		if filepath.Dir(src) == dir {
			return statEntry(src) // 已经在目标目录里，视作无操作
		}
		if _, err := os.Lstat(dst); err == nil {
			return Entry{}, fmt.Errorf("目标目录里已有同名条目: %s", filepath.Base(src))
		}
		if err := os.Rename(src, dst); err != nil {
			return Entry{}, err
		}
		return statEntry(dst)
	}
	return Entry{}, errors.New("未执行任何操作")
}

// scopeRoot 归一范围根。空串表示"不限制"，返回空串。
func scopeRoot(scope string) (string, error) {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return "", nil
	}
	abs, err := filepath.Abs(scope)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("范围根不是目录: " + abs)
	}
	return abs, nil
}

// mustWithin 校验 target 落在 scope 之内。scope 为空时不做限制。
func mustWithin(scope, target string) error {
	if scope == "" {
		return nil
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(scope, abs)
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("超出允许的范围: " + abs)
	}
	return nil
}

// checkDir 校验一个"要往里放东西"的目录。
func checkDir(path, scope string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		if scope == "" {
			return "", errors.New("缺少目录")
		}
		return scope, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if err := mustWithin(scope, abs); err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("不是目录: " + abs)
	}
	return abs, nil
}

// checkExisting 校验一个已存在的条目。
func checkExisting(path, scope string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("缺少路径")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if err := mustWithin(scope, abs); err != nil {
		return "", err
	}
	if _, err := os.Lstat(abs); err != nil {
		return "", err
	}
	if scope != "" && abs == scope {
		return "", errors.New("不能对范围根本身做这个操作")
	}
	return abs, nil
}

// checkName 校验新名字：单个名字，不许带路径分隔符，不许 . / ..
func checkName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("名字不能为空")
	}
	if name == "." || name == ".." {
		return "", errors.New("名字不能是 . 或 ..")
	}
	if strings.ContainsAny(name, `/\`) {
		return "", errors.New("名字里不能带路径分隔符")
	}
	if strings.ContainsRune(name, 0) {
		return "", errors.New("名字里有非法字符")
	}
	return name, nil
}

// CheckFile 校验一个"由服务端自己读"的文件：必须存在、是普通文件、
// 扩展名在允许清单里（不含点时忽略扩展名检查）。
// 用途是安装插件这类"选路径而不是上传内容"的入口：路径是用户从资源管理器里
// 挑的，但仍然要在服务端再核一次，不能只信前端。
func CheckFile(path string, exts ...string) error {
	abs, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return err
	}
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("找不到这个文件: %s", abs)
		}
		return fmt.Errorf("读取文件信息失败: %s", abs)
	}
	if info.IsDir() {
		return errors.New("这是一个目录，不是文件: " + abs)
	}
	if len(exts) == 0 {
		return nil
	}
	got := strings.ToLower(strings.TrimPrefix(filepath.Ext(abs), "."))
	for _, e := range exts {
		if strings.EqualFold(strings.TrimPrefix(e, "."), got) {
			return nil
		}
	}
	return fmt.Errorf("只接受 %s 文件: %s", strings.Join(exts, " / "), filepath.Base(abs))
}

// statEntry 把落盘后的条目转成列表用的结构。
func statEntry(path string) (Entry, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Entry{}, err
	}
	e := Entry{Name: filepath.Base(path), Path: path, Dir: info.IsDir(), Mod: info.ModTime()}
	if !info.IsDir() {
		e.Size = info.Size()
	}
	return e, nil
}