# LANtern — LAN ↔ Tailscale 设备自动关联/合并后端实现笔记

> 2026-12-27 · 分支 `lantern-dev/links-backend`（基于 main `27c60c0`，已 rebase 到当时最新 main `a78706a`）· 范围：**只改 Go 后端、迁移、docs 与 API 测试**，不改 `web/`（前端按本文契约同步实现合并展示与「局域网 + Tailscale 组合」页面）。
>
> 目标：LAN 设备（`network="lan"`，MAC 为键）与 Tailscale 节点（`network="tailnet"`，`tailnet_id` 为键）**仍是两条独立 `devices` 记录**（不删除、不合并行；MAC/探测/历史与在线状态/OS 独立采集），后端额外计算关联关系并通过 API 暴露，前端把关联对渲染成一个合并设备。

## 1. 代码结构

- `internal/store/migrations/0010_device_links.sql`：新表 `device_links`；`devices` 新增列 `cur_addr TEXT NOT NULL DEFAULT ''`。
- `internal/links/links.go`：**纯函数**关联算法 `Compute(devices, manual, blocked) Plan`（无 I/O，便于单测），以及 `NormalizeName`、`HostnameUsable`、`IsLANIP`、`LANIPFromCurAddr`、`SimilarNames`。
- `internal/scanner/scanner.go` + `internal/scanner/links.go`：`Device` 新增 `CurAddr`、`Link *DeviceLinkView`、`LinkBlocked`；`DeviceLinkView` / `LinkedDeviceSummary` 与 `LinkSource*` / `LinkConfidence*` 常量。
- `internal/store/devices.go`：`deviceColumns`/`scanDevice`/`UpsertDevice`/`InsertDeviceIfMissing` 增加 `cur_addr`；`DeviceIdentity.CurAddr *string`（`nil` 不变，指向空串则清空）；`ListDevices`/`GetDevice`/`GetDeviceByMAC`/`GetDeviceByTailnetID` 统一填充 `Link`/`LinkBlocked`。
- `internal/store/links.go`：`DeviceLink`、`ListDeviceLinks`、`ListActiveDeviceLinks`、`GetActiveLinkForDevice`、`ReplaceDeviceLinks`、`SetManualLink`、`SetManualBlock`、`ClearManualOverrides`、`ClearManualOverridesForPair`、`AttachLinks`。
- `internal/monitor/links.go`：`RecomputeLinks(ctx)`（API 调用入口，按 `tailnetSyncMu` → `ingestMu` 加锁）与 `recomputeLinksLocked(ctx)`（已持锁时调用）。
- `internal/monitor/tailnet.go`：采集 `CurAddr`（新建 + `UpdateDeviceIdentity`，变化时广播 `cur_addr`）；`syncTailnet` 末尾重算。
- `internal/monitor/service.go` / `probe.go` / `enrich.go`：在 `ingest`（新建/IP 变化/上线翻转）、`applyConfirm` 上线翻转、`runScan` 末尾、`enrichDevices` 末尾调用重算。
- `internal/api/device_links.go`：`GET /api/device-links`、`POST /api/device-links`（`link`/`unlink`/`auto`）及校验、中文错误、SSE 广播；`internal/api/server.go` 注册路由；`internal/api/devices.go` 导出新增列、`POST /api/devices` 后重算。
- 测试：`internal/links/links_test.go`、`internal/store/links_test.go`、`internal/monitor/links_test.go`、`internal/api/device_links_test.go`。
- 既有迁移测试（`store_test.go`、`metrics_test.go`、`boards_test.go`、`phase3_test.go`）里升级后最新 schema 版本断言从 9 改为 10，并在回滚旧库的测试中一并回滚 version 10，测试语义不变。

## 2. 数据模型与迁移 `0010_device_links.sql`

不改 0001–0009。既有库平滑升级（v9 → v10）：`devices` 增加 `cur_addr`（旧行默认 `''`），`device_links` 新表为空（默认无关联，首次 tailnet 同步 / 扫描后自动补上）；重开幂等。

