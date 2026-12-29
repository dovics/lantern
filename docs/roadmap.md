# LANtern — Roadmap

> 配套 `docs/product.md` · 2026-12-24

## Phase 0 · 能力验证（0.5–1 天）

在 x99（192.168.1.59）上实测，产出探测记录：

- [x] 容器 `network_mode: host` 下读取 ARP 表 / 邻居表
- [x] 能收 mDNS（5353）与 SSDP（1900）多播
- [x] UPnP IGD：发现设备 → 枚举现有映射 → 增删一条测试映射 → 读取公网 IP
- [x] 确认映射条目上限（推断 64 条）；重启保留：主人决定不实测，按“重启即丢失”设计（Phase 1 启动时对账并自动重建自有映射）
- [x] 测一轮轻量探活的资源占用

**出口**：一份"可用 / 降级 / 不可用"清单，作为 Phase 1 范围依据。

## Phase 1 · MVP

- [x] 设备发现：被动监听（ARP + mDNS/SSDP）+ 首次全段扫 + 手动刷新 + 默认每 1 小时定时全量扫描（`LANTERN_SCAN_INTERVAL`，可关闭）
- [x] 持续在线感知：30–60s 精准探活只探已知离线设备
- [x] 设备地图与卡片：IP / MAC / 厂商 / 主机名 / 服务 / 首次与最近在线
- [x] 在线历史：上线下线时间、uptime、掉线次数
- [x] 设备台账：命名、备注、导出
- [x] 新设备接入告警（站内通知中心，SSE）
- [x] Wake-on-LAN
- [x] UPnP 映射管理：查看、增删、保活；设备卡片入口
- [x] 公网 IP 监控 + 变化提醒（主人已定：只提醒，不做 DDNS 更新；DDNS 继续由 x99 现有 cloudflare-ddns 负责）
- [x] Docker 单容器 + SQLite + 内嵌前端

**出口**：连续运行 7 天稳定；内存 < 100 MB；核心操作全部可在界面完成。

## Phase 2 · 迭代

- [x] 服务目录：识别服务类型并一键跳转
- [x] 网络健康曲线：网关与关键设备延迟/丢包低频记录
- [x] DNS 解析测试 + 定期测速
- [x] IPv6 暴露观测

## Phase 3 · 长期（按需）

- [x] ARP 异常 / IP 冲突 / 网关 MAC 突变被动检测
- [x] 公网暴露自检
- [x] 事件 webhook（Home Assistant / 脚本）
- [ ] 重议原 C/D 组剩余想法

## 明确不在路线图内

全屋流量统计、限速、家长控制、防火墙细规则、模拟登录光猫后台、多用户、持续全量 nmap 扫描。

---

## Phase 1 进展（2026-12-25）

实现与实测记录见 `docs/phase1-core-notes.md`（设备发现/探活/历史/WOL/新设备告警）、`docs/phase1-upnp-notes.md`（UPnP 映射管理与公网 IP）。x99 上容器实测：host 网络 + NET_RAW 下能力自检全 ok，首轮发现 9–12 台并持续上下线感知；UPnP 现有 4 条非自有映射只读展示、自有映射增删/保活/对账重建均验证且基线恢复原状；公网 IP 读取与变化提醒已实现（不做 DDNS 更新）。

**待完成出口**：连续运行 7 天稳定性观察（内存 < 100 MB、无崩溃、核心操作均可在界面完成）——待部署常驻后开始计时。

**2026-12-25 增量**：Tailscale tailnet 节点发现（经 tailscaled LocalAPI 只读读取 peer 状态，`network="tailnet"` 设备、迁移 `0004_tailnet`、capabilities/system/SSE 契约）见 `docs/phase1-tailnet-notes.md`；x99 实测发现 7 个 tailnet 节点（6 在线 / 1 离线）。

---

## 2026-12-25 主人试用反馈修复（已合入 main）

