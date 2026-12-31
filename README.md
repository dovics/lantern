# LANtern

家庭局域网感知与网络健康工具：轻量、单容器、自用。Go 单二进制后端 + 内嵌 React 拓扑图前端 + SQLite，跑在 x99 上持续观测局域网。

> 产品与路线图见 [`docs/product.md`](docs/product.md)、[`docs/tech-stack.md`](docs/tech-stack.md)、[`docs/roadmap.md`](docs/roadmap.md)；Phase 0 实测结论见 [`docs/phase0-findings.md`](docs/phase0-findings.md)；Phase 1 后端实现要点见 [`docs/phase1-core-notes.md`](docs/phase1-core-notes.md)、[`docs/phase1-upnp-notes.md`](docs/phase1-upnp-notes.md) 与 [`docs/phase1-tailnet-notes.md`](docs/phase1-tailnet-notes.md)（Tailscale tailnet 节点发现）；Phase 2 后端（服务目录、网络健康曲线、DNS/测速、IPv6 暴露观测）契约与实测见 [`docs/phase2-notes.md`](docs/phase2-notes.md)；Phase 3 后端（ARP 安全被动检测、公网暴露自检、事件 webhook 出口）契约与实测见 [`docs/phase3-notes.md`](docs/phase3-notes.md)；自定义拓扑面板（boards）后端契约与实测见 [`docs/boards-notes.md`](docs/boards-notes.md)。

## 当前状态（Phase 1 后端核心）

