# LANtern — Phase 1 UPnP 端口映射与公网 IP 实现笔记

> 2026-12-25 · 分支 `lantern-dev/p1-upnp` · 范围：UPnP IGD 端口映射管理（枚举/新增/更新/删除/覆盖保护/保活/启动对账重建）与公网 IP 监控（变化时站内通知 + SSE，**只提醒，不做 DDNS 自动更新**）。仅后端（Go、docs、README）；前端由另一 worker 按本文档契约对接。
>
> 不改 `docs/product.md`、`docs/tech-stack.md`、`docs/roadmap.md`。前一个 worker 的核心实现（发现/探活/WOL/告警）与扩展点见 [`phase1-core-notes.md`](phase1-core-notes.md)。

## 1. 实测驱动的关键设计（真实光猫 Huawei IGD @ 192.168.1.1）

Phase 0 结论 + 本次实现时在真实光猫上的复测发现：

| 现象 | 设计 |
|---|---|
| 只有 `WANIPConnection:1`（无 WANPPP、无 IGD:2）；控制 URL 端口每次发现变化（本次 `49652`） | 每次发现/对账都重新 SSDP + 抓设备描述，不缓存 LOCATION/控制 URL；SOAP 传输失败（非 UPnP SOAP fault）时自动重新发现并重试一次 |
| SSDP 收到干扰响应 `192.168.1.17:37443`（描述 403） | 逐个候选抓设备描述，HTTP 非 200 / 解析失败 / 无 `WANIPConnection:1` 服务一律跳过 |
| 不支持 `GetPortMappingNumberOfEntries`、`GetPortMappingEnabled`（401） | 不调用；枚举用 `GetGenericPortMappingEntry(0..)` 到 713，安全上限 256（`MaxEnumeration`） |
| **本次新发现**：`GetSpecificPortMappingEntry` 对内部客户端不是本机的条目返回 714（例如 Tailscale 的 `.100/.115/.18` 条目在枚举里存在，但 GetSpecific 报 `NoSuchEntryInArray`）；对本机（`192.168.1.59`）条目正常返回 | **枚举是权威视图**：预查/回读/删除判断都先看 `GetGenericPortMappingEntry` 枚举结果；只有枚举里没有该 key 时才用 `GetSpecific` 兜底。这样既不会把 Tailscale/ZeroTier 误判为空而覆盖，也不会因 714 误判为不存在 |
| 容量推断 64 条；表满 `AddPortMapping` 返回 `500 Internal Server Error`（非 718/728） | 新增前先枚举计数，`>=64` 直接 409 `映射表已满`；`AddPortMapping` 收到 500/728 时回读枚举确认并映射为 409 `table_full`；任何情况下都**不淘汰**已有条目 |
| 同外部端口+协议 `AddPortMapping` 静默覆盖，不报 718 | 新增前预查（枚举 + GetSpecific）：已存在且非自有 → 409 + `existing`；`overwrite:true` 才覆盖。已存在且自有 → 允许更新（`source=`lantern`） |
| `lease=0` 永久；短租约到期由光猫删除 | 自有条目 `lease>0` 每 `lease/2` 续期（同参数重新 `AddPortMapping`），`lease=0` 不重复写入，只在缺失时重建；每 60s（可配）对账一次 |
| 重启后映射是否保留未实测 → 按“重启即丢失”设计 | 启动对账：读 SQLite 台账 `upnp_owned_mappings`，枚举路由器，缺失的自有映射自动重建 + 站内通知 `已自动重建 N 条端口映射`；非自有一条不动 |

## 2. 代码结构

- `internal/upnp/`
  - `upnp.go`：`IGD` 接口（`Discover/Info/List/GetSpecific/Add/Delete/ExternalIP`）。
  - `goupnp.go`：`GoupnpIGD`，基于 `github.com/huin/goupnp v1.3.1`。SSDP 绑定 LAN 接口 IP（`192.168.1.59:0`）发 M-SEARCH（IGD:1、IGD:2、WANIPConnection:1 依次尝试，每个 3s，整体 5s 超时），抓描述校验，SOAP 超时 5s（HTTP client timeout）。传输类失败自动重新发现重试一次；UPnP SOAP fault（401/500/713/714/718 等）不重新发现。`GetExternalIPAddress` 校验非空且是合法 IPv4。
  - `errors.go`：`UPnPError{Op,Code,Desc}`、错误码常量（401/500/713/714/718/728 等）、`AsUPnPError/CodeOf/IsCode/IsNoSuchEntry/IsTableFullVendorError/IsUnsupportedAction`；以及 Service 层错误：`ErrNoGateway`、`ErrTableFull`、`ErrMappingNotFound`、`ValidationError`(400)、`ConflictError`(409 + existing)、`NotOwnedError`(409 + existing)、`DeleteRejectedError`(409 + existing + upnp_code)、`RouterError`(502 + detail)。
  - `fake.go`：`FakeIGD` 内存实现（64 容量、静默覆盖、表满 500、714/713、可注入失败/外部 IP 变化；`SimulateHuaweiDeleteRule` 模拟“非本机条目 Delete 返回 714 但保留”、`SetDeleteKeep` 可模拟假成功），用于单元测试与 API handler 测试。
  - `types.go`：`PortMapping`（API 形态，含 `deletable`）、`RouterMapping`、`RouterStatus`、`ListResponse`、`SystemStatus`、`CreateRequest`、`DeleteRequest`、自有识别与描述前缀工具、负数非自有 id 编解码、`LocalIPv4s()`。
  - `service.go`：上层 `Service`（见下）。
  - `goupnp_test.go`：用 `httptest` 起一个模拟 SOAP 路由器验证 713/714/500/401、静默覆盖、重新发现重试、跳过 403 干扰、枚举上限。
  - `upnp_test.go`：Service 层单测（台账/自有识别/覆盖保护/表满/对账重建/租约续期/公网 IP 基线变化/退避恢复/能力上报等）。
  - `integration_test.go`（`-tags integration`）：对真实光猫的只读发现/枚举/公网 IP 测试 + `LANTERN_UPNP_WRITE_TEST=1` 时的增删循环并校验基线精确恢复。
- `internal/store/migrations/0003_upnp.sql`：新表 `upnp_owned_mappings`（未改 0001/0002）：
  `id, protocol, external_port, internal_port, internal_ip, description, lease_duration, enabled, device_id, last_applied_at, created_at, updated_at, UNIQUE(protocol, external_port)`。
  `device_id` 外键 `REFERENCES devices(id) ON DELETE SET NULL`（旧骨架 `port_mappings` 表保留不动、不再使用）。
- `internal/store/upnp.go`：台账 CRUD（`ListOwnedMappings/GetOwnedMapping/GetOwnedMappingByKey/UpsertOwnedMapping/TouchOwnedMapping/DeleteOwnedMapping/DeleteOwnedMappingByKey/FindDeviceIDByIP`）。
- `internal/store/portmappings.go`：旧骨架本地 `port_mappings` 表的兼容层（类型改为 `store.PortMapping`，不再依赖 `internal/upnp`）。
- `internal/api/portmappings.go`：新 handlers（列表/同步/新增/删除/续期/UPnP 状态）；`server.go` 注入 `Options.UPnP *upnp.Service`，无 UPnP 服务时 port-mappings 降级到旧骨架行为（GET 200 空/本地、POST 503）。
- `internal/notify/notify.go`：新增 `EventUPnP = "upnp"`。
- `internal/config/config.go`：`LANTERN_UPNP_INTERVAL`（默认 60s，钳制 15s..10m）、`LANTERN_PUBLIC_IP_INTERVAL`（默认 60s，`0` 关闭，最小 15s）、`LANTERN_UPNP_DISABLED=1`。
- `cmd/lantern/main.go`：构造 `upnp.Service`（`LocalIP = 检测到的 LAN 接口 IP`），`mon.SetStatusProvider(upnpSvc)`，与 monitor 并行 `Start`，`defer Stop()`。

## 3. 自有识别规则

1. **台账主键匹配**：路由器条目 `(protocol, external_port, internal_ip, internal_port)` 与 `upnp_owned_mappings` 同 `(protocol, external_port)` 行完全一致 → 自有（即使描述被清空/改变也认）。
2. **描述前缀**：描述为 `lantern` 或 `lantern: <name>`（前缀 `lantern: `）→ 自有。启动/对账时若发现带此前缀的条目但台账没有（例如 DB 被清空、另一实例创建），自动补录台账（adopt）。
3. 其余一律视为**非自有**（Tailscale `tailscale-portmap`/`tailscale-device`、ZeroTier `ZeroTier/...` 等）。
4. 路由器写入的描述由 `OwnedDescription(name)` 生成：`lantern: <name>`；`name` 为空时写 `lantern`；若 `name` 本身以 `lantern: ` 开头不会重复加前缀；最长 64 字节。
5. 若某 key 上自有台账行存在但路由器条目已变成非自有（被别人替换）→ 对账**跳过且不修改**该条目，并（限频）通知“自有映射被其他条目占用”。

**给前端的判断依据**：用 `owned: bool`（`source: "lantern" | "upnp"` 同步反映）。

## 4. 保活 / 对账 / 重建策略（`Service`）

- `Start(ctx)`：在后台协程里立刻执行一轮 `runReconcilePass("startup")`（发现 → 枚举 → adopt → 缺失重建/到期续期/漂移修复 → 通知）和 `runPublicIPPass`（首次仅记录基线，不告警），然后进入周期调度。
- 周期：对账/保活默认 60s（`LANTERN_UPNP_INTERVAL`），公网 IP 默认 60s（`LANTERN_PUBLIC_IP_INTERVAL`）。
- 对账每一步（都在同一互斥信号量内串行执行 SOAP，API 调用与后台循环互斥、带 context 等待）：
  1. `GetGenericPortMappingEntry(0..)` 枚举，更新 `router.used/last_sync_at/available`，可按需清降级状态（`used < capacity` 时退出只读降级）。
  2. adopt 带 `lantern` 前缀但台账缺失的条目。
  3. 对每条台账：
     - 路由器存在且自有：目标/启用/租约/描述漂移 → 重新 `AddPortMapping` 修复；`lease>0` 且距 `last_applied_at >= lease/2` → 续期（更新 `last_applied_at`）；否则跳过。
     - 路由器存在但非自有（被占用）：跳过，绝不修改，限频提示。
     - 路由器缺失：表未满（`len(entries) < 64`）→ `AddPortMapping` 重建 + 更新 `last_applied_at`；表满 → 记降级，不淘汰任何条目，只读展示并继续对保活其仍存在的自有条目。
  4. 重建/修复成功的条目汇总成一条站内通知：`kind="upnp"`，标题 `已自动重建 N 条端口映射`（启动对账时正文后附“（启动对账）”），正文列出 `TCP 45678 → 192.168.1.59:45678；...`；同时广播 SSE `upnp` 事件 `{action:"rebuilt", count, mappings, reason}`。
- 表满/写入失败：`router.degraded=true` + `degraded_reason`，通知 `端口映射表已满` / `映射表已满，无法重建端口映射`（10 分钟冷却）；`public_ip` 监控不受影响。
- 退避：`reconcile` 与 `public_ip` 两路各自统计连续失败次数，下次间隔 = `base × 2^fails`，封顶 5 分钟；成功后归零。启动/API 触发的失败不会污染后台退避计数；网络恢复后下一轮自动恢复 `available=true` 与能力状态。
- 停止：`Stop()` cancel context 并等待协程退出（最多 8s）。所有 SOAP/发现/通知都有超时，失败不阻塞主服务。
- 能力上报：`monitor.SetCapabilities({available, reason})` 随发现/失败/恢复更新；`/api/health` 的 `capabilities.upnp` 与 `degraded` 反映之。

## 5. 公网 IP 监控

- 来源：`GetExternalIPAddress`（复用同一 IGD 连接；缺失/无效时报错，不告警、不覆盖基线）。
- 持久化基线：`settings` 表 `public_ip.current`、`public_ip.since`（unix 秒）。启动时先读 settings，首次轮询若与基线相同 → 不告警（重启不重复告警）。
- 首次获取（无基线）：记录 `current/since`，不告警、不广播。
- 变化时：更新 settings，写站内通知 `kind="public_ip"`，标题 `公网 IP 已变化`，正文 `old → new`；广播 SSE `public_ip` 事件 `payload={"ip": new, "prev_ip": old, "changed_at": unix}`；`/api/system` 的 `network.public_ip/public_ip_since` 与 `upnp.public_ip/public_ip_since` 随之更新。
- 失败时：`public_ip_ok=false`、`public_ip_error` 记原因、保留旧基线，`public_ip` 路独立退避；不产生告警。
- 关闭：`LANTERN_PUBLIC_IP_INTERVAL=0` 时不做轮询（仍从 settings 返回已有基线）。
- **不做 DDNS 自动更新**（主人决定）。

## 6. 最终 API 契约（给前端 worker）

所有响应 JSON；错误统一至少含 `error` 字符串，冲突类另含 `code`。路由保持骨架兼容并新增以下端点。

### 6.1 `GET /api/port-mappings`

实时向路由器枚举并与台账合并。路由器不可达时不报错：仍返回 **200**，`router.available=false`、`router.last_error` 给出原因，`mappings` 返回台账缓存（自有映射 `present=false`）。

```json
{
  "mappings": [
    {
      "id": 3,                         // 正数=台账 id（自有）; 负数=合成 id（非自有，稳定）
      "device_id": 6,                  // 可选；internal_ip 匹配设备或创建时指定
      "name": "lantern-it",            // 展示名：自有=去掉 "lantern: " 前缀；非自有=路由器描述原文
      "description": "lantern: lantern-it", // 路由器上的完整描述
      "protocol": "TCP",               // "TCP" | "UDP"
      "external_port": 45678,
      "internal_port": 45678,
      "internal_ip": "192.168.1.59",
      "enabled": true,
      "lease_duration": 120,           // 0=永久
      "lease_remaining": 91,           // 可选；仅租约>0 的自有映射
      "source": "lantern",             // "lantern"(自有) | "upnp"(路由器上非自有)
      "owned": true,                   // 是否 LANtern 自有（前端判断用这个）
      "owner": "router",               // "router"=当前在路由器上; "ledger"=自有台账行但路由器上缺失（present=false）
      "present": true,                 // 是否当前存在于路由器
      "deletable": true,               // internal_ip 是否本机 IPv4（见 §6.4 删除语义）；所有映射都返回该字段
      "created_at": 1798180689,        // 自有=台账时间；非自有=0
      "updated_at": 1798180689
    }
  ],
  "count": 5,
  "router": {
    "available": true,
    "capacity": 64,                    // 容量估计
    "used": 5,                         // 当前枚举条数
    "control_url": "http://192.168.1.1:49652/upnp/control/WANIPConn1",
    "name": "Huawei IGD",
    "udn": "uuid:...",
    "last_sync_at": 1798180686,        // 上次成功枚举的 unix 秒
    "last_error": "",
    "degraded": false,                 // 表满/写失败时 true：只读展示 + 自有映射保活
    "degraded_reason": "",
    "local_ip": "192.168.1.59",         // 首选本机 LAN IPv4（发送 UPnP SOAP 请求的源地址）；始终返回（路由器不可达时也有）
    "local_ips": ["100.64.0.101", "172.17.0.1", "192.168.1.59"], // 本机全部非回环/非链路本地 IPv4（与 deletable 口径一致，排序）
    "only_local_targets": true          // 是否启用"仅允许映射指向本机"规则（默认 true，见 §6.9）
  }
}
```

- `router.local_ip`：首选本机 LAN IPv4（`cmd/lantern` 用 `scanner` 识别出的 LAN 接口 IP，如 `192.168.1.59`；`LocalIP` 未设置/非法时回退到 `local_ips` 第一个）。华为光猫只接受 `internalClient` 为此地址的 `AddPortMapping`。
- `router.local_ips`：本机可用 IPv4 列表，口径与 `port_mapping.deletable` 完全相同（`upnp.Options.LocalIPs` 可覆盖，测试用）；已排序，始终为数组（不会为 null）。
- `router.only_local_targets`：bool，默认 `true`；环境变量 `LANTERN_UPNP_ONLY_LOCAL_TARGETS=false`（或 `0/off/no`）可关闭。为 true 时 `POST /api/port-mappings` 与 `POST /api/port-mappings/{id}/renew` 仅允许 `internal_ip ∈ local_ips`，否则 409 `target_not_allowed`（见 §6.9）。
- `/api/system` 的 `upnp` 块（`SystemStatus`）与 `/api/upnp/status` 也新增 `local_ip`（同 `router.local_ip`）。

- `id`：自有映射 = `upnp_owned_mappings.id`（正数）；非自有映射 = `-(1_000_000_000 + external_port*2 + protoBit)`（TCP=0, UDP=1），可由服务端从 id 反解 `(protocol, external_port)`。
- 非自有映射 `created_at/updated_at` 不可知（0），除非同 key 有历史台账行。
- `deletable`（向后兼容新增，bool，始终返回）：`internal_ip` 是否属于本机（`scanner` 识别出的 LAN 接口 IP + 本机所有非回环/非链路本地 IPv4 接口地址，如 `192.168.1.59`、`tailscale0` 的 `100.x`、docker 网桥等；可用 `upnp.Options.LocalIPs` 覆盖）。华为光猫只接受/只允许 `internalClient` 为本机（发 SOAP 请求的 IP）的条目被删除：`deletable=false` 的映射删除会被固件拒绝（见 §6.4）。`existing`（409 conflict / not_owned / delete_rejected）与 POST/renew 响应里的映射对象也带该字段。
- 设备关联：`internal_ip` 与 `devices.ip` 匹配时返回 `device_id`；自有映射优先用台账 `device_id`。

### 6.2 `POST /api/port-mappings/sync`

立即重新发现 + 枚举 + 对账（adopt/重建/续期/修复）+ 公网 IP 检查，返回与 `GET /api/port-mappings` 相同结构（200；路由器不可达时同样降级 200，`router.available=false` 与 `last_error`）。不涉及写入时也安全。无 UPnP 服务时 503。

### 6.3 `POST /api/port-mappings`

请求体：

```json
{
  "protocol": "TCP",             // "TCP"(默认) | "UDP"
  "external_port": 45678,        // 1..65535
  "internal_port": 45678,        // 1..65535
  "internal_ip": "192.168.1.59", // 合法 IPv4
  "name": "nas-web",             // 可选，写入为 "lantern: nas-web"；空则写 "lantern"
  "lease_duration": 120,         // 可选，0=永久（默认）；最大 7 天
  "device_id": 3,                // 可选，必须存在
  "overwrite": false             // 可选；仅当同端口已有【非自有】映射时允许覆盖
}
```

流程：校验 → **目标预校验**（`only_local_targets=true` 且 `internal_ip ∉ local_ips` → 直接 409 `target_not_allowed`，不调用 `AddPortMapping`、不发现/枚举）→ 发现 → 枚举 + 预查 → 冲突检查 → `AddPortMapping` → 回读确认 → 写台账（`source:"lantern"`, `owned:true`）。

响应：**201** + 单个 `PortMapping`（同 §6.1 元素）。

状态码：

| 码 | `code` | 场景 |
|---|---|---|
| 400 | — | `error` 字符串：非法协议/端口/`internal_ip`（非 IPv4）/负数或过大租约/`device_id` 不存在/JSON 非法 |
| 409 | `target_not_allowed` | `internal_ip` 不是本机地址且 `only_local_targets=true`（本地预校验直接拒绝，光猫未被调用）；或 `only_local_targets=false` 时 `AddPortMapping` 被光猫以 `UPnP 402 Invalid Args` 拒绝且 `internal_ip` 非本机；详见 §6.9 |
| 409 | `conflict` | 该 `(protocol, external_port)` 已有**非自有**映射且未 `overwrite`；`existing` 字段为现有映射（同 §6.1 元素）。用户确认后可带 `overwrite:true` 重试 |
| 409 | `table_full` | 映射表已满（枚举 `>=64` 条预判，或 `AddPortMapping` 返回 500/728 后回读确认）；`error` 文案 `映射表已满（64 条），请先删除已有映射` |
| 502 | `router_error` | 发现失败/枚举失败/Add 失败（非表满）/回读不一致；带 `detail` |
| 503 | — | UPnP 服务被禁用或未启动 |

语义说明：
- 同端口已有**自有**映射 → 允许更新（视为更新，返回 201，`id` 不变；不视为冲突）。
- 已有非自有映射：绝不静默覆盖；`overwrite:true` 时才 `AddPortMapping` 覆盖并把该映射纳入台账（之后成为自有），并写通知 `已覆盖非 LANtern 端口映射`。
- 成功后写 `upnp` 通知并在 SSE 广播 `upnp` 事件（`action: created|updated|overwritten`，含 `mapping`）。
- 写入的描述始终以 `lantern` 开头（服务端生成，不直接采用客户端原文）。

### 6.4 `DELETE /api/port-mappings/{id}`

- `{id}` 为 `GET` 返回的映射 `id`：
  - **正数**（自有台账 id）：删除该自有映射（路由器 `DeletePortMapping` + 台账行）。
  - **负数**（非自有合成 id）：自动解码为 `(protocol, external_port)`。删除非自有映射必须加 `?force=true`，否则 **409** `{"error":"非 LANtern 创建的映射（...）；如需删除请设置 force=true","code":"not_owned","existing":PortMapping}`。
- 也可用查询参数指定：`DELETE /api/port-mappings/0?protocol=UDP&external_port=54726&force=true`（`{id}` 用 `0` 或 `-` 占位）；若同时给正数 id 与 query，二者必须一致否则 400。
- **删除后必定重新枚举确认**（`GetGenericPortMappingEntry`）：`DeletePortMapping` 返回成功或 714 都不直接当作成功。
  - 重新枚举后目标条目**已不存在** → 成功：**204 No Content**；清理自有台账行，写 `upnp` 通知并广播 SSE `upnp` 事件（`action:"deleted"`）。路由器上早已不存在的自有台账行也走这里（幂等清台账，204）。
  - 重新枚举后目标条目**仍在** → **409**，`code:"delete_rejected"`，不清理台账、不写“已删除”通知、不广播；见 §6.5。
- 为什么会出现 `delete_rejected`：华为光猫对 `internalClient` 不是本机（发 SOAP 请求的 IP，x99 为 `192.168.1.59`）的条目，`DeletePortMapping` 返回 `UPnPError 714 NoSuchEntryInArray`（`GetSpecificPortMappingEntry` 也返回 714，`AddPortMapping` 指向非本机返回 `402 Invalid Args`），但条目仍在枚举里；即光猫只允许映射指向的设备删除自己的条目。LANtern 之前把 714 当成“已不存在”而返回 204，导致列表刷新后条目还在。现在对此返回 409 `delete_rejected` 与明确文案。
- 对 `deletable=false` 的映射仍允许尝试删除（带 `force=true`）；固件若真能删掉就返回 204，否则 409 `delete_rejected`；**绝不静默成功**。
- 失败：400 非法 id/端口；404 `port mapping not found`（路由器无此条且无台账行）；409 `not_owned` / `delete_rejected`；502 `router_error`（发现/枚举/回读确认失败；`DeletePortMapping` 返回非 714 错误且回读显示条目已不存在时按成功处理）。

前端推荐：直接对 `GET` 里的 `mapping.id` 发 `DELETE /api/port-mappings/{id}`；若 `mapping.owned === false`，先弹确认再带 `force=true`。当 `mapping.deletable === false` 时建议在行内/确认框提示“非本机映射，华为光猫可能拒绝删除”；收到 409 `delete_rejected` 时展示 `error` 文案（已是可读中文原因），随后 invalidate 列表（条目仍在）。

### 6.5 端口映射错误响应形态

```json
{"error": "该端口已有非 LANtern 创建的映射（UDP 54726 → 192.168.1.100:54726，描述 \"ZeroTier/...\"）；如需覆盖请设置 overwrite=true",
 "code": "conflict", "existing": { ...PortMapping... }}
{"error": "映射表已满（64 条），请先删除已有映射", "code": "table_full"}
{"error": "非 LANtern 创建的映射（...）；如需删除请设置 force=true", "code": "not_owned", "existing": { ... }}
{"error": "光猫拒绝删除该映射（UPnP 714）：目标 192.168.1.100 不是本机，华为光猫只允许映射指向的设备删除自己的条目；请在原设备上删除或在光猫管理页面清理",
 "code": "delete_rejected", "upnp_code": 714, "existing": { ...PortMapping... }}
{"error": "华为光猫只允许把端口映射指向 LANtern 所在主机（192.168.1.59，即发送 UPnP 请求的地址）；指向其他局域网设备会被光猫拒绝（UPnP 402 Invalid Args）。Tailscale 等工具会自动管理自己的映射，无需手动创建。",
 "code": "target_not_allowed", "allowed_ips": ["192.168.1.59"]}
{"error": "路由器 UPnP 操作失败（AddPortMapping）: ...", "code": "router_error", "detail": "..."}
```

`delete_rejected`（HTTP 409）字段：
- `code`: `"delete_rejected"`（固定）
- `error`: 可读中文说明。`UPnP 714` 且 `existing.deletable=false` 时为 `光猫拒绝删除该映射（UPnP 714）：目标 <ip> 不是本机，华为光猫只允许映射指向的设备删除自己的条目；请在原设备上删除或在光猫管理页面清理`；`UPnP 714` 但目标为本机时为 `光猫拒绝删除该映射（UPnP 714），但条目 <ip>:<port> 仍在路由器枚举中；请稍后重试或在光猫管理页面清理`；其他 UPnP 错误码为 `路由器拒绝删除该映射（UPnP <code> <desc>），但条目 <ip>:<port> 仍在路由器枚举中；...`；路由器返回成功但条目仍在时为 `路由器返回成功但条目 <ip>:<port> 仍在枚举中，删除未生效；...`
- `upnp_code`: 可选，`DeletePortMapping` 返回的 UPnP 错误码（如 `714`）；路由器“假成功”时省略。
- `existing`: 重新枚举得到的当前映射对象（含 `owned`、`deletable` 等，同 §6.1）。

### 6.6 `POST /api/port-mappings/{id}/renew`

对自有映射（正数台账 id）立即重新 `AddPortMapping` 续期并更新 `last_applied_at`。成功 200 返回 `PortMapping`；不存在 404；非自有 id 或非法 400；`only_local_targets=true` 且台账 `internal_ip` 非本机 409 `target_not_allowed`（不调用 `AddPortMapping`；光猫返回 402 时同样映射为 409 `target_not_allowed`）；表满 409 `table_full`；路由器失败 502（若返回 500 且为表满类，返回 409）。

### 6.9 `target_not_allowed`（HTTP 409，仅允许映射指向本机）

背景：华为光猫只接受 `AddPortMapping` 的 `internalClient` 为本机 LAN IP（发 SOAP 请求的源地址，x99 为 `192.168.1.59`）；指向其他局域网设备会被光猫以 `UPnP 402 Invalid Args` 拒绝（实测，见 §9 第 14 条）。Tailscale/ZeroTier 等工具会自动管理自己的映射，无需手动创建。

- 触发路径 1（本地预校验，默认 `only_local_targets=true`）：`POST /api/port-mappings`（及 renew）在校验后、任何路由器调用前拒绝 `internal_ip ∉ local_ips`，不调用 `AddPortMapping`。
- 触发路径 2（路由器返回 402）：`only_local_targets=false` 时非本机目标交由光猫判断，`AddPortMapping` 返回 `UPnP 402` 同样映射为 409 `target_not_allowed`；本机目标返回 402 仍按 502 `router_error` 处理。
- 其他错误（409 conflict + existing、409 table_full、回读确认、台账、SSE `upnp` 事件）语义不变。

响应字段：

```json
{
  "error": "华为光猫只允许把端口映射指向 LANtern 所在主机（192.168.1.59，即发送 UPnP 请求的地址）；指向其他局域网设备会被光猫拒绝（UPnP 402 Invalid Args）。Tailscale 等工具会自动管理自己的映射，无需手动创建。",
  "code": "target_not_allowed",
  "allowed_ips": ["192.168.1.59"],
  "upnp_code": 402
}
```

- `code`: `"target_not_allowed"`（固定）。
- `error`: 可读中文说明，前端可直接展示。
- `allowed_ips`: 允许的目标 IPv4 列表（首选 `local_ip`；`local_ip` 为空时为全部 `local_ips`）。
- `upnp_code`: 仅路径 2 存在（`402`）；本地预校验拒绝时省略。
- 前端建议：输入 `internal_ip` 时默认填 `router.local_ip`，下拉选项来自 `router.local_ips`；`only_local_targets=true` 时仅允许选择本机地址（或在提交前直接拦截），并对 409 `target_not_allowed` 展示 `error` 文案。

### 6.7 `GET /api/upnp/status`

```json
{
  "available": true,
  "reason": "",
  "control_url": "http://192.168.1.1:49652/upnp/control/WANIPConn1",
  "capacity_estimate": 64,
  "used": 5,
  "last_sync_at": 1798180686,
  "last_error": "",
  "public_ip": "203.0.113.10",
  "public_ip_since": 1798180340,
  "public_ip_checked_at": 1798180766,
  "public_ip_ok": true,
  "public_ip_error": "",
  "owned_count": 2,
  "degraded": false,
  "degraded_reason": "",
  "reconcile_interval_sec": 60,
  "public_ip_interval_sec": 60,
  "last_rebuild_count": 1,
  "last_rebuild_at": 1798180718
}
```

不触发路由器请求（纯缓存状态）。

### 6.8 `/api/system`、`/api/status`、`/api/health` 变更

- `/api/system` 新增 `upnp: SystemStatus`（同上，含 `public_ip/public_ip_since` 与 `local_ip`）。`network.public_ip/public_ip_since/online/checked_at` 由 `monitor.StatusProvider` 填充（`online` 目前恒为 true，`checked_at` 为调用时刻）。顶层 `public_ip` 保留。`degraded` 仍只反映 monitor 的降级（UPnP 状态看 `capabilities.upnp` / `upnp.available`）。
- `/api/health` 新增 `public_ip`、`upnp`；`capabilities.upnp` 现在反映真实 UPnP 状态（`available:false, reason:"..."` 时给出原因，并在 `capabilities.reasons` 列出 `upnp: ...`）。注意：`degraded` 仍只表示 raw socket（ARP/ICMP）不可用，UPnP 不可用不会把 `degraded` 置位，前端应看 `capabilities.upnp.available` / `upnp.available`。
- 骨架中 `/api/system` 原有的 `network`/`public_ip` 字段名均保留。

### 6.9 SSE 事件

`GET /api/events`（`event: <type>`，`data: {type, payload, at}`）：

- `public_ip`（新增实际推送）：`payload = {"ip": "...", "prev_ip": "...", "changed_at": <unix秒>}`。只在真实变化时发送；随后通常还有一条 `notification`（`kind:"public_ip"`）。
- `upnp`（新增）：`payload = {"action": "created"|"updated"|"overwritten"|"deleted"|"rebuilt", ...}`；`created/updated/overwritten` 带 `mapping: PortMapping`，`deleted` 带 `protocol/external_port/owned/force`，`rebuilt` 带 `count/mappings/reason`。**前端当前 `useLanternEvents` 的 named 列表没有 `upnp`，需要加 `source.addEventListener('upnp', ...)` 并在收到时 invalidate `['port-mappings']` 与 health（或在 toast 中提示）。** 在未添加前，`notification` 事件仍会驱动通知中心刷新。
- 其余 `hello/heartbeat/notification/device/scan` 不变。

## 7. 数据库变更

- 迁移 `0003_upnp.sql`（未改 0001/0002）：
  ```sql
  CREATE TABLE upnp_owned_mappings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    protocol TEXT NOT NULL CHECK (protocol IN ('TCP','UDP')),
    external_port INTEGER NOT NULL,
    internal_port INTEGER NOT NULL,
    internal_ip TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    lease_duration INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    device_id INTEGER REFERENCES devices(id) ON DELETE SET NULL,
    last_applied_at INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0,
    UNIQUE (protocol, external_port)
  );
  CREATE INDEX idx_upnp_owned_mappings_device ON upnp_owned_mappings(device_id);
  ```
- `settings` 新增键：`public_ip.current`、`public_ip.since`（纯文本/数字字符串）。
- 旧表 `port_mappings` 保留（0001 定义），不再读写（`store.ListPortMappings/UpsertPortMapping/DeletePortMapping` 保留为兼容层，类型为 `store.PortMapping`）。

## 8. 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `LANTERN_UPNP_INTERVAL` | `60s` | 映射对账/保活/重建周期（接受 `60s` 或秒数 `60`；钳制 15s–10m） |
| `LANTERN_PUBLIC_IP_INTERVAL` | `60s` | 公网 IP 轮询周期；`0` 关闭；小于 15s 钳制为 15s |
| `LANTERN_UPNP_DISABLED` | 未设置 | 设为 `1` 完全关闭 UPnP 服务（`capabilities.upnp` 报原因，`/api/port-mappings` 降级到旧骨架本地行为） |
| `LANTERN_UPNP_ONLY_LOCAL_TARGETS` | `true` | 仅允许把端口映射指向本机（`internal_ip ∈ router.local_ips`）；设为 `false`/`0`/`off`/`no` 关闭。默认开启：华为光猫对非本机目标的 `AddPortMapping` 返回 UPnP 402，LANtern 在本地预校验直接拒绝（409 `target_not_allowed`） |

## 9. 真实光猫集成验证记录（x99，容器 `--network host --cap-add NET_RAW`，2026-12-25）

> 本机测试时路由器上实际存在 **4 条**已有映射（ZeroTier 1 条 + Tailscale 3 条；Phase 0 记录中的 `UDP 42359 → 192.168.1.108:41641 tailscale-portmap` 已不在，其余字段一致）。以下“基线”指测试开始前脚本抓取的 `/tmp/baseline-before.json`（4 条）。

1. **基线枚举**：`GET /api/port-mappings` → 200，`count=4`，`router={available:true, capacity:64, used:4, control_url:"http://192.168.1.1:49652/upnp/control/WANIPConn1"}`；4 条全部 `owned=false, source:"upnp", present:true, id<0`；`.115`→device 6、`.18`→device 3 自动关联 `device_id`。启动日志 `upnp: reconcile done reason=startup router_entries=4 owned=0 rebuilt=0 degraded=false`（同时验证跳过 `192.168.1.17:37443` 403 干扰项）。
2. **新增**：`POST /api/port-mappings {"protocol":"TCP","external_port":45678,"internal_port":45678,"internal_ip":"192.168.1.59","name":"lantern-it","lease_duration":120}` → **201**，`id=3, owned=true, source:"lantern", name:"lantern-it", description:"lantern: lantern-it", lease_remaining:120`；随后 GET 枚举可见该条 `owned=true, present=true`，`router.used=5`。
3. **同端口再 POST（非 overwrite）**：因已有是自有映射 → 201 更新（`id=3` 不变）。
4. **非自有冲突**：`POST {"protocol":"UDP","external_port":54726,...}` → **409** `{"code":"conflict","existing":{…UDP 54726 → 192.168.1.100:54726 "ZeroTier/0000000000@54726", owned:false}}`；路由器上 ZeroTier 条目逐字段未变（`GetGenericPortMappingEntry` 复核）。
5. **更新（overwrite=true，自有）**：同端口改 `internal_port=45679, lease=0, name="lantern-it-v2"` → 201，枚举/回读确认更新；后续再改回 45678。
6. **模拟丢失 + 周期对账重建**：新建 `TCP 45679 lease=0 name=lantern-rebuild`，用独立探针直接对光猫 `DeletePortMapping(TCP,45679)` 模拟丢失；15s 对账周期（测试用 `LANTERN_UPNP_INTERVAL=15s`）内自动重建，`/api/upnp/status.last_rebuild_count=1`，通知 `upnp | 已自动重建 1 条端口映射 | TCP 45679 → 192.168.1.59:45679`。
7. **重启对账重建**：停止容器，直接对光猫删除两条自有映射（45678、45679），重启同一 DB 容器：启动日志 `reconcile done reason=startup router_entries=4 owned=2 rebuilt=2 degraded=false`，两条分别以 `lantern: lantern-it`（lease 120）与 `lantern: lantern-rebuild`（lease 0）重建，通知 `已自动重建 2 条端口映射 | TCP 45678 → ...；TCP 45679 → ...（启动对账）`。
8. **续期**：`TCP 45678 lease=120` 在 `lease/2`（60s）后自动重新 `AddPortMapping`，`last_applied_at`/`lease_remaining` 刷新（观测到 `lease_remaining` 从 56 跳回 91，`updated_at` 更新为续期时刻，路由器租约仍为 120）。
9. **公网 IP**：`/api/system` → `public_ip:"203.0.113.10"`、`network:{public_ip:"203.0.113.10", public_ip_since:1798180340, online:true, checked_at:...}`、`upnp:{available:true, control_url:..., capacity_estimate:64, public_ip:"203.0.113.10", public_ip_since:..., public_ip_ok:true}`；`/api/health` → `public_ip:"203.0.113.10", capabilities.upnp:{available:true}`。首次记录未告警；重启后基线从 settings 恢复，未重复告警。未篡改网络，变化告警由单测覆盖（fake IGD 切换外部 IP，验证通知 `公网 IP 已变化`、正文 `old → new`、SSE `public_ip` payload `{ip, prev_ip, changed_at}`）。
10. **清理与基线核对**：`DELETE /api/port-mappings/{id}` 两条自有映射 → 204；最终 `GET` 4 条全部 `owned=false`；探针枚举前后逐字段对比 `restored_exact: true`：
    ```
    before == after ==
    UDP 54726 → 192.168.1.100:54726  "ZeroTier/0000000000@54726"  lease 0     enabled 1
    UDP 41641 → 192.168.1.115:41641  "tailscale-device"             lease 7200  enabled 1
    UDP 14940 → 192.168.1.18:41641   "tailscale-portmap"          lease 7200  enabled 1
    UDP 30399 → 192.168.1.59:41641  "tailscale-portmap"          lease 7200  enabled 1
    ```
    测试容器与临时镜像已删除；未重启光猫、未填满映射表、未写入光猫后台凭据。
11. **Go 集成测试**（`-tags integration`，宿主机直接跑，UPnP 不需 NET_RAW）：
    - `go test -tags integration -v -run TestIntegrationUPnP ./internal/upnp/` → `TestIntegrationUPnPDiscoverAndList PASS`（IGD `Huawei IGD`，控制 URL `http://192.168.1.1:49652/upnp/control/WANIPConn1`，4 条基线 + 外部 IP `203.0.113.10`）。
    - `LANTERN_UPNP_WRITE_TEST=1 go test -tags integration -v -run TestIntegrationUPnPWriteCycle ./internal/upnp/` → PASS，`baseline restored exactly (4 entries)`（TCP 45690 lease 60 建→回读→删→逐字段比对）。
