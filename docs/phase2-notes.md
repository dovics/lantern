# LANtern — Phase 2 后端实现笔记

> 2026-12-25（2026-12-26 凌晨完成实测）· 分支 `lantern-dev/p2-backend` · 范围：服务目录（A）、网络健康曲线（B）、DNS 解析测试 + 定期测速（C）、IPv6 暴露观测（D）。仅 Go 后端、迁移、docs/README/compose/Dockerfile 环境变量；**不改 `web/`**，前端按本文档契约对接。
>
> 不改 `docs/product.md`、`docs/tech-stack.md`、`docs/roadmap.md`。Phase 1 笔记见 `phase1-core-notes.md` / `phase1-upnp-notes.md` / `phase1-tailnet-notes.md`。

## 1. 代码结构

- `internal/metrics/`（新包）：
  - `service.go`：`metrics.Service`（Options/New/Start/Stop，参考 `upnp.Service` 生命周期）。统一持有 Store/Center/Logger/时钟，四个子服务 `Health()/DNS()/Speed()/IPv6()`；`broadcast(kind, at)` 发送 SSE `metrics` 事件。每个周期循环独立 goroutine，`Stop()` 取消并等待（6s 超时）。
  - `catalog.go`：服务目录纯函数 `DeriveServices(devices, gatewayIP)`（无 I/O，便于单测）。
  - `health.go`：`HealthService`（目标初始化/校验/替换、pro-bing ICMP 3 包 + TCP 降级、采样统计、网关连续 3 轮无响应告警与恢复通知、series/summary、降采样）。
  - `dns.go`：`DNSService`（`net.Resolver` 系统或自定义 dialer 到 `resolver:53`、每轮 4 域名并发、样本/序列/降采样）。
  - `speed.go`：`SpeedService`（Range GET 下载 + ttfb/耗时/字节/mbps、同刻单测、busy、样本/序列/summary）。
  - `ipv6.go` + `ipv6_neigh_linux.go` / `ipv6_neigh_other.go`：`IPv6Service`（接口地址分类、`/proc/net/{tcp,udp}6` 解析、netlink IPv6 邻居、快照落库/清理）。
  - 测试：`catalog_test.go`、`health_test.go`、`dns_test.go`、`speed_test.go`（httptest Range/字节/速度/超时/重定向）、`ipv6_test.go`（fixture `testdata/tcp6`、`udp6`）、`service_test.go`、`testutil_test.go`。
- `internal/store/migrations/0006_phase2_metrics.sql`：见 §2。
- `internal/store/metrics.go`：`health_targets`/`health_samples`/`dns_samples`/`speed_samples`/`ipv6_snapshots` 的 CRUD 与清理；`NotificationKindValid`（含 `health`）。
- `internal/store/devices.go`：`devices` 新增 `http_title/http_server/http_port` 读写（`DeviceIdentity` 同步支持）。
- `internal/scanner/scanner.go`：`Device` 新增 `http_title`/`http_server`/`http_port`（omitempty）；`classify.go` 的 `HTTPHint` 加 JSON tag。
- `internal/monitor/enrich.go`：发现扫描（首轮/手动）的 HTTP 头指纹把标题/Server/端口写入 `UpdateDeviceIdentity`（`pickHTTPHint` 选择最有信息量的一条；超时 500ms、不跟随重定向、不提交凭据——沿用现有 `Fingerprinter.probeHTTP`）。
- `internal/api/metrics.go` + `server.go`：`Options.Metrics *metrics.Service`（nil 时 `/api/metrics/*` 返回 503）；注册 §4–§7 的全部路由；`/api/system` 增加可选 `metrics` 摘要。
- `internal/notify/notify.go`：新增 `EventMetrics = "metrics"`。
- `internal/config/config.go`：新增 Phase 2 环境变量（§3）。
- `cmd/lantern/main.go`：构造 `metrics.Service` 并与 monitor/UPnP 一并 `Start`/`defer Stop`；`GatewayIP=iface.Gateway`；版本号 `0.2.0-phase2`。
- 文档/部署：`docs/phase2-notes.md`（本文）、`README.md`、`docker-compose.yml`、`Dockerfile` 环境变量说明。

