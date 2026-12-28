package api

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// handleListDevices returns all devices (LAN and tailnet). The optional
// ?network=lan|tailnet filter narrows the result; devices always carry a
// "network" field ("lan" or "tailnet").
func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	devices, err := s.store.ListDevices(r.Context())
	if err != nil {
		s.log.Error("list devices", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list devices")
		return
	}
	if filter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("network"))); filter != "" {
		filtered := make([]scanner.Device, 0, len(devices))
		for _, d := range devices {
			if d.Network == filter {
				filtered = append(filtered, d)
			}
		}
		devices = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"devices": devices,
		"count":   len(devices),
	})
}

func (s *Server) handleGetDevice(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return
	}
	d, err := s.store.GetDevice(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "device not found")
			return
		}
		s.log.Error("get device", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load device")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// createDeviceReq is the body for POST /api/devices (used by tests/seeding).
type createDeviceReq struct {
	MAC      string   `json:"mac"`
	IP       string   `json:"ip"`
	Hostname string   `json:"hostname"`
	Name     string   `json:"name"`
	Note     string   `json:"note"`
	Vendor   string   `json:"vendor"`
	Type     string   `json:"type"`
	Online   bool     `json:"online"`
	Gateway  bool     `json:"is_gateway"`
	Services []string `json:"services"`
}

func (s *Server) handleCreateDevice(w http.ResponseWriter, r *http.Request) {
	var req createDeviceReq
	if !decodeJSON(w, r, &req) {
		return
	}
	mac, err := scanner.NormalizeMAC(req.MAC)
	if err != nil || mac == "" {
		writeError(w, http.StatusBadRequest, "mac is required")
		return
	}
	if req.Vendor == "" {
		req.Vendor = scanner.LookupVendor(mac)
	}
	d, err := s.store.UpsertDevice(r.Context(), scanner.Device{
		MAC: mac, IP: req.IP, Hostname: req.Hostname, Name: req.Name, Note: req.Note,
		Vendor: req.Vendor, Type: scanner.DeviceType(req.Type), Online: req.Online,
		IsGateway: req.Gateway, Services: req.Services,
	})
	if err != nil {
		s.log.Error("create device", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to save device")
		return
	}
	s.center.Broadcast(notify.Event{Type: notify.EventDevice, Payload: map[string]any{
		"id": d.ID, "online": d.Online, "device": d, "reason": "create",
	}})
	if s.monitor != nil {
		// A manually created LAN device may match an existing tailnet node or
		// duplicate an existing device group.
		if err := s.monitor.RecomputeLinks(r.Context()); err != nil {
			s.log.Warn("recompute links after device create failed", "err", err)
		}
		if err := s.monitor.RecomputeMerges(r.Context()); err != nil {
			s.log.Warn("recompute merges after device create failed", "err", err)
		}
	}
	if reloaded, gerr := s.store.GetDevice(r.Context(), d.ID); gerr == nil {
		d = reloaded
	}
	writeJSON(w, http.StatusCreated, d)
}

// updateDeviceReq carries a partial PATCH body. Pointer fields let callers
// update only the fields they send: {"name":"x"} will not clear the note.
type updateDeviceReq struct {
	Name *string `json:"name"`
	Note *string `json:"note"`
	Type *string `json:"type"`
}

func (s *Server) handleUpdateDevice(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return
	}
	var req updateDeviceReq
	if !decodeJSON(w, r, &req) {
		return
	}
	patch := store.DeviceMetaPatch{Name: req.Name, Note: req.Note}
	if req.Type != nil {
		t := scanner.DeviceType(strings.ToLower(strings.TrimSpace(*req.Type)))
		if !scanner.ValidDeviceType(t) {
			writeError(w, http.StatusBadRequest, "invalid device type")
			return
		}
		patch.Type = &t
	}
	if err := s.store.PatchDeviceMeta(r.Context(), id, patch); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "device not found")
			return
		}
		s.log.Error("update device", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to update device")
		return
	}
	d, err := s.store.GetDevice(r.Context(), id)
	if err != nil {
		s.log.Error("reload device after update", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load device")
		return
	}
	s.center.Broadcast(notify.Event{Type: notify.EventDevice, Payload: map[string]any{
		"id": d.ID, "online": d.Online, "device": d, "reason": "update",
	}})
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return
	}
	var network, key string
	if d, gerr := s.store.GetDevice(r.Context(), id); gerr == nil {
		if d.IsSelf {
			writeError(w, http.StatusBadRequest, "本机设备不可删除")
			return
		}
		network = d.Network
		if d.IsTailnet() {
			key = d.TailnetID
		} else {
			key = d.MAC
		}
	}
	if err := s.store.DeleteDevice(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "device not found")
			return
		}
		s.log.Error("delete device", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to delete device")
		return
	}
	if s.monitor != nil && key != "" {
		s.monitor.ForgetDeviceKey(network, key)
	}
	s.center.Broadcast(notify.Event{Type: notify.EventDevice, Payload: map[string]any{"deleted_id": id}})
	w.WriteHeader(http.StatusNoContent)
}

