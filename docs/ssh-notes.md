# LANtern SSH 客户端后端实现说明

> 设计契约：`docs/superpowers/specs/2026-12-29-ssh-client-design.md`。本文记录后端实现细节、API、环境变量、安全注意与已知限制。

## 1. 模块划分

| 位置 | 内容 |
|---|---|
| `internal/store/migrations/0015_ssh.sql` | `auth_users`、`auth_sessions`、`ssh_connections`、`ssh_transfers`（CHECK/索引；追加式迁移，v14→v15 原地升级） |
| `internal/store/auth.go` | 管理员账号、会话 CRUD、`ResetAuth`（清空账号/会话并把 `ssh_connections.secret` 置 NULL、`secret_hint=''`）、`ChangeAuthPassword`（在同一事务里更新 hash/salt 与重加密后的 secret） |
| `internal/store/ssh.go` | 连接 CRUD（部分更新 `SSHConnectionPatch`）、主机指纹写入、传输记录 CRUD、`HasRunningSSHTransfer`、`FailRunningTransfers`（启动恢复，返回条数） |
| `internal/auth` | `hash.go`：Argon2id（`$argon2id$v=19$m=65536,t=3,p=2$...`）与 `DeriveKEK`；`vault.go`：AES-256-GCM `Vault`（`nonce‖ct‖tag`，`Encrypt/Decrypt/Locked/SetKEK/Clear`，另有显式 KEK 的 `EncryptWithKEK/DecryptWithKEK` 供改密码重加密）；`session.go`：token 生成（32B base64url）、`hex(SHA-256)` 存库、校验、滑动续期（剩余不足一半 TTL 时延长）、吊销；`ratelimit.go`：按 IP 15 分钟 5 次限速 |
| `internal/sshclient` | `host.go`：`EffectiveHost`；`creds.go`：私钥解析（OpenSSH/PEM，`ParsePrivateKey` + `ParsePrivateKeyWithPassphrase`，hint 如 `ed25519`）、secret 明文/解析（password 存原文，key 存 `{"pem":"...","passphrase":"..."}`）；`client.go`：`Dial`（10s 超时、TOFU 回调）、`StartShell`（PTY+shell 管道）、`ProbeHostKey`（仅完成密钥交换取指纹）；`sftp.go`：`SFTP`（List 上限 500 目录优先排序、Stat、Mkdir、Rename、Delete(recursive)、OpenRead、Upload、`StreamCopy`）；`transfer.go`：传输 `TransferManager` |
| `internal/api` | `auth.go`：认证端点 + 认证/CSRF/锁定中间件；`ssh_connections.go`：连接 CRUD、test、host-key；`ssh_terminal.go`：`terminal/prepare` 与 WS；`ssh_files.go`：SFTP 文件 API；`ssh_transfers.go`：设备↔设备传输 API；`server.go`：路由、`Options.AuthDisabled`、`statusRecorder.Hijack` |
| `internal/config` | `LANTERN_SESSION_TTL`、`LANTERN_AUTH_RESET` |
| `internal/notify` | `EventSSHTransfer = "ssh_transfer"` |
| `cmd/lantern/main.go` | 构造 `Vault`/`SessionManager`/`TransferManager` 注入 api；`LANTERN_AUTH_RESET=1` 启动重置；启动时 `FailRunningTransfers` |

## 2. 认证与全站登录

- `GET /api/auth/status` → `{authenticated, setup_required, unlocked}`（`AuthDisabled` 时恒为 `true/true`）。
- `POST /api/auth/setup`：`{password}`（≥8 字符）；无账号时建号、派生 KEK 写入 Vault 并直接登录（下发 Cookie）；已存在 → 409。
- `POST /api/auth/login`：`{password}`；成功派生 KEK 解锁 Vault 并下发会话 Cookie；已有有效会话 Cookie（解锁流程）时复用并续期当前会话；密码错 401；按 IP 15 分钟 5 次失败后 429 + `Retry-After`，成功清零。账号尚未创建 → 409 `code:"setup_required"`。
- `POST /api/auth/logout`：吊销当前会话、清 Cookie；若已无任何会话则清空 Vault（锁定）。
- `POST /api/auth/password`：`{current, new}`；校验旧密码失败 403；新密码 ≥8；使用旧 KEK 解密全部 `ssh_connections.secret` 后用新 KEK 重新加密并在一个事务中更新（`{ok:true, reencrypted:N}`）；吊销除当前外的全部会话。Vault 锁定时返回 423。
- Cookie：`lantern_session=<token>; HttpOnly; SameSite=Strict; Path=/; Max-Age=<TTL>`（反代/HTTPS 下附加 `Secure`）。
- 中间件（`AuthDisabled:true` 跳过全部检查）：
  - 公开：`/api/auth/*` 与 `/api/health`；静态前端资源公开；其余 `/api/*`（含 SSE `/api/events`、所有 `/api/ssh/*`、WS）无有效会话 → 401 `{"error":"未登录"}`。
  - CSRF：所有非 GET/HEAD/OPTIONS 的 `/api/*`（含 `/api/auth/*`）缺 `X-Lantern-Csrf: 1` → 403。
  - Vault 锁定 423：`POST .../test`、`POST .../terminal/prepare`、`GET/POST .../fs*`、`GET/POST /api/ssh/transfers*`（含 cancel/delete）→ `{"error":"需要重新输入密码解锁凭据","code":"locked"}`。连接列表/详情/更新/删除与 `POST .../host-key`、以及已拿到 token 的 WS 升级不受锁定限制；但保存新凭据（`POST/PUT` 带 `password`/`private_key`）在锁定时返回 423。