12. **表满保护**：真实光猫未填满；由单元/API 测试覆盖（fake 64 条容量：枚举已满时 Create 不调用 Add 直接 409 `table_full`；Add 返回厂商 500 时回读并 409；对账在表满时不淘汰任何条目、保留自有台账 `present:false`、进入 degraded 并通知）。`GetSpecific` 对本机外部条目返回 714 的光猫怪癖由 `TestCreateConflictWhenGetSpecificIsBlind` 回归覆盖。

13. **删除误报修复验证（2026-12-25 复测，独立实例 :18081 + 临时 DB，未动 :18080 生产实例与数据卷）**：
    - `GET /api/port-mappings` → 4 条基线：`id=-1000109453 UDP 54726 → 192.168.1.100`（ZeroTier）`deletable=false`，`UDP 41641 → 192.168.1.115` `deletable=false`，`UDP 14940 → 192.168.1.18` `deletable=false`，`UDP 30399 → 192.168.1.59` `deletable=true`（本机 LAN 接口 IP）。
    - `DELETE /api/port-mappings/-1000109453?force=true` → **409** `{"code":"delete_rejected","upnp_code":714,"error":"光猫拒绝删除该映射（UPnP 714）：目标 192.168.1.100 不是本机，华为光猫只允许映射指向的设备删除自己的条目；请在原设备上删除或在光猫管理页面清理","existing":{UDP 54726 → 192.168.1.100:54726, owned:false, deletable:false}}`；日志 `upnp: delete not effective; entry still on router key=UDP/54726 owned=false deletable=false delete_err="UPnP DeletePortMapping failed: code=714 (NoSuchEntryInArray)"`；探针枚举光猫仍为 4 条基线逐字段未变。
    - 自建 `POST {"protocol":"TCP","external_port":45678,"internal_port":45678,"internal_ip":"192.168.1.59","name":"del-fixtest","lease_duration":60}` → **201** `id=1, owned=true, source=lantern, deletable=true, description="lantern: del-fixtest"`；`DELETE /api/port-mappings/1`（不带 force）→ **204**，通知 `端口映射已删除 | TCP 45678 → 192.168.1.59:45678`；随后 `GET` 回到 4 条，探针枚举 `restored_exact: true`（`UDP 54726→.100`、`UDP 14940→.18`、`UDP 30399→.59`、`UDP 41641→.115` 逐字段一致）。
    - 测试容器/临时镜像/临时 DB 已删除；`lantern`（:18080，`lantern:latest`，卷 `lantern_lantern-data`）全程未被停止或修改，验证结束时仍正常返回 4 条映射。

