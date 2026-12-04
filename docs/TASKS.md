# 后续任务清单（ammusic-go）

> 更新：2026-12-04。代码已完成全量模块改写并通过 build/vet/gofmt；以下为**尚未完成**的联调、验收与交付项。
> 勾选后继续执行。凭据一律用占位符，不要写入本文件。

## 0. 当前状态

- [x] 全量模块 Go 化：qq / wy / qs / bd / sy / xk / sv / accounts / rooms / system / upload / security
- [x] `go build ./...`、`go vet ./...`、`gofmt -l .` 干净
- [x] 无 DB/Redis（内存 KV）冒烟：根路径、`/Music` 前缀、`version.json`、`/sy/notice.json`、System 文件回退 API、管理页、xk 清单、激活错误分支
- [x] 旧 Accounts 数据导入器（`internal/accounts/legacy.go`）代码完成，静态核对旧数据字段
- [ ] 真实 MySQL / Redis 联调（本机无实例、无 Docker）
- [ ] 上游真实请求联调（缺 Cookie、汽水签名服务、外网）
- [ ] 上传 / ffmpeg、xk 刷新
- [ ] 客户端全链路回归

## 1. 环境准备（P0）

- [ ] 提供或安装 MySQL 8 / MariaDB，创建库与账号
  - `AM_MYSQL_DSN=mysql:USER:PASS@tcp(HOST:3306)/DB?parseTime=true&loc=UTC&charset=utf8mb4`
- [ ] 提供或安装 Redis 6+
  - `AM_REDIS_ADDR=HOST:6379`，按需 `AM_REDIS_PASSWORD` / `AM_REDIS_DB`
- [ ] 安装 ffmpeg（上传模块需要）：`AM_FFMPEG=ffmpeg`
- [ ] 启动汽水签名服务并配置 `QISHUI_SIGNER_URL`（默认 `http://127.0.0.1:8899`）
- [ ] 准备 QQ / 网易 Cookie（`AM_QQ_COOKIE` / `AM_WY_COOKIE` 或 `config.json`）
- [ ] 生成配置：`go run ./cmd/amconfig -legacy <旧AMmusic目录> -bodian <bodian目录>`
- [ ] 确认 `config.json` 权限 0600，且不含被误提交的记录

## 2. MySQL 建表与旧数据导入（P0）

前置：`accounts.legacyDir` 或 `AM_LEGACY_ACCOUNTS_DIR` 指向旧 `Accounts/data`。

- [ ] 首次启动：确认 accounts / rooms / system 自动建表成功（无 schema 报错）
- [ ] 确认 `users` 表为空时触发导入，日志出现 `legacy accounts imported` 统计
- [ ] 核对行数：users、sessions（未过期）、libraries/playlists/playlist_songs/favorites、history/history_totals、likes、visits、friendships/friend_requests、conversations/messages、room_invites、source_cookies
- [ ] 抽查数据：bcrypt `$2y$` 哈希可登录、listenId 保留、云库歌单/收藏/墓碑完整、消息时间戳与未读数
- [ ] 幂等性：重启服务不重复导入（users 非空直接跳过）
- [ ] 并发保护：两个实例同时启动只会导入一次（`GET_LOCK`）
- [ ] 旧账号登录验证：用旧用户名 + 旧密码登录成功，返回结构与 PHP 一致

## 3. Accounts 端到端（P0）

- [ ] register / login / logout / me / heartbeat / profile
- [ ] avatar / banner / wallpaper / playlist-cover 上传与 URL 回写
- [ ] 网易/QQ 绑定、Cookie 保存/清除
- [ ] library / sync：多端合并、revision 冲突、墓碑删除、favorites 排序/置顶
- [ ] public-playlist-songs、public-profile、status
- [ ] history-record / history-list / history-public / history-visibility
- [ ] search-users、friend-request/handle/remove、friends
- [ ] chat-conversations/send/history/read、voice-upload
- [ ] room-invite / invitations / handle / clear
- [ ] like / visit
- [ ] account-export / import / migrate / delete
- [ ] 越权检查：他人数据、过期/封禁会话、无 Bearer 的 401 文案

## 4. Security 签名与风控（P0）

- [ ] 激活成功流程：`POST /security/activate.php` 返回 ticket/sessionKey，状态码与字段与 PHP 一致
- [ ] 业务请求签名：`X-Am-App/Ticket/Ts/Nonce/Sign` 全链路通过
- [ ] 重放：重复 nonce 拒绝；时间偏移超 `signSkew` 拒绝
- [ ] 限流：设备/IP/Web 滑动窗口、strikes、封禁时长；429/错误文案与 PHP 一致
- [ ] 激活配额：`actKeyDaily` / `actIpDaily` / `actFPDaily` 超限行为
- [ ] 免签范围（legacy grace）与 `/security/activate.php` 的 405/400 文案
- [ ] web scope 票据与 TTL