- 拓扑节点悬停操作条移出卡片，不再遮挡名称/IP（08ca6ea、a3d5b32）。
- UPnP 映射页：目标不在局域网/离线/本机标注；非本机目标 `deletable=false` 提示；光猫拒绝删除非本机映射时返回 `409 delete_rejected` 与明确原因，不再误报成功（89ff495、08ca6ea）。华为光猫只允许映射目标设备自身删除条目，ZeroTier 遗留的 `UDP 54726 → 192.168.1.100` 需在原设备或光猫管理页清理。
- **Tailscale tailnet 节点发现**（3b8a6c4，迁移 0004）：经 `/var/run/tailscale/tailscaled.sock` 只读 LocalAPI 同步 peer（network=tailnet，带 OS/在线/DNSName），compose 只读挂载该目录；前 9 台 LAN + 7 台 tailnet 共 16 台。
- **设备识别增强**（ed550ed，迁移 0005）：反向 PTR/NetBIOS/mDNS SRV/TXT/model、首轮/手动扫描时 TCP 端口与 HTTP 头指纹、OUI/名称启发式，返回 `type_reason`/`type_confidence`/`open_ports`/`model`；实测 LAN 9 台中 7 台给出类型与依据，其余给出“随机 MAC/证据不足”原因，可手动改类型。

---

## Phase 2 进展（2026-12-26）

实现与契约见 `docs/phase2-notes.md`（后端 46a4add + 前端 b94fe69/8268377，main 8268377）：

- 服务目录（`/api/services`）：从端口/服务标签/HTTP 标题推导 web、ssh、rdp、router、nas、printer 等，http(s) 可一键打开，ssh/rdp 提供复制命令。
- 网络健康曲线（`/api/metrics/health/*`）：默认网关 + 最多 5 台关键 LAN 设备，每 60s 3 个 ICMP 包（降级 TCP），RTT/丢包/jitter 保留 7 天并降采样；网关连续 3 轮不可达站内告警（含冷却）；目标可配置。
- DNS 解析测试（每 5 分钟，自定义域名/resolver）+ 定期测速（每 30 分钟，5MB Range 下载，可手动触发）。
- IPv6 暴露观测（`/api/metrics/ipv6`）：主机地址/通配监听端口/设备 link-local 与 global 地址、风险评级与建议。
- x99 实测：服务 12 项、健康 6 目标（网关 ICMP ~1ms）、DNS 4/4、测速 ~47Mbps、IPv6 无全局地址/通配监听 25/风险 none；内存 ~21MB。

**Phase 1 出口提醒**：7 天稳定性观察仍在进行（18080 实例，更新到 8268377 镜像后建议重新开始计时）。

---

## Phase 3 进展（2026-12-26）

实现与契约见 `docs/phase3-notes.md`（后端 677b1e5 + 前端 62a46a5，main 已合并）：

- ARP 安全被动检测（`/api/security/status|events|gateway/accept|ack`）：IP 冲突、网关 MAC 突变（基线），rogue router、多 IP/ARP 异常观察，冷却去重，security_events 表 + 站内通知 + SSE `security`。
- 公网暴露自检（`/api/security/exposure|/check`）：UPnP 映射逐条风险（内部监听匹配、P2P 工具自动映射标注）+ 本机通配敏感监听端口 + 评分/建议；仅本地视角，无法验证运营商/光猫防火墙。实测 5 条 Tailscale 映射 low/score 10。
- 事件 webhook 出口（`/api/webhooks` CRUD、`/test`、`/events`、`/deliveries`）：设备上线/离线/新设备/IP 变更、公网 IP、UPnP 创建/删除/重建、安全事件、扫描完成等；HMAC-SHA256 签名（`X-Lantern-Signature`）、10s/60s/300s 重试、异步有界队列；实测本机接收服务收到 test 与 scan.completed 投递。
- "重议原 C/D 组剩余想法"：C（安全嗅觉）与 D（自动化出口）核心均已纳入本轮；剩余扩展想法（如外部公网探测回调、更多通知渠道等）后续按需再议。

**整体状态**：Phase 0/1/2/3 路线图功能全部完成；仅 Phase 1 的 7 天连续稳定性观察仍在计时（待主人更新 18080 镜像到最新 main 后建议重新起算）。


---

## 2026-12-27 增量：LAN ↔ Tailscale 自动合并 + 组合拓扑页

实现与契约见 `docs/device-links-notes.md`（后端 `links-backend` + 前端 `links-frontend`，main `73ef7cb`）：