- **设备发现**：被动读取邻居表（netlink `NeighborList`，回退 `/proc/net/arp`）+ 被动 mDNS/SSDP 监听（启动即开）+ 启动首轮 / 手动触发的一次 /24 ARP 扫描 + 一次主动 mDNS/SSDP 查询窗口。
- **持续在线感知**：每 45s（可配置）一轮探活；邻居表 REACHABLE 直接确认，疑似/离线设备发单包 raw ICMP，不回 ICMP 时用 TCP 常见端口兜底（80/443/22/445/62078），必要时单包 ARP；连续 2 轮无响应或超过宽限期才判定离线（防抖）。
- **设备身份与台账**：以 MAC 为主键，记录 IP 历史（同一 MAC 多 IP / IP 变更事件）、内嵌 OUI 厂商库（本地管理位标注“随机 MAC”）、设备类型推断（路由器/电脑/手机/IoT/打印机/NAS）、人工改名/备注/固定类型、CSV/JSON 导出。
- **在线历史**：上线/下线/IP 变更等事件写入 `device_events`，`/api/devices` 附带 `online_since`、`disconnects`、`uptime_seconds`、`current_uptime_seconds`。
- **新设备告警**：首次见到陌生 MAC 时创建 `new_device` 站内通知并通过 SSE 推送；启动首轮扫描/短暂基线窗口内发现的设备视为已知不告警（重启不误报）。
- **Wake-on-LAN**：真实发送 Magic Packet（UDP 9 → `255.255.255.255` + 子网广播），支持按设备 id 或任意 MAC。
- **能力自检与降级**：启动时检测 ARP/ICMP/邻居表/mDNS/SSDP，缺失原语时进入降级模式（邻居表 + 多播 + TCP 兜底仍可用），通过 `/api/health`、`/api/system` 暴露能力状态。
- **UPnP 端口映射管理**：通过 UPnP IGD（`WANIPConnection:1`，SSDP 发现 + 设备描述校验，跳过 403 干扰项，控制 URL 每次发现重取）实时枚举路由器映射（`GetGenericPortMappingEntry` 到 713）、新增/更新/删除；自有映射以 SQLite 台账 `upnp_owned_mappings` + 描述前缀 `lantern: ` 识别；新增前预查覆盖保护（同端口非自有条目 409 + existing，需显式 `overwrite:true`），表满（约 64 条，厂商返回 500）时 409 并降级为只读展示 + 自有映射保活、不淘汰任何条目；`lease>0` 每 `lease/2` 续期，启动/周期对账自动重建缺失的自有映射并站内通知；非自有映射（Tailscale/ZeroTier 等）绝不自动修改。
- **公网 IP 监控**：通过 UPnP `GetExternalIPAddress` 获取并持久化基线（60s 轮询、可配/可关），变化时写站内通知并 SSE 广播 `public_ip`；再次启动不重复告警。**只提醒，不自动更新 DDNS**。
- **Tailscale tailnet 节点发现**：通过 tailscaled LocalAPI Unix socket（`/var/run/tailscale/tailscaled.sock`，只读）读取 `/localapi/v0/status`，把 tailnet 里的 peer 节点（100.64.0.0/10）作为 `network="tailnet"` 的独立设备展示：IP（首选 100.x IPv4）、hostname（hostname 为 `localhost` 的 iOS 客户端回退到 DNSName 首段）、MagicDNS 名、OS、设备类型（按 OS 推断：iOS/Android→phone，macOS/Windows/Linux→computer）、在线状态（直接使用 Tailscale 的 `Online`，不做 ARP/ICMP 探活、不扫描 `100.64.0.0/10`）、`tailnet_id`（稳定节点 ID）、退出节点与标签。启动首轮基线不告警，之后新加入 tailnet 的节点发 `new_device` 通知（正文标注 Tailscale）；节点从 tailnet 消失时标记离线。同机双记录（LAN 与 tailnet 各一条，`network` 不同）不自动合并。Tailscale 不可用不影响 `degraded`，只在 `capabilities.tailscale` 报告原因。
- **服务目录（Phase 2 A）**：`GET /api/services` 从已存储的设备信息（开放端口、mDNS/SSDP 服务标签、型号/主机名/厂商/类型、HTTP 指纹标题/Server、lan/tailnet）推导服务项（home-assistant / nas / plex / jellyfin / airplay / printer / web / ssh / rdp / router / media / iot / other），每项含稳定 `id`、`label`、一键跳转 `url`、端口、`source`、`confidence` 与中文 `reason`；支持 `?network=lan|tailnet`、`?kind=` 过滤。发现扫描（首轮/手动）时 HTTP 头指纹会保存 `http_title`/`http_server`/`http_port`。
- **网络健康曲线（Phase 2 B）**：低频（默认 60s）对网关与用户选定的关键 LAN 设备（默认目标：网关 + 最多 5 台在线设备；`GET/PUT /api/metrics/health/targets` 管理）发 3 个 ICMP echo，ICMP 不可用时降级 TCP connect；样本存 SQLite（`health_samples`，保留 7 天），提供 `GET /api/metrics/health/series`（1h/6h/24h/7d，>720 点自动降桶）、`GET /api/metrics/health/summary`（ok/warn/down/unknown）与 `POST /api/metrics/health/check`。网关连续 3 轮完全无响应发 `health` 站内通知（30 分钟冷却，恢复通知共用冷却）。
- **DNS 解析测试 + 定期测速（Phase 2 C）**：DNS 默认每 5 分钟解析默认 4 个域名（可配 resolver），`POST /api/metrics/dns/test` 同步立即测试，`GET /api/metrics/dns?range=` 查看曲线（保留 30 天）；测速默认每 30 分钟（启动后 30s 首测）先对 `mirrors.aliyun.com` 做 Range GET（默认 5MB），再向 `speed.cloudflare.com/__up` POST 5MB 测上行（`LANTERN_SPEED_UPLOAD_URL=""` 可禁用，每次约 5MB 上行、约 240MB/天）；`POST /api/metrics/speed/test` 异步触发（进行中 409 `busy`；可选 `{"mode":"down"}` 只测下载），`GET /api/metrics/speed?range=` 查看下载/上传 mbps、ttfb、summary（`up_*` 字段与三态，保留 90 天）。详情见 `docs/speed-upload-notes.md`。
- **IPv6 暴露观测（Phase 2 D）**：默认每 10 分钟（及 `POST /api/metrics/ipv6/check`）采集主机 IPv6 地址（global/ula/link_local）、`/proc/net/{tcp,udp}6` 通配/特定监听、IPv6 邻居表按 MAC 匹配设备，给出 `exposed_risk`（none/low/medium/high）、说明与建议；`GET /api/metrics/ipv6` 返回最新快照（保留 30 天历史）。
- **ARP 安全被动检测（Phase 3 A）**：纯被动观察邻居表/ARP 扫描/发现结果/探活确认（不发任何探测包），维护 10 分钟滑动窗口的 IP↔MAC 映射：`ip_conflict`（同一 IP 窗口内 ≥2 个 MAC 且各见 ≥2 次，medium，30 分钟冷却）、`gateway_mac_changed`（网关 MAC 首次写入基线并跨重启持久化，之后变化即 high，可通过 `POST /api/security/gateway/accept` 接受新基线）、`rogue_router`（邻居带 netlink `NTF_ROUTER` 但非网关/非网关 MAC，medium）、`multi_ip`（同一 MAC >3 个 IP，info 观察记录）、`arp_anomaly`（同一 MAC >5 个 IP，low）。事件写入 `security_events`（保留 30 天），发 `security` 站内通知与 SSE `security` 事件；`GET /api/security/status` 汇总风险（none/low/medium/high）、网关基线比对与暴露摘要；支持单条 ack 与 ack-all。
- **公网暴露自检（Phase 3 B）**：合并 UPnP 映射（自有 + 外部，`upnp.Service.List`）与本机 `/proc/net/{tcp,tcp6,udp,udp6}` 监听端口，对每条映射判断 `listening`、`tool_owned`（Tailscale/ZeroTier 等）、风险（敏感外部端口 high / 管理类端口或失效映射 medium / 其余 low）与建议；列出本机通配监听的敏感端口（信息性，注明是否公网可达取决于光猫映射/DMZ）；给出 `summary{risk, score 0–100, recommendations}`；`GET /api/security/exposure` 返回最新快照、`POST /api/security/exposure/check` 同步重查（≤10s，不访问外网；可选 `LANTERN_EXPOSURE_PROBE_URL` 做一次 3s GET 探测）。
- **事件 webhook 出口（Phase 3 C）**：`/api/webhooks` CRUD（secret 只写不读，`has_secret`）、`POST /api/webhooks/{id}/test`、`GET /api/webhooks/{id}/deliveries`、`GET /api/webhooks/events`；webhook 服务订阅 SSE 总线，把内部事件映射为 `device.online/offline/seen_new/ip_change/updated`、`public_ip.changed`、`upnp.created/updated/deleted/rebuilt/degraded`、`security.<kind>`、`exposure.risk_changed`、`health.gateway_down/recovered`、`scan.completed`、`test`；异步有界队列（默认 256，满则丢弃不阻塞）+ HTTP POST JSON，带 `X-Lantern-Event`/`X-Lantern-Delivery`/`X-Lantern-Signature`（HMAC-SHA256），2xx 成功，3xx 不跟随视为失败，失败按 10s/60s/300s 最多重试 3 次（默认 5s 超时）；允许私网/回环目标（Home Assistant/内网脚本），仅允许 http/https。
- **自定义拓扑面板（boards）**：`/api/topology/boards` CRUD（`GET/POST /api/topology/boards`、`GET/PUT/DELETE /api/topology/boards/{id}`），把主人的自定义画布名称与节点坐标（`positions`：设备 id 字符串 → `{x,y}`）存入 SQLite `topology_boards`（迁移 0008，v7 库平滑升级）；name 去空白后 1–40 字符、positions ≤500 项（键为数字设备 id、x/y 有限且 |x|,|y|≤20000）、最多 20 个面板；PUT 部分更新（positions 提供则整体替换，`{}` 清空）；未知设备 id 原样保留；面板变更通过 SSE `layout` 事件（`{"board_id","action":"created|updated|deleted"}`）通知多标签页同步；内置「局域网」「Tailscale」两个自动布局 tab 不变。
- **未包含**：DDNS 自动更新（按主人决定不做）；前端 UPnP 面板与新字段/事件的完整适配（另一 worker 负责）。前端页面仅做最小适配，拓扑/历史展示仍以既有页面为主；Phase 2 前端由另一 worker 按 `docs/phase2-notes.md` 契约对接；Phase 3 前端（安全中心/暴露自检/webhook 设置）由另一 worker 按 `docs/phase3-notes.md` 契约对接。