## 5. Rooms 一起听（P0，需 MySQL）

- [ ] 建房/加入/退出/踢人/转让房主
- [ ] 播放状态同步、队列、成员列表、心跳/在线状态
- [ ] 并发加入与状态更新（行锁/事务）无重复或丢失
- [ ] 房间邀请与 Accounts 邀请打通

## 6. System 后台（P0，需 MySQL + 管理密码）

- [ ] 登录 token（sha256(password + 上海日期)）与 401 文案
- [ ] notices CRUD、排序、上下线、时间窗
- [ ] release 更新与 `update` 接口返回
- [ ] 用户列表/封禁/解封
- [ ] 账号迁移（account migrate）与迁移日志
- [ ] 源 Cookie 管理
- [ ] xk_status / xk_step（后台驱动快照刷新）
- [ ] 管理页静态资源与鉴权

## 7. 上游与静态内容（P1）

- [ ] QQ：搜索、歌曲直链、歌词、MV、每日推荐、听歌识曲、QRC 解密
- [ ] 网易：eapi/weapi、搜索/详情/歌词/直链、扫码登录
- [ ] 汽水：签名服务调用、KRC、流解密、Range、并发只解密一次
- [ ] 波点：解析、Pay3 解锁、LRCX
- [ ] SY：首页聚合（通知/推荐）
- [ ] SV：抖音/快手/B 站分享解析，缓存与限流文案
- [ ] 上传接口（含 ffmpeg 转码）与大小/类型限制
- [ ] xk 快照刷新：AES 解密、manifest、分片、锁、失败重试

## 8. 兼容性审计（P1）

- [ ] 路由与参数：全 action 对照 PHP，方法/参数名/默认值一致
- [ ] 返回结构：`code/data/msg/message` 各模块信封、字段命名、空值形态
- [ ] HTTP 状态码与错误文案逐条比对（中文标点、空格）
- [ ] 响应头：`Content-Type`、CORS、`Cache-Control: no-store`
- [ ] URL 前缀：`/Music`、无前缀、`X-Forwarded-*` 场景
- [ ] JSON 编码：中文不转义、斜杠不转义

## 9. 并发与性能（P1）

- [ ] 上游连接池参数（`maxIdlePerHost`、超时）压测确认
- [ ] 限流/票据在 Redis 下的原子性与热点 key
- [ ] 云库大文档（数千首）同步耗时与 8MB body 边界
- [ ] 压测脚本（vegeta/k6）：激活、搜索、云库同步、房间心跳
- [ ] 优雅退出：`ShutdownGrace` 下进行中请求不中断
- [ ] 多实例部署验证（无进程内状态依赖，`AM_ALLOW_MEMORY` 关闭）

## 10. 交付物（P2）

- [ ] systemd unit 或启动脚本示例
- [ ] Dockerfile / docker-compose（可选）
- [ ] 部署文档：目录结构、数据目录权限、反代示例（保留 `/Music`）
- [ ] 升级说明：PHP → Go 切换步骤、旧数据导入、回滚方案
- [ ] 已知排除项写清楚：`panel/`（缺 lib.php）、`apps/`、`qq-dev/`、`ApiAuth/`、`u_*.php`、`x.php`

## 参考命令

```bash
# 构建
go build -o ammusic ./cmd/ammusic

# 生成配置
go run ./cmd/amconfig -legacy <旧AMmusic目录> -bodian <bodian目录>

# 运行（示例，凭据用环境变量注入）
AM_MYSQL_DSN='...' AM_REDIS_ADDR='host:6379' \
AM_LEGACY_ACCOUNTS_DIR='<旧Accounts/data>' \
./ammusic -config ./config.json

# 静态检查
go vet ./... && gofmt -l .
```

## 验收标准

1. 旧账号可直接登录，云库/历史/好友/聊天数据与 PHP 版一致。
2. 现有客户端零改动可用：全部 action、返回结构、错误文案、状态码一致。
3. 激活 + 签名 + 限流在 Redis 下行为与 PHP 一致。
4. 多实例部署下无进程内状态依赖，重启不重复导入、不丢数据。
5. 上游接口与上传、xk 刷新在真实网络/凭据下可用。