## 2. 数据模型与迁移 `0006_phase2_metrics.sql`

不改 0001–0005。既有数据卷升级：`devices` 用 `ALTER TABLE ADD COLUMN` 追加 3 列（默认空/0），新表 `CREATE TABLE IF NOT EXISTS`，迁移器记录 version 6，重开幂等。

- `devices` 新列：`http_title TEXT DEFAULT ''`、`http_server TEXT DEFAULT ''`、`http_port INTEGER DEFAULT 0`。
- `health_targets(device_id INTEGER PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE, ip TEXT NOT NULL, enabled INTEGER DEFAULT 1, created_at INTEGER)`：设备删除时级联清理；启动/查询/每轮先 `SyncHealthTargetIPs` 把设备新 IP 同步到 `ip` 并清理孤儿行。
- `health_samples(id AUTOINCREMENT, target_ip, device_id, ts, sent, lost, rtt_min_ms REAL, rtt_avg_ms REAL, rtt_max_ms REAL, jitter_ms REAL, source TEXT)`；索引 `(target_ip, ts)`、`(device_id, ts)`。
- `dns_samples(id, ts, domain, resolver, ok, duration_ms, ips TEXT JSON, error TEXT)`；索引 `(domain, ts)`。
- `speed_samples(id, ts, url, bytes, duration_ms, ttfb_ms, mbps, ok, error)`；索引 `(ts)`。
- `ipv6_snapshots(id, ts, json TEXT)`；索引 `(ts)`。
- 单测 `TestMigration0006UpgradesV5DBWithData`：v5 带设备/子记录 → 升级 → 数据与 0005 字段完整、新表可用、FK 无违规、级联正常、重开幂等；另用生产卷只读拷贝实机验证 v5→v6（§11）。

## 3. 配置环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `LANTERN_HEALTH_INTERVAL` | `60s` | 健康探测周期；`0` 关闭周期（手动 `POST /check` 仍可用） |
| `LANTERN_HEALTH_MAX_TARGETS` | `8` | 监控目标上限（含网关），1–64 |
| `LANTERN_METRICS_RETENTION` | `168h` | 健康样本保留期（7 天） |
| `LANTERN_DNS_INTERVAL` | `300s` | DNS 测试周期；`0` 关闭周期 |
| `LANTERN_DNS_DOMAINS` | `www.baidu.com,goproxy.cn,github.com,registry-1.docker.io` | 逗号分隔；空/非法回退默认 |
| `LANTERN_DNS_RESOLVER` | 空 | 可选 resolver IP（如 `192.168.1.1`）；空=系统 resolver |
| `LANTERN_DNS_RETENTION` | `720h` | DNS 样本保留期（30 天） |
| `LANTERN_SPEED_INTERVAL` | `1800s` | 测速周期；`0` 关闭周期；启动后延迟 30s 首测 |
| `LANTERN_SPEED_URL` | `http://mirrors.aliyun.com/ubuntu/ls-lR.gz` | 测速 URL（x99 实测可达，支持 Range 206） |
| `LANTERN_SPEED_BYTES` | `5000000` | 每次最多下载字节数（`Range: bytes=0-<bytes-1>`） |
| `LANTERN_SPEED_TIMEOUT` | `20s` | 单次测速总超时（钳制 1s–5m） |
| `LANTERN_IPV6_INTERVAL` | `600s` | IPv6 快照周期；`0` 关闭周期（手动 `POST /check` 仍可用） |
| `LANTERN_IPV6_RETENTION` | `720h` | IPv6 历史快照保留期（30 天，始终保留最新一条） |

非法值回退默认并在启动日志/`config.Warnings` 给出警告。

## 4. 服务目录（A）

