# LANtern — 自定义拓扑面板（boards）后端实现笔记

> 2026-12-26 · 分支 `lantern-dev/boards-backend`（基于 main `573d782`）· 范围：自定义拓扑面板（画布）的 SQLite 持久化与 HTTP API。仅改 Go 后端、迁移、docs/README；**不改 `web/`**，前端按本文档契约对接。不改 `docs/product.md`、`docs/tech-stack.md`、`docs/roadmap.md`。
>
> 2026-12-26 增补（分支 `lantern-dev/board-hidden`，基于 main `cefbaba`）：**面板隐藏设备**——迁移 `0009_board_hidden.sql` 为 `topology_boards` 增加 `hidden` 列；`Board` 增加 `hidden` / `hidden_count`；POST/PUT 接受 `hidden`（见 §9）。隐藏是**按面板独立**的（每个自定义面板各自一份 hidden 列表；内置 LAN/Tailscale tab 不受影响）。

## 1. 代码结构

- `internal/store/migrations/0008_topology_boards.sql`：新表 `topology_boards`（见 §2）。
- `internal/store/boards.go`：`Board` / `BoardPosition` / `BoardPatch` 类型，`ListBoards`、`GetBoard`、`CreateBoard`、`UpdateBoard`、`DeleteBoard`；`MaxBoards = 20`、`ErrBoardLimit`。
- `internal/api/boards.go`：5 个 handler（`handleListBoards`、`handleGetBoard`、`handleCreateBoard`、`handleUpdateBoard`、`handleDeleteBoard`）、校验与中文错误、SSE `layout` 广播。
- `internal/api/server.go`：注册路由（与 `/api/webhooks` 等同一 `ServeMux` + `writeJSON/writeError` 模式；现有项目无鉴权中间件）。
- `internal/notify/notify.go`：新增 `EventLayout = "layout"`。
- 测试：`internal/store/boards_test.go`（CRUD、上限、损坏数据降级、v7→v8 带数据迁移/幂等）、`internal/api/boards_test.go`（httptest + 临时 SQLite：CRUD、全部 400 校验、20 面板上限、500 位置上限、PUT 部分更新/清空/404、删除后列表、浮点精度、SSE layout 事件）。
- 既有迁移测试（`store_test.go`、`metrics_test.go`、`phase3_test.go`）里“升级后最新 schema 版本”断言从 7 改为 8，测试语义不变。

## 2. 数据模型与迁移 `0008_topology_boards.sql`

不改 0001–0007。既有库平滑升级：`CREATE TABLE IF NOT EXISTS topology_boards`，迁移器记录 version 8，重开幂等；v7 库（含设备/通知/webhook 等既有数据）升级后数据完整。

```sql
CREATE TABLE IF NOT EXISTS topology_boards (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  positions TEXT NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
```

- `positions` 为 JSON 对象：键是设备 id 的十进制字符串（如 `"7"`），值是 `{"x":number,"y":number}`。原始浮点按 JSON 数值保存、原样返回（不使用 int 截断）。读取时若遇到非法/NaN/Inf 值会降级为空对象，不让坏行拖垮列表。
- 列表按 `created_at ASC, id ASC` 排序。
- **不存在的设备 id 仍原样保留在 positions 中返回**（读取时不过滤），由前端按当前设备列表过滤。`device_count` = positions 的键数量（含不存在的 id）。
- `updated_at` 单调不回退（`max(now, prev)`）。
- 20 个面板上限在 `INSERT ... SELECT ... WHERE (SELECT COUNT(*) FROM topology_boards) < 20` 中原子判断，并发创建不会超限。

## 3. API 契约

所有响应 `Content-Type: application/json; charset=utf-8`、`Cache-Control: no-store`。错误统一 `{"error":"中文说明"}`（超上限时另有 `"max":20`）。请求体上限 1 MiB（沿用 `decodeJSON`）。DB 操作带 5s 超时（继承请求 context）。

### Board 对象

```json
{
  "id": 1,
  "name": "常用设备",
  "positions": {"7": {"x": -120, "y": 40}, "1": {"x": 0, "y": 0}},
  "device_count": 2,
  "created_at": 1798260443,
  "updated_at": 1798260443
}
```

- `positions` 永远是非 null 对象（空为 `{}`）；`device_count` 等于其键数量；`created_at`/`updated_at` 为 Unix 秒。

### `GET /api/topology/boards`

200 `{"boards":[Board...],"count":N}`（无面板时 `boards` 为 `[]`，不是 null）。按 created_at、id 升序。

### `GET /api/topology/boards/{id}`

