# 测速增加上行带宽测试（item 42）— 后端实现说明与前端契约

> 分支 `lantern-dev/speed-upload-backend` · 只改 Go 后端 / 迁移 / docs / 测试，不改 `web/`（前端由另一 worker 同步实现）。
> 基线 main `6161fe4`，本分支在其上提交；迁移 `0014_speed_upload`。

## 1. 背景

原先 `internal/metrics/speed.go` 的 `httpSpeedRunner.Run` 只做 HTTP Range GET 下载（默认 `LANTERN_SPEED_URL=http://mirrors.aliyun.com/ubuntu/ls-lR.gz`，5MB，20s 超时）；`speed_samples` 只有下行列；`GET /api/metrics/speed` 的 `latest`/`series`/`summary` 只反映下行。

x99 实测（2026-12-28，容器 host 网络）：`POST https://speed.cloudflare.com/__up`（任意字节 body，200 OK）上传 5–10MB 耗时 2–3.3s，约 20–32 Mbps；`https://speed.cloudflare.com/__down?bytes=N` 约 26–44 Mbps；阿里云镜像下载约 2–4 Mbps 且不稳定（本分支临时实例实测：阿里云 10s 约 3.9 Mbps，Cloudflare 上行 5MB 约 2.08s ≈ 19.2–19.3 Mbps，Cloudflare 下行约 20–21.5 Mbps）。

## 2. 上传测速 runner（`internal/metrics/speed.go`）

- 新增接口 `UploadRunner`：
  ```go
  type UploadRunner interface {
      RunUpload(ctx context.Context, url string, bytes int64, timeout time.Duration) SpeedResult
  }
  ```
  返回的 `SpeedResult` 用下行同名字段承载本次上传：`Bytes`（实际上传的请求体字节数）、`DurationMS`、`TTFBMS`、`Mbps`（上传吞吐 = `bytes*8/duration_s/1e6`）、`OK`、`Error`；`runOnce` 把这些值复制到 `Up*` 字段。
- `httpUploadRunner`（默认实现，`Options.SpeedUploadRunner == nil` 时使用，与下载 runner 的注入方式一致）：
  - `POST url`，body 为 `bytes` 大小的零字节流（`io.LimitReader(zeroReader{}, bytes)`，不分配内存），显式设置 `Content-Length: bytes`、`Content-Type: application/octet-stream`、`User-Agent: LANtern/1.0 (speedtest)`。
  - 与下载相同限制：无代理（`Proxy: nil`）、`DisableKeepAlives: true`、最多 2 次同主机重定向，跨主机重定向拒绝。
  - `bytes <= 0` 时用 `DefaultSpeedUploadBytes`（5,000,000）；`timeout <= 0` 时用 `DefaultSpeedUploadTimeout`（20s）。
  - 响应：`client.Do` 返回后（即 body 已写完、收到响应头，TTFB）读并丢弃至多 64KB 响应体；200/201/204 等任意 2xx 视为成功；其它状态记 `Error = "HTTP xxx"`、`Bytes = 0`、`Mbps = 0`、`OK = false`。
  - **计时口径**：`start` 在发请求前，`end` 在响应体读完（至多 64KB）后，即**完整请求耗时（含 TTFB）**；与下载 runner `float64(n)*8/elapsed.Seconds()/1e6` 的公式一致。`TTFBMS` 为开始写 body 到收到响应头的耗时；对 Cloudflare `__up` 该值≈总耗时（服务端读完整个 body 才回 200），属正常。
  - 失败（超时/连接拒绝/非 2xx/重定向拒绝）：`OK=false`、`Mbps=0`、`Bytes=0`（`net/http` 不暴露已写出的字节数，中途失败按 0 记，`DurationMS` 为实际耗时）、`Error` 为截断到 240 字符的错误信息。
- `SpeedResult` 增加 `UpBytes / UpDurationMS / UpTTFBMS / UpMbps / UpOK / UpError` 字段（供 fake runner 与测试使用）。`SpeedResult` 仍是 JSON 对象，`TS/Bytes/...` 既有字段不变。

