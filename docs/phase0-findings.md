# LANtern — Phase 0 实测探测记录

> 2026-12-25 00:04–00:57 CST · 执行机 x99（192.168.1.59）· 探测脚本源码与原始 JSON 在 `/tmp/lantern-phase0/`（未提交，可按需复现）
>
> **说明**：本文档中的公网 IP（`203.0.113.10`）为 RFC 5737 文档示例地址，并非真实地址；未写入任何光猫后台凭据。

## 1. 环境信息

| 项目 | 实测值 |
|---|---|
| 主机 | `lantern-host`，Ubuntu 24.04.5 LTS，内核 `7.0.0-44-generic` x86_64 |
| 硬件 | 20 vCPU，32 GB 内存（`nproc` / `free -m`） |
| LAN 网卡 | `enp7s0`（r8169），MAC `00:fa:00:00:00:01`，IPv4 `192.168.1.59/24`，IPv6 link-local `fe80::2fa:ff:fe00:1/64` |
| 默认网关 | `192.168.1.1`，MAC `00:e0:fc:00:00:01`（华为光猫） |
| 路由 | `default via 192.168.1.1 dev enp7s0`；`192.168.1.0/24 dev enp7s0` |
| 多播路由 | `ip route get 224.0.0.251`、`ip route get 239.255.255.250` 均解析到 `dev enp7s0 src 192.168.1.59` |
| 防火墙 | `ufw` systemd unit 为 active (exited)，但 `/etc/ufw/ufw.conf` 中 `ENABLED=no`；`rp_filter=2`；非 root 无法查看 nft/iptables 规则（`nft list ruleset` 报 Operation not permitted） |
| 宿主机用户 | `uid=1000(user)`，无 `CAP_NET_RAW`（`/proc/self/status` 的 `CapEff=0`）；`/usr/bin/ping` 带 `cap_net_raw=ep` 所以普通 ping 可用；`tcpdump` 报权限不足 |
| 宿主机服务 | `avahi-daemon` active，占用 UDP `0.0.0.0:5353` / `[::]:5353`；`systemd-resolved` active |
| 外网出口 | 直连 `proxy.golang.org` / `registry-1.docker.io` 超时；`goproxy.cn` 可访问；Docker daemon 通过 `HTTP_PROXY=http://192.168.1.18:2080`（`/etc/systemd/system/docker.service.d/http-proxy.conf`）拉镜像，`docker pull golang:1.25-alpine` 成功 |
| Go | `go1.25.2 linux/amd64`；探针程序用 `CGO_ENABLED=0 GOTOOLCHAIN=local` 编译为静态二进制（约 2.3–6.5 MB） |
| Node | `v23.6.0` |
| Docker | Client/Server `29.10.1`，Docker Compose `v5.8.1`，存储驱动 `overlay2`，cgroup `systemd`，runc 1.5.3 |
| 探测用依赖 | `github.com/huin/goupnp v1.3.1`、`github.com/mdlayher/arp`、`github.com/prometheus-community/pro-bing v0.7.0`、`golang.org/x/net`（`dnsmessage` + `ipv4`）、`github.com/vishvananda/netlink v1.3.1` |

### 当前运行中的容器（`docker ps`，2026-12-25 00:04 快照）

| 容器 | 镜像 | 网络/端口 |
|---|---|---|
| `feedwise` | `ghcr.io/dovics/feedwise:sha-9f03172` | bridge，`3000/tcp`（仅容器内，未发布到宿主） |
| `totoro-panel` | `ghcr.io/dovics/totoro-panel:...` | bridge，`0.0.0.0:2080->2080/tcp`、`[::]:2080->2080/tcp` |
| `traefik` | `traefik:v3.7.1` | bridge，`0.0.0.0:80->80/tcp`、`0.0.0.0:443->443/tcp`（v4+v6） |
| `cloudflare-ddns` | `timothyjmiller/cloudflare-ddns:2.3.1` | `host` 网络，无发布端口 |
| `buildx_buildkit_sharp_volhard0` | `moby/buildkit:buildx-stable-1` | bridge |
| `buildx_buildkit_hopeful_montalcini0` | `moby/buildkit:buildx-stable-1` | bridge |
| `pi-test` | `pi-agent:latest` | bridge（healthy） |

另有已退出容器 `feedwise-test-db`（postgres:16-alpine，Exited 10 天前），未运行。

---

## 2. 逐项验证

### 2.1 容器 `network_mode: host` 读取 ARP / 邻居表 — ✅ 可用

**命令**

```bash
# 宿主机直接读取
ip -4 neigh show dev enp7s0
cat /proc/net/arp

# 探针（netlink NeighList + /proc/net/arp），分别跑在宿主机 / host 网络容器 / bridge 容器
/tmp/lantern-phase0/bin/neigh v4
docker run --rm --network host -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine /b/neigh v4
docker run --rm --network host --cap-add NET_RAW -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine /b/neigh v4
docker run --rm --network host --cap-drop ALL -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine /b/neigh v4
docker run --rm --network bridge -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine /b/neigh v4   # 对照
```

**关键输出摘要（00:34 快照）**

宿主机 `ip -4 neigh show dev enp7s0`（单播条目）：

