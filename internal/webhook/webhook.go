// Package webhook implements LANtern's Phase 3 outbound webhook delivery:
// a subscriber of the notification center's SSE event bus maps internal
// events to stable webhook event names and POSTs signed JSON payloads to
// user-configured HTTP(S) endpoints with bounded async queueing and retry
// with exponential backoff.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
)

// Defaults.
const (
	DefaultTimeout   = 5 * time.Second
	DefaultQueueSize = 256
	MaxWebhooks      = 20
	MaxRetries       = 3
	DeliveryRetain   = 7 * 24 * time.Hour
)

// DefaultRetryDelays is the backoff after each failed attempt (10s, 60s, 300s).
var DefaultRetryDelays = []time.Duration{10 * time.Second, 60 * time.Second, 300 * time.Second}

// Event names accepted in a webhook's events subscription list.
const (
	EventDeviceOnline        = "device.online"
	EventDeviceOffline       = "device.offline"
	EventDeviceSeenNew       = "device.seen_new"
	EventDeviceIPChange      = "device.ip_change"
	EventDeviceUpdated       = "device.updated"
	EventPublicIPChanged     = "public_ip.changed"
	EventUPnPRebuilt         = "upnp.rebuilt"
	EventUPnPCreated         = "upnp.created"
	EventUPnPUpdated         = "upnp.updated"
	EventUPnPDeleted         = "upnp.deleted"
	EventUPnPDegraded        = "upnp.degraded"
	EventSecurityPrefix      = "security."
	EventExposureRiskChanged = "exposure.risk_changed"
	EventHealthGatewayDown   = "health.gateway_down"
	EventHealthGatewayUp     = "health.gateway_recovered"
	EventScanCompleted       = "scan.completed"
	EventTest                = "test"
)

// EventInfo is one entry of GET /api/webhooks/events.
type EventInfo struct {
	Event       string `json:"event"`
	Description string `json:"description"`
}

// Catalog lists every supported webhook event with a Chinese description.
func Catalog() []EventInfo {
	return []EventInfo{
		{EventDeviceOnline, "设备上线"},
		{EventDeviceOffline, "设备离线"},
		{EventDeviceSeenNew, "发现新设备（首次出现的 MAC）"},
		{EventDeviceIPChange, "设备 IP 变更"},
		{EventDeviceUpdated, "设备信息被修改（改名/备注/类型等）"},
		{EventPublicIPChanged, "公网 IP 变化"},
		{EventUPnPRebuilt, "UPnP 自有映射自动重建"},
		{EventUPnPCreated, "UPnP 映射已创建"},
		{EventUPnPUpdated, "UPnP 映射已更新"},
		{EventUPnPDeleted, "UPnP 映射已删除"},
		{EventUPnPDegraded, "UPnP 降级（映射表满/写入失败）"},
		{"security.ip_conflict", "ARP 安全：疑似 IP 冲突（同一 IP 多个 MAC）"},
		{"security.gateway_mac_changed", "ARP 安全：网关 MAC 变化"},
		{"security.rogue_router", "ARP 安全：发现非网关设备声称路由器"},
		{"security.arp_anomaly", "ARP 安全：ARP 表异常（同一 MAC 大量 IP）"},
		{"security.multi_ip", "ARP 安全：同一 MAC 对应多个 IP（观察记录）"},
		{EventExposureRiskChanged, "公网暴露自检风险级别变化"},
		{EventHealthGatewayDown, "网络健康：网关连续不可达"},
		{EventHealthGatewayUp, "网络健康：网关恢复"},
		{EventScanCompleted, "发现扫描完成"},
		{EventTest, "测试投递（POST /api/webhooks/{id}/test）"},
	}
}

var catalogSet = func() map[string]bool {
	m := map[string]bool{}
	for _, e := range Catalog() {
		m[e.Event] = true
	}
	return m
}()

// ValidEvent reports whether an event name (or "*") is accepted in a
// subscription list.
func ValidEvent(name string) bool {
	name = strings.TrimSpace(name)
	if name == "*" {
		return true
	}
	return catalogSet[name]
}

// MappedEvent is one webhook event derived from an internal SSE event.
type MappedEvent struct {
	Event  string
	Data   any
	Device any
	At     int64
}

