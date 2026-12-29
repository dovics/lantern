package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/auth"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/sshclient"
	"github.com/dovics/lantern/internal/store"
)

// sshDeviceRef is the compact device summary embedded in connection output.
type sshDeviceRef struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	IP     string `json:"ip"`
	Online bool   `json:"online"`
}

// sshConnectionView is the API JSON for a connection (never includes secret).
type sshConnectionView struct {
	ID                 int64         `json:"id"`
	Name               string        `json:"name"`
	Host               string        `json:"host"`
	ResolvedHost       string        `json:"resolved_host"`
	EffectiveHost      string        `json:"effective_host"`
	Port               int           `json:"port"`
	Username           string        `json:"username"`
	DeviceID           *int64        `json:"device_id"`
	Device             *sshDeviceRef `json:"device"`
	AuthType           string        `json:"auth_type"`
	HasSecret          bool          `json:"has_secret"`
	SecretHint         string        `json:"secret_hint"`
	HostKeyFingerprint string        `json:"host_key_fingerprint"`
	HostKeyAlgo        string        `json:"host_key_algo"`
	TerminalType       string        `json:"terminal_type"`
	DefaultDir         string        `json:"default_dir"`
	Note               string        `json:"note"`
	CreatedAt          int64         `json:"created_at"`
	UpdatedAt          int64         `json:"updated_at"`
}

func deviceDisplayName(d scanner.Device) string {
	switch {
	case strings.TrimSpace(d.Name) != "":
		return d.Name
	case strings.TrimSpace(d.Hostname) != "":
		return d.Hostname
	case strings.TrimSpace(d.MAC) != "":
		return d.MAC
	case strings.TrimSpace(d.IP) != "":
		return d.IP
	default:
		return fmt.Sprintf("设备 %d", d.ID)
	}
}

// buildConnectionView enriches a stored connection with device/host fields.
func (s *Server) buildConnectionView(ctx context.Context, c store.SSHConnection) sshConnectionView {
	v := sshConnectionView{
		ID:                 c.ID,
		Name:               c.Name,
		Host:               c.Host,
		Port:               c.Port,
		Username:           c.Username,
		DeviceID:           c.DeviceID,
		AuthType:           c.AuthType,
		HasSecret:          len(c.Secret) > 0,
		SecretHint:         c.SecretHint,
		HostKeyFingerprint: c.HostKeyFingerprint,
		HostKeyAlgo:        c.HostKeyAlgo,
		TerminalType:       c.TerminalType,
		DefaultDir:         c.DefaultDir,
		Note:               c.Note,
		CreatedAt:          c.CreatedAt,
		UpdatedAt:          c.UpdatedAt,
	}
	var dev *scanner.Device
	if c.DeviceID != nil && s.store != nil {
		if d, err := s.store.GetDevice(ctx, *c.DeviceID); err == nil {
			dev = &d
			v.Device = &sshDeviceRef{ID: d.ID, Name: deviceDisplayName(d), IP: d.IP, Online: d.Online}
		}
	}
	resolved, effective := sshclient.EffectiveHost(c.Host, dev)
	v.ResolvedHost = resolved
	v.EffectiveHost = effective
	return v
}

// connectionInput is the JSON body accepted by POST and PUT (pointer fields
// distinguish absent from empty).
type connectionInput struct {
	Name        *string `json:"name"`
	Host        *string `json:"host"`
	Port        *int    `json:"port"`
	Username    *string `json:"username"`
	DeviceID    *int64  `json:"device_id"`
	DeviceIDSet bool    `json:"-"`
	AuthType    *string `json:"auth_type"`
	Password    *string `json:"password"`
	PrivateKey  *string `json:"private_key"`
	Passphrase  *string `json:"passphrase"`
	ClearSecret *bool   `json:"clear_secret"`
	TerminalType *string `json:"terminal_type"`
	DefaultDir  *string `json:"default_dir"`
	Note        *string `json:"note"`
}

