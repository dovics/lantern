# 实时设备感知说明（realtime detection）

> 2026-12-29 · 对应分支 `lantern-dev/realtime-detect`（基于 main `37b0e78`）

## 背景

原有实现每 `LANTERN_PROBE_INTERVAL`（默认 45s）一轮探活，设备回家/接入最慢要等一整轮；离线判定后回家也要等下一轮基础探活。本次新增三项互不冲突的实时机制，所有正向证据仍走原有 `Tracker.Confirm` / `applyConfirm` 路径（`SetOnline(true)` + `online` 设备事件 + SSE `device`，已在线设备只静默推进 `last_seen`，不刷 SSE）。

## 1. netlink 邻居事件订阅

- 文件：`internal/scanner/neigh_watch.go`（跨平台解析/过滤纯函数）、`internal/scanner/neigh_watch_linux.go`（Linux `NETLINK_ROUTE` 订阅，加入 `RTNLGRP_NEIGH` 组）、`internal/scanner/neigh_watch_other.go`（非 Linux 空实现）。
- 消息：`RTM_NEWNEIGH` / `RTM_DELNEIGH`，解析 `ndmsg`（family、ifindex、NUD state、NTF_ROUTER）与 `NDA_DST` / `NDA_LLADDR` 属性。`NudStateName` 与邻居表状态词汇一致（REACHABLE / PERMANENT / NOARP / DELAY / PROBE / STALE / INCOMPLETE / FAILED）。
- 过滤（`FilterNeighborEvent`）：仅 `AF_INET`、仅 LAN 网卡 ifindex、仅 LAN 子网（与探活/邻居表相同忽略规则：可忽略 IPv4、零/广播/多播 MAC 丢弃）；正向事件必须有单播 MAC；`DEL/FAILED/INCOMPLETE` 提示事件允许无 MAC（`DELNEIGH` 通常不带 LLADDR）。
- 行为：
  - 正向（REACHABLE/PERMANENT/NOARP 且带 MAC）：按 MAC 限流 5s 后入队 → `handleRealtimeEvidence`：已知设备（同 IP）走 `applyConfirm`；已知 MAC 新 IP 走标准 `ingest`（记 `ip_change` + 上线）；新 MAC 走标准 `ingest`（新设备发现 + `new_device` 告警，遵守启动基线）；IP 已被其它 MAC 占用的冲突观测不确认、不建行（安全模块已记录）。
  - 非正向（DELNEIGH/FAILED/INCOMPLETE）：只记录离线提示键（`ip:` / `mac:`），供快速探活提前纳入候选，**绝不**翻转离线。
  - 不可用（权限/内核拒绝）时 debug 日志记录一次并静默退出；读取错误 1s..30s 指数退避重连；ctx 取消干净退出。
- 依赖：仅 `golang.org/x/sys/unix`（go.mod 已有，无新增依赖），测试不依赖真实 netlink。

## 2. AF_PACKET 被动嗅探（ARP）

- 文件：`internal/scanner/packet_sniff.go`（ARP 帧解析、子网/MAC 过滤、限流器纯函数）、`internal/scanner/packet_sniff_linux.go`（`AF_PACKET` 套接字）、非 Linux 空实现位于 `internal/scanner/neigh_watch_other.go`。
- 套接字：`socket(AF_PACKET, SOCK_RAW|SOCK_CLOEXEC, htons(ETH_P_ARP))`，bind 到 LAN 网卡 ifindex；`PACKET_IGNORE_OUTGOING=1`（避免看到本机发出的帧），500ms 读超时便于响应 ctx 取消。`EPERM/EACCES` 视为能力不可用 → 日志一次并静默降级（其余检测照常）。
- 解析：`ParseARPFrame` 仅接受 Ethernet + IPv4 ARP（EtherType 0x0806、htype=1、ptype=0x0800、hlen=6、plen=4、长度 ≥ 42 字节）；ARP 请求与应答都取**发送者** spa/sha 作为在场证据（`Source="arp-sniff"`）。畸形/截断/VLAN/非 ARP 帧一律忽略，不 panic。
- 过滤（`ARPPresenceFilter`）：发送者 IP 必须在 LAN 子网、非可忽略地址；MAC 必须为单播；跳过自身 IP/MAC。
- 限流：`PresenceRateLimiter` 按 `ip|mac` 每 5s 至多一次动作；默认队列 256（`realtimeCh`），满则丢弃不阻塞 watcher。已知设备走 `applyConfirm`（在线不刷 SSE），未知设备走 `ingest` 被动发现。
- 冲突：已知 IP 被另一 MAC 声称 → 不确认原设备、不建立冲突行，仅喂安全观察器。
- CPU 开销：套接字协议为 `ETH_P_ARP`，内核只把 ARP 帧复制进接收缓冲区，TCP/UDP/ICMP/广播风暴在内核层丢弃；用户态对每个帧只解析固定 42 字节头并立刻丢弃非 ARP/畸形帧，单 goroutine 读循环；再加上按设备 5s 限流，DB 写入有上界。相比全量抓包几乎为零。
- 可选 DHCP 解析未实现（ARP 已覆盖同类在场证据，保持实现简单）。

