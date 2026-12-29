# LANtern — 随机 MAC 重复设备自动识别与合并（后端契约与实现笔记）

> 2026-12-28 · 分支 `lantern-dev/macmerge-backend`（基于 main `30fc3ea`）· 范围：**只改 Go 后端、迁移、docs 与测试**，不改 `web/`（前端按本文契约同步实现合并展示）。
>
> 目标：Apple 设备开启「私有 Wi-Fi 地址（随机 MAC）」后，同一台物理机在 `devices` 表里出现多条记录（每条 MAC 一行）。后端**不删除任何 `devices` 行**（每条 MAC 的 ARP/探活/历史/事件延续采集），而是计算「设备合并组」（一个 primary + 一个或多个 merged 次级），通过 API 暴露；前端把合并组渲染成一个设备/节点。现有 LAN ↔ Tailscale 关联（`device_links` / `Device.link`）保持不变，被合并的次级 LAN 设备若已关联 tailnet 节点，摘要里会带上该 tailnet 节点，供前端在组合拓扑把 tailnet 节点归到合并组。

## 1. 代码结构

- `internal/store/migrations/0011_device_merges.sql`：新表 `device_merges` 及索引（不改 0001–0010）。
- `internal/merge/merge.go`：**纯函数**合并算法 `Compute(devices, manual, blocked) Plan`（无 I/O、无 DB，可单测），以及 `Evaluate`、`IsRandomMAC`、`ModelMeaningful`、`IsAppleModel`、`IsAppleDevice`、`NormalizeHostname`、`SharedServices` 等导出辅助函数。
- `internal/scanner/merge.go` + `internal/scanner/scanner.go`：`MergeSource*` / `MergeConfidence*` 常量；`MergeDeviceSummary`；`Device` 新增 `MergedInto`、`MergedDevices`、`MergeBlocked`、`GroupOnline`。
- `internal/store/merges.go`：`DeviceMerge`、`ListDeviceMerges`、`ListActiveDeviceMerges`、`GetActiveMergeForDevice`、`GetActiveMergeForPair`、`ReplaceDeviceMerges`、`SetManualMerge`、`SetManualMergeBlock`、`ClearManualMergeOverrides`、`ClearManualMergeOverridesForPair`、`AttachMerges`。
- `internal/store/devices.go`：`ListDevices` / `GetDevice` / `GetDeviceByMAC` / `GetDeviceByTailnetID` 统一调用 `withLinks`（内部先 `attachLinks` 再 `attachMerges`），因此所有返回设备的 API/SSE/导出都带合并视图。
- `internal/monitor/merges.go`：`RecomputeMerges(ctx)`（API 调用入口，按 `tailnetSyncMu` → `ingestMu` 加锁，与 `RecomputeLinks` 一致）与 `recomputeMergesLocked(ctx)`（已持 `ingestMu` 时调用）。
- `internal/monitor/service.go` / `enrich.go` / `probe.go` / `tailnet.go`：重算时机见 §4。
- `internal/api/device_merges.go`：`GET /api/device-merges`、`POST /api/device-merges`（`link`/`unlink`/`auto`）及校验、中文错误、SSE 广播；`internal/api/server.go` 注册路由；`internal/api/devices.go` 导出新增列、`POST /api/devices` 后重算合并。
- 既有迁移测试（`store_test.go`、`metrics_test.go`、`boards_test.go`、`phase3_test.go`、`links_test.go`）里升级后最新 schema 版本断言从 10 改为 11，测试语义不变。
- 测试：`internal/merge/merge_test.go`、`internal/store/merges_test.go`、`internal/monitor/merges_test.go`、`internal/api/device_merges_test.go`。

## 2. 数据模型与迁移 `0011_device_merges.sql`

不改 0001–0010。既有库平滑升级（v10 → v11）：`device_merges` 新表创建为空（无合并，首次 monitor 重算 / 下一次扫描后自动补上）；现有 `devices`、`device_links`、`device_events` 数据完整保留；重开幂等。