func decodeConnectionInput(w http.ResponseWriter, r *http.Request) (*connectionInput, map[string]json.RawMessage, bool) {
	var raw map[string]json.RawMessage
	if !decodeJSON(w, r, &raw) {
		return nil, nil, false
	}
	if raw == nil {
		writeError(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return nil, nil, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "请求体解析失败")
		return nil, nil, false
	}
	var in connectionInput
	if err := json.Unmarshal(b, &in); err != nil {
		writeError(w, http.StatusBadRequest, "请求体格式错误（字段类型不正确）")
		return nil, nil, false
	}
	_, in.DeviceIDSet = raw["device_id"]
	return &in, raw, true
}

// handleListSSHConnections serves GET /api/ssh/connections.
func (s *Server) handleListSSHConnections(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	list, err := s.store.ListSSHConnections(ctx)
	if err != nil {
		s.log.Error("list ssh connections", "err", err)
		writeError(w, http.StatusInternalServerError, "读取 SSH 连接失败")
		return
	}
	out := make([]sshConnectionView, 0, len(list))
	for _, c := range list {
		out = append(out, s.buildConnectionView(ctx, c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": out, "count": len(out)})
}

// handleGetSSHConnection serves GET /api/ssh/connections/{id}.
func (s *Server) handleGetSSHConnection(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的连接 id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	c, err := s.store.GetSSHConnection(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "SSH 连接不存在")
			return
		}
		s.log.Error("get ssh connection", "err", err)
		writeError(w, http.StatusInternalServerError, "读取 SSH 连接失败")
		return
	}
	writeJSON(w, http.StatusOK, s.buildConnectionView(ctx, c))
}

// validateAuthType normalizes and checks auth_type.
func validateAuthType(v string) (string, bool) {
	switch v {
	case "", "password":
		return "password", true
	case "key":
		return "key", true
	default:
		return "", false
	}
}

// validatePort checks 1..65535.
func validatePort(p int) bool { return p >= 1 && p <= 65535 }

// resolveName picks the display name: explicit name, else device name,
// hostname, host, or "SSH 连接".
func resolveName(explicit, host string, dev *scanner.Device) string {
	if n := strings.TrimSpace(explicit); n != "" {
		return n
	}
	if dev != nil {
		if n := deviceDisplayName(*dev); n != "" {
			return n
		}
	}
	if h := strings.TrimSpace(host); h != "" {
		return h
	}
	return "SSH 连接"
}

// handleCreateSSHConnection serves POST /api/ssh/connections.
func (s *Server) handleCreateSSHConnection(w http.ResponseWriter, r *http.Request) {
	in, _, ok := decodeConnectionInput(w, r)
	if !ok {
		return
	}
	authType := "password"
	if in.AuthType != nil {
		var valid bool
		if authType, valid = validateAuthType(*in.AuthType); !valid {
			writeError(w, http.StatusBadRequest, "认证方式必须是 password 或 key")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	// Validate device association.
	var dev *scanner.Device
	var deviceID *int64
	if in.DeviceID != nil {
		if *in.DeviceID <= 0 {
			writeError(w, http.StatusBadRequest, "无效的设备 id")
			return
		}
		d, err := s.store.GetDevice(ctx, *in.DeviceID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusBadRequest, "关联的设备不存在")
				return
			}
			s.log.Error("create ssh connection: get device", "err", err)
			writeError(w, http.StatusInternalServerError, "读取设备失败")
			return
		}
		dev = &d
		id := d.ID
		deviceID = &id
	}
	host := ""
	if in.Host != nil {
		host = strings.TrimSpace(*in.Host)
	}
	// A connection without a device must have a host; with a device an empty
	// host means "follow the device".
	if deviceID == nil && host == "" {
		writeError(w, http.StatusBadRequest, "请填写主机地址或关联设备")
		return
	}
	port := 22
	if in.Port != nil {
		if !validatePort(*in.Port) {
			writeError(w, http.StatusBadRequest, "端口需为 1-65535 的整数")
			return
		}
		port = *in.Port
	}
	username := ""
	if in.Username != nil {
		username = strings.TrimSpace(*in.Username)
	}
	// Credentials: optional on create. If given, encrypt with the vault (must
	// be unlocked).
	var secret []byte
	secretHint := ""
	password := ""
	if in.Password != nil {
		password = *in.Password
	}
	privateKey := ""
	if in.PrivateKey != nil {
		privateKey = *in.PrivateKey
	}
	passphrase := ""
	if in.Passphrase != nil {
		passphrase = *in.Passphrase
	}
	hasCred := password != "" || privateKey != ""
	if hasCred {
		if privateKey != "" {
			authType = "key"
		}
		plain, hint, err := sshclient.SecretPlaintext(authType, password, privateKey, passphrase)
		if err != nil {
			writeError(w, http.StatusBadRequest, "私钥格式无法识别或口令错误")
			return
		}
		if s.vault == nil || s.vault.Locked() {
			writeJSON(w, http.StatusLocked, map[string]any{"error": "需要重新输入密码解锁凭据", "code": "locked"})
			return
		}
		enc, err := s.vault.Encrypt(plain)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "加密凭据失败")
			return
		}
		secret = enc
		secretHint = hint
	}
	// If auth_type=key but no key was provided, validate nothing else; the
	// secret can be added later.
	terminalType := "xterm-256color"
	if in.TerminalType != nil && strings.TrimSpace(*in.TerminalType) != "" {
		terminalType = strings.TrimSpace(*in.TerminalType)
	}
	defaultDir := ""
	if in.DefaultDir != nil {
		defaultDir, _ = sshclient.CleanRemotePath(*in.DefaultDir)
	}
	note := ""
	if in.Note != nil {
		note = *in.Note
	}
	name := ""
	if in.Name != nil {
		name = *in.Name
	}
	name = resolveName(name, host, dev)
	c, err := s.store.CreateSSHConnection(ctx, store.SSHConnection{
		DeviceID:     deviceID,
		Name:         name,
		Host:         host,
		Port:         port,
		Username:     username,
		AuthType:     authType,
		Secret:       secret,
		SecretHint:   secretHint,
		TerminalType: terminalType,
		DefaultDir:   defaultDir,
		Note:         note,
	})
	if err != nil {
		s.log.Error("create ssh connection", "err", err)
		writeError(w, http.StatusInternalServerError, "创建 SSH 连接失败")
		return
	}
	writeJSON(w, http.StatusCreated, s.buildConnectionView(ctx, c))
}