- 底层仍是两条设备记录（LAN MAC 键 + tailnet_id 键），后端 `device_links`（迁移 0010）+ `internal/links` 纯算法自动关联：`cur_addr` 直连私网 IP 与 LAN IP 一致（strong）> 主机名规范化相等（strong）> 保守相似（weak，前缀/后缀边界且长度 ≥6）；排除网关，同名多候选按真实 OUI MAC > 在线 > 最近在线，仍并列则宁缺毋滥；手动 link/unlink/auto 覆盖（`GET/POST /api/device-links`），`Device` 新增 `cur_addr`/`link`/`link_blocked`，SSE `device` 事件 reason `link_change`/`cur_addr`。
- 前端：内置默认 tab「组合拓扑」（LAN + Tailscale 同画布，关联对合并为一个节点）、设备列表合并行、节点/行右键（触摸长按）菜单解除关联/恢复自动关联/手动关联到局域网设备；旧后端缺字段时优雅降级；保留原「局域网拓扑」「Tailscale 拓扑」tab。
- x99 实测：恰好 2 对自动关联（MacBook Air：直连地址 192.168.1.49；dev-tm1604：主机名一致），无误关联；Go 测试 291 项通过，web build 通过，Playwright 实测 UI↔API 链路与 360px 移动端无溢出。

---

## 2026-12-28 增量：随机 MAC 重复设备自动识别与合并（后端）

实现与契约见 `docs/device-merge-notes.md`（分支 `lantern-dev/macmerge-backend`，只改 Go 后端/迁移/docs/测试，不改 `web/`）：

- 底层 `devices` 行不删除（每条 MAC 照常采集/探活/历史）；新增迁移 `0011_device_merges.sql`（`device_merges` 表：星形 primary ← merged，`manual_blocked` 记录手动拆分）与 `internal/merge` 纯函数算法：只针对 LAN 非网关设备，要求至少一方随机 MAC、至少一方 Apple；证据优先级 `model_hostname`(strong) > `hostname_services`(strong) > `model_services`(weak) > `hostname`(weak)，双方模型都有意义且不等时拒绝；随机 MAC 设备按唯一核心归属（并列歧义不合并，宁缺勿滥），同一核心可吸附多个随机 MAC。
- 自动重算在 `enrichDevices`/`runScan`/`ingest`（创建/IP/在线/身份变化）/上线/离线翻转/`syncTailnet` 末尾与启动时触发；保留 manual link 与 manual 拆分（blocked）。
- API：`GET/POST /api/device-merges`（`link`/`unlink`/`auto`）；`Device` 新增 `merged_into`/`merged_devices`（摘要含 `merge_source`/`merge_confidence`/`merge_reason`/`has_tailnet_link`/`linked_tailnet_device`）/`merge_blocked`/`group_online`；SSE 复用 `device` 事件 `reason:"merge_change"`；CSV 导出追加 `merged_into,merged_device_ids,merge_sources,group_online,merge_blocked`。
- x99 实测：真实快照 v10→v11 平滑升级，自动结果恰好 2 组（iPad Pro 3←21 `auto_model_hostname`、MacBook Air 22←9 `auto_hostname_services`），其余随机 MAC、网关、tailnet 均不参与；手动 link/unlink/auto、blocked 持久化、SSE、CSV/JSON 导出均验证；Go 测试 318 项通过。
- 前端（合入 main `de32473`）：合并组视图模型 `web/src/lib/deviceGroups.ts`，设备列表合并为一行（成员展开/popover、DeviceMergeMenu 拆分/合并到其他设备/恢复自动合并），LAN/组合/自定义面板/移动端拓扑节点合并并聚合在线，组合拓扑与 tailnet 关联协同，SSE `merge_change` 刷新，旧后端优雅降级；Playwright 实测 iPad Pro(3+21)、MacBook Air(22+9) 各一行/一节点、三种布局 0 边-节点重叠、360px 移动端无溢出。已在 x99 重建 18080 镜像验证线上自动合并 2 组。

---

## 2026-12-28 增量：组合拓扑连线语义修正（双网设备双连 + 移除网关↔hub 桥接）