- 推导来源：`devices` 的 `open_ports`、`services`（mDNS/SSDP 标签）、`model`、`hostname`、`name`、`vendor`、`type`、`network`、`is_gateway`、`http_title`/`http_server`/`http_port`。纯推导、无实时探测；结果稳定排序（device_id → kind → 首端口 → id）。
- `GET /api/services`（可选 `?network=lan|tailnet`，其他值 400；`?kind=`）：
```json
{"services":[{"id":"dev-12-web-80","device_id":12,"device_name":"Windows Desktop","ip":"192.168.1.18","network":"lan","kind":"web","label":"401 Unauthorized","url":"http://192.168.1.18:80/","ports":[80],"protocol":"http","source":"port","confidence":0.8,"reason":"HTTP 标题「401 Unauthorized」"}],"count":9,"by_kind":{"web":3},"devices_scanned":18,"updated_at":1798216xxx}
```
  - `id` 稳定：`dev-<deviceID>-<kind>-<primaryPort>`（无端口信号时为 `-0`，如 mDNS-only 的 airplay/iot）。`device_name` 为 `DisplayName()`。`url` 无则 `null`；`ports` 恒为数组（可为空）。`source` ∈ `port|service|device|mdns|ssdp`。`by_kind` 按过滤后结果计数；`devices_scanned` 为设备总数；`updated_at` 取设备表最新 `last_seen`。
- kind 规则（按优先级/每设备每 kind 合并为一个条目，多端口合并、URL 取首个）：
  - `home-assistant`：8123 或 `home-assistant/homeassistant/hass` 标签/文本 → `http://ip:8123/`
  - `plex`：32400 或 plex 标签/文本 → `http://ip:32400/`
  - `jellyfin`：8096 或 jellyfin 标签/文本 → `http://ip:8096/`
  - `nas`：5000/5001/445/548 或 `smb/cifs/afp/timemachine/nfs/dsm/qnap` 标签或 NAS 厂商/类型 → 有 5001 用 `https://ip:5001/`，否则 5000 用 `http://ip:5000/`，否则 `smb://ip/`
  - `printer`：631/9100/515 或 `ipp/ipps/printer/printer-service/lpd/pdl-datastream` 或 type=printer → 有 631 用 `http://ip:631/`，否则 `ipp://ip:631/printers`
  - `airplay`：mDNS `airplay`/`raop` → `url=null`
  - `router`：网关/is_gateway、IGD 类标签或 type=router → 有 80 用 `http://ip/`（80 端口写法 `http://ip:80/`），否则 `http://ip/`
  - `media`：`media/dlna/mediaserver/contentdirectory/connectionmanager/avtransport/renderingcontrol` → `url=null`
  - `ssh`：22 或 `ssh/sftp-ssh` 标签 → `ssh://ip:22/`
  - `rdp`：3389 或 `rdp/ms-wbt-server` 标签 → `rdp://ip:3389`
  - `web`：其余 HTTP 端口（80/443/8080/8000/8443/8008/8888，以及 HTTP 指纹所在端口；NAS 已吃掉的 5000/5001 不再重复）或 `web/http/https/www/nginx/apache/caddy/traefik` 标签或存在 `http_title/http_server` → `label` 优先用 `http_title`，其次 `http_server`；URL 优先非 TLS 端口，其次 TLS 端口。
  - `iot`：`homekit/hap/hue/mqtt/googlecast/spotify-connect/companion-link/asquic/androidtvremote2/sleep-proxy/tailremote` 标签或 1883/8883/8008/8009 → `url=null`
  - `other`：以上未覆盖的开放端口，`label="TCP <port>"`，`url="tcp://ip:<port>"`，`confidence=0.4`
- 说明：前端若已有“溢出端口”折叠逻辑可按 `kind` 与 `confidence` 区分；`tailscale` 标签不映射任何 kind（纯 tailnet 设备通常无服务项）。

## 5. 网络健康曲线（B）

