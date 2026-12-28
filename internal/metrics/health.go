package metrics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"

	probing "github.com/prometheus-community/pro-bing"
)

// Default health monitoring parameters.
const (
	DefaultHealthInterval   = 60 * time.Second
	DefaultHealthMaxTargets = 8
	DefaultHealthRetention  = 168 * time.Hour
	// DefaultHealthPackets is the number of ICMP echoes per target per round.
	DefaultHealthPackets = 3
	// DefaultHealthPacketInterval is the spacing between the echoes.
	DefaultHealthPacketInterval = 100 * time.Millisecond
	// DefaultHealthPacketTimeout is the wait after the last echo for replies.
	DefaultHealthPacketTimeout = time.Second
	// GatewayAlertRounds is the number of consecutive fully-lost rounds before
	// a gateway-down notification fires.
	GatewayAlertRounds = 3
	// HealthAlertCooldown suppresses repeated gateway notifications.
	HealthAlertCooldown = 30 * time.Minute
	// maxSeriesPoints caps downsampled series length.
	maxSeriesPoints = 720
)

// ProbeOutcome is the raw result of probing one target once.
type ProbeOutcome struct {
	Source string // "icmp" | "tcp"
	Sent   int
	Lost   int
	RTTs   []float64 // ms, received packets in order
}

// HealthEndpoint probes one target (ICMP, possibly with TCP fallback). A
// non-nil error means the probe could not be performed at all (capability
// error / context); a reachable or unreachable host is Sent>0 with Lost.
type HealthEndpoint interface {
	Probe(ctx context.Context, ip string, packets int) (ProbeOutcome, error)
}

// HealthSampleInput is filled by the real endpoint when probing a target.
// TCP fallback needs the device's open ports, supplied here.
type healthTargetInfo struct {
	IP        string
	OpenPorts []int
}

var errICMPUnavailable = errors.New("icmp unavailable")

// probingEndpoint is the production HealthEndpoint: privileged pro-bing ICMP
// with a TCP-connect fallback when ICMP is unavailable.
type probingEndpoint struct {
	PacketTimeout time.Duration
	TCPTimeout    time.Duration
	// TCPPorts are the fallback connect ports (device open ports are tried
	// first).
	TCPPorts  []int
	ICMPCheck func() error // overridable in tests
}

func newProbingEndpoint() *probingEndpoint {
	return &probingEndpoint{
		PacketTimeout: DefaultHealthPacketTimeout,
		TCPTimeout:    time.Second,
		TCPPorts:      []int{80, 443, 22, 445, 62078},
	}
}

func (p *probingEndpoint) Probe(ctx context.Context, ip string, packets int) (ProbeOutcome, error) {
	return p.probeTarget(ctx, healthTargetInfo{IP: ip}, packets)
}

func (p *probingEndpoint) probeTarget(ctx context.Context, t healthTargetInfo, packets int) (ProbeOutcome, error) {
	if packets <= 0 {
		packets = DefaultHealthPackets
	}
	out, err := p.probeICMP(ctx, t.IP, packets)
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return ProbeOutcome{}, ctx.Err()
	}
	// ICMP unavailable (no CAP_NET_RAW / degraded): fall back to TCP connect.
	tcpOut, tcpErr := p.probeTCP(ctx, t)
	if tcpErr != nil {
		return ProbeOutcome{}, fmt.Errorf("icmp: %v; tcp: %w", err, tcpErr)
	}
	return tcpOut, nil
}

