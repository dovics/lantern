# LANtern — Phase 3 后端实现笔记

> 2026-12-26 · 分支 `lantern-dev/p3-backend` · 范围：ARP 安全被动检测（A）、公网暴露自检（B）、事件 webhook 出口（C）。仅 Go 后端、迁移、docs/README/compose；**不改 `web/`**，前端按本文档契约对接。
>
> 不改 `docs/product.md`、`docs/tech-stack.md`、`docs/roadmap.md`。Phase 1/2 笔记见 `phase1-core-notes.md`、`phase1-upnp-notes.md`、`phase2-notes.md`。

## 1. 代码结构

- `internal/security/`（新包）：
  - `service.go`：`security.Service`（Options/New/Start/Stop）。被动 ARP 观察器（IP↔MAC 滑动窗口、冷却去重、网关 MAC 基线、NTF_ROUTER 伪造路由器检测）、`security_events` 读写、站内通知（kind=`security`）与 SSE `security` 事件广播、`Status()`、`AcceptGateway()`、`AckEvent()/AckAll()`、`Events()`。
  - `exposure.go`：暴露自检。`/proc/net/{tcp,tcp6,udp,udp6}` 解析（`ParseProcNet`/`ReadProcListeners`）、UPnP 映射评估（`evaluateMappings`）、风险评分（`scoreExposure`）、本机通配监听清单、可选 `LANTERN_EXPOSURE_PROBE_URL` 探测、快照持久化（settings `security.exposure.latest`）。
- `internal/webhook/`（新包）：
  - `webhook.go`：`webhook.Service`（订阅 `notify.Center` → `MapEvent` → 有界队列 → 异步 POST → 重试退避）、HMAC 签名、CRUD 校验、`Test()`、投递记录。
- `internal/store/migrations/0007_phase3_security_webhooks.sql`：见 §2。
- `internal/store/security.go` / `webhooks.go`：`security_events`、`webhooks`、`webhook_deliveries`、暴露快照 settings 的 CRUD；`NotificationKindValid` 增加 `security`。
- `internal/notify/notify.go`：新增 `EventSecurity = "security"`。
- `internal/scanner/neighbor.go` / `netlink_linux.go`：已有 `NeighborEntry.IsRouter`（来自 netlink `NTF_ROUTER` 0x80，/proc 回退时恒为 false），Phase 3 直接使用，无需改动。
- `internal/monitor/`：`Options.Security`（接口 `SecurityObserver{ObserveNeighbors, ObserveIPMAC}`）；探活轮（`probe.go`）与发现扫描（`service.go` `runScan` 邻居阶段、`resolveIPsToMACs` 两处邻居重读）调用 `ObserveNeighbors`；ARP 扫描观察、`ingest()`（含 mDNS/SSDP 合并出的设备与在线设备）与 `applyConfirm()`（探活确认）调用 `ObserveIPMAC`。另外：设备 SSE 广播的 `reason` 细化——`online`/`offline`/`create`/`update`/`ip_change`（`ingest` 中仅 IP 变化时的补发与 tailnet 同步中的 IP 变化补发为 `ip_change`；原有 online/offline/create/update 不变）。
- `internal/upnp/service.go`：新增 SSE `upnp` action=`degraded`（首次进入表满/写入失败降级时广播，`markTableFull` 与 `reconcileLocked` 各一处，仅在从非降级→降级时广播）。
- `internal/api/security.go`（新文件）：§6、§7 全部路由；`Options.Security`、`Options.Webhooks`（nil 时 503，`GET /api/webhooks/events` 仍可用）；`/api/system` 增加可选 `security` 摘要（§8）。
- `internal/config/config.go`：Phase 3 环境变量（§3）。
- `cmd/lantern/main.go`：构造 `security.Service`（`security.Options{GatewayIP, SelfIP, SelfMAC, ReadNeighbors, ExposureProbeURL}`）传给 `monitor.Options.Security`，并通过 `upnpAdapter`（`security.UPnPProvider` 接口，避免 security 反向依赖 upnp）接入 `upnp.Service.List`/`PublicIP`；构造 `webhook.Service`；`Start`/`Stop` 与其它服务一并优雅停止；版本号 `0.3.0-phase3`。
- 文档/部署：`docs/phase3-notes.md`（本文）、`README.md`、`docker-compose.yml`。

## 2. 数据模型与迁移 `0007_phase3_security_webhooks.sql`

不改 0001–0006。既有库（v6）打开时自动升级，新表为空，重开幂等。

- `security_events(id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, kind TEXT NOT NULL, severity TEXT NOT NULL, ip TEXT NOT NULL DEFAULT '', mac TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '', meta TEXT NOT NULL DEFAULT '{}', acked_at INTEGER)`；索引 `(ts DESC)`、`(kind, ts DESC)`、`(severity, ts DESC)`。`acked_at` 为 NULL 表示未确认。保留 30 天（`Start` 时清理 `ts < now-30d`）。`meta` 为 JSON 字符串（如 `{"ip":"..","old_mac":"..","new_mac":"..","macs":[..],"source":".."}`）。
- `webhooks(id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, url TEXT NOT NULL, secret TEXT NOT NULL DEFAULT '', events TEXT NOT NULL DEFAULT '[]', enabled INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT 0, last_status INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '', last_delivery_at INTEGER NOT NULL DEFAULT 0, fail_count INTEGER NOT NULL DEFAULT 0, next_retry_at INTEGER NOT NULL DEFAULT 0)`。`events` 为 JSON 数组；`[]` 或含 `*` 表示全部；`secret` 明文存库、**API 永不返回明文**。
- `webhook_deliveries(id INTEGER PRIMARY KEY AUTOINCREMENT, webhook_id INTEGER NOT NULL REFERENCES webhooks(id) ON DELETE CASCADE, delivery_id TEXT, event TEXT, attempt INTEGER, status INTEGER, ok INTEGER, duration_ms REAL, error TEXT, created_at INTEGER)`；索引 `(webhook_id, created_at DESC)`、`(created_at)`。删除 webhook 级联删除记录；保留 7 天（`PurgeOldDeliveries`）。
- 网关 MAC 基线与暴露快照存 `settings` 表：
  - `security.gateway.ip`（网关 IP）
  - `security.gateway.baseline_mac`（基线 MAC）、`security.gateway.baseline_at`（基线写入时间 unix 秒）
  - `security.gateway.current_mac`（最近一次观察到的网关 MAC）
  - `security.exposure.latest`（最近一次暴露自检 JSON 快照）