- 目标初始化：`Start` 后约 12s（等启动扫描 enrich 完成）若 `health_targets` 为空：网关（`is_gateway` 或 `ip==gateway`）+ 最多 5 台在线 LAN 设备，优先 `router > nas > computer > printer > unknown`，同优先级按 `last_seen` 降序，排除 phone/iot/tailnet；总数不超过 `LANTERN_HEALTH_MAX_TARGETS`。若 12s 时仍无设备，每轮/`POST /check` 时仍为空会再尝试。周期禁用（`0`）时 `Start` 仍会初始化目标（如设备表已有）。
- 每轮：对每个 enabled 目标并发（信号量 4）探测：`pro-bing` 特权 ICMP（`Count=3`，间隔 100ms，最后包后等 1s，单包超时 1s）记录 sent/lost/rtt min/avg/max(ms)/jitter（RTT 的平均绝对偏差）；ICMP 不可用（无 CAP_NET_RAW/权限错误）时降级 TCP connect（先试设备 `open_ports` 最多 3 个，再试 80/443/22/445/62078，取最小 connect 耗时，`sent=1`，全失败 `lost=1`，`source="tcp"`）。探测出错/上下文取消则跳过该目标本轮。只打这些目标，绝不触发全量扫描。
- 网关异常告警：连续 3 轮网关 `lost==sent` 且距上次网关通知 ≥ 30 分钟 → `notify.Center.Notify(ctx,"health","网关 <ip> 无法连通", body, &gatewayDeviceID)`，body 含本地时间、连续轮数、每轮包数、来源；处于 down 状态期间不再重复告警；恢复（任一非全丢轮）且距上次通知 ≥ 30 分钟 → `网关 <ip> 已恢复`（与 down 共用同一冷却键）。状态为进程内存（重启清零）。
- `GET /api/metrics/health/targets` → `{"targets":[{"device_id":16,"name":"Huawei IGD","ip":"192.168.1.1","is_gateway":true,"enabled":true,"type":"router"}],"max_targets":8,"interval_sec":60,"updated_at":...}`。`name` 为 `DisplayName()`；`updated_at` 为最近一轮/目标更新时间（内存）；`interval_sec` 为配置值（0=周期关闭）。
- `PUT /api/metrics/health/targets` body `{"device_ids":[12,13]}` → 校验：设备必须存在、为 LAN、有 IP；网关自动加入（首位）；去重后总数（含网关）> `max_targets` → **400** `{"error":"关键设备过多：最多 8 个（含网关），当前 9 个","max_targets":8}`；其他 400 也带 `max_targets` 字段。成功替换集合（保留已有行 `created_at`）并广播 SSE，返回同 GET。
- `POST /api/metrics/health/check` → **202** `{"accepted":true}`，异步立即执行一轮（周期关闭时用独立 goroutine 执行；每轮结束广播 SSE；并发手动触发合并为一次待执行）。
- `GET /api/metrics/health/series?target_ip=192.168.1.1&range=6h`（也可用 `device_id=16`；`range` ∈ `1h|6h|24h|7d`，默认 `6h`，无效 400；两者都没有 400；`device_id` 不存在 404）：
```json
{"target_ip":"192.168.1.1","device_id":16,"range":"6h","from":1798193xxx,"to":1798216xxx,"interval_sec":60,
 "points":[{"ts":1798216207,"rtt_avg_ms":0.839,"rtt_min_ms":0.839,"rtt_max_ms":0.839,"jitter_ms":0,"loss_pct":0,"source":"tcp"}],
 "summary":{"avg_ms":0.86,"min_ms":0.839,"max_ms":0.888,"p95_ms":0.888,"loss_pct":0,"samples":2,"last_ts":1798216207}}
```
  - 只给 `target_ip` 时先按 `health_targets.ip` 反查 device_id（再按 LAN 设备 IP），匹配到则 `device_id` 为该值并按 device_id 查样本（设备改 IP 后仍连续）；匹配不到 `device_id` 为 `null`，按 `target_ip` 查样本。只给 `device_id` 时 `target_ip` 取设备当前 IP。
  - `summary`：`avg_ms`=样本 rtt_avg 均值；`min_ms`=样本 rtt_min 最小；`max_ms`=样本 rtt_max 最大；`p95_ms`=样本 rtt_avg 的最近秩 P95；`loss_pct`=总丢包/总发送；`samples`=区间内样本数；`last_ts`=最新样本 ts；无有效 RTT 时四个 RTT 字段为 `null`。