```sql
CREATE TABLE IF NOT EXISTS device_merges (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    primary_device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    merged_device_id  INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    source            TEXT    NOT NULL,              -- auto_model_hostname|auto_hostname_services|auto_model_services|auto_hostname|manual
    confidence        TEXT    NOT NULL,              -- strong|weak
    reason            TEXT    NOT NULL DEFAULT '',
    manual_blocked    INTEGER NOT NULL DEFAULT 0,
    created_at        INTEGER NOT NULL DEFAULT 0,
    updated_at        INTEGER NOT NULL DEFAULT 0,
    CHECK (primary_device_id <> merged_device_id)
);
CREATE UNIQUE INDEX idx_device_merges_pair ON device_merges(primary_device_id, merged_device_id);
CREATE UNIQUE INDEX idx_device_merges_active_merged ON device_merges(merged_device_id) WHERE manual_blocked = 0;
CREATE INDEX idx_device_merges_active_primary ON device_merges(primary_device_id) WHERE manual_blocked = 0;
CREATE INDEX idx_device_merges_merged ON device_merges(merged_device_id);
```

- 合并组是**星形**：一行 `primary_device_id ← merged_device_id` 表示 `merged_device_id` 是 `primary_device_id` 的次级成员。一个 primary 可有多条活跃行（同一设备换了多次随机 MAC）；一台设备最多是一条活跃行的 `merged_device_id`（部分唯一索引 `WHERE manual_blocked = 0`）。
- 手动拆分（`manual_blocked=1`）：按用户给出的有序对 `(primary_device_id, merged_device_id)` 存一行，**算法按无序对处理**（两个方向都阻止自动再合并）；不影响两端与其它设备合并；同一对只有一行（按 pair 唯一）。
- 删除设备：外键 `ON DELETE CASCADE` 自动清理其合并行（`DeleteDevice` 走单条 `DELETE FROM devices`，DSN 启用 `foreign_keys(1)`）。删除 primary 后其余 secondary 变成独立设备；删除 secondary 只移除该成员行。
- `source`/`confidence` 取值见 §3；`reason` 为中文可解释理由。

## 3. 合并算法（`internal/merge`，纯函数）

### 3.1 参与资格

- 只针对 `network="lan"` 设备；`is_gateway=true`（网关/光猫）永不参与。
- 一对 (A, B) 要求**至少一方是随机 MAC**（`scanner.IsLocallyAdministered(mac)`，本机管理位 U/L=1；如 `02:aa:bb:...`、`02:aa:bb:...`、`02:aa:bb:...`）。**双方都是真实 OUI MAC 时绝不自动合并**（除非 manual）。
- 且**至少一方是 Apple 设备**：`vendor` 含 `apple`，或 services 含 Apple 专属服务（`companion-link`、`raop`、`airplay`、`asquic`、`rdlink`、`apple-mobile-device`），或 `model` 是 Apple 型号标识（`J617AP`、`J407AP`、`Mac14,2`、`iPhone15,2`、`iPad13,4`、`Watch7,1`… 正则 `j[0-9]{3}ap` / `mac[0-9]+,[0-9]+` / `iphone|ipad|ipod|watch|audioaccessory|homepod|apple[a-z0-9,]*` 等）。未知 vendor 的随机 MAC 与 Apple 设备配对也算。

### 3.2 有意义的值

- **有意义的 model**：去空白小写后非空、**含字母**（排除 `0,1,2` 这类纯数字/逗号串）、不匹配分辨率占位 `^\d+x\d+$`、不含路由器/占位词（`router`、`gateway`、`echolife`、`internetgateway`、`hg8`、`hs8`、`光猫`、`路由`、`unknown`、`none`、`n/a`、`-`）。因此 `Huawei EchoLife Series`、`0,1,2` 均无意义。
- **有意义的 hostname**：复用 `links.NormalizeName` + `links.HostnameUsable`——小写、取第一个 `.` 之前（去 `.local`/域名）、去空白与 `-`/`_`/`.`/`:` 后长度 ≥ 4，且不是纯数字、不是 ≥12 位纯十六进制（排除 UUID 如 `22222222-3333-4444-8555-666666666666`、hex id）。

### 3.3 证据与优先级（对每对合格设备）

| 优先级 | source | confidence | 条件 | reason 示例 |
|---|---|---|---|---|
| 1 | `auto_model_hostname` | `strong` | 规范化 hostname 相同且双方有意义的 model 相同 | `相同型号 J617AP 与主机名 myipad` |
| 2 | `auto_hostname_services` | `strong` | 规范化 hostname 相同，且 services 有交集（排除 `tailscale` 这类非证据标签）；且双方 model **不都是有意义且不相等**（model 一方无意义如 `0,1,2` 不阻挡） | `主机名一致（demacbook-air）且共享服务 airplay,asquic,companion-link,raop` |
| 3 | `auto_model_services` | `weak` | hostname 不同或缺失，但双方有意义的 model 相同且 services 有交集 | `相同型号 J617AP 且共享服务 companion-link` |
| 4 | `auto_hostname` | `weak` | 仅规范化 hostname 相同（无共享 services，且 model 不冲突、也不相同有意义） | `主机名一致（ipad）` |
| — | 不合并 | — | 以上都不满足 | — |

