# LANtern — Phase 1 后端核心实现笔记

> 2026-12-25 · 对应分支 `lantern-dev/p1-core` · 范围：设备发现、持续在线感知、在线历史、Wake-on-LAN、新设备告警、相关 API 与测试。
>
> 不含：UPnP 端口映射与公网 IP（另一个 worker 负责）。相关扩展点见文末。

## 1. 实现要点

### 1.1 运行环境与能力自检

- 容器以 **root** 运行（去掉 distroless 的 `USER nonroot`），`network_mode: host` + `cap_add: [NET_RAW]`，不需要 `privileged` / `NET_ADMIN`（Phase 0 实测结论）。
- 默认端口 **18080**（`LANTERN_ADDR=:18080`，config.go / Dockerfile / docker-compose.yml / README / Vite 代理同步修改）。
- 启动时 `monitor.checkCapabilities()` 逐项自检（不发探测包，只开/关 socket）：
  - `arp`：`mdlayher/arp.Dial` 打开 AF_PACKET（capability 探测后立即关闭）
  - `icmp`：`icmp.ListenPacket("ip4:icmp", ...)`（raw ICMP）
  - `neighbor`：读一次邻居表（netlink 或 `/proc/net/arp`）
  - `mdns` / `ssdp`：绑定 5353 / 1900 并 join 多播组（失败时该能力标为不可用）
  - `tcp_probe`：恒定可用（TCP 兜底不需要特权）
  - `upnp`：默认 `available:false, reason:"upnp 尚未初始化"`，UPnP worker 可调用 `monitor.SetCapabilities(...)` 更新
- `raw_sockets = arp || icmp`；两者都不可用即 `degraded=true`，`reasons` 列出每项降级原因。降级时：
  - 跳过主动 ARP / ICMP / ARP 单包 / IP→MAC 解析；
  - 仍运行邻居表被动摄取、mDNS/SSDP 被动监听与主动查询、TCP 兜底探活、WOL（UDP 不需要特权）。
  - `LANTERN_DEGRADED=1` 可强制降级（测试用）。
- `/api/health` 增加 `capabilities`、`degraded`、`port`、`interface`、`scan`、`version`；`/api/system`（别名 `/api/status`）提供汇总。

### 1.2 接口识别（`internal/scanner/netutil.go`）

- `DetectInterface(override, subnetOverride)`：解析 `/proc/net/route` 选 metric 最小的默认路由接口（x99 → `enp7s0`），回退到第一个非忽略接口；`LANTERN_IFACE` / `LANTERN_SUBNET` 可覆盖。
- 忽略接口：`lo`、`docker0`、`cni0`、`flannel.1`、`tailscale0`、`zt*`、`veth*`、`br-*`、`virbr*`、`tun*`、`tap*`、`wg*`、`podman*`、`dummy*`。
- 子网默认由接口地址推导；若接口前缀宽于 /24（如 /16）默认收窄为 /24（显式 `LANTERN_SUBNET` 时按用户值）。
- 忽略地址：`0.0.0.0/8`、`127.0.0.0/8`、`169.254.0.0/16`、`224.0.0.0/4`（多播）、`240.0.0.0/4`（含广播），以及 MAC 为全零 / 广播 / 多播（I/G 位）的邻居。

### 1.3 邻居表（`neighbor.go` + `netlink_linux.go`）

- 优先 `github.com/vishvananda/netlink v1.3.1` 的 `NeighList(FAMILY_V4)`（带 NUD 状态、`NTF_ROUTER` 标志）；失败回退 `/proc/net/arp`。
- 状态归一化：`REACHABLE`/`PERMANENT`/`NOARP`/`DELAY`/`PROBE` 视为可确认；`STALE` 为弱证据；`INCOMPLETE`/`FAILED` 丢弃。
- 过滤多播 IP 与多播 MAC、接口名过滤。

### 1.4 ARP 主动扫描（`arp.go`，mdlayher/arp）

- `ARPScanner.Scan` 对子网所有 host 地址（排除网络地址/广播/自身）按 5ms 间隔发 ARP 请求，等待 2s（Phase 0 实测 2–4s、单核 3% 瞬时、<12MB）。
- 回复（OperationReply）作为该 MAC 的权威 IP；允许观察到的请求发送者（`allowObserved`）在无回复时补充；忽略自身/多播/广播。
- `Probe(ips, timeout)`：单包 ARP 探测（用于探活兜底与 IP→MAC 解析）。
- 无 `CAP_NET_RAW` 时返回包装 `scanner.ErrCapabilityUnavailable` 的错误，monitor 据此即时标记 ARP 不可用并进入降级。