```sql
CREATE TABLE IF NOT EXISTS device_links (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    lan_device_id     INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    tailnet_device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    source            TEXT    NOT NULL,              -- auto_cur_addr|auto_hostname|auto_similar|manual
    confidence        TEXT    NOT NULL,              -- strong|weak
    reason            TEXT    NOT NULL DEFAULT '',
    manual_blocked    INTEGER NOT NULL DEFAULT 0,
    created_at        INTEGER NOT NULL DEFAULT 0,
    updated_at        INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX idx_device_links_pair ON device_links(lan_device_id, tailnet_device_id);
CREATE UNIQUE INDEX idx_device_links_active_lan ON device_links(lan_device_id) WHERE manual_blocked = 0;
CREATE UNIQUE INDEX idx_device_links_active_tailnet ON device_links(tailnet_device_id) WHERE manual_blocked = 0;
ALTER TABLE devices ADD COLUMN cur_addr TEXT NOT NULL DEFAULT '';
```

- 活跃关联（`manual_blocked=0`）：部分唯一索引保证**一个 LAN 只链一个 tailnet、一个 tailnet 只链一个 LAN**。
- 手动解除（`manual_blocked=1`）：按精确对 `(lan_device_id, tailnet_device_id)` 记录，阻止自动算法把该对重新关联；不影响两端与其它设备关联；一对只有一条（按 pair 唯一）。
- 删除设备：外键 `ON DELETE CASCADE` 自动清理其关联/解除行（`DeleteDevice` 走单条 `DELETE FROM devices`，连接 DSN 启用 `foreign_keys(1)`）。
- `source`/`confidence` 取值见 §3；`Reason` 为中文可解释理由。

## 3. 关联算法（`internal/links`）

对每个 tailnet 设备按优先级从高到低寻找匹配 LAN 设备（只匹配 `network="lan"` 且 **`is_gateway=false`** 的设备；网关/光猫不参与）：

| 优先级 | source | confidence | 条件 | reason 示例 |
|---|---|---|---|---|
| 1 | `auto_cur_addr` | `strong` | tailnet `cur_addr` 解析出的 IP 是 RFC1918 私网 IPv4（10/8、172.16/12、192.168/16；排除 100.64/10 CGNAT、公网、回环、链路本地）且等于某 LAN 设备当前 `ip`；且该 LAN 候选唯一 | `Tailscale 直连地址 192.168.1.49 与局域网 IP 一致` |
| 2 | `auto_hostname` | `strong` | 规范化后相等（tailnet 的 HostName 或 DNSName 首段任一对上 LAN hostname） | `主机名一致（dev-tm1604）` |
| 3 | `auto_similar` | `weak` | 保守相似：规范化后不等；较短侧长度 ≥ 6；较短侧的 token 序列（按空白/`-`/`_`/`.`/`:` 切分）是较长侧 token 序列的**前缀或后缀**（按分隔符边界）；候选唯一 | `主机名相似（workstation）` |
| — | 不匹配 | — | 以上都不满足（含 hostname 都不可用/都不同） | — |

**同名/相似多候选（歧义）处理**（`pickBest`）：当同一证据类型下有多个可用的 LAN 候选时依次收敛——
1. 优先**真实 OUI MAC**（非本地管理位 `U/L=1` 的随机 MAC），淘汰随机 MAC 候选（如 `02:aa:bb:...` 随机 MAC 的旧残留）；
2. 仍多个则优先**在线**（`online=true`）候选；
3. 仍多个则取 `last_seen` **最近**者（严格更大才胜出）；
4. 仍无法分出（完全并列）→ **不匹配**，记录到 `Plan.Ambiguous`（`{tailnet_device_id, kind, candidate_ids, reason}`），宁缺勿滥。

**tailnet 节点争抢同一 LAN 设备**（只会出现在 cur_addr 阶段，因为 hostname/similar 阶段最多每个 tailnet 一条边；同 IP 多个 LAN 也走上面的歧义规则）：按 `online` 优先 → `last_seen` 最近 → 较小 tailnet id 稳定排序贪心分配，其余不关联（`Plan.Matches` 中不出现；`Ambiguous` 仅记录同证据多个 LAN 候选的并列，不记录竞争落败者）。

