package scanner

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// FullScanPorts is the number of TCP ports covered by a full port scan.
const FullScanPorts = 65535

// MaxPortSpecEntries is the default cap on ports parsed from a single port
// specification string (setting / env / request).
const MaxPortSpecEntries = 1024

// ParsePortSpec parses a comma/space separated port list where each token is
// a single port ("3000") or an inclusive range ("9000-9010"). Invalid tokens
// are skipped and reported in warnings (Chinese, user-facing); the result is
// de-duplicated and sorted ascending. When more than maxPorts entries are
// produced, the lowest maxPorts ports are kept and a warning is returned.
func ParsePortSpec(raw string, maxPorts int) (ports []int, warnings []string) {
	if maxPorts <= 0 {
		maxPorts = MaxPortSpecEntries
	}
	seen := map[int]bool{}
	tokens := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ';'
	})
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if lo, hi, ok := strings.Cut(tok, "-"); ok {
			a, err1 := strconv.Atoi(strings.TrimSpace(lo))
			b, err2 := strconv.Atoi(strings.TrimSpace(hi))
			if err1 != nil || err2 != nil || a < 1 || b > 65535 || a > b {
				warnings = append(warnings, fmt.Sprintf("非法端口范围 %q 已忽略", tok))
				continue
			}
			for p := a; p <= b; p++ {
				seen[p] = true
			}
			continue
		}
		n, err := strconv.Atoi(tok)
		if err != nil || n < 1 || n > 65535 {
			warnings = append(warnings, fmt.Sprintf("非法端口 %q 已忽略", tok))
			continue
		}
		seen[n] = true
	}
	out := make([]int, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	if len(out) > maxPorts {
		warnings = append(warnings, fmt.Sprintf("端口数量 %d 超过上限 %d，已保留最小的 %d 个", len(out), maxPorts, maxPorts))
		out = out[:maxPorts]
	}
	return out, warnings
}

// MergePortLists returns the union of the port lists (valid 1..65535 only),
// de-duplicated and sorted ascending.
func MergePortLists(lists ...[]int) []int {
	seen := map[int]bool{}
	out := make([]int, 0)
	for _, list := range lists {
		for _, p := range list {
			if p < 1 || p > 65535 || seen[p] {
				continue
			}
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Ints(out)
	return out
}

// MergePortListsOrdered returns the union of the port lists preserving first
// appearance order (used for small tailnet probe lists where the safe defaults
// must stay in front when the list is capped).
func MergePortListsOrdered(lists ...[]int) []int {
	seen := map[int]bool{}
	out := make([]int, 0)
	for _, list := range lists {
		for _, p := range list {
			if p < 1 || p > 65535 || seen[p] {
				continue
			}
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// FullPortScan attempts a TCP connect on every port 1..65535 of ip with
// bounded concurrency (workers, default 512) and a per-port timeout (default
// 400ms). It never sends any payload beyond the TCP handshake. It returns the
// sorted list of open ports; a canceled context stops the scan and returns the
// ports found so far.
//
// onProgress (optional) is called with the number of completed ports, the total
// (FullScanPorts) and a sorted snapshot of the currently known open ports. It is
// throttled to roughly every 500ms or every 2% of progress, and called once
// more with force when the scan finishes. Callers must not mutate the snapshot
// slice.
func FullPortScan(ctx context.Context, ip string, timeout time.Duration, workers int, onProgress func(done, total int, open []int)) []int {
	return scanPortRange(ctx, ip, 1, FullScanPorts, timeout, workers, onProgress)
}

// scanPortRange is the shared implementation of FullPortScan: TCP connect on
// ports [from, to] with bounded concurrency and throttled progress callbacks.
func scanPortRange(ctx context.Context, ip string, from, to int, timeout time.Duration, workers int, onProgress func(done, total int, open []int)) []int {
	if _, ok := ParseIdentityIP(ip); !ok {
		return []int{}
	}
	if from < 1 {
		from = 1
	}
	if to > 65535 {
		to = 65535
	}
	if from > to {
		return []int{}
	}
	if timeout <= 0 {
		timeout = 400 * time.Millisecond
	}
	if workers <= 0 {
		workers = 512
	}
	if workers > to-from+1 {
		workers = to - from + 1
	}
	total := to - from + 1

	var next atomic.Int32
	var done atomic.Int32
	var mu sync.Mutex
	open := []int{}
	var lastEmit time.Time
	lastEmitDone := 0
	// emit serializes onProgress callbacks: the scan finishes (wg.Wait) and
	// then calls emit(true) while a final worker emit(false) may still be
	// running after releasing mu; without serialization callers would see
	// concurrent onProgress invocations. Lock order: emitMu -> mu.
	var emitMu sync.Mutex

	emit := func(force bool) {
		if onProgress == nil {
			return
		}
		emitMu.Lock()
		defer emitMu.Unlock()
		mu.Lock()
		d := int(done.Load())
		if !force && d-lastEmitDone < total/50 && time.Since(lastEmit) < 500*time.Millisecond {
			mu.Unlock()
			return
		}
		lastEmit = time.Now()
		lastEmitDone = d
		snap := append([]int(nil), open...)
		sort.Ints(snap)
		mu.Unlock()
		onProgress(d, total, snap)
	}

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := net.Dialer{Timeout: timeout}
			for {
				if ctx.Err() != nil {
					return
				}
				p := from + int(next.Add(1)) - 1
				if p > to {
					return
				}
				conn, err := d.DialContext(ctx, "tcp4", net.JoinHostPort(ip, strconv.Itoa(p)))
				if err == nil {
					_ = conn.Close()
					mu.Lock()
					open = append(open, p)
					mu.Unlock()
				}
				done.Add(1)
				emit(false)
			}
		}()
	}
	wg.Wait()
	emit(true)

	mu.Lock()
	out := append([]int(nil), open...)
	mu.Unlock()
	sort.Ints(out)
	if out == nil {
		out = []int{}
	}
	return out
}

// ProbeTCPPorts returns the sorted subset of ports that accept a TCP connection
// on ip, using bounded concurrency. Each port gets timeout (default 400ms).
func ProbeTCPPorts(ctx context.Context, ip string, ports []int, timeout time.Duration, concurrency int) []int {
	if _, ok := ParseIdentityIP(ip); !ok {
		return []int{}
	}
	if timeout <= 0 {
		timeout = 400 * time.Millisecond
	}
	if concurrency <= 0 {
		concurrency = 64
	}
	if len(ports) == 0 {
		return []int{}
	}
	var mu sync.Mutex
	open := []int{}
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for _, port := range ports {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(port int) {
			defer wg.Done()
			defer func() { <-sem }()
			d := net.Dialer{Timeout: timeout}
			conn, err := d.DialContext(ctx, "tcp4", net.JoinHostPort(ip, strconv.Itoa(port)))
			if err != nil {
				return
			}
			_ = conn.Close()
			mu.Lock()
			open = append(open, port)
			mu.Unlock()
		}(port)
	}
	wg.Wait()
	sort.Ints(open)
	if open == nil {
		open = []int{}
	}
	return open
}