## 3. 最近离线设备的短周期快速探活

- 文件：`internal/monitor/fastprobe.go`；store 新增 `OfflineSinceByDevice`（`internal/store/notifications.go`，无新迁移，schema 仍 14）。
- 配置：
  - `LANTERN_FAST_PROBE_INTERVAL`：默认 `5s`；接受 Go duration 或纯秒数；`0`/`0s`/`off` 关闭；钳制 1s–60s；非法值回退默认并记 warning。
  - `LANTERN_RECENT_OFFLINE_WINDOW`：默认 `5m`；`0`/`0s`/`off` 关闭快速探活；钳制 10s–1h；非法值回退默认并记 warning。
  - 二者任一为 0 即不启动快速轮。
- 选择（纯函数 `selectFastProbeCandidates`）：LAN 非 self 设备、当前离线、有 IP 且在子网内；最近一次 `offline` 事件发生在窗口内，或存在窗口内的离线提示（`ip:`/`mac:` 键）。窗口外长期离线设备不再被快速探测，网络保持安静。
- 执行：每 tick 最多 8 并发；每设备 `probeDeviceForFast` = 现有 `MultiProber`（ICMP→TCP）+ 与基础轮一致的 ARP 单包兜底（`ProbeTimeout*2` 超时）。与基础轮共享 per-device in-flight 互斥（`tryBeginProbe`/`endProbe`），避免重复发包和 Tracker 竞态。
- 结果：仅正向生效——成功立即 `applyConfirm`（`SetOnline(true)` + `online` 事件 + SSE）；失败**不**调用 `Tracker.Miss`、不写 offline 事件、不改 offline 时间，离线判定仍归 45s 基础轮。
- 日志：启动/关闭 `fast probe enabled/disabled`（Info）；找到设备仅 Debug；无每 tick 刷屏。
- 流量估算：窗口中若有 k 台设备，每 5s 对每台发 1 个 ICMP（1s 超时）→ 未响应时 TCP 端口 80/443/22/445/62078 并发拨号（超时 1s）+ 单包 ARP；k=1 约 12 次/分钟、k=3 约 36 次/分钟，均为已有基础轮同款探测；窗口（默认 5m）过后自动停止。
- 状态暴露：`ScanStatus` 新增 `fast_probe_interval_sec`、`recent_offline_window_sec`、`fast_probe_enabled`；`GET /api/scan/status` 扁平字段同步新增，`/api/system` 与 `/api/health` 的 `scan` 对象随 `ScanStatus` 自动带出。前端 `web/src/api/types.ts` 增加可选字段，`SettingsView.tsx`「扫描与探活」卡片只读展示「快速探活（刚离线设备）」。

## 环境变量

| 变量 | 默认值 | 说明 |
|---|---|---|
| `LANTERN_FAST_PROBE_INTERVAL` | `5s` | 最近离线设备快速探活周期；`0`/`off` 关闭；钳制 1s–60s；非法值回退默认 |
| `LANTERN_RECENT_OFFLINE_WINDOW` | `5m` | 离线后仍被快速探活的窗口；`0`/`off` 关闭快速探活；钳制 10s–1h；非法值回退默认 |

已同步：`internal/config/config.go`、`cmd/lantern/main.go`、`docker-compose.yml`、`Dockerfile`、`README.md` 环境变量表、`docs/product.md`、`docs/phase1-core-notes.md`、`docs/roadmap.md`。

## 限制与已知注意事项

- **无线 AP 隔离**：AP 的客户端隔离/组播转单播策略可能使 ARP 帧在客户端之间不可见；被动嗅探只看得到到达 x99 网卡的 ARP（主机自身通信、广播 ARP、网关转发的 ARP）。此时仍依赖 netlink 邻居事件（本机内核学到的邻居）与基础/快速探活兜底。
- **netlink 只看到本机内核学到的邻居**：没有向 x99 发过流量的设备不会出现在邻居表/事件里；这不是抓包，不能替代 ARP 扫描。
- **容器前提**：`--network host` + `cap_add: [NET_RAW]`（现有 compose 已满足）。netlink 邻居订阅无需特权；AF_PACKET 需要 `NET_RAW`，缺失时静默降级。
- **离线提示不翻转状态**：`DELNEIGH`/`FAILED`/`INCOMPLETE` 只让设备更早被快速探测；真正的离线判定仍是 2 连 miss / 宽限期（基础轮）。
- **快速探活上限**：仅覆盖窗口内刚离线设备，长期离线设备仍按 45s 基础轮探测；快速轮失败不发 offline 事件也不会重写 `online_since`/`disconnects`。
- **IP 冲突/换 IP**：冲突观测不确认、不建行；已知 MAC 以新 IP 出现会按 `ingest` 记 `ip_change` 并上线（与扫描路径一致）。
- **速率限制**：netlink 按 MAC 5s、ARP 按 `ip|mac` 5s 限一次动作。
- **测试**：解析/过滤/限流/证据处理/快速探活选择与结果均为纯单测（无真实套接字/网络依赖）；`go test -race ./internal/monitor ./internal/scanner ./internal/config` 通过。
