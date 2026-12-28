// Package links implements the pure, deterministic LAN <-> Tailscale device
// association matcher. It has no I/O and no database access so every rule can
// be unit tested directly.
//
// A tailnet node is matched to at most one LAN device and a LAN device to at
// most one tailnet node. Evidence priority (strong before weak):
//
//  1. auto_cur_addr (strong): the peer's Tailscale CurAddr resolves to an
//     RFC1918 IPv4 address equal to a LAN device's current IP. This is direct
//     proof that tailscaled reaches the peer on the LAN.
//  2. auto_hostname (strong): normalized hostnames are equal. The tailnet side
//     considers both HostName and the first label of DNSName; the LAN side
//     uses hostname. Normalization lowercases, drops a domain/.local suffix,
//     and removes separators (whitespace, '-', '_', '.'). Meaningless names
//     (empty, pure digits, UUIDs, hex ids, "localhost", shorter than 4 chars)
//     are ignored. Ambiguous evidence (several equally good LAN candidates)
//     yields no match and is reported in Plan.Ambiguous.
//  3. auto_similar (weak): conservative — normalized names share a prefix or
//     suffix at a separator boundary and the shorter normalized name is at
//     least 6 characters long, with a unique LAN candidate.
//
// The LANtern host's own rows (Device.IsSelf: one LAN row and one tailnet
// row) are paired first with source "self" (strong, highest priority, ignoring
// manual/blocked) and never take part in any other matching.
//
// Gateways (is_gateway) are never linked. Manual links are fixed and block
// automatic reassignment of their endpoints; manually unlinked pairs
// (BlockedPair) are never auto-linked again.
package links