func (p *probingEndpoint) probeICMP(ctx context.Context, ip string, packets int) (ProbeOutcome, error) {
	addr, perr := netip.ParseAddr(ip)
	if perr != nil {
		return ProbeOutcome{}, fmt.Errorf("%w: bad ip %q", errICMPUnavailable, ip)
	}
	network := "ip4"
	if addr.Is6() {
		network = "ip6"
	}
	pinger, err := probing.NewPinger(ip)
	if err != nil {
		return ProbeOutcome{}, fmt.Errorf("%w: %v", errICMPUnavailable, err)
	}
	pinger.SetNetwork(network)
	pinger.SetPrivileged(true)
	pinger.SetLogger(probing.NoopLogger{})
	pt := p.PacketTimeout
	if pt <= 0 {
		pt = DefaultHealthPacketTimeout
	}
	pinger.Count = packets
	pinger.Interval = DefaultHealthPacketInterval
	pinger.Timeout = DefaultHealthPacketInterval*time.Duration(packets-1) + pt
	pinger.RecordRtts = true
	pinger.RecordTTLs = false
	pinger.Size = 24
	runCtx, cancel := context.WithTimeout(ctx, pinger.Timeout+500*time.Millisecond)
	defer cancel()
	if err := pinger.RunWithContext(runCtx); err != nil {
		if isPermErr(err) {
			return ProbeOutcome{}, fmt.Errorf("%w: %v", errICMPUnavailable, err)
		}
		if ctx.Err() != nil {
			return ProbeOutcome{}, ctx.Err()
		}
		// Treat as no reply unless clearly a permission problem.
		return ProbeOutcome{Source: "icmp", Sent: packets, Lost: packets}, nil
	}
	stats := pinger.Statistics()
	sent := stats.PacketsSent
	if sent == 0 {
		sent = packets
	}
	recv := stats.PacketsRecv
	rtts := make([]float64, 0, len(stats.Rtts))
	for _, r := range stats.Rtts {
		rtts = append(rtts, float64(r.Microseconds())/1000.0)
	}
	if len(rtts) == 0 && recv > 0 {
		rtts = append(rtts, float64(stats.AvgRtt.Microseconds())/1000.0)
	}
	lost := sent - recv
	if lost < 0 {
		lost = 0
	}
	return ProbeOutcome{Source: "icmp", Sent: sent, Lost: lost, RTTs: rtts}, nil
}

func (p *probingEndpoint) probeTCP(ctx context.Context, t healthTargetInfo) (ProbeOutcome, error) {
	ports := pickFallbackPorts(t.OpenPorts, p.TCPPorts)
	if len(ports) == 0 {
		return ProbeOutcome{}, errors.New("no tcp fallback ports")
	}
	timeout := p.TCPTimeout
	if timeout <= 0 {
		timeout = time.Second
	}
	best := time.Duration(0)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, port := range ports {
		wg.Add(1)
		go func(port int) {
			defer wg.Done()
			d := net.Dialer{Timeout: timeout}
			start := time.Now()
			conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(t.IP, strconv.Itoa(port)))
			if err != nil {
				return
			}
			elapsed := time.Since(start)
			_ = conn.Close()
			mu.Lock()
			if best == 0 || elapsed < best {
				best = elapsed
			}
			mu.Unlock()
		}(port)
	}
	wg.Wait()
	if best > 0 {
		return ProbeOutcome{Source: "tcp", Sent: 1, Lost: 0, RTTs: []float64{float64(best.Microseconds()) / 1000.0}}, nil
	}
	// All dials failed: record full loss on the TCP path.
	return ProbeOutcome{Source: "tcp", Sent: 1, Lost: 1}, nil
}

func pickFallbackPorts(open []int, defaults []int) []int {
	out := []int{}
	seen := map[int]bool{}
	add := func(ps []int) {
		for _, p := range ps {
			if p > 0 && p <= 65535 && !seen[p] && len(out) < 3 {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	add(open)
	add(defaults)
	return out
}

func isPermErr(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "operation not permitted") || strings.Contains(s, "permission denied") || strings.Contains(s, "socket: permission")
}

// --- HealthService ---

// HealthService schedules periodic health probes and serves the health API.
type HealthService struct {
	svc    *Service
	store  *store.Store
	center *notify.Center
	log    *slog.Logger
	now    func() time.Time
	opts   Options
	ep     *probingEndpoint // non-nil when using the real endpoint (fallback ports)
	custom HealthEndpoint

	roundMu sync.Mutex // serializes probe rounds

	mu            sync.Mutex
	updatedAt     int64
	gatewayFails  int
	gatewayDown   bool
	lastGatewayAt int64 // last gateway notification (down or recovery)
	triggerCh     chan struct{}
}

func newHealthService(s *Service) *HealthService {
	h := &HealthService{
		svc: s, store: s.store, center: s.center, log: s.log, now: s.now, opts: s.opts,
		updatedAt: s.now().Unix(), triggerCh: make(chan struct{}, 1),
	}
	if s.opts.HealthEndpoint != nil {
		h.custom = s.opts.HealthEndpoint
	} else {
		h.ep = newProbingEndpoint()
	}
	return h
}

// interval returns the configured probe interval (0 = loop disabled).
func (h *HealthService) interval() time.Duration { return h.opts.HealthInterval }

// loop runs periodic rounds plus manual triggers (POST /check).
func (h *HealthService) loop(ctx context.Context) {
	// Wait briefly for the startup scan/classification to populate devices
	// before seeding the initial target set, then run the first round.
	delay := 12 * time.Second
	if iv := h.interval(); iv > 0 && iv < delay {
		// Tests with sub-second intervals should not wait 12s.
		delay = iv
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(delay):
	}
	if err := h.ensureTargets(ctx); err != nil {
		h.log.Debug("metrics: ensure health targets", "err", err)
	}
	h.runRound(ctx)
	timer := time.NewTimer(h.interval())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			h.runRound(ctx)
			timer.Reset(h.interval())
		case <-h.triggerCh:
			h.runRound(ctx)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(h.interval())
		}
	}
}