只改前端（`web/src/components/topologyGraph.ts`、`web/src/lib/layout.ts`），不改 Go 后端：

- 组合拓扑删除 `combined-hub-gateway-*` 网关↔Tailscale hub 桥接边；新增 `combined-hub-group-<id>` 边：既是局域网设备又关联了 Tailscale 的合并组（`g.tailnet != null`，排除网关）同时连接网关与 hub（tone tailnet、animated、悬浮高亮与 hub 边一致）。LAN / Tailscale 两个内置 tab 行为不变。
- 布局（radial/ring/grid）：双网组放到网关（上/中）与 hub（下）之间的两侧/中间走廊，LAN-only 仍在网关扇、tailnet-only 仍在 hub 扇；grid 为双网组新增 `hubRoutes`（目标 id 为 key，`routes` 仍为网关路由）；radial/ring 用左右翼弧（无角扇区分隔）。`countEdgeNodeOverlaps` 增加可选 `heights` 逐节点高度。纯函数自检 3 布局 × 多种规模（含 0/1/2/3/5/8 双网组与 25+ 节点）边-节点与节点-节点重叠均为 0；已用 Playwright 验证三布局渲染路径不压节点、悬停高亮、360px 无溢出。

---

## 2026-12-28 增量：拓扑节点卡片展示优化（双 IP / 完整标题 / 移除手动指定）

只改前端（`web/src/components/DeviceNode.tsx`、新增 `web/src/lib/cardMetrics.ts`，`topologyGraph.ts`/`layout.ts`/`TopologyBoardView.tsx` 同步高度估算），不改 Go 后端：

- 双网设备卡片（LAN 组合并组关联 tailnet 的 `mergedTailnet`，以及 Tailscale tab 中 `device.link.linked_device` 对应的 LAN 摘要）同时清晰展示局域网 IP 与 tailscale IP 两行（等宽同字号、teal 标识、`data-testid="node-lan-ip"` / `node-tailnet-ip` / 保留 `node-merged-tailnet-line`）。
- 节点名单独占满整行（移除徽标对标题的挤压）：短名 13px 单行，>26 字符 12px 最多 2 行，>36 字符 10.5px 最多 4 行，支持中英文/空格/连字符任意断行（`overflow-wrap:anywhere`），徽标移到标题下方一行换行；title tooltip 保留全名。
- 移除卡片上的「手动指定」徽标与 tooltip 中的「类型：手动指定」（列表/其他页面不变）。
- 新增 `cardMetrics.ts` 纯函数估算卡片高度，`lanGroupNodeHeight` / 三 tab / 自定义面板 / hub/tailnet 布局统一使用逐节点高度，布局常量回退值同步上调（`NODE_H 160`、`TAILNET_DEVICE_H 200`、`COMBINED_MERGED_H 218`、`MERGED_GROUP_H 216`、`COMBINED_MERGED_GROUP_H 238`），ring/fan/grid 间距随最大卡高自适应；自检 3 布局 × 多种双网组数量边-节点/节点-节点重叠均为 0，Playwright 三布局渲染路径不压节点、360px 无溢出。

---

## 2026-12-28 增量：「本机」节点（x99 自身）加入设备列表与拓扑

实现说明见 `docs/self-device-notes.md`。后端 `is_self` 迁移 0012 + monitor 同步 LAN 本机行（192.168.1.59）与 Tailscale Self 行（100.64.0.101）+ 强制 self 关联（`link.source="self"`，理由「LANtern 本机（同一主机）」）+ 删除/WOL/手动关联/合并返回 400；前端「本机」徽标、双网一张卡片、操作禁用、列表置顶；已重建 18080 镜像验证：24 台设备含本机 2 行（LAN 192.168.1.59 + tailnet 100.64.0.101，hostname lantern-host）并互相 link。

---

## 2026-12-28 增量：服务目录检测增强（item 40）

