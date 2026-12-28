package monitor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// FingerprintPortsSettingKey is the SQLite settings key holding extra
// fingerprint ports for quick rescans / discovery scans. The value is a
// comma-separated list of ports and inclusive ranges ("3000,8080,9000-9010").
const FingerprintPortsSettingKey = "fingerprint_ports"

// MaxTailnetProbePorts caps the number of ports probed on online tailnet nodes
// during a manual rescan (packets are sent over the tailnet).
const MaxTailnetProbePorts = 64

// MaxFullScanDuration bounds one full port scan (1-65535).
const MaxFullScanDuration = 10 * time.Minute

// fullScanTimeout is MaxFullScanDuration (a var so tests can shorten it).
var fullScanTimeout = MaxFullScanDuration

// rescanFullScanTimeout / rescanPortTimeout are tuning knobs (tests).
var (
	rescanFullWorkers = 512
	rescanPortTimeout = 400 * time.Millisecond
	rescanProbeConc   = 64
)

// RescanStatus is the current/last manual rescan state (informational).
type RescanStatus struct {
	Running bool  `json:"running"`
	ScanID  int64 `json:"scan_id"`
}

// DefaultTailnetProbePorts is the small, safe port list probed on online
// tailnet nodes during a manual rescan (scope tailnet/all, or a tailnet
// device_id). Extra ports from the fingerprint_ports setting / env / request
// are appended (capped at MaxTailnetProbePorts).
var DefaultTailnetProbePorts = []int{
	22, 80, 443, 3000, 3389, 5000, 5900, 8000, 8080, 8123, 8443, 8888, 9090, 11434, 18080,
}

// Rescan validation errors (the API maps them to 400/409 responses).
var (
	ErrRescanRunning        = errors.New("服务扫描正在进行中")
	ErrRescanFullSingleLAN  = errors.New("全端口扫描仅支持单台局域网设备（需指定 device_id）")
	ErrRescanFullLANOnly    = errors.New("全端口扫描仅支持单台局域网设备（需指定 device_id）")
	ErrRescanFullNoPorts    = errors.New("全端口扫描不支持自定义 ports")
	ErrRescanInvalidScope   = errors.New("无效的 scope（可选 lan、tailnet 或 all）")
	ErrRescanInvalidMode    = errors.New("无效的 mode（可选 quick 或 full）")
	ErrRescanNoTargetDevice = errors.New("没有可扫描的设备")
)

// RescanRequest is the parsed POST /api/services/rescan request body.
type RescanRequest struct {
	// DeviceID, when non-nil, limits the rescan to that single known device.
	DeviceID *int64
	// Scope is "lan" (default), "tailnet" or "all".
	Scope string
	// Mode is "quick" (default) or "full" (1-65535, manual single LAN device).
	Mode string
	// Ports is an optional comma/range port spec appended for quick scans.
	Ports string
}

// RescanResponse is the 202 body of POST /api/services/rescan.
type RescanResponse struct {
	ScanID     int64   `json:"scan_id"`
	Running    bool    `json:"running"`
	DeviceIDs  []int64 `json:"device_ids"`
	Mode       string  `json:"mode"`
	TotalPorts int     `json:"total_ports"`
	Scope      string  `json:"scope"`
}

// ServiceScanResult summarizes one device's rescan outcome (sent in the final
// SSE service_scan event).
type ServiceScanResult struct {
	DeviceID       int64  `json:"device_id"`
	IP             string `json:"ip"`
	OpenPorts      []int  `json:"open_ports"`
	PortsScannedAt int64  `json:"ports_scanned_at"`
	Error          string `json:"error,omitempty"`
}

// rescanState tracks the single in-flight rescan.
type rescanState struct {
	mu      sync.Mutex
	running atomic.Bool
	seq     int64
	cancel  context.CancelFunc
}

func (s *Service) effectiveFingerprintPortsFromSetting(ctx context.Context) []int {
	raw, ok, err := s.opts.Store.GetSetting(ctx, FingerprintPortsSettingKey)
	if err != nil {
		s.log.Warn("rescan: read fingerprint_ports setting failed", "err", err)
		return nil
	}
	if !ok || raw == "" {
		return nil
	}
	ports, warns := scanner.ParsePortSpec(raw, scanner.MaxPortSpecEntries)
	for _, w := range warns {
		s.log.Warn("rescan: fingerprint_ports setting", "warning", w)
	}
	return ports
}