```text
192.168.1.1  lladdr 00:e0:fc:00:00:01 REACHABLE
192.168.1.17  lladdr 00:e0:fc:00:00:02 STALE
192.168.1.18  lladdr 00:fa:00:00:00:03 STALE
192.168.1.49 lladdr 02:aa:bb:cc:dd:37 STALE
192.168.1.103 lladdr 04:7a:0b:00:00:01 STALE
192.168.1.108 lladdr 00:03:93:00:00:01 STALE
192.168.1.114 lladdr 02:aa:bb:cc:dd:37 STALE
192.168.1.115 lladdr 00:02:b3:00:00:01 REACHABLE
192.168.1.120 lladdr 02:aa:bb:cc:dd:63 STALE
192.168.1.121 lladdr 02:aa:bb:cc:dd:64 STALE
```

- 宿主机 netlink：`enp7s0` 共 13 条 IPv4 邻居 = 上述 10 个单播设备 + `224.0.0.22` / `224.0.0.251` / `239.255.255.250` 三条 `NOARP` 多播条目；`/proc/net/arp` 中 `enp7s0` 为这 10 个单播设备。
- 容器 `--network host`（默认能力 / `--cap-add NET_RAW` / `--cap-drop ALL` 三种配置）：netlink 结果与宿主机**完全一致**（10 单播 + 3 多播），`/proc/net/arp` 也一致；`--cap-drop ALL` 时 `CapEff=0` 仍可读取。差异只有邻居状态字段在并发探测时的瞬时变化（如某一条 `STALE` vs `REACHABLE`/`DELAY`）。
- 容器默认网桥模式（`--network bridge`）对照：容器内只有 `lo` 与 `eth0 172.17.0.4/16`，**看不到 `enp7s0`**，IPv4 邻居表为空；拿到的是宿主机 docker0 网段的视角。

**其他观察**

- IPv6：宿主机 `ip -6 neigh show dev enp7s0` 有 18 条（link-local）；容器 netlink `FAMILY_V6` 同样能看到（一次快照 39 条，含 `INCOMPLETE` 与无 MAC 条目，随时间波动）。
- 邻居表是动态缓存：初始快照 10 个单播设备；ARP 扫描/ICMP 探测后 `.89`、`.117` 等条目出现（后来单播邻居达 12 条）；对 `.103`/`.121` 单包 ping 无响应后条目变为 `INCOMPLETE`。**单次邻居表快照不等于全部在线设备**。
- 设备身份有噪声：`192.168.1.49` 与 `192.168.1.114` 的 MAC 同为 `02:aa:bb:cc:dd:37`；`.49`/`.120`/`.121` 的 MAC 首字节带本地管理位（首字节 `02`），疑似手机 MAC 随机化或一机多 IP。Phase 1 台账需保留 IP→MAC 历史，不能假设 MAC 永久唯一。

**结论**：`network_mode: host` 是硬性要求；host 网络下读取邻居表不需要额外 capability，容器内与宿主机直接读取结果一致。

---

### 2.2 容器内接收 mDNS（UDP 5353）与 SSDP（UDP 1900）多播 — ✅ 可用

**命令**

```bash
# 自写 Go 探针：绑定 0.0.0.0:5353 / 0.0.0.0:1900（SO_REUSEADDR+SO_REUSEPORT），
# join 224.0.0.251 / 239.255.255.250 并指定 enp7s0，主动发 mDNS PTR 查询（t=0、t=5s）
# 与 SSDP M-SEARCH（ST=ssdp:all / upnp:rootdevice / IGD:1 / IGD:2），记录全部收包
/tmp/lantern-phase0/bin/discover -iface enp7s0 -secs 35 -out /tmp/lantern-phase0/out/discover-host.json

docker run --rm --network host --cap-add NET_RAW \
  -v /tmp/lantern-phase0/bin:/b:ro -v /tmp/lantern-phase0/out:/o golang:1.25-alpine \
  /b/discover -iface enp7s0 -secs 25 -out /o/discover-docker-netraw.json

# 对照：--cap-drop ALL（无任何 capability）时多播收包是否受影响
docker run --rm --network host --cap-drop ALL -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine \
  /b/discover -iface enp7s0 -secs 8

# 标准库方式核对：net.ListenMulticastUDP("udp4", enp7s0, 224.0.0.251:5353)
/tmp/lantern-phase0/bin/mcast
docker run --rm --network host --cap-add NET_RAW -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine /b/mcast
```

**关键输出摘要**

| 运行环境 | 时长 | mDNS 原始包 | mDNS 查询/响应 | SSDP 响应包（去重 USN） | SSDP NOTIFY | 错误 |
|---|---|---|---|---|---|---|
| 宿主机（uid 1000） | 35 s | 18 | 14 / 4 | 24（14） | 0 | 无 |
| 容器 host + NET_RAW | 25 s | 18 | 14 / 4 | 24（14） | 0 | 无 |
| 容器 host + `--cap-drop ALL` | 8 s | 9 | 5 / 4 | 24（14） | 0 | 无 |
| 容器 host + `--cap-drop ALL --cap-add NET_RAW` | 8 s | 9 | 5 / 4 | 24（14） | 0 | 无 |
| 宿主机复测（20 s） | 20 s | 12 | 8 / 4 | 24（14） | 0 | 无 |

- **mDNS 设备**（35 s 窗口）：`192.168.1.18`、`192.168.1.108`、`192.168.1.115`，加上本机 `192.168.1.59` 自己的查询；容器 25 s 窗口额外看到 `192.168.1.117`（它只发查询）。共 4–5 个源 IP。
  - `.18` 响应：`_services._dns-sd._udp.local. PTR _win-desktop._tcp.local.`（2 次）
  - `.115` 响应：`_services._dns-sd._udp.local. PTR _tailremote._tcp.local.`（2 次）
  - `.108` / `.117` 周期性查询：`_companion-link._tcp.local. PTR`、`_rdlink._tcp.local. PTR`（Apple Continuity / 附近设备发现，只有问题没有答案）
  - 未收到 SRV/TXT/A 记录（本轮只主动查询了 4 个 PTR 名，未按服务实例继续追问）；也没有收到任何设备主动宣告的 `NOTIFY`。