## 本地开发

前置：Go 1.25+、Node 23+、npm。

```bash
# 1) 构建前端（tsc + vite build + 同步到 internal/web/dist 供 go:embed 内嵌）
cd web && npm install && npm run build && cd ..

# 2) 构建并运行后端
go build -o bin/lantern ./cmd/lantern
LANTERN_SEED_DEMO=1 ./bin/lantern          # 监听 :18080，DB 默认 ./data/lantern.db
```

打开 <http://127.0.0.1:18080> 即可看到拓扑图。也可以前后端分开跑：

```bash
# 终端 A：后端
LANTERN_SEED_DEMO=1 LANTERN_DEMO_EVENTS=1 go run ./cmd/lantern

# 终端 B：Vite 开发服务器（/api 代理到 :18080，带 HMR）
cd web && npm run dev                      # http://localhost:5173
```

> 说明：主动 ARP 扫描和 raw ICMP 需要 `CAP_NET_RAW`（root）。普通用户直接运行时会自动进入**降级模式**（仍可读邻居表 + 多播 + TCP 兜底），`/api/health` 会显示 `degraded: true` 及原因。

### 环境变量

| 变量 | 默认值 | 说明 |
|---|---|---|
| `LANTERN_ADDR` | `:18080` | HTTP 监听地址（80/443 被 traefik、2080 被 totoro-panel 占用，18080 实测空闲） |
| `LANTERN_DB` | `./data/lantern.db` | SQLite 文件路径；容器内为 `/data/lantern.db` |
| `LANTERN_DATA_DIR` | DB 所在目录 | 非 DB 持久化数据目录 |
| `LANTERN_IFACE` | 自动 | 覆盖 LAN 网卡名（默认按 IPv4 默认路由识别，x99 上为 `enp7s0`） |
| `LANTERN_SUBNET` | 接口地址推导 /24 | 覆盖扫描网段，如 `192.168.1.0/24` |
| `LANTERN_PROBE_INTERVAL` | `45s` | 探活轮询周期（接受 `45s` 或秒数 `45`；钳制在 5s–10m） |
| `LANTERN_PROBE_TIMEOUT` | `1s` | 单机探测超时（ICMP / TCP / ARP 单包） |
| `LANTERN_PROBE_PORTS` | `80,443,22,445,62078` | TCP 兜底探测端口（逗号分隔） |
| `LANTERN_SCAN_WINDOW` | `3s` | 启动/手动/定时扫描时主动 mDNS/SSDP 查询监听窗口 |
| `LANTERN_SCAN_INTERVAL` | `1h` | 定时全量发现扫描周期（接受 Go duration 或秒数；`0`/`off` 关闭；钳制 1m–24h）。启动扫描与基线窗口结束后开始计时；若到点时已有扫描在运行则跳过该轮 |
| `LANTERN_FAST_PROBE_INTERVAL` | `5s` | 对**最近离线**设备的快速探活周期（接受 Go duration 或秒数；`0`/`off` 关闭；钳制 1s–60s）。只探测离线时间在窗口内的设备，成功即上线，失败不计 miss |
| `LANTERN_RECENT_OFFLINE_WINDOW` | `5m` | 设备离线后仍被快速探活的窗口（接受 Go duration 或秒数；`0`/`off` 关闭快速探活；钳制 10s–1h） |
| `LANTERN_UPNP_INTERVAL` | `60s` | UPnP 映射对账/保活/重建周期（钳制 15s–10m） |
| `LANTERN_PUBLIC_IP_INTERVAL` | `60s` | 公网 IP 轮询周期；`0` 关闭；最小 15s |
| `LANTERN_UPNP_DISABLED` | 未设置 | 设为 `1` 完全关闭 UPnP 服务（端口映射接口降级） |
| `LANTERN_UPNP_ONLY_LOCAL_TARGETS` | `true` | 仅允许把端口映射指向本机（`internal_ip ∈ router.local_ips`）；`false`/`0`/`off` 关闭。华为光猫对非本机目标的 AddPortMapping 返回 UPnP 402，LANtern 默认本地预校验直接拒绝（409 `target_not_allowed`） |
| `LANTERN_TAILSCALE` | `auto` | Tailscale 集成开关：`auto`（socket 可用则启用，否则跳过并在 capabilities 标记原因）/ `off` 关闭 |
| `LANTERN_TAILSCALE_SOCKET` | `/var/run/tailscale/tailscaled.sock` | tailscaled LocalAPI Unix socket 路径（只读读取 status） |
| `LANTERN_TAILSCALE_REFRESH` | `60s` | tailnet 状态同步周期（钳制 10s–10m；只读本地 socket，无网络开销）；实时 watch 启用时仍作为兜底对账轮询 |
| `LANTERN_TAILSCALE_WATCH` | `on` | 实时 watch-ipn-bus 长连接（`on`/`off`，默认 `on`）：tailnet 节点上下线秒级生效（~1s），断流自动退避重连（1s→30s）；只复用同一只读 socket 挂载，无需额外权限；`off` 仅周期轮询 |
| `LANTERN_DEGRADED` | 未设置 | 设为 `1` 强制降级模式（禁用主动 ARP/ICMP） |
| `LANTERN_HEALTH_INTERVAL` | `60s` | 网络健康探测周期；`0` 关闭周期（手动 `POST /api/metrics/health/check` 仍可用） |
| `LANTERN_HEALTH_MAX_TARGETS` | `8` | 健康监控目标上限（含网关，1–64） |
| `LANTERN_METRICS_RETENTION` | `168h` | 健康样本保留期（默认 7 天） |
| `LANTERN_DNS_INTERVAL` | `300s` | DNS 解析测试周期；`0` 关闭周期 |
| `LANTERN_DNS_DOMAINS` | `www.baidu.com,goproxy.cn,github.com,registry-1.docker.io` | DNS 测试域名（逗号分隔） |
| `LANTERN_DNS_RESOLVER` | 空 | 可选 DNS resolver IP（如 `192.168.1.1`）；空=系统 resolver |
| `LANTERN_DNS_RETENTION` | `720h` | DNS 样本保留期（30 天） |
| `LANTERN_SPEED_INTERVAL` | `1800s` | 测速周期；`0` 关闭周期（启动后延迟 30s 首测） |
| `LANTERN_SPEED_URL` | `http://mirrors.aliyun.com/ubuntu/ls-lR.gz` | 测速下载 URL |
| `LANTERN_SPEED_BYTES` | `5000000` | 每次最多下载字节数 |
| `LANTERN_SPEED_TIMEOUT` | `20s` | 单次测速超时（钳制 1s–5m） |
| `LANTERN_SPEED_UPLOAD_URL` | `https://speed.cloudflare.com/__up` | 上传测速端点；**显式设为 `""` 禁用上传测试**（不设则默认开启，每次约 5MB 上行） |
| `LANTERN_SPEED_UPLOAD_BYTES` | `5000000` | 每次上传字节数（≤ `1<<30`） |
| `LANTERN_SPEED_UPLOAD_TIMEOUT` | 跟随 `LANTERN_SPEED_TIMEOUT`（`20s`） | 上传超时（钳制 1s–5m） |
| `LANTERN_IPV6_INTERVAL` | `600s` | IPv6 暴露快照周期；`0` 关闭周期（手动 `POST /api/metrics/ipv6/check` 仍可用） |
| `LANTERN_IPV6_RETENTION` | `720h` | IPv6 历史快照保留期（30 天，始终保留最新一条） |
| `LANTERN_SEED_DEMO` | 未设置 | 设为 `1` 时，若 `devices` 表为空则写入 7 台演示设备 |
| `LANTERN_DEMO_EVENTS` | 未设置 | 设为 `1` 时每 30 秒推送一条演示通知（验证 SSE） |
| `LANTERN_WEBHOOK_TIMEOUT` | `5s` | 单次 webhook 投递超时（钳制 1s–30s） |
| `LANTERN_WEBHOOK_QUEUE` | `256` | webhook 异步投递队列容量（16–4096；满时丢弃事件、不阻塞主流程） |
| `LANTERN_WEBHOOK_RETRY` | `10s,60s,300s` | 失败重试退避序列（逗号分隔；`0`/`off` 关闭重试） |
| `LANTERN_EXPOSURE_PROBE_URL` | 空 | 可选：配置后暴露自检会 GET 该 URL（3s 超时、不跟随重定向）用于外部可达性提示；默认不发任何外网请求 |
| `LANTERN_SESSION_TTL` | `720h` | 全站登录会话有效期（Go duration 或秒数；滑动续期；钳制 1h–8760h）；见 `docs/ssh-notes.md` |
| `LANTERN_AUTH_RESET` | 未设置 | 设为 `1` 启动一次：清空管理员账号、会话与全部已保存 SSH 凭据（保留连接配置），用于忘记密码；启动后请移除 |

