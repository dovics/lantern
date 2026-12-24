# LANtern

家庭局域网感知与网络健康工具：轻量、单容器、自用。Go 单二进制后端 + 内嵌 React 拓扑图前端 + SQLite，跑在 x99 上持续观测局域网。

> 产品与路线图见 [`docs/product.md`](docs/product.md)、[`docs/tech-stack.md`](docs/tech-stack.md)、[`docs/roadmap.md`](docs/roadmap.md)。

## 当前状态（项目骨架）

这是一个可构建、可运行的骨架，**不包含 Phase 1 的完整功能**：

- 后端：`cmd/lantern`（配置、优雅关闭）、`internal/store`（SQLite + 嵌入式迁移：`devices` / `device_events` / `port_mappings` / `notifications` / `settings`）、`internal/api`（`/api/health`、`/api/devices`、`/api/notifications`、`/api/port-mappings`、`/api/settings`、SSE `/api/events`、内嵌前端 + SPA fallback）、`internal/notify`（通知中心：落库 + SSE 广播）、`internal/{scanner,upnp,monitor}`（类型与接口占位）。
- 前端 `web/`：React 19 + TypeScript + Vite + Tailwind CSS v4 + framer-motion + lucide-react + React Flow（`@xyflow/react`）+ TanStack Query。暗色玻璃拟态拓扑图（路由器居中放射布局、在线脉冲环 / 离线置灰、在线流光边 / 离线虚线边）、节点与画布右键菜单、设备列表、UPnP 映射占位页、设置占位页、通知铃铛（SSE 实时刷新）。
- 部署：多阶段 `Dockerfile`（Node 构建前端 → Go 静态二进制 → distroless 运行镜像）、`docker-compose.yml`（`network_mode: host`、`cap_add: [NET_RAW]`、数据卷 `/data`、`restart: unless-stopped`）。

## 本地开发

前置：Go 1.25+、Node 23+、npm。

```bash
# 1) 构建前端（tsc + vite build + 同步到 internal/web/dist 供 go:embed 内嵌）
cd web && npm install && npm run build && cd ..

# 2) 构建并运行后端
go build -o bin/lantern ./cmd/lantern
LANTERN_SEED_DEMO=1 ./bin/lantern          # 监听 :8080，DB 默认 ./data/lantern.db
```

打开 <http://127.0.0.1:8080> 即可看到拓扑图。也可以前后端分开跑：

```bash
# 终端 A：后端
LANTERN_SEED_DEMO=1 LANTERN_DEMO_EVENTS=1 go run ./cmd/lantern

# 终端 B：Vite 开发服务器（/api 代理到 :8080，带 HMR）
cd web && npm run dev                      # http://localhost:5173
```

### 环境变量

| 变量 | 默认值 | 说明 |
|---|---|---|
| `LANTERN_ADDR` | `:8080` | HTTP 监听地址（避开 80/443 冲突） |
| `LANTERN_DB` | `./data/lantern.db` | SQLite 文件路径；容器内为 `/data/lantern.db` |
| `LANTERN_DATA_DIR` | DB 所在目录 | 非 DB 持久化数据目录 |
| `LANTERN_SEED_DEMO` | 未设置 | 设为 `1` 时，若 `devices` 表为空则写入 7 台演示设备 |
| `LANTERN_DEMO_EVENTS` | 未设置 | 设为 `1` 时每 30 秒推送一条演示通知（验证 SSE） |

### 常用命令

```bash
make help          # 列出所有 target
make web-build     # 构建前端并同步到 internal/web/dist
make build         # 构建静态二进制 bin/lantern
make vet test      # go vet + go test
make docker-build  # docker build -t lantern:latest .
```

### 验证

```bash
curl http://127.0.0.1:8080/api/health
curl http://127.0.0.1:8080/api/devices
curl -N http://127.0.0.1:8080/api/events      # SSE：hello / heartbeat / notification / device
```

## Docker 部署

```bash
docker compose up -d --build      # 构建镜像并在 host 网络下启动
docker compose logs -f lantern
docker compose down
```

- `network_mode: host` + `cap_add: [NET_RAW]`：读取真实 ARP 表、收发 mDNS/SSDP 多播、做 ICMP 探活以及访问光猫 UPnP IGD（后续 Phase 1 使用）。
- 数据持久化在命名卷 `lantern-data` 的 `/data/lantern.db`。
- 默认监听 `:8080`（`docker-compose.yml` 中通过 `LANTERN_ADDR` 修改）。
- 想在容器里看演示数据：取消 compose 中 `LANTERN_SEED_DEMO` / `LANTERN_DEMO_EVENTS` 的注释后重启。

## 目录结构

```
lantern/
├── cmd/lantern/          # 入口：配置、store、HTTP 服务、优雅关闭
├── internal/
│   ├── api/              # HTTP API + SSE + 内嵌前端 SPA
│   ├── config/           # 环境变量配置
│   ├── monitor/          # 探活调度 / 公网 IP（占位）
│   ├── notify/           # 站内通知中心（落库 + SSE 广播）
│   ├── scanner/          # ARP / 主动探测 / mDNS / SSDP（占位）
│   ├── store/            # SQLite 存储与迁移
│   ├── upnp/             # UPnP IGD（占位）
│   └── web/              # go:embed 前端产物（internal/web/dist）
├── web/                  # React 19 + Vite + Tailwind v4 + React Flow
├── docs/                 # 产品 / 技术选型 / Roadmap
├── Dockerfile
├── docker-compose.yml
└── Makefile
```

## API 一览（骨架）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/health` | 健康检查（DB ping、SSE 订阅者数、uptime） |
| GET | `/api/devices` | 设备列表（空库返回空数组；前端在空/不可达时回退内置演示数据） |
| POST | `/api/devices` | 新增/更新设备（供种子数据与后续发现流程使用） |
| PATCH | `/api/devices/{id}` | 修改名称 / 备注 |
| DELETE | `/api/devices/{id}` | 删除设备 |
| POST | `/api/devices/{id}/wol` | Wake-on-LAN（占位：记一条通知） |
| GET | `/api/devices/{id}/events` | 设备在线历史 |
| GET/POST/DELETE | `/api/port-mappings[/{id}]` | 端口映射台账（占位：仅本地记录，未下发路由器） |
| GET | `/api/notifications` | 通知列表 + 未读数 |
| POST | `/api/notifications/{id}/read`、`/api/notifications/read-all` | 标记已读 |
| GET/PUT | `/api/settings[/{key}]` | 设置读写 |
| GET | `/api/events` | SSE：`hello`、`heartbeat`（25s）、`notification`、`device`、`public_ip` |

## 尚未实现（Phase 1 及以后）

- 真实的 ARP / mDNS / SSDP 发现、精准探活、在线历史写入；
- 真实 Wake-on-LAN 魔术包发送；
- UPnP IGD 枚举 / 新增 / 删除 / 保活与公网 IP 获取、DDNS；
- 新设备接入告警、公网 IP 变化提醒等通知来源（目前只有占位操作产生的通知）；
- 设置页的持久化与后端联动。