// MapEvent converts one notify.Event from the internal SSE bus into zero or
// more webhook events. The mapping is documented in docs/phase3-notes.md.
func MapEvent(ev notify.Event) []MappedEvent {
	at := ev.At
	if at == 0 {
		at = time.Now().Unix()
	}
	payloadMap, _ := ev.Payload.(map[string]any)
	mk := func(name string, data any, device any) []MappedEvent {
		return []MappedEvent{{Event: name, Data: data, Device: device, At: at}}
	}
	switch ev.Type {
	case notify.EventDevice:
		if payloadMap == nil {
			return nil
		}
		if _, deleted := payloadMap["deleted_id"]; deleted {
			return nil
		}
		dev, hasDev := payloadMap["device"]
		if !hasDev {
			return nil
		}
		reason, _ := payloadMap["reason"].(string)
		data := map[string]any{"id": payloadMap["id"], "online": payloadMap["online"], "reason": reason}
		if d, ok := dev.(map[string]any); ok {
			for _, k := range []string{"id", "mac", "ip", "hostname", "name", "network", "is_gateway", "is_self", "type"} {
				if v, exists := d[k]; exists {
					data[k] = v
				}
			}
		} else if dm, err := toMap(dev); err == nil {
			for _, k := range []string{"id", "mac", "ip", "hostname", "name", "network", "is_gateway", "is_self", "type"} {
				if v, exists := dm[k]; exists {
					data[k] = v
				}
			}
		}
		switch reason {
		case "online":
			return mk(EventDeviceOnline, data, dev)
		case "offline":
			return mk(EventDeviceOffline, data, dev)
		case "create":
			return mk(EventDeviceSeenNew, data, dev)
		case "ip_change":
			return mk(EventDeviceIPChange, data, dev)
		case "update":
			return mk(EventDeviceUpdated, data, dev)
		}
		return nil

	case notify.EventNotification:
		if payloadMap == nil {
			return nil
		}
		// Only persisted notifications carry a kind; read/mark broadcasts do not.
		kind, _ := payloadMap["kind"].(string)
		if kind == "" {
			return nil
		}
		title, _ := payloadMap["title"].(string)
		body, _ := payloadMap["body"].(string)
		switch kind {
		case "new_device":
			return mk(EventDeviceSeenNew, map[string]any{
				"title": title, "body": body, "device_id": payloadMap["device_id"],
				"notification_id": payloadMap["id"], "created_at": payloadMap["created_at"],
			}, nil)
		// public_ip changes are emitted once from the dedicated EventPublicIP
		// SSE broadcast below (the notification mirrors the same change).
		case "public_ip":
			return nil
		case "health":
			switch {
			case strings.Contains(title, "无法连通"):
				return mk(EventHealthGatewayDown, map[string]any{"title": title, "body": body, "device_id": payloadMap["device_id"]}, nil)
			case strings.Contains(title, "已恢复"):
				return mk(EventHealthGatewayUp, map[string]any{"title": title, "body": body, "device_id": payloadMap["device_id"]}, nil)
			}
		}
		return nil

	case notify.EventPublicIP:
		if payloadMap == nil {
			return nil
		}
		return mk(EventPublicIPChanged, payloadMap, nil)

	case notify.EventUPnP:
		if payloadMap == nil {
			return nil
		}
		action, _ := payloadMap["action"].(string)
		switch action {
		case "created", "overwritten":
			return mk(EventUPnPCreated, payloadMap, nil)
		case "updated":
			return mk(EventUPnPUpdated, payloadMap, nil)
		case "deleted":
			return mk(EventUPnPDeleted, payloadMap, nil)
		case "rebuilt":
			return mk(EventUPnPRebuilt, payloadMap, nil)
		case "degraded":
			return mk(EventUPnPDegraded, payloadMap, nil)
		}
		return nil

	case notify.EventSecurity:
		if payloadMap == nil {
			return nil
		}
		kind, _ := payloadMap["kind"].(string)
		if kind == "" {
			return nil
		}
		if kind == "exposure_risk_changed" {
			return mk(EventExposureRiskChanged, payloadMap, nil)
		}
		switch kind {
		case "ip_conflict", "gateway_mac_changed", "rogue_router", "arp_anomaly", "multi_ip":
			return mk(EventSecurityPrefix+kind, payloadMap, nil)
		}
		return nil

	case notify.EventScan:
		if payloadMap == nil {
			return nil
		}
		if running, _ := payloadMap["running"].(bool); running {
			return nil
		}
		if phase, _ := payloadMap["phase"].(string); phase != "" && phase != "done" {
			return nil
		}
		return mk(EventScanCompleted, payloadMap, nil)
	}
	return nil
}

func toMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// WebhookView is the API representation of a webhook: secret is replaced by
// has_secret (plaintext secrets are never returned).
type WebhookView struct {
	ID             int64    `json:"id"`
	Name           string   `json:"name"`
	URL            string   `json:"url"`
	Events         []string `json:"events"`
	Enabled        bool     `json:"enabled"`
	HasSecret      bool     `json:"has_secret"`
	LastStatus     int      `json:"last_status"`
	LastError      string   `json:"last_error"`
	LastDeliveryAt int64    `json:"last_delivery_at"`
	FailCount      int      `json:"fail_count"`
	CreatedAt      int64    `json:"created_at"`
	UpdatedAt      int64    `json:"updated_at"`
}

// View converts a stored webhook to its API view.
func View(w store.Webhook) WebhookView {
	events := w.Events
	if events == nil {
		events = []string{}
	}
	return WebhookView{
		ID: w.ID, Name: w.Name, URL: w.URL, Events: events, Enabled: w.Enabled,
		HasSecret: w.Secret != "", LastStatus: w.LastStatus, LastError: w.LastError,
		LastDeliveryAt: w.LastDeliveryAt, FailCount: w.FailCount,
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt,
	}
}

// ValidationError is returned for invalid webhook input (API maps it to 400).
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// ErrLimitReached is returned when attempting to create more than MaxWebhooks.
var ErrLimitReached = errors.New("webhooks: limit reached")

// Options configures the webhook Service.
type Options struct {
	Store  *store.Store
	Center *notify.Center
	Logger *slog.Logger
	// Now is the clock (tests); defaults to time.Now.
	Now func() time.Time
	// Timeout is the per-attempt HTTP timeout (default 5s).
	Timeout time.Duration
	// QueueSize is the async delivery queue capacity (default 256).
	QueueSize int
	// RetryDelays is the backoff schedule after failed attempts (default
	// 10s/60s/300s). An empty non-nil slice disables retries.
	RetryDelays []time.Duration
	// Version is reported in the User-Agent header (LANtern/<version>).
	Version string
	// DisableRetries disables retry scheduling (tests that only need the
	// initial attempt).
	DisableRetries bool
}

type job struct {
	webhookID  int64
	deliveryID string
	event      string
	data       any
	device     any
	at         int64
	attempt    int
}

// Service delivers webhooks. Safe for concurrent use.
type Service struct {
	opts   Options
	store  *store.Store
	center *notify.Center
	log    *slog.Logger
	now    func() time.Time
	client *http.Client
	retry  []time.Duration

	queue chan job

	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	pending map[string]bool // delivery IDs currently scheduled (prevents dupes after delete)
	unsub   func()

	dropped atomic.Int64
}

// New builds the webhook service. Call Start to subscribe to the SSE bus.
func New(opts Options) *Service {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.QueueSize <= 0 {
		opts.QueueSize = DefaultQueueSize
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	retry := opts.RetryDelays
	if retry == nil {
		retry = DefaultRetryDelays
	}
	if opts.DisableRetries {
		retry = nil
	}
	client := &http.Client{
		Timeout: opts.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &Service{
		opts:    opts,
		store:   opts.Store,
		center:  opts.Center,
		log:     opts.Logger,
		now:     opts.Now,
		client:  client,
		retry:   retry,
		queue:   make(chan job, opts.QueueSize),
		pending: map[string]bool{},
	}
}

// Start subscribes to the notification center and starts the delivery
// workers. It returns immediately.
func (s *Service) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	if s.center != nil {
		ch, unsub := s.center.Subscribe()
		s.mu.Lock()
		s.unsub = unsub
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			for {
				select {
				case <-runCtx.Done():
					return
				case ev, ok := <-ch:
					if !ok {
						return
					}
					s.handleEvent(runCtx, ev)
				}
			}
		}()
	}
	for i := 0; i < 2; i++ {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.worker(runCtx)
		}()
	}
	return nil
}

// Stop unsubscribes, cancels pending retries and waits for workers.
func (s *Service) Stop() {
	s.mu.Lock()
	if s.unsub != nil {
		s.unsub()
		s.unsub = nil
	}
	s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		s.log.Warn("webhook: stop timed out waiting for workers")
	}
}