// TriggerCheck requests an asynchronous immediate round. When the periodic
// loop is disabled (interval 0) it runs the round in a dedicated goroutine.
// It returns false only when ctx is already canceled.
func (h *HealthService) TriggerCheck(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	if n, err := h.store.CountHealthTargets(ctx); err == nil && n == 0 {
		_ = h.ensureTargets(ctx)
	}
	if h.interval() <= 0 {
		h.svc.wg.Add(1)
		go func() {
			defer h.svc.wg.Done()
			h.runRound(context.Background())
		}()
		return true
	}
	select {
	case h.triggerCh <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// ensureTargets initializes health_targets when empty: the gateway plus up to
// 5 online LAN devices (router/nas/computer/printer/unknown preferred, phone
// and iot excluded; last_seen desc), total capped at HealthMaxTargets.
func (h *HealthService) ensureTargets(ctx context.Context) error {
	n, err := h.store.CountHealthTargets(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		_, _ = h.store.SyncHealthTargetIPs(ctx)
		return nil
	}
	devices, err := h.store.ListDevices(ctx)
	if err != nil {
		return err
	}
	ids := selectInitialTargets(devices, h.opts.GatewayIP, h.opts.HealthMaxTargets)
	if len(ids) == 0 {
		return nil
	}
	if _, err := h.store.ReplaceHealthTargets(ctx, ids, h.now().Unix()); err != nil {
		return err
	}
	h.log.Info("metrics: health targets initialized", "count", len(ids))
	return nil
}

// selectInitialTargets picks the initial target device ids.
func selectInitialTargets(devices []scanner.Device, gatewayIP string, maxTargets int) []int64 {
	if maxTargets <= 0 {
		maxTargets = DefaultHealthMaxTargets
	}
	var gateway *scanner.Device
	for i := range devices {
		d := &devices[i]
		if d.IsTailnet() {
			continue
		}
		if d.IsGateway || (gatewayIP != "" && d.IP == gatewayIP) {
			if gateway == nil || d.IsGateway {
				gateway = d
			}
		}
	}
	type cand struct {
		id       int64
		priority int
		lastSeen int64
	}
	var cands []cand
	prio := func(t scanner.DeviceType) int {
		switch t {
		case scanner.TypeRouter:
			return 0
		case scanner.TypeNAS:
			return 1
		case scanner.TypeComputer:
			return 2
		case scanner.TypePrinter:
			return 3
		case scanner.TypeUnknown:
			return 4
		default:
			return 99 // phone, iot
		}
	}
	for _, d := range devices {
		if d.IsTailnet() || d.IsSelf || !d.Online || d.IP == "" {
			continue
		}
		if gateway != nil && d.ID == gateway.ID {
			continue
		}
		pr := prio(d.Type)
		if pr >= 99 {
			continue
		}
		cands = append(cands, cand{id: d.ID, priority: pr, lastSeen: d.LastSeen})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].priority != cands[j].priority {
			return cands[i].priority < cands[j].priority
		}
		if cands[i].lastSeen != cands[j].lastSeen {
			return cands[i].lastSeen > cands[j].lastSeen
		}
		return cands[i].id < cands[j].id
	})
	out := []int64{}
	if gateway != nil {
		out = append(out, gateway.ID)
	}
	for _, c := range cands {
		if len(out) >= maxTargets || len(out) >= 6 {
			break
		}
		out = append(out, c.id)
	}
	return out
}

