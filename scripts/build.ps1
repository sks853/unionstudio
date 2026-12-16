# 读取 VERSION 并把版本、提交号、构建时间注入二进制。
# 用法: pwsh -File scripts/build.ps1 [-OutDir <目录>] [-UpdatePubKey <hex>]
#   -UpdatePubKey  更新包验签公钥（hex，32 字节）。留空则二进制没有公钥，
#                  有签名的更新包会被拒（"未配置验签公钥"），只适合本地调试。
param(
    [string]$OutDir = "bin",
    [string]$UpdatePubKey = ""
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root
try {
    $version = (Get-Content VERSION -Raw).Trim()
    $commit = "none"
    if (Test-Path .git) { $commit = (git rev-parse --short HEAD 2>$null) }
    if (-not $commit) { $commit = "none" }
    $buildTime = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")

    $ldflags = "-s -w -X main.version=$version -X main.commit=$commit -X main.buildTime=$buildTime"
    if ($UpdatePubKey) {
        $ldflags += " -X unionstudio/platform/update.updatePubKeyHex=$UpdatePubKey"
    }
    Write-Host "构建 unionstudio $version ($commit)"

    New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
    go build -trimpath -ldflags $ldflags -o "$OutDir/unionstudio.exe" ./cmd/unionstudio
    if ($LASTEXITCODE -ne 0) { throw "go build 失败" }

    $size = [math]::Round((Get-Item "$OutDir/unionstudio.exe").Length / 1MB, 2)
    Write-Host "完成: $OutDir/unionstudio.exe  ($size MB)"

    # 插件构建器与内核一同产出：插件只能借它编译，以前是手工 go build 出来的，
    # 结果散落到仓库根目录。放这里的理由与内核一致——同一个产物目录。
    go build -trimpath -ldflags "-s -w -X main.version=$version -X main.commit=$commit" -o "$OutDir/usbuild.exe" ./cmd/usbuild
    if ($LASTEXITCODE -ne 0) { throw "构建 usbuild 失败" }
    $usize = [math]::Round((Get-Item "$OutDir/usbuild.exe").Length / 1MB, 2)
    Write-Host "完成: $OutDir/usbuild.exe  ($usize MB)"
}
finally {
    Pop-Location
}
