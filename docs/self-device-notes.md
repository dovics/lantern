# LANtern — 「本机」节点（x99 自身）实现说明

> 2026-12-28 · main `783ac03`+`c5a8926`+`3115c20`（后端 `self-node-backend`，前端 `self-node-frontend`）· 主人决定把运行 LANtern 的主机作为「本机」节点加入设备列表与拓扑：LAN 192.168.1.59 + Tailscale 100.64.0.101，双网一张卡片，不可 WOL/不可删除。

## 实现
- 迁移 `0012_self_device.sql`：`devices` 增加 `is_self INTEGER NOT NULL DEFAULT 0`，部分唯一索引保证每种网络至多一条本机行（v11→v12 平滑升级）。
- monitor `internal/monitor/self.go`：每 30s 及启动时同步 LAN 本机行（`network="lan"`, `mac=接口 MAC`, `ip=接口 IP`, `hostname=os.Hostname()`（lantern-host）, `name="本机"`, `vendor="LANtern 本机"`, `type="computer"`, `type_reason="LANtern 运行所在主机"`, `services=[]`, `online=true`），不依赖 Tailscale 是否可用；Tailscale 连接时同步 Self 行（`network="tailnet"`, `tailnet_id=Self.ID`, `ip=100.64.0.101`, `hostname=Self.HostName`, `tailnet_dns_name`, `os="linux"`, `services=["tailscale"]`, `online=true`），Tailscale 不可用/未连接时保留该行并置离线。首次创建不触发 new_device 告警，不计入 `tailscale.peer_count`。
- links `internal/links`：本机 LAN 行与本机 tailnet 行强制配对 `source="self"`, `confidence="strong"`, `reason="LANtern 本机（同一主机）"`（最高优先级，忽略手动/禁止），不参与其他匹配。
- merges：本机行不参与随机 MAC 合并。
- 排序：`GET /api/devices` 按 `is_self DESC, is_gateway DESC, network ASC, ip ASC, id ASC`，本机在最前。
- API 限制：`DELETE /api/devices/{id}` 本机 → 400 `{"error":"本机设备不可删除"}`；`POST /api/devices/{id}/wol` 本机 → 400 `{"error":"本机设备不支持 Wake-on-LAN"}`；`POST /api/device-links` 涉及本机 → 400 `{"error":"本机设备不支持手动修改关联"}`；`POST /api/device-merges` 涉及本机 → 400 `{"error":"本机设备不支持合并操作"}`。
- Device JSON 新增 `is_self?: true`（omitempty）；CSV 导出末尾追加 `is_self` 列；SSE 复用 `device` 事件（本机行创建/IP 变更/在线变化）。
- 前端：「本机」徽标（设备列表行、拓扑卡片、详情抽屉）；本机两行按 `link` 合并为一张双网卡片（LAN 192.168.1.59 + Tailscale 100.64.0.101），组合拓扑同时连网关与 Tailscale hub；设备列表本机组固定首位；WOL/删除/解除关联/合并菜单对本机禁用或隐藏；`link.source="self"` 显示为同一主机（本机）；旧后端无 `is_self` 优雅降级。
- 顺带修复 `internal/scanner/netutil.go`：`LANTERN_SUBNET` 覆盖时接口 IP 仍取真实接口地址（此前误显示网络地址 192.168.1.0）。