- `GET /api/metrics/health/summary?range=1h`（`range` ∈ `1h|6h|24h|7d`，默认 `1h`，无效 400）→ `{"range":"1h","targets":[{"device_id":16,"name":"Huawei IGD","ip":"192.168.1.1","is_gateway":true,"last_ts":..,"last_rtt_ms":0.839,"last_loss_pct":0,"avg_ms":..,"p95_ms":..,"loss_pct":0,"status":"ok"}],"updated_at":ts}`。status：区间内无样本 `unknown`；最新样本全丢或区间 `loss_pct ≥ 50` → `down`；`loss_pct > 0` 或 `avg_ms > 100` → `warn`；否则 `ok`。最新样本全丢时 `last_rtt_ms` 为 `null`；`last_ts` 为区间内最新样本 ts（无样本 0）。列表含全部 enabled targets（无样本的也为 `unknown`）。

## 6. DNS 解析测试（C1）

- 每轮对每个域名并发 `LookupIPAddr`（超时 3s/域名，整轮 8s；系统 resolver 或 `net.Resolver{PreferGo:true}` + 自定义 dialer 到 `LANTERN_DNS_RESOLVER:53`），记录 ok、duration_ms（ms，两位小数）、ips（最多 4 个去重 IP 字符串，含 IPv6）、error（截断 200 字符；超时统一 `"timeout"`）。保留 30 天（每轮清理）。结果按域名升序落库/返回。
- `POST /api/metrics/dns/test` → 同步执行一轮（总超时 8s），落库并广播 SSE，200：
```json
{"resolver":"system","results":[{"domain":"github.com","ok":true,"duration_ms":0.08,"ips":["203.0.113.13"],"error":""}],"ran_at":1798215xxx}
```
  - `resolver` 为 `"system"` 或配置的 IP（如 `"192.168.1.1"`）。
- `GET /api/metrics/dns?range=24h`（`range` ∈ `1h|6h|24h|7d`，默认 `24h`，无效 400）：
```json
{"range":"24h","from":..,"to":..,"resolver":"system","interval_sec":300,"last_run_at":1798215xxx,
 "series":[{"domain":"www.baidu.com","points":[{"ts":..,"ok":true,"duration_ms":12.3}],
   "summary":{"ok_pct":100,"avg_ms":12.3,"p95_ms":15.0,"failures":0,"last_ok":true,"last_error":""}}]}
```
  - `series` 域名顺序：配置的 `LANTERN_DNS_DOMAINS` 顺序在前（仅包含区间内有样本的），其余有样本的域名按字母序追加。`interval_sec` 为配置值（0 表示周期关闭）。`last_run_at` 取最新样本 ts（无样本 0；本次进程运行过则为最近一次运行 ts）。
  - `summary`：`ok_pct`=成功占比；`avg_ms` 仅对成功样本求均值（无成功样本为 0）；`p95_ms` 为区间内全部样本耗时（含失败/超时）的最近秩 P95；`failures` 失败次数；`last_ok`/`last_error` 取最新样本。
  - 降采样：样本 > 720 时按与健康曲线相同步长分桶：`ts`=桶首样本 ts、`ok`=桶内全部成功才 true、`duration_ms`=桶内均值；最多 ~720 点/域名。

## 7. 测速（C2）