// Dropped returns the number of events dropped because the queue was full.
func (s *Service) Dropped() int64 { return s.dropped.Load() }

func (s *Service) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-s.queue:
			s.deliverJob(ctx, j)
		}
	}
}

// handleEvent maps one bus event and enqueues jobs for matching webhooks.
// Never blocks: when the queue is full the event is dropped and counted.
func (s *Service) handleEvent(ctx context.Context, ev notify.Event) {
	mapped := MapEvent(ev)
	if len(mapped) == 0 {
		return
	}
	hooks, err := s.store.ListWebhooks(ctx)
	if err != nil {
		s.log.Warn("webhook: list webhooks failed", "err", err)
		return
	}
	for _, me := range mapped {
		for _, w := range hooks {
			if !w.Enabled || !subscribed(w.Events, me.Event) {
				continue
			}
			j := job{
				webhookID: w.ID, deliveryID: newDeliveryID(), event: me.Event,
				data: me.Data, device: me.Device, at: me.At, attempt: 1,
			}
			s.enqueue(j)
		}
	}
}

func (s *Service) enqueue(j job) {
	select {
	case s.queue <- j:
	default:
		n := s.dropped.Add(1)
		s.log.Warn("webhook: delivery queue full; dropping event", "webhook_id", j.webhookID, "event", j.event, "dropped_total", n)
	}
}

func subscribed(events []string, name string) bool {
	if len(events) == 0 {
		return true
	}
	for _, e := range events {
		e = strings.TrimSpace(e)
		if e == "*" || e == name {
			return true
		}
	}
	return false
}

// DeliveryBody is the JSON payload POSTed to webhook endpoints.
type DeliveryBody struct {
	ID     string `json:"id"`
	Event  string `json:"event"`
	At     int64  `json:"at"`
	Data   any    `json:"data"`
	Device any    `json:"device,omitempty"`
}

// Sign returns the X-Lantern-Signature value for body with secret:
// "sha256=<hex HMAC-SHA256(secret, body)>". Empty secret returns "".
func Sign(secret string, body []byte) string {
	if secret == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

type deliverResult struct {
	status   int
	ok       bool
	duration time.Duration
	err      string
}

// send performs one HTTP POST attempt. 2xx is success; 3xx is a failure
// (redirects are never followed) with the Location recorded in the error.
func (s *Service) send(ctx context.Context, w store.Webhook, body DeliveryBody, deliveryID, event string) deliverResult {
	raw, err := json.Marshal(body)
	if err != nil {
		return deliverResult{err: "marshal body: " + err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(raw))
	if err != nil {
		return deliverResult{err: "build request: " + err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "LANtern/"+s.opts.Version)
	req.Header.Set("X-Lantern-Event", event)
	req.Header.Set("X-Lantern-Delivery", deliveryID)
	if sig := Sign(w.Secret, raw); sig != "" {
		req.Header.Set("X-Lantern-Signature", sig)
	}
	start := time.Now()
	resp, err := s.client.Do(req)
	dur := time.Since(start)
	if err != nil {
		msg := err.Error()
		if errors.Is(err, context.DeadlineExceeded) || strings.Contains(msg, "Client.Timeout") || strings.Contains(msg, "context deadline exceeded") {
			msg = "timeout after " + s.opts.Timeout.String() + ": " + msg
		}
		return deliverResult{duration: dur, err: msg}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	res := deliverResult{status: resp.StatusCode, duration: dur}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		res.ok = true
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		loc := resp.Header.Get("Location")
		res.err = fmt.Sprintf("HTTP %d redirect not followed", resp.StatusCode)
		if loc != "" {
			res.err += " (Location: " + loc + ")"
		}
	case resp.StatusCode >= 500:
		res.err = fmt.Sprintf("HTTP %d server error", resp.StatusCode)
	default:
		res.err = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return res
}

// deliverJob runs one attempt and schedules a retry on failure.
func (s *Service) deliverJob(ctx context.Context, j job) {
	if ctx.Err() != nil {
		return
	}
	w, err := s.store.GetWebhook(ctx, j.webhookID)
	if err != nil {
		return // webhook deleted in the meantime
	}
	body := DeliveryBody{ID: j.deliveryID, Event: j.event, At: j.at, Data: j.data, Device: j.device}
	res := s.send(ctx, w, body, j.deliveryID, j.event)
	now := s.now().Unix()
	dctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.store.InsertWebhookDelivery(dctx, store.WebhookDelivery{
		WebhookID: w.ID, DeliveryID: j.deliveryID, Event: j.event, Attempt: j.attempt,
		Status: res.status, OK: res.ok, DurationMS: float64(res.duration.Microseconds()) / 1000.0,
		Error: res.err, CreatedAt: now,
	})
	if res.ok {
		_ = s.store.RecordWebhookResult(dctx, w.ID, res.status, "", now, 0, 0)
		return
	}
	failCount := j.attempt
	nextRetry := int64(0)
	if j.attempt-1 < len(s.retry) {
		delay := s.retry[j.attempt-1]
		nextRetry = now + int64(delay/time.Second)
		if delay < time.Second {
			nextRetry = now + 1
		}
		_ = s.store.RecordWebhookResult(dctx, w.ID, res.status, res.err, now, failCount, nextRetry)
		s.scheduleRetry(ctx, j, delay)
		return
	}
	_ = s.store.RecordWebhookResult(dctx, w.ID, res.status, res.err, now, failCount, 0)
	s.log.Warn("webhook: delivery failed permanently", "webhook_id", w.ID, "event", j.event, "attempt", j.attempt, "error", res.err)
}

// scheduleRetry waits for delay then re-enqueues the job as the next attempt.
func (s *Service) scheduleRetry(ctx context.Context, j job, delay time.Duration) {
	next := j
	next.attempt++
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.enqueue(next)
	}()
}

// --- CRUD / API-facing operations ---

// List returns all webhooks as API views.
func (s *Service) List(ctx context.Context) ([]WebhookView, error) {
	hooks, err := s.store.ListWebhooks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]WebhookView, 0, len(hooks))
	for _, w := range hooks {
		out = append(out, View(w))
	}
	return out, nil
}

// CreateInput is the validated input for creating a webhook.
type CreateInput struct {
	Name    string
	URL     string
	Secret  string
	Events  []string
	Enabled *bool
}

func validateName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", &ValidationError{Msg: "name 不能为空"}
	}
	if len(name) > 100 {
		return "", &ValidationError{Msg: "name 过长（最多 100 字符）"}
	}
	return name, nil
}

