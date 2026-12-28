// Package merge implements the pure, deterministic duplicate-LAN-device
// matcher for Apple "private Wi-Fi address" (randomized MAC) duplicates. It
// has no I/O and no database access so every rule can be unit tested directly.
//
// Every physical device that rotates its MAC appears in the devices table as
// several rows (one per MAC); this package computes which rows belong to the
// same device. Rows themselves are never deleted or rewritten.
//
// Scope: LAN devices only, gateways (is_gateway) never participate. A pair is
// eligible only when at least one side has a locally administered (random)
// MAC and at least one side is an Apple device (vendor "Apple", an Apple mDNS
// service such as companion-link/raop/airplay/asquic, or an Apple model id
// such as J617AP/Mac14,2). Two real-OUI MACs are never auto-merged.
//
// Evidence between two eligible devices, best first:
//
//  1. auto_model_hostname    (strong): meaningful models equal AND usable
//     normalized hostnames equal.
//  2. auto_hostname_services (strong): usable normalized hostnames equal AND
//     the service sets intersect (and the models do not both have meaningful
//     but different values).
//  3. auto_model_services    (weak): meaningful models equal AND the service
//     sets intersect (hostnames missing or different).
//  4. auto_hostname          (weak): usable normalized hostnames equal with no
//     conflicting model and no shared service.
//
// A meaningful model is non-empty, contains a letter, and is not a router or
// placeholder model ("0,1,2", "Huawei EchoLife Series", ...). Usable hostnames
// follow links.HostnameUsable (length >= 4, not a UUID/hex id/pure number).
// When BOTH sides have meaningful models and they differ, the pair is rejected
// outright (same name, different hardware model).
//
// Assignment strategy:
//   - Manual merges form fixed star groups (primary <- secondaries). Manual
//     secondaries are locked; a manual group's primary (and its members) act
//     as one core that automatic followers may still join.
//   - Every other random-MAC device is matched against cores = real-OUI LAN
//     devices (and manual groups). For each random device the best evidence
//     priority decides; if several distinct cores tie at that priority the
//     device is ambiguous and is NOT merged (Plan.Ambiguous). A unique match
//     attaches the random device to that core; a core may have many
//     secondaries (a device that rotated its MAC several times).
//   - Random-only clusters (no real MAC seen yet) are merged only on strong
//     evidence, and only when every follower has a single top-priority
//     neighbor that is the group's hub; anything else is left unmerged.
//   - Manually unlinked (blocked) pairs are never auto-merged, in either
//     orientation.
package merge

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/dovics/lantern/internal/links"
)

// Merge sources and confidence values (mirrors scanner.MergeSource* constants;
// kept here so this package stays independent of the scanner store types).
const (
	SourceAutoModelHostname    = "auto_model_hostname"
	SourceAutoHostnameServices = "auto_hostname_services"
	SourceAutoModelServices    = "auto_model_services"
	SourceAutoHostname         = "auto_hostname"
	SourceManual               = "manual"

	ConfidenceStrong = "strong"
	ConfidenceWeak   = "weak"
)

// Evidence priority ranks (lower is stronger).
const (
	rankModelHostname    = 1
	rankHostnameServices = 2
	rankModelServices    = 3
	rankAutoHostname     = 4
)

// Device is the subset of a device row relevant to duplicate detection.
type Device struct {
	ID        int64
	Network   string // "lan" or "tailnet"
	IP        string
	MAC       string
	Hostname  string
	Name      string
	Vendor    string
	Model     string
	Services  []string
	Online    bool
	IsGateway bool
	// IsSelf marks the LANtern host's own record: never a core, candidate or
	// member of any merge group.
	IsSelf    bool
	FirstSeen int64
	LastSeen  int64
}

// ManualMerge is an active user-chosen merge (source = manual): merged is
// pinned under primary and never touched by the automatic matcher.
type ManualMerge struct {
	PrimaryDeviceID int64
	MergedDeviceID  int64
}

// BlockedPair is a user "unlink": the unordered pair must never be merged
// automatically.
type BlockedPair struct {
	DeviceA int64
	DeviceB int64
}

// Match is one automatic merge computed by Compute.
type Match struct {
	PrimaryDeviceID int64
	MergedDeviceID  int64
	Source          string
	Confidence      string
	Reason          string
}