**证据消失时的行为**（重算以当前证据为准，再叠加手动状态）：
- `cur_addr` 消失（切中继）：若仍有 strong hostname 证据，关联保留并降级为 `auto_hostname/strong`；否则关联解除。
- 只有 weak（`auto_similar`）证据且相似性消失：关联解除（除非是 `manual`）。
- `manual` link 永远保留，重算不得改写成自动来源；`manual_blocked` 永久阻止该对自动关联，直到用户 `auto` 清除覆盖。

**验证（x99 真实数据，2026-12-27）**：7 个 tailnet 节点、15 台 LAN 设备（含网关），自动结果恰好 2 对：
- LAN id 22 `192.168.1.49 demacbook-air`（`00:03:93:...` Apple，在线） ↔ tailnet id 17 `100.64.0.104 我的MacBook Air`（DNS `macbook-air.example-tailnet.ts.net`，`cur_addr=192.168.1.49:41641`）→ `auto_cur_addr/strong`，理由「Tailscale 直连地址 192.168.1.49 与局域网 IP 一致」。
- LAN id 5 `192.168.1.115 dev-tm1604` ↔ tailnet id 13 `100.64.0.107 dev-tm1604` → `auto_hostname/strong`，理由「主机名一致（dev-tm1604）」。
- LAN id 9 `192.168.1.114 demacbook-air`（`02:aa:bb:...` 随机 MAC，离线，同 hostname 的旧残留）未被关联：tailnet 17 已在 cur_addr 阶段被占用，不再进入 hostname 阶段；即使 `cur_addr` 消失，hostname 阶段两个候选 `{22, 9}` 也会由 `pickBest` 的「真实 OUI MAC > 在线」规则选中 22 而不会选中随机 MAC 的 9。
- 其余 tailnet 节点 `iphone-13-pro`、`Desktop`、`ipad-pro-11-4th-gen-wifi`、`workstation`（`cur_addr=203.0.113.11:2048` 公网 IP 忽略）、`cloud-host-1` 均未关联（无同名/同 IP LAN 设备；`ipad-4`、`myipad` 与 `ipad-pro-11-4th-gen-wifi` 不满足 exact/similar 规则）。

## 4. 采集与重算时机

- `syncTailnetNode`：新建 / 更新 tailnet 设备时写入 `cur_addr`（`UpdateDeviceIdentity{CurAddr: &curAddr}`，空串会清空旧值）；`CurAddr` 变化额外广播 `device`（`reason:"cur_addr"`）。
- `syncTailnet` 末尾（仍持 `tailnetSyncMu` + `ingestMu`）调用 `recomputeLinksLocked`。
- 独立入口 `monitor.RecomputeLinks(ctx)`（API `action:"auto"` 用）：按 `tailnetSyncMu` → `ingestMu` 顺序加锁（与 `syncTailnet` 一致，避免死锁）。
- LAN 侧触发：`ingest` 中设备新建 / IP 变化 / 上线翻转后；`applyConfirm` 上线翻转时；`runScan` 末尾；`enrichDevices` 末尾（反向 DNS/NetBIOS 学到新 hostname 后）；`POST /api/devices` 成功后。
- `ReplaceDeviceLinks` 幂等：活跃行 `(pair, source, confidence, reason)` 不变时保留 `id`/`created_at`/`updated_at`，仅变化时更新 `updated_at`；无任何变化不广播 SSE。

## 5. API 契约（精确 JSON）

所有响应 `Content-Type: application/json; charset=utf-8`、`Cache-Control: no-store`；错误统一 `{"error":"中文说明"}`（JSON 语法错误沿用 `{"error":"invalid JSON body: ..."}`）。

### 5.1 `Device` 新增字段（`GET /api/devices`、`GET /api/devices/{id}`、`POST/PATCH /api/devices`、SSE `device` 事件、JSON/CSV 导出）

旧字段不变，向后兼容。新增均为可选（`omitempty`）：

