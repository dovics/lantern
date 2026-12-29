# LANtern — SSH 客户端设计（全站登录 + 连接配置 + 交互终端 + 文件传输）

> 2026-12-29 · 已与主人确认的方向：**全站登录**、**密码和私钥都支持**、**SSH 引擎用 Go 库内嵌**、**终端用 xterm.js + WebSocket**、**文件传输统一走服务端 SFTP 中转**（浏览器↔设备、设备↔设备都要）、**登录密码同时作为凭据加密主密钥**。
> 本文档是设计（spec），实现由后续 plan 拆解。

## 1. 目标与边界

**目标**
- 在 LANtern 里保存 SSH **连接配置**（可关联已发现的设备，设备 IP 变化时自动跟随），支持**交互式终端**和**文件传输**。
- 文件传输覆盖两种路径：**浏览器 ↔ 设备**（网页上传/下载）与**设备 ↔ 设备**（服务端中转，边读边写不落盘），共用一个双栏文件管理器。
- 全站加登录保护：终端等于 shell 权限，不能像现在的 18080 一样谁都能打开。

**非目标**
- 不做跳板机/ProxyJump、不做 ssh-agent 转发、不做多用户/角色/审计日志。
- 不往容器里装 openssh-client（保持单静态二进制、distroless 镜像）。
- 不改 `network_mode: host`，不加新 capability（SSH 是普通出站 TCP）。

**选型回顾（已定）**
| 点 | 选择 | 被否掉的 |
|---|---|---|
| SSH 引擎 | Go 库 `golang.org/x/crypto/ssh` + `github.com/pkg/sftp` 内嵌 | 调系统 ssh/sftp（镜像、解析输出脆）；旁挂 ttyd/filebrowser（破坏单容器） |
| 终端 | xterm.js + WebSocket 桥接 SSH PTY | 纯“执行命令看输出”（不是真终端） |
| 文件传输 | 服务端 SFTP 中转，双栏文件管理器 | 只走 SCP 命令（无浏览、功能弱） |
| 登录/加密 | 全站会话 Cookie 登录；管理员密码 Argon2id 哈希存库，密码派生密钥 AES-256-GCM 加密凭据 | 仅 SSH 口令门（主人要求全站登录）；数据密钥放文件；明文存 |

## 2. 认证（全站登录）

- **账号模型**：单管理员账号存 `auth_users`（id=1）：`password_hash`（Argon2id，随机 salt，编码为 `$argon2id$v=19$m=65536,t=3,p=2$...`）。无用户时 `/api/auth/status` 返回 `setup_required:true`，前端进入“设置管理员密码”页（两次输入，最少 8 字符）；`POST /api/auth/setup` 建号并直接登录。之后 setup 返回 409。
- **会话**：`auth_sessions(id, token_hash, created_at, last_seen_at, expires_at)`；token 为 32 字节随机数 base64url，库只存 SHA-256（查表 O(1)）；Cookie `lantern_session=<token>; HttpOnly; SameSite=Strict; Path=/; Max-Age=<TTL>`。默认 TTL 720h（30 天），滑动续期（last_seen 更新，超过一半 TTL 时延长 expires_at）；环境变量 `LANTERN_SESSION_TTL` 可覆盖。登出删当前会话；修改密码吊销除当前外的全部会话。
- **登录限速**：按客户端 IP，15 分钟窗口内失败 5 次后返回 429（带 `Retry-After`），成功清零；内存实现即可。修改密码时校验当前密码，错 → 403。
- **KEK / 凭据加密（AES-256-GCM）**：
  - 设密码/登录成功/改密码时派生 KEK 并保存在进程内存 `auth.Vault`（登录成功后 KEK 有效，直到进程重启或登出最后一个会话）。派生材料：用 salt = `auth_users.kdf_salt`，`argon2.IDKey(password, salt, t=3, m=64MiB, p=2, 32)`；AES-256-GCM 加密，nonce 12 字节随机，密文布局 `nonce || ciphertext || tag`（存在单个 BLOB 列，无需单独 nonce 列）。
  - 服务重启后内存 KEK 为空：带有效 cookie 的请求仍可读设备等普通数据，但所有 SSH 操作（连接测试、终端、文件、传输）返回 **423** `{"error":"需要重新输入密码解锁凭据","code":"locked"}`；前端收到 423 弹出登录框，`POST /api/auth/login` 成功后重新获得 KEK，继续操作。`/api/auth/status` 返回 `{authenticated, setup_required, unlocked}`。
  - 改密码：用旧 KEK 解出所有 `ssh_connections.secret` 再用新 KEK 重新加密，响应 `{ok:true, reencrypted:N}`；换密码后旧会话吊销。
  - 忘记密码：`LANTERN_AUTH_RESET=1` 启动一次 → 清空 `auth_users`、`auth_sessions` 及所有 `ssh_connections` 的密文（保留连接配置本身，凭据需重填），日志提示；不提供网页自助重置。
