// Package buildx 负责把插件单元变成可安装的插件包：编译、打包、装进平台。
//
// 它是内核的公开能力，不属于任何一个产品：UnionStudioDesigner 的界面、
// cmd/usbuild 命令行、组合工程的组装流程都调这一份实现，规则只在这里写一次。
//
// 编译走本机的 go 工具链（GOWORK=off，避免被外面的 go.work 干扰）；
// 打包只收运行期需要的东西（清单、入口、页面、静态资源），源码不进包；
// 安装复用平台自己的管理接口，所以校验、解压、探测这些规则不需要在这里重写。
package buildx

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"unionstudio/platform/plugin"
)

// Result 是一次编译的结果。
type Result struct {
	OK     bool   `json:"ok"`
	Output string `json:"output"`
	MS     int64  `json:"ms"`
	Exe    string `json:"exe,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Runner 用本机 go 工具链构建单元。
type Runner struct {
	GoBin string
	// Version 非空时注入 main.version，插件的 describe 与页面就能报出真实版本；
	// 空值只做 -s -w 瘦身。
	Version string
}

// EntryFile 是构建时注入的进程入口文件名。它只以 overlay 形式参加编译，
// 不落工程目录：插件没有自己的 main，入口由构建器维护。
const EntryFile = "usentry_gen.go"

// entryHeader 是注入入口的头部说明。
const entryHeader = `// 由 UnionStudio 构建器注入，每次构建都会重写：不要手改，也不要另写 main。
// 入口只做一件事：把插件挂到运行时上，握手、心跳、生命周期调度都在 SDK 里。
package main

import "unionstudio/platform/plugin/sdk"

func main() {
	sdk.Run%s(&impl{})
}
`

// EntrySource 返回某个形态的入口源码：一次性插件用 Run，常驻插件用 RunService。
func EntrySource(kind string) string {
	call := ""
	if kind == plugin.KindService {
		call = "Service"
	}
	return fmt.Sprintf(entryHeader, call)
}

// Build 在单元目录里编译 entry。产出直接落在单元目录下（与清单 entry 对齐）。
func (r *Runner) Build(ctx context.Context, unitDir, entry string) Result {
	return r.build(ctx, unitDir, entry, "")
}

// BuildPlugin 按清单编译：入口源码由构建器注入，工程里不需要、也不该有 main.
func (r *Runner) BuildPlugin(ctx context.Context, unitDir string, mf *plugin.Manifest) Result {
	if mf == nil {
		return Result{Error: "缺少 plugin.json"}
	}
	return r.build(ctx, unitDir, mf.Entry, mf.Kind)
}

// build 的 kind 非空时走 overlay 注入：入口只存在于临时文件里，编译完即删，
// 工程目录不会多出一个 main.go，作者也就没机会去改它。
func (r *Runner) build(ctx context.Context, unitDir, entry, kind string) Result {
	start := time.Now()
	goBin := r.GoBin
	if goBin == "" {
		goBin = "go"
	}
	if entry == "" {
		return Result{Error: "plugin.json 没有声明 entry，纯页面插件不需要构建"}
	}
	cctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	ldflags := "-s -w"
	if v := strings.TrimSpace(r.Version); v != "" {
		ldflags += " -X main.version=" + v
	}
	args := []string{"build", "-trimpath", "-buildvcs=false", "-ldflags", ldflags, "-o", entry}
	// 入口有两条来源：构建器注入（工程里不写 main），或工程自带的 main（老插件
	// 自己握手、自己起服务）。工程里已经有 main 时再注入一份，编译会直接报
	// main redeclared 与 undefined: impl，所以先看清再决定注不注入。
	if kind != "" && !hasOwnMain(unitDir) {
		overlay, cleanup, err := writeOverlay(unitDir, EntrySource(kind))
		if err != nil {
			return Result{Error: "注入入口失败: " + err.Error()}
		}
		defer cleanup()
		args = append(args, "-overlay", overlay)
	}
	args = append(args, ".")
	cmd := exec.CommandContext(cctx, goBin, args...)
	cmd.Dir = unitDir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := buf.String()
	if len(out) > 64000 {
		out = out[:32000] + "\n…\n" + out[len(out)-32000:]
	}
	res := Result{OK: err == nil, Output: out, MS: time.Since(start).Milliseconds()}
	if err != nil {
		res.Error = friendlyBuildError(err, out, entry)
		if cctx.Err() == context.DeadlineExceeded {
			res.Error = "构建超时（180 秒）"
		}
		return res
	}
	res.Exe = filepath.Join(unitDir, entry)
	return res
}

// hasOwnMain 报告单元目录里是否已经有 package main 的 func main。
//
// 老插件把入口写在工程里：自己读端口环境变量、自己握手、自己起服务；
// 新插件不写入口，交给构建器按 kind 注入。两种形态都要能编，判断依据只看
// 源码里有没有 main，不看清单——清单上看不出这件事。
func hasOwnMain(unitDir string) bool {
	ents, err := os.ReadDir(unitDir)
	if err != nil {
		return false
	}
	fset := token.NewFileSet()
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(unitDir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil || f.Name == nil || f.Name.Name != "main" {
			continue
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == "main" {
				return true
			}
		}
	}
	return false
}

// writeOverlay 把入口源码写成 go build 的 overlay：虚拟路径就是工程里的
// EntryFile，真实内容放在工程 .designer 下的临时文件，编译一结束立刻删掉。
// 这样入口全程不进入源码树，工程目录里不会多出一个能被改的 main。
func writeOverlay(unitDir, src string) (string, func(), error) {
	noop := func() {}
	dir := filepath.Join(unitDir, ".designer", "build")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", noop, err
	}
	srcFile, err := os.CreateTemp(dir, "entry-*.go")
	if err != nil {
		return "", noop, err
	}
	srcPath := srcFile.Name()
	if _, err := srcFile.WriteString(src); err != nil {
		_ = srcFile.Close()
		_ = os.Remove(srcPath)
		return "", noop, err
	}
	if err := srcFile.Close(); err != nil {
		_ = os.Remove(srcPath)
		return "", noop, err
	}
	raw, err := json.Marshal(map[string]any{"Replace": map[string]string{
		filepath.Join(unitDir, EntryFile): srcPath,
	}})
	if err != nil {
		_ = os.Remove(srcPath)
		return "", noop, err
	}
	cfgFile, err := os.CreateTemp(dir, "overlay-*.json")
	if err != nil {
		_ = os.Remove(srcPath)
		return "", noop, err
	}
	cfgPath := cfgFile.Name()
	if _, err := cfgFile.Write(raw); err != nil {
		_ = cfgFile.Close()
		_ = os.Remove(cfgPath)
		_ = os.Remove(srcPath)
		return "", noop, err
	}
	if err := cfgFile.Close(); err != nil {
		_ = os.Remove(cfgPath)
		_ = os.Remove(srcPath)
		return "", noop, err
	}
	return cfgPath, func() {
		_ = os.Remove(cfgPath)
		_ = os.Remove(srcPath)
		_ = os.Remove(dir)               // 只在自己空掉时才成功，非空就留着
		_ = os.Remove(filepath.Dir(dir)) // .designer 空了也别留在工程里
	}, nil
}

// friendlyBuildError 把工具链的原始报错换成能直接行动的话。
//
// 最常见的一种是「入口程序还在跑，写不进去」：Windows 报的是
// CreateFile … being used by another process，用户看到只会一头雾水。
// 只翻译这一类，其余原样保留——编不过的原因必须让作者看到原文。
func friendlyBuildError(err error, output, entry string) string {
	low := strings.ToLower(output)
	for _, key := range []string{
		"being used by another process",
		"另一个程序正在使用此文件",
		"the process cannot access the file",
	} {
		if strings.Contains(low, key) || strings.Contains(output, key) {
			return "入口程序 " + entry + " 正在运行，写不进去：先在「运行」里停止，再构建"
		}
	}
	return err.Error()
}

// PackageOptions 是一次打包的输入。
type PackageOptions struct {
	UnitDir string
	ID      string
	Entry   string
	OutPath string // 目标包；为空时写到 <unitDir>/.designer/<id>.usp
}

// assets 是运行期需要一并带上的目录：页面与静态资源常放在这些名字下。
var assets = []string{"assets", "static", "web", "public", "templates", "pages"}

// Package 打一个平台能直接装的包（zip 容器，扩展名 .usp）。包内是扁平结构：plugin.json 必须在最浅层。
func Package(o PackageOptions) (string, int64, error) {
	if o.ID == "" {
		return "", 0, fmt.Errorf("缺少插件 id")
	}
	out := o.OutPath
	if out == "" {
		out = filepath.Join(o.UnitDir, ".designer", o.ID+".usp")
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return "", 0, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, path string) error {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write(raw)
		return err
	}
	if err := add("plugin.json", filepath.Join(o.UnitDir, "plugin.json")); err != nil {
		return "", 0, err
	}
	if o.Entry != "" {
		if err := add(o.Entry, filepath.Join(o.UnitDir, filepath.FromSlash(o.Entry))); err != nil {
			return "", 0, fmt.Errorf("打包失败（entry 不存在或读不了）: %w", err)
		}
	}
	for _, name := range []string{"page.html", "README.md", "LICENSE"} {
		p := filepath.Join(o.UnitDir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			if err := add(name, p); err != nil {
				return "", 0, err
			}
		}
	}
	for _, dir := range assets {
		root := filepath.Join(o.UnitDir, dir)
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			continue
		}
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(o.UnitDir, path)
			if err != nil {
				return nil
			}
			if st, err := d.Info(); err == nil && st.Size() > 64<<20 {
				return nil
			}
			return add(filepath.ToSlash(rel), path)
		})
		if err != nil {
			return "", 0, err
		}
	}
	if err := zw.Close(); err != nil {
		return "", 0, err
	}
	if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
		return "", 0, err
	}
	return out, int64(buf.Len()), nil
}

// Stage 把运行期需要的文件复制进目标目录（平铺结构）：清单、入口、页面与
// 静态资源。源码与文档不进目录，安装时也就不必再筛一遍。
func Stage(unitDir string, mf *plugin.Manifest, destDir string) error {
	if mf == nil || mf.ID == "" {
		return fmt.Errorf("缺少 plugin.json")
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	copyOne := func(rel string) error {
		src := filepath.Join(unitDir, filepath.FromSlash(rel))
		st, err := os.Stat(src)
		if err != nil || st.IsDir() {
			return err
		}
		return copyFile(src, filepath.Join(destDir, filepath.FromSlash(rel)))
	}
	if err := copyOne(plugin.ManifestFile); err != nil {
		return err
	}
	if mf.Entry != "" {
		if err := copyOne(mf.Entry); err != nil {
			return fmt.Errorf("入口文件不可复制: %w", err)
		}
	}
	for _, name := range []string{"page.html", "README.md", "LICENSE"} {
		if err := copyOne(name); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	for _, dir := range assets {
		root := filepath.Join(unitDir, dir)
		st, err := os.Stat(root)
		if err != nil || !st.IsDir() {
			continue
		}
		err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(unitDir, path)
			if err != nil {
				return nil
			}
			return copyFile(path, filepath.Join(destDir, rel))
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// copyFile 复制一个文件，保留权限位。
func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, st.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// Client 是平台管理接口的最小客户端：只用到安装与常驻控制两组。
type Client struct {
	Base string
	HTTP *http.Client
}

// NewClient 用本实例的控制台地址构造客户端。
func NewClient(adminAddr string) *Client {
	base := strings.TrimSpace(adminAddr)
	if base == "" {
		base = "127.0.0.1:8081"
	}
	if !strings.HasPrefix(base, "http") {
		base = "http://" + base
	}
	return &Client{Base: strings.TrimRight(base, "/"), HTTP: &http.Client{Timeout: 120 * time.Second}}
}

// Install 把 zip 交给平台的安装接口。返回平台解析出的插件信息。
func (c *Client) Install(ctx context.Context, zipPath string) (map[string]any, error) {
	f, err := os.Open(zipPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filepath.Base(zipPath))
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+"/api/plugins/install", &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return c.do(req)
}

// Service 控制一个常驻插件的启停。
func (c *Client) Service(ctx context.Context, id, action string) (map[string]any, error) {
	payload, _ := json.Marshal(map[string]string{"action": action})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.Base+"/api/plugins/"+urlPath(id)+"/service", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req)
}

// Toggle 启用或停用插件。
func (c *Client) Toggle(ctx context.Context, id string, enabled bool) (map[string]any, error) {
	payload, _ := json.Marshal(map[string]bool{"enabled": enabled})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.Base+"/api/plugins/"+urlPath(id)+"/toggle", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req)
}

// Plugin 查一个插件的当前状态。
func (c *Client) Plugin(ctx context.Context, id string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/api/plugins", nil)
	if err != nil {
		return nil, err
	}
	all, err := c.do(req)
	if err != nil {
		return nil, err
	}
	items, _ := all["items"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		if fmt.Sprint(m["id"]) == id {
			return m, nil
		}
	}
	return nil, fmt.Errorf("插件池里没有 %s", id)
}

func (c *Client) do(req *http.Request) (map[string]any, error) {
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上控制台 %s: %w", c.Base, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("接口返回的不是 JSON（HTTP %d）", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		if e, ok := out["error"].(map[string]any); ok {
			return out, fmt.Errorf("%v: %v", e["code"], e["message"])
		}
		return out, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return out, nil
}

func urlPath(id string) string {
	r := strings.NewReplacer("/", "", "\\", "", "?", "", "#", "", " ", "")
	return r.Replace(id)
}