- `LANTERN_AUTH_RESET=1`：启动时清空 `auth_users`、`auth_sessions`，把全部 `ssh_connections.secret` 置 NULL、`secret_hint=''`（连接配置保留），并记录日志。
- 传输安全提示：18080 为明文 HTTP，密码在局域网内不加密；建议仅在可信局域网/Tailscale 内使用。

## 3. SSH 连接配置

输出字段（`sshConnectionView`）：`id, name, host, resolved_host, effective_host, port, username, device_id, device{id,name,ip,online}, auth_type, has_secret, secret_hint, host_key_fingerprint, host_key_algo, terminal_type, default_dir, note, created_at, updated_at`。**绝不输出 secret**。

- `GET /api/ssh/connections` → `{connections, count}`；`GET /api/ssh/connections/{id}` → 单条（404 不存在）。
- `POST /api/ssh/connections`：`name?`（缺省取设备名/主机名/host）、`host?`、`port?`（默认 22）、`username?`、`device_id?`、`auth_type?`（`password|key`）、`password?`、`private_key?`、`passphrase?`、`terminal_type?`、`default_dir?`、`note?`。
  - 关联设备且未给 host → `host=""`（自动跟随）；无设备时 host 必填（否则 400）。
  - 给了 `private_key` → 先校验（失败 400 `私钥格式无法识别或口令错误`），`auth_type` 自动置 `key`，`secret_hint` 写密钥类型（`ed25519`/`rsa`/`ecdsa`）；`password` 的 hint 为 `password`。给了凭据但 Vault 锁定 → 423。
  - `default_dir` 经 `CleanRemotePath` 规范化；NUL 拒绝。
- `PUT /api/ssh/connections/{id}`：字段缺省=不改；`device_id:null` 解除关联；`host:""` 且有关联设备表示恢复跟随；`clear_secret:true` 清空凭据；非空 `password`/`private_key` 替换凭据（`private_key` 优先；只给 `password` 且未显式给 `auth_type` 时切换为 `password`）。返回更新后的完整视图。
- `DELETE /api/ssh/connections/{id}` → 204。
- `POST /api/ssh/connections/{id}/test`：body 可选 `{trust_host_key?, password?, private_key?, passphrase?}`（一次性凭据）；不写库。成功 200 `{ok:true, server_version, latency_ms, host_key_fingerprint, host_key_algo, host_key_new}`（`host_key_new` 表示当前观察到的指纹与库中不同/库中为空）；未知/变化指纹分别 409 `code:"host_key_untrusted"|"host_key_mismatch"` 且带指纹/算法，绝不在未信任主机上发送凭据；认证/网络失败 200 `{ok:false, error:"中文原因"}`。
- `POST /api/ssh/connections/{id}/host-key`：`{accept:true, fingerprint:"SHA256:..."}`；服务端重新探测（仅完成密钥交换，`ProbeHostKey`）取得实际指纹，一致才写入库并返回 `{ok:true, host_key_fingerprint, host_key_algo}`；不一致 → 409 `code:"fingerprint_changed"`（带实际指纹）；探测失败 502。
- 主机指纹 TOFU：连接已知指纹非空且不等 → 一律 `ErrHostKeyMismatch`（409，任何请求参数都不能绕过；只能先走 host-key 端点）；未知且未带 `trust_host_key:true` → `ErrHostKeyUntrusted`（409）；未知且 `trust_host_key:true` 且建连成功 → 写回该连接。`/test` 永不写库。