### 1.5 mDNS（`mdns_parse.go` + `mdns.go`，`golang.org/x/net/dns/dnsmessage`）

- 绑定 `0.0.0.0:5353`，`SO_REUSEADDR` + `SO_REUSEPORT`（与 avahi 共存，Phase 0 已验证），join `224.0.0.251` 并绑定 LAN 接口，`IP_MULTICAST_IF` 指向 LAN 接口。
- 被动监听：`Listen` 持续收包按源 IP 归属；维护实例 → SRV → A 的关联缓存，PTR/TXT 帮助归属服务标签；`mdns-passive`。
- 主动查询：`Query(window)` 发送 PTR 查询（`_services._dns-sd._udp` 及 `_http._tcp`、`_workstation._tcp`、`_companion-link._tcp`、`_airplay._tcp`、`_raop._tcp`、`_ipp._tcp`、`_printer._tcp`、`_smb._tcp`、`_googlecast._tcp`、`_ssh._tcp`、`_homekit._tcp` 等 19 个类型）；收到 meta 答案后对服务类型补发 PTR；对实例补发 SRV+TXT；对 SRV target 补发 A。
- 服务标签：`_airplay._tcp.local` → `airplay`；`_services._dns-sd._udp` 不作为服务标签。
- 主机名：取 SRV target 的 A 记录或 A 记录名（去掉 `.local`），忽略以 `_` 开头的服务实例名。
- 限制：多播流量稀疏（Phase 0 观测 35s 仅 18 个 mDNS 包），不能覆盖全部设备；未做 mDNS 缓存 TTL 驱逐（缓存只增不减，设备量小可接受）。

### 1.6 SSDP（`ssdp_parse.go` + `ssdp.go`）

- 绑定 `0.0.0.0:1900`（reuse），join `239.255.255.250` 指定接口。
- 主动 M-SEARCH：`ssdp:all`、`upnp:rootdevice`、`InternetGatewayDevice:1`、`InternetGatewayDevice:2`。
- 解析响应/NOTIFY 的 `ST/NT`、`USN`、`LOCATION`、`SERVER`；从 URN 提取服务标签：`InternetGatewayDevice` → `igd`、`WANIPConnection` → `wan-ip-connection`、`Layer3Forwarding` → `layer3-forwarding`，其他服务名转 kebab-case（如 `NetworkSyncService` → `network-sync-service`）。
- 抓取 `LOCATION` 设备描述 XML（超时 1.5s、最多 512KB、最多 2 次重定向、**只允许与响应源同 IP 的 LOCATION** 防 SSRF），取 `friendlyName`（作主机名）、`manufacturer`（作厂商）、`modelName`/`modelDescription`、`serviceList` 服务标签、是否 IGD；403/失败/非 200 一律忽略（x99 上 `192.168.1.17` 的 `upnpap.xml` 返回 403，被正确忽略，只记 `network-sync-service`）。
- 描述缓存：成功 10 分钟、失败 30 秒，按 LOCATION 键控。
- 结果按 IP 聚合进设备 `services`；SSDP 只提供 IP 无 MAC，monitor 再通过邻居表/单包 ARP 解析 MAC（见 1.9）。

### 1.7 OUI 与类型推断（`oui.go` + `classify.go`）

- 内嵌 `data/oui.txt.gz`（约 42k 条，来源：nmap `nmap-mac-prefixes` + IEEE `oui.csv`/`oui36.csv` 合并去重，gzip 后约 390KB，`go:embed` 进二进制，懒加载到 map，线程安全）。先查 36-bit（MA-S），再查 24-bit（MA-L）。
- 本地管理位（首字节 bit1）优先判定为 `随机 MAC`，不查表。
- 类型推断优先级：router（网关）→ printer（ipp / 打印机厂商或名字）→ nas（smb/afp/timemachine / Synology・QNAP 等）→ phone（companion-link/rdlink / iPhone・Android 名称）→ computer（workstation/rdp / laptop・desktop・x99 等）→ iot（googlecast/airplay/raop/homekit / bravia・chromecast・sonos 等）→ unknown。
- 人工通过 `PATCH type` 固定后 `type_source=manual`，自动推断不再覆盖。