## 3. 配置与 Options

| 环境变量 | 默认值 | 说明 |
|---|---|---|
| `LANTERN_SPEED_UPLOAD_URL` | `https://speed.cloudflare.com/__up` | 上传端点。**显式设为空串（或纯空白）则禁用上传测试**（`os.LookupEnv` 区分「未设置」与「设为空」）；未设置时用默认值。 |
| `LANTERN_SPEED_UPLOAD_BYTES` | `5000000` | 每次上传的字节数，1..`1<<30`（与 `LANTERN_SPEED_BYTES` 同上限），非法值告警并回退默认。 |
| `LANTERN_SPEED_UPLOAD_TIMEOUT` | 跟随 `LANTERN_SPEED_TIMEOUT`（默认 20s） | 上传整体超时，钳制 1s..5m；非法值告警并回退 `LANTERN_SPEED_TIMEOUT`。 |

- `LANTERN_SPEED_URL` / `LANTERN_SPEED_BYTES` / `LANTERN_SPEED_TIMEOUT` 默认值**不变**（仍是阿里云镜像 / 5,000,000 / 20s）；`docker-compose.yml` 的 `LANTERN_SPEED_URL` 默认值也不改，仅在其下方新增 `LANTERN_SPEED_UPLOAD_URL/BYTES/TIMEOUT` 三行及注释。
- 建议（不改默认）：主人 18080 显式设了阿里云镜像的 `LANTERN_SPEED_URL`，与 Cloudflare 上传不同源、不可直接比较；如需同源对比可设 `LANTERN_SPEED_URL=https://speed.cloudflare.com/__down?bytes=5000000`。
- `metrics.Options` 新增：
  - `SpeedUploadURL string`：空 = 上传禁用（`metrics.New` 不会自动填默认，默认值由 `config.Load` 负责，避免单测误触网）；`SpeedUploadBytes int64`（<=0 用默认 5,000,000）；`SpeedUploadTimeout time.Duration`（<=0 用 20s）；`SpeedUploadRunner UploadRunner`（测试注入；nil 用 `httpUploadRunner{}`）。
- `config.Config` 新增 `SpeedUploadURL / SpeedUploadBytes / SpeedUploadTimeout`；`cmd/lantern/main.go` 传入 `metrics.Options`。
- `docker-compose.yml` 新增 `LANTERN_SPEED_UPLOAD_URL`（`https://speed.cloudflare.com/__up`）、`LANTERN_SPEED_UPLOAD_BYTES`（`5000000`）、`LANTERN_SPEED_UPLOAD_TIMEOUT`（`20s`）及注释说明。

## 4. 数据模型与迁移 `0014_speed_upload.sql`

追加式迁移（0001–0013 不变），重开幂等；v13 数据库原地升级，既有 116 条旧样本保留，新列默认 0/''/0：

```sql
ALTER TABLE speed_samples ADD COLUMN up_bytes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE speed_samples ADD COLUMN up_duration_ms REAL NOT NULL DEFAULT 0;
ALTER TABLE speed_samples ADD COLUMN up_ttfb_ms REAL NOT NULL DEFAULT 0;
ALTER TABLE speed_samples ADD COLUMN up_mbps REAL NOT NULL DEFAULT 0;
ALTER TABLE speed_samples ADD COLUMN up_ok INTEGER NOT NULL DEFAULT 0;
ALTER TABLE speed_samples ADD COLUMN up_error TEXT NOT NULL DEFAULT '';
```

- `store.SpeedSample` 增加 `UpBytes / UpDurationMS / UpTTFBMS / UpMbps / UpOK / UpError`；`InsertSpeedSample / ListSpeedSamples / LatestSpeedSample` 读写新列。
- `SpeedSample.UploadTested()`：`UpOK || UpError != "" || UpBytes > 0 || UpDurationMS > 0 || UpTTFBMS > 0`。
  - **旧样本 / mode=down / 上传禁用**：全部为默认值 → `UploadTested()==false` → JSON `up_ok: null`。
  - **上传失败**：`UpOK=false` 且 `UpError != ""`（或 `UpDurationMS > 0`）→ `UploadTested()==true` → JSON `up_ok: false` + `up_error`。
  - **上传成功**：`UpOK=true` → JSON `up_ok: true`。