- **CSRF**：Cookie 是 SameSite=Strict；另外所有非 GET/HEAD/OPTIONS 的 `/api/*` 必须带 `X-Lantern-Csrf: 1` 头，缺了 403；跨站请求无法带自定义头。
- **豁免（无需登录）**：`/api/auth/*`、`/api/health`（提示：保留公开是因为没有健康检查在用；若日后加 healthcheck 可改为需登录，设计决定：**保留公开**，只含状态摘要）。
- **其余全部受保护**：所有其它 `/api/*`（含 `/api/events` SSE、所有 `/api/ssh/*`、文件上传下载、WebSocket 升级）。未登录返回 401 `{"error":"未登录"}`。静态前端资源（HTML/JS/CSS）公开，前端自己按 `/api/auth/status` 渲染登录页。
- **测试开关**：`api.Options.AuthDisabled bool`（仅测试/本地开发用；生产不设）。测试服务器 `newTestServer` 设 `AuthDisabled:true`，另外专门的 auth 测试用启用态。
- **传输安全提示**：18080 是明文 HTTP，密码在局域网内传输不加密；登录页脚注一行提示“建议仅在可信局域网/Tailscale 内使用；后续可加 HTTPS”。本期不做 HTTPS。

## 3. 数据模型与迁移 `0015_ssh.sql`

追加式迁移（0001–0014 不变，重开幂等），v14 数据库原地升级。

```sql
CREATE TABLE IF NOT EXISTS auth_users (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  password_hash TEXT    NOT NULL,
  kdf_salt      BLOB    NOT NULL,          -- 16 bytes, Argon2id salt (KEK derivation)
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS auth_sessions (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  token_hash   TEXT    NOT NULL UNIQUE,    -- hex(SHA-256(token))
  created_at   INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_auth_sessions_expires ON auth_sessions(expires_at);

CREATE TABLE IF NOT EXISTS ssh_connections (
  id                   INTEGER PRIMARY KEY AUTOINCREMENT,
  device_id            INTEGER REFERENCES devices(id) ON DELETE SET NULL, -- 可空：也能填任意主机
  name                 TEXT    NOT NULL,               -- 显示名；默认取设备名/主机名/host
  host                 TEXT    NOT NULL,               -- 用户填写或创建设备关联时快照的主机
  port                 INTEGER NOT NULL DEFAULT 22,
  username             TEXT    NOT NULL DEFAULT '',
  auth_type            TEXT    NOT NULL DEFAULT 'password' CHECK (auth_type IN ('password','key')),
  secret               BLOB,                           -- AES-256-GCM: nonce(12)||ciphertext||tag；NULL=未保存凭据
  secret_hint          TEXT    NOT NULL DEFAULT '',    -- "password" 或密钥类型如 "ed25519"（不敏感）
  host_key_fingerprint TEXT    NOT NULL DEFAULT '',    -- 已信任的 SHA256 指纹（"SHA256:..."）
  host_key_algo        TEXT    NOT NULL DEFAULT '',
  terminal_type        TEXT    NOT NULL DEFAULT 'xterm-256color',
  default_dir          TEXT    NOT NULL DEFAULT '',    -- 文件管理器起始目录（空=登录目录）
  note                 TEXT    NOT NULL DEFAULT '',
  created_at           INTEGER NOT NULL,
  updated_at           INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_ssh_connections_device ON ssh_connections(device_id);

CREATE TABLE IF NOT EXISTS ssh_transfers (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  connection_id     INTEGER REFERENCES ssh_connections(id) ON DELETE SET NULL, -- 主连接（上传/下载所属）
  direction         TEXT    NOT NULL CHECK (direction IN ('upload','download','copy','move')),
  src_kind          TEXT    NOT NULL CHECK (src_kind IN ('host','sftp')),      -- host=浏览器本机
  src_connection_id INTEGER,
  src_path          TEXT    NOT NULL DEFAULT '',
  dst_kind          TEXT    NOT NULL CHECK (dst_kind IN ('host','sftp')),
  dst_connection_id INTEGER,
  dst_path          TEXT    NOT NULL DEFAULT '',
  kind              TEXT    NOT NULL DEFAULT 'file' CHECK (kind IN ('file','dir')),
  total_bytes       INTEGER NOT NULL DEFAULT 0,        -- 0=未知
  transferred_bytes INTEGER NOT NULL DEFAULT 0,
  status            TEXT    NOT NULL DEFAULT 'running' CHECK (status IN ('running','done','failed','canceled')),
  error             TEXT    NOT NULL DEFAULT '',
  created_at        INTEGER NOT NULL,
  finished_at       INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_ssh_transfers_created ON ssh_transfers(created_at DESC);
```