实现说明与前端契约见 `docs/service-catalog-notes.md`（分支 `svc-catalog-backend`，迁移 `0013_service_scan`）：默认指纹端口 33→60 个 + HTTP 头探测端口扩充；新增 kinds `vnc`/`smb`/`camera`/`ollama`/`apple`（Apple 服务不再归入 iot）；设置项 `fingerprint_ports` + `LANTERN_FINGERPRINT_PORTS`；`POST /api/services/rescan`（quick 全部/单台 LAN、`scope` tailnet/all 小清单仅手动；`mode:"full"` 全端口 1–65535 仅手动单台 LAN；并发 409；SSE `service_scan`）；mDNS SRV 服务实例 `mdns_services`；`Device.ports_scanned_at`。前端 `svc-catalog-frontend`：ServicesView 新类型图标/筛选/动作、重新扫描服务（范围选择）、按设备重扫、全端口扫描确认与进度、上次扫描时间与 mDNS 服务展示；设置页指纹端口输入。

---

## 2026-12-28 增量：测速增加上行带宽（item 42，后端）

实现说明与前端契约见 `docs/speed-upload-notes.md`（分支 `lantern-dev/speed-upload-backend`，只改 Go 后端/迁移/docs/测试，不改 `web/`）：

- 上传 runner `UploadRunner.RunUpload` + `httpUploadRunner`：`POST` 零字节流（`Content-Length` 显式、单流顺序、无代理/不复用连接/只允许同主机重定向），完整请求耗时（含 TTFB）计吞吐；2xx 成功，其它记 `HTTP xxx`。默认端点 `LANTERN_SPEED_UPLOAD_URL=https://speed.cloudflare.com/__up`（显式设为空串禁用上传），`LANTERN_SPEED_UPLOAD_BYTES=5000000`，`LANTERN_SPEED_UPLOAD_TIMEOUT` 跟随 `LANTERN_SPEED_TIMEOUT`（20s，钳制 1s–5m）；`LANTERN_SPEED_URL` 默认值不变。
- 迁移 `0014_speed_upload`：`speed_samples` 新增 `up_bytes/up_duration_ms/up_ttfb_ms/up_mbps/up_ok/up_error`；旧样本三态为 `up_ok: null`（未测），失败为 `false`+`up_error`，成功为 `true`。
- `runOnce` 先下载后上传，两者独立（`ok` 仅表示下载成功，`up_ok` 表示上传）；`GET /api/metrics/speed` 新增 `upload_url/upload_bytes/upload_timeout_ms` 顶层字段、`SpeedLatest/SpeedPoint` 的 `up_*` 字段与 `summary.up_avg_mbps/up_max_mbps/up_min_mbps/up_samples`（仅统计 `up_ok=true`）；`POST /api/metrics/speed/test` 兼容空 body/`{}`=`both`，可选 `{"mode":"both"|"down"}`，其它 400（不做 up-only）。
- x99 临时实例（18082/18083，不动 18080，v13 快照升级 v14 保留 116 条旧样本）实测：阿里云下载 ~3.9 Mbps + Cloudflare 上传 ~19.2–19.3 Mbps（5MB / ~2.08s）；`mode:"down"` 上行 `up_ok: null`；上传不可达时 `up_ok:false`+`up_error` 且下载 `ok:true`；`LANTERN_SPEED_UPLOAD_URL=""` 禁用上传（`upload_url: ""`、`up_ok: null`）；SSE `metrics` kind `speed` 不变。
- 流量提醒：默认每 30 分钟约 5MB 上行（≈240MB/天），可用 `LANTERN_SPEED_UPLOAD_BYTES` / `LANTERN_SPEED_UPLOAD_URL=""` / `LANTERN_SPEED_INTERVAL=0` 调整；18080 升级后若未设 `LANTERN_SPEED_UPLOAD_URL` 将默认开启上行测试。

---

## 2026-12-28 增量：测速增加上行带宽（item 42，前端）

分支 `lantern-dev/speed-upload-frontend`（`web/src/components/SpeedSection.tsx`、`web/src/api/types.ts`、`web/src/api/client.ts`、`web/src/lib/chartTheme.tsx`）：