- 单测 `TestMigration0007UpgradesV6DBWithData`：带设备/通知/（先建 0007 数据再回滚到 v6）→ 升级到 v7 → 旧数据完整、新表可读写、外键检查通过、级联删除正常、重开幂等。原有迁移测试的 schema version 断言更新为 7。

## 3. 配置环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `LANTERN_WEBHOOK_TIMEOUT` | `5s` | 单次 webhook 投递 HTTP 超时（钳制 1s–30s） |
| `LANTERN_WEBHOOK_QUEUE` | `256` | 异步投递队列容量（16–4096；满时丢弃新事件并计数/日志，不阻塞主流程） |
| `LANTERN_WEBHOOK_RETRY` | `10s,60s,300s` | 失败重试退避序列（逗号分隔 Go duration，最多 6 项；`0`/`off`/`none` 关闭重试） |
| `LANTERN_EXPOSURE_PROBE_URL` | 空 | 可选：配置后暴露自检会 GET 该 URL（超时 3s、不跟随重定向、body 最多 8KB，读 `<title>`）填入 `probe{url,status,title,error,checked_at}`；**默认空=不发任何外网请求** |

非法值回退默认并在启动日志 / `config.Warnings` 警告。ARP 检测阈值（窗口 10 分钟、冷却 30 分钟、冲突最小次数 2、多 IP 阈值 3、保留 30 天）为代码内常量（`internal/security/service.go` 默认值），**不提供环境变量**。compose 默认即可，无需新增变量。

## 4. ARP 安全被动检测（A）

> 纯被动：只在读取邻居表 / 收到发现结果 / 设备探活确认时检查，**不主动发送任何探测包**。

### 4.1 输入来源（monitor 喂入）
- 每轮探活 `runProbeRound` 读取邻居表后：`ObserveNeighbors(entries)`（`NTF_ROUTER` 标志来自 netlink；/proc 回退无该标志）。
- 发现扫描 `runScan`：邻居阶段与 `resolveIPsToMACs` 两处重读邻居表同样喂入；ARP 扫描结果逐条 `ObserveIPMAC(ip, mac, "arp")`。
- `ingest()` 接收的观察（邻居、ARP、mDNS/SSDP 合并出的设备）→ `ObserveIPMAC(ip, mac, source)`；`applyConfirm()`（探活确认）→ `ObserveIPMAC(ip, mac, "probe")`。
- `Start` 时若 `ReadNeighbors` 已接线（main 中为 `scanner.NewNeighborTable().Read(iface.Name)`），立即读一次邻居表作为首笔观察（写入网关基线）。
- 过滤：非法 IP（`scanner.IsIgnoredIPv4`：0/8、127/8、169.254/16、≥224）、全零/广播/多播 MAC、自身（`SelfIP`+`SelfMAC`）、`INCOMPLETE`/`FAILED` 邻居状态。自身接口 IP 的网关私有地址不受影响（网关不是本机）。
- 所有内存映射（`byIP`、`byMAC`、`cooldown`）受 `sync.Mutex` 保护；每次观察顺带按窗口/冷却清理（最多每窗口一次全量清扫），长期运行不无限增长。DB 写入与通知在锁内执行（写入带超时 context；通知用 3s 超时），观察本身为内存操作，不阻塞主循环。
### 4.2 检测规则与阈值
- **`ip_conflict`（medium）**：同一 IP 在 10 分钟窗口内出现 **≥2 个不同 MAC，且每个 MAC 在窗口内各被看到 ≥2 次**（单次离群/伪造包不告警）。触发时 `meta={"ip","macs":[排序后全部候选],"old_mac":首个,"new_mac":最后一个,"source"}`，`ip` 为该 IP，`mac` 为 `new_mac`；detail/title 含两个 MAC。**去重冷却 30 分钟**（键 `ip_conflict|<ip>|<macA>|<macB>`，MAC 排序后组对）；同 IP 不同 MAC 对可单独告警。同一 MAC 重复观察永不告警。
- **`multi_ip`（info）**：同一 MAC 在窗口内出现在 **>3 个不同 IP** 时，在首次跨过阈值（第 4 个 IP）时记录一条 info 观察（冷却 30 分钟，键 `multi_ip|<mac>`）；不站内通知、不告警（2–3 个 IP 属正常现象，不记录）。作为观察记录供前端“观察/事件”列表展示。
- **`arp_anomaly`（low）**：同一 MAC 在窗口内出现在 **>5 个不同 IP**（`MultiIPMax+2`）时，在第 6 个 IP 出现时记录 low 事件（键 `arp_anomaly|<mac>`，冷却 30 分钟）；不单独站内通知（low 级仅在事件流与 `Status` 风险中体现）。`Status` 的 risk 会因未确认的 low 事件变为 `low`。
- **`gateway_mac_changed`（high）**：
  - 网关 IP 来源：`Options.GatewayIP`（接口默认网关）；为空时用邻居表中首个带 `NTF_ROUTER` 标志的邻居 IP。
  - 首次观察到网关 IP 的 MAC：写入基线（settings `security.gateway.ip`/`baseline_mac`/`baseline_at`/`current_mac`），**不告警**；基线跨重启持久化（`Start` 时加载）。
  - 后续网关 IP 的 MAC 与基线不同，且与上次观察到的当前 MAC 不同 → `gateway_mac_changed`（high）：标题 `网关 MAC 变化：<旧基线> → <新 MAC>`，detail 提示检查路由器更换或 ARP 欺骗，`meta={"ip","old_mac","new_mac","source"}`，`mac` 为新 MAC；冷却 30 分钟（键 `gateway_mac_changed|<gwIP>`）。同 IP 状态变为 `mac_matches=false`，`Status` 保持 `risk=high`、`ok=false` 直到 accept。
  - `POST /api/security/gateway/accept`：把当前观察到的网关 MAC 写为新基线（更新 `baseline_mac`/`baseline_at`/`current_mac`），记录 `accepted_gateway`（info，`meta={"ip","old_mac","new_mac"}`），自动确认所有未确认的 `gateway_mac_changed` 事件并重置该冷却；返回最新 status。当前 MAC 为空时不做变更直接返回 status。