- 迁移测试：`internal/store/speed_upload_test.go`（v13→v14 带数据升级、旧列/新列读写、幂等）；其余 store 测试的 schema 版本断言 13→14。

## 5. 采集流程（`SpeedService.runOnce`）

- 每次测速：
  1. **先下载**（`SpeedRunner.Run`，保持现状：`mbps/bytes/ttfb_ms/duration_ms/ok/error`）。
  2. **再上传**（仅 `mode=both` 且 `SpeedUploadURL != ""`）：在下载完全结束后串行执行，避免互相抢带宽；`SpeedUploadRunner.RunUpload`。
  3. 下载失败**仍测上传**：两者独立记录；`ok` 仅表示下载是否成功（向后兼容），`up_ok` 表示上传。样本写入一行。
  4. 服务停止（ctx cancel）发生在下载后或上传后：与现有逻辑一致，释放 busy 标志、**不写伪造样本**。
- 上传失败（超时/非 2xx/网络错误）→ `up_ok=false`、`up_error` 为简短错误（runner 为空时兜底 `"上传测速失败"`）、`up_mbps=0`，不影响下载 `ok`。
- `runOnce(ctx, mode)`：`mode` ∈ `both`（默认，定时与手动空 body）| `down`（仅下载，旧行为，不测上传、上行字段保持未测）。
- 完成后写库、清理过期样本、`lastRunAt/lastError`（仍为下载错误）、SSE 广播 `metrics` kind `speed`（载荷不变：`{"kind":"speed","at":ts}`）。

## 6. API 契约（`GET /api/metrics/speed?range=` 与 `POST /api/metrics/speed/test`）

### 6.1 `GET /api/metrics/speed?range=1d|7d|30d`

顶层新增：
```json
{
  "range": "7d", "from": 0, "to": 0,
  "url": "http://mirrors.aliyun.com/ubuntu/ls-lR.gz",
  "upload_url": "https://speed.cloudflare.com/__up",
  "upload_bytes": 5000000,
  "upload_timeout_ms": 20000,
  "interval_sec": 1800, "running": false, "last_run_at": 1798450690, "last_error": "",
  "latest": { ... }, "series": [ ... ], "summary": { ... }
}
```
- `upload_url`：当前上传端点，禁用时 `""`；`upload_bytes`、`upload_timeout_ms` 为生效值。

`latest` / `series[i]`（`SpeedLatest` = `SpeedPoint`）新增字段（**始终出现**，未测时数值为 0、`up_ok` 为 JSON `null`）：
```json
{
  "ts": 1798450657, "mbps": 3.87, "ttfb_ms": 18.92, "duration_ms": 10338.25, "bytes": 5000000, "ok": true, "error": "",
  "up_mbps": 19.28, "up_bytes": 5000000, "up_duration_ms": 2075.03, "up_ttfb_ms": 2075.02, "up_ok": true, "up_error": ""
}
```
**三态判定（前端必须按此）**：
- `up_ok === null`（或字段缺省，旧后端）→ **未测上行**（旧样本 / `mode:"down"` / 上传禁用）。
- `up_ok === false` → **上行测试失败**，`up_error` 为原因，`up_mbps = 0`。
- `up_ok === true` → **上行成功**，`up_mbps` 为上传 Mbps。

`summary` 新增（仅统计 `up_ok === true` 的样本，没有则全为 0）：
```json
{
  "avg_mbps": 85.22, "max_mbps": 528.41, "min_mbps": 2.22, "samples": 51,
  "up_avg_mbps": 19.28, "up_max_mbps": 19.28, "up_min_mbps": 19.28, "up_samples": 1
}
```
- 下行 `samples` 统计 `ok=true`；上行 `up_samples` 统计 `up_ok=true`；失败上行不计入下行/上行任何统计。