// handleUpdateSSHConnection serves PUT /api/ssh/connections/{id}. Absent
// fields are unchanged; a present empty string clears name/host (host empty
// with a device means follow); clear_secret=true wipes the secret; a non-empty
// password/private_key replaces it.
func (s *Server) handleUpdateSSHConnection(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的连接 id")
		return
	}
	in, _, ok := decodeConnectionInput(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	existing, err := s.store.GetSSHConnection(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "SSH 连接不存在")
			return
		}
		s.log.Error("update ssh connection: get", "err", err)
		writeError(w, http.StatusInternalServerError, "更新 SSH 连接失败")
		return
	}
	patch := store.SSHConnectionPatch{}
	newAuthType := existing.AuthType
	if in.AuthType != nil {
		at, valid := validateAuthType(*in.AuthType)
		if !valid {
			writeError(w, http.StatusBadRequest, "认证方式必须是 password 或 key")
			return
		}
		newAuthType = at
		patch.AuthType = &at
	}
	// Device association.
	var dev *scanner.Device
	newDeviceID := existing.DeviceID
	if in.DeviceIDSet {
		if in.DeviceID == nil {
			newDeviceID = nil
			nilID := (*int64)(nil)
			patch.DeviceID = &nilID
		} else {
			if *in.DeviceID <= 0 {
				writeError(w, http.StatusBadRequest, "无效的设备 id")
				return
			}
			d, derr := s.store.GetDevice(ctx, *in.DeviceID)
			if derr != nil {
				if errors.Is(derr, store.ErrNotFound) {
					writeError(w, http.StatusBadRequest, "关联的设备不存在")
					return
				}
				s.log.Error("update ssh connection: get device", "err", derr)
				writeError(w, http.StatusInternalServerError, "读取设备失败")
				return
			}
			dev = &d
			idCopy := d.ID
			newDeviceID = &idCopy
			patch.DeviceID = &newDeviceID
		}
	} else if existing.DeviceID != nil {
		if d, derr := s.store.GetDevice(ctx, *existing.DeviceID); derr == nil {
			dev = &d
		}
	}
	// Host.
	newHost := existing.Host
	if in.Host != nil {
		newHost = strings.TrimSpace(*in.Host)
		patch.Host = &newHost
	}
	if newDeviceID == nil && newHost == "" {
		writeError(w, http.StatusBadRequest, "请填写主机地址或关联设备")
		return
	}
	if in.Port != nil {
		if !validatePort(*in.Port) {
			writeError(w, http.StatusBadRequest, "端口需为 1-65535 的整数")
			return
		}
		patch.Port = in.Port
	}
	if in.Username != nil {
		u := strings.TrimSpace(*in.Username)
		patch.Username = &u
	}
	if in.TerminalType != nil {
		tt := strings.TrimSpace(*in.TerminalType)
		if tt == "" {
			tt = "xterm-256color"
		}
		patch.TerminalType = &tt
	}
	if in.DefaultDir != nil {
		dd, cerr := sshclient.CleanRemotePath(*in.DefaultDir)
		if cerr != nil {
			writeError(w, http.StatusBadRequest, "default_dir 包含非法字符")
			return
		}
		patch.DefaultDir = &dd
	}
	if in.Note != nil {
		patch.Note = in.Note
	}
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" {
			n = resolveName("", newHost, dev)
		}
		patch.Name = &n
	}
	// Secret handling.
	password := ""
	if in.Password != nil {
		password = *in.Password
	}
	privateKey := ""
	if in.PrivateKey != nil {
		privateKey = *in.PrivateKey
	}
	passphrase := ""
	if in.Passphrase != nil {
		passphrase = *in.Passphrase
	}
	clearSecret := in.ClearSecret != nil && *in.ClearSecret
	if privateKey != "" || password != "" {
		// A new secret replaces the old one. Prefer key when a private key is
		// supplied; otherwise use the (possibly updated) auth type, or switch
		// to password when replacing with a password.
		credAuth := newAuthType
		if privateKey != "" {
			credAuth = "key"
		} else if password != "" && !in.AuthTypeSet() {
			credAuth = "password"
		}
		plain, hint, perr := sshclient.SecretPlaintext(credAuth, password, privateKey, passphrase)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "私钥格式无法识别或口令错误")
			return
		}
		if s.vault == nil || s.vault.Locked() {
			writeJSON(w, http.StatusLocked, map[string]any{"error": "需要重新输入密码解锁凭据", "code": "locked"})
			return
		}
		enc, eerr := s.vault.Encrypt(plain)
		if eerr != nil {
			writeError(w, http.StatusInternalServerError, "加密凭据失败")
			return
		}
		patch.Secret = enc
		patch.SecretHint = &hint
		if credAuth != newAuthType {
			newAuthType = credAuth
			patch.AuthType = &newAuthType
		}
	} else if clearSecret {
		patch.ClearSecret = true
	}
	updated, err := s.store.UpdateSSHConnection(ctx, id, patch)
	if err != nil {
		s.log.Error("update ssh connection", "err", err)
		writeError(w, http.StatusInternalServerError, "更新 SSH 连接失败")
		return
	}
	writeJSON(w, http.StatusOK, s.buildConnectionView(ctx, updated))
}