## 4. 终端（WebSocket）

- `POST /api/ssh/connections/{id}/terminal/prepare`：body `{cols?, rows?, trust_host_key?, password?, private_key?, passphrase?}`。顺序：不存在 404 → 并发上限 8 已满 429 → 凭据锁定 423 / 无凭据 400 / 私钥非法 400 → 指纹未信任或变化 409（`trust_host_key:true` 只接受 untrusted 并在成功后写库；mismatch 仍 409）→ 认证失败 400 `code:"connect_failed"` → 200 `{connect_token, expires_in:60, host, port, username}`。
  - 预检内实际完成一次 SSH 握手（验证凭据与主机键）；凭据（已保存解出的明文或临时凭据）封在内存 token 对象里，不写入 URL/日志/库。
  - token 为 32 字节随机数，60 秒内可重复使用，绑定连接 id；过期为 401。
- `GET /api/ssh/connections/{id}/terminal?token=&cols=&rows=`：升级前校验登录（401）、token 有效性及归属（401）、并发（429）、同源 `Origin`（403）。升级后每条 WS 独立拨号一条 SSH 连接并启动 PTY Shell（`terminal_type`，默认 `xterm-256color`）。
- 文本帧 JSON（`{"type":...}`）：客户端→服务端 `data`（base64）、`resize{cols,rows}`、`close`；服务端→客户端 `ready`、`data`（base64，PTY stdout/stderr 合并）、`exit{code, reason}`、`error{error}`。
- 结束（远端退出、客户端 close/断开、请求取消）→ 关闭 shell 与 SSH 连接并释放并发额度。`statusRecorder` 实现 `Hijack()`（并保留 `Unwrap()`）以支持 gorilla/websocket 升级。
- 并发额度在 WS 建立时占用、结束时释放；`prepare` 阶段检查是否已满（上限 8）。

## 5. 文件 API（服务端 SFTP 中转，同步完成，不写 `ssh_transfers`、不发 SSE）

公共约定：`path` 为空时用连接 `default_dir`，再退到 SFTP 登录目录；路径经 `CleanRemotePath`（`path.Clean`，拒 NUL）；返回的 `path` 为规范化绝对路径。一次性凭据：JSON body 字段 `password/private_key/passphrase` 或请求头 `X-Ssh-Temp-Cred`（base64(JSON)）；`trust_host_key` 可为 JSON 字段或 query `trust_host_key=1`，首次信任成功后写回指纹。

| 方法与路径 | 行为 |
|---|---|
| `GET .../fs?path=` | `{path, parent, entries:[{name,is_dir,size,mode,mtime,is_symlink}], truncated}`；目录在前、名称不区分大小写排序；单次最多 500 条 |
| `GET .../fs/stat?path=` | `{exists, is_dir, size, mode, mtime, is_symlink?}`；不存在返回 `exists:false` |
| `POST .../fs/mkdir` | `{path, dir?}`：`dir` 非空时在 `path` 下建 `dir`，`dir` 为空时把 `path` 当作目标目录；已存在 409 `code:"exists"`；202 `{path}` |
| `POST .../fs/rename` | `{from, to}`；目标存在 409 `code:"exists"`；200 `{ok:true}` |
| `POST .../fs/delete` | `{paths:[...], recursive?}`；非空目录未带 recursive → 409；拒绝删除 `/`；200 `{ok:true}` |
| `POST .../fs/upload?path=&name=&overwrite=1` | 请求体流式写入远端 SFTP（不落本地盘）；无 overwrite 用 `O_EXCL`，已存在 409 `{"error":"目标已存在","code":"exists"}`；失败/取消删除半成品；201 `{path, size}` |
| `GET .../fs/download?path=` | 仅普通文件（目录 400）；200 流式响应，`Content-Length`、`X-Content-Type-Options: nosniff`、`Content-Disposition: attachment; filename="<ascii>"; filename*=UTF-8''<pct>` |

## 6. 设备 ↔ 设备传输