### 1.8 探活与防抖（`monitor/tracker.go` + `monitor/probe.go`）

- 每 `LANTERN_PROBE_INTERVAL`（默认 45s）一轮，启动约 2s 后先跑一轮：
  1. 读邻居表；MAC 匹配且状态 REACHABLE/PERMANENT/NOARP 的设备直接确认在线（不发包）；DELAY/PROBE 仅记 `Maybe`。
  2. 其余设备（包括离线设备）并发（上限 32）探测：`MultiProber` = raw ICMP 单包（`pro-bing v0.7.0` 特权模式，超时默认 1s）→ 未响应则 TCP 兜底（默认端口 80/443/22/445/62078，并发 dial，超时 1s）→ 仍未响应且 ARP 可用时单包 ARP。
  3. **防抖**：`Tracker` 状态机，`OfflineThreshold=2`（连续 2 轮无响应才离线）且 `Grace=3×ProbeInterval`（上次确认超过宽限期未再确认即离线）。单轮无响应绝不判离线。
- 状态翻转：`SetOnline` 维护 `online_since`/`uptime_seconds`/`disconnects`，写入 `device_events`（`online` / `offline`，detail 带来源或原因），SSE 广播 `device` 事件。
- 探活对离线设备也发包，所以重新上线的设备下一轮即可恢复在线。
- 已知设备的 `last_seen` 在确认时推进；`online_since` 为本次上线起点；`uptime_seconds` 含当前会话；`current_uptime_seconds` 为当前会话秒数（离线为 0）。

### 1.9 发现流水线与摄取（`monitor/service.go`）

- 首轮扫描（startup）与手动扫描（`POST /api/scan`）执行一次完整发现，顺序：邻居表快照 → /24 ARP 扫描 → mDNS 查询窗口 → SSDP 查询窗口 → 对仅 IP 的 mDNS/SSDP 结果解析 MAC（重读邻居表，仍缺失则单包 ARP/ICMP，再重读）。
- 所有观察走单一写入路径 `ingest()`（互斥串行）：
  - MAC 规范化、过滤广播/多播/自身；
  - 新 MAC → 创建设备（`first_seen`/`last_seen`），记录 `seen` 事件；
  - OUI 厂商补全；类型推断；hostname/vendor/services/gateway 合并更新；
  - `RecordIP`：记录 IP 历史并更新当前 IP，旧 IP 非空且变化时写 `ip_change` 事件（meta JSON `{"ip","old_ip"}`）；
  - 已确认观察 → `Tracker.Confirm` → 需要时 `SetOnline(true)` + `online` 事件；STALE/弱证据 → `Maybe`，不改在线状态。
  - 新建设备、IP 变更、上线翻转、名称/服务变化时广播 SSE `device` 事件。
- 被动 mDNS/SSDP 收到即触发同样路径（`onMulticastSighting`）：先按 IP 找已有设备；找不到则查邻居表，仍不行则暂存内存 hint，等 MAC 出现时合并。
- `scanCh` 缓冲 1 的手动扫描请求由探活协程异步执行（若正在扫描则等待其结束后执行）。扫描各阶段通过 SSE `scan` 事件推送。
- 定时全量扫描（`LANTERN_SCAN_INTERVAL`，默认 `1h`，`0`/`off` 关闭，钳制 1m–24h）：启动扫描与 `BaselineHold` 结束后开始计时，到点走同一 `runScan` 路径（`trigger="scheduled"`），不受启动基线抑制、新设备正常告警（`BeginBaseline` 仅启动扫描触发）；若到点时已有扫描在运行则跳过该轮并记日志。详见 `docs/periodic-scan-notes.md`。
- 实时感知（`docs/realtime-detect-notes.md`）：
  - netlink 邻居事件订阅（`RTM_NEWNEIGH`/`RTM_DELNEIGH`）、AF_PACKET 被动 ARP 嗅探：正向证据（REACHABLE/PERMANENT/NOARP、ARP 发送者）入队由单协程走 `applyConfirm`/`ingest`，已知设备不刷 SSE，新设备可被动发现；DEL/FAILED/INCOMPLETE 仅作离线提示，不翻转离线；不可用时静默降级、错误退避重连。
  - 最近离线设备快速探活（`LANTERN_FAST_PROBE_INTERVAL` 默认 `5s`，`LANTERN_RECENT_OFFLINE_WINDOW` 默认 `5m`，均可 `0`/`off` 关闭）：只探测离线事件在窗口内的设备（及近期离线提示设备），`MultiProber` + ARP 兜底，与基础轮共享 in-flight 互斥；成功即 `applyConfirm`，失败不计 miss、不写 offline 事件。