// AuthTypeSet reports whether the request explicitly carried auth_type.
func (in *connectionInput) AuthTypeSet() bool { return in.AuthType != nil }

// handleDeleteSSHConnection serves DELETE /api/ssh/connections/{id}.
func (s *Server) handleDeleteSSHConnection(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的连接 id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.DeleteSSHConnection(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "SSH 连接不存在")
			return
		}
		s.log.Error("delete ssh connection", "err", err)
		writeError(w, http.StatusInternalServerError, "删除 SSH 连接失败")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// testRequest is the body of POST .../test (all fields optional).
type testRequest struct {
	TrustHostKey *bool  `json:"trust_host_key"`
	Password     string `json:"password"`
	PrivateKey   string `json:"private_key"`
	Passphrase   string `json:"passphrase"`
}

// writeSSHError maps sshclient host key errors and connection errors to HTTP
// responses. It returns true when it wrote a response.
func (s *Server) writeSSHError(w http.ResponseWriter, err error, locked bool) bool {
	if err == nil {
		return false
	}
	var hk *sshclient.HostKeyError
	if errors.As(err, &hk) {
		code := "host_key_untrusted"
		msg := "主机指纹未信任"
		if errors.Is(hk.Err, sshclient.ErrHostKeyMismatch) {
			code = "host_key_mismatch"
			msg = "主机指纹已变化"
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": msg, "code": code,
			"host_key_fingerprint": hk.Fingerprint, "host_key_algo": hk.Algo,
		})
		return true
	}
	if errors.Is(err, auth.ErrVaultLocked) {
		writeJSON(w, http.StatusLocked, map[string]any{"error": "需要重新输入密码解锁凭据", "code": "locked"})
		return true
	}
	if errors.Is(err, sshclient.ErrInvalidPrivateKey) {
		writeError(w, http.StatusBadRequest, "私钥格式无法识别或口令错误")
		return true
	}
	if errors.Is(err, sshclient.ErrNoCredential) {
		writeError(w, http.StatusBadRequest, "该连接未保存凭据，请提供一次性密码或私钥")
		return true
	}
	if errors.Is(err, sshclient.ErrHostEmpty) {
		writeError(w, http.StatusBadRequest, "连接没有可用的主机地址")
		return true
	}
	return false
}

