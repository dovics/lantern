# LANtern — 服务目录检测增强实现说明

> 2026-12-28 · 分支 `lantern-dev/svc-catalog-backend`（基于 main `ba740f1`）· 仅 Go 后端、迁移、docs、测试；**不改 `web/`**（前端按本文 §7「前端精确契约」同步对接）。
>
> 背景（主人反馈 item 40）：「服务目录检测不全」。本次四个方向全部实现：扩大指纹端口与类型、按需重扫（quick / full 全端口仅手动 / tailnet 小清单仅手动）、mDNS 抓 SRV 端口与服务实例并细分 Apple/文件共享等服务、自定义端口（设置项 + 环境变量 + 请求覆盖）。

## 1. 代码结构

- `internal/scanner/fingerprint.go`：`DefaultFingerprintPorts` 扩充；`defaultHTTPProbePorts`（明文 HTTP 候选）；新增 `Fingerprinter.FingerprintWithPorts`、`Fingerprinter.ProbeHTTPHints`；`Fingerprint` 每主机并发上限 256。
- `internal/scanner/ports.go`（新）：`ParsePortSpec`（逗号/区间、1-65535、上限 1024、非法项忽略并返回中文 warning）、`MergePortLists` / `MergePortListsOrdered`、`FullPortScan`（1-65535 TCP connect，并发 512，单端口 400ms，进度节流回调）、`ProbeTCPPorts`、`MaxPortSpecEntries`、`FullScanPorts`。
- `internal/scanner/mdns.go`：`MDNSServiceInstance{service, port, name}`；`MDNSSighting.MDNSServices`；`MDNS.hostInstances` 缓存按 SRV target 记录实例；PTR/TXT/A/查询/单播/收集器全链路合并；`MergeMDNSServices` 去重上限 32。
- `internal/scanner/scanner.go`：`Device.PortsScannedAt`（`ports_scanned_at`，omitempty）、`Device.MDNSServices`（`mdns_services`，omitempty）、`Observation.MDNSServices`。
- `internal/metrics/catalog.go`：新增 `KindVNC`/`KindSMB`/`KindCamera`/`KindOllama`/`KindApple` 及规则；消费 `MDNSServices`；扩充 `webPorts`/`covered`。
- `internal/store/migrations/0013_service_scan.sql`：`devices.ports_scanned_at`、`devices.mdns_services`。
- `internal/store/devices.go`：新列读写；`DeviceIdentity` 新增 `ResetHTTP`/`PortsScannedAt`/`MDNSServices`；新增 `Store.UpdateDeviceScanResult`（可写任意行含本机行，不动身份字段）。
- `internal/monitor/enrich.go`：扫描前读取动态端口；记录 `ports_scanned_at`；`ResetHTTP` 清理陈旧 HTTP 指纹。
- `internal/monitor/service.go`：mDNS 实例全链路透传（监听 / QueryWithReverse / UnicastQuery / pendingHint / ingest）；`Options.FingerprintPorts`、`Options.TailnetProbePorts`。
- `internal/monitor/rescan.go`（新）：`StartRescan`、`RescanRequest/Response`、`effectiveFingerprintPorts` / `effectiveTailnetPorts`、`DefaultTailnetProbePorts`、`MaxTailnetProbePorts`、`ErrRescan*`、SSE `service_scan` 事件与落库。
- `internal/notify/notify.go`：`EventServiceScan = "service_scan"`。
- `internal/api/services_rescan.go`（新）+ `server.go`：`POST /api/services/rescan`。
- `internal/config/config.go` + `cmd/lantern/main.go`：`LANTERN_FINGERPRINT_PORTS` 传入 monitor `Options.FingerprintPorts`。

## 2. 数据模型与迁移 `0013_service_scan.sql`

追加式迁移（0001–0012 不变），重开幂等；v12 数据库原地升级，既有行得到默认值。

```sql
ALTER TABLE devices ADD COLUMN ports_scanned_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN mdns_services TEXT NOT NULL DEFAULT '[]';
```

