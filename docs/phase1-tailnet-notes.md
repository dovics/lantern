# LANtern — Tailscale tailnet 节点发现实现笔记

> 2026-12-25 · 分支 `lantern-dev/tailnet` · 范围：Tailscale tailnet 节点发现（仅 Go 后端、compose、README/docs；不改 `web/`，前端由另一 worker 按本文档契约对接）。基于 main `8b2a30b`。

## 1. 为什么不用扫描 100.64.0.0/10

- `tailscale0` 是点对点接口（/32），每个 peer 的路由由 tailscaled 放在策略路由表里，不在常规 `ip route` 表中；对 `100.64.0.0/10` 做 ARP/邻居扫描或网段探测行不通。
- 正确来源是 tailscaled 的本地 LocalAPI：Unix socket `GET /localapi/v0/status`（HTTP over unix socket，Host 头必须是 `local-tailscaled.sock`，不需要镜像里有 tailscale 二进制，不发任何网络包）。
- 在线状态直接使用 status 里的 `Online`（Tailscale 自己维护），**不**把 tailnet 节点放进 ARP/ICMP 探活循环，也不对 `100.64.0.0/10` 发任何探测/扫描包。
- 配置：默认 socket `/var/run/tailscale/tailscaled.sock`，可用 `LANTERN_TAILSCALE_SOCKET` 覆盖；`LANTERN_TAILSCALE=auto`（默认）/`off` 关闭；`LANTERN_TAILSCALE_REFRESH` 默认 60s（钳制 10s–10m）；`LANTERN_TAILSCALE_WATCH` 默认 `on`（实时 watch-ipn-bus，见 §7）。socket 不存在/无权限时静默跳过同步，并在 capabilities 中给出原因；`degraded` 不因 Tailscale 不可用而变 true。`LANTERN_TAILSCALE=off` 或 invalid 值回退 auto 并写 config warning。

## 2. 代码结构

- `internal/tailnet/tailnet.go`：LocalAPI 客户端与解析（标准库 `net/http` + 自定义 `DialContext` 连接 unix socket，超时 2s，`Host: local-tailscaled.sock`，响应上限 8MB）。
  - `Client{SocketPath, Timeout}.Status(ctx) (*Status, error)`。
  - `ParseStatus([]byte)`：解析 tailscaled status（PascalCase 字段）→ 归一化 `Status{Version, BackendState, MagicDNSSuffix, TailnetName, TailnetStableID, Self, Peers}`。
  - `Node{ID, PublicKey, HostName, DNSName, OS, IPs, IPv4, IPv6, Online, Active, LastSeen, LastHandshake, CurAddr, Relay, Tags, ExitNode, ExitNodeOption, IsSelf}`；`IPv4` 优先取 `100.64.0.0/10`（CGNAT）地址，`IPv6` 保留首个 IPv6，`PrimaryIP()` 返回 IPv4→IPv6→首个 IP。`DNSName` 去掉尾点。
  - `HostName` 为空或为 `localhost`（部分 iOS 客户端）时，回退到 `DNSName` 首段（如 `iphone-13-pro`），再回退到节点 ID。
  - `Peer` map 按 map key 兜底 ID，按 ID 去重，按 IP（`netip.Addr.Compare`）→ hostname → ID 排序；`Self` 单独保存，不混进 `Peers`。
  - `Self.Online` 在 `BackendState == "Running"` 时恒为 true（status 里 Self 的 Online 字段可能省略）。
  - `UnavailableReason(err)` 把错误归类为中文原因（socket 不存在 / 无权限 / 连接被拒绝 / 超时 / 其它）。