- `secret` 存明文口令（password）或序列化私钥 JSON（`{"pem":"...","passphrase":"..."}`，私钥原文为 OpenSSH/PEM 文本）的密文；解密后按 `auth_type` 使用。
- **设备关联与地址跟随**：API 输出 `resolved_host` 与 `effective_host`。若 `device_id` 非空：`resolved_host`=设备当前可用地址（优先 `ip`；tailnet 设备且 `ip` 空时取 `cur_addr` 主机部分或 `tailnet_dns_name`）。**约定（设计决定）**：关联设备的连接 `host` 留空表示“自动跟随设备”，`effective_host = resolved_host`；用户在对话框里手填 `host` 即手动覆盖，`effective_host = host`（清空则恢复跟随）。`EffectiveHost(host, device)` 为纯函数：`device != nil && host == ` → `resolved_host`，否则 `host`。`ConnectionDialog` 选设备后 host 输入框留空、placeholder 显示当前解析地址；编辑已有手填 host 的连接时照常显示。`device_id` 为 NULL 时 `effective_host=host`。
- 设备删除 → `device_id` 置 NULL，连接保留（host 不变）。

## 4. 连接配置与主机指纹

- **凭据类型**：`auth_type=password` 存口令；`auth_type=key` 存私钥文本 + 可选口令（passphrase）。创建/更新时若给了 `private_key`，后端先用 `ssh.ParsePrivateKey`（带口令用 `ssh.ParsePrivateKeyWithPassphrase`）校验，失败 → 400 `{"error":"私钥格式无法识别或口令错误"}`；成功则 `secret_hint` 写密钥类型（`key.Type()`，如 `ssh-ed25519` → 简化展示 `ed25519`）。比对时按输入口令探测：先用无口令解析，失败再带 passphrase。
- **主机指纹（TOFU）**：连接前用 `ssh.FingerprintSHA256(key)` 计算。逻辑：
  - 连接上已知指纹（非空）且等于计算值 → 继续；
  - 已知但不等 → 拒绝（不发送任何凭据），返回 409 `{error:"主机指纹已变化", code:"host_key_mismatch", host_key_fingerprint, host_key_algo}`；用户需在连接详情里点“信任新指纹”（`POST /api/ssh/connections/{id}/host-key {accept:true}`）后才更新为计算值并重试；重试请求带 `accept_host_key:true` 也可？（**约定**：不提供请求级绕过，只有 host-key 端点能改库里的指纹）。
  - 未知（空）且未带 `trust_host_key:true` → 返回 409 `{error:"主机指纹未信任", code:"host_key_untrusted", host_key_fingerprint, host_key_algo}`，不发送凭据；用户确认后带 `trust_host_key:true` 重试，成功后把指纹写回该连接。`/test` 永远不写库（只报告 `host_key_new:true` 和指纹）。
  - 所有建立连接的操作（test、终端、文件浏览、上传下载、开始传输）按此规则处理；UI 统一弹“首次连接确认”对话框。