- `POST /api/ssh/transfers`：`{src_connection_id, src_path, dst_connection_id, dst_path, mode:"copy"|"move", overwrite?, trust_src_host_key?, trust_dst_host_key?}`。
  - 校验顺序：缺参数/路径为空/非法 mode 400 → 连接不存在/无已保存凭据 400（`设备间传输需要已保存凭据的连接`）→ 同连接同路径 400 → 同源同目标同路径已有 running 409 `相同传输正在进行中` → 全局并发上限 2，超出 429 `传输任务过多` → 预检拨号两端（指纹 untrusted/mismatch 409 `code:"host_key_untrusted"|"host_key_mismatch"`；`trust_*_host_key:true` 接受 untrusted 并在成功后写库）→ 探测源（不存在 502、源为符号链接 502）与目标（已存在且 `overwrite=false` → 409 `code:"exists"`）→ 建记录并后台执行 → 202 `{transfer_id, status:"running", kind:"file"|"dir"}`。
  - 后台执行：源/目标各一条 SSH+SFTP 连接；复制每块 32 KiB 计数，进度 SSE 节流（≥250ms 或百分比变化 ≥1% 或终态）更新 DB 并广播 `ssh_transfer` 事件 `{transfer_id,status,total_bytes,transferred_bytes,error,finished_at}`；不跟随符号链接，跳过并记入终态 `error` 字段（`已跳过符号链接: [...]`）；递归冲突 `overwrite=false` 任务 failed；`move` 仅同连接内走 SFTP Rename（`overwrite=true` 时先删目标再 rename），跨连接 move = 全部复制成功后才删源（失败/取消绝不删源）；终态 `done|failed|canceled`；失败/取消清理半成品。
- `GET /api/ssh/transfers?limit=20` → `{transfers, count}`（按 id 降序；含 `src_connection_name`/`dst_connection_name`）。
- `POST /api/ssh/transfers/{id}/cancel`：仅 running 可取消，否则 409 `任务已结束`；200 `{ok:true}`。
- `DELETE /api/ssh/transfers/{id}`：仅已结束记录可删，running → 409；204。
- 启动时把所有 `status='running'` 历史记录标 `failed`、`error='服务重启，传输中断'`（`main.go` 与 `api.New` 都调用 `FailRunningTransfers`）。

## 7. 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `LANTERN_SESSION_TTL` | `720h` | 登录会话有效期（Go duration 或秒数；1h–8760h）。滑动续期：每次校验更新 `last_seen_at`，剩余不足一半 TTL 时延长到 now+TTL |
| `LANTERN_AUTH_RESET` | 未设置 | 设为 `1` 启动一次：清空管理员账号、会话与全部已保存 SSH 凭据（保留连接配置）；之后请移除 |

## 8. 安全注意

- 仅单管理员账号（`auth_users.id=1`）；无多用户/角色/审计日志（设计非目标）。
- 凭据密文仅在内存 Vault 有 KEK 时可解密；重启后 Vault 为空，SSH 操作 423，登录后恢复。日志不打印密码、私钥、密文。
- 未信任/变化的主机键绝不发送凭据（SSH 协议中 host key 交换先于 userauth；`/test`、终端/文件/传输均在发凭据前校验）。
- `auth_sessions` 仅存 `hex(SHA-256(token))`；Cookie `HttpOnly; SameSite=Strict`；写请求要求 `X-Lantern-Csrf: 1`；WS 校验同源 `Origin`。
- 登录失败按 IP 限速（15 分钟 5 次，内存实现，重启清零）。
- 上传文件大小不设服务端硬上限（由请求体流式写远端）；生产部署建议置于可信网络。

## 9. 已知限制 / 与设计文档的偏差

- **无 HTTPS**：18080 明文 HTTP，密码在局域网内明文传输（设计明确本期不做 HTTPS）。
- **单用户**：只有一个管理员账号。
- 登录限速为进程内内存实现（重启清零），客户端 IP 取 `X-Real-IP`/`X-Forwarded-For` 首项或 `RemoteAddr`。
- `terminal/prepare` 成功后会释放预检的 SSH 连接，WS 建连时重新拨号（设计如此）；若此时远端主机键又变化，WS 会以 `error` 帧结束（握手阶段不再返回 409/423，符合 §5）。
- 传输在终态时把符号链接跳过信息写入 `error` 字段（表结构无独立 warning 列）；前端仅在 failed 时提示。
- 上传/下载不产生 `ssh_transfers` 记录也不发 SSE（设计约定，进度由浏览器 fetch/XHR 统计）。
- 连接 `secret` 仅支持 password（原文）与 key（JSON `{"pem","passphrase"}`）；
- 同连接 `move` 的 `overwrite=true` 走「删目标 + Rename」而非 `posix-rename@openssh.com` 扩展（保证与 pkg/sftp 服务端行为一致）。
- `/api/auth/login`、`/api/auth/setup` 等公开端点的 POST 也要求 `X-Lantern-Csrf: 1`（前端统一带上，CSRF 更严格）。