// runRound probes every enabled target once, stores samples, sends gateway
// alerts and broadcasts the metrics SSE event.
func (h *HealthService) runRound(ctx context.Context) {
	h.roundMu.Lock()
	defer h.roundMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	_, _ = h.store.SyncHealthTargetIPs(ctx)
	targets, err := h.store.ListHealthTargets(ctx)
	if err != nil {
		h.log.Warn("metrics: health round list targets", "err", err)
		return
	}
	devices, err := h.store.ListDevices(ctx)
	if err != nil {
		h.log.Warn("metrics: health round list devices", "err", err)
		return
	}
	devByID := map[int64]scanner.Device{}
	for _, d := range devices {
		devByID[d.ID] = d
	}
	now := h.now().Unix()
	// Probe targets concurrently (bounded); targets are few (<= max targets).
	type result struct {
		t   store.HealthTarget
		out ProbeOutcome
		err error
	}
	results := make([]result, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, t := range targets {
		if !t.Enabled || t.IP == "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, t store.HealthTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			var dev scanner.Device
			if d, ok := devByID[t.DeviceID]; ok {
				dev = d
			}
			if dev.IsSelf {
				return // never probe the LANtern host itself
			}
			out, perr := h.probe(ctx, t.IP, dev, DefaultHealthPackets)
			results[i] = result{t: t, out: out, err: perr}
		}(i, t)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	for _, r := range results {
		if r.err != nil {
			h.log.Debug("metrics: health probe skipped", "ip", r.t.IP, "err", r.err)
			continue
		}
		if r.out.Sent <= 0 {
			continue
		}
		sample := buildHealthSample(r.t.IP, r.t.DeviceID, now, r.out)
		if err := h.store.InsertHealthSample(ctx, sample); err != nil {
			h.log.Warn("metrics: insert health sample", "err", err)
			continue
		}
		if r.t.IsGateway {
			h.handleGatewayResult(ctx, sample, r.t)
		}
	}
	h.mu.Lock()
	h.updatedAt = now
	h.mu.Unlock()
	// Retention cleanup (cheap indexed delete).
	if cutoff := h.now().Add(-h.opts.HealthRetention).Unix(); cutoff > 0 {
		_, _ = h.store.PurgeHealthSamplesBefore(ctx, cutoff)
	}
	h.svc.broadcast("health", now)
}

func (h *HealthService) probe(ctx context.Context, ip string, dev scanner.Device, packets int) (ProbeOutcome, error) {
	if h.custom != nil {
		return h.custom.Probe(ctx, ip, packets)
	}
	return h.ep.probeTarget(ctx, healthTargetInfo{IP: ip, OpenPorts: dev.OpenPorts}, packets)
}

// buildHealthSample derives min/avg/max/jitter (ms) from RTTs.
func buildHealthSample(ip string, deviceID int64, ts int64, out ProbeOutcome) store.HealthSample {
	id := deviceID
	s := store.HealthSample{
		TargetIP: ip, DeviceID: &id, TS: ts, Sent: out.Sent, Lost: out.Lost, Source: out.Source,
	}
	if len(out.RTTs) > 0 {
		minV, maxV, sum := out.RTTs[0], out.RTTs[0], 0.0
		for _, r := range out.RTTs {
			if r < minV {
				minV = r
			}
			if r > maxV {
				maxV = r
			}
			sum += r
		}
		avg := sum / float64(len(out.RTTs))
		jitter := 0.0
		if len(out.RTTs) > 1 {
			dev := 0.0
			for _, r := range out.RTTs {
				dev += math.Abs(r - avg)
			}
			jitter = dev / float64(len(out.RTTs))
		}
		s.RTTMinMS = &minV
		s.RTTAvgMS = &avg
		s.RTTMaxMS = &maxV
		s.JitterMS = &jitter
	}
	return s
}

// handleGatewayResult implements the consecutive-total-loss alert and the
// recovery notification with a shared cooldown.
func (h *HealthService) handleGatewayResult(ctx context.Context, s store.HealthSample, t store.HealthTarget) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := s.TS
	totalLoss := s.Sent > 0 && s.Lost == s.Sent
	if totalLoss {
		h.gatewayFails++
		if h.gatewayFails >= GatewayAlertRounds && !h.gatewayDown {
			if h.lastGatewayAt == 0 || now-h.lastGatewayAt >= int64(HealthAlertCooldown/time.Second) {
				h.gatewayDown = true
				h.lastGatewayAt = now
				name := t.Name
				if name == "" {
					name = t.Hostname
				}
				if name == "" {
					name = t.IP
				}
				title := "网关 " + t.IP + " 无法连通"
				body := fmt.Sprintf("时间 %s：连续 %d 轮 ICMP 全部超时（丢包 100%%，每轮 %d 包）。来源：%s。",
					time.Unix(now, 0).Format("2006-01-02 15:04:05"), h.gatewayFails, s.Sent, s.Source)
				id := t.DeviceID
				go h.notify(context.WithoutCancel(ctx), "health", title, body, &id)
			}
		}
		return
	}
	// Gateway responded this round.
	wasDown := h.gatewayDown
	h.gatewayFails = 0
	if wasDown {
		h.gatewayDown = false
		if h.lastGatewayAt == 0 || now-h.lastGatewayAt >= int64(HealthAlertCooldown/time.Second) {
			h.lastGatewayAt = now
			title := "网关 " + t.IP + " 已恢复"
			body := fmt.Sprintf("时间 %s：网关重新响应，延迟 %.2f ms，丢包 %.0f%%。",
				time.Unix(now, 0).Format("2006-01-02 15:04:05"), derefF(s.RTTAvgMS), s.LossPercent())
			id := t.DeviceID
			go h.notify(context.WithoutCancel(ctx), "health", title, body, &id)
		}
	}
}