200 Board；不存在 404 `{"error":"面板不存在"}`；id 非正整数 400 `{"error":"无效的面板 id"}`。

### `POST /api/topology/boards`

请求体 `{"name":"常用设备","positions":{...}}`：

- `name`：必填字符串，去首尾空白后 1–40 个字符（按 Unicode 码点计数，非字节）。响应中返回去空白后的名字。
- `positions`：可省略或 `null`，默认 `{}`；提供时必须是 JSON 对象。
  - 键必须是正整数设备 id 字符串：仅 ASCII 数字、无正负号、无前导零（`"07"` 拒绝）、可解析为 int64 且 > 0。
  - 每个值必须是 `{"x":number,"y":number}` 对象，仅允许 `x`、`y` 两个字段（缺一不可，多余字段拒绝）；x/y 必须是 JSON 数值（字符串/布尔/null 拒绝），有限且 `|x|,|y| ≤ 20000`。
  - 最多 500 项。
- 最多 20 个面板（超过 400）。

成功 201 + 完整 Board。所有校验失败 400 `{"error":"..."}`。

### `PUT /api/topology/boards/{id}`（部分更新）

请求体 `{"name"?:..., "positions"?:{...}}`：

- 省略或 `null` 的字段保持不变；`{}` 请求体为 no-op 并返回完整 Board。
- `positions` 提供（非 null）则**整体替换**；`{}` 允许清空 positions；校验规则同 POST（1–500 项内的 x/y/键校验；注意 PUT 也校验 500 项上限）。
- 不存在 404 `{"error":"面板不存在"}`；id 非法 400。
- 成功 200 + 完整 Board（`created_at` 不变，`updated_at` 刷新）。

### `DELETE /api/topology/boards/{id}`

成功 204（空 body）；不存在 404 `{"error":"面板不存在"}`；id 非法 400。

### 错误示例（实测）

| 场景 | 状态 | body |
|---|---|---|
| name 为空/全空白 | 400 | `{"error":"name 不能为空（需 1–40 个字符）"}` |
| name 41 字符 | 400 | `{"error":"name 过长（最多 40 个字符，当前 41 个）"}` |
| name 非字符串 | 400 | `{"error":"name 必须是字符串"}` |
| positions 非对象 | 400 | `{"error":"positions 必须是 JSON 对象（键为设备 id，值为 {\"x\":number,\"y\":number}）"}` |
| 键非正整数 | 400 | `{"error":"positions 的键必须是正整数设备 id 字符串（收到 \"abc\"）"}` |
| 缺 y | 400 | `{"error":"positions[1] 缺少 y（需 {\"x\":number,\"y\":number}）"}` |
| x 非数字 | 400 | `{"error":"positions[1].x 必须是有限数字"}` |
| 坐标超范围 | 400 | `{"error":"positions[1].x 超出范围（|x| ≤ 20000）"}` |
| 位置超过 500 项 | 400 | `{"error":"positions 最多 500 项（当前 501 项）"}` |
| 第 21 个面板 | 400 | `{"error":"面板数量已达上限（最多 20 个）","max":20}` |
| 不存在 id | 404 | `{"error":"面板不存在"}` |
| 非法 JSON / 非对象 body | 400 | `{"error":"invalid JSON body: ..."}` / `{"error":"请求体必须是 JSON 对象"}` |

> 说明：请求体 JSON 语法错误沿用项目现有 `decodeJSON` 的 `invalid JSON body: <Go err>`（英文前缀）；业务校验错误全部中文。

## 4. SSE `layout` 事件（已实现）

- `notify.EventLayout = "layout"`；在 `POST/PUT/DELETE` 成功提交后广播（校验失败/404/超限不广播）：
  - `POST` → `{"board_id":<id>,"action":"created"}`
  - `PUT` → `{"board_id":<id>,"action":"updated"}`
  - `DELETE` → `{"board_id":<id>,"action":"deleted"}`
- `/api/events` 帧格式：`event: layout`，`data: {"type":"layout","payload":{"board_id":1,"action":"created"},"at":<unix秒>}`。
- **给前端 `useLanternEvents`（`web/src/hooks/useLanternEvents.ts`）的契约**：named 列表加 `'layout'`，`case 'layout'` 时 invalidate 面板列表查询（并刷新当前画布），例如：
  ```ts
  case 'layout': {
    const p = parsed.payload as { board_id?: number; action?: 'created'|'updated'|'deleted' } | undefined
    void queryClient.invalidateQueries({ queryKey: ['topology-boards'] })
    // 或按 p.board_id / p.action 精细刷新
    break
  }
  ```
  （查询键名由前端 worker 自行约定；后端仅保证事件名与 payload 字段如上。）