- **`rogue_router`（medium）**：邻居表条目带 `NTF_ROUTER` 标志（netlink `nflags & 0x80`；`/proc/net/arp` 回退时未知，不检测）且该 IP 不是网关 IP、该 MAC 不是基线/当前网关 MAC → `rogue_router`（medium），`meta={"ip","mac","gateway_ip","gateway_mac"}`；同一 MAC 冷却 30 分钟（键 `rogue_router|<mac>`）。
- 窗口过期：`byIP`/`byMAC` 中超过 10 分钟未再出现的 MAC/IP 条目自动过期，旧 MAC 不再参与冲突判定（仅当前仍活跃的多个 MAC 才会告警）。

### 4.3 事件记录、通知与 SSE
- 事件写入 `security_events`（`ts`、`kind`、`severity`、`ip`、`mac`、`detail`、`meta` JSON）；除 `multi_ip`、`accepted_gateway`（info）外均发站内通知 `kind="security"`（标题如 `疑似 IP 冲突：192.168.1.89 出现多个 MAC（00:.. 与 aa:..）`、`网关 MAC 变化：旧 → 新`、`发现非网关设备声称路由器`、`ARP 表异常：同一 MAC 对应大量 IP`），`device_id` 为空。
- SSE：`notify.EventSecurity = "security"`，`/api/events` 以 `event: security` 发送，data 为 `{"type":"security","payload":{"id":..,"kind":"ip_conflict|gateway_mac_changed|rogue_router|arp_anomaly|multi_ip|accepted_gateway|exposure_risk_changed","severity":"..","ip":"..","mac":"..","title":"..","detail":"..","meta":{...},"ts":..,"at":..},"at":..}`。`exposure_risk_changed` 只在本次检查结果风险级别相对上一次持久化快照（或进程内上次结果）发生变化时广播（`payload` 另含 `prev_risk`、`risk`、`score`），不写入 `security_events` 表。
- 事件保留 30 天（`Start` 时 `PurgeSecurityEventsBefore(now-30d)`）。
- `severity`：`info|low|medium|high`。`Status` 风险推导：近 24 小时未确认事件中 high→high、medium→medium、low→low；`gateway.mac_matches=false` 也强制 high；再与 exposure 的 `summary.risk` 取较高者。`ok = risk != "high"`。`unacked_high` 为全时段未确认 high 事件数。

## 5. 公网暴露自检（B）

- 数据来源：
  - **UPnP 映射**：经 `security.UPnPProvider`（main 中 `upnpAdapter`）调用 `upnp.Service.List(ctx)`（8s 超时，内部自带 20s 上限）。UPnP 未启用/为 nil：`upnp_available=false`，`reason="UPnP 未启用，仅检查本机监听端口"`，`notes` 追加说明；路由器不可达：`upnp_available=false`，`reason` 为路由器错误，`list.Mappings` 中的台账映射（自有）仍参与评估。
  - **公网 IP**：`upnp.Service.PublicIP`（缓存基线，不主动发请求）。
  - **本机监听**：解析 `/proc/net/tcp`、`tcp6`（状态 `0A` LISTEN）与 `udp`、`udp6`（状态 `07` bound）。IPv4 地址按小端 8 hex 解析；IPv6 按 4 组 32-bit 主机序解析（与 `metrics/ipv6` 相同的字节序处理），`::ffff:a.b.c.d` 归一化为 IPv4，回环/多播/link-local 过滤；`0.0.0.0` 与 `::` 为通配。去重后按 port→proto→bind 排序。host 网络下即宿主监听；不取进程名。
  - **本机 IPv4 集合**：所有非回环接口 IPv4 + `SelfIP`（可注入 `LocalIPs` 供测试）。
- 每条映射评估字段：`protocol`(TCP/UDP)、`external_port`、`internal_ip`、`internal_port`、`description`（原始描述）、`owned`、`listening`、`deletable`、`tool_owned`、`risk`、`notes`（数组，恒为 `[]` 不为 null）、`recommendation`。
  - `listening`：仅当 `internal_ip` 属于本机 IPv4 集合，且存在同协议、同 `internal_port` 的监听套接字绑定 `0.0.0.0`、`::` 或该 `internal_ip`。内部目标不是本机 → `listening=false` 并在 notes 注明“内部目标不是本机（IP），本机无法确认其监听状态”；目标不是本机**不**因此升级风险。
  - `tool_owned`：描述（小写）含 `tailscale|zerotier|zero tier|wireguard|openvpn|syncthing|frp|ngrok` 之一。
  - 风险规则（优先级从高到低）：
    1. 外部端口在**敏感端口表** → `high`：`21,22,23,25,80,111,135,139,443,445,1433,2049,2375,2376,3306,3389,5432,5900,6379,8080,8443,9200,11211,27017,3999`。notes 注明端口/服务，推荐语“公网暴露 <服务> 端口风险高：如非必要请删除该映射，或限制来源 IP/启用认证”。
    2. 外部端口在**中等端口表** → `medium`：`53,3000,5000,8000,9000,10000,32400`。
    3. 目标为本机但 `listening=false`（失效映射）→ 至少 `medium`（notes 注明可能已失效仍占外部端口，推荐清理）。
    4. 外部端口越界（≤0 或 >65535）→ `medium`。
    5. 其余（包括 P2P 工具自动穿透映射在非敏感端口）→ `low`；tool_owned 的 low 映射 `recommendation=""`，notes 含“Tailscale/ZeroTier 自动穿透映射”。
