# =====================================================================
# ammusic-go standard build script (source + build always on hc4)
#   usage: powershell -ExecutionPolicy Bypass -File <repo>\build.ps1
#   output: dist\ammusic.exe  (+ dist\VERSION.txt)
# =====================================================================
param([string]$SigningKey)

$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
Set-Location $root

$env:PATH        = 'C:\toolchain\go\bin;' + $env:PATH
if (-not $env:GOPROXY) { $env:GOPROXY = 'https://goproxy.cn,direct' }
$env:CGO_ENABLED = '0'
$env:GOOS        = 'windows'
$env:GOARCH      = 'amd64'

$stamp = Get-Date -Format 'yyyyMMdd-HHmm'
$short = ''
if (Test-Path (Join-Path $root '.git')) {
    $short = (git rev-parse --short HEAD 2>$null)
}
$version = if ($short) { "$stamp-$short" } else { $stamp }

Write-Host "== go vet ==" -ForegroundColor Cyan
go vet ./...
if ($LASTEXITCODE -ne 0) { throw 'go vet failed' }

Write-Host "== go test ==" -ForegroundColor Cyan
go test ./... 2>&1 | Select-Object -Last 15
if ($LASTEXITCODE -ne 0) { throw 'go test failed' }

Write-Host "== build $version ==" -ForegroundColor Cyan
New-Item -ItemType Directory -Force -Path (Join-Path $root 'dist') | Out-Null
$out = Join-Path $root 'dist\ammusic.exe'
go build -trimpath -ldflags "-s -w -X main.version=$version" -o $out ./cmd/ammusic
if ($LASTEXITCODE -ne 0) { throw 'go build failed' }

$f = Get-Item $out
Set-Content -Path (Join-Path $root 'dist\VERSION.txt') -Value $version -Encoding ASCII
if ($SigningKey) {
    go run ./cmd/amrelease sign -key $SigningKey -version $version -exe $out -out (Join-Path $root 'dist\releases')
    if ($LASTEXITCODE -ne 0) { throw 'release signing failed' }
}
Write-Host ("== ok: {0}  {1:N1} MB  version={2} ==" -f $f.FullName, ($f.Length / 1MB), $version) -ForegroundColor Green