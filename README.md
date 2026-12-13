# ammusic-go

[![ci](https://github.com/AMNB905/Nova/actions/workflows/ci.yml/badge.svg)](https://github.com/AMNB905/Nova/actions/workflows/ci.yml)

PHP/Node 版 AMmusic 后端的高并发 Go 重写版。HTTP 路径、参数、返回结构保持兼容（含可选的 `/Music` 部署前缀）。

- 入口：`cmd/ammusic`（服务）、`cmd/amconfig`（从旧 PHP 目录生成配置）
- 产物：单二进制，静态资源与后台页面用 `go:embed` 打进可执行文件
- 目标环境：2 核 / 2 GB 单实例，默认内存预算 768 MiB

## 仓库结构

```text
cmd/
  ammusic/          服务入口（版本注入、信号处理）
  amconfig/         旧 PHP 配置迁移工具
internal/
  accounts/         账户、云库、好友、聊天、历史
  app/              路由装配与中间件链
  cache/            Redis / 内存 KV 抽象
  config/           配置加载与环境变量覆盖
  cookie/           Cookie 存取（Redis 覆盖 > 文件 > config）
  deps/             MySQL / Redis / ffmpeg 依赖探测
  httpx/            统一响应、请求体限制、错误码
  monitor/          进程指标与请求延迟采样
  rooms/            一起听（MySQL + 房间队列）
  security/         设备票据、HMAC 签名、限流与风控
  source/           各音源：qq wy qs bd sy xk sv
  system/           公告、更新、Cookie 管理、管理/性能面板
  upload/           上传与转码
  upstream/         池化上游 HTTP 客户端
data/               静态资源与运行数据（凭据目录已 ignore）
docs/               部署与对接文档
scripts/            开发期辅助脚本
build.ps1           标准构建脚本（vet + test + 版本注入）
```

## 组成

| 包 | 对应原实现 |
| --- | --- |
| `internal/source/qq` | `qq/`（搜索/直链/歌词/MV/每日推荐/听歌识曲/QRC 解密） |
| `internal/source/wy` | `wy/`（网易云 eapi/weapi、扫码登录） |
| `internal/source/qs` | `qs/`（汽水音乐签名服务客户端、KRC、 soda 解密流） |
| `internal/source/bd` | `am-bodian`（波点解析、Pay3 解锁、LRCX） |
| `internal/source/sy` | `sy/`（首页推荐聚合） |
| `internal/source/xk` | `xk/`（星空壁纸快照 API） |
| `internal/source/sv` | `sv/`（抖音/快手/B 站分享链接解析） |
| `internal/accounts` | `Accounts/`（账户、云库、好友、聊天、历史） |
| `internal/rooms` | `api.php` + `src/`（一起听，MySQL） |
| `internal/system` | `System/`（公告/更新/面板/Cookie 管理） |
| `internal/upload` | `Upload.php` |
| `internal/security` | `security/`（设备票据、签名、风控、激活） |

## 依赖

- Go 1.24+
- MySQL 8 / MariaDB（账户、一起听、公告；库名可自定，表由程序自动创建）
- Redis 6+（票据、nonce、限流、Cookie 覆盖库、缓存）

## 构建

本地标准构建（Windows，含 `go vet`、`go test` 与版本注入）：

```powershell
powershell -ExecutionPolicy Bypass -File .\build.ps1
# 产物：dist\ammusic.exe、dist\VERSION.txt
```

跨平台手动构建：

```bash
CGO_ENABLED=0 go build -trimpath \
  -ldflags "-s -w -X main.version=$(date +%Y%m%d-%H%M)" \
  -o dist/ammusic ./cmd/ammusic
```

Windows 上将 `ammusic.exe` 放在私有 `config.json` 旁，双击即可启动。用 `windowsServices` 列出要一起启动的本机服务名称。需要远程发版时，按 [部署说明](docs/deploy.md) 配置独立 HTTPS 管理端口、客户端证书和发布公钥。

启动日志包含版本号，便于核对线上构建：

```text
level=INFO msg="ammusic starting" version=20261205-0306-bbfbd5a
```

完整的构建、发版、回滚流程见 [docs/deploy.md](docs/deploy.md)。CI（GitHub Actions）会跑 `gofmt`、`go vet`、`go test` 与一次完整构建。

静态资源已放在 `data/`（QQ 播放器页面、xk 快照、Accounts 头像/语音、guide、Musiccard 等）。

## 配置

从旧 PHP 目录生成配置（会读取 keyring、Cookie、DSN、各模块密钥并写入 `config.json`）：

```bash
go run ./cmd/amconfig \
  -legacy ../_src/backend/docroot/AMmusic \
  -bodian ../_src/bodian
```

也可以复制 `config.example.json` 手工填写。所有项都支持环境变量覆盖，常用：

| 环境变量 | 说明 |
| --- | --- |
| `AMMUSIC_CONFIG` | 配置文件路径（默认 `config.json`） |
| `AM_ADDR` | 监听地址，默认 `0.0.0.0:8300` |
| `AM_MYSQL_DSN` / `ROOM_DB_DSN` | MySQL DSN |
| `AM_MYSQL_MAX_OPEN` / `AM_MYSQL_MAX_IDLE` | MySQL 连接池上限，默认 8 / 2 |
| `AM_REDIS_ADDR` / `AM_REDIS_PASSWORD` / `AM_REDIS_DB` | Redis |
| `AM_REDIS_POOL` | Redis 连接池上限，默认 8 |
| `AM_MEMORY_LIMIT_MB` | Go runtime 软内存预算，默认 768 MiB；设为 `0` 可关闭 |
| `AM_MAX_CONCURRENT_REQUESTS` | 同时处理的普通请求数，默认 32，最大 256 |
| `AM_MAX_CONCURRENT_UPLOADS` | 同时处理的上传数，默认 2，最大 16 |
| `AM_URL_PREFIXES` | 需要剥离的路径前缀，逗号分隔（默认 `/Music`） |
| `AM_ALLOW_MEMORY=1` | Redis 不可用时降级到进程内缓存（仅单实例调试） |
| `AM_LEGACY_ACCOUNTS_DIR` | 旧 `Accounts/data` 目录；`users` 表为空时一次性导入（用户/云库/历史/好友/聊天/邀请/Cookie） |
| `AM_TLS_CERT` / `AM_TLS_KEY` | 直接以 HTTPS 启动 |
| `QISHUI_*`、`BD_*` | 汽水签名服务与波点凭证 |

`config.json`、`data/cookies/`、`data/bodian/`、`data/qishui/` 含凭据，注意文件权限，不要提交到仓库。

## 低配部署与性能监控

默认值按单实例、2 核 / 2 GB 主机取保守值：Go runtime 软内存预算 768 MiB、普通请求并发 32、上传并发 2、MySQL 池 8/2、Redis 池 8、上游每主机最多 16 个连接 / 8 个空闲连接；JSON 请求体最多缓存 8 MiB，上游完整响应最多读取 16 MiB。上传路径单独限流，并继续使用上传模块自身的 32 MiB 请求 / 10 MiB 单文件上限。可在 `config.example.json` 中调整 `mysqlMaxOpenConns`、`mysqlMaxIdleConns`、`memoryLimitMb`、`maxConcurrentRequests`、`maxConcurrentUploads` 和 `upstream` 下的连接 / 响应上限；环境变量也可覆写常用资源项。Go 内存限制是软限制，若 MySQL/Redis 也部署在同一台 2 GB 主机上，应结合实际峰值下调应用预算或外置数据服务。

管理员统一从 `/System/admin.php` 登录，后台的“性能”标签和公告、Cookie、账户管理共用同一会话；旧 `/System/performance.php` 保留为重定向兼容入口（子目录部署时加 `/Music` 前缀）。性能 API 不依赖 MySQL。面板展示进程 CPU、Go 堆、Goroutine、并发请求、累计错误、最近请求延迟分位数和按模块聚合的路由统计；数据仅在本进程内采样，最近样本最多保留 4096 条，不保存查询参数、请求体或客户端 IP。仅打开性能标签时每 10 秒读取一次本机快照，不会触发音乐平台上游请求。

后台 Cookie 管理覆盖 QQ、网易云（含扫码态）、汽水及波点凭据；列表默认只展示脱敏状态，读取原值需要管理员明确操作。Cookie 检查为本地格式检查，不代表上游账号有效，也不会发起音乐平台请求；“清除覆盖”会回退到配置或部署原凭据。跨服务器账户迁移支持站内账号迁移和 `account-export` JSON 备份的管理员导出、预检及导入。备份不包含密码哈希和 Cookie 明文；建议迁移前导出备份，`replace` 会覆盖目标云库及部分资料。

不要把 `config.json`、`data/cookies/`、`data/bodian/`、`data/qishui/` 或部署刷新密钥提交到仓库；刷新密钥应通过私有配置/环境注入。

## 运行

```bash
./ammusic            # 读取 ./config.json
./ammusic -config /etc/ammusic/config.json
```

服务默认监听 8300。若沿用原来的反向代理/子目录部署，把站点根指向本服务并把 `/Music` 前缀保留即可；程序会自动剥离。

## 激活协议

客户端首启调用 `POST /Music/security/activate.php`，body：

```json
{"keyId":"k3","fp":{"androidId":"...","model":"..."},"ts":1712345678,"nonce":"<hex16>"}
```

签名 `X-Am-Sign = HMAC-SHA256(appSecret, "POST\n<原始路径>\n<排序后query>\nSHA256(body)\nTS\nNONCE")`，返回 `ticket/sessionKey`。之后所有业务请求带 `X-Am-App/X-Am-Ticket/X-Am-Ts/X-Am-Nonce/X-Am-Sign`。

## 与原实现的差异

- PHP 的文件锁 + JSON 全量重写改为 MySQL 行级写入 + Redis 原子操作；返回结构不变。
- QQ/网易/汽水/波点共用连接池化上游客户端；汽水解密结果落盘并支持 Range，同一曲目并发只解密一次。
- 静态资源从 `data/` 读取；旧 `System/data/cookies.php` 在 `amconfig` 中自动迁移到 `data/cookies/`。
- 旧包里 `panel/` 依赖未随包发布的 `panel/lib.php`，`apps/`、`qq-dev/`、`ApiAuth/` 为历史/调试副本，未纳入本服务；`u_*.php`、`x.php` 是部署/调试脚本，按安全原因不迁移。

## 逆向服务转发（/rev/wy、/rev/qq）

`C:\逆向` 下两台独立服务把所有上游细节（weapi 加密、musicu 协议、票据）封在自己进程里，
本服务只做鉴权 + 白名单 + 超时 + 原样回传，结构见 `internal/source/rev`。

配置（`config.json`，二选一即可）：

```json
{"rev":{"netease":"http://127.0.0.1:18090","qqmusic":"http://127.0.0.1:8080"}}
```

对应环境变量 `REV_NETEASE_BASE`、`REV_QQMUSIC_BASE`；都没配时这两组路由回 503，不影响其它接口。

| 我们的路由 | 转发到 | 举例 |
|---|---|---|
| `GET /rev/wy/similar/songs?songid=` | netease-api `/api/similar/songs` | 相似歌曲 |
| `GET /rev/wy/recommend/songs` | `/api/recommend/songs` | 每日推荐 |
| `GET /rev/wy/song/{detail,url,wiki}` | 同名路径 | 详情、播放地址、百科 |
| `GET /rev/qq/similar?songid=` | qqmusic-api `/api/similar` | 相似歌曲 |
| `GET /rev/qq/recommend?num=` | `/api/recommend` | 推荐流 |
| `GET /rev/qq/song/{mid}(/url)(/wiki)` | 同名路径 | 详情、地址、百科 |

两台服务自己的完整接口清单分别见各自 README（`C:\逆向\netease-api`、`C:\逆向\qqmusic-api`）。

## QQ 歌手接口（内置）

`C:\逆向\QQ音乐歌手接口逆向报告.md` 的歌手能力已并入 `internal/source/qq/singer.go`，
不再依赖 `qqmusic-api` 进程；Cookie 仍走 CookieStore，面板换 Cookie 立即生效。
所有接口都需要与 `/qq/api/*` 相同的设备票据。

| 路由 | 参数 | 说明 |
|---|---|---|
| `GET /qq/api/singer/search` | `q,page,n` | 歌手搜索，返回 `singer_id/mid/name/other_name/pic_url/concern_num` |
| `GET /qq/api/singer` | `mid,albums,songs` | 歌手主页聚合：简介、头像、专辑、热门歌曲 |
| `GET /qq/api/singer/avatar` | `mid,size` | 头像 URL，尺寸归一到 `150/300/500` |
| `GET /qq/api/singer/albums` | `mid,page,n` | 专辑列表（按发行时间倒序） |
| `GET /qq/api/singer/songs` | `mid,page,n,name` | 歌曲列表，返回 App 统一的 `Song` 结构 |
| `GET /qq/api/singer/detail` | `mid` | 网页端歌手详情原始 JSON |

头像不在接口里下发，按 `T001R{size}x{size}M000{mid}.jpg` 拼接；专辑封面同理走
`T002R300x300M000{albumMid}.jpg`。`SingerInfoServer` 是 JCE 通道、
`UnifiedHomepage` 需要 `encryptUin`，两者都没有纳入。

## 网易云歌手接口（内置）

`C:\逆向\netease-api\internal\netease\artist.go` 的歌手能力已并入
`internal/source/wy/artist.go`，不依赖 netease-api 进程。`/wy/api/singer/*`
是主路由，`/wy/api/artist/*` 是同一组 handler 的别名，方便从逆向服务直接迁移。
所有接口都需要与 `/wy/api/*` 相同的设备票据；登录 Cookie 会一并带给上游，
粉丝数和关注状态因此是当前账号视角。

| 路由 | 参数 | 说明 |
|---|---|---|
| `GET /wy/api/singer/search` | `q,limit,offset` | 歌手搜索，返回 `id/name/alias/avatar/album_size/music_size` |
| `GET /wy/api/singer` | `id,albums,songs` | 歌手主页聚合：头像、封面、简介、粉丝、作品数、专辑、热门歌曲 |
| `GET /wy/api/singer/avatar` | `id,size` | 头像 URL，`size` 形如 `200y200` |
| `GET /wy/api/singer/albums` | `id,limit,offset` | 专辑列表，返回发行日期、公司、类型、曲目数 |
| `GET /wy/api/singer/songs` | `id,limit,offset` | 歌曲列表，按热度排序，带 `size/bitrate/qualities/has_mv/is_vip` |
| `GET /wy/api/singer/detail` | `id` | 歌手资料 + 50 首热门歌曲 |

歌手歌曲原始 weapi 响应只有基础字段，服务端会再调一次
`/api/v3/song/detail` 补 `h/sq/l/hr`，所以列表里的 `size/bitrate/qualities`
不是 0。头像 CDN 用 `?param=WxH` 缩放，`size` 只接受数字 `y` 数字，避免把
任意串拼进 URL。