// sshTempCreds extracts one-shot credentials from the JSON body or the
// X-Ssh-Temp-Cred header (base64 JSON used by GET/DELETE requests).
func sshTempCreds(r *http.Request, bodyPassword, bodyKey, bodyPass string) *sshclient.TempCreds {
	if bodyPassword != "" || bodyKey != "" {
		return &sshclient.TempCreds{Password: bodyPassword, PrivateKey: bodyKey, Passphrase: bodyPass}
	}
	if raw := strings.TrimSpace(r.Header.Get("X-Ssh-Temp-Cred")); raw != "" {
		if decoded, err := decodeBase64String(raw); err == nil {
			var t testRequest
			if json.Unmarshal(decoded, &t) == nil && (t.Password != "" || t.PrivateKey != "") {
				return &sshclient.TempCreds{Password: t.Password, PrivateKey: t.PrivateKey, Passphrase: t.Passphrase}
			}
		}
	}
	return nil
}

// handleTestSSHConnection serves POST /api/ssh/connections/{id}/test. It
// dials with the saved or temporary credentials, measures latency and returns
// the server version and host key info; it never writes the fingerprint back
// to the store (host_key_new reports an untrusted key).
func (s *Server) handleTestSSHConnection(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的连接 id")
		return
	}
	var req testRequest
	// Body is optional for test.
	if r.Body != nil {
		_ = decodeOptionalJSON(w, r, &req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	c, err := s.store.GetSSHConnection(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "SSH 连接不存在")
			return
		}
		s.log.Error("test ssh connection: get", "err", err)
		writeError(w, http.StatusInternalServerError, "读取 SSH 连接失败")
		return
	}
	trust := req.TrustHostKey != nil && *req.TrustHostKey
	temp := sshTempCreds(r, req.Password, req.PrivateKey, req.Passphrase)
	if (len(c.Secret) == 0 || temp.Present()) && s.vault != nil && s.vault.Locked() && temp == nil {
		writeJSON(w, http.StatusLocked, map[string]any{"error": "需要重新输入密码解锁凭据", "code": "locked"})
		return
	}
	resolved, opts, err := sshclient.ResolveDial(ctx, s.store, s.vault, c, temp, trust)
	if err != nil {
		if s.writeSSHError(w, err, true) {
			return
		}
		writeError(w, http.StatusInternalServerError, "解析连接配置失败")
		return
	}
	start := time.Now()
	dialed, err := sshclient.Dial(ctx, opts)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		var hk *sshclient.HostKeyError
		if errors.As(err, &hk) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"ok": false, "error": hk.Error(),
				"code": map[bool]string{true: "host_key_mismatch", false: "host_key_untrusted"}[errors.Is(hk.Err, sshclient.ErrHostKeyMismatch)],
				"host_key_fingerprint": hk.Fingerprint, "host_key_algo": hk.Algo,
			})
			return
		}
		if errors.Is(err, sshclient.ErrInvalidPrivateKey) {
			writeError(w, http.StatusBadRequest, "私钥格式无法识别或口令错误")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": friendlyDialError(err)})
		return
	}
	serverVersion := string(dialed.Client.ServerVersion())
	_ = dialed.Client.Close()
	_ = resolved
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"server_version":       serverVersion,
		"latency_ms":           latency,
		"host_key_fingerprint": dialed.Observed.Fingerprint,
		"host_key_algo":        dialed.Observed.Algo,
		"host_key_new":         c.HostKeyFingerprint == "" || c.HostKeyFingerprint != dialed.Observed.Fingerprint,
	})
}