- 本机监听清单 `local_listeners`：只列出通配绑定（`0.0.0.0` 或 `::`）的套接字，`{"proto":"tcp|udp","bind":"0.0.0.0|::","port":22,"sensitive":true|false,"service":"ssh|..","note":"本机监听，是否公网可达取决于光猫端口映射/DMZ"}`（非敏感端口 `service=""`、`note=""`）。敏感本机端口表：`21,22,23,25,80,111,135,139,443,445,1433,2049,2080,2375,2376,3306,3389,3999,5432,5900,6379,8080,8443,9200,11211,18080,27017`。
- `vm`：`{"upnp_entries":映射总数,"exposed_entries":映射总数,"high_risk":high 条数,"medium_risk":medium 条数,"tool_owned":tool_owned 条数}`。
- `summary`：`{"risk":"none|low|medium|high","score":0..100,"exposed_mappings":映射总数,"high_risk":N,"sensitive_local_ports":[升序去重 int],"recommendations":[...]}`。
  - 评分：每条映射 high=40、medium=15、low=2（含 tool_owned low），合计后封顶 100；无映射 0。阈值：`score>=60`→high，`>=25`→medium，`>0`→low，`0`→none。
  - `recommendations`：恒含“公网无需访问的服务请不要保留映射”；按情况追加高风险映射、未监听/管理类映射、P2P 工具映射、本机敏感通配监听提示。
- `notes`：恒含“本自检基于 x99 本地视角（UPnP 映射 + 本机监听端口），无法从公网侧验证运营商/光猫防火墙是否放行；如提供外部回调验证可另行扩展”；存在通配监听时追加监听计数说明；UPnP 不可用时追加原因说明。
- `checked_at`：采集时刻（服务时钟 unix 秒）；`available` 恒 true（采集本身总能给出本机视角），仅 `reason` 说明降级原因。
- `probe`（可选，仅当配置 `LANTERN_EXPOSURE_PROBE_URL` 时出现）：`{"url","status","title","error","checked_at"}`，GET 超时 3s、不跟随重定向、body 最多 8KB 提取 `<title>`；失败不使检查失败，只填 `error`。
- 缓存/持久化：每次检查把整份快照 JSON 写入 settings `security.exposure.latest`；`GET /api/security/exposure` 返回最新快照，从未检查过时当场检查一次（无周期循环，启动后延迟 6s 自动执行首次检查，避免阻塞启动并等 UPnP 初始发现完成）。`POST /api/security/exposure/check` 同步重查（总超时 10s）并返回 200 新快照。无外网请求（除可选 probe URL）。

## 6. API 契约（精确字段）

所有新路由在 `security.Service`/`webhook.Service` 未注入时返回 503 `{"error":"security 服务未启用"}` / `{"error":"webhook 服务未启用"}`（例外：`GET /api/webhooks/events` 无需服务，始终 200）。

### 6.1 安全事件与状态
- `GET /api/security/events?range=24h&kind=&severity=&limit=100`
  - `range` ∈ `1h|6h|24h|7d|30d`（默认 `24h`，非法 400）；`severity` ∈ `info|low|medium|high`（非法 400）；`limit` 默认 100，最大 500（`limit<=0` 或非数字 400；>500 截为 500）。`kind` 为精确匹配（任意字符串，未知 kind 返回空）。
  - 响应：
```json
{"events":[{"id":1,"ts":1798224444,"kind":"ip_conflict","severity":"medium","ip":"192.168.1.89","mac":"aa:bb:cc:dd:ee:37","detail":"IP ... 出现多个 MAC：... 与 ...","meta":{"ip":"192.168.1.89","macs":["00:..","aa:.."],"old_mac":"00:..","new_mac":"aa:.."},"acked_at":null}],
 "count":1,"from":1798138044,"to":1798224444,"by_kind":{"ip_conflict":1},"by_severity":{"medium":1}}
```
  - `events` 按 `ts DESC, id DESC`，最多 `limit` 条；`count` 为本次返回条数；`by_kind`/`by_severity` 统计 `range`+`kind`+`severity` 过滤后的**全部**事件（不受 limit 限制）；`from = to - range`，`to = now`（区间 `[from, to+1)`）；`meta` 为 JSON 对象（无效则省略）；`acked_at` 为 unix 秒或 `null`。
- `GET /api/security/status`：
```json
{"ok":true,"risk":"low",
 "gateway":{"ip":"192.168.1.1","mac":"00:e0:fc:00:00:01","baseline_mac":"00:e0:fc:00:00:01","mac_matches":true,"baseline_at":1798224356},
 "last_check_at":1798224358,"events_24h":0,"unacked_high":0,"counts_by_kind":{},
 "exposure":{"risk":"low","score":12,"checked_at":1798224362}}
```
  - `ok`=`risk!="high"`；`risk`=max(近 24h 未确认事件严重级别推导, 网关不匹配→high, 暴露缓存 risk)；`events_24h` 为近 24h 事件总数（含 info/已确认）；`counts_by_kind` 为近 24h 全部事件按 kind 计数；`unacked_high` 为全时段未确认 high 事件数；`gateway.mac` 为最近观察到的网关 MAC（未知时为空串），`mac_matches` 在任一方为空或两者相等时为 true；`exposure` 恒有（无快照为 `{"risk":"none","score":0,"checked_at":0}`）；`last_check_at` 为进程内最近一次被动检查（邻居/观察喂入）时间，重启后从 0 开始。