- webhook 映射未新增 `layout`（`webhook.MapEvent` 对未知事件返回 nil，不影响投递）；如需 webhook 事件可后续追加。

## 5. 限制与说明

- 不做服务端设备存在性校验：unknown id 保留在 positions（避免设备暂时离线/删除再恢复时丢布局）；前端按设备列表过滤显示即可。`device_count` 因此可能大于当前存在的设备数。
- 无鉴权（与现有全部 `/api/*` 一致，仅内网使用）；无分页（上限 20 个面板）。
- 面板与坐标只存 SQLite，不涉及 UPnP/网络/真实设备操作；不新增环境变量与 compose 变更。
- 后台的“局域网 / Tailscale”两个内置 tab 不受影响（前端自动布局逻辑）。
- 已知取舍：`positions` 键严格拒绝前导零，浮点坐标保留原值（不做取整/吸附）。

## 6. 测试

- 单测（无特权/无网络；临时 SQLite + httptest）：
  - `internal/store/boards_test.go`：空列表、创建（含浮点/未知 id/空 positions）、获取、404、改名保留 positions、整体替换 positions、清空 positions、no-op、created_at/id 排序、删除 204→404 语义、20 上限与删除后补位、损坏 JSON 降级为空、`TestMigration0008UpgradesV7DBWithData`（v7 带设备/通知/webhook → 升级到 8 → 数据完整、新表可用、重开幂等）。
  - `internal/api/boards_test.go`：空列表、POST 创建/201/默认 positions、GET 列表与单条/404/非法 id、全部 400 校验（name/positions/键/坐标/字段/500 项/非法 JSON/null/array body）、40 字符边界、±20000 边界、20 面板上限与删除后补位、PUT 部分更新（仅 name / 仅 positions / null 字段 / `{}` / 清空 / 校验 / 404 / 501 项）、DELETE 204→404→列表空、浮点精度、SSE `layout` created/updated/deleted 且失败不广播。
- 结果：`go vet ./...`、`go build ./...`、`go test ./...`（256 项通过，13 个包）全部通过。

## 7. x99 实机验证（2026-12-26，独立临时实例 18081 + `/tmp/lantern-boards` 临时 DB，未触碰 18080 生产容器/卷/镜像）

> 普通用户直接运行 `/tmp/lantern-boards/lantern`，`LANTERN_DEGRADED=1 LANTERN_UPNP_DISABLED=1 LANTERN_TAILSCALE=off` 且 `LANTERN_{HEALTH,DNS,SPEED,IPV6}_INTERVAL=0`（不触发真实 UPnP/主动探测）。

- 空库：`GET /api/topology/boards` → 200 `{"boards":[],"count":0}`。
- `POST {"name":"常用设备","positions":{"7":{"x":-120,"y":40},"1":{"x":0,"y":0}}}` → 201 `{"id":1,...,"device_count":2,...}`；`POST {"name":"空面板"}` → 201 `positions:{}`。
- `GET` → `count=2`；`PUT /1 {"name":"核心区"}` → 200 保留 positions；`PUT /1 {"positions":{"7":{"x":-121.5,"y":41.5},"999":{"x":5,"y":5}}}` → 200 整体替换且保留 name；`GET /1` 一致；`PUT /1 {"positions":{}}` → 200 `device_count=0`。
- `DELETE /1` → 204；再次 `DELETE /1` → 404 `{"error":"面板不存在"}`；`DELETE /2` → 204；`GET` → `{"boards":[],"count":0}`。
- 校验 400 实测：空白名、41 字符名、键 `abc`/`0`、`x=20001`、`x:"10"`、缺 `y`、501 项、20 个面板后第 21 个（`{"error":"面板数量已达上限（最多 20 个）","max":20}`）；`PUT /999` → 404。
- SSE：`curl -N /api/events` 收到 `event: hello`，随后 `event: layout` 依次 `created/updated/deleted`（`payload.board_id` 对应面板 id）。
- 平滑升级：`docker cp lantern:/data/lantern.db /tmp/lantern-boards/prod-snapshot.db`（只读拷贝，原卷只读），先用 python 只读确认其为 version 1–7（21 台设备、5 条通知、0 webhook）；再拷贝一份用新二进制在 18081 启动，自动从 7 升到 8：`schema_migrations` 含 `0008_topology_boards.sql`，`topology_boards` 表结构正确，21 台设备/5 条通知保留，`GET /api/topology/boards` 空列表，`POST` 创建成功（`id=1`，`positions {"16":{"x":-50,"y":25}}`）。
- 清理：停止临时进程、`18081` 端口关闭、删除 `/tmp/lantern-boards`；生产容器 `lantern`（`lantern:latest`）未被停止/重启/修改，`http://127.0.0.1:18080/api/health` 返回 200。