```json
{
  "id": 13,
  "mac": "",
  "ip": "100.64.0.107",
  "hostname": "dev-tm1604",
  "name": "", "note": "", "vendor": "",
  "type": "computer",
  "online": true,
  "is_gateway": false,
  "services": ["tailscale"],
  "network": "tailnet",
  "tailnet_id": "nPeer00000000006",
  "tailnet_dns_name": "dev-tm1604.example-tailnet.ts.net",
  "os": "linux",
  "type_reason": "Tailscale 节点 OS=linux",
  "type_confidence": 0.9,
  "open_ports": [],
  "cur_addr": "192.168.1.49:41641",
  "link": {
    "id": 1,
    "source": "auto_cur_addr",
    "confidence": "strong",
    "reason": "Tailscale 直连地址 192.168.1.49 与局域网 IP 一致",
    "linked_device_id": 22,
    "linked_device": {
      "id": 22,
      "network": "lan",
      "ip": "192.168.1.49",
      "mac": "00:03:93:00:00:03",
      "hostname": "demacbook-air",
      "name": "",
      "online": true,
      "type": "phone"
    }
  }
}
```

- `cur_addr?: string`：仅 tailnet 设备可能有（原始 `CurAddr`，可含 `:port`）；中继/无直连地址时不输出。LAN 设备永不输出该字段。
- `link?: {...}`：**仅当设备当前处于活跃关联时输出**（自动或手动）。对端设备（`linked_device`）是对称的：LAN 行的 `link.linked_device` 是 tailnet 摘要（含 `os?`，无 `mac`），tailnet 行的 `link.linked_device` 是 LAN 摘要（含 `mac?`，`os` 为空省略）。字段：
  - `id: number`：`device_links.id`（两边看到同一个 id）；
  - `source: "auto_cur_addr" | "auto_hostname" | "auto_similar" | "manual"`；
  - `confidence: "strong" | "weak"`（`manual` 恒为 `strong`）；
  - `reason: string`：中文可解释理由；
  - `linked_device_id: number`：对端设备 id；
  - `linked_device: {id, network, ip, mac?, hostname, name, online, os?, type}`：对端摘要，**不含 `link`（无递归）**、不含 `note`/`services` 等重字段。
- `link_blocked?: boolean`：仅当该设备涉及至少一条用户手动解除记录（`manual_blocked=1`）时为 `true`；未关联且从未被解除的设备不输出。可能同时存在 `link`（例如用户 unlink 了与 A 的对，又手动 link 到 B：`link` 指向 B 且 `link_blocked: true`）。前端可据此显示「已手动解除自动关联」提示。
- 未关联设备不输出 `link`（`omitempty`，不是 `null`）。

### 5.2 `GET /api/device-links`

返回全部 `device_links` 行（活跃关联 + 手动解除记录），按 `id` 升序：

```json
{
  "links": [
    {
      "id": 1,
      "lan_device_id": 5,
      "tailnet_device_id": 13,
      "source": "auto_hostname",
      "confidence": "strong",
      "reason": "主机名一致（dev-tm1604）",
      "manual_blocked": false,
      "created_at": 1798380000,
      "updated_at": 1798380000
    },
    {
      "id": 2,
      "lan_device_id": 22,
      "tailnet_device_id": 17,
      "source": "manual",
      "confidence": "strong",
      "reason": "用户手动解除关联",
      "manual_blocked": true,
      "created_at": 1798380100,
      "updated_at": 1798380100
    }
  ],
  "count": 2
}
```

- `links` 永远是非 null 数组（空为 `[]`），`count = len(links)`。
- `manual_blocked=true` 行：`source="manual"`、`confidence="strong"`、`reason="用户手动解除关联"`（或手工写入时的 reason）。
- 无 `?network=` 过滤（前端可按 `lan_device_id`/`tailnet_device_id` 连接设备列表自行过滤）。

### 5.3 `POST /api/device-links`（手动覆盖）

请求 JSON：

```json
{"lan_device_id": 22, "tailnet_device_id": 17, "action": "link" | "unlink" | "auto"}
```

校验（`link` / `unlink`）：`lan_device_id`、`tailnet_device_id` 必填正整数且不相同；两设备必须存在；`lan_device_id` 必须是 `network="lan"` 且 `is_gateway=false`；`tailnet_device_id` 必须是 `network="tailnet"`。`auto`：至少给一个 id；给了的 id 必须存在（正整数）。

