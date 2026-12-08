# =====================================================================
# Nova 公开运维接口客户端（token HMAC 签名 + curl 风格）
# 用法示例见脚本末尾注释。任何联网的 Windows/PowerShell 机器都能用。
# 依赖：仅 PowerShell 5.1+，无需额外工具。
# =====================================================================
param(
    [Parameter(Mandatory = $true)][string]$BaseUrl,   # 如 https://ops.xiaorou.top
    [Parameter(Mandatory = $true)][string]$Token,     # 与 config.json management.token 一致
    [string]$Method = 'GET',
    [string]$Path = '/v1/status',
    [string]$Body = '',         # 非 upload 请求的 JSON body
    [string]$File = '',         # upload 文件（POST /v1/release 传 exe，/v1/app-release 传 apk）
    [string]$Version = '',      # X-Version（发包时指定版本号）
    [string]$Code = '',         # X-Code（app-release 发安装包时的版本 code）
    [string]$Notes = '',        # X-Notes（app-release 更新日志，自动 base64）
    [string]$IdemKey = ''       # Idempotency-Key（deploy/rollback/restart 必填）
)

$ErrorActionPreference = 'Stop'

function Sha256Hex([byte[]]$bytes) {
    $sha = [System.Security.Cryptography.SHA256]::Create()
    $hash = $sha.ComputeHash($bytes)
    return -join ($hash | ForEach-Object { $_.ToString('x2') })
}

function HmacSha256Hex([string]$key, [string]$data) {
    $hmac = [System.Security.Cryptography.HMACSHA256]::new([System.Text.Encoding]::UTF8.GetBytes($key))
    $hash = $hmac.ComputeHash([System.Text.Encoding]::UTF8.GetBytes($data))
    return -join ($hash | ForEach-Object { $_.ToString('x2') })
}

$ts = [string][DateTimeOffset]::UtcNow.ToUnixTimeSeconds()
$nonce = -join ((48..57) + (97..122) | Get-Random -Count 16 | ForEach-Object { [char]$_ })

$headers = @{
    'X-Ops-Timestamp' = $ts
    'X-Ops-Nonce'     = $nonce
}

$bodyHash = ''
if ($File) {
    # upload：body 流式传输，签名用 X-Ops-Content-SHA256
    if (-not (Test-Path -LiteralPath $File)) { throw "file not found: $File" }
    $bodyHash = Sha256Hex([System.IO.File]::ReadAllBytes($File))
    $headers['X-Ops-Content-SHA256'] = $bodyHash
    if ($Version) { $headers['X-Version'] = $Version }
    if ($Code) { $headers['X-Code'] = $Code }
    if ($Notes) {
        $headers['X-Notes'] = [Convert]::ToBase64String([System.Text.Encoding]::UTF8.GetBytes($Notes))
    }
}
else {
    $bodyHash = Sha256Hex([System.Text.Encoding]::UTF8.GetBytes($Body))
}

# 签名串 = METHOD \n PATH \n timestamp \n nonce \n bodySha256Hex
$canonical = "$Method`n$Path`n$ts`n$nonce`n$bodyHash"
$headers['X-Ops-Signature'] = HmacSha256Hex $Token $canonical

$url = $BaseUrl.TrimEnd('/') + $Path

if ($File) {
    Invoke-RestMethod -Uri $url -Method POST -Headers $headers -InFile $File
}
elseif ($Body) {
    if ($IdemKey) { $headers['Idempotency-Key'] = $IdemKey }
    $headers['Content-Type'] = 'application/json'
    Invoke-RestMethod -Uri $url -Method $Method -Headers $headers -Body $Body
}
else {
    if ($IdemKey) { $headers['Idempotency-Key'] = $IdemKey }
    Invoke-RestMethod -Uri $url -Method $Method -Headers $headers
}

# =====================================================================
# 用法示例（把 token 换成 config.json management.token 的真实值）：
#
#   查状态：
#     .\ops-client.ps1 -BaseUrl https://ops.xiaorou.top -Token "<token>" -Path /v1/status
#
#   部署指定版本（version 来自 /releases/ 下已签名的目录名）：
#     .\ops-client.ps1 -BaseUrl https://ops.xiaorou.top -Token "<token>" `
#       -Method POST -Path /v1/deploy -IdemKey "d-$(Get-Random)" `
#       -Body '{"version":"20261208-0659-8d4af97"}'
#
#   回滚：
#     .\ops-client.ps1 -BaseUrl https://ops.xiaorou.top -Token "<token>" `
#       -Method POST -Path /v1/rollback -IdemKey "r-$(Get-Random)"
#
#   重启：
#     .\ops-client.ps1 -BaseUrl https://ops.xiaorou.top -Token "<token>" `
#       -Method POST -Path /v1/restart -IdemKey "s-$(Get-Random)"
#
#   发包（上传 exe，服务端用 Ed25519 私钥签名后发布到 /releases/<version>/）：
#     .\ops-client.ps1 -BaseUrl https://ops.xiaorou.top -Token "<token>" `
#       -Method POST -Path /v1/release -File "C:\build\AM-music\dist\ammusic.exe" `
#       -Version "20261208-0659-8d4af97"
#
#   发新安装包（上传 apk，服务端放 /dl/ 并更新 update.json）：
#     .\ops-client.ps1 -BaseUrl https://ops.xiaorou.top -Token "<token>" `
#       -Method POST -Path /v1/app-release -File "Nova-0.7.64.apk" `
#       -Version "0.7.64" -Code 177 `
#       -Notes "1.新增…`n2.修复…`n3.优化…"
#
#   查某个操作进度：
#     .\ops-client.ps1 -BaseUrl https://ops.xiaorou.top -Token "<token>" `
#       -Path "/v1/operations/<operation-id>"
# =====================================================================
