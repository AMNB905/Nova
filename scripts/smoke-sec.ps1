# 安全链路冒烟：验活 -> 登录 -> 签名请求 -> 错误签名
# 用法：pwsh -File scripts/smoke-sec.ps1 [-Base http://127.0.0.1:8300] [-Secret <keyring k1>]
# 不传 -Secret 时从仓库根目录 config.json 的 security.keyring.k1 读取。
param(
    [string]$Base = 'http://127.0.0.1:8300',
    [string]$Secret
)

$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot
$tmpBody = Join-Path ([System.IO.Path]::GetTempPath()) 'am-act-body.json'

if (-not $Secret) {
    $cfgPath = Join-Path $root 'config.json'
    if (Test-Path $cfgPath) {
        $Secret = (Get-Content $cfgPath -Raw | ConvertFrom-Json).security.keyring.k1
    }
}
if (-not $Secret) {
    Write-Error '缺少签名密钥：请传 -Secret 或确保 config.json 的 security.keyring.k1 存在'
    exit 1
}

function Get-Hash([string]$s) {
    $sha = [System.Security.Cryptography.SHA256]::Create()
    ([BitConverter]::ToString($sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($s))) -replace '-', '').ToLower()
}

function Get-Hmac([string]$key, [string]$msg) {
    $h = New-Object System.Security.Cryptography.HMACSHA256
    $h.Key = [Text.Encoding]::UTF8.GetBytes($key)
    ([BitConverter]::ToString($h.ComputeHash([Text.Encoding]::UTF8.GetBytes($msg))) -replace '-', '').ToLower()
}

function Get-Nonce {
    -join ((1..16) | ForEach-Object { '{0:x}' -f (Get-Random -Max 16) })
}

$ts = [DateTimeOffset]::UtcNow.ToUnixTimeSeconds()
$nonce = Get-Nonce
$fp = 'smoke-' + ([guid]::NewGuid().ToString('n').Substring(0, 12))
$body = '{"keyId":"k1","fp":{"androidId":"' + $fp + '","model":"PSMoke","brand":"test"},"ts":' + $ts + ',"nonce":"' + $nonce + '"}'
$sign = Get-Hmac $Secret ("POST`n/Music/security/activate.php`n`n$(Get-Hash $body)`n$ts`n$nonce")
Set-Content -LiteralPath $tmpBody -Value $body -Encoding ASCII -NoNewline
$resp = & curl.exe -s -m 15 -X POST "$Base/Music/security/activate.php" -H "Content-Type: application/json" -H "X-Am-Sign: $sign" --data-binary "@$tmpBody"
"activate: $($resp.Substring(0, [Math]::Min(160, $resp.Length)))"

$j = $resp | ConvertFrom-Json
$ticket = $j.data.ticket
$sessKey = $j.data.sessionKey

if ($env:AM_SMOKE_USER) {
    $authBody = @{ username = $env:AM_SMOKE_USER; password = $env:AM_SMOKE_PASS } | ConvertTo-Json -Compress
    $login = & curl.exe -s -m 15 -X POST "$Base/Music/Accounts/api.php?action=login" -H "Content-Type: application/json" -d $authBody
    $tok = ($login | ConvertFrom-Json).token
    if ($tok) {
        "login: ok token=$($tok.Substring(0, 8))..."

        $ts2 = [DateTimeOffset]::UtcNow.ToUnixTimeSeconds()
        $nonce2 = Get-Nonce
        $sign2 = Get-Hmac $sessKey ("GET`n/Music/Accounts/api.php`naction=me`n$(Get-Hash '')`n$ts2`n$nonce2")
        $me = & curl.exe -s -m 15 "$Base/Music/Accounts/api.php?action=me" -H "Authorization: Bearer $tok" -H "X-Am-App: k1" -H "X-Am-Ticket: $ticket" -H "X-Am-Ts: $ts2" -H "X-Am-Nonce: $nonce2" -H "X-Am-Sign: $sign2"
        "me(signed): $($me.Substring(0, [Math]::Min(150, $me.Length)))"

        $signBad = Get-Hmac 'wrong-secret' ("GET`n/Music/Accounts/api.php`naction=me`n$(Get-Hash '')`n$ts2`n$nonce2")
        $bad = & curl.exe -s -m 15 "$Base/Music/Accounts/api.php?action=me" -H "Authorization: Bearer $tok" -H "X-Am-App: k1" -H "X-Am-Ticket: $ticket" -H "X-Am-Ts: $ts2" -H "X-Am-Nonce: $nonce2" -H "X-Am-Sign: $signBad"
        "bad-sign: $($bad.Substring(0, [Math]::Min(150, $bad.Length)))"
    } else {
        "login: 未取到 token（$login）"
    }
} else {
    "跳过账户链路：设置 AM_SMOKE_USER / AM_SMOKE_PASS 后重跑"
}

Remove-Item -LiteralPath $tmpBody -Force -ErrorAction SilentlyContinue