- **SSDP 设备/服务**（每次抓包稳定复现，去重后 14 个 USN）：
  - `192.168.1.1`（华为光猫，10 个 USN）：`upnp:rootdevice`、`InternetGatewayDevice:1`、`WANDevice:1`、`WANConnectionDevice:1`、`Layer3Forwarding:1`、`WANCommonInterfaceConfig:1`、`WANIPConnection:1` 及 3 个 `uuid:00e0fc37-...` 根/子设备；`LOCATION: http://192.168.1.1:49652/49652gatedesc.xml`。
  - `192.168.1.17`（另一台华为设备，4 个 USN）：`upnp:rootdevice`、`InternetGatewayDevice:1`、`urn:www-huawei-com:service:NetworkSyncService:1`、`uuid:00000000-0000-4000-8000-000000000002`；`LOCATION: http://192.168.1.17:37443/upnpap.xml`。取该 URL 返回 **HTTP 403 Forbidden**，无法拿到设备描述，不能当 IGD 使用。
  - 未收到 `InternetGatewayDevice:2` 的响应。
  - 同时旁听到局域网里其他客户端的 M-SEARCH 请求（`.115`、`.1`、`.18` 等），说明多播双向可见。
- **端口绑定行为**（宿主机 `python3 socket` 验证）：普通 `bind 0.0.0.0:5353` 失败（`Address already in use`，被 avahi 占用）；设 `SO_REUSEADDR` 后成功；`SO_REUSEADDR + SO_REUSEPORT` 成功；`bind 0.0.0.0:1900` 普通绑定即可成功（当前无占用者）。Go 标准库 `net.ListenMulticastUDP` 在宿主机与容器内均返回 OK，3 秒内收到 1 个 mDNS 包。
- **收包时长/数量小结**：多播流量非常稀疏（35 s 内 mDNS 18 包、SSDP 响应 24 包）；只靠被动监听可发现设备/服务很少，主动查询（mDNS PTR、SSDP M-SEARCH）是必要的补充。
- **防火墙/多播路由**：未发现阻塞——`ip route get` 多播路由正常，`/proc/net/igmp` 中 `enp7s0` 已加入 `239.255.255.250`；`ufw` 未启用（`ENABLED=no`）；容器与宿主机抓到的包一致。多播收包**不需要** `CAP_NET_RAW`（`--cap-drop ALL` 同样收到）。

**结论**：容器 host 网络下 mDNS（5353）与 SSDP（1900）收包均正常，无需额外 capability；需复用 5353 端口（`SO_REUSEADDR`+`SO_REUSEPORT`）并与 avahi 共存。mDNS 结果稀疏，属网络内设备行为，不是权限问题。

---

### 2.3 UPnP IGD：发现 → 设备描述 → WAN 服务 → 枚举 → 增删测试映射 → 公网 IP — ✅ 可用

**命令**

```bash
# 探针（github.com/huin/goupnp 做 SSDP 发现与 SOAP；自带 -mode info/enum/cycle/limit/lease/verify）
/tmp/lantern-phase0/bin/upnp -mode info   -out /tmp/lantern-phase0/out/upnp-info-a.json
/tmp/lantern-phase0/bin/upnp -mode enum   -baseline /tmp/lantern-phase0/out/upnp-baseline.json
/tmp/lantern-phase0/bin/upnp -mode cycle  -baseline /tmp/lantern-phase0/out/upnp-baseline.json \
    -ip 192.168.1.59 -port 45678 -lease 120 -out /tmp/lantern-phase0/out/upnp-cycle.json
# 在 host 网络容器内复跑一遍完整增删周期（仅用 --cap-add NET_RAW）：
docker run --rm --network host --cap-add NET_RAW -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine \
  /b/upnp -mode cycle -ip 192.168.1.59 -port 45678 -lease 120
# 最终清理核对：
/tmp/lantern-phase0/bin/upnp -mode verify -baseline /tmp/lantern-phase0/out/upnp-baseline.json
```

**发现与设备描述**

- SSDP：`ST=InternetGatewayDevice:1` 收到 2 个响应：`192.168.1.1:49652`（光猫）与 `192.168.1.17:37443`（403，干扰项）；`InternetGatewayDevice:2` 无响应。
- 光猫设备描述（`http://192.168.1.1:49652/49652gatedesc.xml`）：`Huawei IGD`，manufacturer `Huawei`，modelDescription `Huawei EchoLife Series`，UDN `uuid:00000000-0000-4000-8000-000000000001`。
- 设备树/服务：
  - `InternetGatewayDevice:1`（`Layer3Forwarding:1`）
    - `WANDevice:1`（`WANCommonInterfaceConfig:1`）
      - `WANConnectionDevice:1`（**`urn:schemas-upnp-org:service:WANIPConnection:1`**）
- 无 `WANPPPConnection`，无 IGD:2。
- WANIPConnection:1 控制 URL：`http://192.168.1.1:49652/upnp/control/WANIPConn1`（端口 49652 每次发现要重新取，不能写死）。
- SCPD 动作列表（12 个）：`AddAnyPortMapping`、`AddPortMapping`、`DeletePortMapping`、`ForceTermination`、`GetConnectionTypeInfo`、`GetExternalIPAddress`、`GetGenericPortMappingEntry`、`GetNATRSIPStatus`、`GetSpecificPortMappingEntry`、`GetStatusInfo`、`RequestConnection`、`SetConnectionType`。
  - **没有** `GetPortMappingNumberOfEntries`（调用返回 `UPnPError 401 Invalid Action`）；`GetPortMappingEnabled` 同样 401。