**冲突/拒绝规则**：
- 双方 model 都**有意义且不相等** → 直接拒绝（即使 hostname 相同、services 有交集）；避免同名不同型号误合并（如 MacBook 的 `Mac14,2` 与另一台 `J617AP`）。
- 仅 model 相同但无共享 service 且 hostname 不同/缺失 → 不合并。
- 仅 hostname 相同（无 model 支撑、无共享 service）→ weak `auto_hostname`，只在「核心已确定且唯一」时依附（见 3.4），不会在两个随机设备间自动合并。
- 设备默认 `type` 不参与判断。

### 3.4 分配策略（并查/核心归属，宁缺勿滥）

1. **手动合并**先构成固定星形组（`manual` 行），手动次级锁定，永不被自动改写；手动组整体作为一个「核心」，自动次级可继续并入该手动 primary。
2. **核心**= 未手动分组的真实 OUI MAC LAN 设备 + 每个手动组 primary（即使它是随机 MAC 也可作为核心）。
3. 对每个尚未归属的随机 MAC 设备，计算它与所有核心的 `Evaluate` 证据，取**最高优先级（rank 最小）**的证据；若在该优先级上命中**多个不同核心（并列）** → 记为 `Ambiguous`，**不合并**；唯一命中则把该随机设备作为该核心（手动组成员归到其 root primary）的次级。
4. 一个核心可有多个次级（同一设备换过多个随机 MAC）；随机设备本身不是核心（不会被作为主设备去吸附其他随机设备）。
5. **仅随机 MAC 的簇**（没有真实 MAC 核心，例如 iPad 还没在 LAN 上出现过真实 MAC）：只考虑 strong 证据（rank 1–2），按首选主设备规则选出 hub，其余成员必须各自**唯一**在最高优先级上匹配 hub（且证据为 strong，星形无歧义）才合并；否则保持独立。
6. 输入顺序无关（所有迭代按 id 排序或按确定的比较器）。
7. **手动拆分（blocked）**：该无序对永不自动合并（任一方向）。

**主设备（primary）选择**（仅决定手动/随机簇的 hub，以及手动重挂时的规则）：真实 OUI MAC（非随机） > 有用户命名 `name` > 在线 `online` > 最早 `first_seen`（0 视作无穷大） > 较小 id。

**手动 link 替换规则**（`SetManualMerge(primary=P, merged=M)`）：
- M 若当前是别组或 P 的次级，先从原组移除；P 若当前是别组的次级，先脱离原组（P 成为主设备）。
- M 若当前是某组 primary，其原有次级成员重新挂到 P 下（除非该成员与 P 被手动 block）；
- 清除 (P, M) 无序对的手动拆分 block；P 原有的其他次级保持不变；
- 全部在一个事务里完成，返回 `MergeChangeSet` 供 SSE 广播。

## 4. 采集与重算时机

`ReplaceDeviceMerges` 幂等：活跃行 `(primary, merged, source, confidence, reason)` 不变时保留 `id`/`created_at`/`updated_at`，仅变化时更新 `updated_at`；无任何变化不广播 SSE。

重算入口：
- `monitor.RecomputeMerges(ctx)`：独立入口（API `action:"auto"` 用），按 `tailnetSyncMu` → `ingestMu` 加锁（与 `RecomputeLinks`/`syncTailnet` 一致）。
- `recomputeMergesLocked(ctx)`（已持 `ingestMu`）调用点：
  - `enrichDevices` 末尾（反向 DNS/指纹/重分类之后——model/services 更新的关键时机）；
  - `runScan` 末尾（`recomputeLinksLocked` 之后）；
  - `ingest` 末尾（新建 / IP 变化 / 上线翻转 / 身份变化（hostname/model/services 学到新值））；
  - `applyConfirm` 上线翻转时；
  - `runProbeRound` 设备离线翻转时；
  - `syncTailnet` 末尾；
  - `Start` 时若 `SkipFirstScan` 则立即重算一次（生产默认有 startup scan，其末尾已重算）。