14. **仅允许映射指向本机（`only_local_targets`，2026-12-25 实机只读验证）**：独立临时实例（`LANTERN_ADDR=127.0.0.1:18081` + `mktemp` 临时 DB，未触碰 18080 生产容器/镜像/数据卷）。
    - 当场光猫基线 **5 条**（UDP 30399→192.168.1.59、41641→.115、19378→.114、42359→.108、14940→.18，全部 `owned=false, source:"upnp"`；`.59` 那条 `deletable=true`，其余 `false`）。
    - `GET /api/port-mappings` → `router.local_ip="192.168.1.59"`、`router.local_ips=["100.64.0.101","172.17.0.1","172.18.0.1","172.20.0.1","192.168.1.59"]`、`router.only_local_targets=true`；`/api/system` → `upnp.local_ip="192.168.1.59"`。
    - `POST /api/port-mappings` `{"protocol":"TCP","external_port":45678,"internal_port":45678,"internal_ip":"192.168.1.115","name":"probe-remote","lease_duration":60}` → **409** `{"code":"target_not_allowed","allowed_ips":["192.168.1.59"],"error":"华为光猫只允许把端口映射指向 LANtern 所在主机（192.168.1.59，即发送 UPnP 请求的地址）；指向其他局域网设备会被光猫拒绝（UPnP 402 Invalid Args）。Tailscale 等工具会自动管理自己的映射，无需手动创建。"}`（无 `upnp_code`；`duration_ms=0`，未发现/未调用 `AddPortMapping`）；随后枚举光猫仍为 5 条基线，无新条目。
    - 同端口改为 `internal_ip="192.168.1.59"` → **201** 自有映射（`desc="lantern: p1-probe"`, `lease_duration:60`, `deletable:true`），枚举 6 条；`DELETE /api/port-mappings/1` → **204**，逐字段比对与基线完全一致（5 条）。
    - 临时实例与临时文件已清理，18080 生产实例未受影响。