- 状态与公网 IP：
  - `GetExternalIPAddress` → `203.0.113.10`
  - 外部核对：`https://ifconfig.me/ip` → `203.0.113.10`；`https://myip.ipip.net` → `当前 IP：203.0.113.10 来自于：中国 示例地区 示例运营商`（`api.ipify.org` 连接失败，未采用）。
  - `GetStatusInfo` → `Connected` / `ERROR_NONE` / uptime `3557151` 秒（约 41.2 天，说明光猫近期未重启）。
  - `GetConnectionTypeInfo` → `IP_Routed`。

**起始映射枚举（`upnp-baseline.json`，5 条）**

| # | 协议 | 外部端口 | 内部目标 | 描述 | 租约(s) |
|---|---|---|---|---|---|
| 0 | UDP | 54726 | 192.168.1.100:54726 | `ZeroTier/0000000000@54726` | 0 |
| 1 | UDP | 13525 | 192.168.1.117:41641 | `tailscale-portmap` | 7200 |
| 2 | UDP | 14940 | 192.168.1.18:41641 | `tailscale-portmap` | 7200 |
| 3 | UDP | 42359 | 192.168.1.108:41641 | `tailscale-portmap` | 7200 |
| 4 | UDP | 30399 | 192.168.1.59:41641 | `tailscale-portmap` | 7200 |

`index=5` → `UPnPError 713 SpecifiedArrayIndexInvalid`（枚举终止条件）。

**测试映射增删周期（宿主机执行，`upnp-cycle.json`；容器内复跑结果相同）**

| 步骤 | 结果 |
|---|---|
| 预查 `GetSpecificPortMappingEntry("", 45678, TCP)` | `UPnPError 714 NoSuchEntryInArray`（确认端口未被占用） |
| `AddPortMapping("", 45678, TCP, 45678, 192.168.1.59, enabled=1, "lantern-phase0-test", lease=120)` | ✅ 成功 |
| `GetSpecificPortMappingEntry` 确认 | ✅ 返回内部 `192.168.1.59:45678`、`enabled=1`、描述 `lantern-phase0-test`、`leaseDuration=120` |
| 枚举确认 | ✅ 6 条，新增条目位于 index=5 |
| 覆盖测试：同外部端口 45678/TCP 再 `AddPortMapping` 到内部 45679、`lease=0`、描述 `lantern-phase0-overwrite` | ✅ 成功且**直接覆盖**旧条目（不报 718 冲突）；回查为 45679/lease 0 |
| `DeletePortMapping("", 45678, TCP)` | ✅ 成功 |
| `GetSpecificPortMappingEntry` 复查 | `UPnPError 714`（已删除） |
| 枚举复查 | ✅ 回到 5 条，`restored_exact=true`（逐字段与 baseline 一致） |

**结论**：UPnP IGD 发现、设备描述、SOAP 控制、枚举、新增、覆盖、删除、公网 IP 读取全部可用；容器 host 网络 + `--cap-add NET_RAW`（甚至 `--cap-drop ALL --cap-add NET_RAW`）下可完整执行。发现阶段要过滤取描述 403 的 `192.168.1.17`，并始终以设备描述里实际出现的 `WANIPConnection` 服务为准。

---

### 2.4 映射条目上限 — ⚠️ 部分确认（推断 64 条，未触发淘汰行为）

**命令**

```bash
# 先批量加 40 条（45682..45721）确认可写；再批量加 60 条观察失败点（两轮独立端口段）
/tmp/lantern-phase0/bin/upnp -mode limit -baseline /tmp/lantern-phase0/out/upnp-baseline.json \
    -ip 192.168.1.59 -port 45680 -lease 120 -limit-max 40 -out /tmp/lantern-phase0/out/upnp-limit.json
/tmp/lantern-phase0/bin/upnp -mode limit -baseline /tmp/lantern-phase0/out/upnp-baseline.json \
    -ip 192.168.1.59 -port 45800 -lease 120 -limit-max 140 -out /tmp/lantern-phase0/out/upnp-limit2.json
/tmp/lantern-phase0/bin/upnp -mode limit -baseline /tmp/lantern-phase0/out/upnp-baseline.json \
    -ip 192.168.1.59 -port 46000 -lease 120 -limit-max 62 -out /tmp/lantern-phase0/out/upnp-limit3.json
```

**实测结果**

| 实验 | 已有 | 新增成功 | 枚举总数（期间） | 首个失败 | 失败返回 | 清理后 |
|---|---|---|---|---|---|---|
| limit（40 条上限） | 5 | 40 / 40（45682–45721） | 45 | 未触及 | — | 5，`restored_exact=true` |
| limit2（60 条） | 5 | 59 / 60（45802–45860） | **64** | 第 60 条（外部端口 45861） | `UPnPError 500 Internal Server Error` | 5，`restored_exact=true` |
| limit3（60 条复验） | 5 | 59 / 60（46002–46061 中 46002–46060） | **64** | 第 60 条（46061） | `UPnPError 500 Internal Server Error` | 5，`restored_exact=true` |