- **凭据临时输入**：连接 `has_secret=false` 时，普通 HTTP 操作（test/文件浏览/上传下载）的请求 body 里可带 `password`/`private_key`/`passphrase` 作为一次性凭据，仅用于本次建连，不落库、不写日志；终端走 §5 的 `terminal/prepare` 换取 `connect_token`。
- **连接池**：每次操作（test、文件列表、上传、下载）独立建 SSH/SFTP 连接并关闭（简单可靠）；设备↔设备传输期间源/目标各一条；终端一条。SSH 连接超时 10s，操作超时按请求 context。

## 5. 交互终端（WebSocket）

**预检 + 一次性令牌（设计决定，解决浏览器拿不到 WS 握手错误体的问题）**：先调普通 HTTP 预检，再开 WS。

- `POST /api/ssh/connections/{id}/terminal/prepare` body `{cols?, rows?, trust_host_key?, password?, private_key?, passphrase?}` → 成功 `200 {"connect_token":"...","expires_in":60,"host":"...","port":22,"username":"..."}`。预检内完成：未登录 401；连接不存在 404；凭据锁定（KEK 为空）423；主机指纹未信任/变化 409 `{error, code:"host_key_untrusted"|"host_key_mismatch", host_key_fingerprint, host_key_algo}`（不发送凭据）；并发终端上限 8 已满 429；临时凭据（未保存凭据的连接或请求里带了 password/private_key）一并校验格式并封进令牌；`trust_host_key:true` 时在预检里接受新指纹（仅 untrusted；mismatch 仍需先走 `POST .../host-key`）。
- 返回的 `connect_token` 是 32 字节随机数，内存保存 60 秒、绑定 connection id、**60 秒内可重复使用**（失败重连不用重新输凭据）；过期为 401。凭据本身不进 URL/日志。
- WS 端点：`GET /api/ssh/connections/{id}/terminal?token=<connect_token>&cols=120&rows=32`，`gorilla/websocket`，`CheckOrigin` 校验同源；token 无效/过期 401，未登录 401。WS 握手只做令牌校验后升级，不再返回 409/423 业务错误（预检已做）。
- 前端 `TerminalTab` 状态机：点连接 → `prepare` → 409 指纹确认对话框（信任→带 `trust_host_key:true` 重试；mismatch 需先点“信任新指纹”再重试）→ 423 弹解锁登录 → 429 提示并发已满 → 200 拿 token → `new WebSocket(...?token=)` → 收到 `ready` → 可输入；断开/重连：60 秒内用同一 token 重连，过期则重新 `prepare`（临时凭据由前端内存暂存，不落盘）。
- 升级后消息为 JSON 文本帧（便于统一错误/控制）：
  - 客户端→服务端：`{"type":"data","data":"<base64>"}`、`{"type":"resize","cols":N,"rows":N}`、`{"type":"close"}`；
  - 服务端→客户端：`{"type":"ready"}`、`{"type":"data","data":"<base64>"}`、`{"type":"exit","code":N,"reason":"..."}`、`{"type":"error","error":"..."}`。
- 实现：`session.RequestPty(term, rows, cols, ssh.TerminalModes{ECHO:1, ICANON:1, ISIG:1, ...})`，`session.Shell()`；`StdoutPipe`/`StderrPipe` 合并（`Session.Stderr = session.Stdout` 或分别 goroutine 写 data 帧）→ WS data 帧；WS data 帧 → `StdinPipe`；resize → `session.WindowChange(rows,cols)`。任一方向结束/WS 关闭/context 取消 → 关闭 session、连接、释放并发额度；`exit` 帧尽力发送。
- 前端 `TerminalTab`：xterm（`@xterm/xterm` + `addon-fit`，深色主题、字体等宽），`fit()` 后把 `cols/rows` 放进 URL 并在 ResizeObserver 里发 resize；base64 ↔ Uint8Array（`TextDecoder/TextEncoder` 处理 UTF-8 分片，用 xterm 的 `write(Uint8Array)`）；顶部工具条：连接名、状态（连接中/已连接/已断开/错误）、重连、断开；错误消息中文显示（认证失败、指纹未信任等）。