func (h *HealthService) notify(ctx context.Context, kind, title, body string, deviceID *int64) {
	if h.center == nil {
		return
	}
	nctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := h.center.Notify(nctx, kind, title, body, deviceID); err != nil {
		h.log.Warn("metrics: health notification failed", "err", err)
	}
}

// HealthTargetView is one entry of GET /api/metrics/health/targets.
type HealthTargetView struct {
	DeviceID  int64  `json:"device_id"`
	Name      string `json:"name"`
	IP        string `json:"ip"`
	IsGateway bool   `json:"is_gateway"`
	Enabled   bool   `json:"enabled"`
	Type      string `json:"type"`
}

// HealthTargetsResponse is the response of GET/PUT /api/metrics/health/targets.
type HealthTargetsResponse struct {
	Targets     []HealthTargetView `json:"targets"`
	MaxTargets  int                `json:"max_targets"`
	IntervalSec int64              `json:"interval_sec"`
	UpdatedAt   int64              `json:"updated_at"`
}

// Targets returns the current target list view.
func (h *HealthService) Targets(ctx context.Context) (HealthTargetsResponse, error) {
	_, _ = h.store.SyncHealthTargetIPs(ctx)
	rows, err := h.store.ListHealthTargets(ctx)
	if err != nil {
		return HealthTargetsResponse{}, err
	}
	h.mu.Lock()
	updated := h.updatedAt
	h.mu.Unlock()
	return h.targetsResponse(rows, updated), nil
}

func (h *HealthService) targetsResponse(rows []store.HealthTarget, updatedAt int64) HealthTargetsResponse {
	out := HealthTargetsResponse{
		Targets:     make([]HealthTargetView, 0, len(rows)),
		MaxTargets:  h.opts.HealthMaxTargets,
		IntervalSec: int64(h.interval() / time.Second),
		UpdatedAt:   updatedAt,
	}
	for _, t := range rows {
		name := t.Name
		if name == "" {
			name = t.Hostname
		}
		if name == "" {
			name = t.IP
		}
		out.Targets = append(out.Targets, HealthTargetView{
			DeviceID: t.DeviceID, Name: name, IP: t.IP, IsGateway: t.IsGateway,
			Enabled: t.Enabled, Type: t.Type,
		})
	}
	return out
}