- `POST /api/security/gateway/accept`：无 body；返回与 `GET /api/security/status` 相同的 status（200）。
- `POST /api/security/events/{id}/ack`：确认单个事件 → 200 `{"ok":true,"id":1}`；id 非法 400；不存在 404 `{"error":"security event not found"}`；重复确认幂等。
- `POST /api/security/ack-all`：确认全部未确认事件 → 200 `{"ok":true,"updated":N}`。
- `GET /api/security/exposure`：最新快照，无则当场检查：
```json
{"available":true,"reason":"","checked_at":1798224362,"public_ip":"203.0.113.10","upnp_available":true,
 "vm":{"upnp_entries":6,"exposed_entries":6,"high_risk":0,"medium_risk":0,"tool_owned":6},
 "mappings":[{"protocol":"UDP","external_port":30399,"internal_ip":"192.168.1.59","internal_port":41641,"description":"tailscale-portmap","owned":false,"listening":true,"deletable":true,"tool_owned":true,"risk":"low","notes":["Tailscale/ZeroTier 自动穿透映射"],"recommendation":""}],
 "local_listeners":[{"proto":"tcp","bind":"0.0.0.0","port":22,"sensitive":true,"service":"ssh","note":"本机监听，是否公网可达取决于光猫端口映射/DMZ"}],
 "summary":{"risk":"low","score":12,"exposed_mappings":6,"high_risk":0,"sensitive_local_ports":[22,80,111,443,2049,2080,3389,3999,18080],"recommendations":["公网无需访问的服务请不要保留映射","..."]},
 "notes":["本自检基于 x99 本地视角（UPnP 映射 + 本机监听端口），无法从公网侧验证运营商/光猫防火墙是否放行；如提供外部回调验证可另行扩展","..."]}
```
  - 可选 `probe` 字段仅在配置 `LANTERN_EXPOSURE_PROBE_URL` 时出现。`reason` 在 UPnP 不可用时为中文原因，否则空串。`mappings`/`local_listeners`/`notes`/`summary.recommendations`/`summary.sensitive_local_ports` 恒为数组（非 null）。
- `POST /api/security/exposure/check`：同步重查（服务端总超时 10s），200 返回同结构新快照（`checked_at` 刷新）。

### 6.2 Webhook 管理
- `GET /api/webhooks` → `{"webhooks":[WebhookView...],"count":N,"available":true}`；`WebhookView` 字段：`id,name,url,events,enabled,has_secret,last_status,last_error,last_delivery_at,fail_count,created_at,updated_at`（**绝不包含 secret 明文**；`events` 恒为数组）。
- `POST /api/webhooks` body `{"name":"..","url":"http://..","secret":"optional","events":["device.online","*"],"enabled":true}`（`secret`/`events`/`enabled` 可省；`events` 空或含 `"*"`=全部；`enabled` 默认 true）→ **201** `WebhookView`。
  - 校验（400 + 中文 `error`）：`name` 非空且 ≤100 字符；`url` 合法 `http`/`https`（其他 scheme 如 `ftp`/`file`/`gopher` 拒绝）且必须有主机名（允许私网/回环地址，用于 Home Assistant/内网脚本；允许 `http://[::1]:9000/x`）；`events` 中每项必须为 `*` 或支持的事件名（未知 → `未知的事件类型: xxx`），自动去重排序；超过 20 个 → 400 `{"error":"webhook 数量已达上限（最多 20 个）","max":20}`；非法 JSON → 400。
- `PUT /api/webhooks/{id}`：部分更新 `name`/`url`/`secret`/`events`/`enabled`；**字段缺省不改**，`secret` 传 `""` 表示清除，非空则替换；校验同 POST；不存在 404 `{"error":"webhook not found"}`；成功 200 `WebhookView`（同样不返回 secret）。
- `DELETE /api/webhooks/{id}` → **204** 无 body；不存在 404。
- `POST /api/webhooks/{id}/test`：同步投递一个 `test` 事件（单次，不重试），超时 = 配置超时 + 1s → 200 `{"ok":true,"status":200,"duration_ms":1.513,"error":""}`；非 2xx/连不上/超时 `ok=false` 并带 `error`、`status`（连接失败为 0）；不存在 404。会更新该 webhook 的 `last_status/last_error/last_delivery_at` 并写一条 `webhook_deliveries` 记录（失败不增加 `fail_count`、不排重试）。
- `GET /api/webhooks/events`（无需服务）→ `{"events":[{"event":"device.online","description":"设备上线"},...]}`，共 21 项（见 §7.1）。
- `GET /api/webhooks/{id}/deliveries?limit=50` → 200 `{"deliveries":[{"id":1,"webhook_id":1,"delivery_id":"d-..","event":"test","attempt":1,"status":200,"ok":true,"duration_ms":1.5,"error":"","created_at":..}],"count":N}`（按 id 倒序，limit 默认 50 最大 500）；webhook 不存在 404。

## 7. 事件 webhook 出口（C）

### 7.1 内部 SSE → webhook 事件映射表

`webhook.Service` 作为 `notify.Center.Subscribe()` 的额外订阅者（Center 可多次订阅，每个订阅者独立 32 缓冲通道，慢订阅者丢事件不阻塞广播方；webhook 侧另有 256 容量队列与 2 个投递 worker，入队失败即丢弃并计数/日志，绝不阻塞主流程）。映射依据各服务实际广播的 `notify.Event{Type, Payload, At}`：