### 1.10 新设备告警与基线（`monitor/alert.go`）

- `AlertPolicy`: 启动时 `BeginBaseline()` → 首轮扫描 → 扫描完成后再保持 `BaselineHold=15s`（吸收首轮晚到的 ARP/mDNS/SSDP 回复）→ `EndBaseline()`。基线期间发现的 MAC 仍创建设备（写 DB，成为“已知”），但不告警。手动扫描与定时扫描立即 `EndBaseline()`。
- 基线后：只有 **DB 中不存在** 的新 MAC 才触发 `new_device` 通知（`notify.Center.Notify` 落库 + SSE `notification` 事件，带 `device_id`，标题“发现新设备”，正文 `IP · MAC · 厂商`），同一 MAC 进程内最多一次。
- 重启时：已有 DB 设备在 `ingest` 中按 MAC 命中，不会走创建分支 → 不告警；首轮启动的基线窗口再兜底吸收新发现。实测：删除 DB 中一台在线设备后手动扫描约 20s 内触发 `new_device`；重启后 `found=19 new=0`，无任何新告警。

### 1.11 Wake-on-LAN（`scanner/wol.go`）

- `BuildMagicPacket`：6×0xFF + 16×MAC（102 字节）；拒绝非法/广播/多播 MAC。
- `WOLSender.Wake`：UDP 源地址绑定 LAN 接口 IP，发往 `255.255.255.255:9` 与子网定向广播（如 `192.168.1.255:9`），返回实际发送地址列表；部分失败只要有一个成功即视为成功并返回已发送目标。
- API：`POST /api/devices/{id}/wol` → 200 `{ok, mac, broadcast:[...], targets:[...]}`；`POST /api/wol` 任意 MAC；非法 MAC 400；设备不存在 404；monitor 未运行 503；发送失败 502 带 error。成功后写一条 `system` 通知。

## 2. 数据库变更（迁移 `0002_core_stats.sql`，未改 `0001`）

- `devices` 新增列：`online_since INTEGER DEFAULT 0`、`uptime_seconds INTEGER DEFAULT 0`（已完成会话累计；API 返回时含当前会话）、`disconnects INTEGER DEFAULT 0`、`type_source TEXT DEFAULT ''`（`auto`/`manual`）。
- `device_events` 新增列：`meta TEXT DEFAULT ''`（结构化 JSON，如 `ip_change` 的 `old_ip/ip`）；事件 kind：`seen`、`online`、`offline`、`ip_change`。
- 新表 `device_ips(id, device_id FK ON DELETE CASCADE, ip, first_seen, last_seen, UNIQUE(device_id, ip))` + 索引。
- 索引 `idx_device_events_device_id (device_id, id DESC)`、`idx_device_ips_device`。

## 3. API 变更与字段说明

既有路由全部保留。新增/变化：