## 10. 测试

- 单元测试（无网络/无特权）：`go test ./...` 全部通过（9 个包，117 项）。其中 `internal/upnp` 覆盖：
  - 错误码分类（500/728 表满，718 冲突，714 不存在，713 枚举结束，401 不支持）；
  - `goupnp` SOAP 层（httptest 模拟光猫：枚举到 713/上限 256、714/500、静默覆盖、传输失败自动重新发现重试一次、SOAP 业务错误不重新发现、跳过 403 干扰与无 WANIPConnection 描述）；
  - 描述前缀与自有识别（台账四元组匹配 / `lantern` 前缀 / adopt 但绝不 adopt 非自有 / 槽位被占不覆盖）；
  - 覆盖保护（非自有冲突 409 + existing、`overwrite` 才覆盖、自有允许更新、`GetSpecific` 盲区回归）；
  - 表满 64（枚举拒绝、厂商 500 竞态、对账不淘汰、降级状态与通知、KEEP 自有更新在满表仍允许）；
  - 对账重建（启动/周期/`sync`，重建通知标题与正文、非自有不重建、幂等第二轮无通知）；
  - 租约续期（`lease/2` 触发、永久条目永不续期、`last_applied_at` 更新）；
  - 公网 IP（首次基线不告警、未变不告警、变化写通知 + 广播 SSE + 更新 since、持久化跨重启不重复告警、错误保留基线、无效 IP 拒绝）；
  - 退避（2^n 封顶 5 分钟、路由器恢复后自动恢复与能力上报、优雅停止）；
  - 删除（自有按 id / 按 query、非自有无 force 409、负数合成 id 自动解码 + force、已消失条目幂等清台账、续期、手机器人 `SetCapabilities` 上报）；
  - 删除回读确认与 `deletable`（`FakeIGD.SimulateHuaweiDeleteRule` 模拟“Delete 返回 714 但枚举仍存在”→ `DeleteRejectedError`；714 且条目已消失 → 成功清理；路由器假成功但条目仍在 → 拒绝；其他 UPnP 错误码且条目仍在 → 拒绝；`deletable` 按本机 IPv4 集合计算、冲突/同步/POST 响应携带；`LocalIPv4s` 过滤回环/链路本地）。