import (
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

// Match sources and confidence values (mirrors scanner link constants; kept
// here too so this package stays dependency-free).
const (
	SourceAutoCurAddr  = "auto_cur_addr"
	SourceAutoHostname = "auto_hostname"
	SourceAutoSimilar  = "auto_similar"
	// SourceSelf is the forced association between the LAN self row and the
	// Tailscale Self row (same host running LANtern).
	SourceSelf = "self"

	ConfidenceStrong = "strong"
	ConfidenceWeak   = "weak"
)

// Device is the subset of a device row relevant to association.
type Device struct {
	ID             int64
	Network        string // "lan" or "tailnet"
	IP             string
	MAC            string
	Hostname       string
	TailnetDNSName string
	CurAddr        string
	Online         bool
	IsGateway      bool
	IsSelf         bool
	LastSeen       int64
}

// ManualLink is an active user-chosen link (source = manual): both endpoints
// are pinned and never touched by the automatic matcher.
type ManualLink struct {
	LanDeviceID     int64
	TailnetDeviceID int64
}

// BlockedPair is a user "unlink": the exact pair must never be auto-linked.
type BlockedPair struct {
	LanDeviceID     int64
	TailnetDeviceID int64
}

// Match is one automatic association computed by Compute.
type Match struct {
	LanDeviceID     int64
	TailnetDeviceID int64
	Source          string
	Confidence      string
	Reason          string
}

// Ambiguous records a tailnet node that had several equally plausible LAN
// candidates for one evidence kind and was therefore left unlinked.
type Ambiguous struct {
	TailnetDeviceID int64
	Kind            string // cur_addr | hostname | similar
	CandidateIDs    []int64
	Reason          string
}

// Plan is the complete desired set of automatic links plus diagnostics.
type Plan struct {
	Matches   []Match
	Ambiguous []Ambiguous
}

// Compute returns the desired automatic links for the given devices, manual
// links and blocked pairs. It is deterministic: input order does not affect
// the result.
func Compute(devices []Device, manual []ManualLink, blocked []BlockedPair) Plan {
	var lans, tailnets []Device
	lanByID := map[int64]Device{}
	tnByID := map[int64]Device{}
	var selfLan, selfTN *Device
	for _, d := range devices {
		if d.ID <= 0 {
			continue
		}
		if d.Network == "tailnet" {
			tnByID[d.ID] = d
			// The self row is paired explicitly below and never competes in
			// the automatic matcher.
			if d.IsSelf {
				if selfTN == nil {
					cp := d
					selfTN = &cp
				}
				continue
			}
			tailnets = append(tailnets, d)
		} else {
			lanByID[d.ID] = d
			if d.IsSelf {
				if selfLan == nil {
					cp := d
					selfLan = &cp
				}
				continue
			}
			// Gateways (router/modem) are never association candidates.
			if !d.IsGateway {
				lans = append(lans, d)
			}
		}
	}
	sort.Slice(lans, func(i, j int) bool { return lans[i].ID < lans[j].ID })
	sort.Slice(tailnets, func(i, j int) bool { return tailnets[i].ID < tailnets[j].ID })

	takenLan := map[int64]bool{}
	takenTN := map[int64]bool{}
	plan := Plan{Matches: []Match{}}
	// --- Phase 0: forced self pair (highest priority; ignores manual/blocked
	// and never participates in other matching) ---
	if selfLan != nil && selfTN != nil {
		takenLan[selfLan.ID] = true
		takenTN[selfTN.ID] = true
		plan.Matches = append(plan.Matches, Match{
			LanDeviceID:     selfLan.ID,
			TailnetDeviceID: selfTN.ID,
			Source:          SourceSelf,
			Confidence:      ConfidenceStrong,
			Reason:          "LANtern 本机（同一主机）",
		})
	}
	for _, m := range manual {
		lanD, lok := lanByID[m.LanDeviceID]
		tnD, tok := tnByID[m.TailnetDeviceID]
		if !lok || !tok {
			continue
		}
		if lanD.IsSelf || tnD.IsSelf {
			continue // self endpoints are owned by the forced self pair
		}
		if takenLan[m.LanDeviceID] || takenTN[m.TailnetDeviceID] {
			continue
		}
		takenLan[m.LanDeviceID] = true
		takenTN[m.TailnetDeviceID] = true
	}
	blockedSet := map[[2]int64]bool{}
	for _, b := range blocked {
		blockedSet[[2]int64{b.LanDeviceID, b.TailnetDeviceID}] = true
	}

	// candidateFree reports whether the LAN device can still be linked to the
	// given tailnet node by the automatic matcher.
	candidateFree := func(lanID, tnID int64) bool {
		if takenLan[lanID] || takenTN[tnID] {
			return false
		}
		return !blockedSet[[2]int64{lanID, tnID}]
	}

	// pickBest narrows equally-scored LAN candidates by preference: a real
	// (non-random) OUI MAC first, then online, then most recently seen. It
	// returns the single winner, or ok=false when the tie remains (ambiguous).
	pickBest := func(cands []Device) (Device, bool) {
		if len(cands) == 0 {
			return Device{}, false
		}
		if len(cands) == 1 {
			return cands[0], true
		}
		real := make([]Device, 0, len(cands))
		for _, c := range cands {
			if !isRandomMAC(c.MAC) {
				real = append(real, c)
			}
		}
		if len(real) > 0 {
			cands = real
		}
		if len(cands) == 1 {
			return cands[0], true
		}
		online := make([]Device, 0, len(cands))
		for _, c := range cands {
			if c.Online {
				online = append(online, c)
			}
		}
		if len(online) > 0 {
			cands = online
		}
		if len(cands) == 1 {
			return cands[0], true
		}
		best := cands[0]
		tie := false
		for _, c := range cands[1:] {
			switch {
			case c.LastSeen > best.LastSeen:
				best = c
				tie = false
			case c.LastSeen == best.LastSeen:
				tie = true
			}
		}
		if tie {
			return Device{}, false
		}
		return best, true
	}

	// --- Phase 1: strong cur_addr_ip ---
	type edge struct {
		match Match
		// tie-break ordering for tailnet competition on one LAN device
		online   bool
		lastSeen int64
	}
	var phase []edge
	for _, tn := range tailnets {
		if takenTN[tn.ID] {
			continue
		}
		ip := LANIPFromCurAddr(tn.CurAddr)
		if ip == "" {
			continue
		}
		var cands []Device
		for _, lan := range lans {
			if lan.IP != ip || !candidateFree(lan.ID, tn.ID) {
				continue
			}
			cands = append(cands, lan)
		}
		if len(cands) == 0 {
			continue
		}
		best, ok := pickBest(cands)
		if !ok {
			plan.Ambiguous = append(plan.Ambiguous, Ambiguous{
				TailnetDeviceID: tn.ID, Kind: SourceAutoCurAddr, CandidateIDs: deviceIDs(cands),
				Reason: fmt.Sprintf("多个局域网设备使用同一 IP %s，无法唯一确定", ip),
			})
			continue
		}
		phase = append(phase, edge{
			match: Match{
				LanDeviceID: best.ID, TailnetDeviceID: tn.ID,
				Source: SourceAutoCurAddr, Confidence: ConfidenceStrong,
				Reason: fmt.Sprintf("Tailscale 直连地址 %s 与局域网 IP 一致", ip),
			},
			online:   tn.Online,
			lastSeen: tn.LastSeen,
		})
	}
	// Greedy: strongest evidence first, then the more recently seen online
	// tailnet node wins a contested LAN device.
	sort.SliceStable(phase, func(i, j int) bool {
		a, b := phase[i], phase[j]
		if a.online != b.online {
			return a.online
		}
		if a.lastSeen != b.lastSeen {
			return a.lastSeen > b.lastSeen
		}
		if a.match.LanDeviceID != b.match.LanDeviceID {
			return a.match.LanDeviceID < b.match.LanDeviceID
		}
		return a.match.TailnetDeviceID < b.match.TailnetDeviceID
	})
	for _, e := range phase {
		if !candidateFree(e.match.LanDeviceID, e.match.TailnetDeviceID) {
			continue
		}
		takenLan[e.match.LanDeviceID] = true
		takenTN[e.match.TailnetDeviceID] = true
		plan.Matches = append(plan.Matches, e.match)
	}

	// --- Phase 2: strong hostname ---
	ambiguousTN := map[int64]bool{}
	runHostnamePhase := func(similar bool) {
		source, confidence := SourceAutoHostname, ConfidenceStrong
		kind := SourceAutoHostname
		if similar {
			source, confidence = SourceAutoSimilar, ConfidenceWeak
			kind = SourceAutoSimilar
		}
		var edges []edge
		for _, tn := range tailnets {
			if takenTN[tn.ID] || ambiguousTN[tn.ID] {
				continue
			}
			tnNames := tailnetNames(tn)
			if len(tnNames) == 0 {
				continue
			}
			type cand struct {
				lan   Device
				label string
			}
			var cands []cand
			seen := map[int64]bool{}
			for _, lan := range lans {
				if seen[lan.ID] || !candidateFree(lan.ID, tn.ID) {
					continue
				}
				lanNames := lanNames(lan)
				if len(lanNames) == 0 {
					continue
				}
				label, ok := matchNames(tnNames, lanNames, similar)
				if !ok {
					continue
				}
				seen[lan.ID] = true
				cands = append(cands, cand{lan: lan, label: label})
			}
			if len(cands) == 0 {
				continue
			}
			devices := make([]Device, len(cands))
			for i, c := range cands {
				devices[i] = c.lan
			}
			best, ok := pickBest(devices)
			if !ok {
				ambiguousTN[tn.ID] = true
				plan.Ambiguous = append(plan.Ambiguous, Ambiguous{
					TailnetDeviceID: tn.ID, Kind: kind, CandidateIDs: deviceIDs(devices),
					Reason: "多个局域网设备主机名相同且无法区分（在线/真实 MAC/最近在线均相同）",
				})
				continue
			}
			label := ""
			for _, c := range cands {
				if c.lan.ID == best.ID {
					label = c.label
				}
			}
			note := ""
			if len(cands) > 1 {
				note = "；同名候选中优先在线/真实 MAC 设备"
			}
			var reason string
			if similar {
				longer := label
				reason = fmt.Sprintf("主机名相似（%s）%s", longer, note)
			} else {
				reason = fmt.Sprintf("主机名一致（%s）%s", label, note)
			}
			edges = append(edges, edge{
				match: Match{
					LanDeviceID: best.ID, TailnetDeviceID: tn.ID,
					Source: source, Confidence: confidence, Reason: reason,
				},
				online:   tn.Online,
				lastSeen: tn.LastSeen,
			})
		}
		sort.SliceStable(edges, func(i, j int) bool {
			a, b := edges[i], edges[j]
			if a.online != b.online {
				return a.online
			}
			if a.lastSeen != b.lastSeen {
				return a.lastSeen > b.lastSeen
			}
			if a.match.LanDeviceID != b.match.LanDeviceID {
				return a.match.LanDeviceID < b.match.LanDeviceID
			}
			return a.match.TailnetDeviceID < b.match.TailnetDeviceID
		})
		for _, e := range edges {
			if !candidateFree(e.match.LanDeviceID, e.match.TailnetDeviceID) {
				continue
			}
			takenLan[e.match.LanDeviceID] = true
			takenTN[e.match.TailnetDeviceID] = true
			plan.Matches = append(plan.Matches, e.match)
		}
	}
	runHostnamePhase(false)
	runHostnamePhase(true)

	sort.Slice(plan.Matches, func(i, j int) bool {
		if plan.Matches[i].LanDeviceID != plan.Matches[j].LanDeviceID {
			return plan.Matches[i].LanDeviceID < plan.Matches[j].LanDeviceID
		}
		return plan.Matches[i].TailnetDeviceID < plan.Matches[j].TailnetDeviceID
	})
	return plan
}

func deviceIDs(devs []Device) []int64 {
	out := make([]int64, len(devs))
	for i, d := range devs {
		out[i] = d.ID
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

var (
	rfc1918 = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
	}
	cgnat = netip.MustParsePrefix("100.64.0.0/10")
)

// IsLANIP reports whether addr is an RFC1918 private IPv4 address. Tailscale
// CGNAT addresses (100.64.0.0/10), loopback, link-local and public addresses
// are rejected.
func IsLANIP(addr netip.Addr) bool {
	if !addr.IsValid() || !addr.Is4() {
		return false
	}
	if cgnat.Contains(addr) {
		return false
	}
	for _, p := range rfc1918 {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// LANIPFromCurAddr extracts the RFC1918 IPv4 host from a Tailscale CurAddr
// such as "192.168.1.49:41641" (or a bare IP). It returns "" when CurAddr is
// empty, a relay address, a CGNAT/public IP, or unparseable.
func LANIPFromCurAddr(curAddr string) string {
	raw := strings.TrimSpace(curAddr)
	if raw == "" {
		return ""
	}
	host := raw
	if h, port, err := net.SplitHostPort(raw); err == nil {
		// CurAddr always carries a numeric port; reject garbage hosts:ports.
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 0 || n > 65535 {
			return ""
		}
		host = h
	}
	host = strings.Trim(host, "[]")
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	if !IsLANIP(addr) {
		return ""
	}
	return addr.String()
}

func isRandomMAC(mac string) bool {
	// Locally administered bit (U/L) of the first octet: randomized/private
	// MACs (phones) have it set. Mirrors scanner.IsLocallyAdministered without
	// importing the scanner package.
	m := strings.ToLower(strings.TrimSpace(mac))
	if len(m) < 2 {
		return false
	}
	b := hexNibble(m[0])<<4 | hexNibble(m[1])
	return b&0x02 != 0
}

func hexNibble(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10
	}
	return 0
}

// nameInfo is one usable hostname: its normalized form, the tokens used for
// separator-boundary comparisons, and a display form for reasons.
type nameInfo struct {
	norm   string
	tokens []string
	label  string // display label (lowercased, separators preserved)
}

// normalizeName returns the normalized hostname: lowercased, the part before
// the first '.' (drops .local and domain suffixes), with whitespace and
// '-', '_', '.' removed.
func normalizeName(raw string) string {
	label := bareName(raw)
	if label == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range label {
		switch r {
		case ' ', '\t', '\n', '\r', '-', '_', '.', ':':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// bareName lowercases raw, trims trailing dots, and keeps the first label
// before any '.'.
func bareName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimRight(s, ".")
	if i := strings.IndexByte(s, '.'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func nameTokens(label string) []string {
	return strings.FieldsFunc(label, func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '\r', '-', '_', '.', ':':
			return true
		}
		return false
	})
}

// HostnameUsable reports whether the normalized hostname carries identifying
// information: at least 4 characters and not a UUID, pure number, hex id or
// "localhost".
func HostnameUsable(norm string) bool {
	if len(norm) < 4 || norm == "localhost" {
		return false
	}
	allDigits := true
	allHex := true
	for _, r := range norm {
		if r < '0' || r > '9' {
			allDigits = false
		}
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			allHex = false
		}
	}
	if allDigits {
		return false
	}
	if allHex && len(norm) >= 12 {
		// UUIDs (32 hex chars, hyphen-less) and 12+ hex identifiers (e.g. MACs
		// or generated device ids) are not meaningful hostnames.
		return false
	}
	return true
}

func makeNameInfo(raw string) (nameInfo, bool) {
	label := bareName(raw)
	norm := normalizeName(raw)
	if label == "" || !HostnameUsable(norm) {
		return nameInfo{}, false
	}
	// Strip a trailing ".local"/domain from the display label too.
	label = strings.TrimRight(strings.TrimSpace(strings.ToLower(raw)), ".")
	if i := strings.IndexByte(label, '.'); i >= 0 {
		label = label[:i]
	}
	label = strings.TrimSpace(label)
	tokens := nameTokens(label)
	if len(tokens) == 0 {
		tokens = []string{norm}
	}
	return nameInfo{norm: norm, tokens: tokens, label: label}, true
}

// LANNames returns the usable normalized hostname infos for a LAN device
// (only its hostname field).
func lanNames(d Device) []nameInfo {
	if info, ok := makeNameInfo(d.Hostname); ok {
		return []nameInfo{info}
	}
	return nil
}

// TailnetNames returns the usable normalized name infos for a tailnet node:
// its HostName and the first label of its MagicDNS name.
func tailnetNames(d Device) []nameInfo {
	out := []nameInfo{}
	seen := map[string]bool{}
	for _, raw := range []string{d.Hostname, d.TailnetDNSName} {
		info, ok := makeNameInfo(raw)
		if !ok || seen[info.norm] {
			continue
		}
		seen[info.norm] = true
		out = append(out, info)
	}
	return out
}

// matchNames checks whether a tailnet name matches a LAN name. In exact mode
// normalized forms must be equal; in similar mode the shorter normalized
// name must be at least 6 chars and one token sequence must be a prefix or
// suffix of the other at a separator boundary. It returns the display label
// of the matched LAN name.
func matchNames(tnNames, lanNames []nameInfo, similar bool) (string, bool) {
	for _, ln := range lanNames {
		for _, tn := range tnNames {
			if !similar {
				if tn.norm == ln.norm {
					return ln.label, true
				}
				continue
			}
			if tn.norm == ln.norm {
				continue // exact is handled by the hostname phase
			}
			if similarTokens(tn, ln) {
				return ln.label, true
			}
		}
	}
	return "", false
}

// similarTokens reports whether a is a token-boundary prefix or suffix of b
// (or vice versa) and the shorter normalized name is at least 6 characters.
func similarTokens(a, b nameInfo) bool {
	shorter, longer := a, b
	if len(a.norm) > len(b.norm) {
		shorter, longer = b, a
	}
	if len(shorter.norm) < 6 {
		return false
	}
	return tokenPrefix(shorter.tokens, longer.tokens) || tokenSuffix(shorter.tokens, longer.tokens)
}

func tokenPrefix(short, long []string) bool {
	if len(short) == 0 || len(short) >= len(long) {
		return false
	}
	for i := range short {
		if short[i] != long[i] {
			return false
		}
	}
	return true
}

func tokenSuffix(short, long []string) bool {
	if len(short) == 0 || len(short) >= len(long) {
		return false
	}
	off := len(long) - len(short)
	for i := range short {
		if short[i] != long[off+i] {
			return false
		}
	}
	return true
}

// NormalizeName exposes the hostname normalization for tests and diagnostics.
func NormalizeName(raw string) string { return normalizeName(raw) }

// SimilarNames reports whether two raw hostnames satisfy the weak similarity
// rule (used for tests/diagnostics).
func SimilarNames(a, b string) bool {
	ia, oka := makeNameInfo(a)
	ib, okb := makeNameInfo(b)
	if !oka || !okb {
		return false
	}
	if ia.norm == ib.norm {
		return false
	}
	return similarTokens(ia, ib)
}