| action | 行为 |
|---|---|
| `link` | 建立 `source="manual"`, `confidence="strong"`, `reason="用户手动关联"` 的活跃关联。**替换语义**：若 LAN 侧或 tailnet 侧已与别的设备（自动或手动）关联，删除冲突行；若该对已有 manual_blocked 行，一并清除。响应 200 `{"link": {device_links 行（含 manual_blocked:false）}}`。重复对同一对 `link` 幂等（保留原 id/created_at）。 |
| `unlink` | 删除该对的活跃关联（若有）并写入/保留该对的 `manual_blocked=true` 行（`reason="用户手动解除关联"`）；也允许对从未关联的一对直接标记禁止。响应 200 `{"ok": true, "link": null, "manual_blocked": true, "block": {device_links 行（manual_blocked:true）}}`。 |
| `auto` | 清除手动覆盖后立即重算并返回重算后的活跃关联。**给两个 id（一对）**：只清除该精确对的手动覆盖（link 或 block）；**只给一个 id**（`lan_device_id` 或 `tailnet_device_id`）：清除该设备涉及的全部手动覆盖（所有手动 link 与 block）。然后 `monitor.RecomputeLinks` 全量重算。响应 200 `{"ok": true, "link": {device_links 行} | null}`（返回目标设备的活跃关联；给了 tailnet 用 tailnet，否则用 lan；无关联时为 `null`）。monitor 未运行时 503 `{"error":"monitor 未运行，无法重算设备关联"}`。 |

错误：

| 场景 | 状态 | body |
|---|---|---|
| JSON 语法错误 / 字段类型错 | 400 | `{"error":"invalid JSON body: ..."}` |
| `action` 缺失/非法 | 400 | `{"error":"action 必须是 link、unlink 或 auto"}` |
| `link`/`unlink` 缺 id 或 id ≤ 0 | 400 | `{"error":"lan_device_id 和 tailnet_device_id 均为必填正整数"}` |
| 两 id 相同 | 400 | `{"error":"lan_device_id 与 tailnet_device_id 不能相同"}` |
| LAN id 不存在 | 404 | `{"error":"LAN 设备不存在"}` |
| tailnet id 不存在 | 404 | `{"error":"Tailscale 设备不存在"}` |
| `lan_device_id` 是 tailnet 设备 | 400 | `{"error":"lan_device_id 必须是局域网设备"}` |
| `tailnet_device_id` 是 LAN 设备 | 400 | `{"error":"tailnet_device_id 必须是 Tailscale 设备"}` |
| LAN 设备是网关 | 400 | `{"error":"网关设备不允许关联 Tailscale 设备"}`（`link`/`unlink` 均拒绝） |
| `auto` 两个 id 都缺 | 400 | `{"error":"auto 需要 lan_device_id 或 tailnet_device_id（至少一个）"}` |
| `auto` id 为负 | 400 | `{"error":"设备 id 必须是正整数"}` |
| `auto` 给的 id 不存在 | 404 | `{"error":"LAN 设备不存在"}` / `{"error":"Tailscale 设备不存在"}` |
| monitor 未运行（仅 `auto`） | 503 | `{"error":"monitor 未运行，无法重算设备关联"}` |

`link`/`unlink` 不依赖 monitor，monitor 未运行时仍可用（仅 `auto` 不可用）。

### 5.4 SSE

**复用 `device` 事件**，不新增事件类型。关联发生变化的设备各广播一次：

```json
{"type":"device","payload":{"id":13,"online":true,"reason":"link_change","device":{...完整 Device，含新 link / cur_addr / link_blocked...}},"at":1798380000}
```

- 触发时机：
  - monitor 自动重算改变了关联（新增/变更/解除/来源变化）：对 `LinkChangeSet` 涉及到的每个设备（两端）各一条 `reason:"link_change"`；
  - tailnet 节点 `CurAddr` 变化：该设备一条 `reason:"cur_addr"`（随后若有 link 变化还会有 `reason:"link_change"`）；
  - `POST /api/device-links` `link`：被替换掉的旧关联两端 + 新关联两端（去重）各一条 `link_change`；`unlink`：该对两端各一条 `link_change`；`auto`：清除手动覆盖涉及设备 + 重算变更设备各一条 `link_change`。