// effectiveFingerprintPorts returns the quick-scan port list: default ports ∪
// LANTERN_FINGERPRINT_PORTS (Options.FingerprintPorts) ∪ the fingerprint_ports
// store setting ∪ extra specs (request ports), de-duplicated and sorted. The
// setting is read on every call so changes apply without a restart.
func (s *Service) effectiveFingerprintPorts(ctx context.Context, extra ...string) []int {
	lists := [][]int{scanner.DefaultFingerprintPorts, s.opts.FingerprintPorts}
	lists = append(lists, s.effectiveFingerprintPortsFromSetting(ctx))
	for _, spec := range extra {
		ports, warns := scanner.ParsePortSpec(spec, scanner.MaxPortSpecEntries)
		for _, w := range warns {
			s.log.Warn("rescan: request ports", "warning", w)
		}
		lists = append(lists, ports)
	}
	return scanner.MergePortLists(lists...)
}

// effectiveTailnetPorts returns the small ordered tailnet probe list:
// DefaultTailnetProbePorts (or Options.TailnetProbePorts) ∪ env ports ∪
// setting ports ∪ extra request ports, capped at MaxTailnetProbePorts while
// always keeping the safe defaults in front.
func (s *Service) effectiveTailnetPorts(ctx context.Context, extra ...string) []int {
	base := s.opts.TailnetProbePorts
	if len(base) == 0 {
		base = DefaultTailnetProbePorts
	}
	lists := [][]int{base, s.opts.FingerprintPorts}
	lists = append(lists, s.effectiveFingerprintPortsFromSetting(ctx))
	for _, spec := range extra {
		ports, warns := scanner.ParsePortSpec(spec, scanner.MaxPortSpecEntries)
		for _, w := range warns {
			s.log.Warn("rescan: request ports", "warning", w)
		}
		lists = append(lists, ports)
	}
	out := scanner.MergePortListsOrdered(lists...)
	if len(out) > MaxTailnetProbePorts {
		out = out[:MaxTailnetProbePorts]
	}
	return out
}