- 两轮独立实验都在**已有 5 条 + 新增 59 条 = 64 条**时开始拒绝，推断映射表总容量 **64 条**（当前剩余 59 条）。
- 表满时返回的是笼统的 **`500 Internal Server Error`**，不是标准 `718 ConflictInMappingEntry` 或 `728 NoPortMapsAvailable`，也没有“剩余容量”查询接口；Phase 1 只能按枚举条数（或记录的容量）自行判断。
- 所有新增条目都用 `GetSpecificPortMappingEntry` 逐条确认存在；清理时逐条 `DeletePortMapping`，清理错误 0，最终枚举与 baseline 逐字段一致。
- 清理期间短暂存在 59 条 `lantern-phase0-limit-*` 条目，全部已删。

**结论**：容量按 64 条规划（⚠️ 为实测计数推断，不是厂商文档）；表满后行为为拒绝新增并返回 500，**未观察到自动淘汰已有条目**（本次也未主动测试表满时是否淘汰旧条目，见 §6）。降级策略见 §5。

---

### 2.5 重启后是否保留 / 租约到期行为 — 重启 ⏸ 未测（待主人决定）；租约到期 ✅ 已验证自动清除

- **光猫重启后映射是否保留：未测**。原因：重启光猫会中断全家网络，任务明确要求不重启；`GetStatusInfo` 显示光猫 uptime 约 41 天，也没有近期重启的旁证。列为待主人决定项（§6）。
- **租约到期是否自动清除：已验证 ✅**
  - 命令：`/tmp/lantern-phase0/bin/upnp -mode lease -baseline ... -ip 192.168.1.59 -port 45690 -lease 60 -out /tmp/lantern-phase0/out/upnp-lease.json`
  - 结果：`AddPortMapping` 45690/TCP、`lease=60`、描述 `lantern-phase0-lease` 成功；`GetSpecificPortMappingEntry` 报告 `leaseDuration=60`；t=0/10/20/30/40/50 s 均存在，**t=60 s 时返回 `714 NoSuchEntryInArray`（已自动消失）**；枚举回到 5 条，`restored_exact=true`。
  - 说明：租约以秒为单位、按设备上报值原样保存（现有 Tailscale 为 7200 s，ZeroTier 为 0=永久）；到期删除由光猫执行，精度约秒级。Phase 1 若用短租约必须提前续租（保活间隔 < 租约/2）。

---

### 2.6 一轮轻量探活的资源占用与容器原始包能力 — ✅ 可用（需 `CAP_NET_RAW`）

**命令**

```bash
# 容器 host + NET_RAW：先 254 个 ARP 请求（间隔 5 ms，timeout 2s），再对 ARP 响应者各发 1 个 ICMP
docker run --rm --network host --cap-drop ALL --cap-add NET_RAW \
  -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine \
  sh -c '/usr/bin/time -v /b/probe -mode both -iface enp7s0 -subnet 192.168.1.0/24 -timeout 2s -arp-gap-ms 5 > /tmp/pf.json'

# 已知设备 ICMP 单包探活（12 个 IP）
docker run --rm --network host --cap-add NET_RAW -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine \
  /b/probe -mode icmp -ips 192.168.1.1,192.168.1.17,192.168.1.18,192.168.1.49,192.168.1.89,192.168.1.103,192.168.1.108,192.168.1.114,192.168.1.115,192.168.1.117,192.168.1.120,192.168.1.121 -timeout 2s

# 对照 1：宿主机普通用户（无 CAP_NET_RAW）
/tmp/lantern-phase0/bin/probe -mode both -iface enp7s0 -subnet 192.168.1.0/24 -timeout 2s
# 对照 2：容器 host + Docker 默认能力（默认能力集本身含 NET_RAW）
docker run --rm --network host -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine /b/probe -mode both -iface enp7s0 -subnet 192.168.1.0/24 -timeout 1s
# 对照 3：容器 host + --cap-drop ALL（无任何能力）
docker run --rm --network host --cap-drop ALL -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine /b/probe -mode both -iface enp7s0 -subnet 192.168.1.0/24 -timeout 1s
# 对照 4：unprivileged datagram ICMP（-privileged-icmp=false）
docker run --rm --network host --cap-drop ALL --cap-add NET_RAW -v /tmp/lantern-phase0/bin:/b:ro golang:1.25-alpine \
  /b/probe -mode icmp -ips 192.168.1.1,192.168.1.18 -timeout 1s -privileged-icmp=false
```

**实测结果**