- 周期：`Start` 后延迟 30s 首测，之后每 `LANTERN_SPEED_INTERVAL`（`0` 关闭周期）；手动 `POST /api/metrics/speed/test` 立即异步执行（即使周期关闭）。同一时刻只允许一个测速。
- `POST /api/metrics/speed/test` → **202** `{"accepted":true,"running":true}`；进行中再次触发 → **409** `{"code":"busy","error":"测速进行中"}`。完成后落库并广播 SSE。下载走服务生命周期 context（不随 HTTP 请求取消）。
- 执行：`GET` 带 `Range: bytes=0-<bytes-1>`（服务器忽略 Range 返回 200 时最多读 `bytes` 字节即停），`ttfb_ms`、`duration_ms`（含 TTFB，两位小数）、实际读取字节数 `bytes`、`mbps=bytes*8/duration_s/1e6`（两位小数）；仅 2xx 且读到字节才算成功；非 2xx/超时/空 body/跨主机重定向记录 error（`HTTP 404`、`context deadline exceeded` 等），失败样本 `ok=false, mbps=0`。不提交凭据；最多跟随同主机 3 次重定向。
- `GET /api/metrics/speed?range=7d`（`range` ∈ `1d|7d|30d`，默认 `7d`，无效 400）：
```json
{"range":"7d","from":..,"to":..,"url":"http://mirrors.aliyun.com/ubuntu/ls-lR.gz","interval_sec":1800,"running":false,
 "last_run_at":1798216xxx,"last_error":"",
 "latest":{"ts":1798216xxx,"mbps":26.88,"ttfb_ms":19.36,"duration_ms":1488.05,"bytes":5000000,"ok":true,"error":""},
 "series":[{"ts":..,"mbps":..,"ttfb_ms":..,"duration_ms":..,"bytes":..,"ok":true,"error":""}],
 "summary":{"avg_mbps":25.53,"max_mbps":26.88,"min_mbps":24.18,"samples":2}}
```
  - `latest` 为最新一条样本（含失败；无任何样本时为 `null`）；`series` 为该 range 内全部样本（含失败，按 ts 升序）；`summary` 只统计 `ok=true` 的样本（`samples` 为成功数，avg/max/min 仅成功样本，无成功样本为 0）。`last_run_at` 为最近一次完成时间（0 表示从未运行），`last_error` 为最近一次错误（成功为空）。保留 90 天（每次测速后清理）。

## 8. IPv6 暴露观测（D）

- 快照来源：
  - 主机地址：遍历 `net.Interfaces`，IPv6 分类 `global`（2000::/3）、`ula`（fc00::/7，含 Tailscale `fd7a::`）、`link_local`（fe80::/10）；忽略 `::1`、组播、未指定、IPv4 映射。`global_available`=存在 global 地址；`global_ips` 去重排序。
  - 监听套接字：解析 `/proc/net/tcp6`（状态 `0A` LISTEN）与 `/proc/net/udp6`（状态 `07` bound），地址为 `::`（通配）或特定 global/ULA 地址；过滤 `::1`、link-local、组播。记录 `proto`(tcp|udp)、`bind`（`"[::]"` 或 `"[addr]"`）、`port`、`wildcard`；按 (proto,bind,port) 去重并按 port→proto→bind 排序。容器 host 网络下即宿主网络命名空间；不取进程名。
  - 邻居表：netlink `NeighList(0, FAMILY_V6)`（同 `ip -6 neigh` 数据源），MAC→IPv6 列表；按 MAC 匹配 LAN 设备生成 `devices[].link_local/global/ula`（仅列出至少有一个 IPv6 地址的设备，按 device_id 升序）；设备自身 `ip` 为 IPv6 时也归入；未匹配任何设备的邻居全部放入 `neighbors_without_device`（含 fe80:: link-local）。零/广播/组播 MAC 与 loopback/组播地址过滤。未实现 mDNS AAAA 收集（现有 mDNS 解析未采集 AAAA，暂不做）。
  - 汇总 `summary`：`devices_with_global`、`devices_with_link_local`、`wildcard_v6_listeners`；`exposed_risk`：无 global 地址 → `none`；有 global 且无通配监听 → `low`；有 global 且有通配监听但不含敏感端口 → `medium`；有 global 且通配监听含敏感端口（22/80/443/3389/445/2080/18080/21/23/3306/5432/6379/5900）→ `high`。
  - `notes` 固定说明仅从本机内部视角观测、ISP/光猫防火墙可能拦截入站、无法从内部验证公网可达性；`recommendations` 至少给出“如无 IPv6 需求可在光猫关闭 IPv6 或启用防火墙”与“若需使用 IPv6 请确认光猫/路由器入站防火墙默认拦截并只放行必要端口”，`high` 时追加一条紧急建议，存在 link-local 设备时追加说明。
