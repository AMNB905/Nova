# =====================================================================
# ammusic-go 标准构建脚本（源码与构建一律在 hc4 上做）
#   用法:  powershell -ExecutionPolicy Bypass -File C:\后端go\ammusic-go\build.ps1
#   产物:  dist\ammusic.exe（含版本号 dist\VERSION.txt）
# 版本号规则: yyyyMMdd-HHmm-<短提交号>，无 git 时退化为 yyyyMMdd-HHmm
# =====================================================================
$ErrorActionPreference = 'Stop'
$root = 'C:\后端go\ammusic-go'
Set-Location $root

$env:PATH        = 'C:\toolchain\go\bin;' + $env:PATH
$env:GOPROXY     = 'https://goproxy.cn,direct'
$env:CGO_ENABLED = '0'

$stamp = Get-Date -Format 'yyyyMMdd-HHmm'
$short = ''
if (Test-Path "$root\.git") {
    $short = (git rev-parse --short HEAD 2>$null)
}
$version = if ($short) { "$stamp-$short" } else { $stamp }

Write-Host "== go vet ==" -ForegroundColor Cyan
go vet ./...
if ($LASTEXITCODE -ne 0) { throw 'go vet 失败' }

Write-Host "== go test ==" -ForegroundColor Cyan
go test ./... 2>&1 | Select-Object -Last 15

Write-Host "== build $version ==" -ForegroundColor Cyan
New-Item -ItemType Directory -Force -Path "$root\dist" | Out-Null
go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$root\dist\ammusic.exe" ./cmd/ammusic
if ($LASTEXITCODE -ne 0) { throw 'go build 失败' }

$f = Get-Item "$root\dist\ammusic.exe"
Set-Content -Path "$root\dist\VERSION.txt" -Value $version -Encoding ASCII
Write-Host ("== ok: {0}  {1:N1} MB  version={2} ==" -f $f.FullName, ($f.Length / 1MB), $version) -ForegroundColor Green
