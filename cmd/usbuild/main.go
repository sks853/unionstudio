// usbuild 是内核自带的插件构建命令：把一个插件单元编译成可直接装进平台的产物。
//
//	usbuild -dir plugins\router -out dist\plugins\router
//	usbuild -dir plugins\router -out dist -zip
//
// 它存在的理由只有一个：插件仓库（UnionStudioPlugin）本身不可编译，
// 每个插件都必须借助内核编译。组装工程、设计器、CI 都走同一条命令，
// 编译参数与打包规则就不会各写一份。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/buildx"
)

// 由构建脚本通过 -ldflags 注入，与内核主程序同一套变量名；源码里保持可运行的占位值。
var (
	version = "dev"
	commit  = "none"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "usbuild: "+err.Error())
		os.Exit(1)
	}
}

func run() error {
	var (
		dir     = flag.String("dir", ".", "插件单元目录（含 plugin.json 与入口源码）")
		out     = flag.String("out", "", "产物目录；留空写到 <dir>/dist")
		goBin   = flag.String("go", "", "go 可执行文件；留空用 PATH 里的 go")
		mkZip   = flag.Bool("zip", false, "同时打一个平台能直接安装的 zip")
		showVer = flag.Bool("version", false, "打印版本并退出")
	)
	flag.Parse()

	if *showVer {
		fmt.Printf("usbuild %s\ncommit: %s\n", version, commit)
		return nil
	}

	unitDir, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	mf, err := loadManifest(unitDir)
	if err != nil {
		return err
	}
	if mf.Entry != "" {
		res := (&buildx.Runner{GoBin: *goBin, Version: mf.Version}).BuildPlugin(context.Background(), unitDir, mf)
		if !res.OK {
			return fmt.Errorf("编译失败（%d ms）:\n%s", res.MS, res.Output)
		}
		fmt.Printf("已编译 %s → %s（%d ms）\n", mf.ID, mf.Entry, res.MS)
	}

	dest := *out
	if dest == "" {
		dest = filepath.Join(unitDir, "dist")
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	if err := buildx.Stage(unitDir, mf, dest); err != nil {
		return fmt.Errorf("暂存产物失败: %w", err)
	}
	fmt.Printf("产物目录：%s\n", dest)

	if *mkZip {
		zipPath := filepath.Join(dest, fmt.Sprintf("unionstudio-%s-%s.zip", mf.ID, mf.Version))
		if _, _, err := buildx.Package(buildx.PackageOptions{
			UnitDir: unitDir, ID: mf.ID, Entry: mf.Entry, OutPath: zipPath,
		}); err != nil {
			return err
		}
		fmt.Printf("插件包：%s\n", zipPath)
	}
	return nil
}

// loadManifest 只做解析与归一化，不校验 entry 是否存在：构建前的插件目录里
// 本来就没有可执行文件，那正是这条命令要生成的东西。
func loadManifest(dir string) (*plugin.Manifest, error) {
	raw, err := os.ReadFile(filepath.Join(dir, plugin.ManifestFile))
	if err != nil {
		return nil, err
	}
	mf, err := plugin.ParseManifest(raw)
	if err != nil {
		return nil, fmt.Errorf("清单不合法: %w", err)
	}
	return mf, nil
}