- 存储：`ipv6_snapshots(id, ts, json)`；`Start` 时立即生成一份，之后每 `LANTERN_IPV6_INTERVAL`；每次生成后按 `LANTERN_IPV6_RETENTION` 清理旧快照但始终保留最新一条。
- `GET /api/metrics/ipv6` → 最新快照 JSON；从未生成过时当场生成一份（落库+广播）。`POST /api/metrics/ipv6/check` → 立即刷新并返回 **200** 快照。快照结构：
```json
{"available":true,"reason":"","checked_at":ts,"interval_sec":600,
 "host":{"global_available":false,"addresses":[{"iface":"enp7s0","addr":"fe80::..","scope":"link_local"},{"iface":"tailscale0","addr":"fd7a:..","scope":"ula"}],"global_ips":[],"listening":[{"proto":"tcp","bind":"[::]","port":22,"wildcard":true}],"listening_wildcard_count":25},
 "devices":[{"device_id":12,"name":"Windows Desktop","ip":"192.168.1.18","mac":"00:..","link_local":["fe80::.."],"global":[],"ula":[]}],
 "neighbors_without_device":[{"mac":"..","addr":"fe80::.."}],
 "summary":{"devices_with_global":0,"devices_with_link_local":7,"wildcard_v6_listeners":25,"exposed_risk":"none"},
 "notes":["..."],"recommendations":["..."]}
```
  - `checked_at` 为采集时刻（服务时钟，unix 秒）；`reason` 正常为空，采集异常时 `available=false` 并给出原因；`interval_sec` 反映当前配置。

## 9. SSE 与通知

- `notify.EventMetrics = "metrics"`；`/api/events` 以 `event: metrics` 发送，`data` 为 `{"type":"metrics","payload":{"kind":"health|dns|speed|ipv6","at":ts},"at":ts}`。
  - 广播时机：健康每轮完成、`PUT /api/metrics/health/targets` 成功；DNS 每轮/手动测试完成；测速每次完成；IPv6 快照生成/手动刷新完成。
- 网关不可达/恢复通知：`kind="health"`（`notifications.kind` 为自由文本无 CHECK 约束；`store.NotificationKindValid` 已含 `health`）。`device_id` 指向网关设备；标题 `网关 <ip> 无法连通` / `网关 <ip> 已恢复`。

## 10. 其他接口变化与限制

- `/api/system`（`/api/status`）新增可选 `metrics` 字段（仅 `metrics.Service` 接入时出现，不触发采集）：`{"health_targets":6,"health_interval_sec":60,"dns_interval_sec":300,"dns_resolver":"system","speed_interval_sec":1800,"speed_running":false,"ipv6_interval_sec":600,"ipv6_available":true,"ipv6_exposed_risk":"none"}`。
- `GET /api/devices` 与 JSON 导出中设备新增可选字段 `http_title`、`http_server`、`http_port`（omitempty；CSV 导出列未改动）。现有 API/SSE 契约与测试保持兼容（迁移测试版本号断言更新为 6）。
- 单测用 `httptest.Server`（Range 206 / 忽略 Range 200 / 404 / 超时 / 空 body / 跨主机重定向）与注入的 fake resolver/runner/collector，无外网依赖；真实外网在 x99 临时实例验证（§11）。
- ICMP 特权模式依赖 `CAP_NET_RAW`；本机普通用户实测时 `/api/health` 显示 `icmp.available=false`，健康探测自动降级为 TCP（`source="tcp"`）；容器生产环境（root + NET_RAW）走 ICMP。
- 健康目标首次初始化依赖启动扫描：`Start` 时若设备表为空得到空集合，约 12s 后首轮（或 `POST /check`/下一周期）在表仍为空时再次尝试初始化。
- `/api/services` 基于已存储指纹（无实时探测）；新设备需等首轮/手动扫描 enrich 才有 `open_ports`/`http_title` 等；mDNS/SSDP 标签随时合并。
- IPv6 观测仅内部视角，无法验证 ISP/光猫入站策略；`/proc/net/*6` 在 host 网络下反映宿主网络命名空间，看不到进程名；未采集 mDNS AAAA。
- 失败降级：任一子系统探测失败只记日志/样本 error，不影响主服务、monitor、UPnP 或 SSE；`metrics.Service` 未注入时 `/api/metrics/*` 返回 503。所有网络/DB 调用带超时或受取消控制。