// StartRescan validates a manual service rescan request, marks it running and
// launches it asynchronously. It returns ErrRescanRunning when another rescan
// is already in flight, and the other ErrRescan* sentinels for invalid
// requests. Callers (the API) validate device existence before calling.
func (s *Service) StartRescan(ctx context.Context, req RescanRequest) (RescanResponse, error) {
	scope := req.Scope
	scopeExplicit := scope != ""
	if scope == "" {
		scope = "lan"
	}
	mode := req.Mode
	if mode == "" {
		mode = "quick"
	}
	switch scope {
	case "lan", "tailnet", "all":
	default:
		return RescanResponse{}, ErrRescanInvalidScope
	}
	switch mode {
	case "quick", "full":
	default:
		return RescanResponse{}, ErrRescanInvalidMode
	}
	if mode == "full" && req.Ports != "" {
		return RescanResponse{}, ErrRescanFullNoPorts
	}

	devices, err := s.opts.Store.ListDevices(ctx)
	if err != nil {
		return RescanResponse{}, fmt.Errorf("rescan: list devices: %w", err)
	}
	byID := make(map[int64]scanner.Device, len(devices))
	for _, d := range devices {
		byID[d.ID] = d
	}

	var targets []scanner.Device
	var fullDevice *scanner.Device
	if mode == "full" {
		if req.DeviceID == nil {
			return RescanResponse{}, ErrRescanFullSingleLAN
		}
		d, ok := byID[*req.DeviceID]
		if !ok {
			return RescanResponse{}, store.ErrNotFound
		}
		if d.IsTailnet() || scanner.NormalizeNetwork(d.Network) != scanner.NetworkLAN {
			return RescanResponse{}, ErrRescanFullLANOnly
		}
		if _, ok := scanner.ParseIdentityIP(d.IP); !ok {
			return RescanResponse{}, ErrRescanFullLANOnly
		}
		fullDevice = &d
		targets = []scanner.Device{d}
	} else if req.DeviceID != nil {
		d, ok := byID[*req.DeviceID]
		if !ok {
			return RescanResponse{}, store.ErrNotFound
		}
		// Quick rescan of one known device (LAN or tailnet): use the small
		// tailnet list when it belongs to the tailnet, the full quick list for
		// LAN devices.
		targets = []scanner.Device{d}
	} else {
		for _, d := range devices {
			switch scope {
			case "lan":
				if d.IsTailnet() {
					continue
				}
			case "tailnet":
				if !d.IsTailnet() || !d.Online {
					continue
				}
			case "all":
				if d.IsTailnet() && !d.Online {
					continue
				}
			}
			if _, ok := scanner.ParseIdentityIP(d.IP); !ok {
				continue
			}
			targets = append(targets, d)
		}
	}
	if len(targets) == 0 {
		return RescanResponse{}, ErrRescanNoTargetDevice
	}

	// Port counts / total per target type.
	lanPorts := s.effectiveFingerprintPorts(ctx, req.Ports)
	tailnetPorts := s.effectiveTailnetPorts(ctx, req.Ports)
	totalPorts := 0
	deviceIDs := make([]int64, 0, len(targets))
	for _, d := range targets {
		deviceIDs = append(deviceIDs, d.ID)
		switch {
		case mode == "full":
			totalPorts += scanner.FullScanPorts
		case d.IsTailnet():
			totalPorts += len(tailnetPorts)
		default:
			totalPorts += len(lanPorts)
		}
	}
	if mode == "full" && fullDevice != nil {
		scope = "lan"
	} else if req.DeviceID != nil && !scopeExplicit && len(targets) == 1 && targets[0].IsTailnet() {
		scope = "tailnet"
	}

	// Atomically claim the single rescan slot.
	s.rescan.mu.Lock()
	if s.rescan.running.Load() {
		s.rescan.mu.Unlock()
		return RescanResponse{}, ErrRescanRunning
	}
	s.rescan.seq++
	scanID := s.rescan.seq
	runCtx, cancel := context.WithCancel(context.Background())
	s.rescan.cancel = cancel
	s.rescan.running.Store(true)
	s.rescan.mu.Unlock()

	startedAt := time.Now().Unix()
	ev := func(running bool, deviceID int64, phase string, donePorts, total int, openPorts []int, finishedAt int64, errText string, results []ServiceScanResult) {
		if openPorts == nil {
			openPorts = []int{}
		}
		payload := map[string]any{
			"scan_id": scanID, "running": running, "device_id": deviceID, "phase": phase,
			"done_ports": donePorts, "total_ports": total, "open_ports": openPorts,
			"started_at": startedAt,
		}
		if finishedAt > 0 {
			payload["finished_at"] = finishedAt
		}
		if errText != "" {
			payload["error"] = errText
		}
		if results != nil {
			payload["results"] = results
		}
		s.broadcast(notify.EventServiceScan, payload)
	}

	go func() {
		defer func() {
			cancel()
			s.rescan.mu.Lock()
			s.rescan.cancel = nil
			s.rescan.running.Store(false)
			s.rescan.mu.Unlock()
		}()
		results := make([]ServiceScanResult, 0, len(targets))
		var offset atomic.Int64
		for _, d := range targets {
			if runCtx.Err() != nil {
				break
			}
			base := int(offset.Load())
			out := s.rescanOne(runCtx, scanID, d, mode, lanPorts, tailnetPorts, base, totalPorts, ev)
			results = append(results, out.ServiceScanResult)
			offset.Add(int64(out.portCount))
		}
		finishedAt := time.Now().Unix()
		lastID := int64(0)
		if len(results) > 0 {
			lastID = results[len(results)-1].DeviceID
		}
		errText := ""
		if runCtx.Err() == context.DeadlineExceeded {
			errText = "扫描超时已取消"
		}
		ev(false, lastID, "done", totalPorts, totalPorts, nil, finishedAt, errText, results)
	}()

	return RescanResponse{
		ScanID: scanID, Running: true, DeviceIDs: deviceIDs, Mode: mode,
		TotalPorts: totalPorts, Scope: scope,
	}, nil
}

// rescanOne scans a single device and writes its result. It returns the
// summary plus (via the ServiceScanResult-like port count) how many ports were
// attempted. portCount is added to the shared progress offset by the caller.
type rescanOutcome struct {
	ServiceScanResult
	portCount int
}