// ValidateTargetSelection checks a PUT device_ids list: every id must exist,
// be a LAN device; the gateway is auto-included; the resulting set (including
// the gateway) must not exceed MaxTargets. Returns the deduplicated device id
// list (gateway first) to persist.
func (h *HealthService) ValidateTargetSelection(ctx context.Context, deviceIDs []int64) ([]int64, int, error) {
	devices, err := h.store.ListDevices(ctx)
	if err != nil {
		return nil, 0, err
	}
	byID := map[int64]scanner.Device{}
	var gatewayID int64
	for _, d := range devices {
		byID[d.ID] = d
		if !d.IsTailnet() && (d.IsGateway || (h.opts.GatewayIP != "" && d.IP == h.opts.GatewayIP)) {
			if gatewayID == 0 || d.IsGateway {
				gatewayID = d.ID
			}
		}
	}
	seen := map[int64]bool{}
	out := []int64{}
	if gatewayID != 0 {
		seen[gatewayID] = true
		out = append(out, gatewayID)
	}
	for _, id := range deviceIDs {
		d, ok := byID[id]
		if !ok {
			return nil, h.opts.HealthMaxTargets, fmt.Errorf("设备 %d 不存在", id)
		}
		if d.IsTailnet() {
			return nil, h.opts.HealthMaxTargets, fmt.Errorf("设备 %d (%s) 是 tailnet 设备，仅支持局域网设备", id, d.DisplayName())
		}
		if d.IsSelf {
			return nil, h.opts.HealthMaxTargets, fmt.Errorf("设备 %d (%s) 是本机设备，不支持加入健康监测目标", id, d.DisplayName())
		}
		if d.IP == "" {
			return nil, h.opts.HealthMaxTargets, fmt.Errorf("设备 %d (%s) 没有 IP 地址", id, d.DisplayName())
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) > h.opts.HealthMaxTargets {
		return nil, h.opts.HealthMaxTargets, fmt.Errorf("关键设备过多：最多 %d 个（含网关），当前 %d 个", h.opts.HealthMaxTargets, len(out))
	}
	return out, h.opts.HealthMaxTargets, nil
}

// SetTargets replaces the enabled target set (gateway auto-included) and
// broadcasts the metrics SSE event.
func (h *HealthService) SetTargets(ctx context.Context, ids []int64) (HealthTargetsResponse, error) {
	now := h.now().Unix()
	if _, err := h.store.ReplaceHealthTargets(ctx, ids, now); err != nil {
		return HealthTargetsResponse{}, err
	}
	h.mu.Lock()
	h.updatedAt = now
	h.mu.Unlock()
	h.svc.broadcast("health", now)
	return h.Targets(ctx)
}

// --- series & summary ---

// HealthPoint is one (possibly downsampled) point of the health series.
type HealthPoint struct {
	TS       int64    `json:"ts"`
	RTTAvgMS *float64 `json:"rtt_avg_ms"`
	RTTMinMS *float64 `json:"rtt_min_ms"`
	RTTMaxMS *float64 `json:"rtt_max_ms"`
	JitterMS *float64 `json:"jitter_ms"`
	LossPct  float64  `json:"loss_pct"`
	Source   string   `json:"source"`
}

// HealthSeriesSummary is the aggregate over the raw samples in range.
type HealthSeriesSummary struct {
	AvgMS   *float64 `json:"avg_ms"`
	MinMS   *float64 `json:"min_ms"`
	MaxMS   *float64 `json:"max_ms"`
	P95MS   *float64 `json:"p95_ms"`
	LossPct float64  `json:"loss_pct"`
	Samples int      `json:"samples"`
	LastTS  int64    `json:"last_ts"`
}

// HealthSeriesResponse is the response of GET /api/metrics/health/series.
type HealthSeriesResponse struct {
	TargetIP    string              `json:"target_ip"`
	DeviceID    *int64              `json:"device_id"`
	Range       string              `json:"range"`
	From        int64               `json:"from"`
	To          int64               `json:"to"`
	IntervalSec int64               `json:"interval_sec"`
	Points      []HealthPoint       `json:"points"`
	Summary     HealthSeriesSummary `json:"summary"`
}

// ParseRange parses "1h|6h|24h|7d" into a duration. Empty returns def.
func ParseRange(raw string, def string, allowed ...string) (string, time.Duration, bool) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		raw = def
	}
	var found bool
	for _, a := range allowed {
		if raw == a {
			found = true
			break
		}
	}
	if !found {
		return "", 0, false
	}
	switch raw {
	case "1h":
		return raw, time.Hour, true
	case "6h":
		return raw, 6 * time.Hour, true
	case "24h":
		return raw, 24 * time.Hour, true
	case "7d":
		return raw, 7 * 24 * time.Hour, true
	case "1d":
		return raw, 24 * time.Hour, true
	case "30d":
		return raw, 30 * 24 * time.Hour, true
	}
	return "", 0, false
}

// Series builds the health series for targetIP / deviceID in the given range.
// deviceID may be nil (resolved through health_targets by IP when possible).
func (h *HealthService) Series(ctx context.Context, targetIP string, deviceID *int64, rangeName string) (HealthSeriesResponse, error) {
	now := h.now()
	to := now.Unix()
	from := now.Add(-rangeDur(rangeName)).Unix()
	targetIP = strings.TrimSpace(targetIP)
	var samples []store.HealthSample
	var err error
	if targetIP == "" && deviceID != nil {
		d, gerr := h.store.GetDevice(ctx, *deviceID)
		if gerr != nil {
			return HealthSeriesResponse{}, gerr
		}
		targetIP = d.IP
	}
	if deviceID == nil && targetIP != "" {
		// Resolve device id through the target list, else through devices by IP.
		if targets, terr := h.store.ListHealthTargets(ctx); terr == nil {
			for _, t := range targets {
				if t.IP == targetIP {
					id := t.DeviceID
					deviceID = &id
					break
				}
			}
		}
		if deviceID == nil {
			if devs, derr := h.store.ListDevices(ctx); derr == nil {
				for _, d := range devs {
					if !d.IsTailnet() && d.IP == targetIP {
						id := d.ID
						deviceID = &id
						break
					}
				}
			}
		}
	}
	if deviceID != nil {
		samples, err = h.store.ListHealthSamplesByDevice(ctx, *deviceID, from, to)
	} else {
		samples, err = h.store.ListHealthSamples(ctx, targetIP, from, to)
	}
	if err != nil {
		return HealthSeriesResponse{}, err
	}
	resp := HealthSeriesResponse{
		TargetIP: targetIP, DeviceID: deviceID, Range: rangeName, From: from, To: to,
		IntervalSec: int64(h.interval() / time.Second),
		Points:      downsampleHealth(samples),
		Summary:     summarizeHealth(samples),
	}
	return resp, nil
}