| 场景 | 原始包能力 | 结果 | 耗时 | 内存 / CPU |
|---|---|---|---|---|
| 容器 host + `--cap-drop ALL --cap-add NET_RAW`，ARP+ICMP 一轮（pacing 5 ms，timeout 2 s） | ✅ AF_PACKET(ARP) + raw ICMP 均可用 | ARP 发 254 包，收到 6 个响应；对 6 个响应者 ICMP 回复 5/6（1 个不回 ICMP 等满超时） | `/usr/bin/time -v`：Elapsed **2.02 s**，User 0.03 s，System 0.04 s，CPU 3%（单核瞬时）；探针自报 total 2.0–4.0 s（是否有 ICMP 超时） | `/usr/bin/time -v` Max RSS **5652 KB**；Go `getrusage` Maxrss 11084 KB（按保守值 **< 12 MB**）；进程退出即释放 |
| 容器 host + `--cap-add NET_RAW`（默认能力叠加），ARP+ICMP，无 pacing | ✅ | ARP 254 包，收到 7 个响应；ICMP 7/7 回复，ICMP 段 169 ms，总 3.18 s | 3.2 s | RSS 11396 KB |
| 容器 host + `--cap-add NET_RAW`，pacing 5 ms，连续 3 轮 ARP | ✅ | 分别收到 6 / 7 / 7 个响应；先 ping 一次 `.114` 后再扫收到 8 个（说明响应受设备休眠/无线状态影响） | 每轮 3.0 s（timeout 3 s 等满） | 11.3–11.5 MB |
| 容器 host + NET_RAW，已知 12 设备 ICMP 单包 | ✅ | **10/12 回复**（`.103`、`.121` 无响应）；RTT 从 0.38 ms（本机 .59）到 533 ms（`.114`） | 2.03 s（等超时） | RSS 11472 KB；utime 66 ms，stime 27 ms |
| 宿主机 uid 1000（无 cap） | ❌ | ARP：`listen packet 00:fa:00:00:00:01: socket: operation not permitted`；ICMP：`listen ip4:icmp : socket: operation not permitted` | 4 ms（全部立即失败） | RSS 8148 KB |
| 容器 host，Docker 默认能力（`CapEff=a80425fb`，含 NET_RAW），ARP+ICMP，timeout 1 s | ✅ | ARP 254 包，收到 6 个响应；ICMP 5/6 回复（`.108` 不回，等满超时） | 2.03 s | RSS 11420 KB；utime 66 ms，stime 16 ms |
| 容器 host + `--cap-drop ALL`（无任何能力，`CapEff=0`） | ❌ | ARP：`listen packet 00:fa:00:00:00:01: socket: operation not permitted`；ICMP：`listen ip4:icmp : socket: operation not permitted`；0 响应 | 3 ms | RSS 11500 KB |
| unprivileged datagram ICMP（`-privileged-icmp=false`，`--cap-drop ALL --cap-add NET_RAW`） | ❌ | `socket: permission denied` | 立即失败 | — |

- Docker 默认能力集 `CapEff=00000000a80425fb` **包含** `NET_RAW`（docker 默认 14 项能力之一）；`--cap-drop ALL --cap-add NET_RAW` 时 `CapEff=0000000000002000`（仅此一位），同样能吃通 ARP/ICMP。**关键**：`--cap-drop ALL` 会去掉 NET_RAW，此时 ARP/ICMP 全部 `operation not permitted`；因此 Phase 1 的 `cap_add: [NET_RAW]` 必须显式保留，配合 `cap_drop: [ALL]` 时尤其不能漏。宿主机 `ping` 能用是因为 `/usr/bin/ping` 文件带 `cap_net_raw=ep`，不是进程有 cap；Go 探针和 `tcpdump` 这类普通二进制在宿主机非 root 下都不行。
- 注：容器内 `/usr/bin/time -v` 的 Max RSS 是父 `sh` 观测到的峰值（约 5.5 MB），Go 进程自报的 `ru_maxrss` 约 11 MB，两者均远低于 100 MB 目标。CPU 在探活轮次内为瞬时 3% 单核，轮间为 0。
- `/proc/sys/net/ipv4/ping_group_range` 为 `1 0`（等于没有允许任何 GID 使用 unprivileged ICMP datagram socket），且在非 root 容器里 `SetPrivileged(false)` 的 unprivileged ICMP 路径实测报 `socket: permission denied`（即使加了 `NET_RAW` 也一样，因为该路径走的是 ping socket 组权限）。因此 **Phase 1 统一走 raw ICMP（需要 `NET_RAW`）**，不要依赖 unprivileged datagram ICMP。
- `golang:1.25-alpine` 自带 BusyBox `ping`，在容器 host 默认能力下 `ping -c 1 192.168.1.1` 实测可通；宿主机 `/usr/bin/ping` 带文件 capability 也可通。Phase 1 不依赖 ping 子进程，仍以“能否创建 raw ICMP/ARP socket”作为能力判定。

**结论**：一轮 /24 ARP + 单包 ICMP 的成本是 **2–4 秒、CPU 0.03–0.07 秒、内存 < 12 MB**，满足轻量目标；前提是容器 `network_mode: host` + `cap_add: [NET_RAW]`。宿主机普通用户或 `--cap-drop ALL` 且未加回 NET_RAW 的容器无法发原始 ARP/ICMP，必须显式声明能力。

---

### 2.7 Docker 版本、运行容器与端口冲突 — ✅ 已确认

Docker 版本与容器列表见 §1。Phase 1 选端口相关实测（`ss -H -lntu "sport = :<port>"`）：

| 端口 | 状态 | 占用者 / 说明 |
|---|---|---|
| 80/tcp | **占用** | `traefik` 容器（0.0.0.0 + [::]） |
| 443/tcp | **占用** | `traefik` 容器（0.0.0.0 + [::]） |
| 2080/tcp | **占用** | `totoro-panel` 容器 |
| 5353/udp | **占用** | `avahi-daemon`（宿主机）；需 `SO_REUSEADDR`+`SO_REUSEPORT` 复用，不能独占 |
| 1900/udp | 空闲 | SSDP 标准端口；建议同样加 reuse 选项 |
| 22 / 111 / 2049 / 9001 / 11434 / 3999 / 3389 / 37777 等 | 占用 | sshd、rpcbind、NFS、node、ollama、next-server、bun 等 |
| 8080 / 8443 / 18080 / 28080 / 1880 / 8880 / 3000 / 9000 / 9090 / 51820 | **空闲** | 探测时无监听者（3000 仅为 feedwise 容器内端口，未发布到宿主） |

- host 网络下容器监听端口直接落在宿主机命名空间：实测在 `--network host` 容器内 `nc -l -p 18080`，宿主机 `ss` 立刻看到 `:::18080 LISTEN`。