- API：`POST /api/devices` 创建后重算；`POST /api/device-merges` 的 `auto` 清除覆盖后重算。
- 自动重算只替换 `manual_blocked=0` 的自动行；`manual` 行与 `manual_blocked` 行始终保留。

## 5. API 契约（精确 JSON）

所有响应 `Content-Type: application/json; charset=utf-8`、`Cache-Control: no-store`；错误统一 `{"error":"中文说明"}`。

### 5.1 `Device` 新增字段（`GET /api/devices`、`GET /api/devices/{id}`、`POST/PATCH /api/devices`、SSE `device` 事件、JSON/CSV 导出）

旧字段不变，向后兼容。新增均为可选（`omitempty`）：

```json
{
  "id": 3,
  "mac": "00:03:93:00:00:01",
  "ip": "192.168.1.108",
  "hostname": "myipad",
  "name": "ipad pro",
  "network": "lan",
  "online": false,
  "merged_devices": [
    {
      "id": 21,
      "network": "lan",
      "ip": "192.168.1.106",
      "mac": "02:aa:bb:cc:dd:41",
      "hostname": "myipad",
      "name": "",
      "online": false,
      "type": "phone",
      "vendor": "随机 MAC",
      "services": ["companion-link"],
      "merge_source": "auto_model_hostname",
      "merge_confidence": "strong",
      "merge_reason": "相同型号 J617AP 与主机名 myipad"
    }
  ],
  "link": null
}
```

- `merged_into?: number`：仅**次级**设备输出——其所属合并组 primary 的设备 id。primary 与独立设备不输出。
- `merged_devices?: MergeDeviceSummary[]`：仅**primary**（有至少一个活跃次级成员）设备输出；按次级 id 升序。每个摘要不递归（不含 `link`/`merged_devices`）：
  - `id, network, ip, mac?, hostname, name, online, os?, type, vendor?, services?`（`services` 非空时输出数组，空时省略；`vendor` 非空时输出）；
  - `merge_source`: `auto_model_hostname | auto_hostname_services | auto_model_services | auto_hostname | manual`；
  - `merge_confidence`: `strong | weak`（`manual` 恒为 `strong`）；
  - `merge_reason`: 中文可解释理由（见 §3.3 示例）；
  - `has_tailnet_link?: boolean`：仅当**该次级 LAN 设备本身**有活跃 LAN↔Tailnet 关联（`Device.link` 指向 tailnet 设备）时为 `true`（为 `false` 时省略）；
  - `linked_tailnet_device?: {...}`：`has_tailnet_link=true` 时给出该 tailnet 设备的摘要（结构同 `Device.link.linked_device`：`{id, network, ip, mac?, hostname, name, online, os?, type}`）。
- `merge_blocked?: boolean`：该设备涉及至少一条 `manual_blocked=1` 行时为 `true`（与 `link_blocked` 语义一致：设备级提示）；未涉及时不输出。
- `group_online?: boolean`：**合并组任一成员（primary 或次级）在线**时为 `true`。输出在 primary 与每个次级上（即组内所有成员）；单设备或全组离线时不输出（`omitempty`，前端按 `false` 处理）。轮询列表/拓扑时用它做组的在线聚合；独立设备仍看自身 `online`。

说明与示例（真实 x99 数据）：
- 主设备 3：`merged_into` 无，`merged_devices: [{id: 21, ..., merge_source: "auto_model_hostname", merge_reason: "相同型号 J617AP 与主机名 myipad"}]`；组内都离线 → 无 `group_online`。
- 次级 21：`merged_into: 3`，无 `merged_devices`；其自身的 `link`（若有）保持不变。
- 主设备 22（在线）与次级 9：两者均有 `group_online: true`；22 有 `merged_devices: [{id: 9, ..., merge_source: "auto_hostname_services", merge_reason: "主机名一致（demacbook-air）且共享服务 airplay,asquic,companion-link,raop"}]`，9 有 `merged_into: 22`。
- 与 `Device.link` 的关系：`link` 仍在**原设备行**上（不复制到 primary）；前端把 `has_tailnet_link`/`linked_tailnet_device` 作为组合拓扑里把 tailnet 节点并入合并组的依据。

### 5.2 `GET /api/device-merges`

返回全部 `device_merges` 行（活跃合并 + 手动拆分 block），按 `id` 升序；`merges` 永远是非 null 数组（空为 `[]`），`count = len(merges)`：