- `internal/monitor/tailnet.go` + `service.go`/`probe.go`/`capabilities.go`：
  - `Options.Tailnet TailnetStatuser`（`*tailnet.Client` 满足；nil 表示未配置）、`TailnetRefresh`、`TailnetDisabled`/`TailnetDisabledReason`。
  - `Start` 时与探活循环并行启动 `tailnetLoop`：立即同步一次（仍在启动基线窗口内，不告警），之后每 `TailnetRefresh` 同步一次；`Stop` 由现有 `wg` 收尾。
  - `tailnetLoop`/`syncTailnet` 只读本地 socket，无网络开销；`syncTailnetNode` 以 `tailnet_id` 为键 upsert（复用 store 的 `InsertDeviceIfMissing` / `UpdateDeviceIdentity` / `SetOnline` / `RecordIP` / `AddDeviceEventAt`），产生 `seen`/`online`/`offline`/`ip_change` 设备历史事件与 SSE `device` 事件。
  - **首次成功同步 = 基线**（进程内 `tailnetBaselineDone`）：期间发现的节点入库但不告警；之后新出现的 peer 走 `policy.ShouldAlert("tailscale:<id>", false)` → `new_device` 通知，正文 `IP · hostname · Tailscale（OS）`，`device_id` 指向该设备。
  - 节点从 status 的 peer 表中消失（非空 peer 表中缺失）：标记离线、写 offline 事件、SSE 推送，记录保留。peer 表为空（tailscaled 刚重连）时不批量判离线。
  - 探活循环（`probe.go`）跳过 `network=tailnet` 的设备；mDNS/SSDP 的 IP 匹配、`ipKnownWithMAC`、UPnP 的 `deviceLookup` 也跳过 tailnet 设备（避免 100.x 与 LAN IP 混淆）。
  - 手动扫描 `runScan` 在 SSDP 之后新增 `tailscale` 阶段，调用 `syncTailnet`。
  - 能力：`Capabilities.Tailscale TailscaleCapability{Available, Reason, NodeCount, Tailnet}`；UPnP 同步失败/成功只更新 `tailscale` 字段，不进入 `Reasons`、不影响 `Degraded`。
- `internal/scanner/scanner.go`：`Device` 新增 `Network`（`lan`/`tailnet`，默认 `lan`）、`TailnetID`、`TailnetDNSName`、`OS`、`ExitNode`、`Tags`；`scanner.InferTailnetType(os, hostname)`（iOS/iPadOS/Android→phone；macOS/Windows/Linux/BSD/ChromeOS→computer；否则主机名启发式，兜底 computer）。
- `internal/store/migrations/0004_tailnet.sql`：重建 `devices` 表（见 §3）。
- `internal/store/devices.go`：
  - `deviceColumns` 增加 `network, tailnet_id, tailnet_dns_name, os, exit_node, tags`；`scanDevice` 读取。
  - `GetDeviceByMAC` 限定 `network='lan'`；新增 `GetDeviceByTailnetID`（`network='tailnet'`）。
  - `UpsertDevice` / `InsertDeviceIfMissing`：`Network=="tailnet"` 时要求 `TailnetID` 非空、`mac` 强制空串，冲突键 `ON CONFLICT(tailnet_id) WHERE network='tailnet'`；LAN 用 `ON CONFLICT(mac) WHERE network='lan'`。tailnet upsert 更新 `tailnet_dns_name/os/exit_node/tags`，保留用户 `name/note` 和 `type_source=manual`。
  - `DeviceIdentity` 新增 `TailnetDNSName/OS/ExitNode/Tags`，`UpdateDeviceIdentity` 合并。
  - `ListDevices` 排序：`is_gateway DESC, network ASC, ip ASC, id ASC`（LAN 在前，tailnet 在后）。