// friendlyDialError turns common dial/auth failures into Chinese messages
// without leaking credential material.
func friendlyDialError(err error) string {
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "unable to authenticate") || strings.Contains(lower, "handshake failed"):
		return "认证失败：用户名、密码或私钥不正确"
	case strings.Contains(lower, "connection refused"):
		return "连接被拒绝（端口未开放或服务未启动）"
	case strings.Contains(lower, "no route to host") || strings.Contains(lower, "network is unreachable"):
		return "无法到达主机（网络不可达）"
	case strings.Contains(lower, "i/o timeout") || strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "connection timed out"):
		return "连接超时"
	case strings.Contains(lower, "no such host"):
		return "无法解析主机名"
	case strings.Contains(lower, "connection reset"):
		return "连接被重置"
	}
	return msg
}

// decodeOptionalJSON decodes a JSON body if present; an empty body is not an
// error (zero values stay). Invalid JSON writes a 400 and returns an error.
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	body := http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(body)
	if err := dec.Decode(v); err != nil {
		if err.Error() == "EOF" {
			return nil
		}
		return err
	}
	return nil
}

// handleAcceptSSHHostKey serves POST /api/ssh/connections/{id}/host-key with
// {accept:true, fingerprint:"SHA256:..."}. The server re-probes the actual
// host key and only persists it when it matches the supplied fingerprint
// (otherwise 409), preventing a stale dialog from trusting a changed key.
func (s *Server) handleAcceptSSHHostKey(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的连接 id")
		return
	}
	var req struct {
		Accept      bool   `json:"accept"`
		Fingerprint string `json:"fingerprint"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !req.Accept {
		writeError(w, http.StatusBadRequest, "需要 accept:true 才能信任主机指纹")
		return
	}
	if !strings.HasPrefix(req.Fingerprint, "SHA256:") {
		writeError(w, http.StatusBadRequest, "需要提供 fingerprint（SHA256:...）")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	c, err := s.store.GetSSHConnection(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "SSH 连接不存在")
			return
		}
		s.log.Error("accept host key: get", "err", err)
		writeError(w, http.StatusInternalServerError, "读取 SSH 连接失败")
		return
	}
	var dev *scanner.Device
	if c.DeviceID != nil {
		if d, derr := s.store.GetDevice(ctx, *c.DeviceID); derr == nil {
			dev = &d
		}
	}
	_, effective := sshclient.EffectiveHost(c.Host, dev)
	if effective == "" {
		writeError(w, http.StatusBadRequest, "连接没有可用的主机地址")
		return
	}
	port := c.Port
	if port <= 0 {
		port = 22
	}
	obs, err := sshclient.ProbeHostKey(ctx, effective, port, 10*time.Second)
	if err != nil {
		s.log.Warn("accept host key: probe", "conn", id, "err", err)
		writeError(w, http.StatusBadGateway, "无法连接主机以核对指纹："+friendlyDialError(err))
		return
	}
	if obs.Fingerprint != req.Fingerprint {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "主机当前指纹与确认的不一致", "code": "fingerprint_changed",
			"host_key_fingerprint": obs.Fingerprint, "host_key_algo": obs.Algo,
		})
		return
	}
	if err := s.store.UpdateSSHConnectionHostKey(ctx, id, obs.Fingerprint, obs.Algo); err != nil {
		s.log.Error("accept host key: update", "err", err)
		writeError(w, http.StatusInternalServerError, "保存主机指纹失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "host_key_fingerprint": obs.Fingerprint, "host_key_algo": obs.Algo,
	})
}