## 6. 文件传输（SFTP 服务端中转）

### 6.1 目录浏览与操作（均先按 §4 建连/指纹校验）

| 方法与路径 | 请求 | 响应/行为 |
|---|---|---|
| `GET /api/ssh/connections/{id}/fs?path=` | `path` 空 = `default_dir` 或登录目录 | `{path, parent, entries:[{name,is_dir,size,mode,mtime,is_symlink}], truncated}`；目录在前、按名称不区分大小写排序；单次最多 500 条，超出 `truncated:true` |
| `POST /api/ssh/connections/{id}/fs/mkdir` | `{path, dir?}` | 202 新建目录，返回 `{path}` |
| `POST /api/ssh/connections/{id}/fs/rename` | `{from, to}` | `{ok:true}`；目标存在 409 |
| `POST /api/ssh/connections/{id}/fs/delete` | `{paths:[...], recursive?}` | `{ok:true}`；目录需 `recursive:true` |
| `POST /api/ssh/connections/{id}/fs/upload?path=<dir>&name=<file>` | 二进制流 body，`Content-Length`，查询参数 `overwrite=1` 可选 | 201 `{"path":"<dir>/<file>","size":N}`；目标存在且无 overwrite → 409 `{error:"目标已存在", code:"exists"}`；流式写入，失败删除半成品 |
| `GET /api/ssh/connections/{id}/fs/download?path=<file>` | — | `200` 流式响应，`Content-Disposition: attachment; filename*=UTF-8''...`，`Content-Length`（已知时），`X-Content-Type-Options: nosniff`；只允许普通文件（目录 → 400） |
| `GET /api/ssh/connections/{id}/fs/stat?path=` | — | `{exists, is_dir, size, mode, mtime}` |

- 上传大文件走流式（不落本地临时盘，直接写远端 SFTP 文件）；带 `X-Transfer-Id` 响应头/查询参数以便 SSE 关联进度？——**约定**：上传/下载本身同步完成，不产生 `ssh_transfers` 记录也不发 SSE（进度由浏览器 fetch reader 统计 `Content-Length` 显示）；`ssh_transfers` 表只记录**设备↔设备**传输和后台任务。浏览器上传进度前端用 `XMLHttpRequest.upload.onprogress`（fetch 无上传进度）；下载用 fetch + ReadableStream 写盘（或 `a[download]` 直连）。
- 所有路径参数 `path` 为空串时用连接 `default_dir`；返回的 `path` 为服务端规范化的绝对路径。

### 6.2 设备 ↔ 设备传输

- 请求：`POST /api/ssh/transfers`
  ```json
  {"src_connection_id": 1, "src_path": "/data/a", "dst_connection_id": 2, "dst_path": "/backup/a",
   "mode": "copy"|"move", "overwrite": false, "trust_src_host_key": false, "trust_dst_host_key": false}
  ```
  - `src_connection_id`/`dst_connection_id` 必须存在且有**已保存凭据**（`has_secret=true`）；否则 400 `{"error":"设备间传输需要已保存凭据的连接"}`。两边为同一连接且 `src_path==dst_path` → 400。目标已存在且 `overwrite=false` → 409 `code:"exists"`（在启动任务前同步探测）。
  - 响应 `202` `{"transfer_id": 7, "status": "running", "kind": "file"|"dir"}`；同源同目标同路径已有 running 任务 → 409 `{"error":"相同传输正在进行中"}`；全局并发上限 2（超出 409/429，**约定** 429 `{"error":"传输任务过多"}`）。
  - 主机指纹校验同 §4（`trust_src_host_key`/`trust_dst_host_key` 对应首次信任；mismatch 一律 409 阻断）。