func rangeDur(name string) time.Duration {
	switch name {
	case "1h":
		return time.Hour
	case "6h":
		return 6 * time.Hour
	case "24h", "1d":
		return 24 * time.Hour
	case "7d":
		return 7 * 24 * time.Hour
	case "30d":
		return 30 * 24 * time.Hour
	}
	return 6 * time.Hour
}

// downsampleHealth aggregates raw samples into at most ~maxSeriesPoints
// buckets. Within each bucket: avg of rtt_avg, min of rtt_min, max of rtt_max,
// mean jitter, mean loss_pct, ts = mean ts, source = first non-empty.
func downsampleHealth(samples []store.HealthSample) []HealthPoint {
	if len(samples) == 0 {
		return []HealthPoint{}
	}
	bucketSize := 1
	if len(samples) > maxSeriesPoints {
		bucketSize = (len(samples) + maxSeriesPoints - 1) / maxSeriesPoints
	}
	// Round the bucket size up to a "nice" value so bucket boundaries shift
	// less between refreshes.
	if bucketSize > 1 {
		nice := []int{2, 3, 4, 5, 6, 10, 12, 15, 20, 30, 60}
		for _, n := range nice {
			if n >= bucketSize {
				bucketSize = n
				break
			}
		}
	}
	out := make([]HealthPoint, 0, (len(samples)+bucketSize-1)/bucketSize)
	for i := 0; i < len(samples); i += bucketSize {
		end := i + bucketSize
		if end > len(samples) {
			end = len(samples)
		}
		chunk := samples[i:end]
		pt := HealthPoint{TS: chunk[0].TS, Source: chunk[0].Source}
		var tsSum, avgSum, minSum, maxSum, jitSum, lossSum float64
		var nAvg, nMin, nMax, nJit, nTS int
		for _, s := range chunk {
			tsSum += float64(s.TS)
			nTS++
			if s.RTTAvgMS != nil {
				avgSum += *s.RTTAvgMS
				nAvg++
			}
			if s.RTTMinMS != nil {
				minSum += *s.RTTMinMS
				nMin++
			}
			if s.RTTMaxMS != nil {
				maxSum += *s.RTTMaxMS
				nMax++
			}
			if s.JitterMS != nil {
				jitSum += *s.JitterMS
				nJit++
			}
			lossSum += s.LossPercent()
			if pt.Source == "" {
				pt.Source = s.Source
			}
		}
		if nTS > 0 {
			pt.TS = int64(tsSum / float64(nTS))
		}
		if nAvg > 0 {
			v := avgSum / float64(nAvg)
			pt.RTTAvgMS = &v
		}
		if nMin > 0 {
			v := minSum / float64(nMin)
			pt.RTTMinMS = &v
		}
		if nMax > 0 {
			v := maxSum / float64(nMax)
			pt.RTTMaxMS = &v
		}
		if nJit > 0 {
			v := jitSum / float64(nJit)
			pt.JitterMS = &v
		}
		pt.LossPct = lossSum / float64(len(chunk))
		out = append(out, pt)
	}
	return out
}