- `internal/store/store.go`：迁移执行器在单个专用连接上 `PRAGMA foreign_keys=OFF` 后开启事务执行迁移文件，提交前跑 `PRAGMA foreign_key_check`，结束后恢复 `PRAGMA foreign_keys=ON`。SQLite 在事务内忽略 foreign_keys pragma，而重建 `devices` 表需要 FK 关闭，否则子表外键会被改写指向被删除的旧表。
- `internal/api/server.go`：`/api/health` 的 `capabilities.tailscale`（来自 monitor；无 monitor 时 `available:false, reason:"monitor 未启动"`）；`/api/system` 新增 `tailscale`（`monitor.TailscaleStatus()`，monitor nil 时省略）。
- `internal/api/devices.go`：
  - `GET /api/devices`：返回 LAN + tailnet；支持 `?network=lan|tailnet` 过滤（未知值返回空列表）。
  - `DELETE`：tailnet 设备调用 `monitor.ForgetDeviceKey`（清理告警记忆，键 `tailscale:<id>`）。
  - `POST /api/devices/{id}/wol`：tailnet 设备 → **400** `{"error":"Wake-on-LAN 不支持 Tailscale / tailnet 设备（仅支持局域网设备）"}`。
  - `GET /api/devices/export?format=csv`：追加列 `network, tailnet_id, tailnet_dns_name, os, exit_node, tags`（`tags`/`services` 为 JSON 数组字符串）；JSON 导出沿用 `scanner.Device` 字段自动带上新字段。
- `internal/config/config.go`：`LANTERN_TAILSCALE`、`LANTERN_TAILSCALE_SOCKET`、`LANTERN_TAILSCALE_REFRESH`。
- `cmd/lantern/main.go`：`auto` 时构造 `tailnet.NewClient(cfg.TailscaleSocket)` 传入 monitor（socket stat 失败只记日志，同步时记录精确原因）；`off` 时 `TailnetDisabled: true` 并给出原因。
- `docker-compose.yml`：环境变量 `LANTERN_TAILSCALE=auto`、`LANTERN_TAILSCALE_SOCKET`、`LANTERN_TAILSCALE_REFRESH=60s`；卷挂载 `/var/run/tailscale:/var/run/tailscale:ro`（挂目录，未安装 Tailscale 时不会在目标处建目录；可删掉或改用 `LANTERN_TAILSCALE=off`）。
- `Dockerfile`：仅补充上述 ENV 默认值（不需要 tailscale 二进制）。

## 3. 数据模型与迁移 `0004_tailnet.sql`（后续 `0005_device_fingerprint.sql` 追加识别字段）

未修改 0001–0003。迁移重建 `devices` 表：

- 新列：`network TEXT NOT NULL DEFAULT 'lan'`、`tailnet_id TEXT NOT NULL DEFAULT ''`、`tailnet_dns_name TEXT NOT NULL DEFAULT ''`、`os TEXT NOT NULL DEFAULT ''`、`exit_node INTEGER NOT NULL DEFAULT 0`、`tags TEXT NOT NULL DEFAULT '[]'`。
- 既有行全部迁移为 `network='lan'`、`tailnet_id=''`，其余列（含用户 `name/note`、统计、服务）原样保留；自增 ID 保留。`device_events`/`device_ips`/`notifications`/`port_mappings`/`upnp_owned_mappings` 的 `device_id` 外键继续指向重建后的 `devices`（迁移期间 FK 关闭 + 迁移后 `foreign_key_check` 校验 + 单测验证级联删除与 `ON DELETE SET NULL`）。
- 唯一约束：`UNIQUE INDEX idx_devices_lan_mac ON devices(mac) WHERE network='lan'`（LAN 设备仍然 MAC 唯一）；`UNIQUE INDEX idx_devices_tailnet_id ON devices(tailnet_id) WHERE network='tailnet'`（tailnet 设备按稳定节点 ID 唯一，mac 为空串，多个 tailnet 设备可共享 `mac=''`）；`idx_devices_ip`、`idx_devices_online`、`idx_devices_network`。
- **不使用合成 MAC**：tailnet 设备 `mac` 恒为 `""`（API/CSV 可读），身份用 `tailnet_id`（Peer.ID，如 `nPeer00000000006`）；前端/调用方需以 `network` 区分。
- 迁移幂等：`schema_migrations` 记录 version 4，重开不会重跑；单测覆盖「v3 带数据+子事件/子 IP 历史/通知 → 升级 → 数据完整、FK 无违规、级联正常 → 重开幂等」。
- 设备识别整合：`0005_device_fingerprint.sql` 在 0004 之后追加 `type_reason/type_confidence/open_ports/model`（ALTER TABLE ADD COLUMN，不改 0004）；已应用 0001-0003 的库依次跑 0004→0005，已应用 0004 的库只跑 0005；单测 `TestMigration0005UpgradesTailnet0004DB` 覆盖带 LAN+tailnet 设备及子事件的 0004 库升级。
- 对已有数据卷平滑：实测用运行中容器 DB 快照（见 §5）验证升级后 9 台既有设备完整保留并新增 7 台 tailnet 设备。

