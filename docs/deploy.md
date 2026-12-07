# 构建与发版

源码与构建统一在一台开发机上进行，生产机只接收编译产物，不在生产机上改代码。

## 1. 环境

| 依赖 | 版本 | 说明 |
| --- | --- | --- |
| Go | 1.24+ | `go.mod` 已锁定语言版本 |
| Git | 2.x | 提交与版本号注入 |
| PowerShell | 5.1+ / 7.x | 执行 `build.ps1` |

依赖走国内镜像更稳：

```powershell
$env:GOPROXY = "https://goproxy.cn,direct"
```

## 2. 构建

```powershell
powershell -ExecutionPolicy Bypass -File .\build.ps1
```

脚本做四件事：

1. 把 `C:\toolchain\go\bin`（或 `go`）加入 `PATH`，设置 `GOPROXY`、`CGO_ENABLED=0`；
2. `go vet ./...` + `go test ./...`，任一失败即中止；
3. `go build -trimpath -ldflags "-s -w -X main.version=<yyyyMMdd-HHmm-<shortSha>>"`；
4. 产出 `dist\ammusic.exe` 与 `dist\VERSION.txt`。

> **`build.ps1` 必须保存为 UTF-8 with BOM。** Windows PowerShell 5.1 读取无 BOM 的中文路径会按 GBK 解析，报 `Cannot find path C:\鍚庣go\...`。脚本内部用 `$PSScriptRoot` 定位，不写死绝对路径。

手动等价命令：

```bash
CGO_ENABLED=0 go build -trimpath \
  -ldflags "-s -w -X main.version=$(date +%Y%m%d-%H%M)-$(git rev-parse --short HEAD)" \
  -o dist/ammusic ./cmd/ammusic
```

带 `-s -w`、`-trimpath` 的产物约 15.6 MB（未裁剪约 23 MB）。

## 3. 首次配置 Windows 一键启动

1. 将 `dist\ammusic.exe` 放进固定安装目录，与现有私有 `config.json`、`data\` 放在一起。运行身份需要能写数据目录及 `.ammusic\`。目录写权限仅授予服务运行身份和管理员。首次从旧版迁移时，先结束原来的 `AmMusicGo` 任务或旧进程，腾出业务端口。若继续用计划任务，请将其程序指向这个固定 exe。
2. 用 `Get-Service` 确认本机依赖的 **Name**。在现有配置增加 `windowsServices`，按启动顺序列出实际名称，例如 `["MySQL80", "Redis", "QishuiSigner"]`。仅列出本机已注册且本部署使用的服务。远端数据库、内存缓存和按请求运行的 FFmpeg 均可省略。汽水签名器若是普通程序，先按供应方说明注册为 Windows 服务。给运行账号授予这些服务的查询和启动权限。
3. 双击 `ammusic.exe`。以后每次只运行这一个文件即可。启动器复用已运行的依赖，等待所列服务就绪，再启动后端。可从其他目录调用 exe；`-config` 和 `AMMUSIC_CONFIG` 仍可指定私有配置。数据库凭据和组件的安装是首次配置的一部分。

### 启用远程运维

在现有 JSON 中合并下面的 `management` 对象。示例使用独立管理端口 9443，域名和证书请替换为本部署的实际值。`address` 为空时关闭远程管理，双击启动仍可使用。

```json
{
  "management": {
    "address": "0.0.0.0:9443",
    "certFile": "management-pki/server-chain.pem",
    "keyFile": "management-pki/server-key.pem",
    "clientCAFile": "management-pki/operators-ca.pem",
    "releaseURL": "https://releases.example.org/ammusic",
    "publicKeyFile": "management-pki/release-public.pem"
  }
}
```

- 服务端证书带管理域名的 SAN 和 `serverAuth` 用途。运维客户端持有带 `clientAuth` 用途的证书及对应私钥，服务端使用 `clientCAFile` 指定的专用 CA 验证。该 CA 签发的有效客户端证书可执行发布操作，因此只向运维身份签发。发布签名私钥单独保存在构建机。将客户端文件放在执行运维调用的机器，由本地凭据路径引用。
- 外部连接需要能直达管理监听，例如 `https://ops.example.org:9443`。在现有 VPN 或防火墙中只允许预期的运维来源。使用负载均衡时启用 TCP 透传，让启动器校验客户端证书。启动程序不会更改防火墙。TLS 服务端证书、客户端 CA 和发布公钥修改后重新启动启动器。
- 用支持 PEM 证书的 curl 客户端（例如 Git for Windows 的 `mingw64\bin\curl.exe`）测试。以下命令在 Bash 执行。`server-ca.pem` 是运维端信任的**服务端** CA；服务端使用公开受信证书时可以使用系统信任库。

```bash
base=https://ops.example.org:9443
ops() { curl --silent --show-error --fail-with-body --cert operator.pem --key operator-key.pem --cacert server-ca.pem "$@"; }
ops "$base/v1/status"
ops -X POST -H 'Idempotency-Key: restart-01' "$base/v1/restart"
ops "$base/v1/operations/restart-01"
```

### 本机试运行用证书

已有证书可跳过这一步。要在本机试运行，可在一个新的空目录用 OpenSSL 3 执行以下命令，生成仅用于本机的测试证书。测试时将管理监听设为 `127.0.0.1:9443`。私钥文件保存在当前目录，请使用仅当前用户可读写的目录。