### 常用命令

```bash
make help              # 列出所有 target
make web-build         # 构建前端并同步到 internal/web/dist
make build             # 构建静态二进制 bin/lantern
make vet test          # go vet + go test（纯单测，无特权/无真实网络依赖）
make test-integration  # 真实网络集成测试（需 root/CAP_NET_RAW + host 网络 + 真实 LAN）
make docker-build      # docker build -t lantern:latest .
```

### 测试

- 单元测试（`go test ./...`）：scanner 解析（ARP 表/路由、mDNS、SSDP、UPnP 描述、OUI、类型推断、WOL 包）、monitor 防抖状态机与告警基线、store 迁移/CRUD/统计/分页（含 0004 平滑迁移：带数据/子表/外键校验/重开幂等）、tailnet（LocalAPI 解析测试用样例 JSON fixture + Unix socket 模拟服务端，不依赖本机 tailscale）、monitor tailnet 同步（基线不告警/新节点告警/上下线/节点消失/不可用不降级）、upnp（错误码分类、goupnp SOAP 层模拟路由器、覆盖保护、表满 64、对账重建、租约续期、公网 IP 基线/变化告警、退避恢复，使用 FakeIGD）、API handlers（临时 SQLite 库 + FakeIGD）。**不依赖真实网络和特权**。
- 集成测试（`go test -tags integration ./internal/scanner/`）：真实邻居表、ARP socket、raw ICMP、mDNS/SSDP 收包、/24 ARP 扫描、WOL 发包。在 x99 容器内运行示例：