## 8. 给前端的偏差/提示

- 偏差：none（字段与校验按任务契约实现）；补充 2 个实现细节：① 请求体 JSON 语法错误沿用项目现有英文前缀 `invalid JSON body: <Go err>`；② `PUT` 接受 `"name":null` / `"positions":null` 视为省略。
- 未知设备 id 不过滤（见 §2）：前端渲染时按 `/api/devices` 过滤未匹配坐标，保存时按自身策略决定是否保留。
- 新端点仅 `GET/POST /api/topology/boards`、`GET/PUT/DELETE /api/topology/boards/{id}`；无 `GET /api/topology/boards/{id}` 之外的额外端点。

## 9. 面板隐藏设备（`hidden`，迁移 0009）

### 9.1 迁移 `0009_board_hidden.sql`

不改 0001–0008。既有库平滑升级（v8 → v9）：`ALTER TABLE topology_boards ADD COLUMN hidden TEXT NOT NULL DEFAULT '[]'`；已有面板的 `hidden` 自动为 `'[]'`（不隐藏任何设备），`positions`/`name`/时间戳原样保留；重开幂等。

### 9.2 Board 对象新增字段

```json
{
  "id": 1,
  "name": "常用设备",
  "positions": {"7": {"x": -120, "y": 40}, "1": {"x": 0, "y": 0}},
  "device_count": 2,
  "hidden": ["7", "99999"],
  "hidden_count": 2,
  "created_at": 1798260443,
  "updated_at": 1798260443
}
```

- `hidden`：设备 id 字符串数组（与 positions 键相同规则：正整数十进制、无正负号、无前导零、可解析 int64）。永远是非 null 数组（空为 `[]`）；按**首次出现顺序**保留，去重；`hidden_count = len(hidden)`。
- 与 positions 一样**不做设备存在性校验**：unknown id 原样保留（设备暂时离线/删除再恢复时不丢隐藏状态），前端按当前设备列表过滤。
- `positions` 与 `hidden` **互不联动**（后端不做任何自动增删）：若某设备同时有坐标且被隐藏，前端负责隐藏其显示；取消隐藏后若 positions 中仍有坐标则恢复原坐标，否则按未保存设备自动落位。保存隐藏时是否从 positions 移除坐标、恢复时是否写回坐标，均由前端决定并发起 `PUT`。
- 每个自定义面板的 hidden 列表相互独立，不影响其他面板，也不影响内置「局域网 / Tailscale」tab。

### 9.3 请求校验（POST/PUT）

- `hidden` 可省略或 `null`：POST 默认 `[]`；PUT 视为未提供、保持不变。
- 提供时必须是 JSON **字符串数组**，每项为合法设备 id 字符串（规则同 positions 键）；重复项自动去重；最多 500 项。否则 400 中文 error：

| 场景 | 状态 | body |
|---|---|---|
| `hidden` 非数组（对象/字符串/数字/布尔） | 400 | `{"error":"hidden 必须是设备 id 字符串数组"}` |
| 数组项非字符串（数字/null/对象等） | 400 | `{"error":"hidden 的每一项必须是设备 id 字符串"}` |
| 数组项非法设备 id | 400 | `{"error":"hidden 中的设备 id 必须是正整数设备 id 字符串（收到 "07"）"}` |
| 超过 500 项 | 400 | `{"error":"hidden 最多 500 项（当前 501 项）"}` |

- POST：`hidden` 可选，缺省/`null` → `[]`；`[]` 即无隐藏。
- PUT（部分更新）：`hidden` 提供（非 null）则**整体替换**列表；`[]` 清空；省略/`null` 不改。仅传 `hidden` 不影响 `name`/`positions`。
- 所有既有校验（name/positions/20 面板上限/404/非法 id 等）保持不变；其余未知字段继续被忽略。
- SSE：POST/PUT 成功（含仅更新 hidden）仍广播 `layout` 事件（`created` / `updated`）；校验失败不广播。

### 9.4 损坏数据降级（store 读取）

`hidden` 列若为非法 JSON、`null`、非数组或含非字符串元素 → 降级为 `[]`；非法 id 项被丢弃，重复项去重。写入时 store 同样做一次去重/合法 id 归一化。