## 7. 前端配套契约（给前端 worker）

> 后端分支 `lantern-dev/speed-upload-backend` 已实现下列契约；前端 `web/src/api/types.ts` 与 `SpeedSection` 按此对接，不改后端字段。

### 7.1 `web/src/api/types.ts` 类型增量

```ts
export interface SpeedPoint {
  ts: number
  mbps?: number | null
  ttfb_ms?: number | null
  duration_ms?: number | null
  bytes?: number | null
  ok: boolean
  error?: string
  // 上行（可选：旧后端无这些字段）
  up_mbps?: number | null
  up_bytes?: number | null
  up_duration_ms?: number | null
  up_ttfb_ms?: number | null
  /** null/缺省 = 未测上行；false = 上行失败（见 up_error）；true = 成功 */
  up_ok?: boolean | null
  up_error?: string
}

export interface SpeedSummary {
  avg_mbps?: number | null
  max_mbps?: number | null
  min_mbps?: number | null
  samples?: number
  up_avg_mbps?: number | null
  up_max_mbps?: number | null
  up_min_mbps?: number | null
  up_samples?: number
}

export interface SpeedMetricsResponse {
  range?: string
  from?: number
  to?: number
  url?: string
  upload_url?: string
  upload_bytes?: number
  upload_timeout_ms?: number
  interval_sec?: number
  running?: boolean
  last_run_at?: number
  last_error?: string
  latest?: SpeedPoint | null
  series: SpeedPoint[]
  summary?: SpeedSummary
}

export type SpeedTestMode = 'both' | 'down'
```

- `startSpeedTest(mode?: SpeedTestMode)`：无参时保持现有 `POST /api/metrics/speed/test`（空 body = both，兼容旧后端）；传 `'down'` 时 body 为 `{"mode":"down"}`。响应仍 `202 {"accepted":true,"running":true}`；409 `{"code":"busy","error":"测速进行中"}`。
- 旧后端（无 `up_*`/`upload_*` 字段）时：`up_ok === undefined` → 视为未测，界面**不显示**上传卡片/图例/上行摘要（优雅降级）；`upload_url` 缺省时用 `url` 显示现有描述即可。

### 7.2 三态与空值

| 后端值 | 含义 | 前端展示 |
|---|---|---|
| `up_ok === true` | 上行成功 | `up_mbps`（Mbps），例如 19.28 |
| `up_ok === false` | 上行失败 | 失败标记 + `up_error`（可为空串；tooltip/副标题展示） |
| `up_ok == null` / 缺省 | 未测上行（旧样本 / mode=down / 上传禁用） | `—` / 不画上传柱（不要显示为 0 Mbps，也不要标失败） |

- `summary`：`up_samples > 0` 才显示上行平均/最高/最低；`up_samples === 0` 显示「—」或隐藏上行摘要。`summary.up_samples` 只含 `up_ok=true` 样本；失败样本不进统计。
- 下载失败（`ok=false`）与上传失败（`up_ok=false`）互相独立：`ok` 仅代表下载；某方向失败不影响另一方向展示。

### 7.3 `SpeedSection` UI 要求