// handleWakeOnLAN sends a real Wake-on-LAN magic packet for the device MAC.
func (s *Server) handleWakeOnLAN(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return
	}
	d, err := s.store.GetDevice(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "device not found")
			return
		}
		s.log.Error("wol: load device", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load device")
		return
	}
	// The LANtern host itself cannot be woken.
	if d.IsSelf {
		writeError(w, http.StatusBadRequest, "本机设备不支持 Wake-on-LAN")
		return
	}
	// Wake-on-LAN is a LAN broadcast primitive: tailnet devices have no LAN
	// MAC and cannot be woken over the tailnet.
	if d.IsTailnet() {
		writeError(w, http.StatusBadRequest, "Wake-on-LAN 不支持 Tailscale / tailnet 设备（仅支持局域网设备）")
		return
	}
	s.sendWOL(w, r, d.MAC, d.DisplayName(), &d.ID)
}

type wolMACReq struct {
	MAC string `json:"mac"`
}

// handleWakeOnLANMAC sends a magic packet to an arbitrary MAC (POST /api/wol).
func (s *Server) handleWakeOnLANMAC(w http.ResponseWriter, r *http.Request) {
	var req wolMACReq
	if !decodeJSON(w, r, &req) {
		return
	}
	s.sendWOL(w, r, req.MAC, "", nil)
}

func (s *Server) sendWOL(w http.ResponseWriter, r *http.Request, mac, label string, deviceID *int64) {
	mac, err := scanner.NormalizeMAC(mac)
	if err != nil || mac == "" {
		writeError(w, http.StatusBadRequest, "invalid mac")
		return
	}
	if IsBroadcastOrMulticast(mac) {
		writeError(w, http.StatusBadRequest, "mac must be a unicast address")
		return
	}
	if s.monitor == nil {
		writeError(w, http.StatusServiceUnavailable, "wake-on-lan unavailable: monitor not running")
		return
	}
	sent, err := s.monitor.WOLSender().Wake(r.Context(), mac)
	if err != nil {
		s.log.Warn("wol send failed", "mac", mac, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok": false, "error": "failed to send magic packet: " + err.Error(), "mac": mac,
		})
		return
	}
	if label == "" {
		label = mac
	}
	_, _ = s.center.Notify(r.Context(), "system", "Wake-on-LAN 已发送",
		"已向 "+label+" ("+mac+") 发送魔术包 → "+strings.Join(sent, ", "), deviceID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "mac": mac, "broadcast": sent, "targets": sent,
	})
}

// IsBroadcastOrMulticast reports whether mac is broadcast or multicast.
func IsBroadcastOrMulticast(mac string) bool {
	return scanner.IsBroadcastMAC(mac) || scanner.IsMulticastMAC(mac)
}

// handleDeviceEvents paginates a device's history. Query: limit (1..500,
// default 100), before (event id cursor, returns events with id < before),
// offset (rows to skip). The response adds count (this page) and total.
func (s *Server) handleDeviceEvents(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return
	}
	if _, err := s.store.GetDevice(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "device not found")
			return
		}
		s.log.Error("list device events: device lookup", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load device")
		return
	}
	limit := 100
	if q := r.URL.Query().Get("limit"); q != "" {
		if v, err := strconv.Atoi(q); err == nil && v > 0 {
			limit = v
		}
	}
	if limit > 500 {
		limit = 500
	}
	var before, offset int64
	if q := r.URL.Query().Get("before"); q != "" {
		if v, err := strconv.ParseInt(q, 10, 64); err == nil && v > 0 {
			before = v
		}
	}
	if q := r.URL.Query().Get("offset"); q != "" {
		if v, err := strconv.ParseInt(q, 10, 64); err == nil && v > 0 {
			offset = v
		}
	}
	events, err := s.store.ListDeviceEventsPage(r.Context(), id, limit, before, offset)
	if err != nil {
		s.log.Error("list device events", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list device events")
		return
	}
	total, err := s.store.CountDeviceEvents(r.Context(), id)
	if err != nil {
		s.log.Warn("count device events", "err", err)
	}
	resp := map[string]any{"events": events, "count": len(events), "total": total}
	if len(events) > 0 {
		// next_before is the cursor to pass as ?before= for the next older page.
		resp["next_before"] = events[len(events)-1].ID
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleDeviceIPs returns the IP history for a device.
func (s *Server) handleDeviceIPs(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return
	}
	if _, err := s.store.GetDevice(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "device not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load device")
		return
	}
	ips, err := s.store.ListDeviceIPs(r.Context(), id)
	if err != nil {
		s.log.Error("list device ips", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list ip history")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ips": ips, "count": len(ips)})
}

// exportDevice is the JSON export row (device fields plus its IP history).
type exportDevice struct {
	scanner.Device
	IPs []store.IPHistoryEntry `json:"ip_history,omitempty"`
}