// ValidateURL checks that raw is a valid http/https URL with a host. Private
// and loopback addresses are allowed on purpose (Home Assistant / scripts on
// the LAN are the primary targets).
func ValidateURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", &ValidationError{Msg: "url 不能为空"}
	}
	if len(raw) > 2048 {
		return "", &ValidationError{Msg: "url 过长（最多 2048 字符）"}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", &ValidationError{Msg: "url 格式非法: " + err.Error()}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", &ValidationError{Msg: "url 仅支持 http 或 https 协议"}
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", &ValidationError{Msg: "url 缺少主机名"}
	}
	return raw, nil
}

// ValidateEvents normalizes and validates an event subscription list.
// Empty means all events; "*" is allowed; unknown names are rejected.
func ValidateEvents(in []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, raw := range in {
		e := strings.TrimSpace(raw)
		if e == "" || seen[e] {
			continue
		}
		if !ValidEvent(e) {
			return nil, &ValidationError{Msg: "未知的事件类型: " + e}
		}
		seen[e] = true
		out = append(out, e)
	}
	sort.Strings(out)
	return out, nil
}

// Create validates and stores a new webhook.
func (s *Service) Create(ctx context.Context, in CreateInput) (WebhookView, error) {
	name, err := validateName(in.Name)
	if err != nil {
		return WebhookView{}, err
	}
	rawURL, err := ValidateURL(in.URL)
	if err != nil {
		return WebhookView{}, err
	}
	events, err := ValidateEvents(in.Events)
	if err != nil {
		return WebhookView{}, err
	}
	n, err := s.store.CountWebhooks(ctx)
	if err != nil {
		return WebhookView{}, err
	}
	if n >= MaxWebhooks {
		return WebhookView{}, ErrLimitReached
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	w, err := s.store.CreateWebhook(ctx, store.Webhook{
		Name: name, URL: rawURL, Secret: in.Secret, Events: events, Enabled: enabled,
	})
	if err != nil {
		return WebhookView{}, err
	}
	return View(w), nil
}

// Patch carries partial updates for Update. Nil fields are left unchanged;
// Secret non-nil and empty clears the secret.
type Patch struct {
	Name    *string
	URL     *string
	Secret  *string
	Events  *[]string
	Enabled *bool
}

// Update applies a partial update to an existing webhook.
func (s *Service) Update(ctx context.Context, id int64, p Patch) (WebhookView, error) {
	w, err := s.store.GetWebhook(ctx, id)
	if err != nil {
		return WebhookView{}, err
	}
	if p.Name != nil {
		name, verr := validateName(*p.Name)
		if verr != nil {
			return WebhookView{}, verr
		}
		w.Name = name
	}
	if p.URL != nil {
		rawURL, verr := ValidateURL(*p.URL)
		if verr != nil {
			return WebhookView{}, verr
		}
		w.URL = rawURL
	}
	if p.Secret != nil {
		w.Secret = *p.Secret
	}
	if p.Events != nil {
		events, verr := ValidateEvents(*p.Events)
		if verr != nil {
			return WebhookView{}, verr
		}
		w.Events = events
	}
	if p.Enabled != nil {
		w.Enabled = *p.Enabled
	}
	updated, err := s.store.UpdateWebhook(ctx, w)
	if err != nil {
		return WebhookView{}, err
	}
	return View(updated), nil
}

// Delete removes a webhook.
func (s *Service) Delete(ctx context.Context, id int64) error {
	return s.store.DeleteWebhook(ctx, id)
}

// Get returns one webhook view.
func (s *Service) Get(ctx context.Context, id int64) (WebhookView, error) {
	w, err := s.store.GetWebhook(ctx, id)
	if err != nil {
		return WebhookView{}, err
	}
	return View(w), nil
}

// Deliveries returns recent delivery attempts for a webhook (newest first).
func (s *Service) Deliveries(ctx context.Context, id int64, limit int) ([]store.WebhookDelivery, error) {
	if _, err := s.store.GetWebhook(ctx, id); err != nil {
		return nil, err
	}
	return s.store.ListWebhookDeliveries(ctx, id, limit)
}

// TestResult is the response of POST /api/webhooks/{id}/test.
type TestResult struct {
	OK         bool    `json:"ok"`
	Status     int     `json:"status"`
	DurationMS float64 `json:"duration_ms"`
	Error      string  `json:"error"`
}

// Test synchronously delivers a "test" event to the webhook (single attempt,
// no retries). It updates last_status/last_error/last_delivery_at.
func (s *Service) Test(ctx context.Context, id int64) (TestResult, error) {
	w, err := s.store.GetWebhook(ctx, id)
	if err != nil {
		return TestResult{}, err
	}
	now := s.now().Unix()
	deliveryID := newDeliveryID()
	body := DeliveryBody{
		ID: deliveryID, Event: EventTest, At: now,
		Data: map[string]any{
			"message": "LANtern webhook 测试投递",
			"webhook": w.Name,
			"at":      now,
		},
	}
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.opts.Timeout+time.Second)
	defer cancel()
	res := s.send(tctx, w, body, deliveryID, EventTest)
	durMS := float64(res.duration.Microseconds()) / 1000.0
	dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer dcancel()
	_ = s.store.InsertWebhookDelivery(dctx, store.WebhookDelivery{
		WebhookID: w.ID, DeliveryID: deliveryID, Event: EventTest, Attempt: 1,
		Status: res.status, OK: res.ok, DurationMS: durMS, Error: res.err, CreatedAt: now,
	})
	if res.ok {
		_ = s.store.RecordWebhookResult(dctx, w.ID, res.status, "", now, 0, 0)
	} else {
		_ = s.store.RecordWebhookResult(dctx, w.ID, res.status, res.err, now, w.FailCount, 0)
	}
	return TestResult{OK: res.ok, Status: res.status, DurationMS: durMS, Error: res.err}, nil
}

// PurgeOldDeliveries deletes delivery rows older than the retention window.
func (s *Service) PurgeOldDeliveries(ctx context.Context) (int64, error) {
	cutoff := s.now().Add(-DeliveryRetain).Unix()
	return s.store.PurgeWebhookDeliveriesBefore(ctx, cutoff)
}

func newDeliveryID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("d-%d", time.Now().UnixNano())
	}
	return "d-" + hex.EncodeToString(b[:])
}