```bash
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 7 -subj '/CN=Local AMmusic CA' -addext 'basicConstraints=critical,CA:TRUE' -addext 'keyUsage=critical,keyCertSign,cRLSign' -keyout ca-key.pem -out ca.pem
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj '/CN=localhost' -keyout server-key.pem -out server.csr
printf '%s\n' 'subjectAltName=DNS:localhost,IP:127.0.0.1' 'extendedKeyUsage=serverAuth' > server.ext
openssl x509 -req -in server.csr -CA ca.pem -CAkey ca-key.pem -CAcreateserial -days 7 -extfile server.ext -out server-chain.pem
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj '/CN=local-operator' -keyout operator-key.pem -out operator.csr
printf '%s\n' 'extendedKeyUsage=clientAuth' > operator.ext
openssl x509 -req -in operator.csr -CA ca.pem -CAkey ca-key.pem -days 7 -extfile operator.ext -out operator.pem
```

Git Bash 若将 `/CN=...` 当成 Windows 路径，先执行 `export MSYS2_ARG_CONV_EXCL='/CN='`。本机示例用 `ca.pem` 作为 `clientCAFile` 和 curl 的 `--cacert`。将 `server-chain.pem`、`server-key.pem`、`ca.pem` 放到安装目录 `management-pki` 下，客户端保留 `operator.pem` 和 `operator-key.pem`。本机试运行使用 `https://localhost:9443/v1/status`。

## 4. 远程发版与回滚

在构建机的仓库根目录执行以下 PowerShell 命令。`keygen` 只在首次配置时执行；目标目录必须是新目录。将生成的 `public.pem` 复制到服务器配置中的 `publicKeyFile`，私钥留在构建机。

```powershell
go run ./cmd/amrelease keygen -dir "$env:USERPROFILE\ammusic-signing"
.\build.ps1 -SigningKey "$env:USERPROFILE\ammusic-signing\private.pem"
Get-Content .\dist\VERSION.txt
```

把 `dist\releases\<版本>\` 原样发布到 `releaseURL/<版本>/`。每个版本包含 `ammusic.exe`、`manifest.json` 和 `manifest.sig`。服务器验证发行清单签名、平台、文件长度和 SHA-256。下面的 `v1.2.3` 请换成 `dist\VERSION.txt` 里的版本号。

```bash
ops -X POST -H 'Idempotency-Key: deploy-01' -H 'Content-Type: application/json' \
    --data '{"version":"v1.2.3"}' "$base/v1/deploy"
ops "$base/v1/operations/deploy-01"
ops "$base/v1/status"
ops -X POST -H 'Idempotency-Key: rollback-01' "$base/v1/rollback"
ops "$base/v1/operations/rollback-01"
```

HTTP 202 表示已受理，查询同一操作 ID 直至状态为 `succeeded`、`failed` 或 `interrupted`。超时重试用原 ID；新的操作用新 ID。最近 256 条操作记录保存在安装目录 `.ammusic/state.json`，记录按客户端证书指纹隔离。更换客户端证书后会成为新的操作身份。

下载与校验期间旧版继续工作。切换有短暂停服；新版绑定端口并报告正确版本后才提交版本记录。启动失败自动恢复原版，手动回滚选择上一个可运行版本。配置与数据库由业务版本共享，涉及数据库结构变更的发布应自行安排兼容性和备份。远程发布更新业务进程；升级启动器本身需在本机停止启动器并替换安装目录根部的 exe。

## 5. 配置与凭据

`config.json`、`data/cookies/`、`data/bodian/`、`data/qishui/`、`data/accounts/` 与部署用的 `data/xk/refresh_key.php` 含凭据或用户数据，均不得提交到仓库。仓库只保留使用空值/占位符的 `config.example.json`。星空刷新密钥的程序默认值为空，必须在私有配置或环境变量中设置高熵唯一值；不要恢复旧仓库中已暴露的密钥。

管理界面可以维护全局音源凭据。管理员读取原始 Cookie/Token 时应确保使用 HTTPS 管理连接，并限制后台访问来源；备份文件也可能包含个人资料和播放历史，应按敏感数据管理。

## 6. 2 核 2 GB Windows 主机建议

默认参数按小规格主机设置：Go 软内存目标 768 MiB、并发请求 16、上传并发 1、MySQL 连接池 4/1、Redis 池 4、每上游主机连接 8（空闲 4）。这些值可以在私有 `config.json` 中覆盖。汽水整曲下载默认限制 64 MiB，并且同时只允许一个未缓存音频下载/解密；超限可通过 `qishui.maxAudioBytes` 或 `QISHUI_MAX_AUDIO_BYTES` 调整（最大 256 MiB）。

先在 `/System/admin.php#performance` 观察主机 CPU、物理内存、进程工作集、Go 堆、请求速率、错误率和 P95。CPU 或内存持续超过 85% 时，优先降低 `maxConcurrentRequests`、上游连接数和音频大小；不要单看瞬时值调整。性能采样仅在管理页的性能标签打开时每 10 秒查询一次。

## 7. 后台入口

| 面板 | 路径 |
| --- | --- |
| 统一管理面板（公告/更新/Cookie/账户/性能） | `/System/admin.php` |
| 旧性能入口（重定向到统一面板性能标签） | `/System/performance.php` |

子目录部署时加 `/Music` 前缀。管理员密码取 `config.json` 的 `system.adminPassword`；请部署前修改默认值，并通过 TLS 和可信反向代理访问后台。性能标签与后台共用同一登录会话。