```json
{
  "merges": [
    {
      "id": 1,
      "primary_device_id": 3,
      "merged_device_id": 21,
      "source": "auto_model_hostname",
      "confidence": "strong",
      "reason": "相同型号 J617AP 与主机名 myipad",
      "manual_blocked": false,
      "created_at": 1798388278,
      "updated_at": 1798388278
    },
    {
      "id": 3,
      "primary_device_id": 3,
      "merged_device_id": 21,
      "source": "manual",
      "confidence": "strong",
      "reason": "用户手动拆分",
      "manual_blocked": true,
      "created_at": 1798388316,
      "updated_at": 1798388316
    }
  ],
  "count": 2
}
```

`manual_blocked=true` 行：`source="manual"`、`confidence="strong"`、`reason="用户手动拆分"`（或写入时的 reason）。

### 5.3 `POST /api/device-merges`

请求 JSON：

```json
{"primary_device_id": 3, "merged_device_id": 21, "action": "link" | "unlink" | "auto"}
```

校验（`link` / `unlink`）：`primary_device_id`、`merged_device_id` 必填正整数且不相同；两设备必须存在；两者都必须 `network="lan"`；两者都不能是 `is_gateway=true`。`auto`：至少给一个 id；给了的 id 必须存在（正整数）；两个都给了且相同 → 400。

| action | 行为 | 响应 200 |
|---|---|---|
| `link` | 手动把 `merged_device_id` 合并到 `primary_device_id`（替换规则见 §3.4）。清除该对的手动拆分 block。重复幂等。 | `{"merge": {device_merges 行（manual_blocked:false, source:"manual", confidence:"strong", reason:"用户手动合并"）}}` |
| `unlink` | 把 A、B 拆开并禁止自动再合并这一对：删除该无序对的活跃行（若有），写入/保留 `manual_blocked=true` 行（`reason:"用户手动拆分"`）。也允许对从未合并的一对直接标记。 | `{"ok": true, "merge": null, "manual_blocked": true, "block": {device_merges 行（manual_blocked:true）}}` |
| `auto` | 清除手动覆盖后立即 `monitor.RecomputeMerges` 全量重算并返回该设备的活跃合并行。**给两个 id（一对）**：只清除该精确对（无序）的 manual/blocked 行；**只给一个 id**：清除该设备涉及的全部 manual/blocked 行。返回目标设备（给了 `merged_device_id` 用它，否则用 `primary_device_id`）的活跃合并行（作为 secondary 或 primary 均可），无则 `null`。monitor 未运行时 503。 | `{"ok": true, "merge": {device_merges 行} \| null}` |

错误：

| 场景 | 状态 | body |
|---|---|---|
| JSON 语法错误 / 字段类型错 | 400 | `{"error":"invalid JSON body: ..."}` |
| `action` 缺失/非法 | 400 | `{"error":"action 必须是 link、unlink 或 auto"}` |
| `link`/`unlink` 缺 id 或 id ≤ 0 | 400 | `{"error":"primary_device_id 和 merged_device_id 均为必填正整数"}` |
| 两 id 相同 | 400 | `{"error":"primary_device_id 与 merged_device_id 不能相同"}` |
| primary 不存在 | 404 | `{"error":"主设备不存在"}` |
| merged 不存在 | 404 | `{"error":"被合并设备不存在"}` |
| primary 是 tailnet 设备 | 400 | `{"error":"primary_device_id 必须是局域网设备"}` |
| merged 是 tailnet 设备 | 400 | `{"error":"merged_device_id 必须是局域网设备"}` |
| 任一设备是网关 | 400 | `{"error":"网关设备不允许参与设备合并"}` |
| `auto` 两个 id 都缺 | 400 | `{"error":"auto 需要 primary_device_id 或 merged_device_id（至少一个）"}` |
| `auto` id 为负 | 400 | `{"error":"设备 id 必须是正整数"}` |
| `auto` 两个 id 相同 | 400 | `{"error":"primary_device_id 与 merged_device_id 不能相同"}` |
| `auto` 给的 id 不存在 | 404 | `{"error":"主设备不存在"}` / `{"error":"被合并设备不存在"}` |
| monitor 未运行（仅 `auto`） | 503 | `{"error":"monitor 未运行，无法重算设备合并"}` |

`link`/`unlink` 不依赖 monitor，monitor 未运行时仍可用（仅 `auto` 不可用）。