| 内部 SSE 事件 | 判定条件 | webhook 事件 | `data` 摘要 |
|---|---|---|---|
| `device` | `payload.device` 存在 且 `reason="online"` | `device.online` | `{id,online,reason,mac,ip,hostname,name,network,is_gateway,type}`；`device` 字段为设备对象 |
| `device` | `reason="offline"` | `device.offline` | 同上 |
| `device` | `reason="create"`（`POST /api/devices`） | `device.seen_new` | 同上 |
| `device` | `reason="ip_change"`（设备 IP 变化时的补发） | `device.ip_change` | 同上 |
| `device` | `reason="update"`（`PATCH /api/devices/{id}`） | `device.updated` | 同上 |
| `device` | `deleted_id` 或 `reason` 为空 | 不映射 | — |
| `notification` | `kind="new_device"` | `device.seen_new` | `{title,body,device_id,notification_id,created_at}` |
| `notification` | `kind="health"` 且 title 含“无法连通” | `health.gateway_down` | `{title,body,device_id}` |
| `notification` | `kind="health"` 且 title 含“已恢复” | `health.gateway_recovered` | `{title,body,device_id}` |
| `notification` | `kind="public_ip"` | 不映射（由下方 `public_ip` SSE 统一映射，避免重复） | — |
| `notification` | `read_id`/`read_all`（已读广播） | 不映射 | — |
| `public_ip` | 任意（UPnP 检测到公网 IP 变化） | `public_ip.changed` | 原 payload `{ip,prev_ip,changed_at}` |
| `upnp` | `action="created"` 或 `"overwritten"` | `upnp.created` | 原 payload（`action,mapping,...`） |
| `upnp` | `action="updated"` | `upnp.updated` | 原 payload |
| `upnp` | `action="deleted"` | `upnp.deleted` | 原 payload |
| `upnp` | `action="rebuilt"` | `upnp.rebuilt` | 原 payload（`count,mappings,reason`） |
| `upnp` | `action="degraded"`（首次进入表满/写入失败降级） | `upnp.degraded` | 原 payload（`used,capacity,reason`） |
| `security` | `kind="ip_conflict"` | `security.ip_conflict` | 原 payload（id,kind,severity,ip,mac,title,detail,meta,ts,at） |
| `security` | `kind="gateway_mac_changed"` | `security.gateway_mac_changed` | 原 payload |
| `security` | `kind="rogue_router"` | `security.rogue_router` | 原 payload |
| `security` | `kind="arp_anomaly"` | `security.arp_anomaly` | 原 payload |
| `security` | `kind="multi_ip"` | `security.multi_ip` | 原 payload |
| `security` | `kind="accepted_gateway"` | 不映射 | — |
| `security` | `kind="exposure_risk_changed"` | `exposure.risk_changed` | 原 payload（prev_risk,risk,score,title,detail,ts,at） |
| `scan` | `running=false` 且 `phase="done"` | `scan.completed` | `{scan_id,trigger,found,new,duration_ms,phase,running}` |
| `scan` | 其他阶段 / `running=true` | 不映射 | — |
| `metrics` / `heartbeat` | — | 不映射 | — |
| `POST /api/webhooks/{id}/test` | — | `test` | `{message:"LANtern webhook 测试投递",webhook:<name>,at}`（`device` 省略） |

说明：`device.online`/`device.offline` 由 monitor 的探活翻转与 tailnet 同步发送（`broadcastDeviceEvent`，`reason=online|offline`）；`device.seen_new` 可能来自 `new_device` 通知（monitor 发现新 MAC）或 `POST /api/devices` 的 `reason=create`；`device.ip_change` 由 monitor `ingest`/tailnet 同步在设备 IP 变化时的补发广播携带 `reason=ip_change`。订阅列表 `[]` 或含 `*` 匹配所有事件；不支持前缀通配（如 `security.*`），需逐个列出或 `*`。

### 7.2 投递与签名
- 异步队列：`LANTERN_WEBHOOK_QUEUE`（默认 256）容量通道 + 2 个 worker goroutine；`enqueue` 用非阻塞 `select`，满时丢弃该事件并 `log.Warn`（内存计数 `Service.Dropped()`，不暴露 API），**绝不阻塞 SSE 广播方/主流程**。收到事件时同步查询 `ListWebhooks`（SQLite，毫秒级）过滤 `enabled` 且订阅匹配的 webhook，再入队。
- HTTP POST JSON，`Content-Type: application/json`、`User-Agent: LANtern/<version>`（`main.version`，当前 `0.3.0-phase3`）、`X-Lantern-Event: <event>`、`X-Lantern-Delivery: <delivery-id>`（`d-` + 24 hex 随机，重试不变）；webhook 配置了非空 secret 时加 `X-Lantern-Signature: sha256=<hex HMAC-SHA256(secret, raw body)>`。
- body：`{"id":"<delivery-id>","event":"device.online","at":<unix 秒>,"data":{...},"device":{...}}`（`device` 仅 device.* 事件携带，其余省略）。
- 单次超时 `LANTERN_WEBHOOK_TIMEOUT`（默认 5s）。**2xx 视为成功**：更新 `last_status`、`last_delivery_at`、`last_error=""`、`fail_count=0`、`next_retry_at=0`，写一条 `webhook_deliveries`（ok=1）。**非 2xx / 3xx / 超时 / 连接失败**视为失败：`last_status` 为 HTTP 状态码（连接失败/超时为 0），`last_error` 为 `HTTP 500`、`HTTP 302 redirect not followed (Location: ...)`、`timeout after 5s: ...`、连接错误文本等，写 `webhook_deliveries`（ok=0）。
- **不跟随重定向**（`CheckRedirect` 返回 `http.ErrUseLastResponse`）：3xx 视为失败并记录 Location。SSRF 策略：允许私网/回环地址（Home Assistant 与内网脚本是主要目标），但 scheme 仅允许 `http`/`https` 且必须带主机名。
- 重试：失败后最多 3 次重试，退避序列默认 10s / 60s / 300s（`LANTERN_WEBHOOK_RETRY` 可改，`0`/`off` 关闭）。每次重试是独立 goroutine 计时后重新入队（同 `delivery-id`、`attempt` 递增），`fail_count=attempt`、`next_retry_at=now+delay` 落库；成功后清零。重试耗尽后 `fail_count=attempt`、`next_retry_at=0`、`last_error` 保留，日志 `webhook: delivery failed permanently`。**调度为进程内内存状态，重启后未完成的退避重试丢失**（投递记录与状态已落库）。`POST /api/webhooks/{id}/test` 为单次同步投递，不参与重试。
- 每次投递结果写 `webhook_deliveries`（保留 7 天，删除 webhook 级联删除）。