- `SpeedPoint/SpeedSummary/SpeedMetricsResponse` 新增 `up_*` / `upload_url|upload_bytes|upload_timeout_ms` 字段；`startSpeedTest(mode?: 'both' | 'down')`（缺省空 body = both，`down` 发 `{"mode":"down"}`）；`CHART_COLORS` 新增 `speedUp`（青绿）与 `speedUpFail`（琥珀）。
- `SpeedSection`：新增「最近上传」卡片（`data-testid="speed-latest-upload"`，三态：成功 `xx.xx Mbps` + 时间/耗时/字节、失败「失败」+ `up_error`、未测「未测」）；区间摘要新增上行平均/最高/最低/样本；图表改双系列分组柱状图（下载蓝 + 上传青绿，`fail` 红 / `upFail` 琥珀分别标注下载/上传失败，未测不画上传柱），Tooltip/图例同时显示两方向；文案改「定时下载+上传测速」，`upload_url === ""` 提示「上传测速未配置」；旧后端缺 `up_*` 字段时整段上传 UI 优雅降级隐藏。`npm run build` 通过；新后端（18082）真实 both 测速、路由 mock（失败/未测/未配置/旧后端）与 360px 移动端截图验证均通过（`/tmp/lantern-speed-shots`）。

---

## 2026-12-29 增量：定时全量发现扫描

- 主人反馈“新设备发现有点太慢”，新增周期全量扫描：默认每 1 小时一次（`LANTERN_SCAN_INTERVAL`，Go duration 或秒数，`0`/`off` 关闭，钳制 1m–24h），与手动 `POST /api/scan` 共用 `runScan` 路径与 SSE `scan` 进度（`trigger="scheduled"`）。
- 启动扫描及基线保持结束后才开始计时；到点时若已有扫描在运行则跳过本轮并记日志；不受启动基线抑制，新设备正常告警；服务关闭/ctx 取消时干净退出。详见 `docs/periodic-scan-notes.md`。

---

## 2026-12-29 增量：实时设备感知（netlink 邻居事件 + AF_PACKET ARP 被动嗅探 + 最近离线短周期快速探活）

实现说明见 `docs/realtime-detect-notes.md`（分支 `lantern-dev/realtime-detect`）：

- netlink `RTM_NEWNEIGH`/`RTM_DELNEIGH` 订阅 + AF_PACKET `ETH_P_ARP` 被动嗅探（仅 ARP 帧进用户态、固定 42 字节解析、按设备 5s 限流），正向证据走原有 `Tracker.Confirm`/`ingest`（已在线不刷 SSE，新设备可被动发现，冲突 IP 不确认也不建行）；DEL/FAILED/INCOMPLETE 仅作离线提示；不可用时静默降级、错误 1s–30s 退避重连。
- 新增 `LANTERN_FAST_PROBE_INTERVAL`（默认 `5s`，1s–60s，`0`/`off` 关闭）与 `LANTERN_RECENT_OFFLINE_WINDOW`（默认 `5m`，10s–1h，`0`/`off` 关闭）：只对窗口内离线的设备以 5s 短周期探活，成功即上线，失败不计 miss、不翻转离线；与 45s 基础轮共享 in-flight 互斥。
- `GET /api/scan/status` / `/api/system` 新增 `fast_probe_interval_sec`、`recent_offline_window_sec`、`fast_probe_enabled`；SettingsView「扫描与探活」只读展示；无新增迁移（schema 仍 14）。

---

## 2026-12-29 增量：Tailscale 实时节点上下线（watch-ipn-bus）

- 新增 tailscaled LocalAPI `watch-ipn-bus` 长连接（`internal/tailnet/watch.go`）：订阅 `NotifyPeerChanges|NotifyInitialStatus|NotifyNoPrivateKeys`，解析 InitialStatus 与 PeersChanged/PeersRemoved/State/SelfChange（兼容旧版 NetMap），与周期 `/status` 轮询共用 `applyTailnetStatusLocked`（`internal/monitor/tailnet.go`），tailnet 节点上下线延迟从 ≤60s 降到 ~1s；写入设备事件与 SSE `device` 广播语义不变（首快照基线不告警、空 peer 表不批量离线、幂等）。
- 断流/错误指数退避重连（1s→30s 上限，按失败转换只记一次 Warn），周期轮询（默认 60s）保留为兜底/对账；`LANTERN_TAILSCALE_WATCH` 默认 `on`（`off` 仅轮询），复用现有只读 socket 挂载无额外权限。详见 `docs/phase1-tailnet-notes.md` §7。