| 方法 | 路径 | 变化 |
|---|---|---|
| GET | `/api/health` | 新增 `degraded`、`capabilities{arp,icmp,neighbor,mdns,ssdp,tcp_probe,upnp,raw_sockets,degraded,reasons}`、`port`、`interface{name,ip,subnet,broadcast,gateway,mac}`、`scan`（ScanStatus）、`version` |
| GET | `/api/system`、`/api/status` | 新增：`service,version,uptime_sec,addr,degraded,capabilities,interface,scan,network{public_ip,public_ip_since,online,checked_at},device_count,online_count,subscribers,public_ip` |
| GET | `/api/devices` | 每个设备新增：`online_since`、`disconnects`、`uptime_seconds`、`current_uptime_seconds`、`type_source` |
| GET | `/api/devices/{id}` | 新增单设备查询 |
| PATCH | `/api/devices/{id}` | 改为**指针字段部分更新**：`{"name":"x"}` 不再清空 note；可传 `type`（合法值见 `DeviceType`，写入即 `type_source=manual`）；未知字段忽略；非法 type 400 |
| GET | `/api/devices/{id}/events` | 新增 `before`（事件 id 游标，返回 id < before）、`offset`；响应新增 `total`、`next_before`；设备不存在返回 404 |
| GET | `/api/devices/{id}/ips` | 新增：`{ips:[{ip,first_seen,last_seen}],count}`，最近优先 |
| GET | `/api/devices/export?format=csv\|json` | 新增。CSV 列：`mac,ip,hostname,name,note,vendor,type,online,is_gateway,services,first_seen,last_seen,online_since,disconnects,uptime_seconds,current_uptime_seconds,type_source`；JSON：`{exported_at,count,devices:[Device + ip_history]}`；非法 format 400 |
| POST | `/api/scan` | 新增：202 `{accepted,scan_id,status}`；monitor 未运行 503 |
| GET | `/api/scan/status` | 新增：扁平字段 `running,scan_id,phase(neighbor/arp/mdns/ssdp/done),trigger(startup/manual/scheduled),started_at,finished_at,last_scan_at,last_duration_ms,last_found,last_new,last_error,next_probe_at,probe_interval_sec,scan_interval_sec,next_scan_at,fast_probe_interval_sec,recent_offline_window_sec,fast_probe_enabled` + 嵌套 `status` |
| POST | `/api/devices/{id}/wol` | 改为真实发送；200 `{ok,mac,broadcast,targets}`；不再有 `placeholder` 字段 |
| POST | `/api/wol` | 新增：任意 MAC 发送（`{"mac":"..."}`） |

## 4. SSE 事件约定

`GET /api/events`，`event: <type>` + `data: {type,payload,at}`；已有事件名不变：

- `hello` / `heartbeat`：不变（`{type:"heartbeat",at}`）。
- `notification`：`payload` 为通知对象（`id,kind,title,body,device_id?,read_at?,created_at`）；标记已读时沿用 `{read_id}` / `{read_all}`。
- `device`：现在 `payload = {id, online, device:<完整 Device>, reason?: "online"|"offline"|"update"|"create"|""}`；删除时仍为 `{deleted_id}`。旧前端若按 `payload.id/mac` 判断可兼容读取 `payload.id` 与 `payload.device.mac`（payload 顶层不再重复 `mac`）。
  - **给前端 worker 的提示**：当前 `App.tsx` 的处理 `payload.id` 有值即 toast，建议改为读取 `payload.device.mac` 或按 `reason` 区分。
- `scan`：新增。`payload = {scan_id?, running:bool, phase:"neighbor"|"arp"|"mdns"|"ssdp"|"done"|..., trigger?, found?, new?, duration_ms?}`。
- `public_ip`：名字保留，留给 UPnP worker；本 worker 不推送。

## 5. 给 UPnP worker 的接口约定

- `internal/upnp` 占位接口（`Client{List,Add,Delete,ExternalIP}`、`PortMapping`）保留未动；port-mappings API 与 store 未改语义。
- `monitor.Service` 扩展点：
  - `SetStatusProvider(StatusProvider)`：`StatusProvider{ PublicIP(ctx) (ip string, since int64, ok bool) }`，`/api/system` 的 `network`/`public_ip` 与 `monitor.Status()` 会调用它填充，并由 `/api/health` 透出。
  - `SetCapabilities(monitor.Capability)`：更新 `capabilities.upnp` 与 `reasons`。
  - `/api/health` 已含 `port`（如 `:18080`）、`interface.gateway`/`interface.ip`。
- SSE 事件 `public_ip` 已在前端 hook 中监听并失效 health 查询（`useLanternEvents`），`payload` 约定自由（建议 `{ip, prev_ip?, changed_at}`）。
- 启动时 UPnP 发现建议复用 SSDP 查询结果（`scanner.SSDPSighting` 的 `igd` 服务标签）或独立用 `goupnp`；不要修改 `scanner` 的 SSDP 发送目标列表语义（如需要可另加）。
- 若 UPnP worker 也要启动后台协程，建议在 `cmd/lantern/main.go` 中并行 `go upnpService.Start(ctx)`，并在 `defer` 中停止；不要改 `monitor.New` 签名（如必须改，协调者可合并）。

## 6. 实测记录（x99，容器 host + NET_RAW，2026-12-25）