## 11. x99 实测记录（2026-12-26，独立实例 18081 + 临时 DB，未触碰 18080 生产容器/卷/镜像）

> 本机以普通用户 `user` 运行二进制（无 CAP_NET_RAW，monitor 处于 degraded），`LANTERN_UPNP_DISABLED=1`，Tailscale/真实局域网可见。

- `GET /api/services`：`count=9`，`by_kind={"other":1,"rdp":1,"router":2,"ssh":2,"web":3}`，`devices_scanned=18`；示例：`dev-12-rdp-3389`（`rdp://192.168.1.18:3389`）、`dev-12-ssh-22`、`dev-12-web-80`（label `401 Unauthorized`，`http://192.168.1.18:80/`）、`dev-16-router-80`（网关 Huawei IGD，`http://192.168.1.1:80/`，端口 [80,443]）、`dev-17-router-80`（192.168.1.17，source=service）。
- `GET /api/metrics/health/targets`：自动初始化为 6 个目标（网关 Huawei IGD + 5 台在线 LAN：unknown/computer/router，已排除 phone）。
- `POST /api/metrics/health/check` → 202；`summary?range=1h`：网关 `last_rtt_ms=0.839, loss=0, status=ok`，`192.168.1.18` 2.856ms ok、`192.168.1.115` 3.502ms ok、`192.168.1.17` 3.669ms ok、两台无端口设备 100% loss `down`（TCP 降级路径）；`series?target_ip=192.168.1.1&range=6h`：`device_id=16`，2 点 `source=tcp`（本机非 root 降级），summary `samples=2, loss_pct=0`。`PUT targets`：tailnet 设备 400（且带 `max_targets:8`），合法集合 200。
- `POST /api/metrics/dns/test`：200，4 域名全部 ok（github.com 0.08ms、goproxy.cn 7.45ms 4 IP、registry-1.docker.io 7.43ms、www.baidu.com 1.8ms）；`GET /api/metrics/dns?range=24h` 4 个域名各有点，`ok_pct=100`。
- `POST /api/metrics/speed/test`：202，进行中再次 POST 409 `{"code":"busy","error":"测速进行中"}`；完成后 `GET /api/metrics/speed?range=30d`：`latest.mbps=26.88, ttfb_ms=19.36, duration_ms=1488.05, bytes=5000000, ok=true`，两次成功样本 `avg=25.53 max=26.88 min=24.18`（`mirrors.aliyun.com` 支持 Range 206）。
- `GET /api/metrics/ipv6` / `POST /api/metrics/ipv6/check`：`host.global_available=false`，`wildcard_v6_listeners=25`（tcp/udp `[::]` 含 22/80/443/2080/18080 等），`devices_with_link_local=7`（7 台设备按 MAC 匹配到 fe80::），`neighbors_without_device=9`，`exposed_risk="none"`；`addresses` 含 enp7s0/docker0/veth 的 fe80:: 与 tailscale0 的 `fd7a:115c:a1e0::2`（ula）。
- SSE：`/api/events` 收到 `event: hello`，随后 `event: metrics` `{"type":"metrics","payload":{"at":...,"kind":"ipv6"},"at":...}`、`kind=health`、`kind=dns`、`kind=speed`。
- 资源：临时实例 RSS ≈ 28–29MB（启动 20s 后 `ps`；含扫描/Tailscale/多次测速）；生产容器 `lantern` 未改动仍 ~22MB。
- 生产卷拷贝升级实测：`docker cp lantern:/data/lantern.db` 到临时文件（只读拷贝），用新二进制 + `LANTERN_*_INTERVAL=0 LANTERN_UPNP_DISABLED=1 LANTERN_TAILSCALE=off LANTERN_DEGRADED=1` 在 18082 启动：自动从 version 5 升到 6，19 台设备/3 条通知保留，新增 5 张表与 3 个设备列存在，`/api/services` 19 项（含 airplay/nas/iot）、目标初始化 6 个；随后停止实例并删除全部临时文件。全程未停止/重启/修改生产容器、卷、镜像。