- 卡片指标：除现有「最近下载」外新增「最近上传」指标（按上表三态；`latest.up_ok == null` 时显示 `—` 或「未测」）；旧后端无 `up_*` 则只显示现有下载卡片。
- 区间摘要：新增「上行平均 / 上行最高 / 上行最低 / 上行样本数」（`up_avg_mbps / up_max_mbps / up_min_mbps / up_samples`）；`up_samples === 0` 显示 `—` 或隐藏。
- 图表：分组/双色柱状图——下载蓝（现有 `CHART_COLORS.speed`）、上传绿（如 `CHART_COLORS.ok` 或新增 `upload` 色）；失败样本保留现有红色 fail 柱：下载失败（`ok=false`）与上传失败（`up_ok=false`）按方向分别着色/标注；`up_ok == null` 不画上传柱。图例增加「上传速度」（仅当响应中存在任一 `up_ok !== undefined` 的样本时显示）。
- tooltip：成功时同时列「下载速度 / 上传速度」（有上行时），以及 `up_ttfb_ms / up_duration_ms / up_bytes / up_error`（按需）；未测不显示上传行。
- description 文案：`定时下载测速（每 30 分钟自动，或手动触发）` → `定时下载+上传测速（每 30 分钟自动，或手动触发）`；可附 `data.url` 与 `data.upload_url`（`upload_url === ""` 时提示「上传测试已禁用」可选）。
- 手动按钮：保持一个「立即测速」（`POST /api/metrics/speed/test` 空 body = both）；如需「仅测下载」可再加一个次要动作调用 `startSpeedTest('down')`（可选，不影响主流程）；**没有 up-only**。
- 运行中状态：`running` 语义不变（下载+上传都完成才置 false）；SSE `metrics` kind `speed` 收到后照旧刷新查询即可。
- 旧后端降级：`data.upload_url === undefined` 时所有上传相关卡片、摘要、图例、tooltip 行全部隐藏，界面与现状一致。

### 7.4 前端验证建议

- `go run ./cmd/lantern` 临时实例 18082，`POST /api/metrics/speed/test` → `GET /api/metrics/speed?range=7d`：`latest.up_ok === true`、`up_mbps > 0`、`summary.up_samples >= 1`；`{"mode":"down"}` 后 `latest.up_ok === null`；旧样本 `up_ok === null`；上传端点不可达时 `up_ok === false` 且 `up_error` 非空；`LANTERN_SPEED_UPLOAD_URL=""` 时 `upload_url === ""` 且所有样本 `up_ok === null`。

### 6.2 `POST /api/metrics/speed/test`

- 兼容旧行为：空 body 或 `{}` = `mode:"both"`（既测下载也测上行，与定时一致）。
- 可选 body：`{"mode": "both" | "down"}`：
  - `down`：只测下载（旧行为），不测上传，样本上行字段为未测（`up_ok: null`）。
  - `both`（默认）：下载 + 上传。
  - **不提供 up-only**；其它任何值（含 `"up"`）→ `400 {"error":"无效的 mode（可选 both 或 down）"}`；非法 JSON → 400 `invalid JSON body: ...`。