- 给前端 `useLanternEvents`：已订阅 `device` 事件的应用，在 `reason` 为 `link_change` 或 `cur_addr` 时同样处理即可（payload 带完整 `device`，可直接替换/刷新设备列表缓存；若前端只按 `online/offline/ip_change/update` 过滤 reason，请把 `link_change`、`cur_addr` 也纳入刷新条件；或者统一在收到任何 `device` 事件时 invalidate 设备列表）。
- 不新增 `device_link` 事件；`webhook.MapEvent` 对未知 reason（`link_change`、`cur_addr`）返回 nil，不产生 webhook 投递。

### 5.5 导出

- `GET /api/devices/export?format=json`：每行是 `Device` + `ip_history`，因此含 `cur_addr`、`link`、`link_blocked`（与 `/api/devices` 一致）。
- `GET /api/devices/export?format=csv`：在既有 `tags` 列后**追加** 5 列，旧列位置/含义不变：
  `cur_addr, linked_device_id, link_source, link_confidence, link_reason`
  （未关联时后 4 列为空字符串；JSON 列 `link` 不直接进 CSV，拆成这 4 列）。

### 5.6 其他

- 设备历史/告警：不新增通知类型，不改变新设备告警/baseline 逻辑；关联/解除不写 `device_events`。
- `/api/services`、健康目标等继续按设备 id 工作，不变；`/api/system` 的 `device_count`/`online_count` 仍按底层设备行统计（不合并）。

## 6. 给前端的合并展示提示（非后端强制）

- 从 `GET /api/devices` 取全部设备后，对每台设备若 `d.link` 存在，则 `d.link.linked_device` 是对端摘要（无递归）。建议只在「LAN 侧（或非 tailnet 侧且对端为 tailnet）」渲染一个合并节点，避免 LAN 与 tailnet 各渲染一次；或者按 `link.id` 分组去重。
- 合并设备主记录：LAN 设备（有 MAC/IP/厂商/类型/探测/历史）；补充信息来自 tailnet 侧（`os`、`tailnet_id`、`tailnet_dns_name`、`cur_addr`、Tailscale 在线状态）。`link.source`/`confidence`/`reason` 可用于展示「自动关联」标识与解释，`link.source === 'manual'` 显示「手动关联」。
- 未关联的 tailnet 设备按其原本方式单独展示；`link_blocked` 设备可提示用户「已手动解除自动关联」并提供「恢复自动关联」（`POST /api/device-links {"action":"auto", ...}`）。
- 「局域网 + Tailscale 组合」页面：可基于 `/api/devices` 的 `link` 自行组合 LAN 与 tailnet 两组节点；后端不提供单独的合并视图端点。

## 7. 测试

