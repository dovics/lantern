package metrics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/store"
)

// Default DNS test parameters.
const (
	DefaultDNSInterval  = 300 * time.Second
	DefaultDNSRetention = 720 * time.Hour // 30 days
	DefaultDNSRoundTime = 8 * time.Second
	dnsPerDomainTimeout = 3 * time.Second
	dnsMaxIPs           = 4
)

// DefaultDNSDomains is the default domain list tested each round.
func DefaultDNSDomains() []string {
	return []string{"www.baidu.com", "goproxy.cn", "github.com", "registry-1.docker.io"}
}

// LookupFunc resolves a domain through a resolver and returns up to 4 IP
// strings. It mirrors net.Resolver.LookupHost with an explicit resolver.
type LookupFunc func(ctx context.Context, resolver, domain string) ([]string, error)

// DNSResult is one domain's result in a run.
type DNSResult struct {
	Domain     string   `json:"domain"`
	OK         bool     `json:"ok"`
	DurationMS float64  `json:"duration_ms"`
	IPs        []string `json:"ips"`
	Error      string   `json:"error"`
}

// DNSTestResponse is the response of POST /api/metrics/dns/test.
type DNSTestResponse struct {
	Resolver string      `json:"resolver"`
	Results  []DNSResult `json:"results"`
	RanAt    int64       `json:"ran_at"`
}

// DNSService runs DNS resolution tests.
type DNSService struct {
	svc   *Service
	store *store.Store
	log   *slog.Logger
	now   func() time.Time
	opts  Options
	look  LookupFunc

	mu        sync.Mutex
	running   bool
	lastRunAt int64
	triggerCh chan struct{}
}

func newDNSService(s *Service) *DNSService {
	d := &DNSService{
		svc: s, store: s.store, log: s.log, now: s.now, opts: s.opts,
		triggerCh: make(chan struct{}, 1),
	}
	if s.opts.DNSLookup != nil {
		d.look = s.opts.DNSLookup
	} else {
		d.look = realLookup
	}
	return d
}

// IntervalSec returns the configured DNS test interval in seconds.
func (d *DNSService) IntervalSec() int64 { return int64(d.opts.DNSInterval / time.Second) }

// ResolverLabel returns "system" or the configured resolver IP.
func (d *DNSService) ResolverLabel() string {
	if strings.TrimSpace(d.opts.DNSResolver) == "" {
		return "system"
	}
	return strings.TrimSpace(d.opts.DNSResolver)
}

// realLookup resolves domain with a per-call net.Resolver. When resolver is
// non-empty a custom dialer sends queries to resolver:53 (UDP, 3s timeout);
// otherwise the system resolver is used. It returns up to 4 unique IPs.
func realLookup(ctx context.Context, resolver, domain string) ([]string, error) {
	lctx, cancel := context.WithTimeout(ctx, dnsPerDomainTimeout)
	defer cancel()
	res := net.DefaultResolver
	if resolver != "" {
		res = &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				dl := net.Dialer{Timeout: dnsPerDomainTimeout}
				// Use the requested transport family (udp or tcp) chosen by the
				// resolver itself; fall back to udp.
				netw := "udp"
				if strings.HasPrefix(network, "tcp") {
					netw = "tcp"
				}
				return dl.DialContext(ctx, netw, net.JoinHostPort(resolver, "53"))
			},
		}
	}
	addrs, err := res.LookupIPAddr(lctx, domain)
	if err != nil {
		return []string{}, err
	}
	ips := make([]string, 0, len(addrs))
	seen := map[string]bool{}
	for _, a := range addrs {
		ip := a.IP.String()
		if ip == "" || seen[ip] {
			continue
		}
		seen[ip] = true
		ips = append(ips, ip)
		if len(ips) >= dnsMaxIPs {
			break
		}
	}
	if len(ips) == 0 {
		return []string{}, errors.New("no addresses returned")
	}
	return ips, nil
}

// loop runs periodic DNS tests.
func (d *DNSService) loop(ctx context.Context) {
	// First round a few seconds after startup so it does not compete with the
	// startup scan for network/DNS resources.
	delay := 5 * time.Second
	if iv := d.opts.DNSInterval; iv > 0 && iv < delay {
		delay = iv
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(delay):
	}
	d.Run(ctx, false)
	timer := time.NewTimer(d.opts.DNSInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			d.Run(ctx, false)
			timer.Reset(d.opts.DNSInterval)
		case <-d.triggerCh:
			d.Run(ctx, false)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(d.opts.DNSInterval)
		}
	}
}