## 4. 最终 API 契约（给前端 worker）

所有响应 JSON；既有字段保持不变，新字段为增量。

### 4.1 `Device` 新增字段（`GET /api/devices`、`GET /api/devices/{id}`、`PATCH` 返回、SSE `device.payload.device`、JSON 导出）

| 字段 | 类型 | 说明 |
|---|---|---|
| `network` | `"lan" \| "tailnet"` | 始终返回（旧数据为 `"lan"`）；tailnet 节点为 `"tailnet"` |
| `tailnet_id` | `string`（omitempty） | tailnet 节点稳定 ID（Peer.ID）；LAN 设备省略 |
| `tailnet_dns_name` | `string`（omitempty） | MagicDNS 名（去尾点），如 `dev-tm1604.example-tailnet.ts.net` |
| `os` | `string`（omitempty） | `linux` / `windows` / `macOS` / `iOS` / `android` 等；LAN 设备省略 |
| `exit_node` | `bool`（omitempty） | 当前是否被用作 exit node |
| `tags` | `string[]`（omitempty） | Tailscale ACL 标签，如 `["tag:server"]` |

- tailnet 设备的 `mac` 为 `""`（不是合成 MAC）；`ip` 为 100.x IPv4（首选）；`hostname` 为归一化主机名；`type` 按 OS/主机名推断（`phone`/`computer` 等，人工 PATCH `type` 仍生效并置 `type_source=manual`）；`vendor` 为空；`services` 含 `["tailscale"]`；`is_gateway=false`；`online` 来自 Tailscale `Online`；`last_seen` 为最近一次在线观测的 unix 秒（离线节点不回退）；`online_since`/`disconnects`/`uptime_seconds`/`current_uptime_seconds` 语义与 LAN 相同，由 tailnet 同步维护。
- 同机双记录：同一物理机可能在 LAN 与 tailnet 各有一条设备（`network` 不同），不合并。
- 过滤：`GET /api/devices?network=lan` / `?network=tailnet`；未知值返回空列表（`count:0`）。
- `GET /api/devices/export?format=csv` 表头：`mac,ip,hostname,name,note,vendor,type,online,is_gateway,services,first_seen,last_seen,online_since,disconnects,uptime_seconds,current_uptime_seconds,type_source,network,tailnet_id,tailnet_dns_name,os,exit_node,tags`。
- `POST /api/devices/{id}/wol`：LAN 设备同前；tailnet 设备 **400** `{"error":"Wake-on-LAN 不支持 Tailscale / tailnet 设备（仅支持局域网设备）"}`。

### 4.2 `capabilities.tailscale`（`/api/health` 与 `/api/system` 的 `capabilities`）

```jsonc
"tailscale": {
  "available": true,
  "reason": "",            // 不可用时给出中文原因：socket 不存在/无权限/未运行/配置禁用/尚未同步/未连接(BackendState=...)
  "node_count": 7,         // tailnet peer 数（不含本机 Self）
  "tailnet": "example-tailnet.ts.net" // MagicDNS 后缀，未知时省略
}
```

- 不可用时**不会**让 `capabilities.degraded` 为 true，也**不会**出现在 `capabilities.reasons`。前端可把它做成可选增强的状态行（不是降级警告）。

### 4.3 `/api/system`（= `/api/status`）的 `tailscale`

