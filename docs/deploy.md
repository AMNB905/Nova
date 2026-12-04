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

`config.json`、`data/cookies/`、`data/bodian/`、`data/qishui/`、`data/accounts/` 含真实凭据与用户数据，已在 `.gitignore` 中排除。仓库里只有 `config.example.json`（占位符）。

QQ Cookie 有三处存储，优先级为 **Redis `cookie:qqCookie` > `data/cookies/qq.json` > `config.json` 的 `qqCookie`**。更换 Cookie 时必须同时更新 Redis 与 `config.json`，否则旧值仍会生效。

## 6. 后台入口

| 面板 | 路径 |
| --- | --- |
| 管理面板（公告/更新/Cookie/账户/性能） | `/System/admin.php` |
| 性能监控 | `/System/performance.php` |

子目录部署时加 `/Music` 前缀。登录密码取 `config.json` 的 `system.adminPassword`，会话 token 为 `sha256(密码 + 当天日期)`，改密码后旧会话当天仍可能有效，建议改完重启。