- `ports_scanned_at`：最近一次端口指纹（启动/手动发现扫描的 quick 指纹，或 `POST /api/services/rescan`）完成时间的 unix 秒；0 = 从未扫描。
- `mdns_services`：mDNS SRV 服务实例 JSON 数组，形如 `[{"service":"ssh","port":22,"namnet 行 `100.64.0.101` `[22,80,443,3389,11434,18080]`、`workstation 100.64.0.106` `[22]`，其余在线节点 `[]`，均有 `ports_scanned_at`；离线节点保持未扫。
- **迁移兼容性**：`docker cp` 18080 `/data/lantern.db`（schema v12，24 台设备）只读快照，在 18083 用新二进制启动自动升级到 v13（24 台设备数据完整、新列默认 0/`[]`）；`GET /api/services` 20 项含 `apple` 7 项、`airplay` 2、`iot` 1、`web` 4、`ssh` 2、`router` 2、`rdp` 1、`other` 1（`myipad`/`demacbook-air` 等的 companion-link/asquic 从 iot 拆为 apple）；quick 重扫 tailnet 设备 13 成功写入。
- **测试**：`go vet ./...` 无问题；`go test ./...` 全通过（含新增 scanner/store/monitor/api/config 单测）。

## 3. 检测来源与触发时机

| 来源 | 触发 | 说明 |
|---|---|---|
| 启动扫描 / 手动「刷新扫描」的 quick 指纹 | 启动一次、`POST /api/scan` | 对 LAN 设备用动态端口列表做 TCP connect + HTTP 头探测，写 `open_ports`/`http_title`/`http_server`/`http_port`/`ports_scanned_at`；`ResetHTTP` 清理陈旧 HTTP 指纹 |
| `POST /api/services/rescan` quick | **仅手动** | 全部/单台 LAN 设备（默认 `scope:"lan"`）用动态端口列表；`scope:"tailnet"`/`"all"` 或 tailnet `device_id` 对**在线** tailnet 节点探测小清单 |
| `POST /api/services/rescan` full | **仅手动**，需 `device_id` 且为 LAN 设备 | 1–65535 TCP connect 全端口扫描；并发 512、单端口 400ms、最长 10 分钟；不允许 `ports` |
| mDNS SRV 实例 | mDNS 监听/查询即时 + 扫描 | `mdns_services`（`[{service, port?, name?}]`，上限 32）；catalog 消费并映射到 ssh/smb/web/rtsp/printer/vnc/apple/iot 等，合并端口 |
| 设备特征 | 实时派生 | `model`/`hostname`/`vendor`/`type`/HTTP 指纹 |

- 指纹端口列表（quick）：`DefaultFingerprintPorts`（60 个：22, 80, 88, 139, 443, 445, 515, 548, 554, 631, 1883, 2869, 3000, 3001, 3389, 3689, 4533, 5000, 5001, 5002, 5353, 5900, 5901, 5985, 62078, 7000, 7001, 8006, 8008, 8009, 8080, 8081, 8088, 8090, 8096, 8123, 8443, 8554, 8880, 8883, 8888, 9000, 9001, 9042, 9090, 9091, 9100, 9222, 9443, 10000, 11434, 18080, 27017, 30000, 32400, 49152–49160）∪ 环境变量 `LANTERN_FINGERPRINT_PORTS` ∪ 设置 `fingerprint_ports`（逗号/区间，1–65535，最多 1024 项）∪ 请求 `ports`（仅 quick）。
- 明文 HTTP 头探测端口：80, 631, 2869, 3000, 3001, 5000, 5002, 8006, 8008, 8080, 8081, 8088, 8090, 8096, 8123, 8880, 8888, 9000, 9001, 9090, 9091, 10000, 11434, 18080, 27017, 30000（不探测 TLS 端口，不做自签 HTTPS）。
- tailnet 小清单：`[22, 80, 443, 3000, 3389, 5000, 5900, 8000, 8080, 8123, 8443, 8888, 9090, 11434, 18080]`，可追加设置/环境/请求端口但上限 64；只针对在线节点，仅手动触发。
- 新增 kind：`vnc`（5900/5901/rfb）、`smb`（445/139 或 smb/cifs/afp/timemachine/nfs 或 `_smb._tcp`）、`camera`（554/8554 或 rtsp/onvif）、`ollama`（11434 或标题/Server 含 ollama）、`apple`（companion-link/asquic/apple-mobile-device/rdlink/sleep-proxy 等 Apple mDNS 服务；不再归入 `iot`）。

## 4. `POST /api/services/rescan`（精确契约）

请求 JSON（所有字段可选）：
```json
{"device_id": 4, "scope": "lan"|"tailnet"|"all", "mode": "quick"|"full", "ports": "3000,8080,9000-9010"}
```
- `device_id` 省略：对 `scope` 内全部设备（`scope` 默认 `"lan"`；`"all"` = 全部 LAN 设备 + 在线 tailnet 节点；`"tailnet"` = 在线 tailnet 节点）。
- `device_id` 指定：必须是已知设备（404 `{"error":"device not found"}`）；`mode:"full"` 必须指定且为 LAN 设备；本机 LAN 行也可被扫描。
- `mode:"full"` 时不允许 `ports`（400 `{"error":"全端口扫描不支持自定义 ports"}`）。
- 响应 `202 Accepted`：
```json
{"scan_id": 1, "running": true, "device_ids": [4, 5], "mode": "quick", "total_ports": 120, "scope": "lan"}
```
- 错误（`{"error":"中文说明"}`）：400 无效 scope/mode/device_id/full 非单台 LAN 设备、无目标设备 `{"error":"没有可扫描的设备"}`；404 `{"error":"device not found"}`；409 `{"error":"服务扫描正在进行中"}`（同一时间只允许一个 rescan）；503 `{"error":"scanner not running"}`。
- 进度与结果：SSE 事件 `service_scan`（`notify.EventServiceScan`）：
```json
{"scan_id":1,"running":true,"device_id":4,"phase":"port_scan"|"enrich"|"done","done_ports":40,"total_ports":120,"open_ports":[22,80],"started_at":1798500000,"finished_at":1798500010,"error":"","results":[{"device_id":4,"ip":"192.168.1.18","open_ports":[22,80,3389],"ports_scanned_at":1798500010,"error":""}]}
```
其中 `results` 只在最终事件出现；进行中事件带 `device_id/phase/done_ports/total_ports/open_ports`。每个设备扫描完成后还广播 `device` 事件（完整 Device，`reason:"ports"`）；前端监听 `device` reason `"ports"` 时刷新 `/api/services`。
- `Device` 新增字段：`ports_scanned_at?: number`（unix 秒，0/缺省 = 从未扫描）、`mdns_services?: [{service: string, port?: number, name?: string}]`。
- 设置：`GET/PUT /api/settings/fingerprint_ports`（value 为逗号/区间字符串，空串清除）；环境变量 `LANTERN_FINGERPRINT_PORTS` 作为默认追加。
- 导出 CSV 追加 `ports_scanned_at,mdns_services`（JSON 列）；JSON 导出自动带字段。