```jsonc
"tailscale": {
  "available": true,
  "reason": "",                  // 不可用原因（同上）
  "backend_state": "Running",    // tailscaled BackendState
  "self_ip": "100.64.0.101",    // 本机 tailnet IP（本机不在 device 列表里）
  "self_hostname": "lantern-host",
  "self_dns_name": "lantern-host.example-tailnet.ts.net",
  "tailnet": "example-tailnet.ts.net",
  "tailnet_name": "example@example.com",
  "magic_dns_suffix": "example-tailnet.ts.net",
  "peer_count": 7,
  "online_count": 6,
  "last_sync_at": 1798188725,    // unix 秒，上次成功同步；失败时保留上次成功值
  "error": "",                   // 最近错误原文（可用时省略）
  "refresh_interval_sec": 60
}
```

- monitor 未启动时 `/api/system` 不含 `tailscale` 字段。不可用时仍返回其余字段（可能为上次成功值）。

### 4.4 扫描阶段与 SSE

- `GET /api/scan/status` 的 `phase` 新增值 `"tailscale"`（与设备识别整合后完整顺序：`neighbor → arp → mdns → ssdp → tailscale → classify → done`；`classify` 是 LAN 设备识别/fingerprint 阶段，会跳过 tailnet 设备）。SSE `scan` 事件 `payload.phase` 同步出现 `"tailscale"`（`{scan_id, running:true, trigger, phase:"tailscale"}`）。前端 `SCAN_PHASE_LABELS` / `SCAN_PHASES` 建议加 `tailscale: 'Tailscale 同步'`。
- SSE `device` 事件沿用既有结构 `{id, online, device:<完整 Device>, reason?}`：
  - tailnet 新节点首次出现且在线：reason=`online`（同时写 `seen` 与 `online` 设备历史事件）；新建但离线：无 reason 的 device 事件（created）。
  - tailnet 节点上线/下线：reason=`online`/`offline`；IP 变更后发 device 事件；用 `device.network === "tailnet"` 区分。
  - 删除：`{deleted_id}`。
- SSE `notification` 事件：新加入 tailnet 的节点发 `new_device`，`title:"发现新设备"`，`body:"<ip> · <hostname> · Tailscale（<os>）"`，`device_id` 指向该设备；启动首轮基线期内的节点不告警。

### 4.5 前端建议的最小适配

- `Device` 类型加 `network: 'lan' | 'tailnet'`、`tailnet_id?`、`tailnet_dns_name?`、`os?`、`exit_node?`、`tags?`；拓扑/列表用 `network` 区分网络（如 tailnet 徽标），`os` 可作副标题/图标提示；WOL 按钮对 tailnet 设备禁用或提示不支持。
- `Capabilities` 类型加 `tailscale: { available: boolean; reason?: string; node_count: number; tailnet?: string }`；`SystemResponse` 加 `tailscale?: {...}`（见 4.3）；`scan.phase` 处理 `"tailscale"`。

## 5. 实测记录（x99，2026-12-25，只读 LocalAPI，未改动 Tailscale 配置与 18080 实例）