// Ambiguous records a random-MAC device that had several equally plausible
// candidate cores and was therefore left unmerged.
type Ambiguous struct {
	DeviceID     int64
	Kind         string // evidence source of the tie
	CandidateIDs []int64
	Reason       string
}

// Plan is the complete desired set of automatic merges plus diagnostics.
type Plan struct {
	Merges    []Match
	Ambiguous []Ambiguous
}

// appleModelRE matches Apple hardware model identifiers reported via mDNS
// (J617AP, J407AP, Mac14,2, iPhone15,2, iPad13,4, Watch7,1, AppleTV11,1, ...).
var appleModelRE = regexp.MustCompile(`^(j[0-9]{3}ap|mac[0-9]+,[0-9]+|imac[0-9]+,[0-9]+|iphone[0-9]+,[0-9]+|ipad[0-9]+,[0-9]+|ipod[0-9]+,[0-9]+|watch[0-9]+,[0-9]+|audioaccessory[0-9]+,[0-9]+|apple[a-z0-9,]*|macbook[a-z0-9,]*|homepod[a-z0-9,]*)$`)

// routerModelWords are model substrings that identify routers/placeholders and
// never count as meaningful Apple model evidence.
var routerModelWords = []string{
	"router", "gateway", "echolife", "internetgateway", "hg8", "hs8", "光猫", "路由", "unknown", "none", "n/a", "-",
}

// screenModelRE matches screen-resolution style placeholder models such as
// "1920x1080" or "1080x2400" reported by some phones/TVs; they are not a
// hardware model identity.
var screenModelRE = regexp.MustCompile(`^[0-9]+x[0-9]+$`)

// appleServices are mDNS service labels that only Apple devices advertise.
var appleServices = map[string]bool{
	"companion-link":      true,
	"raop":                true,
	"airplay":             true,
	"asquic":              true,
	"rdlink":              true,
	"apple-mobile-device": true,
}

// nonEvidenceServices never count as a shared-service signal.
var nonEvidenceServices = map[string]bool{
	"tailscale": true,
}

// IsRandomMAC reports whether mac is a locally administered (randomized) MAC
// (U/L bit of the first octet set). Mirrors scanner.IsLocallyAdministered.
func IsRandomMAC(mac string) bool {
	m, err := normalizeMAC(mac)
	if err != nil || len(m) < 2 {
		return false
	}
	b := hexNibble(m[0])<<4 | hexNibble(m[1])
	return b&0x02 != 0
}

func normalizeMAC(raw string) (string, error) {
	clean := strings.NewReplacer(":", "", "-", "", ".", "", " ", "").Replace(strings.ToLower(strings.TrimSpace(raw)))
	if len(clean) != 12 {
		return "", fmt.Errorf("invalid MAC")
	}
	for _, r := range clean {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return "", fmt.Errorf("invalid MAC")
		}
	}
	return clean, nil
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

// NormalizeModel lowercases and trims a model string.
func NormalizeModel(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// ModelMeaningful reports whether a model string carries identifying
// information: non-empty, contains a letter, and is not a router/placeholder
// value such as "0,1,2" or "Huawei EchoLife Series".
func ModelMeaningful(raw string) bool {
	m := NormalizeModel(raw)
	if m == "" {
		return false
	}
	hasLetter := false
	for _, r := range m {
		if r >= 'a' && r <= 'z' {
			hasLetter = true
			break
		}
	}
	if !hasLetter {
		return false
	}
	for _, w := range routerModelWords {
		if strings.Contains(m, w) {
			return false
		}
	}
	if screenModelRE.MatchString(m) {
		return false
	}
	return true
}

// IsAppleModel reports whether a model string looks like an Apple hardware
// model identifier.
func IsAppleModel(raw string) bool {
	if !ModelMeaningful(raw) {
		return false
	}
	return appleModelRE.MatchString(NormalizeModel(raw))
}

// NormalizeHostname returns the usable normalized hostname, or "" when the
// hostname is missing or meaningless (reuses the links package rules).
func NormalizeHostname(raw string) string {
	norm := links.NormalizeName(raw)
	if !links.HostnameUsable(norm) {
		return ""
	}
	return norm
}

func normalizedServices(d Device) map[string]bool {
	out := map[string]bool{}
	for _, s := range d.Services {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" || nonEvidenceServices[s] {
			continue
		}
		out[s] = true
	}
	return out
}

