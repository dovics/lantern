package scanner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	probing "github.com/prometheus-community/pro-bing"
	"golang.org/x/net/icmp"
)

// ProbeResult is the outcome of a single liveness probe against one host.
type ProbeResult struct {
	IP        string        `json:"ip"`
	Online    bool          `json:"online"`
	Method    string        `json:"method"` // "icmp" | "tcp" | "arp"
	RTT       time.Duration `json:"rtt"`
	CheckedAt time.Time     `json:"checked_at"`
	// Err is non-nil only for transport errors (not for "no reply").
	Err error `json:"-"`
}

// Prober checks whether a single host is reachable.
type Prober interface {
	Probe(ctx context.Context, ip string) (ProbeResult, error)
}

// DefaultTCPProbePorts are the fallback TCP ports tried for hosts that do not
// answer ICMP: HTTP, HTTPS, SSH, SMB and Apple lockdown (iPhone/iPad).
var DefaultTCPProbePorts = []int{80, 443, 22, 445, 62078}

// ParseTCPPorts parses a comma-separated list of TCP ports ("80,443,22").
func ParseTCPPorts(raw string) ([]int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var out []int
	seen := map[int]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil || n <= 0 || n > 65535 {
			return nil, fmt.Errorf("scanner: invalid TCP probe port %q", part)
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, nil
}

// --- raw ICMP ---

// ICMPProber sends a single raw ICMP echo request (privileged mode via
// pro-bing; requires CAP_NET_RAW / root). Unprivileged datagram ICMP is not
// used because Phase 0 found ping_group_range disallows it.
type ICMPProber struct {
	// Timeout is the maximum wait for a reply. Default 1s.
	Timeout time.Duration
}

// NewICMPProber returns an ICMP prober with the default 1s timeout.
func NewICMPProber() *ICMPProber { return &ICMPProber{Timeout: time.Second} }

// CheckCapability verifies that a raw ICMP socket can be opened. It does not
// send any packets.
func (p *ICMPProber) CheckCapability() error {
	c, err := icmp.ListenPacket("ip4:icmp", "0.0.0.0")
	if err != nil {
		return fmt.Errorf("%w: raw ICMP socket: %v", ErrCapabilityUnavailable, err)
	}
	_ = c.Close()
	return nil
}

// Probe sends one ICMP echo request to ip. A host that does not reply returns
// (ProbeResult{Online:false}, nil); a socket/permission error returns an error.
func (p *ICMPProber) Probe(ctx context.Context, ip string) (ProbeResult, error) {
	res := ProbeResult{IP: ip, CheckedAt: time.Now()}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = time.Second
	}
	pinger, err := probing.NewPinger(ip)
	if err != nil {
		return res, fmt.Errorf("scanner: icmp pinger: %w", err)
	}
	pinger.SetNetwork("ip4")
	pinger.SetPrivileged(true)
	pinger.SetLogger(probing.NoopLogger{})
	pinger.Count = 1
	pinger.Interval = timeout
	pinger.Timeout = timeout
	pinger.RecordRtts = false
	pinger.RecordTTLs = false
	pinger.Size = 24

	// Bound the run with a context slightly beyond the timeout so a stuck
	// socket cannot hang the probe round.
	runCtx, cancel := context.WithTimeout(ctx, timeout+250*time.Millisecond)
	defer cancel()
	if err := pinger.RunWithContext(runCtx); err != nil {
		if isPermissionError(err) {
			return res, fmt.Errorf("%w: icmp probe: %v", ErrCapabilityUnavailable, err)
		}
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		// Other errors (for example a transient send failure) are treated as
		// "no reply" unless they clearly indicate a missing capability.
		return res, nil
	}
	stats := pinger.Statistics()
	res.CheckedAt = time.Now()
	if stats != nil && stats.PacketsRecv > 0 {
		res.Online = true
		res.Method = "icmp"
		res.RTT = stats.AvgRtt
	}
	return res, nil
}

func isPermissionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errPermissionSentinel) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "operation not permitted") || strings.Contains(s, "permission denied") || strings.Contains(s, "socket: permission")
}

var errPermissionSentinel = errors.New("permission")

// --- TCP fallback ---

// TCPProber checks reachability by attempting TCP connections to a small set
// of common ports (in parallel per host). It works for hosts that drop ICMP
// and needs no special capabilities.
type TCPProber struct {
	Ports   []int
	Timeout time.Duration
}

// NewTCPProber returns a TCP fallback prober. An empty ports slice uses
// DefaultTCPProbePorts. Timeout defaults to 500ms.
func NewTCPProber(ports []int) *TCPProber {
	if len(ports) == 0 {
		ports = DefaultTCPProbePorts
	}
	return &TCPProber{Ports: ports, Timeout: 500 * time.Millisecond}
}

// Probe dials every configured port concurrently and returns Online=true if
// any connection succeeds.
func (p *TCPProber) Probe(ctx context.Context, ip string) (ProbeResult, error) {
	res := ProbeResult{IP: ip, CheckedAt: time.Now()}
	ports := p.Ports
	if len(ports) == 0 {
		return res, nil
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 500 * time.Millisecond
	}
	type attempt struct {
		port int
		ok   bool
		rtt  time.Duration
	}
	results := make(chan attempt, len(ports))
	probeCtx, cancel := context.WithTimeout(ctx, timeout+100*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	for _, port := range ports {
		wg.Add(1)
		go func(port int) {
			defer wg.Done()
			start := time.Now()
			d := net.Dialer{Timeout: timeout}
			conn, err := d.DialContext(probeCtx, "tcp4", net.JoinHostPort(ip, strconv.Itoa(port)))
			if err != nil {
				results <- attempt{port: port}
				return
			}
			_ = conn.Close()
			results <- attempt{port: port, ok: true, rtt: time.Since(start)}
		}(port)
	}
	wg.Wait()
	close(results)
	for a := range results {
		if a.ok {
			res.Online = true
			res.Method = "tcp"
			if res.RTT == 0 || a.rtt < res.RTT {
				res.RTT = a.rtt
			}
		}
	}
	res.CheckedAt = time.Now()
	return res, nil
}

// --- combined prober ---

// MultiProber tries ICMP first, then (when the host does not answer ICMP) TCP
// fallback ports. Both can be nil in degraded mode.
type MultiProber struct {
	ICMP *ICMPProber
	TCP  *TCPProber
}

// Probe runs ICMP, then TCP fallback. When neither prober is configured it
// returns Online=false with Method="none".
func (m *MultiProber) Probe(ctx context.Context, ip string) (ProbeResult, error) {
	var firstErr error
	if m.ICMP != nil {
		res, err := m.ICMP.Probe(ctx, ip)
		if err != nil {
			firstErr = err
		} else if res.Online {
			return res, nil
		}
	}
	if m.TCP != nil && ctx.Err() == nil {
		res, err := m.TCP.Probe(ctx, ip)
		if err == nil && res.Online {
			return res, nil
		}
	}
	return ProbeResult{IP: ip, Online: false, CheckedAt: time.Now()}, firstErr
}