- 宿主：`lantern-host`，tailscale 1.106.4，`BackendState=Running`，`Self=100.64.0.101`（`lantern-host.example-tailnet.ts.net`），7 个 peer。
- 真实 `tailscale status --json` 字段：顶层 `Version/BackendState/Self/Peer/MagicDNSSuffix/CurrentTailnet/User`；`Peer` 为 map，key 为 `nodekey:...`，value 含 `ID`（如 `nPeer00000000001`）、`PublicKey`、`HostName`（iPhone/iPad 为 `localhost`）、`DNSName`（带尾点）、`OS`、`TailscaleIPs`（IPv4+IPv6）、`Online`、`Active`、`LastSeen`（在线节点为零值 `0001-01-01T00:00:00Z`，离线节点如 `macbook-air` 为 `2026-12-25T06:20:00.1Z`）、`LastHandshake`（如 workstation 带 +08:00 时区）、`CurAddr`、`Relay`、`Tags`（null）、`ExitNode/ExitNodeOption`、`Hostinfo`（当前版本为 null/缺省，未使用）。`Active` 仅 workstation-desktop 为 true。
- 发现的 tailnet 节点（容器 `lantern:ts-test`，`--network host --cap-add NET_RAW`，挂 `/var/run/tailscale:ro`，`LANTERN_ADDR=:18081`，临时 DB；`GET /api/devices?network=tailnet` → `count: 7`）：

  | IP | hostname | OS | online | type | tailnet_id |
  |---|---|---|---|---|---|
  | 100.64.0.107 | dev-tm1604 | linux | true | computer | nPeer00000000006 |
  | 100.64.0.106 | workstation | linux | true | computer | nPeer00000000004 |
  | 100.64.0.105 | iphone-13-pro | iOS | true | phone | nPeer00000000003 |
  | 100.64.0.103 | cloud-host-1 | linux | true | computer | nPeer00000000001 |
  | 100.64.0.104 | 我的MacBook Air | macOS | false | computer | nPeer00000000002 |
  | 100.64.0.108 | ipad-pro-11-4th-gen-wifi | iOS | true | phone | nPeer00000000007 |
  | 100.64.0.109 | Desktop | windows | true | computer | nPeer00000000005 |

- `GET /api/devices` 总 16 台 = LAN 9 + tailnet 7（同一宿主 dev-tm1604 两条：LAN `192.168.1.115` 与 tailnet `100.64.0.107`）。
- `GET /api/system`（容器）：`degraded:false`；`capabilities.tailscale = {"available":true,"node_count":7,"tailnet":"example-tailnet.ts.net"}`；`tailscale = {available:true, backend_state:"Running", self_ip:"100.64.0.101", self_hostname:"lantern-host", self_dns_name:"lantern-host.example-tailnet.ts.net", tailnet:"example-tailnet.ts.net", tailnet_name:"example@example.com", magic_dns_suffix:"example-tailnet.ts.net", peer_count:7, online_count:6, last_sync_at:..., refresh_interval_sec:60}`。
- 启动基线：首轮启动扫描发现的 9 台 LAN + 7 台 tailnet 均入库，`/api/notifications` 为空（无告警风暴）。
- 手动扫描：`POST /api/scan` → SSE `scan` 阶段依次 `neighbor → arp → mdns → ssdp → tailscale → classify → done`。
- WOL：对 tailnet 设备 `POST /api/devices/{id}/wol` → 400 `{"error":"Wake-on-LAN 不支持 Tailscale / tailnet 设备（仅支持局域网设备）"}`；LAN 设备 → 200 `{ok:true, ...}`。
- CSV 导出：表头含 `...,type_source,network,tailnet_id,tailnet_dns_name,os,exit_node,tags`，tailnet 行 `network=tailnet`、`mac` 空。
- 迁移兼容：只读 `docker cp` 运行中容器（18080，`lantern:latest`）的 `/data/lantern.db` 快照到临时目录，用新二进制在 18082 启动：迁移成功，9 台既有 LAN 设备及统计完整保留，新增 7 台 tailnet 设备（总 16）；原 18080 实例未停止/重启/修改，始终 HTTP 200。
- 无 socket 场景：`LANTERN_TAILSCALE_SOCKET=/var/run/tailscale/does-not-exist.sock` 启动 → `capabilities.tailscale = {available:false, node_count:0, reason:"Tailscale socket 不存在（宿主机未安装或未运行 Tailscale）: ..."}`，`tailscale.available=false`，`degraded` 不受 tailscale 影响。
- 清理：临时进程、`/tmp/lantern-ts`、`lantern:ts-test` 容器与镜像均已删除；`lantern:latest` 镜像未重建、原容器仍在运行。

## 6. 已知限制

