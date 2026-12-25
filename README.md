# LANtern

家庭局域网感知与网络健康工具：轻量、单容器、自用。Go 单二进制后端 + 内嵌 React 拓扑图前端 + SQLite，跑在 x99 上持续观测局域网。

> 产品与路线图见 [`docs/product.md`](docs/product.md)、[`docs/tech-stack.md`](docs/tech-stack.md)、[`docs/roadmap.md`](docs/roadmap.md)；Phase 0 实测结论见 [`docs/phase0-findings.md`](docs/phase0-findings.md)；Phase 1 后端实现要点见 [`docs/phase1-core-notes.md`](docs/phase1-core-notes.md)、[`docs/phase1-upnp-notes.md`](docs/phase1-upnp-notes.md) 与 [`docs/phase1-tailnet-notes.md`](docs/phase1-tailnet-notes.md)（Tailscale tailnet 节点发现）。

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
- **未包含**：DDNS 自动更新（按主人决定不做）；前端 UPnP 面板与新字段/事件的完整适配（另一 worker 负责）。前端页面仅做最小适配，拓扑/历史展示仍以既有页面为主。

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
| `LANTERN_SCAN_WINDOW` | `3s` | 启动/手动扫描时主动 mDNS/SSDP 查询监听窗口 |
| `LANTERN_UPNP_INTERVAL` | `60s` | UPnP 映射对账/保活/重建周期（钳制 15s–10m） |
| `LANTERN_PUBLIC_IP_INTERVAL` | `60s` | 公网 IP 轮询周期；`0` 关闭；最小 15s |
| `LANTERN_UPNP_DISABLED` | 未设置 | 设为 `1` 完全关闭 UPnP 服务（端口映射接口降级） |
| `LANTERN_UPNP_ONLY_LOCAL_TARGETS` | `true` | 仅允许把端口映射指向本机（`internal_ip ∈ router.local_ips`）；`false`/`0`/`off` 关闭。华为光猫对非本机目标的 AddPortMapping 返回 UPnP 402，LANtern 默认本地预校验直接拒绝（409 `target_not_allowed`） |
| `LANTERN_TAILSCALE` | `auto` | Tailscale 集成开关：`auto`（socket 可用则启用，否则跳过并在 capabilities 标记原因）/ `off` 关闭 |
| `LANTERN_TAILSCALE_SOCKET` | `/var/run/tailscale/tailscaled.sock` | tailscaled LocalAPI Unix socket 路径（只读读取 status） |
| `LANTERN_TAILSCALE_REFRESH` | `60s` | tailnet 状态同步周期（钳制 10s–10m；只读本地 socket，无网络开销） |
| `LANTERN_DEGRADED` | 未设置 | 设为 `1` 强制降级模式（禁用主动 ARP/ICMP） |
| `LANTERN_SEED_DEMO` | 未设置 | 设为 `1` 时，若 `devices` 表为空则写入 7 台演示设备 |
| `LANTERN_DEMO_EVENTS` | 未设置 | 设为 `1` 时每 30 秒推送一条演示通知（验证 SSE） |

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
curl -N http://127.0.0.1:18080/api/events       # SSE：hello / heartbeat / notification / device / scan / public_ip / upnp
```

## Docker 部署

```bash
docker compose up -d --build      # 构建镜像并在 host 网络下启动
docker compose logs -f lantern
docker compose down
```

**为什么以 root 运行**：Phase 0 实测确认 raw AF_PACKET（ARP）和 raw ICMP socket 需要 `CAP_NET_RAW`；在 distroless 镜像中让非 root 用户持有该能力不稳定，因此运行阶段去掉 `USER nonroot`、以 root 运行，配合 `cap_add: [NET_RAW]`（不需要 `privileged`，不需要 `NET_ADMIN`），`/data` 卷归 root。`network_mode: host` 是硬性要求（bridge 模式下看不到 `enp7s0` 的真实邻居表和多播）。

**Tailscale**：compose 默认把宿主机 `/var/run/tailscale` 目录只读挂进容器（`- /var/run/tailscale:/var/run/tailscale:ro`；挂目录而不是单个 socket 文件，避免未安装 Tailscale 时 Docker 在目标路径创建目录）。镜像里不需要 tailscale 二进制，Go 代码直接用 `net/http` 走 Unix socket 调 LocalAPI。宿主机直接运行（`go run`/二进制）时默认同样读取 `/var/run/tailscale/tailscaled.sock`，可用 `LANTERN_TAILSCALE_SOCKET` 覆盖。没有 Tailscale 的机器可删掉该挂载或设 `LANTERN_TAILSCALE=off`；socket 不存在/无权限时不会报错，只在 `/api/health` 的 `capabilities.tailscale.reason` 与 `/api/system` 的 `tailscale.reason` 给出原因，且**不会**让 `degraded` 变 true。

- 默认监听 `:18080`（`docker-compose.yml` 中通过 `LANTERN_ADDR` 修改）。
- 数据持久化在命名卷 `lantern-data` 的 `/data/lantern.db`。
- 容器启动会自检能力并在 `/api/health` 的 `capabilities` 中暴露；缺能力时自动降级。
- 想在容器里看演示数据：取消 compose 中 `LANTERN_SEED_DEMO` / `LANTERN_DEMO_EVENTS` 的注释后重启。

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
│   ├── store/            # SQLite 存储与迁移（0001 + 0002 + 0003_upnp + 0004_tailnet）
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
| GET | `/api/events` | SSE：`hello`、`heartbeat`（25s）、`notification`、`device`、`scan`、`public_ip`（`{ip, prev_ip, changed_at}`）、`upnp`（`{action, ...}`） |

> 详细字段语义、事件 payload 与给其他 worker 的接口约定见 [`docs/phase1-core-notes.md`](docs/phase1-core-notes.md)；UPnP/公网 IP 的最终 API 契约（字段、错误码、删除方式）见 [`docs/phase1-upnp-notes.md`](docs/phase1-upnp-notes.md)；Tailscale tailnet 节点的字段契约、迁移说明与实测记录见 [`docs/phase1-tailnet-notes.md`](docs/phase1-tailnet-notes.md)。

## 尚未实现（后续阶段）

- DDNS 自动更新（按决定不做，公网 IP 变化只做站内提醒）；
- 前端：UPnP 面板对新字段/删除确认/`upnp` 事件的完整适配（另一 worker 负责）、服务目录、健康曲线、IPv6 观测等 Phase 2 内容；
- 浏览器端展示能力降级提示与在线统计的完整 UI（当前仅最小适配：类型定义、扫描触发、WOL 反馈）。