### 5.4 SSE

**复用 `device` 事件**，不新增事件类型（`webhook.MapEvent` 对未知 reason 返回 nil，不新增 webhook 事件）。涉及合并变化的设备各广播一次完整 Device：

```json
{"type":"device","payload":{"id":3,"online":false,"reason":"merge_change","device":{...完整 Device，含 merged_into/merged_devices/merge_blocked/group_online...}},"at":1798388316}
```

- 触发时机：
  - monitor 自动重算改变了合并行（新增/变更/解除）：`MergeChangeSet` 涉及到的每个设备（两端）各一条 `reason:"merge_change"`；
  - `POST /api/device-merges` `link`：被替换/重新挂接/新增涉及的全部设备（去重）各一条 `merge_change`；
  - `unlink`：该对两端各一条 `merge_change`（即使本来没有活跃合并行，也刷新 `merge_blocked`）；
  - `auto`：清除手动覆盖涉及设备 + 重算变更设备各一条 `merge_change`。
- 给前端 `useLanternEvents`：收到任何 `device` 事件时 invalidate 设备列表缓存即可；`reason === "merge_change"` 时同时 invalidate `device-merges` 列表（payload 带完整 `device`）。

### 5.5 导出

- `GET /api/devices/export?format=json`：每行是 `Device` + `ip_history`，因此含 `merged_into`、`merged_devices`、`merge_blocked`、`group_online`（与 `/api/devices` 一致）。
- `GET /api/devices/export?format=csv`：在既有 `link_reason` 列后**追加** 5 列，旧列位置/含义不变：
  `merged_into, merged_device_ids, merge_sources, group_online, merge_blocked`
  - `merged_into`：次级设备的 primary id，否则空字符串；
  - `merged_device_ids`：primary 的次级 id 列表，`;` 分隔（升序），否则空字符串；
  - `merge_sources`：与 `merged_device_ids` 对应的 `<id>:<source>` 列表，`;` 分隔，例如 `6:manual;21:auto_model_hostname`；
  - `group_online`、`merge_blocked`：`true`/`false`。

### 5.6 其他

- 设备历史/告警：不新增通知类型，不改变新设备告警/baseline 逻辑；合并/拆分不写 `device_events`。每条 MAC 的历史与事件仍在各自设备行上。
- 在线/探活：**不改**探活逻辑（每条 MAC 照常探测、各自 `online`）；`group_online` 仅供前端聚合展示。
- `/api/system` 的 `device_count`/`online_count` 仍按底层设备行统计（不合并）；`/api/services`、健康目标等继续按设备 id 工作，不变。
- `DELETE /api/devices/{id}`：外键级联清理合并行。删除 primary 后其 secondary 变为独立设备（无 `merged_into`/`merged_devices`）；删除 secondary 仅移除该成员；下一次重算会按规则重新选 primary（若证据仍在）。

## 6. 给前端的合并展示提示（非后端强制）

- 从 `GET /api/devices` 取全部设备后：`d.merged_devices` 非空的是合并组主节点（渲染为一个设备/节点）；`d.merged_into` 指向某 primary 的次级行**不单独渲染**（折叠到 primary 下），典型地在设备列表/拓扑里显示「+N 合并」。
- 组的在线状态用 `group_online`（primary/次级均有）；组内具体哪个 MAC 在线看 primary `online` 与 `merged_devices[].online`。
- 合并来源与解释：`merged_devices[].merge_source/confidence/reason`；`merge_source === "manual"` 显示「手动合并」，其余显示「自动合并」并展示 reason。
- 手动拆分入口：`POST /api/device-merges {"primary_device_id": primaryId, "merged_device_id": memberId, "action": "unlink"}`；恢复自动：`action:"auto"`（给该对或给设备 id）；手动合并：`action:"link"`（`primary_device_id` 是合并后的主设备）。
- `merge_blocked` 设备可提示「已手动拆分/禁止自动合并」并提供「恢复自动合并」（`action:"auto"` + 设备 id）。
- 组合拓扑：次级成员摘要里的 `has_tailnet_link`/`linked_tailnet_device` 用于把 tailnet 节点并入合并组展示；主设备自身的 `link` 照旧。

## 7. 测试