- 镜像：`docker compose build` 成功（distroless root，`/app/lantern` 静态二进制，约 18MB 内存占用）。
- 启动：`LAN interface detected iface=enp7s0 ip=192.168.1.59 subnet=192.168.1.0/24 gateway=192.168.1.1 mac=00:fa:00:00:00:01`；`capabilities ok arp=true icmp=true neighbor=true mdns=true ssdp=true`。
- 发现：首轮邻居表 11 台；ARP /24 扫描 2.06s 收到 5 台（`192.168.1.1/3/4/63/80`）；mDNS 解析出 `192.168.1.18 host=win-desktop-01 service=win-desktop`、`192.168.1.115 host=dev-tm1604 service=tailremote`；SSDP 识别网关 `Huawei IGD`（`igd`、`wan-ip-connection`、`layer3-forwarding`）与 `192.168.1.17` 的 `network-sync-service`（403 描述忽略）。最终 12 台（去重后），网关识别为 `type=router, is_gateway=true`。
- 探活：45s 间隔轮次正常；邻居 REACHABLE 直接确认，`192.168.1.108` 经 TCP 兜底、`192.168.1.114` 经 ICMP 确认；测试用虚构设备（`02:aa:bb:cc:dd:ee @192.168.1.147`，标记在线）连续 2 轮无响应后翻离线：event `offline` detail `离线 · 连续 2 轮无响应`，`disconnects=1`。
- 手动扫描：`POST /api/scan` → 202，`scan_id=2`，约 23s 完成（`last_found=19`，阶段 neighbor→arp→mdns→ssdp→done）。
- 告警：删除一台在线设备（`192.168.1.17`）后手动扫描，约 20s 内出现 `new_device` 通知（`device_id=14`）；重启容器（保留 DB）后启动扫描 `found=19 new=0`，无新告警。
- WOL：`POST /api/devices/2/wol` 与 `POST /api/wol` 返回 `ok:true, broadcast:["255.255.255.255:9","192.168.1.255:9"]`；非法 MAC 400。
- 降级：宿主机普通用户（无 CAP_NET_RAW）跑同一二进制：`degraded:true`，`arp/icmp` reason 为 `socket: operation not permitted`；邻居表 + mDNS/SSDP 仍发现 9 台在线；手动扫描 2.5s 完成；WOL 仍可发送。
- 资源（空载，`docker stats --no-stream`）：内存 **16–19 MB**，CPU **0.08%–1.8%**（采样瞬时），PIDs 20；与产品 <100MB 目标对照（Phase 0 探针 <12MB）。
- 集成测试（容器内 `--network host --cap-add NET_RAW`）：`TestIntegrationNeighborTable/Capabilities/Multicast/ARPScan/WOLSend` 全通过。

## 7. 已知限制与未完成项

- mDNS：缓存无 TTL 淘汰；未解析 mDNS 的 NSEC/记录去重；对只发查询不发响应的设备（如 Phase 0 的 `.117`）不会产生主机名。A 记录仅在查询窗口/被动收包时归属，滞后于查询的回复可能漏归因。
- SSDP：只解析 LOCATION 与少量 XML 字段；不处理 `BOOTID`/`CONFIGID` 更新；设备描述仅取根 `device` 字段，嵌入设备的 friendlyName 未展开。
- 探活：`MultiProber` 先 ICMP 再 TCP；对同时封 ICMP 和常见端口的设备只能靠 ARP 兜底（邻居表 STALE 时依赖 ARP 单包）。TCP 探测会连接目标端口，可能唤醒/记录连接日志，属预期行为。
- 设备类型推断基于启发式，可能误判；可用 PATCH type 人工纠正（`type_source=manual` 后不再自动改）。
- 新设备告警：删除设备会清除进程内告警记忆（`monitor.ForgetDevice`，DELETE 路由已调用），同一 MAC 重新出现会再次告警（设计如此）；重启后按 DB 判断。
- 扫描合并：正在扫描时再次 `POST /api/scan` 返回当前 scan_id 并排队一次，未做“返回 accepted:false”区分。
- 前端仅最小适配（类型字段、PATCH 只传已改字段、WOL 真实结果提示、`scan` 事件监听），能力降级提示与统计展示待前端 worker 完成。
- 未实现 UPnP / 公网 IP / DDNS（见 §5 扩展点）。