// summarizeHealth computes the aggregate summary over raw samples.
func summarizeHealth(samples []store.HealthSample) HealthSeriesSummary {
	sum := HealthSeriesSummary{Samples: len(samples)}
	if len(samples) == 0 {
		return sum
	}
	var totalSent, totalLost int
	var rttAvgs []float64
	var avgSum float64
	var minV, maxV float64
	haveMin, haveMax := false, false
	for _, s := range samples {
		totalSent += s.Sent
		totalLost += s.Lost
		if s.TS > sum.LastTS {
			sum.LastTS = s.TS
		}
		if s.RTTAvgMS != nil {
			rttAvgs = append(rttAvgs, *s.RTTAvgMS)
			avgSum += *s.RTTAvgMS
		}
		if s.RTTMinMS != nil && (!haveMin || *s.RTTMinMS < minV) {
			minV = *s.RTTMinMS
			haveMin = true
		}
		if s.RTTMaxMS != nil && (!haveMax || *s.RTTMaxMS > maxV) {
			maxV = *s.RTTMaxMS
			haveMax = true
		}
	}
	if totalSent > 0 {
		sum.LossPct = float64(totalLost) / float64(totalSent) * 100
	}
	if len(rttAvgs) > 0 {
		avg := avgSum / float64(len(rttAvgs))
		sum.AvgMS = &avg
		p95 := percentile(rttAvgs, 0.95)
		sum.P95MS = &p95
		if !haveMin {
			v := avg
			sum.MinMS = &v
		} else {
			v := minV
			sum.MinMS = &v
		}
		if !haveMax {
			v := avg
			sum.MaxMS = &v
		} else {
			v := maxV
			sum.MaxMS = &v
		}
	}
	return sum
}

// percentile returns the nearest-rank percentile p (0..1) of vals.
func percentile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sorted := append([]float64(nil), vals...)
	sort.Float64s(sorted)
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// HealthSummaryTarget is one target's entry in GET /api/metrics/health/summary.
type HealthSummaryTarget struct {
	DeviceID    int64    `json:"device_id"`
	Name        string   `json:"name"`
	IP          string   `json:"ip"`
	IsGateway   bool     `json:"is_gateway"`
	LastTS      int64    `json:"last_ts"`
	LastRTTMS   *float64 `json:"last_rtt_ms"`
	LastLossPct float64  `json:"last_loss_pct"`
	AvgMS       *float64 `json:"avg_ms"`
	P95MS       *float64 `json:"p95_ms"`
	LossPct     float64  `json:"loss_pct"`
	Status      string   `json:"status"`
}

// HealthSummaryResponse is the response of GET /api/metrics/health/summary.
type HealthSummaryResponse struct {
	Range     string                `json:"range"`
	Targets   []HealthSummaryTarget `json:"targets"`
	UpdatedAt int64                 `json:"updated_at"`
}

// Summary builds per-target aggregates over the given range.
func (h *HealthService) Summary(ctx context.Context, rangeName string) (HealthSummaryResponse, error) {
	_, _ = h.store.SyncHealthTargetIPs(ctx)
	now := h.now()
	to := now.Unix()
	from := now.Add(-rangeDur(rangeName)).Unix()
	targets, err := h.store.ListHealthTargets(ctx)
	if err != nil {
		return HealthSummaryResponse{}, err
	}
	h.mu.Lock()
	updated := h.updatedAt
	h.mu.Unlock()
	resp := HealthSummaryResponse{Range: rangeName, Targets: []HealthSummaryTarget{}, UpdatedAt: updated}
	for _, t := range targets {
		name := t.Name
		if name == "" {
			name = t.Hostname
		}
		if name == "" {
			name = t.IP
		}
		entry := HealthSummaryTarget{DeviceID: t.DeviceID, Name: name, IP: t.IP, IsGateway: t.IsGateway, Status: "unknown"}
		samples, serr := h.store.ListHealthSamplesByDevice(ctx, t.DeviceID, from, to)
		if serr != nil {
			h.log.Warn("metrics: health summary samples", "device_id", t.DeviceID, "err", serr)
		}
		if len(samples) > 0 {
			sum := summarizeHealth(samples)
			entry.LastTS = sum.LastTS
			entry.AvgMS = sum.AvgMS
			entry.P95MS = sum.P95MS
			entry.LossPct = sum.LossPct
			last := samples[len(samples)-1]
			entry.LastRTTMS = last.RTTAvgMS
			entry.LastLossPct = last.LossPercent()
			entry.Status = healthStatus(last, sum)
		}
		resp.Targets = append(resp.Targets, entry)
	}
	return resp, nil
}

// healthStatus classifies a target from its latest sample and aggregate:
// no samples -> unknown; latest fully lost or aggregate loss >= 50% -> down;
// any loss or avg > 100ms -> warn; else ok.
func healthStatus(last store.HealthSample, sum HealthSeriesSummary) string {
	if last.Sent > 0 && last.Lost == last.Sent {
		return "down"
	}
	if sum.LossPct >= 50 {
		return "down"
	}
	avg := 0.0
	if sum.AvgMS != nil {
		avg = *sum.AvgMS
	}
	if sum.LossPct > 0 || avg > 100 {
		return "warn"
	}
	return "ok"
}

func derefF(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}