```bash
CGO_ENABLED=0 GOTOOLCHAIN=local go test -tags integration -c -o /tmp/scanner-it.test ./internal/scanner/
docker run --rm --network host --cap-add NET_RAW -v /tmp/scanner-it.test:/it:ro \
  golang:1.25-alpine /it -test.v

# UPnP 只读集成测试（真实光猫；加 LANTERN_UPNP_WRITE_TEST=1 会临时增删一条 45690/TCP 映射并校验基线恢复）
go test -tags integration -v -run TestIntegrationUPnP ./internal/upnp/
```

### 验证

```bash
curl http://127.0.0.1:18080/api/health          # 含 capabilities / interface / scan / degraded
curl http://127.0.0.1:18080/api/system          # 汇总（/api/status 同义）
curl http://127.0.0.1:18080/api/devices         # 设备列表 + 在线统计字段
curl -X POST http://127.0.0.1:18080/api/scan    # 触发手动扫描（异步）
curl http://127.0.0.1:18080/api/scan/status
curl http://127.0.0.1:18080/api/port-mappings   # 路由器实时枚举 + 台账合并；router 状态
curl -X POST http://127.0.0.1:18080/api/port-mappings/sync   # 立即重新发现+枚举+对账+公网 IP 检查
curl http://127.0.0.1:18080/api/upnp/status     # UPnP 缓存状态（公网 IP、used、degraded、上次重建）
curl http://127.0.0.1:18080/api/topology/boards  # 自定义拓扑面板（画布 + 节点坐标）
curl -N http://127.0.0.1:18080/api/events       # SSE：hello / heartbeat / notification / device / scan / public_ip / upnp / metrics / security / layout
```

## Docker 部署

```bash
# 用已发布镜像（默认固定到 VERSION 对应的 ghcr.io/dovics/lantern:<VERSION>）
docker compose pull && docker compose up -d
docker compose logs -f lantern
docker compose down

# 本地构建（不依赖 GHCR，仍可用；结果同样打上 ghcr.io/dovics/lantern:<tag>）
docker compose up -d --build
```

- `docker-compose.yml` 的 `image:` 为 `ghcr.io/dovics/lantern:${LANTERN_IMAGE_TAG:-<VERSION>}`（例如 `0.4.0`），可用 `LANTERN_IMAGE_TAG=latest` / `0.4.0` / 完整 commit sha 覆盖；`build:` 段保留，未显式 `--build` 时 compose 会先尝试拉取远端镜像，拉不到再回退本地构建（`docker compose pull` 只拉不构建，远端拉不到会直接失败）。
- 不想连 GHCR、镜像已在本地时：`docker compose up -d --no-build`。

**为什么以 root 运行**：Phase 0 实测确认 raw AF_PACKET（ARP）和 raw ICMP socket 需要 `CAP_NET_RAW`；在 distroless 镜像中让非 root 用户持有该能力不稳定，因此运行阶段去掉 `USER nonroot`、以 root 运行，配合 `cap_add: [NET_RAW]`（不需要 `privileged`，不需要 `NET_ADMIN`），`/data` 卷归 root。`network_mode: host` 是硬性要求（bridge 模式下看不到 `enp7s0` 的真实邻居表和多播）。

**Tailscale**：compose 默认把宿主机 `/var/run/tailscale` 目录只读挂进容器（`- /var/run/tailscale:/var/run/tailscale:ro`；挂目录而不是单个 socket 文件，避免未安装 Tailscale 时 Docker 在目标路径创建目录）。镜像里不需要 tailscale 二进制，Go 代码直接用 `net/http` 走 Unix socket 调 LocalAPI。宿主机直接运行（`go run`/二进制）时默认同样读取 `/var/run/tailscale/tailscaled.sock`，可用 `LANTERN_TAILSCALE_SOCKET` 覆盖。没有 Tailscale 的机器可删掉该挂载或设 `LANTERN_TAILSCALE=off`；socket 不存在/无权限时不会报错，只在 `/api/health` 的 `capabilities.tailscale.reason` 与 `/api/system` 的 `tailscale.reason` 给出原因，且**不会**让 `degraded` 变 true。

- 默认监听 `:18080`（`docker-compose.yml` 中通过 `LANTERN_ADDR` 修改）。
- 数据持久化在命名卷 `lantern-data` 的 `/data/lantern.db`。
- 容器启动会自检能力并在 `/api/health` 的 `capabilities` 中暴露；缺能力时自动降级。
- 想在容器里看演示数据：取消 compose 中 `LANTERN_SEED_DEMO` / `LANTERN_DEMO_EVENTS` 的注释后重启。

