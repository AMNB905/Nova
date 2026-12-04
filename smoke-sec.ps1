# 安全链路冒烟 v2：用 curl.exe
$ErrorActionPreference = 'Continue'
$base = 'http://127.0.0.1:8300'
$secret = '9f2c7a41d8e35b60c1f4a7d92e6b8035f1c8a4d7e2b9063f5a8c1d4e7b2093f6'

function Get-Hash([string]$s) {
  $sha = [System.Security.Cryptography.SHA256]::Create()
  ([BitConverter]::ToString($sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($s))) -replace '-','').ToLower()
}
function Get-Hmac([string]$key, [string]$msg) {
  $h = New-Object System.Security.Cryptography.HMACSHA256
  $h.Key = [Text.Encoding]::UTF8.GetBytes($key)
  ([BitConverter]::ToString($h.ComputeHash([Text.Encoding]::UTF8.GetBytes($msg))) -replace '-','').ToLower()
}

$ts = [DateTimeOffset]::UtcNow.ToUnixTimeSeconds()
$nonce = -join ((1..16) | ForEach-Object { '{0:x}' -f (Get-Random -Max 16) })
$body = '{"keyId":"k1","fp":{"androidId":"smokehc4","model":"PSMoke","brand":"test"},"ts":' + $ts + ',"nonce":"' + $nonce + '"}'
$sign = Get-Hmac $secret ("POST`n/Music/security/activate.php`n`n$(Get-Hash $body)`n$ts`n$nonce")
Set-Content -Path C:\后端go\ammusic-go\act-body.json -Value $body -Encoding ASCII
$resp = & curl.exe -s -m 15 -X POST "$base/Music/security/activate.php" -H "Content-Type: application/json" -H "X-Am-Sign: $sign" --data-binary '@C:\后端go\ammusic-go\act-body.json'
"activate: $($resp.Substring(0,[Math]::Min(160,$resp.Length)))"
$j = $resp | ConvertFrom-Json
$ticket = $j.data.ticket
$sessKey = $j.data.sessionKey

$login = & curl.exe -s -m 15 -X POST "$base/Music/Accounts/api.php?action=login" -H "Content-Type: application/json" -d '{"username":"gotest01","password":"Test123456"}'
$tok = ($login | ConvertFrom-Json).token
"login: ok token=$($tok.Substring(0,8))..."

$ts2 = [DateTimeOffset]::UtcNow.ToUnixTimeSeconds()
$nonce2 = -join ((1..16) | ForEach-Object { '{0:x}' -f (Get-Random -Max 16) })
$sign2 = Get-Hmac $sessKey ("GET`n/Music/Accounts/api.php`naction=me`n$(Get-Hash '')`n$ts2`n$nonce2")
$me = & curl.exe -s -m 15 "$base/Music/Accounts/api.php?action=me" -H "Authorization: Bearer $tok" -H "X-Am-App: k1" -H "X-Am-Ticket: $ticket" -H "X-Am-Ts: $ts2" -H "X-Am-Nonce: $nonce2" -H "X-Am-Sign: $sign2"
"me(signed): $($me.Substring(0,[Math]::Min(150,$me.Length)))"

# 错误签名
$signBad = Get-Hmac 'wrong-secret' ("GET`n/Music/Accounts/api.php`naction=me`n$(Get-Hash '')`n$ts2`n$nonce2")
$bad = & curl.exe -s -m 15 "$base/Music/Accounts/api.php?action=me" -H "Authorization: Bearer $tok" -H "X-Am-App: k1" -H "X-Am-Ticket: $ticket" -H "X-Am-Ts: $ts2" -H "X-Am-Nonce: $nonce2" -H "X-Am-Sign: $signBad"
"bad-sign: $($bad.Substring(0,[Math]::Min(150,$bad.Length)))"