**结论**：80/443 被 Traefik 占用，2080 被 totoro-panel 占用；Phase 1 的 LANtern Web/API 建议默认监听 **18080**（可配置，如 `LANTERN_HTTP_ADDR`；备选 8080/8443/28080）；host 网络下无需 Docker 端口映射，但启动时应检测端口占用并明确报错。5353 的复用在 §2.2 已验证。

---

## 3. 映射条目上限与持久化结论（汇总）

| 项目 | 结论 | 依据 |
|---|---|---|
| 映射表容量 | **推断 64 条**（5 现有 + 59 新增后第 60 个新增返回 500）；当前剩余 59 条 | 两轮独立实验均停在同一数量（§2.4） |
| 表满错误码 | `UPnPError 500 Internal Server Error`（非标准 718/728） | `upnp-limit2.json`、`upnp-limit3.json` |
| 条目计数 API | **不支持** `GetPortMappingNumberOfEntries`（401） | SCPD 动作列表 + `upnp-info-a.json` |
| 枚举终止 | `GetGenericPortMappingEntry(index)` 越界返回 `713 SpecifiedArrayIndexInvalid` | 基线 5 条时 index=5 → 713 |
| 重复外部端口 | `AddPortMapping` 同外部端口+协议**覆盖**已有条目，不报冲突 | `upnp-cycle.json` 中 45678/TCP 覆盖为 45679/lease 0 |
| 租约 | `lease=0` 永久；`lease=60/120/7200` 原样保存；**到期自动删除**（60 s 租约在 t=60 s 消失） | `upnp-lease.json` |
| 重启后保留 | **未测**（未重启光猫，待主人决定） | §6 |
| 测试映射清理 | 全部删除；最终 5 条基线与开始逐字段一致（`restored_exact=true`） | 最终 `-mode verify` |

**清理核对明细**

- 开始枚举（`upnp-baseline.json`）：5 条，见 §2.3 表格。
- 结束枚举（`upnp-final-verify.json`）：同样 5 条，字段完全一致，`leftover_test_entries` 为空。
- 期间临时条目：cycle 测试 45678/TCP（已删）、limit 测试 40 条 45682–45721（已删）、limit2 的 59 条 45802–45860（已删）、limit3 的 59 条 46002–46060（已删）、lease 测试 45690/TCP（到期自动清除）。无遗留。
- 现有 5 条用户/客户端映射（ZeroTier、Tailscale ×4）全程未被修改；limit 测试只使用 TCP 45xxx/46xxx 外部端口，与现有 UDP 映射无冲突。

---

## 4. 探活资源占用汇总

| 项目 | 数值 |
|---|---|
| 单轮 /24 ARP + ICMP（容器 host + `--cap-add NET_RAW`） | 254 个 ARP 请求 + 对响应者各 1 个 ICMP；耗时 2.0 s（全部 ICMP 有响应）至 4.0 s（有设备不回 ICMP 等满 2 s 超时） |
| CPU | 0.03–0.07 s/轮，瞬时约 3% 单核；轮间空闲 0 |
| 内存 | `/usr/bin/time -v` Max RSS ≈ 5.5 MB；Go `getrusage` Maxrss ≈ 11 MB（保守 < 12 MB） |
| ARP 响应数 | 5–8 台/轮（受设备休眠/无线状态影响）；邻居表缓存 10–12 台；**单轮 ARP 不能证明设备离线** |
| ICMP 响应 | 已知 12 个设备 10/12 回复；RTT 0.38 ms–533 ms |
| 依赖 | 纯 Go 静态二进制（2–6.5 MB），无 nmap / libpcap / cgo |
| 降级路径 | 无 `NET_RAW` 时只能读邻居表（被动）+ 多播 + UPnP；主动 ARP/ICMP 不可用，需在工作台记录能力告警 |

---

## 5. 对 Phase 1 的影响与建议（含降级方案）

**总体判断**：Phase 0 核心能力全部可用，**没有阻塞 Phase 1 的 ❌ 项**；唯一未验证的是“光猫重启后映射保留”，已确认容量约 64 条、租约到期自动清除。

1. **网络 / 容器**
   - 保持 `network_mode: host`（bridge 模式完全看不到 `enp7s0`）；显式 `cap_add: [NET_RAW]`（Docker 默认能力虽含 NET_RAW，但显式声明更稳，且 `cap_drop: ALL` + `cap_add: NET_RAW` 已实测可用）；不需要 `privileged`，不需要 `NET_ADMIN`。
   - 容器内以 root 运行，或为静态二进制设置 `cap_net_raw=ep`；启动时自检：能否打开 AF_PACKET/raw ICMP、能否读到宿主邻居表、能否 join 多播组，失败时进入并显示“降级模式”。
   - host 网络下按默认路由自动识别 LAN 接口（本机 `enp7s0`），过滤 `docker0/br-*/tailscale0/veth*`、`224.0.0.0/4` 多播与 `INCOMPLETE`/`FAILED` 邻居。
2. **端口**
   - 默认监听 **18080**（可配置；避开 80/443/2080），启动时 `net.Listen` 失败要报清楚；不要独占绑定 5353。
   - mDNS/SSDP 绑定用 `SO_REUSEADDR` + `SO_REUSEPORT`（已实测与 avahi 共存）；SSDP 接收需 join `239.255.255.250`，mDNS 接收需 join `224.0.0.251`，都指定 `enp7s0`；发送 M-SEARCH 可复用同一 socket 发往 `239.255.255.250:1900`。