## 发布与版本

**版本单一来源**：仓库根目录的 `VERSION` 文件（一行 semver，例如 `0.4.0`）。`/api/health` 与 `/api/system` 的 `version` 字段、前端设置页「版本」、webhook `User-Agent` 都来自它，不需要改 Go/前端代码。

| 构建方式 | `ldflags` 注入 | `/api/health` 的 `version` |
|---|---|---|
| GitHub Actions（main push / v* tag / 手动） | `-X main.version=<VERSION>+<完整 40 位 sha>` | `0.4.0+<40 位 sha>` |
| 本地 `docker build .` / `docker compose build`（不传 `GIT_SHA`） | `-X main.version=<VERSION>` | `0.4.0` |
| `make build`（本地二进制） | `-X main.version=<VERSION>` | `0.4.0` |
| 裸 `go build ./cmd/lantern`（未注入） | 回退值 | `dev` |

- 镜像标签（`.github/workflows/docker.yml` + `docker/metadata-action`）：
  - `latest`：仅默认分支（`main`）构建时打；
  - `<VERSION>`（如 `0.4.0`）：每次构建都打，等于 `VERSION` 文件内容；
  - `vX.Y.Z` 的 git tag 推送时另打裸 semver 标签 `X.Y.Z`（与 `<VERSION>` 相同，CI 会校验两者一致）；
  - 完整 40 位 commit sha：`<full sha>`（无前缀），与 `/api/health` 中 `+` 后的后缀完全一致，即镜像 tag `<sha>` ↔ 版本 `0.4.0+<sha>`。

**发布流程**：

```bash
# 1) 改 VERSION（例如 0.4.0 -> 0.4.1），提交到 main
echo 0.4.1 > VERSION
git commit -am "release: v0.4.1"
git push origin main

# 2) 打 tag 并推送（tag 必须与 VERSION 完全一致，否则 CI 校验失败）
git tag v0.4.1
git push origin v0.4.1
```

推送后 GitHub Actions 依次运行 `go vet ./...`、`go test ./...`（纯单测，无需 `NET_RAW`/真实局域网；集成测试在 `-tags integration` 后，不在 CI 中跑）、前端 `npm ci && npm run build`，然后构建 `linux/amd64` 镜像并推送到 GHCR（`ghcr.io/dovics/lantern:0.4.1`、`:latest`、`:<完整 sha>`），最后对镜像做冒烟测试：不授予 `NET_RAW`、不用 host 网络（降级模式）启动，轮询 `/api/health` 直到 200 并校验 `version == <VERSION>+<sha>`。无需配置额外 secrets：workflow 自带的 `GITHUB_TOKEN`（`packages: write`）即可推送 GHCR。

**x99 部署**：GHCR 包是公开的，可直接匿名拉取，无需 `docker login ghcr.io`。升级时：

```bash
docker compose pull && docker compose up -d
```

后续可由 localserver 的 compose（Traefik 反代，域名 `lantern.example.com`）直接引用 `ghcr.io/dovics/lantern:<tag>` 接管；本仓库的 `docker-compose.yml` 保持自洽（host 网络、`NET_RAW`、`lantern-data:/data`、`/var/run/tailscale:ro`）。更详细的说明见 [`docs/release-notes.md`](docs/release-notes.md)。

## 目录结构

```
lantern/
├── cmd/lantern/          # 入口：配置、store、monitor、HTTP 服务、优雅关闭
├── internal/
│   ├── api/              # HTTP API + SSE + 内嵌前端 SPA
│   ├── config/           # 环境变量配置
│   ├── monitor/          # 发现/探活调度、防抖状态机、告警基线、能力自检、状态汇总
│   ├── notify/           # 站内通知中心（落库 + SSE 广播）
│   ├── scanner/          # 邻居表、ARP、ICMP/TCP 探测、mDNS、SSDP、OUI、类型推断、WOL
│   ├── metrics/          # Phase 2：服务目录推导、健康探测、DNS 测试、测速、IPv6 暴露快照
│   ├── security/         # Phase 3：ARP 安全被动检测、公网暴露自检
│   ├── webhook/          # Phase 3：事件 webhook 投递（SSE 订阅、签名、重试）
│   ├── store/            # SQLite 存储与迁移（0001 + 0002 + 0003_upnp + 0004_tailnet + 0005 + 0006_phase2_metrics + 0007_phase3_security_webhooks）
│   ├── tailnet/          # Tailscale LocalAPI 客户端（Unix socket → /localapi/v0/status 解析）
│   ├── upnp/             # UPnP IGD 客户端（goupnp）、台账/保活/重建/公网 IP 服务、FakeIGD
│   └── web/              # go:embed 前端产物（internal/web/dist）
├── web/                  # React 19 + Vite + Tailwind v4 + React Flow
├── docs/                 # 产品 / 技术选型 / Roadmap / Phase 0 实测 / Phase 1 笔记
├── Dockerfile
├── docker-compose.yml
└── Makefile
```