- 成功 `202 {"accepted":true,"running":true}`；进行中 `409 {"code":"busy","error":"测速进行中"}`（与旧行为一致）。
- 实测（18082，v13 快照升级 v14，真实出网）：
- 空 body（both）：`latest` 下载 `mbps: 3.87, ttfb_ms: 18.92, duration_ms: 10338.25, bytes: 5000000, ok: true, error: ""`；上传 `up_mbps: 19.28, up_bytes: 5000000, up_duration_ms: 2075.03, up_ttfb_ms: 2075.02, up_ok: true, up_error: ""`；`summary`: `samples: 51`（含旧样本），`up_samples: 1, up_avg_mbps: 19.28, up_max_mbps: 19.28, up_min_mbps: 19.28`。
- 再一次 `{}`（both）：`latest` 下载 `mbps: 3.96`，上传 `up_mbps: 19.2, up_duration_ms: 2083.44, up_ok: true`；`summary.up_samples: 2, up_avg_mbps: 19.24, up_min_mbps: 19.2, up_max_mbps: 19.28`。
- **mode=down**：`{"mode":"down"}` → 202；`latest` 下载 `mbps: 3.94, ok: true`，`up_ok: null`、`up_mbps: 0`；未调用上传；`summary.up_samples` 保持 1（不变）。
- **非法 mode**：`{"mode":"up"}` 与 `{"mode":"bogus"}` → `400 {"error":"无效的 mode（可选 both 或 down）"}`。
- **上传不可达**（18083：`LANTERN_SPEED_UPLOAD_URL=http://127.0.0.1:1/`，下载改 `https://speed.cloudflare.com/__down?bytes=5000000`）：`latest` 下载 `mbps: 20.3, ok: true, error: ""`；上传 `up_ok: false, up_mbps: 0, up_bytes: 0, up_duration_ms: 0.38, up_error: "Post \"http://127.0.0.1:1/\": dial tcp 127.0.0.1:1: connect: connection refused"`；`summary.up_samples: 0`、上行统计全 0。
- **上传禁用**（18083 同 DB：`LANTERN_SPEED_UPLOAD_URL=''`）：`upload_url: ""`；`latest` 下载 `mbps: 21.54, ok: true`，`up_ok: null`，数据库行 `up_ok=0, up_error=''`。
- **SSE**：`GET /api/events` 收到 `event: metrics` `data: {"type":"metrics","payload":{"at":...,"kind":"speed"},"at":...}`（既有格式不变）。
- **18080 生产未动**：`GET http://127.0.0.1:18080/api/metrics/speed?range=1d` 仍无 `upload_url`/`up_*` 字段（旧镜像）；容器 `lantern` 镜像仍 `lantern:latest`、运行正常。临时进程、临时 DB、临时二进制均已清理，18082/18083 端口已释放。
- 测试：`go vet ./...` 无问题；`go test ./...` 368 项全部通过（含 `-race` 下 metrics/api/store 155 项）；新增单测——上传 runner（真实 `httptest` 接收字节与 Content-Length/头/吞吐公式、200/201/204、默认字节数、非 2xx/连接拒绝/超时/跨主机重定向/非法 URL）、`ParseSpeedMode`、runOnce both/down/上传失败/禁用/cancel/混合样本 summary、store 迁移 0014 带数据升级、API 新字段/mode/disabled 与 config 默认值与覆盖。

## 8. 验证与实测（x99，2026-12-28）

- **迁移兼容性**：`docker cp` 18080 生产 DB 只读快照（schema v13，`speed_samples` 116 行，无 `up_*` 列）→ 18082 起新二进制，自动升级到 v14：116 行全部保留，新列默认 0/''/0；`GET /api/metrics/speed?range=1d` 旧样本 `up_ok: null`、`summary.up_samples: 0`，`latest` 下载字段完整。全新 DB 与重复打开均幂等（单测覆盖）。
- **18082 真实出网（both）**：`POST /api/metrics/speed/test` 空 body，等待 `running=false`：`latest` 下载 `mbps: 3.87`（阿里云，`duration_ms: 10338.25`）、上传 `up_mbps: 19.28, up_bytes: 5000000, up_duration_ms: 2075.03, up_ttfb_ms: 2075.02, up_ok: true`；`summary.up_samples: 1, up_avg_mbps: 19.28`。再次 `{}`：下载 `mbps: 3.96`、上传 `up_mbps: 19.2, up_duration_ms: 2083.44, up_ok: true`；`summary.up_samples: 2, up_avg_mbps: 19.24, up_min_mbps: 19.2, up_max_mbps: 19.28`。
- **18082 mode=down**：`{"mode":"down"}` → 202；`latest` 下载 `mbps: 3.94, ok: true`，`up_ok: null`、`up_mbps: 0`；`summary.up_samples` 保持 1；确认没有发起上传。
- **18082 非法 mode**：`{"mode":"up"}`、`{"mode":"bogus"}` → `400 {"error":"无效的 mode（可选 both 或 down）"}`；`{}` → 202。
- **18082 SSE**：`GET /api/events` 连接期间触发测速，收到 `event: metrics` `data: {"type":"metrics","payload":{"at":1798450704,"kind":"speed"},"at":1798450704}`。
- **18083 上传不可达**：`LANTERN_SPEED_URL=https://speed.cloudflare.com/__down?bytes=5000000`、`LANTERN_SPEED_UPLOAD_URL=http://127.0.0.1:1/`：`latest` 下载 `mbps: 20.3, ok: true, error: ""`；上传 `up_ok: false, up_mbps: 0, up_bytes: 0, up_duration_ms: 0.38, up_error: "Post "http://127.0.0.1:1/": dial tcp 127.0.0.1:1: connect: connection refused"`；`summary.up_samples: 0`，上行统计全 0，下载样本 `ok=true` 不受影响。
- **18083 上传禁用**：`LANTERN_SPEED_UPLOAD_URL=''`：`upload_url: ""`；`latest` 下载 `mbps: 21.54, ok: true`，`up_ok: null`；DB 行 `up_ok=0, up_error=''`（未测）。
- **18080 生产未动**：未重启/未重建/未改卷；`GET http://127.0.0.1:18080/api/metrics/speed?range=1d` 仍无 `upload_url`/`up_*` 字段（旧镜像），容器 `lantern`（`lantern:latest`）运行正常。临时二进制、临时 DB、临时进程、18082/18083 均已清理。
- **测试**：`go vet ./...` 无问题；`go test ./...` 368 项全部通过（`-race` 下 metrics/api/store 155 项通过）。新增测试文件：`internal/metrics/speed_upload_test.go`、`internal/store/speed_upload_test.go`、`internal/api/speed_upload_test.go`、`internal/config/speed_upload_test.go`；既有 store 迁移测试 schema 版本断言同步 13→14。