## 8. SSE、通知与其他接口变化

- CSV 事件：`notify.EventSecurity = "security"`；`/api/events` 以 `event: security` 发送；`data` 为 `{"type":"security","payload":{...},"at":ts}`。除 §4.3 的 ARP 事件外，暴露风险级别变化广播 `payload.kind="exposure_risk_changed"`（`severity=severityForRisk(新risk)`、`title`、`detail`、`prev_risk`、`risk`、`score`、`at`/`ts`）。webhook 服务自身不额外发 SSE。
- 通知：`notify.Center.Notify(..., "security", ...)`，`store.NotificationKindValid` 已加入 `security`；前端可按 `notify.security` 偏好开关（前端 worker 自行决定）。
- `/api/system`（`/api/status`）新增可选 `security` 字段（仅当注入 `security.Service` 或 `webhook.Service` 时出现，不做网络 I/O，只读存储状态）：
```json
"security":{"risk":"low","events_24h":0,"unacked_high":0,"gateway_mac_matches":true,"exposure_risk":"low","exposure_score":12,"webhooks_enabled":1}
```
  - `risk` 为 `/api/security/status` 的综合风险；`exposure_risk`/`exposure_score` 来自持久化暴露快照；`webhooks_enabled` 为启用中的 webhook 数。
- `upnp` SSE 新增 `action="degraded"`（向后兼容的增量 action）。设备 SSE `device` 事件新增 `reason="ip_change"`（IP 变化时的补发广播）；既有 `reason` 值不变。

## 9. 测试
- 单测（无特权、无真实网络；webhook/暴露自检测试使用 `httptest.Server`/临时目录）：
  - `internal/security/security_test.go`：IP 冲突窗口/最小次数/去重冷却/同级 MAC 不误报；邻居表喂入与 SSE 广播（notification+security）；网关基线首次写入不告警、变化告警 high、冷却、accept 恢复并 ack、接受后再次变化重新告警；基线跨重启持久化；rogue_router 与冷却；multi_ip/arp_anomaly 阈值与 info 不通知；事件查询过滤/计数/limit/meta；`Start` 首读邻居写基线且正常数据 0 事件。
  - `internal/security/exposure_test.go`：`/proc/net` IPv4/IPv6 解析（回环/多播/已建立过滤、IPv4-mapped）、listening 匹配（通配/具体 IP/非本机）、敏感端口、tool_owned、失效映射；风险评分阈值表（0/2/17/30/40/55/80/100）；UPnP nil 与 unavailable 降级；空映射 0 分；敏感本机端口；可选 probe URL（成功/失败/未配置不请求）；JSON 形状（空数组不 null）；取消 context；风险变化 SSE `exposure_risk_changed`。
  - `internal/webhook/webhook_test.go`：`MapEvent` 全部映射（含不映射项）；异步投递与头/签名/HMAC 验证/device 对象；订阅匹配 `*`/空/精确/禁用；重试退避（同 delivery_id，成功后 fail_count 清零）；重试耗尽记录；send 状态处理（200/204/400/500/302 不跟随带 Location）；超时；满队列不阻塞与丢弃计数；`Sign`；URL/事件校验；CRUD 校验与 secret 不回显/缺省不改/空串清除/上限 20；test 端点成功与失败、deliveries。
  - `internal/store/phase3_test.go`：v6→v7 带数据升级/外键/级联/重开幂等；security_events 读写/过滤/计数/ack/purge；webhooks CRUD/结果记录/deliveries/purge；暴露快照 settings 往返；`NotificationKindValid("security")`。
  - `internal/api/security_test.go`：未接入服务 503 与 events 目录仍可用；`/api/security/status`、`/api/security/events`（range/limit/severity 400、过滤与计数、meta/acked_at）、ack/ack-all、gateway accept；exposure GET/POST、`/api/system.security`；webhooks CRUD/校验/secret 不回显/PUT 部分更新/清空 secret/签名校验/deliveries/删除 204→404；SSE 收到 `event: security`。
  - `internal/monitor/security_hook_test.go`：monitor 把 ingest/applyConfirm 喂给 SecurityObserver；设备 SSE reason `online`/`ip_change`。
  - `internal/config/phase3_test.go`：Phase 3 默认值/覆盖/钳制/警告。
- `go vet ./...`、`go test ./...`（246 项通过）、`go build ./...` 通过。

## 9.1 x99 实测记录（2026-12-26，独立临时实例 18081 + 临时 DB，未触碰 18080 生产容器/卷/镜像）

> 普通用户 `user` 直接运行二进制（无 CAP_NET_RAW，monitor 降级但邻居表可读），`LANTERN_TAILSCALE=off`，真实局域网/真实 UPnP（光猫）。