// handleExportDevices exports all devices as CSV (?format=csv, default) or
// JSON (?format=json). CSV columns: mac,ip,hostname,name,note,vendor,type,
// online,is_gateway,services,first_seen,last_seen,online_since,disconnects,
// uptime_seconds,current_uptime_seconds,type_source,type_reason,model,open_ports,
// network,tailnet_id,tailnet_dns_name,os,exit_node,tags,cur_addr,
// linked_device_id,link_source,link_confidence,link_reason,merged_into,
// merged_device_ids,merge_sources,group_online,merge_blocked,is_self.
// is_self is true for the LANtern host's own rows ("本机").
// JSON export embeds scanner.Device, so cur_addr/link/link_blocked and the
// merge view fields (merged_into/merged_devices/merge_blocked/group_online)
// are included.
func (s *Server) handleExportDevices(w http.ResponseWriter, r *http.Request) {
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "csv"
	}
	devices, err := s.store.ListDevices(r.Context())
	if err != nil {
		s.log.Error("export devices", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list devices")
		return
	}
	switch format {
	case "json":
		rows := make([]exportDevice, 0, len(devices))
		for _, d := range devices {
			ed := exportDevice{Device: d}
			if ips, ierr := s.store.ListDeviceIPs(r.Context(), d.ID); ierr == nil {
				ed.IPs = ips
			}
			rows = append(rows, ed)
		}
		w.Header().Set("Content-Disposition", `attachment; filename="lantern-devices.json"`)
		writeJSON(w, http.StatusOK, map[string]any{
			"exported_at": nowRFC3339(),
			"count":       len(rows),
			"devices":     rows,
		})
	case "csv":
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="lantern-devices.csv"`)
		w.Header().Set("Cache-Control", "no-store")
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{
			"mac", "ip", "hostname", "name", "note", "vendor", "type", "online", "is_gateway",
			"services", "first_seen", "last_seen", "online_since", "disconnects",
			"uptime_seconds", "current_uptime_seconds", "type_source",
			"type_reason", "model", "open_ports",
			"network", "tailnet_id", "tailnet_dns_name", "os", "exit_node", "tags",
			"cur_addr", "linked_device_id", "link_source", "link_confidence", "link_reason",
			"merged_into", "merged_device_ids", "merge_sources", "group_online", "merge_blocked",
			"is_self",
		})
		for _, d := range devices {
			svcs, _ := json.Marshal(d.Services)
			ports, _ := json.Marshal(d.OpenPorts)
			if len(d.OpenPorts) == 0 {
				ports = []byte("[]")
			}
			tags, _ := json.Marshal(nonNilStrings(d.Tags))
			linkedID, linkSource, linkConfidence, linkReason := "", "", "", ""
			if d.Link != nil {
				linkedID = strconv.FormatInt(d.Link.LinkedDeviceID, 10)
				linkSource, linkConfidence, linkReason = d.Link.Source, d.Link.Confidence, d.Link.Reason
			}
			mergedInto, mergedIDs, mergeSources := "", "", ""
			if d.MergedInto != 0 {
				mergedInto = strconv.FormatInt(d.MergedInto, 10)
			}
			if len(d.MergedDevices) > 0 {
				ids := make([]string, 0, len(d.MergedDevices))
				sources := make([]string, 0, len(d.MergedDevices))
				for _, m := range d.MergedDevices {
					ids = append(ids, strconv.FormatInt(m.ID, 10))
					sources = append(sources, strconv.FormatInt(m.ID, 10)+":"+m.MergeSource)
				}
				mergedIDs = strings.Join(ids, ";")
				mergeSources = strings.Join(sources, ";")
			}
			_ = cw.Write([]string{
				d.MAC, d.IP, d.Hostname, d.Name, d.Note, d.Vendor, string(d.Type),
				strconv.FormatBool(d.Online), strconv.FormatBool(d.IsGateway),
				string(svcs), strconv.FormatInt(d.FirstSeen, 10), strconv.FormatInt(d.LastSeen, 10),
				strconv.FormatInt(d.OnlineSince, 10), strconv.Itoa(d.Disconnects),
				strconv.FormatInt(d.UptimeSeconds, 10), strconv.FormatInt(d.CurrentUptimeSeconds, 10),
				d.TypeSource, d.TypeReason, d.Model, string(ports),
				d.Network, d.TailnetID, d.TailnetDNSName, d.OS,
				strconv.FormatBool(d.ExitNode), string(tags),
				d.CurAddr, linkedID, linkSource, linkConfidence, linkReason,
				mergedInto, mergedIDs, mergeSources,
				strconv.FormatBool(d.GroupOnline), strconv.FormatBool(d.MergeBlocked),
				strconv.FormatBool(d.IsSelf),
			})
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			s.log.Warn("export csv flush", "err", err)
		}
	default:
		writeError(w, http.StatusBadRequest, "unsupported format (use csv or json)")
	}
}

func pathID(r *http.Request, name string) (int64, error) {
	raw := r.PathValue(name)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid id")
	}
	return id, nil
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
