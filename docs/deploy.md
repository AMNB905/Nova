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

## 3. 发版

1. 上传 `dist/ammusic.exe` 到生产机；
2. 备份现有二进制：`Copy-Item ammusic.exe ammusic.exe.bak-<版本>`；
3. 覆盖 `ammusic.exe`；
4. 重启服务（Windows 计划任务）：

```powershell
schtasks /end /tn AmMusicGo
Get-Process ammusic -ErrorAction SilentlyContinue | Stop-Process -Force
schtasks /run /tn AmMusicGo
```

5. 校验：启动日志首行应带版本号，`/Music/qq/api/health` 返回 `ok=true`。

```text
level=INFO msg="ammusic starting" version=20261205-0306-bbfbd5a
```

服务会打印 `go memory limit enabled`、`redis connected`、`listening addr=0.0.0.0:8300`，可据此判断依赖是否就绪。

## 4. 回滚

保留最近若干份 `ammusic.exe.bak-*`，回滚即停服务、把备份复制回 `ammusic.exe`、再启动。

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