- `internal/merge/merge_test.go`：x99 真实快照恰好 2 组（3←21 `model_hostname`、22←9 `hostname_services`）且其余不合并；输入顺序无关；`model_hostname`（大小写/`.local` 规范化、未知 vendor 随机 MAC + Apple model）；`hostname_services` strong、model 冲突（都有意义且不等）拒绝、hostname-only weak；`model_services` weak 正反例；无意义 model（`0,1,2`、`EchoLife Series`、空、纯数字）与不可用 hostname（UUID/短名）；网关、非 Apple、tailnet 排除；两个真实 OUI MAC 不自动合并；一台真实 MAC 多个随机 MAC；主设备首选顺序（真实 MAC > name > online > first_seen > id）；两核心并列 → Ambiguous 不合并、模型冲突的核心被跳过、优先级更高者唯一胜出；无传递性错误合并；仅随机 MAC 簇的强证据星形与弱证据不合并；manual 组/手动次级/blocked 双向；手动 primary 为随机 MAC 时的自动归属。
- `internal/store/merges_test.go`：`ReplaceDeviceMerges` 新增/幂等/仅 reason 更新保留 id+created_at/blocked 对跳过；`ListDevices`/`GetDevice` 的 `merged_devices` 摘要、`merged_into`、`group_online`、`merge_blocked`；`SetManualMerge` 替换/重新挂接（merged 原为 primary 的子级重挂、primary 原为 secondary 时脱离旧组）、幂等、清除 block；`SetManualMergeBlock` 解除/幂等/反方向、重复 link 覆盖 block；`ClearManualMergeOverrides` / `ClearManualMergeOverridesForPair`；删除设备级联清理（primary/secondary/blocked 行）；摘要携带 `has_tailnet_link`+`linked_tailnet_device`；`TestMigration0011UpgradesV10DBWithData`（v10 带设备/link/事件 → 升级 v11 数据完整、`device_links` 保留、新表约束/外键生效、重开幂等）。
- `internal/monitor/merges_test.go`：x99 场景自动合并 + `merge_change` SSE + 二次重算幂等不广播；手动 link/手动 block 在重算后保留且自动次级继续挂到组；`group_online`；`ingest` 新随机设备（同 hostname/model）自动并入；再次 ingest 后保持。
- `internal/api/device_merges_test.go`：空列表 `[]`/`count:0`；全部 400/404/503 校验与中文错误；`auto` 返回活跃行与 `/api/devices/{id}`、`/api/devices` 的 `merged_into`/`merged_devices`/`merge_blocked`/`group_online`（含摘要字段、无递归、tailnet link 摘要）；`link` 手动覆盖、`unlink` 返回 `block` 与 `merge_blocked`、单设备 `auto` 清除 block 并恢复自动、按对 `auto` 只清该对、手动合并保留；SSE `device` `reason:"merge_change"`（link/unlink/auto 与 monitor 重算）；monitor 缺失时 `auto` 503 而 `link`/`unlink` 仍可用；删除 primary/secondary 级联与 secondary 变独立；CSV 新列位置与取值、JSON 导出字段。

结果：`go vet ./...`、`go build ./...`、`go test ./...` 全部通过（318 项，15 个包）。

## 8. x99 实机验证（2026-12-28，临时实例 127.0.0.1:18092 + `/tmp/lantern-merge` 临时 DB/二进制）

方法：`docker cp lantern:/data/. /tmp/...` 只读拷贝生产 DB 快照（v10，22 台设备、2430 条设备事件、1 条 device_links），临时二进制 `CGO_ENABLED=0 go build`，以 `LANTERN_ADDR=127.0.0.1:18092`、`LANTERN_DEGRADED=1`、`LANTERN_UPNP_DISABLED=1`、`LANTERN_TAILSCALE=off`、各 `*_INTERVAL=0`、`LANTERN_PROBE_INTERVAL=120s`、`LANTERN_IFACE=enp7s0` 启动（未触碰 18080 生产容器、数据卷与 `lantern:latest` 镜像；18082 当时被其他临时进程占用，改用 18092）。