// Trigger requests an asynchronous round (used by tests / optional API).
func (d *DNSService) Trigger(ctx context.Context) bool {
	select {
	case d.triggerCh <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// Run performs one DNS test round over all configured domains concurrently,
// persists samples and broadcasts the metrics SSE event. When manual is true
// the caller wants the results synchronously (bounded by DNSRoundTimeout).
func (d *DNSService) Run(ctx context.Context, manual bool) DNSTestResponse {
	roundTimeout := d.opts.DNSRoundTimeout
	if roundTimeout <= 0 {
		roundTimeout = DefaultDNSRoundTime
	}
	rctx, cancel := context.WithTimeout(ctx, roundTimeout)
	defer cancel()
	ranAt := d.now().Unix()
	resolverLabel := d.ResolverLabel()
	domains := d.opts.DNSDomains
	results := make([]DNSResult, len(domains))
	var wg sync.WaitGroup
	for i, domain := range domains {
		wg.Add(1)
		go func(i int, domain string) {
			defer wg.Done()
			start := time.Now()
			ips, err := d.look(rctx, d.opts.DNSResolver, domain)
			dur := float64(time.Since(start).Microseconds()) / 1000.0
			r := DNSResult{Domain: domain, DurationMS: round2(dur), IPs: []string{}}
			if err != nil {
				if rctx.Err() != nil && errors.Is(err, context.DeadlineExceeded) {
					r.Error = "timeout"
				} else if rctx.Err() != nil {
					r.Error = "timeout"
				} else {
					r.Error = trimDNSError(err)
				}
			} else if len(ips) == 0 {
				r.Error = "no addresses returned"
			} else {
				r.OK = true
				r.IPs = ips
				if len(r.IPs) > dnsMaxIPs {
					r.IPs = r.IPs[:dnsMaxIPs]
				}
			}
			results[i] = r
		}(i, domain)
	}
	wg.Wait()
	// Sort results by domain for stable output (and storage order).
	sort.SliceStable(results, func(i, j int) bool { return results[i].Domain < results[j].Domain })
	for _, r := range results {
		if err := d.store.InsertDNSSample(ctx, store.DNSSample{
			TS: ranAt, Domain: r.Domain, Resolver: resolverLabel, OK: r.OK,
			DurationMS: r.DurationMS, IPs: r.IPs, Error: r.Error,
		}); err != nil {
			d.log.Warn("metrics: insert dns sample", "err", err)
		}
	}
	d.mu.Lock()
	d.lastRunAt = ranAt
	d.running = false
	d.mu.Unlock()
	if cutoff := d.now().Add(-d.opts.DNSRetention).Unix(); cutoff > 0 {
		_, _ = d.store.PurgeDNSSamplesBefore(ctx, cutoff)
	}
	d.svc.broadcast("dns", ranAt)
	return DNSTestResponse{Resolver: resolverLabel, Results: results, RanAt: ranAt}
}

func trimDNSError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return msg
}

// DNSPoint is one (possibly downsampled) series point.
type DNSPoint struct {
	TS         int64   `json:"ts"`
	OK         bool    `json:"ok"`
	DurationMS float64 `json:"duration_ms"`
}

// DNSSeriesSummary aggregates one domain's samples.
type DNSSeriesSummary struct {
	OKPct     float64 `json:"ok_pct"`
	AvgMS     float64 `json:"avg_ms"`
	P95MS     float64 `json:"p95_ms"`
	Failures  int     `json:"failures"`
	LastOK    bool    `json:"last_ok"`
	LastError string  `json:"last_error"`
}

// DNSSeriesEntry is one domain's series.
type DNSSeriesEntry struct {
	Domain  string           `json:"domain"`
	Points  []DNSPoint       `json:"points"`
	Summary DNSSeriesSummary `json:"summary"`
}

// DNSSeriesResponse is the response of GET /api/metrics/dns.
type DNSSeriesResponse struct {
	Range       string           `json:"range"`
	From        int64            `json:"from"`
	To          int64            `json:"to"`
	Resolver    string           `json:"resolver"`
	IntervalSec int64            `json:"interval_sec"`
	LastRunAt   int64            `json:"last_run_at"`
	Series      []DNSSeriesEntry `json:"series"`
}

// Series builds the per-domain DNS series for the range.
func (d *DNSService) Series(ctx context.Context, rangeName string) (DNSSeriesResponse, error) {
	now := d.now()
	to := now.Unix()
	from := now.Add(-rangeDur(rangeName)).Unix()
	samples, err := d.store.ListDNSSamples(ctx, from, to)
	if err != nil {
		return DNSSeriesResponse{}, err
	}
	byDomain := map[string][]store.DNSSample{}
	for _, s := range samples {
		byDomain[s.Domain] = append(byDomain[s.Domain], s)
	}
	// Include configured domains even when they have no samples? No: the
	// series reflects stored samples; order configured domains first.
	var domains []string
	seen := map[string]bool{}
	for _, dom := range d.opts.DNSDomains {
		if _, ok := byDomain[dom]; ok {
			domains = append(domains, dom)
			seen[dom] = true
		}
	}
	var extra []string
	for dom := range byDomain {
		if !seen[dom] {
			extra = append(extra, dom)
		}
	}
	sort.Strings(extra)
	domains = append(domains, extra...)

	resp := DNSSeriesResponse{
		Range: rangeName, From: from, To: to, Resolver: d.ResolverLabel(),
		IntervalSec: int64(d.opts.DNSInterval / time.Second),
		Series:      make([]DNSSeriesEntry, 0, len(domains)),
	}
	if len(samples) > 0 {
		resp.LastRunAt = samples[len(samples)-1].TS
	}
	for _, dom := range domains {
		list := byDomain[dom]
		entry := DNSSeriesEntry{
			Domain:  dom,
			Points:  downsampleDNS(list),
			Summary: summarizeDNS(list),
		}
		if list[len(list)-1].TS > resp.LastRunAt {
			resp.LastRunAt = list[len(list)-1].TS
		}
		resp.Series = append(resp.Series, entry)
	}
	if latest, ok, lerr := d.store.LatestDNSSample(ctx); lerr == nil && ok {
		resp.LastRunAt = latest.TS
	}
	d.mu.Lock()
	if d.lastRunAt > 0 {
		resp.LastRunAt = d.lastRunAt
	}
	d.mu.Unlock()
	return resp, nil
}

func summarizeDNS(list []store.DNSSample) DNSSeriesSummary {
	var sum DNSSeriesSummary
	if len(list) == 0 {
		return sum
	}
	var okCount int
	var durSum float64
	var oks []float64
	for _, s := range list {
		if s.OK {
			okCount++
			durSum += s.DurationMS
		} else {
			sum.Failures++
		}
		oks = append(oks, s.DurationMS)
	}
	sum.OKPct = float64(okCount) / float64(len(list)) * 100
	if okCount > 0 {
		sum.AvgMS = durSum / float64(okCount)
	}
	sum.P95MS = percentile(oks, 0.95)
	last := list[len(list)-1]
	sum.LastOK = last.OK
	sum.LastError = last.Error
	return sum
}

// downsampleDNS aggregates by time bucket when there are more than ~720
// points: ok = all OK in bucket, duration = mean duration, ts = bucket start.
func downsampleDNS(list []store.DNSSample) []DNSPoint {
	if len(list) == 0 {
		return []DNSPoint{}
	}
	step := 1
	if len(list) > maxSeriesPoints {
		step = (len(list) + maxSeriesPoints - 1) / maxSeriesPoints
		nice := []int{2, 3, 4, 5, 6, 10, 12, 15, 20, 30, 60}
		for _, n := range nice {
			if n >= step {
				step = n
				break
			}
		}
	}
	out := make([]DNSPoint, 0, (len(list)+step-1)/step)
	for i := 0; i < len(list); i += step {
		end := i + step
		if end > len(list) {
			end = len(list)
		}
		chunk := list[i:end]
		pt := DNSPoint{TS: chunk[0].TS, OK: true}
		var durSum float64
		for _, s := range chunk {
			if !s.OK {
				pt.OK = false
			}
			durSum += s.DurationMS
		}
		pt.DurationMS = round2(durSum / float64(len(chunk)))
		out = append(out, pt)
	}
	return out
}

func round2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}

var _ = fmt.Sprintf