---

## 9. 已知限制与流量提醒

- **第三方端点**：默认上传端点是 Cloudflare `https://speed.cloudflare.com/__up`（第三方公开测速服务），不是局域网内服务；上传数据为全零字节、不携带任何本机信息（仅 UA `LANtern/1.0 (speedtest)`）。端点不可用/限流时只记 `up_ok:false` + `up_error`，不影响下载、其他指标与主服务。
- **下载/上传不同源**：默认下载仍是阿里云镜像（主人 18080 显式设置了 `LANTERN_SPEED_URL`），与 Cloudflare 上传不可直接对比；同源对比可设 `LANTERN_SPEED_URL=https://speed.cloudflare.com/__down?bytes=5000000`。
- **定时流量**：默认每 30 分钟上传 5,000,000 字节 ≈ 5 MB/次 × 48 次/天 ≈ **240 MB/天 上行**（另加 240 MB/天下行）；如在意上行流量/运营商上行计费，可调小 `LANTERN_SPEED_UPLOAD_BYTES`、换端点、设 `LANTERN_SPEED_UPLOAD_URL=""` 关闭上传，或 `LANTERN_SPEED_INTERVAL=0` 关闭定时测速（手动触发仍可用）。
- **部署提醒（重要）**：主人 18080 当前显式设了 `LANTERN_SPEED_URL=aliyun` 且没有 `LANTERN_SPEED_UPLOAD_URL`；升级到含本改动的镜像后，未设置 `LANTERN_SPEED_UPLOAD_URL` 会**默认开启**每 30 分钟约 5 MB 的 Cloudflare 上传；若不想上传，请在 compose/环境变量显式设 `LANTERN_SPEED_UPLOAD_URL: ""`（compose 已给出默认值行，改成空串即可）。
- **单流顺序**：上传是单条 TCP 流顺序写；不并发多流，结果偏保守（与现有下载单流同口径）。
- **TTFB 口径**：`up_ttfb_ms` 是到响应头的时间；对读完 body 才回包的端点（如 Cloudflare `__up`）约等于总耗时，不是首字节回包时间。
- **中途失败字节数**：上传中途失败时 `up_bytes=0`（`net/http` 不暴露已发送量），仅保留 `up_duration_ms` 与 `up_error`。
- **不做 up-only**：`POST /api/metrics/speed/test` 只支持 `both`/`down`；需要只测上行时可临时设 `LANTERN_SPEED_URL` 为一个立即失败或空地址（不推荐，仅调试）。
- **前端旧字段**：`ok` 仍仅表示下载成功；上传是否成功看 `up_ok`；整体是否「至少有一个方向成功」由前端按需自行判定。