- `only_local_targets` / `target_not_allowed`：`router.local_ip/local_ips/only_local_targets` 字段（含降级态、`/api/system.upnp.local_ip`）、预校验拒绝（`FakeIGD.Adds()` 为空、无台账/通知）、`OnlyLocalTargets=false` 放行、Fake 返回 `UPnP 402` → `TargetNotAllowedError{UPnPCode:402}` 而本机目标 402 仍为 `RouterError`、renew 预校验；API 侧 409 `code/upnp_code/allowed_ips` 形态（预校验无 `upnp_code`，路由端 402 带 `upnp_code:402`）。
- API handler 测试（`internal/api/portmappings_test.go`，FakeIGD）：GET 基线/降级、POST 201/409 冲突+existing/覆盖/400/409 table_full/502 router_error、DELETE 204/409 not_owned/404/400/负数 id+force、sync、renew、`/api/upnp/status`、`/api/system` 与 `/api/health` 的 `public_ip`/`upnp`；`deletable` 字段与 DELETE 409 `delete_rejected`（`code/upnp_code/error/existing`）及本机非自有映射可删、自有映射建后删 204。
- store 测试：迁移版本 [1,2,3]、`upnp_owned_mappings` CRUD/upsert 保留 created_at/device_id 清空/按 key 删除、`FindDeviceIDByIP`。
- 集成测试：见 §9.11（需真实光猫与 host 网络）。