- 执行（`internal/sshclient` 传输 Manager，后台 goroutine，`context` 可取消）：
  - 源/目标各建一条 SSH+SFTP 连接；`mode=copy`：文件用 `src.Open`→`dst.OpenFile(O_WRONLY|O_CREATE|O_TRUNC 或 O_EXCL)` 流式 `io.CopyBuffer`（缓冲 32KB），带字节计数与进度节流；目录递归：先 `dst.MkdirAll`，再逐项复制（目录深度/符号链接：**不跟随符号链接**，记录为普通文件或跳过？——**约定**：符号链接跳过并在结果 error/warning 里注明；遇到读失败 → 任务 failed）。
  - 冲突：递归中目标文件存在：`overwrite=false` → 任务 failed（`目标已存在: ...`）；`overwrite=true` 覆盖。
  - `mode=move`：仅**同一连接内**重命名走 `SFTP Rename`（原子）；跨连接 move = copy 全部成功后删除源（文件删源文件、目录递归删源目录）；copy 中途失败/取消绝不会删源。
  - 进度更新：每 32KB 累加；SSE 节流：距上次广播 ≥ 250ms 或进度百分比变化 ≥1% 或任务进入终态时广播 `notify.EventSSHTransfer`（payload：`{"transfer_id":N,"status":"running|done|failed|canceled","total_bytes":..,"transferred_bytes":..,"error":"","finished_at":..}`），同时更新 DB；终态也发站内通知？——**约定**：不发站内通知（避免成功也刷屏），仅 SSE。
- 查询与控制：
  - `GET /api/ssh/transfers?limit=20` → `{"transfers":[...]}`（按 id 降序，字段含 §3 表全部 + `src_connection_name`/`dst_connection_name` 方便显示）；
  - `POST /api/ssh/transfers/{id}/cancel` → `{"ok":true}`（仅 running 可取消，否则 409 `{"error":"任务已结束"}`）；
  - `DELETE /api/ssh/transfers/{id}` → 删除已结束记录（running → 409）；
  - 服务启动时把所有 `status='running'` 的历史记录标 `failed`，`error='服务重启，传输中断'`。
- 前端 `TransfersBar`：监听 SSE `ssh_transfer` 更新列表；显示方向图标、进度条、字节/总数、取消/清除；完成/失败 Toast 提示。

## 7. 前端界面

- **登录门**（`App.tsx` 顶层）：启动先 `GET /api/auth/status`：
  - `setup_required` → `LoginView` 设置模式（两次输入、最少 8 位）；
  - `!authenticated` → 登录模式；
  - `authenticated` → 正常主界面（`unlocked:false` 时 SSH 操作触发 423 → 弹登录对话框“解锁”：复用 `POST /api/auth/login`，成功后 KEK 恢复、已有会话续期）。
  - 401 全局拦截（`client.ts` 的 `request()` 加 `onUnauthorized` 回调）→ 回登录页。
  - 顶栏显示登出按钮；设置页增加“修改密码”（旧密码 + 新密码两次；成功后其它会话被吊销）和“修改密码后凭据重新加密”提示；登录页/设置页一行明文 HTTP 提示。
