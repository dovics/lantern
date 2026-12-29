package monitor

import (
	"context"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// enrichDevices runs the discovery-only identification pass:
//  1. reverse DNS PTR (router first, system fallback) and NetBIOS NBSTAT for
//     the known device IPs to recover hostnames;
//  2. a lightweight TCP port fingerprint and header-only HTTP probe;
//  3. re-classify every device with the merged evidence (hostname, hint,
//     vendor, model, services, open ports, HTTP hints) and persist the result.
//
// It is called only at the end of a discovery scan (startup/manual), never
// from the periodic liveness probe round. Tailnet devices are skipped: they
// are not on the LAN (100.64.0.0/10 peers are reached through tailscaled, not
// ARP/ICMP), so no TCP/HTTP/mDNS probing is done for them; their type comes
// from the Tailscale OS/hostname heuristic (InferTailnetType). Credentials are
// never submitted and redirects/bodies are not followed beyond 1 KiB.
func (s *Service) enrichDevices(ctx context.Context) {
	devices, err := s.opts.Store.ListDevices(ctx)
	if err != nil {
		s.log.Warn("enrich: list devices failed", "err", err)
		return
	}
	// Targets: known devices on our subnet, excluding ourselves.
	var (
		needName  []string
		fpTargets []string
	)
	seenIP := map[string]bool{}
	for _, d := range devices {
		if d.IsTailnet() || d.IsSelf || d.IP == "" || d.IP == s.opts.Iface.IP || !s.ipInSubnet(d.IP) || seenIP[d.IP] {
			continue
		}
		seenIP[d.IP] = true
		fpTargets = append(fpTargets, d.IP)
		if d.Hostname == "" {
			needName = append(needName, d.IP)
		}
	}
	if len(fpTargets) == 0 {
		return
	}

	// Resolve the effective fingerprint port list right before the scan so a
	// changed setting ("fingerprint_ports") applies without a restart.
	ports := s.effectiveFingerprintPorts(ctx)
	fp := *s.fp
	fp.Ports = ports

	// Run the three lookups concurrently; each is individually bounded.
	var (
		ptr map[string]string
		nb  map[string]string
		fps []scanner.FingerprintResult
		wg  sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		if len(needName) > 0 {
			ptr = s.rdns.LookupPTRMany(ctx, needName)
		}
	}()
	go func() {
		defer wg.Done()
		if len(needName) > 0 {
			nb = scanner.NetBIOSLookupMany(ctx, needName, 400*time.Millisecond)
		}
	}()
	go func() {
		defer wg.Done()
		fps = fp.FingerprintMany(ctx, fpTargets)
	}()
	wg.Wait()

	fpByIP := make(map[string]scanner.FingerprintResult, len(fps))
	for _, r := range fps {
		fpByIP[r.IP] = r
	}

	for _, d := range devices {
		if d.IsTailnet() || d.IsSelf || d.IP == "" || d.IP == s.opts.Iface.IP || !s.ipInSubnet(d.IP) {
			continue
		}
		hostname := d.Hostname
		hint := ""
		if hostname == "" {
			switch {
			case ptr[d.IP] != "":
				hostname = ptr[d.IP]
			case nb[d.IP] != "":
				hostname = nb[d.IP]
			}
		} else if ptr[d.IP] != "" && !equalFoldHost(ptr[d.IP], hostname) {
			hint = ptr[d.IP]
		} else if nb[d.IP] != "" && !equalFoldHost(nb[d.IP], hostname) {
			hint = nb[d.IP]
		}
		fpRes := fpByIP[d.IP]
		httpTitle, httpServer, httpPort := pickHTTPHint(fpRes.HTTP)
		openPorts := fpRes.OpenPorts
		// Persist an empty result too if fingerprinting ran but found nothing,
		// so stale ports from a previous scan do not linger.
		if openPorts == nil {
			openPorts = []int{}
		}
		cls := scanner.Classify(scanner.ClassifyInput{
			MAC: d.MAC, Gateway: d.IsGateway || d.IP == s.opts.Iface.Gateway,
			Hostname: hostname, HostnameHint: hint, Vendor: d.Vendor, Model: d.Model,
			Services: d.Services, OpenPorts: openPorts, HTTP: fpRes.HTTP,
		})
		if err := s.opts.Store.UpdateDeviceIdentity(ctx, d.ID, store.DeviceIdentity{
			Hostname: hostname, Type: cls.Type, TypeReason: cls.Reason,
			TypeConfidence: cls.Confidence, OpenPorts: openPorts,
			ResetHTTP: true,
			HTTPTitle: httpTitle, HTTPServer: httpServer, HTTPPort: httpPort,
			PortsScannedAt: time.Now().Unix(),
		}); err != nil {
			s.log.Debug("enrich: update identity failed", "mac", d.MAC, "err", err)
			continue
		}
		if cls.Type != d.Type || hostname != d.Hostname || cls.Reason != d.TypeReason {
			s.log.Info("device classified", "ip", d.IP, "mac", d.MAC,
				"type", cls.Type, "reason", cls.Reason, "ports", openPorts)
		}
		if cls.Type != d.Type || hostname != d.Hostname || cls.Reason != d.TypeReason {
			if updated, gerr := s.opts.Store.GetDevice(ctx, d.ID); gerr == nil {
				s.broadcastDeviceEvent(updated, "classified")
			}
		}
	}
	// Hostnames learned by reverse DNS / NetBIOS can create or remove
	// hostname-based associations; recompute under ingestMu (enrichDevices is
	// called from runScan, which does not hold ingestMu).
	s.ingestMu.Lock()
	if err := s.recomputeLinksLocked(ctx); err != nil {
		s.log.Warn("recompute device links after enrich failed", "err", err)
	}
	if err := s.recomputeMergesLocked(ctx); err != nil {
		s.log.Warn("recompute device merges after enrich failed", "err", err)
	}
	s.ingestMu.Unlock()
}

// pickHTTPHint chooses the most informative HTTP hint (preferring a port with
// a title or server, then lowest port) for the service catalog columns.
func pickHTTPHint(hints []scanner.HTTPHint) (title, server string, port int) {
	best := -1
	for _, h := range hints {
		score := 0
		if h.Title != "" {
			score += 2
		}
		if h.Server != "" {
			score++
		}
		if best < 0 || score > best {
			best = score
			title, server, port = h.Title, h.Server, h.Port
		}
	}
	return title, server, port
}

func equalFoldHost(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// ipList returns the non-empty keys of a set.
func ipList(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for ip := range set {
		if ip != "" {
			out = append(out, ip)
		}
	}
	return out
}