## 11. 限制与未完成项

- 未重启光猫验证“重启是否保留映射”；实现按“重启即丢失”设计（启动对账重建），若实际保留则启动对账只做续期/漂移修复，天然兼容。
- 映射表容量 64 为 Phase 0 推断值（`LANTERN` 未提供覆盖容量的环境变量；`upnp.Options.Capacity` 可在代码中改）。若其他路由器容量不同，只能通过 500/728 + 回读自适应进入降级，不会自动探测容量。
- `AddAnyPortMapping` 未使用（可选；当前由用户指定端口）。
- 真机 `GetSpecificPortMappingEntry` 对内部客户端不是本机的旧条目返回 714（可能是固件只允许查询本机创建的条目）；实现以枚举为准避开之。
- 公网 IP 仅来自 `GetExternalIPAddress`，未加外部 HTTP 兜底（如 ifconfig.me）；路由器不可达时保留上次基线并记 `public_ip_ok=false`。
- 公网 IP 变化通知只写站内通知 + SSE；不做 DDNS 更新（主人决定），文档不承诺 DDNS。
- 非自有映射的负数合成 id 只编码 `(protocol, external_port)`；若同一 ID 对应条目在两次请求之间变化，删除以当时路由器上的实际条目为准（`force=true` 才允许删）。
- **华为光猫固件限制：`internalClient` 非本机的映射无法通过本机 UPnP 删除**（`DeletePortMapping` 返回 714 但条目仍在；`AddPortMapping` 到非本机返回 402）。LANtern 现在用 `deletable` 标注并返回 409 `delete_rejected`；真正清理这类条目（如 ZeroTier 遗留的 `UDP 54726 → 192.168.1.100`）需在对应设备上操作或在光猫管理页面删除。`deletable` 按本机全部非回环 IPv4 接口地址计算，光猫实际只认发 SOAP 请求的源地址（LAN 接口 IP），因此 `deletable=true` 的条目（如发往 tailscale IP 的）仍可能被拒绝并返回 `delete_rejected`。
- 通知冷却（10 分钟）按 key 内存记账，重启后清空；不持久化 cooldown。
- 前端未改动：`useLanternEvents` 尚未监听 `upnp` 事件（见 §6.9 提示），`TopBar` 的公网 IP 仍是占位；`PortMappingsView` 仍按旧骨架字段展示（`owned/source/leased` 等新字段待前端 worker 接入）。
- 旧骨架 `port_mappings` 表与 store 方法保留未删（兼容），不再有写入路径。