- **导航**：Sidebar 新增“SSH”视图（`ViewKey='ssh'`，图标 `Terminal`，label `SSH`），移动端进“更多”面板。
- **SshView**：顶部三个 tab——“终端”“文件”“连接”。连接通过 `?tab=...&conn=<id>` 状态切到终端/文件页。无连接时显示引导“新建连接”（可关联已发现设备，预填 host/port/用户名）。
- **ConnectionsTab**：连接卡片/表（名称、关联设备或 host、用户名、凭据类型徽标“已保存密码/已保存私钥（ed25519）/未保存”、指纹状态）、操作：打开终端、文件、测试连接（显示延迟/服务端版本）、编辑、删除。新建/编辑 `ConnectionDialog`：关联设备下拉（全部设备，显示名称/IP/在线；选设备自动填 host/port）、名称、host、port、用户名、认证方式（密码/私钥：textarea 粘贴私钥 + 可选口令）、不保存凭据选项、默认目录、备注。
- **TerminalTab**：xterm 渲染，顶部连接选择器 + 状态 + 重连/断开；打开前若 `host_key` 未信任或变化 → 统一指纹确认对话框（显示目标、算法、`SHA256:...`，按钮“信任并继续”/“取消”；mismatch 用红色警告文案）。未保存凭据的连接先弹凭据对话框 → `terminal/prepare` → WS。
- **FilesTab**：双栏文件管理器：
  - 左栏 = 来源，右栏 = 目标；每栏顶部一个“位置选择”：`本机（浏览器）` 或某连接；远程栏显示路径面包屑 + 刷新 + 新建文件夹；列表：图标、名称、大小、时间、操作（下载/重命名/删除/作为目标）。“本机”栏显示本地已选文件列表。
  - 操作区：左→右“上传”（本机→设备）/“复制到右侧”/“移动到右侧”（设备→设备，`POST /api/ssh/transfers`，下面显示传输进度条）；右栏文件“下载”（设备→浏览器，fetch 流写盘显示进度）。
  - 上传：多选文件逐个 XHR 上传（进度条、取消）；覆盖已存在弹确认（overwrite=1 重传）。
  - 设备间传输受限于已保存凭据连接（否则按钮禁用并提示）；进度由 SSE `ssh_transfer` 更新，`TransfersBar` 固定在页面底部/顶部状态区也可在“文件”tab 下方常驻显示最近任务，可取消/清除。
  - 移动端：双栏改为上下堆叠，操作按钮保持可用，360px 无横向溢出。
- **入口联动**：设备列表行/卡片菜单加“SSH”（有该设备连接 → 直达 `SshView` 文件 tab 或终端；无 → 打开新建连接对话框并预填 device_id 与 host）；ServicesView 的 SSH 项“打开终端”（有连接直达，无则新建预填）。

## 8. 测试策略

- **auth 单测**（`internal/auth`）：哈希/校验、Argon2id 参数、KEK 派生与 AES-GCM 往返、Vault 锁定/解锁、限速器。
- **store 单测**：迁移 0015（v14→v15 原地升级、幂等、`PRAGMA foreign_key_check`）、auth_users/sessions CRUD、ssh_connections/transfers CRUD、running→failed 重启恢复。
- **sshclient 单测**：`EffectiveHost`、私钥解析（无口令/带口令/非法）、指纹回调、用进程内 `x/crypto/ssh` 测试服务端 + `pkg/sftp` 的 `NewServer`（临时目录 fs）测 SFTP 列目录/上传/下载/复制/递归/冲突/取消。
- **api 测试**：
  - 现有测试：`newTestServer` 设 `AuthDisabled:true`，其余用例不改。
  - auth 测试（启用态）：setup/login/status/logout/password、401/403/423/429、Cookie 属性、CSRF 头、SSE/WS 未登录拒绝。
  - ssh connections CRUD、test、host-key、terminal/prepare、文件 API（含上传 409/overwrite、下载头）、transfers（409/429/取消/完成后查询）、SSE 事件。
  - 终端 WS 测试：进程内 SSH 服务端（`ssh.ServerConn` 的 session channel 回显数据），验证 ready/data/resize/exit 帧。
- **前端**：`tsc -b`/`npm run build` 通过；Playwright 冒烟（可用 mock 或真实后端 + 进程内 SSH server）：登录页 → SSH 连接 CRUD → 终端打开看到输出 → 双栏上传下载；360px 移动端无溢出。
- **回归**：`go vet ./...`、`go test ./...` 全通过。
- **部署验证**：x99 重建 `lantern:latest` 并重启 18080；首次打开由主人自己设置管理员密码（**绝不把密码写进文档/记忆**）；对 x99 本机（192.168.1.59 或 tailnet 地址）实测登录/终端/上传下载/设备↔设备传输（无第二台目标时可用本机两个连接互传模拟）。