## API 一览

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/health` | 健康检查：DB、SSE 订阅者、uptime、`capabilities`（含 `upnp`、`tailscale{available, reason?, node_count, tailnet?}`）、`degraded`、`port`、`interface`、`scan`、`public_ip`、`upnp` |
| GET | `/api/system`（= `/api/status`） | 系统汇总：能力、接口、扫描状态、设备/在线数、`network{public_ip, public_ip_since, online, checked_at}`、`upnp{...}`、`tailscale{available, reason?, backend_state, self_ip, self_hostname, self_dns_name, tailnet, tailnet_name, magic_dns_suffix, peer_count, online_count, last_sync_at, error?, refresh_interval_sec}`、顶层 `public_ip` |
| GET | `/api/devices` | 设备列表（LAN + tailnet），每台含 `network`（`lan`/`tailnet`）、`os?`、`tailnet_id?`、`tailnet_dns_name?`、`exit_node?`、`tags?`，附带 `online_since`、`disconnects`、`uptime_seconds`、`current_uptime_seconds`、`type_source`；支持 `?network=lan\|tailnet` 过滤 |
| GET | `/api/devices/{id}` | 单个设备 |
| POST | `/api/devices` | 新增/更新设备（供测试/种子数据） |
| PATCH | `/api/devices/{id}` | 部分更新 `name` / `note` / `type`（只传的字段才改；改 `type` 标记人工固定） |
| DELETE | `/api/devices/{id}` | 删除设备（级联事件与 IP 历史） |
| GET | `/api/devices/{id}/events` | 设备历史分页：`limit`、`before`（事件 id 游标）、`offset`；返回 `total`、`next_before` |
| GET | `/api/devices/{id}/ips` | 设备 IP 历史 |
| GET | `/api/devices/export?format=csv\|json` | 导出全部设备（CSV 含统计列；JSON 含 `ip_history`） |
| POST | `/api/devices/{id}/wol` | Wake-on-LAN：发送魔术包到 `255.255.255.255:9` 与子网广播:9，返回 `ok/mac/broadcast`；tailnet 设备返回 400（不支持） |
| POST | `/api/wol` | 对任意 MAC 发魔术包（`{"mac":"..."}`） |
| POST | `/api/scan` | 触发异步手动扫描（返回 `accepted`、`scan_id`、`status`） |
| GET | `/api/scan/status` | 扫描状态（运行中/阶段/上次结果/下次探活时间） |
| GET | `/api/port-mappings` | 路由器实时枚举 + 台账合并；`{mappings, count, router{available, capacity, used, control_url, last_sync_at, last_error, degraded, local_ip, local_ips, only_local_targets}}`；每条映射含 `owned`/`source`/`present`/`deletable`；路由器不可达 200 降级 |
| POST | `/api/port-mappings` | 新增/更新映射；仅允许指向本机（`only_local_targets=true` 时非本机目标预校验 409 `target_not_allowed` + `allowed_ips`；光猫返 402 同样映射为 409 `target_not_allowed` + `upnp_code:402`）；覆盖保护 409 `conflict` + `existing`（`overwrite:true` 才覆盖非自有）；表满 409 `table_full`；路由器错误 502；201 + 映射 |
| DELETE | `/api/port-mappings/{id}` | 删除映射；`id` 为 GET 返回的 id（正数自有；负数非自有需 `?force=true`）；也可 `?protocol=&external_port=`；删除后重新枚举确认：条目已消失 204，仍在则 409 `delete_rejected`（如华为光猫拒绝删除非本机映射） |
| POST | `/api/port-mappings/sync` | 立即重新发现 + 枚举 + 对账（重建/续期）+ 公网 IP 检查，返回最新列表/状态 |
| POST | `/api/port-mappings/{id}/renew` | 立即续期自有映射（重发 AddPortMapping） |
| GET | `/api/upnp/status` | UPnP 缓存状态：公网 IP/since/ok、local_ip、used、capacity_estimate、degraded、owned_count、上次重建 |
| GET | `/api/notifications` | 通知列表 + 未读数 |
| POST | `/api/notifications/{id}/read`、`/api/notifications/read-all` | 标记已读 |
| GET/PUT | `/api/settings[/{key}]` | 设置读写 |
| GET | `/api/services` | 服务目录：从设备信息推导的服务项 `{services:[{id, device_id, device_name, ip, network, kind, label, url, ports, protocol, source, confidence, reason}], count, by_kind, devices_scanned, updated_at}`；支持 `?network=lan\|tailnet`、`?kind=` |
| GET | `/api/metrics/health/targets` | 健康监控目标列表 `{targets:[{device_id, name, ip, is_gateway, enabled, type}], max_targets, interval_sec, updated_at}` |
| PUT | `/api/metrics/health/targets` | 替换关键设备集合 `{"device_ids":[...]}`（网关自动包含；仅 LAN 设备，tailnet/不存在/超上限 400 带 `max_targets`） |
| POST | `/api/metrics/health/check` | 异步立即执行一轮健康探测 → 202 `{"accepted":true}` |
| GET | `/api/metrics/health/series` | 健康曲线 `?target_ip=` 或 `?device_id=` + `?range=1h\|6h\|24h\|7d`（默认 6h）→ points + summary（>720 点自动降桶） |
| GET | `/api/metrics/health/summary` | 各目标汇总 `?range=`（默认 1h）→ 每目标 last_rtt/last_loss/avg/p95/loss_pct/status（ok/warn/down/unknown） |
| POST | `/api/metrics/dns/test` | 同步立即 DNS 测试（总超时 8s）→ 200 `{resolver, results:[{domain, ok, duration_ms, ips, error}], ran_at}` 并落库 |
| GET | `/api/metrics/dns` | DNS 曲线 `?range=1h\|6h\|24h\|7d`（默认 24h）→ 每域名 points + summary |
| POST | `/api/metrics/speed/test` | 异步测速（下载+上传）→ 202 `{"accepted":true,"running":true}`；可选 body `{"mode":"both"\|"down"}`（空 body/`{}`=both；其它 400）；进行中 409 `{"code":"busy","error":"测速进行中"}` |
| GET | `/api/metrics/speed` | 测速曲线 `?range=1d\|7d\|30d`（默认 7d）→ latest/series/summary/running + `upload_url/upload_bytes/upload_timeout_ms`；每点含 `up_mbps/up_bytes/up_duration_ms/up_ttfb_ms/up_ok`（三态：null 未测 / false 失败+`up_error` / true 成功）；`summary` 含 `up_avg_mbps/up_max_mbps/up_min_mbps/up_samples` |
| GET | `/api/metrics/ipv6` | 最新 IPv6 暴露快照（无则当场生成）；`POST /api/metrics/ipv6/check` 立即刷新返回 200 快照 |
| GET | `/api/security/events` | 安全事件列表 `?range=1h\|6h\|24h\|7d\|30d`（默认 24h）、`kind`、`severity`、`limit`（默认 100 最大 500）→ `{events:[{id, ts, kind, severity, ip, mac, detail, meta, acked_at}], count, from, to, by_kind, by_severity}` |
| GET | `/api/security/status` | 安全态势 `{ok, risk, gateway{ip, mac, baseline_mac, mac_matches, baseline_at}, last_check_at, events_24h, unacked_high, counts_by_kind, exposure{risk, score, checked_at}}` |
| POST | `/api/security/gateway/accept` | 接受当前网关 MAC 为新基线（记录 `accepted_gateway` info 事件、确认未确认的网关变化事件），返回最新 status |
| POST | `/api/security/events/{id}/ack`、`/api/security/ack-all` | 确认单条 / 全部安全事件 |
| GET | `/api/security/exposure` | 最新公网暴露自检快照（无则当场检查）：`{available, reason, checked_at, public_ip, upnp_available, vm, mappings[], local_listeners[], summary, notes, probe?}` |
| POST | `/api/security/exposure/check` | 同步重新执行暴露自检（≤10s）→ 200 新快照 |
| GET/POST/PUT/DELETE | `/api/webhooks[/{id}]` | webhook 管理：GET 列表 `{webhooks, count, available}`；POST 创建 201；PUT 部分更新（secret 缺省不改、空串清除）；DELETE 204；secret 永不回显（仅 `has_secret`） |
| POST | `/api/webhooks/{id}/test` | 同步投递 `test` 事件 → `{ok, status, duration_ms, error}` |
| GET | `/api/webhooks/events` | 支持的 webhook 事件类型与中文说明 `{events:[{event, description}]}` |
| GET | `/api/webhooks/{id}/deliveries` | 最近投递记录 `{deliveries:[{id, webhook_id, delivery_id, event, attempt, status, ok, duration_ms, error, created_at}], count}` |
| GET/POST | `/api/topology/boards` | 自定义拓扑面板列表 `{boards:[{id, name, positions, device_count, created_at, updated_at}], count}` / 创建 201（`{"name","positions"?}`；name 1–40 字符，positions ≤500 项，最多 20 个面板，非法 400 中文 `error`） |
| GET/PUT/DELETE | `/api/topology/boards/{id}` | 单个面板 / 部分更新（`name`/`positions` 可选；positions 提供则整体替换，`{}` 清空）/ 删除 204；不存在 404 |
| GET | `/api/events` | SSE：`hello`、`heartbeat`（25s）、`notification`、`device`、`scan`、`public_ip`（`{ip, prev_ip, changed_at}`）、`upnp`（`{action, ...}`）、`metrics`（`{kind: health\|dns\|speed\|ipv6, at}`）、`security`（`{id, kind, severity, ip, mac, title, detail, meta, ts, at}`）、`layout`（`{board_id, action: created\|updated\|deleted}`） |

> 详细字段语义、事件 payload 与给其他 worker 的接口约定见 [`docs/phase1-core-notes.md`](docs/phase1-core-notes.md)；UPnP/公网 IP 的最终 API 契约（字段、错误码、删除方式）见 [`docs/phase1-upnp-notes.md`](docs/phase1-upnp-notes.md)；Tailscale tailnet 节点的字段契约、迁移说明与实测记录见 [`docs/phase1-tailnet-notes.md`](docs/phase1-tailnet-notes.md)；Phase 2（服务目录/健康曲线/DNS+测速/IPv6）的精确 JSON 契约、降采样规则、告警去重与实测记录见 [`docs/phase2-notes.md`](docs/phase2-notes.md)；Phase 3（ARP 安全检测/公网暴露自检/webhook 出口）的阈值与冷却、风险评分、API 字段、webhook 事件映射表、签名/重试语义与 x99 实测见 [`docs/phase3-notes.md`](docs/phase3-notes.md)。

## 尚未实现（后续阶段）

- DDNS 自动更新（按决定不做，公网 IP 变化只做站内提醒）；
- 前端：UPnP 面板对新字段/删除确认/`upnp` 事件的完整适配（另一 worker 负责）；Phase 2 服务目录、健康曲线、DNS/测速、IPv6 观测的界面（另一 worker 按 `docs/phase2-notes.md` 对接）；Phase 3 安全中心/暴露自检/webhook 设置界面（另一 worker 按 `docs/phase3-notes.md` 对接）；
- 浏览器端展示能力降级提示与在线统计的完整 UI（当前仅最小适配：类型定义、扫描触发、WOL 反馈）。
