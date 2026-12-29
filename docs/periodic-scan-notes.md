# 定时全量发现扫描（periodic scan）说明

> 2026-12-29 · 对应分支 `lantern-dev/hourly-scan`

## 背景

主人反馈「新设备发现这里有点太慢了」：此前全量发现扫描只在启动时和手动 `POST /api/scan` 时执行，被动 mDNS/SSDP 监听与 45s 探活只能覆盖已发多播或已有记录的设备。现增加**默认每 1 小时一次的定时全量扫描**，让新接入但未发多播/未被邻居表捕获的设备也能在下次定时扫描时被发现并告警。

## 行为

- **周期**：由环境变量 `LANTERN_SCAN_INTERVAL` 控制，默认 `1h`；接受 Go duration（`30m`、`1h`）或纯秒数（`3600`）；`0`、`0s`、`off`（大小写不敏感）关闭定时扫描；钳制在 **1m–24h**（超出会记录 config warning 并 clamp）；非法值回退默认 `1h` 并记录 warning。
- **起点**：启动扫描（`startup`）及其 `BaselineHold`（默认 15s）结束后才开始计时，第一轮定时扫描在 1 个周期之后触发；`SkipFirstScan` 时立即进入计时。
- **同一路径**：`monitor.periodicScanLoop`（`internal/monitor/periodic.go`）调用 `runScan(ctx, "scheduled")`，与手动扫描完全相同的完整发现流程（邻居表 → ARP /24 扫描 → mDNS → SSDP → tailscale 同步 → MAC 解析 → 指纹/分类）。
- **不重复排队**：到点时若已有扫描在运行（手动或启动扫描），**跳过该轮**并记日志 `periodic scan skipped: another scan is running`，不排队补扫；下个周期照常。
- **不受基线抑制**：只有 `startup` 扫描处于新设备基线窗口；`scheduled` 与 `manual` 一样先 `EndBaseline()`，新 MAC 正常创建通知（`new_device`）与 `device`/`scan` SSE 事件。
- **SSE 与状态**：与手动扫描共用 `scan` SSE 事件（`payload.trigger="scheduled"`）与各阶段进度。`GET /api/scan/status`（及 `/api/system`、`/api/health` 的 `scan`）新增：
  - `scan_interval_sec`：定时扫描周期秒数（`0` 表示关闭）
  - `next_scan_at`：下一次定时扫描时间（未启用/已取消时不出现）
  - `trigger` 新增取值 `scheduled`（原 `startup` / `manual`）
- **日志**：启用时 `periodic discovery scan enabled interval=…`；每轮 `periodic scan starting` / `periodic scan complete found=… new=… known=… duration_ms=…`；跳过时 `periodic scan skipped: another scan is running`；关闭时 `periodic discovery scan disabled`。
- **关闭**：`Service.Stop()` / 进程退出信号取消 ctx 后，定时循环立即退出并清空 `next_scan_at`，不阻塞关闭。
- **开销**：每轮约 20–25s（与手动扫描一致），每小时 1 次；相对原有探活循环可忽略。

## 配置

| 变量 | 默认值 | 说明 |
|---|---|---|
| `LANTERN_SCAN_INTERVAL` | `1h` | 定时全量发现扫描周期；`0`/`off` 关闭；钳制 1m–24h；非法值回退默认 |

已同步更新：`internal/config/config.go`、`cmd/lantern/main.go`（`monitor.Options.ScanInterval`）、`docker-compose.yml`、`Dockerfile`、`README.md` 环境变量表、`docs/product.md`（轻量原则改为「不做高频全量扫描……默认每 1 小时定时一次」）、`docs/phase1-core-notes.md`、`docs/roadmap.md`。

## 前端（最小改动）

- `web/src/api/types.ts`：`ScanStatus` 增加可选 `scan_interval_sec` / `next_scan_at`。
- `web/src/components/SettingsView.tsx`「扫描与探活」卡片：只读展示「定时全量扫描」（`每 1 小时` / `已关闭`）与「下次定时扫描」。
- `web/src/components/Sidebar.tsx`：侧栏紧凑状态卡在未扫描时显示 `定时 1h`（替代原 `探活 xs` 位置）；定时扫描进行时复用原有「扫描中 · 阶段」与完成 toast，不新增页面。
- 若后端未提供 `scan_interval_sec`（旧版本），显示 `—`，向后兼容。

## 测试

- `internal/config/scan_interval_test.go`：默认 `1h`、覆盖（`30m`、秒数）、`0`/`0s`/`off`/`OFF` 关闭、1m/24h 钳制+warnings、非法值回退默认+warnings。
- `internal/monitor/periodic_test.go`：
  - `TestPeriodicScanFiresAfterInterval`：按周期触发 `scheduled` 扫描并设置 `NextScanAt`；
  - `TestPeriodicScanSkipsWhileScanRunning` / `TestPeriodicScanSkipsOnErrScanRunning`：已有扫描运行时跳过、不记录错误；
  - `TestPeriodicScanStopsOnContextCancel`：ctx 取消后循环退出、不再触发、清空 `NextScanAt`；
  - `TestPeriodicScanWaitsForStartupDone`：等待启动扫描/基线结束才开始计时；
  - `TestPeriodicScanNotSuppressedByBaseline`：基线期间 scheduled 扫描会结束基线，新设备正常告警；
  - `TestScanStatusReportsIntervalZeroWhenDisabled`：关闭时 `scan_interval_sec=0`、`next_scan_at` 为空。

## 风险 / 备注

- 定时扫描期间会进行一次性 TCP 端口/HTTP 指纹（`enrichDevices`），对已知设备每小时一次轻量连接；如觉得频繁可调大 `LANTERN_SCAN_INTERVAL` 或设为 `off`。
- 扫描过程中若主人刚手动触发扫描（`scanCh`），两者互斥：手动扫描会等当前扫描结束后执行；定时扫描若发现正在运行则跳过本轮。
- `runScan` 的 `ScanStatus.Trigger` 现为 `startup|manual|scheduled`；前端已有 `trigger` 透传，无破坏性变更。