3. **设备发现与在线感知**
   - 被动优先：邻居表（host netlink 或 `/proc/net/arp`）+ SSDP/mDNS 多播；首轮/手动触发做一次 /24 ARP（254 包，约 2 s，成本可接受）。
   - **不要把单轮 ARP 无响应当作离线**：本轮实测 ARP 仅收到 5–8/10 台，有休眠/限速/随机 MAC。持续在线感知应采用“邻居表状态 + 低频单包 ICMP”（仅对已知离线/可疑设备）并在需要时重试；ICMP 对部分设备也可能不回，可把 TCP 端口探测作为兜底（本轮未测，列为 Phase 1 可选验证）。
   - 设备身份：存在同一 MAC 对应多个 IP（`.49`/`.114`）、MAC 随机化（本地管理位）、IP 变化/休眠；台账以 MAC 为主键并记录 IP 历史，允许多 IP 绑定同一 MAC；支持人工改名/备注。
   - 主机名/服务识别：本轮 mDNS 产出很稀疏（20–35 s 仅看到 3–5 个源 IP、2 条 PTR 服务，无 SRV/TXT）；需按 PTR 结果继续查 SRV/TXT/A，或依赖 SSDP/手工台账；不要假设 mDNS 能覆盖全部设备。
   - SSDP 还发现 `192.168.1.17` 这台华为设备（403 设备描述）；把它当普通服务发现对象记录即可，不能当 IGD。
4. **UPnP IGD**
   - 发现时校验设备描述 HTTP 200 且包含 `WANIPConnection:1`（本机无 WANPPP、无 IGD:2）；跳过 `192.168.1.17` 这类 403 的干扰响应者；`LOCATION` 与控制端口每次发现都会变（当前为 `192.168.1.1:49652`），不能缓存写死；SOAP 失败时重新发现。
   - 解析 SCPD 判断可用动作，**不要依赖 `GetPortMappingNumberOfEntries`**；枚举用 `GetGenericPortMappingEntry(0..)` 直到 `713`，并设安全上限（如 128，防止异常设备死循环）。
   - **写操作保护**：增前先 `GetSpecificPortMappingEntry` 查重（返回 `714` 表示不存在）；同外部端口会静默覆盖，必须拒绝或让用户明确确认覆盖；只删除自己创建（描述前缀/本地台账）的条目。
   - **容量**：容量 64 条、当前剩余约 59 条；表满返回 `500`（非标准码），无剩余容量 API。降级：表满或写失败时只读展示 + 对现有自有映射保活，UI 提示“映射表已满”，**不自动淘汰**；`AddPortMapping` 失败后回读枚举确认实际状态。
   - **租约/保活**：可用短租约 + 后台周期续租/刷新（实测 60 s 租约到期即删）；也可以对自有映射使用 `lease=0` 永久；注意现有 Tailscale 用 7200 s 租约并由客户端保活，ZeroTier 用 0。租约到期自动清除已确认；重启持久化待验证，Phase 1 应设计“启动时对账 + 自有映射缺失时重建”。
   - 公网 IP：`GetExternalIPAddress` 可用，与外部 HTTP 查询一致；优先用 UPnP（不依赖外网），外部 HTTP 作为兜底；DDNS 本轮未测。
5. **降级方案**
   - 无 `NET_RAW`：ARP/ICMP 不可用 → 只保留邻居表 + 多播 + UPnP，UI 显示能力告警。
   - UPnP 表满/写失败：只读映射列表 + 自有映射保活（不新增）。
   - mDNS 稀疏：SSDP + ARP + 手工台账补足；服务识别列为 Phase 2 可选增强。
   - 重启后映射丢失（若主人安排验证确认丢失）：启动时自动重建自有映射并告警；未知用户映射不自动重建。
6. **安全 / 隐私**
   - 本轮探测未使用光猫后台凭据，未做任何后台登录；文档中的公网 IP 为 RFC 5737 示例地址，仓库可公开。

---

## 6. 未验证 / 待决定项

| 项目 | 状态/原因 | 建议 |
|---|---|---|
| **光猫重启后 UPnP 映射是否保留、LOCATION 端口是否变化** | **未测**（按要求不重启光猫，避免中断全家网络） | **待主人决定**是否安排一次维护窗口；若测，提前保存基线并在重启后枚举对比 |
| 表满后新增是否会淘汰已有映射 | **未测**（有意不试，避免影响现有映射） | 保持“不淘汰”假设；如需要可在维护窗口用测试映射验证 |
| mDNS 完整解析（SRV/TXT/A/主机名） | 仅做了 PTR 枚举查询，未按实例名继续追问 | Phase 1 按实例名补查，评估服务发现覆盖率 |
| `AddAnyPortMapping` | SCPD 中存在但未调用 | Phase 1 可作为自动选端口/避冲突的可选路径（先小范围验证） |
| 外网入站可达性（映射是否真正可从公网访问） | 未测（只验证了控制面与本地映射增删） | 如需可后续用外部网络做端口连通性验证；本轮未开放长期映射 |
| 公网 IP 变化监控 / DDNS 更新 | 未测（仅确认当前 IP 一致） | Phase 1 单独验证；现有 `cloudflare-ddns` 容器可参考 |
| IPv6 完整观测 | 仅确认邻居表可见 IPv6 条目，未做地址/暴露面分析 | Phase 2 处理 |
| 非 root 用户 + 文件 capability 在容器内的原始套接字行为 | 未测（容器内用 root） | 若镜像改为非 root，需补测或保持 root+NET_RAW |
| 设备在线判定的 TCP 兜底探测 | 未测 | Phase 1 实测补充（针对不回 ICMP 的设备） |
| 2026-12-25 00:04–00:57 期间动态变化的设备数 | 单次快照 | 持续运行后回看历史 |