- 同机双记录：同一物理机在 LAN 和 tailnet 各一条记录（不自动合并，避免同名误关联）；`linked_device_id` 未做。
- 本机（Self）不作为设备入库，只在 `/api/system` 的 `tailscale.self_*` 展示。
- 离线节点的 `last_seen` 使用「最近一次在线观测时刻」且单调不回退（不采用 Tailscale 的 `LastSeen` 回写：在线时该字段常为零值，离线的值可能早于上次在线）；离线时间精确到秒。
- `HostName` 为 `localhost` 的 iOS 节点使用 DNSName 首段作 hostname；`我的MacBook Air` 等含非 ASCII 的原生 HostName 原样保留。
- 子网路由器 / exit node：只记录当前使用中的 `ExitNode` 标志，未展开 `AllowedIPs` 子网路由（不发现 tailnet 之外的远端子网设备）；`ExitNodeOption` 仅内部保留未输出到 Device。
- `Hostinfo` 当前 tailscaled 版本返回 null，不依赖；`Online` 直接反映 Tailscale 自身判定，未做防抖（与 LAN 的 Tracker 不同）。
- 若 tailscaled 重连瞬间返回空 `Peer` 表，已同步节点不会被批量标离线（只在非空 peer 表中缺失才判离线），等下一轮状态恢复。
- 节点从 tailnet 被移除时仅标离线并保留记录（不自动删除，保留历史与人工命名）。
- Tailscale socket 权限：容器以 root 运行，x99 上 socket 为 `srw-rw-rw-`，可读；若宿主机 socket 权限收紧需自行放开或调整容器用户。

## 7. 实时上下线：watch-ipn-bus 长连接（2026-12-29）

- **行为**：`internal/tailnet/watch.go` 通过同一个 Unix socket（`Host: local-tailscaled.sock`，无代理）`GET /localapi/v0/watch-ipn-bus?mask=20496`（bit：`NotifyNoPrivateKeys(1<<4) | NotifyPeerChanges(1<<12) | NotifyInitialStatus(1<<14)`；State 变化 tailscaled 始终广播，不受 mask 门控）。按 JSON 对象流逐个 `json.Decoder.Decode` 解析（tailscaled 侧每行一个对象 + Flush），逐条归一化成与 `/localapi/v0/status` 相同的 `Status` 快照：
  - 首条 `InitialStatus`（ipnstate.Status 形状，PascalCase；因同时请求 `NotifyPeerChanges`，`Peer` map 完整）作为完整基线快照。
  - 后续 `PeersChanged`（`tailcfg.Node` 完整节点：`ID`(数值 NodeID)/`StableID`/`Name`/`Addresses`/`Hostinfo{OS,Hostname}`/`Online`/`LastSeen`/`Tags`）按 `StableID` upsert（无 StableID 时用 Key/NodeID 兜底），`PeersRemoved` 按数值 `NodeID` 映射回已存 peer 的 StableID 删除；`PeerChangedPatch`/旧 `PeerChanges` 仅防御性应用 `Online`/`LastSeen`。
  - `State`（数值 ipn.State：6=Running、4=Stopped…）变化更新 BackendState；离开 Running 时清空 peer 表避免陈旧在线态被重放。
  - `SelfChange`（`tailcfg.Node`）更新 Self；`ErrMessage` 记日志不致命。
  - 兼容旧版 tailscaled（≤v1.98 的 `NetMap` 完整 netmap：`SelfNode`/`Peers` 为 `tailcfg.Node`、`Domain`）与更老的只读 LocalAPI（要求 `NotifyNoPrivateKeys` 位，已带上）。未知字段忽略、缺失字段容忍；格式错误的一行结束本次流并重连重新 seed。