单测（无特权/无网络；临时 SQLite + httptest）：
- `internal/links/links_test.go`：规范化、有意义名字过滤（UUID/短名/localhost/纯数字/十六进制）、`LANIPFromCurAddr`（RFC1918 正例、CGNAT/公网/回环/链路本地/非法端口/DDNS 反例）、cur_addr 强匹配、网关与 CGNAT 排除、hostname exact（含 DNSName 首段与 `My-iPad` 规范化）、UUID/短名忽略、同名多候选（真实 OUI/在线优先；完全并列 → Ambiguous 且不关联）、similar 正反例（边界前缀/后缀、长度 ≥6、纯子串不匹配、相等不算 similar）、一对一与多 tailnet 竞争、manual/blocked、输入顺序无关、x99 真实快照恰好 2 对。
- `internal/store/links_test.go`：`cur_addr` 往返/清空/保留；`ReplaceDeviceLinks` 新增/幂等/重分配/仅 reason 更新保留 id+created_at/清空；`ListDevices`/`GetDevice`/`GetDeviceByMAC` 填充 `Link` 摘要；`SetManualLink` 替换冲突/幂等/未知设备；`SetManualBlock` 解除、阻止重新自动关联、重复幂等、对未关联对直接标记；重复 unlink/link 清 block；`ClearManualOverrides` / `ClearManualOverridesForPair`；设备删除级联清理 link；`TestMigration0010UpgradesV9DBWithData`（v9 带 LAN/tailnet 设备与事件 → 升级 v10 数据完整、`cur_addr` 默认空、新表可用且唯一约束/外键生效、重开幂等）。
- `internal/monitor/links_test.go`：tailnet 同步采集 `CurAddr` 并自动关联（cur_addr 与 hostname）、SSE `link_change`、`cur_addr` 消失降级保留 strong hostname 关联、LAN 上线/IP 变更后自动关联/解除、手动 link 与 manual_blocked 在重算后保持、弱 `auto_similar` 证据消失后解除。
- `internal/api/device_links_test.go`：auto 重算后 `/api/devices`/`/api/devices/{id}` 的 `cur_addr`/`link`/`linked_device` 摘要与 `/api/device-links` 行字段；`link` 手动覆盖替换自动关联并保留、`unlink` 返回与 `link_blocked`、对未关联对 unlink、blocked 对不被自动重连、按对 `auto` 与按设备 `auto` 清除覆盖并重算；SSE `device`（`reason:"link_change"`、payload 含带 link 的完整设备）；全部 400/404 校验；monitor 缺失时 `auto` 降级 503 而 `link/unlink` 仍可用；删除设备级联清理；CSV/JSON 导出新字段。

结果：`go vet ./...`、`go build ./...`、`go test ./...` 全部通过（291 项，14 个包）。

## 8. x99 实机验证（2026-12-27，临时实例 18082/18083 + `/tmp/lantern-links` 临时 DB/二进制/假 LocalAPI socket，未触碰 18080 生产容器、数据卷与 `lantern:latest` 镜像）

方法：`docker cp lantern:/data/.` 只读拷贝生产 DB 快照（v9，22 台设备、2413 条设备事件）；临时二进制 `CGO_ENABLED=0 go build` 到 `/tmp`，以 `LANTERN_ADDR=127.0.0.1:18082`、`LANTERN_DEGRADED=1`、`LANTERN_UPNP_DISABLED=1`、`HEALTH/DNS/SPEED/IPV6/PUBLIC_IP_INTERVAL=0`、`LANTERN_PROBE_INTERVAL=120s`、`LANTERN_TAILSCALE_REFRESH=10s`、真实 `/var/run/tailscale/tailscaled.sock` 只读启动。因 MacBook 在实测期间休眠真实 `CurAddr` 变为空，另起 18083 实例挂**假 LocalAPI Unix socket**（python 回放实测抓到的真实 tailscaled status JSON，MacBook peer `Online=true, CurAddr="192.168.1.49:41641"`）做完整 `cur_addr` 端到端验证。

- **迁移 v9 → v10**：`schema_migrations` 新增 `(10, 0010_device_links.sql)`；`devices` 有 `cur_addr` 列；22 台设备、2413 条事件保留；重启后迁移不重复、关联持久化（`manual_blocked` 行与自动行均在）。
- **自动关联（真实数据，首次启动即重算）**：
  - LAN id 5 `192.168.1.115 dev-tm1604` ↔ tailnet id 13 `100.64.0.107 dev-tm1604`：`auto_hostname` / `strong` / `主机名一致（dev-tm1604）`。
  - LAN id 22 `192.168.1.49 demacbook-air` ↔ tailnet id 17 `100.64.0.104 我的MacBook Air`：`auto_cur_addr` / `strong` / `Tailscale 直连地址 192.168.1.49 与局域网 IP 一致`（18083 回放 `CurAddr=192.168.1.49:41641` 时）；真实 18082 实例中 MacBook 休眠 `CurAddr` 为空、hostname 侧为中文名 `我的MacBook Air` 与 DNS 首段 `macbook-air` ≠ LAN `demacbook-air`（差一个 `de`），因此暂时无关联——符合「只有强证据才关联、宁缺勿滥」。
  - LAN id 9 `192.168.1.114 demacbook-air`（随机 MAC `02:aa:bb:...`，离线）未被关联；LAN id 7 网关 `192.168.1.1` 未参与；tailnet id 14 `workstation` 的 `cur_addr=203.0.113.11:2048`（公网）被忽略且无 LAN 同名设备 → 未关联；其余 4 个 tailnet 节点未关联。无任何误关联。
