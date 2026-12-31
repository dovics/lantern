# LANtern — 技术选型

> 2026-12-24 · 约束：轻量、单容器 Docker、自用、部署在 x99（Ubuntu 24.04 物理机，Go 1.25 / Node 23 / Docker 29）

## 结论一览

| 层 | 选型 | 一句话理由 |
|---|---|---|
| 后端 | **Go 1.25**，单静态二进制 | 内存几 MB、无运行时；网络协议 stdlib 就能做，无 cgo |
| 网络扫描 | 纯 Go：`golang.org/x/net` + raw socket / `net.ListenMulticastUDP` | 免 libpcap/cgo；ARP、mDNS、SSDP 全部纯 Go |
| UPnP | `github.com/huin/goupnp` | Go 生态最成熟的 IGD 客户端 |
| 探测 | `github.com/prometheus-community/pro-bing`（ICMP）+ ARP 单包 | 精准单包探测，不用 nmap |
| 存储 | **SQLite**（`modernc.org/sqlite`，纯 Go） | 单文件，零运维，无数据库容器 |
| 实时推送 | **SSE**（Server-Sent Events） | 单向服务端推事件够用，比 WebSocket 简单 |
| 前端 | **React 19 + TypeScript + Vite** | 生态全，自绘拓扑和右键菜单最顺手 |
| 拓扑图 | **React Flow（@xyflow/react）** | 内置 pan/zoom/自定义节点/边；原生 `onNodeContextMenu` / `onPaneContextMenu` 做右键菜单；自算布局（路由器居中放射） |
| 样式/动效 | **Tailwind CSS v4 + framer-motion + lucide-react** | 暗色玻璃拟态 + 节点光晕/脉冲/流动虚线，低成本"炫酷" |
| 数据层 | **TanStack Query** + SSE 失效刷新 | 列表轮询和实时事件统一 |
| 健康曲线 | **Recharts**（或 uPlot） | 简单折线够用，不引 ECharts 这种大件 |
| 部署 | 多阶段 Dockerfile → `scratch`/distroless 镜像；`go:embed` 前端产物；GitHub Actions 构建并推送 GHCR，版本取自仓库根 `VERSION` | 镜像 ~15–25 MB，单容器；x99 上用 `docker compose pull && docker compose up -d` 部署，可由 localserver（Traefik）统一维护 |
| 通知 | **系统内部通知** | 站内通知中心（铃铛 + 未读列表），SSE 推送；不接 Slack/邮件 |

## 容器要点

- `network_mode: host`：必须，否则看不到真实 ARP/多播。
- `cap_add: [NET_RAW]`（ARP/ICMP 原始包所需），不需 `privileged`。
- 数据卷：`/data/lantern.db`（SQLite）+ 配置。
- `restart: unless-stopped`。
- 前端构建在镜像构建期完成，`go:embed dist` 打进二进制，运行时无 Node。
- 版本：仓库根 `VERSION` 文件是唯一来源，构建时通过 `-ldflags "-X main.version=<VERSION>[+<GIT_SHA>]"` 注入；`.github/workflows/docker.yml` 在 main push / `v*` tag / 手动触发时跑测试并推送 `ghcr.io/dovics/lantern`（`:latest`、`:<VERSION>`、`:<完整 sha>`）。详见 [`release-notes.md`](release-notes.md)。

## 目录结构建议

```
lantern/
├── cmd/lantern/main.go
├── internal/
│   ├── scanner/      # ARP / 主动探测 / mDNS / SSDP
│   ├── upnp/         # IGD 枚举、增删、保活
│   ├── monitor/      # 探活调度、历史、公网 IP/DDNS
│   ├── store/        # SQLite
│   ├── notify/       # 站内通知
│   └── api/          # HTTP + SSE
├── web/              # React + Vite + React Flow
├── docs/
├── Dockerfile
├── docker-compose.yml
└── go.mod
```

## 为什么不是别的

- **Python + scapy/FastAPI**：写起来快，但内存 100MB+、scapy 慢、单容器要带解释器和依赖；自用长期常驻不如 Go。
- **Rust**：性能和体积没问题，开发速度换不来收益。
- **nmap 子进程**：需要装 nmap、输出解析脆、重量级；只有想做 OS 指纹时才考虑。
- **Neo4j / Postgres**：设备量几十台，SQLite 完全够。
- **Three.js / 3D 力导向图**：视觉很炫但信息可读性差、内存重，不适合"一眼看清设备"。
- **Cytoscape.js**：图算法强，但 React 集成和自定义交互不如 React Flow 顺。

## 拓扑图交互约定

- 节点：设备图标（按类型：路由器/电脑/手机/IoT/打印机/NAS）+ 名称 + IP + 在线脉冲环；离线置灰。
- 边：路由器到设备；在线实线流光，离线虚线；悬停高亮关联边。
- 右键节点：重命名/备注、Wake-on-LAN、加 UPnP 映射、查看历史、复制 IP/MAC。
- 右键空白：刷新扫描、导出、布局切换。