- **共享 apply**：`monitor` 把原 `syncTailnet` 后半段拆成 `applyTailnetStatusLocked(ctx, st, now)`（`internal/monitor/tailnet.go`），轮询 `syncTailnet` 与 watch 的 `applyTailnetWatchEvent` 走同一函数（同一把 `tailnetSyncMu` + `ingestMu`）：设备身份/tailnet_id/`source=tailscale`、`seen`/`online`/`offline`/`ip_change` 设备事件、SSE `device` 广播、`new_device` 告警（首快照=基线不告警、空 peer 表不批量离线、non-empty 缺 peer 才离线）、`recomputeLinksMerges`、`TailscaleStatus`/capabilities 更新全部一致；重复/无变化快照是幂等的（`SetOnline` only changed 才写事件/广播）。因此 watch 事件带来的上下线延迟 ~1s（之前 ≤60s）。
- **兜底轮询**：`tailnetLoop` 的周期 `TailnetRefresh`（默认 60s）原样保留，与 watch 并行；watch 断流/缺失时轮询仍工作，并可纠正事件丢失后的状态漂移（如 Running→Stopped 时 watch 只置 unavailable，不批量离线 peer，由轮询恢复）。
- **重连/退避**：`tailnetWatchLoop`（`internal/monitor/tailnet.go`）在 socket 缺失、tailscaled 重启、HTTP 非 200、流 EOF、解码错误时重连，退避 1s→2s→4s…上限 30s；每次失败转换只 Warn 一次（连续失败降为 Debug，恢复时 Info 一次）；`ctx` 取消干净退出。`LANTERN_TAILSCALE=off` 不启动 watch（也不轮询）；socket 不可用时与现状一致静默降级，capabilities 原因不变。`LANTERN_TAILSCALE_WATCH=off`/`0`/`false` 只跑轮询。
- **配置**：`LANTERN_TAILSCALE_WATCH` 默认 `on`（`on`/`auto`/`1`/`true`/`enabled`/`yes` 开启；`off`/`0`/`false`/`no`/`disabled` 关闭；invalid 回退 `on` 并写 config warning）。compose 在 `LANTERN_TAILSCALE_REFRESH` 旁加 `LANTERN_TAILSCALE_WATCH: "on"`，Dockerfile 同步默认值，README 环境变量表已加行。
- **权限/挂载**：`watch-ipn-bus` 与 `/localapi/v0/status` 走同一个 Unix socket，只读权限（`PermitRead`）即可，容器沿用现有 `/var/run/tailscale:/var/run/tailscale:ro` 挂载，无需额外挂载或权限（在宿主 x99 以 `curl --unix-socket` 验证过 `mask=20496/20498` 可用；旧版只读 LocalAPI 需要 mask 带 `1<<4`，本实现始终带上）。
- **风险/说明**：1) `watch-ipn-bus` 属 tailscaled 未承诺稳定的内部 API（本实现只解析所需字段、忽略未知字段、兼容新旧两代格式；若未来格式断裂，周期轮询 60s 兜底仍然正确，只是退化为旧延迟）。2) Online 仍无防抖，直接反映 Tailscale 判定（与轮询一致）。3) 事件可能被 tailscaled 合并/丢弃（watcher 落后时服务端会发 `ErrMessage` 并断流），断流后重连以新 `InitialStatus` 全量 seed，差异由同一 apply 幂等对齐。4) 首条 `InitialStatus` 可能在轮询首轮之前到达：同样走 `tailnetBaselineDone`，首个到达的快照即基线，不会告警风暴。5) 未新增前端/API 字段；SSE `device` 事件载荷与现有契约一致。
- **测试**：`internal/tailnet/watch_test.go`（InitialStatus/PeersChanged 上下线切换/新 peer/PeersRemoved/patch/State/SelfChange/旧 NetMap/空 peer/畸形行/未知字段、`httptest` unix socket 流式与顺序、EOF/HTTP 403/缺 socket/callback 错误、取消前即退出、真实 tailscaled v1.106.4 首条通知夹具 `testdata/watch-initial.json`）；`internal/monitor/tailnet_watch_test.go`（watch 事件即时上线/下线 + 设备事件 + SSE + 幂等、首快照基线不告警、后续新 peer 只告警一次、空 peer 保护 vs 非空缺失离线、Stopped 事件、退避重连/恢复/ctx 取消、无 watcher 时仅轮询）；`internal/config/config_test.go`（`LANTERN_TAILSCALE_WATCH` 默认/各取值/非法回退告警）。