- 启动后 `GET /api/security/status`：`ok=true, risk=low`（来自暴露快照；无 ARP 事件），`gateway={ip:"192.168.1.1", mac:"00:e0:fc:00:00:01", baseline_mac:"00:e0:fc:00:00:01", mac_matches:true, baseline_at:1798224356}`，`events_24h=0, unacked_high=0, counts_by_kind={}`，`exposure={risk:"low",score:12,checked_at:1798224362}`。网关基线首次写入持久化。
- `GET /api/security/events?range=24h`：`count=0, events=[], by_kind={}, by_severity={}`（真实邻居表正常数据 0 事件，无 multi_ip）。
- `GET /api/security/exposure`：`available=true, upnp_available=true, public_ip="203.0.113.10", checked_at=1798224362`；`vm={"upnp_entries":6,"exposed_entries":6,"high_risk":0,"medium_risk":0,"tool_owned":6}`；6 条映射均为 Tailscale 自动穿透（`tailscale-portmap`/`tailscale-device`，UDP 外部端口 25288/29764/14940/10001/30399/41641 → 各自内部 41641，目标多为其它 LAN 设备所以 `listening=false` 且 notes 注明“内部目标不是本机”；只有 192.168.1.59:41641 的 `listening=true, deletable=true`）；全部 `tool_owned=true, risk=low`；`summary={risk:"low",score:12,exposed_mappings:6,high_risk:0,medium_risk:0,sensitive_local_ports:[22,80,111,443,2049,2080,3389,3999,18080],recommendations:[...3 条]}`；`local_listeners` 48 条（0.0.0.0/:: 通配，如 tcp 22/80/111/443/2080/3389/18080、udp 111 等）；`notes` 2 条（本地视角声明 + 48 个通配监听说明）。
- `POST /api/security/exposure/check` → 200，`checked_at` 刷新（1798224362 → 1798224451），其余相同。
- `GET /api/system`：新增 `security={"risk":"low","events_24h":0,"unacked_high":0,"gateway_mac_matches":true,"exposure_risk":"low","exposure_score":12,"webhooks_enabled":1}`。
- Webhook（本机 `python3 http.server` 监听 `127.0.0.1:18999` 记录请求）：
  - `POST /api/webhooks` `{"name":"local-test","url":"http://127.0.0.1:18999/hook","secret":"test-secret","events":["*"]}` → 201，返回 `has_secret:true`，无 secret 明文。
  - `POST /api/webhooks/1/test` → `{"ok":true,"status":200,"duration_ms":1.513,"error":""}`；接收端收到 `POST /hook`，头 `X-Lantern-Event: test`、`X-Lantern-Delivery: d-000000000000000000000001`、`User-Agent: LANtern/0.3.0-phase3`、`Content-Type: application/json`、`X-Lantern-Signature` 与本地 HMAC-SHA256 计算一致；body `{"id":"d-...","event":"test","at":...,"data":{"at":...,"message":"LANtern webhook 测试投递","webhook":"local-test"}}`。
  - `POST /api/scan`（手动扫描，约 15.5s 完成）→ 接收端收到 `scan.completed`，data `{"duration_ms":15473,"found":15,"new":0,"phase":"done","running":false,"scan_id":2,"trigger":"manual"}`。
  - `POST /api/devices` 新增测试设备 → 收到 `device.seen_new`（data 含 mac/ip/hostname/name/online/reason=create + device 对象）；`PATCH /api/devices/9` 改备注 → 收到 `device.updated`（reason=update）。
  - 指向 `http://127.0.0.1:1/x` 的 webhook `test` → `{"ok":false,"status":0,"duration_ms":0.356,"error":"Post \"http://127.0.0.1:1/x\": dial tcp 127.0.0.1:1: connect: connection refused"}`。
  - 随后删除 webhook、停止接收端，清理临时二进制/DB/日志。
- 清理后确认：临时实例与接收端进程已退出、`/tmp/lantern-p3` 已删除；生产容器 `lantern` 仍 `Up 5 hours`，`http://127.0.0.1:18080/api/health` 返回 200（全程未停止/重启/修改生产容器、卷、镜像）。
- 未实机验证项：真实 ARP 冲突/网关 MAC 变化/rogue_router（不伪造真实 ARP 欺骗，由单测覆盖）；容器内 `docker run` 实例未跑（普通用户直跑二进制覆盖 UPnP/proc 路径；host 网络下 `/proc/net` 与 UPnP 均真实）。

## 10. 限制与未完成项
- ARP 安全为**被动观察**：只能看到内核邻居表与发现流量；短时冲突/攻击可能错过；`/proc/net/arp` 回退路径没有 `NTF_ROUTER` 标志（rogue_router 仅 netlink 可用）；容器 PID 命名空间拿不到进程名（暴露自检只到端口/服务名）；多 IP 观察为滑动窗口内存态，重启清零（事件持久化）。
- 暴露自检仅**本机视角**（UPnP 映射 + 本机监听），无法验证运营商/光猫防火墙是否放行、光猫是否另配 DMZ/端口转发；`LANTERN_EXPOSURE_PROBE_URL` 仅简单 GET 状态码/标题，默认不发外网请求；UPnP 枚举有 8s 超时（`POST /api/security/exposure/check` 总超时 10s），路由器缓慢时可能降级为台账映射。
- webhook 重试为**内存调度**，重启后未完成重试丢失；队列满时丢弃新事件（不重放、API 不暴露丢弃计数）；3xx 一律视为失败不跟随；不提供自定义请求头与 payload 模板；secret 明文存 SQLite（仅不回显 API/日志，`GET` 只给 `has_secret`）。
- `GET /api/security/status.last_check_at` 为进程内被动检查时间（重启从 0 开始）；`events_24h` 含 info 与已确认事件。
- 前端尚未对接 Phase 3（由另一 worker 按本文档契约实现）：`/api/security/*`、`/api/webhooks/*`、SSE `security` 事件、`/api/system.security`。