- **迁移 v10 → v11**：`schema_migrations` 新增 `(11, 0011_device_merges.sql)`；22 台设备、2430 条事件、1 条 device_links 保留；重启后迁移不重复（version 11 仅 1 行），合并行与 manual/blocked 持久化。
- **自动合并（真实数据，启动即重算）**：`GET /api/device-merges` 恰好 2 行：
  - `id 1`: `primary_device_id=3, merged_device_id=21, source=auto_model_hostname, confidence=strong, reason="相同型号 J617AP 与主机名 myipad"`；
  - `id 2`: `primary_device_id=22, merged_device_id=9, source=auto_hostname_services, confidence=strong, reason="主机名一致（demacbook-air）且共享服务 airplay,asquic,companion-link,raop"`。
  - `/api/devices`：id 22 有 `merged_devices`（摘要 id 9，`online:false`, `merge_source/confidence/reason`）且 `group_online:true`；id 9 `merged_into:22`、`group_online:true`；id 3 `merged_devices`（摘要 id 21）且无 `group_online`（全离线）；id 21 `merged_into:3`；其余设备（1/2/6/10/11/7/8 等）无合并字段；tailnet id 13 的 `link`（到 id 5）不变。
- **手动 link/unlink/auto 与 SSE**：
  - `unlink 3↔21` → 200 `{ok:true, merge:null, manual_blocked:true, block:{id:3, manual_blocked:true, source:"manual", reason:"用户手动拆分"}}`；`/api/devices/3` 与 `/api/devices/21` 均 `merge_blocked:true` 且无 `merged_into`/`merged_devices`；SSE 收到 3、21 两条 `reason:"merge_change"`。
  - 对另一对 `auto` 重算 → blocked 对保持未合并。
  - `link 3←6` → 200 `{merge:{source:"manual", confidence:"strong", reason:"用户手动合并"}}`；3 的 `merged_devices` 为 `[6, 21]`（解除前）；SSE 3、6 各一条 `merge_change`。
  - 按对 `auto 3-21` → 清除该对 block 并重算恢复 `auto_model_hostname`（id 3←21），手动 `3←6` 保留；`/api/device-merges` 3 行。
  - 重启后 manual/blocked/自动行均持久化；把次级 id 9 手动关联到 tailnet id 13 后，`/api/devices/22` 的摘要出现 `has_tailnet_link:true` 与 `linked_tailnet_device:{id:13, network:"tailnet", hostname:"dev-tm1604", os:"linux"}`。
- **CSV 导出**：`merged_into, merged_device_ids, merge_sources, group_online, merge_blocked` 五列在 `link_reason` 之后；primary 3 行 `merge_sources=6:manual;21:auto_model_hostname`，次级 21 行 `merged_into=3`，22/9 `group_online=true`，其余为空/false；JSON 导出设备行含 `merged_devices`/`merged_into`/`group_online`。
- **清理**：临时进程停止（18092 已释放），`/tmp/lantern-merge` 与快照副本删除；生产容器 `lantern`（`lantern:latest`）未停止/重启/修改，`http://127.0.0.1:18080/api/health` 返回 200。

## 9. 已知限制

- 自动合并只基于 `hostname/model/services/vendor/MAC 随机位`，不做端口/HTTP 指纹、用户命名相似、IP 段/位置推断。
- 只有随机 MAC 的设备组（尚无真实 MAC 核心）只在强证据下合并，且依赖首选主设备唯一；证据不足时宁可保持多条。
- `Plan.Ambiguous`（歧义原因）只保留在内存供测试/诊断，不持久化也不通过 API 暴露（表现为未合并）。
- 随机 MAC 设备同时匹配多个核心且并列时直接不合并（不尝试通过在线/最近在线打破并列——比 links 包更保守）。
- `merge_blocked` 是设备级布尔提示（只要该设备涉及任意一条 manual_blocked 行即 true），不表示所有潜在对都被禁止；具体禁止对以 `GET /api/device-merges` 的 `manual_blocked=true` 行为准。
- `group_online` 只表达组内是否有任一成员在线；不改变各设备行的 `online`、探活逻辑、`/api/system` 计数。
- 重算为全量重算（设备规模小，O(设备数²)）；未做增量优化。
- 不改变 `/api/system` 的 `device_count`/`online_count` 与通知/告警逻辑；webhook 不新增事件。
- 手动 `link` 的 (P, M) 若之前是手动拆分 block，会被清除；若 P 的某个原有次级 C 与 P 之间此前被手动拆分（blocked），C 不会被重新挂到 P 下。`manual_blocked` 是设备级提示，`blocked` 对（无序）以 `GET /api/device-merges` 的 `manual_blocked=true` 行为准。
- 单设备 `auto` 会清除该设备涉及的全部 manual/blocked 行（包括其作为 primary 或 secondary 的任意对）；若只想清除指定一对，请同时传两个 id。