func isAppleVendor(v string) bool {
	return strings.Contains(strings.ToLower(v), "apple")
}

// IsAppleDevice reports whether the device carries Apple evidence: vendor
// Apple, an Apple-only mDNS service, or an Apple model id.
func IsAppleDevice(d Device) bool {
	if isAppleVendor(d.Vendor) {
		return true
	}
	if IsAppleModel(d.Model) {
		return true
	}
	for s := range normalizedServices(d) {
		if appleServices[s] {
			return true
		}
	}
	return false
}

// SharedServices returns the sorted service labels advertised by both devices
// (excluding non-evidence labels such as "tailscale").
func SharedServices(a, b Device) []string {
	sa := normalizedServices(a)
	sb := normalizedServices(b)
	out := []string{}
	for s := range sa {
		if sb[s] {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// Evidence is the outcome of comparing two devices.
type Evidence struct {
	OK         bool
	Source     string
	Confidence string
	Rank       int
	Reason     string
}

// Evaluate compares two devices and returns the merge evidence between them.
// It checks eligibility (LAN, non-gateway, distinct, at least one random MAC,
// at least one Apple) and applies the hostname/model/services rules.
func Evaluate(a, b Device) Evidence {
	if a.ID <= 0 || b.ID <= 0 || a.ID == b.ID {
		return Evidence{}
	}
	if a.IsGateway || b.IsGateway || a.IsSelf || b.IsSelf {
		return Evidence{}
	}
	if a.Network == "tailnet" || b.Network == "tailnet" {
		return Evidence{}
	}
	aRand, bRand := IsRandomMAC(a.MAC), IsRandomMAC(b.MAC)
	if !aRand && !bRand {
		return Evidence{} // two real-OUI MACs are never auto-merged
	}
	if !IsAppleDevice(a) && !IsAppleDevice(b) {
		return Evidence{}
	}
	aHost, bHost := NormalizeHostname(a.Hostname), NormalizeHostname(b.Hostname)
	aModel, bModel := NormalizeModel(a.Model), NormalizeModel(b.Model)
	aModelOK, bModelOK := ModelMeaningful(a.Model), ModelMeaningful(b.Model)
	shared := SharedServices(a, b)
	hostnameEq := aHost != "" && aHost == bHost
	sameModel := aModelOK && bModelOK && aModel == bModel

	displayModel := strings.TrimSpace(a.Model)
	if displayModel == "" {
		displayModel = strings.TrimSpace(b.Model)
	}
	displayHost := strings.TrimSpace(a.Hostname)
	if displayHost == "" {
		displayHost = strings.TrimSpace(b.Hostname)
	}

	if hostnameEq {
		if aModelOK && bModelOK && aModel != bModel {
			// Same hostname but both sides have meaningful and different
			// models: conflicting hardware identity, never merge.
			return Evidence{}
		}
		if sameModel {
			return Evidence{
				OK: true, Source: SourceAutoModelHostname, Confidence: ConfidenceStrong, Rank: rankModelHostname,
				Reason: fmt.Sprintf("相同型号 %s 与主机名 %s", displayModel, displayHost),
			}
		}
		if len(shared) > 0 {
			return Evidence{
				OK: true, Source: SourceAutoHostnameServices, Confidence: ConfidenceStrong, Rank: rankHostnameServices,
				Reason: fmt.Sprintf("主机名一致（%s）且共享服务 %s", displayHost, strings.Join(shared, ",")),
			}
		}
		return Evidence{
			OK: true, Source: SourceAutoHostname, Confidence: ConfidenceWeak, Rank: rankAutoHostname,
			Reason: fmt.Sprintf("主机名一致（%s）", displayHost),
		}
	}
	// Hostnames missing or different: only a shared meaningful model plus a
	// shared service is evidence.
	if sameModel && len(shared) > 0 {
		return Evidence{
			OK: true, Source: SourceAutoModelServices, Confidence: ConfidenceWeak, Rank: rankModelServices,
			Reason: fmt.Sprintf("相同型号 %s 且共享服务 %s", displayModel, strings.Join(shared, ",")),
		}
	}
	return Evidence{}
}

// betterPrimary reports whether a should be the primary over b:
// real OUI MAC (non-random) > user-assigned name > online > earliest
// first_seen > smaller id.
func betterPrimary(a, b Device) bool {
	aRand, bRand := IsRandomMAC(a.MAC), IsRandomMAC(b.MAC)
	if aRand != bRand {
		return !aRand
	}
	aNamed, bNamed := strings.TrimSpace(a.Name) != "", strings.TrimSpace(b.Name) != ""
	if aNamed != bNamed {
		return aNamed
	}
	if a.Online != b.Online {
		return a.Online
	}
	af, bf := a.FirstSeen, b.FirstSeen
	if af <= 0 {
		af = int64(1<<62 - 1)
	}
	if bf <= 0 {
		bf = int64(1<<62 - 1)
	}
	if af != bf {
		return af < bf
	}
	return a.ID < b.ID
}

type edgeKey [2]int64 // sorted device ids

func pairKey(a, b int64) edgeKey {
	if a > b {
		a, b = b, a
	}
	return edgeKey{a, b}
}

// Compute returns the desired automatic merges for the given devices, manual
// merges and blocked pairs. It is deterministic: input order does not affect
// the result.
func Compute(devices []Device, manual []ManualMerge, blocked []BlockedPair) Plan {
	plan := Plan{Merges: []Match{}, Ambiguous: []Ambiguous{}}
	byID := map[int64]Device{}
	for _, d := range devices {
		if d.ID <= 0 || d.Network == "tailnet" || d.IsSelf {
			continue
		}
		byID[d.ID] = d
	}
	ids := make([]int64, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	eligible := func(id int64) bool {
		d, ok := byID[id]
		return ok && !d.IsGateway
	}

	// Blocked pairs (unordered) never auto-merge.
	blockedSet := map[edgeKey]bool{}
	for _, b := range blocked {
		if b.DeviceA != b.DeviceB {
			blockedSet[pairKey(b.DeviceA, b.DeviceB)] = true
		}
	}

	// Resolve manual merges into star groups: every member resolves to a root
	// primary. Manual secondaries are locked; manual groups act as one core.
	parent := map[int64]int64{}
	for _, m := range manual {
		if m.PrimaryDeviceID == m.MergedDeviceID || !eligible(m.PrimaryDeviceID) || !eligible(m.MergedDeviceID) {
			continue
		}
		if _, exists := parent[m.MergedDeviceID]; exists {
			continue // duplicate merged endpoint: keep the first manual row
		}
		parent[m.MergedDeviceID] = m.PrimaryDeviceID
	}
	rootOf := func(id int64) (int64, bool) {
		seen := map[int64]bool{}
		cur := id
		for {
			next, ok := parent[cur]
			if !ok {
				return cur, true
			}
			if seen[cur] {
				return 0, false // cycle: invalid manual data, ignore this group
			}
			seen[cur] = true
			cur = next
		}
	}
	// Target identity for matching: a manual group member resolves to its
	// manual primary (root); an ungrouped device is its own target.
	targetOf := func(id int64) (int64, bool) {
		if !eligible(id) {
			return 0, false
		}
		r, ok := rootOf(id)
		if !ok {
			return 0, false
		}
		return r, true
	}

	edgeCache := map[edgeKey]Evidence{}
	evidence := func(a, b int64) Evidence {
		key := pairKey(a, b)
		if ev, ok := edgeCache[key]; ok {
			return ev
		}
		ev := Evidence{}
		if !blockedSet[key] && eligible(a) && eligible(b) {
			ev = Evaluate(byID[a], byID[b])
		}
		edgeCache[key] = ev
		return ev
	}

	// Manual-locked devices: every non-root member of a manual group.
	locked := map[int64]bool{}
	for id := range parent {
		if _, ok := rootOf(id); ok {
			locked[id] = true
		}
	}
	// Manual group members (roots and secondaries): may serve as cores for
	// automatic followers, never as automatic followers.
	manualMember := map[int64]bool{}
	for _, id := range ids {
		if _, ok := parent[id]; ok {
			manualMember[id] = true
			continue
		}
		for _, p := range parent {
			if p == id {
				manualMember[id] = true
				break
			}
		}
	}

	assigned := map[int64]bool{} // merged device ids already assigned
	for id := range locked {
		assigned[id] = true
	}
	// Cores: ungrouped real-OUI LAN devices, plus every manual group root
	// (even if its MAC is random). Manual rows are kept as flat stars by
	// SetManualMerge, so a manual group has exactly one root; if legacy data
	// ever contains a chain (p <- c <- d), rootOf resolves every member to p
	// and p stays the only core.
	cores := []int64{}
	for _, id := range ids {
		d := byID[id]
		if d.IsGateway {
			continue
		}
		if _, isChild := parent[id]; isChild {
			continue // manual secondary / chain member: locked
		}
		if manualMember[id] {
			// manual primary (root)
			cores = append(cores, id)
			continue
		}
		if !IsRandomMAC(d.MAC) {
			cores = append(cores, id)
		}
	}
	// Phase 1: attach random-MAC followers to unique cores.
	// For a follower the candidate is the core's group root. Multiple members
	// of the same manual group collapse to the same candidate target.
	ambiguousCore := map[int64]bool{}
	for _, id := range ids {
		d := byID[id]
		if !eligible(id) || !IsRandomMAC(d.MAC) || manualMember[id] || assigned[id] {
			continue
		}
		if _, isChild := parent[id]; isChild {
			continue
		}
		type cand struct {
			target int64
			ev     Evidence
		}
		var cands []cand
		bestRank := 0
		for _, cid := range cores {
			ev := evidence(id, cid)
			if !ev.OK {
				continue
			}
			if bestRank == 0 || ev.Rank < bestRank {
				bestRank = ev.Rank
			}
			target, ok := targetOf(cid)
			if !ok {
				continue
			}
			// Target must not be the follower itself or an assigned secondary.
			if target == id || assigned[target] {
				continue
			}
			cands = append(cands, cand{target: target, ev: ev})
		}
		if len(cands) == 0 {
			continue
		}
		// Keep the best evidence priority, deduplicate by target (if two
		// members of one group match, prefer the strongest evidence).
		bestByTarget := map[int64]Evidence{}
		for _, c := range cands {
			if c.ev.Rank != bestRank {
				continue
			}
			if cur, ok := bestByTarget[c.target]; !ok || c.ev.Rank < cur.Rank {
				bestByTarget[c.target] = c.ev
			}
		}
		targets := make([]int64, 0, len(bestByTarget))
		for t := range bestByTarget {
			targets = append(targets, t)
		}
		sort.Slice(targets, func(i, j int) bool { return targets[i] < targets[j] })
		if len(targets) > 1 {
			ev := bestByTarget[targets[0]]
			plan.Ambiguous = append(plan.Ambiguous, Ambiguous{
				DeviceID:     id,
				Kind:         ev.Source,
				CandidateIDs: targets,
				Reason:       fmt.Sprintf("随机 MAC 设备同时匹配多个候选核心（%s），无法唯一确定", ev.Source),
			})
			ambiguousCore[id] = true
			continue
		}
		target := targets[0]
		ev := bestByTarget[target]
		plan.Merges = append(plan.Merges, Match{
			PrimaryDeviceID: target,
			MergedDeviceID:  id,
			Source:          ev.Source,
			Confidence:      ev.Confidence,
			Reason:          ev.Reason,
		})
		assigned[id] = true
	}

	// Phase 2: random-only clusters (no real MAC core seen yet). Only strong
	// evidence, and only clean star groups around a single hub.
	remaining := []int64{}
	for _, id := range ids {
		d := byID[id]
		if !eligible(id) || !IsRandomMAC(d.MAC) || manualMember[id] || assigned[id] || ambiguousCore[id] {
			continue
		}
		// Only devices that had no usable core match at all participate.
		// (A weak match to a core was already assigned in phase 1; a device
		// with only ambiguous core matches stays out: 宁缺勿滥.)
		remaining = append(remaining, id)
	}
	inRemaining := map[int64]bool{}
	for _, id := range remaining {
		inRemaining[id] = true
	}
	strongEv := func(a, b int64) Evidence {
		ev := evidence(a, b)
		if !ev.OK || ev.Rank > rankHostnameServices {
			return Evidence{}
		}
		return ev
	}
	neighbors := map[int64][]int64{}
	for _, a := range remaining {
		for _, b := range remaining {
			if b <= a {
				continue
			}
			if strongEv(a, b).OK {
				neighbors[a] = append(neighbors[a], b)
				neighbors[b] = append(neighbors[b], a)
			}
		}
	}
	visited := map[int64]bool{}
	for _, start := range remaining {
		if visited[start] || len(neighbors[start]) == 0 {
			continue
		}
		// Connected component over strong edges.
		comp := []int64{}
		stack := []int64{start}
		visited[start] = true
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			comp = append(comp, cur)
			for _, nb := range neighbors[cur] {
				if !visited[nb] {
					visited[nb] = true
					stack = append(stack, nb)
				}
			}
		}
		if len(comp) < 2 {
			continue
		}
		sort.Slice(comp, func(i, j int) bool { return comp[i] < comp[j] })
		// Pick the hub by primary preference; the comparator is a strict total
		// order because IDs are unique.
		hub := comp[0]
		for _, id := range comp[1:] {
			if betterPrimary(byID[id], byID[hub]) {
				hub = id
			}
		}
		ok := true
		var ambig []Ambiguous
		for _, id := range comp {
			if id == hub {
				continue
			}
			hubEv := strongEv(id, hub)
			if !hubEv.OK {
				ok = false
				ambig = append(ambig, Ambiguous{
					DeviceID: id, Kind: "random_only",
					CandidateIDs: append([]int64(nil), comp...),
					Reason:       "仅随机 MAC 的候选组不是以唯一主设备为中心的星形，不合并",
				})
				break
			}
			// The member must not have several distinct top-priority strong
			// neighbors (tie between peers -> ambiguous).
			top := 0
			topIDs := []int64{}
			for _, nb := range neighbors[id] {
				if !inRemaining[nb] || !containsID(comp, nb) {
					continue
				}
				ev := strongEv(id, nb)
				if !ev.OK {
					continue
				}
				if top == 0 || ev.Rank < top {
					top = ev.Rank
					topIDs = []int64{nb}
				} else if ev.Rank == top {
					topIDs = append(topIDs, nb)
				}
			}
			sort.Slice(topIDs, func(i, j int) bool { return topIDs[i] < topIDs[j] })
			if top != hubEv.Rank || len(topIDs) != 1 || topIDs[0] != hub {
				ok = false
				ambig = append(ambig, Ambiguous{
					DeviceID: id, Kind: hubEv.Source,
					CandidateIDs: topIDs,
					Reason:       "仅随机 MAC 的设备同时匹配多个同等证据的候选，不合并",
				})
				break
			}
		}
		if !ok {
			plan.Ambiguous = append(plan.Ambiguous, ambig...)
			continue
		}
		for _, id := range comp {
			if id == hub {
				continue
			}
			ev := strongEv(id, hub)
			plan.Merges = append(plan.Merges, Match{
				PrimaryDeviceID: hub,
				MergedDeviceID:  id,
				Source:          ev.Source,
				Confidence:      ev.Confidence,
				Reason:          ev.Reason,
			})
			assigned[id] = true
		}
	}

	sort.Slice(plan.Merges, func(i, j int) bool {
		a, b := plan.Merges[i], plan.Merges[j]
		if a.PrimaryDeviceID != b.PrimaryDeviceID {
			return a.PrimaryDeviceID < b.PrimaryDeviceID
		}
		return a.MergedDeviceID < b.MergedDeviceID
	})
	sort.Slice(plan.Ambiguous, func(i, j int) bool {
		if plan.Ambiguous[i].DeviceID != plan.Ambiguous[j].DeviceID {
			return plan.Ambiguous[i].DeviceID < plan.Ambiguous[j].DeviceID
		}
		return plan.Ambiguous[i].Kind < plan.Ambiguous[j].Kind
	})
	return plan
}

func containsID(list []int64, id int64) bool {
	for _, v := range list {
		if v == id {
			return true
		}
	}
	return false
}