- **中继回退**（18083 回放 `CurAddr=""`）：10s 内完成同步 → tailnet 17 的 `cur_addr` 清空，关联从 `auto_cur_addr` 降级为 `auto_hostname`（DNS 首段 `macbook-air` ↔ LAN 22 `demacbook-air`，规范化相等），`strong` 保留；随后恢复 `CurAddr` 又回到 `auto_cur_addr`。
- **手动覆盖 / SSE**：
  - `POST {"lan_device_id":22,"tailnet_device_id":17,"action":"link"}` → 200 `link.source="manual"`；`GET /api/devices/22` 与 `/api/devices/17` 的 `link` 互指且 `linked_device` 摘要正确（含 `os`/`mac`）；SSE 收到 22/17 各一条 `event: device`（`reason:"link_change"`，payload.device 带完整 `link`）。
  - `unlink` → 200 `{ok:true, link:null, manual_blocked:true, block:{...}}`，两端 `link` 消失且 `link_blocked:true`，SSE 两端各一条 `link_change`。
  - `link` 另一对（22↔13）替换已有自动 5↔13 关联：SSE 依次广播 22、13（新）、5（旧关联解除）——替换语义生效。
  - blocked 对（22↔17）在后续 10s 周期同步重算中保持未关联（`manual_blocked:true` 行保留）；`POST {"lan_device_id":22,"tailnet_device_id":17,"action":"auto"}` → 200 并清 block、立即重算恢复 `auto_cur_addr`；重启后 `manual_blocked` 持久化、`/api/devices/22` 为 `link_blocked:true` 且无 `link`。
  - 错误：网关 `lan_device_id:7` → 400 `{"error":"网关设备不允许关联 Tailscale 设备"}`；未知 `lan_device_id:9999` → 404 `{"error":"LAN 设备不存在"}`；非法 `action:"bogus"` → 400 `{"error":"action 必须是 link、unlink 或 auto"}`。
  - CSV 导出末尾 5 列：LAN 22 行 `cur_addr=""`、`linked_device_id=17`、`link_source=auto_cur_addr`；tailnet 17 行 `cur_addr="192.168.1.49:41641"`、`linked_device_id=22`；未关联行为空。
- **清理**：临时进程全部停止（18082/18083 端口释放），`/tmp/lantern-links` 删除；生产容器 `lantern`（`lantern:latest`）未停止/重启/修改，`http://127.0.0.1:18080/api/health` 返回 200。

## 9. 已知限制

- 自动关联只在 `internal/links` 的规则内工作：不做 MAC OUI/厂商相似、端口/服务指纹、`os` 与 LAN 类型一致性校验；`workstation`（tailnet，`workstation-desktop`）当前没有对应 LAN 设备所以未关联。
- 无「手动 link 后解绑另一端」的专门动作；`unlink` 记录的是精确对（手动 link 的 A↔B 若用户只对 A↔C unlink，不会解除 A↔B；要清除某设备全部手动覆盖用 `auto` + 单设备 id）。
- `link_blocked` 是设备级的布尔提示（只要该设备有任意一条 manual_blocked 行即 true），不表示当前所有潜在对都被禁止；具体禁止对以 `GET /api/device-links` 的 `manual_blocked=true` 行为准。
- 重算为全量重算（设备数规模很小，O(设备数²) 上限在 links 包内按阶段线性扫描）；未做增量优化。
- `Ambiguous`（歧义原因）目前只保存在 `Plan` 中用于测试/解释，未持久化或通过 API 暴露（未关联设备仅表现为无 `link`）。
- 多 tailnet 节点同 IP 竞争落败者只表现为未关联，不记录在 `Ambiguous`。
- 不改变 `/api/system` 的 `device_count`/`online_count` 与通知/告警逻辑；webhook 不新增事件。