func (s *Service) rescanOne(
	runCtx context.Context, scanID int64, d scanner.Device, mode string,
	lanPorts, tailnetPorts []int, baseOffset, totalPorts int,
	ev func(running bool, deviceID int64, phase string, donePorts, total int, openPorts []int, finishedAt int64, errText string, results []ServiceScanResult),
) rescanOutcome {
	out := rescanOutcome{ServiceScanResult: ServiceScanResult{DeviceID: d.ID, IP: d.IP, OpenPorts: []int{}}}
	now := time.Now().Unix()

	if mode == "full" {
		// Single LAN device, all ports 1..65535, bounded by MaxFullScanDuration.
		fctx, cancel := context.WithTimeout(runCtx, fullScanTimeout)
		defer cancel()
		ev(true, d.ID, "port_scan", baseOffset, totalPorts, []int{}, 0, "", nil)
		open := scanner.FullPortScan(fctx, d.IP, rescanPortTimeout, rescanFullWorkers, func(done, total int, snap []int) {
			ev(true, d.ID, "port_scan", baseOffset+done, totalPorts, snap, 0, "", nil)
		})
		out.portCount = scanner.FullScanPorts
		if fctx.Err() == context.DeadlineExceeded {
			out.Error = "全端口扫描超过 10 分钟已取消，结果为已发现部分"
		}
		out.OpenPorts = open
	} else {
		ports := lanPorts
		if d.IsTailnet() {
			ports = tailnetPorts
		}
		out.portCount = len(ports)
		ev(true, d.ID, "port_scan", baseOffset, totalPorts, []int{}, 0, "", nil)
		open := scanner.ProbeTCPPorts(runCtx, d.IP, ports, rescanPortTimeout, rescanProbeConc)
		out.OpenPorts = open
		ev(true, d.ID, "port_scan", baseOffset+len(ports), totalPorts, open, 0, "", nil)
	}

	// Enrich phase: HTTP header probe on plain-HTTP candidates, classification
	// (LAN only) and persistence.
	ev(true, d.ID, "enrich", baseOffset+out.portCount, totalPorts, out.OpenPorts, 0, "", nil)
	httpTitle, httpServer, httpPort := "", "", 0
	hints := s.fp.ProbeHTTPHints(runCtx, d.IP, out.OpenPorts)
	httpTitle, httpServer, httpPort = pickHTTPHint(hints)

	if d.IsTailnet() {
		// Tailnet devices get no re-classification (type comes from Tailscale OS).
		if err := s.opts.Store.UpdateDeviceScanResult(runCtx, d.ID, store.ScanResultUpdate{
			OpenPorts: out.OpenPorts, ResetHTTP: true,
			HTTPTitle: httpTitle, HTTPServer: httpServer, HTTPPort: httpPort,
			PortsScannedAt: now,
		}); err != nil {
			out.Error = err.Error()
		}
	} else {
		// Re-classify LAN devices with the fresh port data (self rows keep
		// their identity; UpdateDeviceIdentity ignores them). Non-self rows use
		// UpdateDeviceIdentity, then UpdateDeviceScanResult records the exact
		// scan fields (including self rows).
		if !d.IsSelf {
			cls := scanner.Classify(scanner.ClassifyInput{
				MAC: d.MAC, Gateway: d.IsGateway || d.IP == s.opts.Iface.Gateway,
				Hostname: d.Hostname, Vendor: d.Vendor, Model: d.Model,
				Services: d.Services, OpenPorts: out.OpenPorts, HTTP: hints,
			})
			if err := s.opts.Store.UpdateDeviceIdentity(runCtx, d.ID, store.DeviceIdentity{
				Type: cls.Type, TypeReason: cls.Reason, TypeConfidence: cls.Confidence,
				OpenPorts: out.OpenPorts, ResetHTTP: true,
				HTTPTitle: httpTitle, HTTPServer: httpServer, HTTPPort: httpPort,
				PortsScannedAt: now,
			}); err != nil {
				out.Error = err.Error()
			} else {
				// PortsScannedAt is also accepted by UpdateDeviceIdentity; no
				// second write needed.
				out.PortsScannedAt = now
			}
		}
		if out.PortsScannedAt == 0 {
			if err := s.opts.Store.UpdateDeviceScanResult(runCtx, d.ID, store.ScanResultUpdate{
				OpenPorts: out.OpenPorts, ResetHTTP: true,
				HTTPTitle: httpTitle, HTTPServer: httpServer, HTTPPort: httpPort,
				PortsScannedAt: now,
			}); err != nil {
				if out.Error == "" {
					out.Error = err.Error()
				}
			} else {
				out.PortsScannedAt = now
			}
		}
	}
	if out.PortsScannedAt == 0 && out.Error == "" {
		out.PortsScannedAt = now
	}

	// Broadcast the full device so the UI refreshes.
	if updated, gerr := s.opts.Store.GetDevice(runCtx, d.ID); gerr == nil {
		s.broadcastDeviceEvent(updated, "ports")
	}
	// Recompute associations: new open ports can change the inferred type and
	// therefore duplicate-merge evidence.
	s.ingestMu.Lock()
	if lerr := s.recomputeLinksLocked(runCtx); lerr != nil {
		s.log.Warn("recompute device links after rescan failed", "err", lerr)
	}
	if merr := s.recomputeMergesLocked(runCtx); merr != nil {
		s.log.Warn("recompute device merges after rescan failed", "err", merr)
	}
	s.ingestMu.Unlock()
	return out
}

// RescanRunning reports whether a manual service rescan is in flight.
func (s *Service) RescanRunning() bool { return s.rescan.running.Load() }

// stopRescan cancels an in-flight rescan (called from Stop).
func (s *Service) stopRescan() {
	s.rescan.mu.Lock()
	cancel := s.rescan.cancel
	s.rescan.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
