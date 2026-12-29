package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/auth"
	"github.com/dovics/lantern/internal/sshclient"
	"github.com/dovics/lantern/internal/store"
	"github.com/gorilla/websocket"
)

// Terminal concurrency limits and token TTL (spec §5).
const (
	MaxConcurrentTerminals = 8
	connectTokenTTL        = 60 * time.Second
)

// connectToken holds a pre-validated terminal credential sealed at prepare
// time. It is reusable within its 60s lifetime and every WS connection using
// it dials a fresh SSH connection.
type connectToken struct {
	connectionID int64
	host         string
	port         int
	username     string
	term         string
	cols         int
	rows         int
	// creds are the resolved credentials to dial with (saved secret decrypted
	// at prepare time or temporary credentials). Kept only in memory.
	creds        sshclient.Credentials
	fingerprint  string
	trustHostKey bool
	expiresAt    time.Time
}

// decodeBase64String decodes standard base64 (with or without padding) used by
// the X-Ssh-Temp-Cred header.
func decodeBase64String(s string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

type terminalPrepareRequest struct {
	Cols         int    `json:"cols"`
	Rows         int    `json:"rows"`
	TrustHostKey bool   `json:"trust_host_key"`
	Password     string `json:"password"`
	PrivateKey   string `json:"private_key"`
	Passphrase   string `json:"passphrase"`
}

// handleTerminalPrepare serves POST /api/ssh/connections/{id}/terminal/prepare.
// It validates existence (404), credentials (vault locked -> 423), host key
// (untrusted/mismatch -> 409; trust_host_key accepts and persists an untrusted
// key) and concurrency (429), then returns a reusable 60s connect_token.
func (s *Server) handleTerminalPrepare(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的连接 id")
		return
	}
	var req terminalPrepareRequest
	if r.Body != nil {
		if err := decodeOptionalJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	c, err := s.store.GetSSHConnection(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "SSH 连接不存在")
			return
		}
		s.log.Error("terminal prepare: get", "err", err)
		writeError(w, http.StatusInternalServerError, "读取 SSH 连接失败")
		return
	}
	if s.terminalCapacityFull() {
		writeError(w, http.StatusTooManyRequests, "同时打开的终端过多")
		return
	}
	temp := sshTempCreds(r, req.Password, req.PrivateKey, req.Passphrase)
	resolvedConn, opts, err := sshclient.ResolveDial(ctx, s.store, s.vault, c, temp, req.TrustHostKey)
	if err != nil {
		if s.writeSSHError(w, err, true) {
			return
		}
		writeError(w, http.StatusInternalServerError, "解析连接配置失败")
		return
	}
	// Probe once to verify credentials and host key before issuing the token
	// (so the WS handshake never has to report business errors).
	probe, err := sshclient.Dial(ctx, opts)
	if err != nil {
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
			return
		}
		if errors.Is(err, sshclient.ErrInvalidPrivateKey) {
			writeError(w, http.StatusBadRequest, "私钥格式无法识别或口令错误")
			return
		}
		if errors.Is(err, sshclient.ErrNoCredential) {
			writeError(w, http.StatusBadRequest, "该连接未保存凭据，请提供一次性密码或私钥")
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": friendlyDialError(err), "code": "connect_failed"})
		return
	}
	observed := probe.Observed
	_ = probe.Client.Close()
	trusted := false
	if resolvedConn.HostKeyFingerprint != "" {
		trusted = resolvedConn.HostKeyFingerprint == observed.Fingerprint
	} else if req.TrustHostKey {
		// Accept and persist the new host key on this successful prepare.
		if err := s.store.UpdateSSHConnectionHostKey(ctx, c.ID, observed.Fingerprint, observed.Algo); err != nil {
			s.log.Warn("terminal prepare: save host key", "id", c.ID, "err", err)
		}
		trusted = true
	}
	if !trusted {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "主机指纹未信任", "code": "host_key_untrusted",
			"host_key_fingerprint": observed.Fingerprint, "host_key_algo": observed.Algo,
		})
		return
	}
	cols, rows := req.Cols, req.Rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	token, _, err := auth.GenerateToken()
	if err != nil {
		s.log.Error("terminal prepare: token", "err", err)
		writeError(w, http.StatusInternalServerError, "生成终端令牌失败")
		return
	}
	tok := &connectToken{
		connectionID: c.ID,
		host:         resolvedConn.Host,
		port:         resolvedConn.Port,
		username:     c.Username,
		term:         c.TerminalType,
		cols:         cols,
		rows:         rows,
		creds:        opts.Creds,
		fingerprint:  observed.Fingerprint,
		trustHostKey: true,
		expiresAt:    time.Now().Add(connectTokenTTL),
	}
	s.termMu.Lock()
	for k, v := range s.termTokens {
		if time.Now().After(v.expiresAt) {
			delete(s.termTokens, k)
		}
	}
	s.termTokens[token] = tok
	s.termMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"connect_token": token,
		"expires_in":    int(connectTokenTTL.Seconds()),
		"host":          resolvedConn.Host,
		"port":          resolvedConn.Port,
		"username":      c.Username,
	})
}

// terminalCapacityFull reports whether MaxConcurrentTerminals is reached.
func (s *Server) terminalCapacityFull() bool {
	s.termMu.Lock()
	defer s.termMu.Unlock()
	return s.termActive >= MaxConcurrentTerminals
}

func (s *Server) acquireTerminalSlot() bool {
	s.termMu.Lock()
	defer s.termMu.Unlock()
	if s.termActive >= MaxConcurrentTerminals {
		return false
	}
	s.termActive++
	return true
}

func (s *Server) releaseTerminalSlot() {
	s.termMu.Lock()
	if s.termActive > 0 {
		s.termActive--
	}
	s.termMu.Unlock()
}

func (s *Server) lookupConnectToken(token string) (*connectToken, bool) {
	s.termMu.Lock()
	defer s.termMu.Unlock()
	tok, ok := s.termTokens[token]
	if !ok {
		return nil, false
	}
	if time.Now().After(tok.expiresAt) {
		delete(s.termTokens, token)
		return nil, false
	}
	return tok, true
}

// wsUpgrader upgrades the terminal WebSocket with same-origin checks.
var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     checkSameOriginWS,
}

// checkSameOriginWS accepts only same-origin handshakes (Origin host matches
// the request Host). A missing Origin (non-browser client) is allowed.
func checkSameOriginWS(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	host := r.Host
	if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
		host = fh
	}
	if i := indexOf(origin, "://"); i >= 0 {
		return origin[i+3:] == host
	}
	return false
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

type wsClientMsg struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

type wsServerMsg struct {
	Type   string `json:"type"`
	Data   string `json:"data,omitempty"`
	Code   int    `json:"code,omitempty"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
}

// handleTerminalWS serves GET /api/ssh/connections/{id}/terminal?token=&cols=&rows.
// Token validation happens before upgrade (401); business preconditions were
// checked by terminal/prepare.
func (s *Server) handleTerminalWS(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的连接 id")
		return
	}
	token := r.URL.Query().Get("token")
	if token == "" {
		writeError(w, http.StatusUnauthorized, "缺少终端令牌")
		return
	}
	tok, ok := s.lookupConnectToken(token)
	if !ok || tok.connectionID != id {
		writeError(w, http.StatusUnauthorized, "终端令牌无效或已过期")
		return
	}
	if s.terminalCapacityFull() {
		writeError(w, http.StatusTooManyRequests, "同时打开的终端过多")
		return
	}
	if !wsUpgrader.CheckOrigin(r) {
		writeError(w, http.StatusForbidden, "跨站 WebSocket 被拒绝")
		return
	}
	if !s.acquireTerminalSlot() {
		writeError(w, http.StatusTooManyRequests, "同时打开的终端过多")
		return
	}
	cols := tok.cols
	rows := tok.rows
	if v, err := strconv.Atoi(r.URL.Query().Get("cols")); err == nil && v > 0 {
		cols = v
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("rows")); err == nil && v > 0 {
		rows = v
	}
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		s.releaseTerminalSlot()
		return
	}
	defer conn.Close()
	s.runTerminalSession(r.Context(), conn, tok, cols, rows)
}

// runTerminalSession bridges one WebSocket to one SSH PTY shell. It releases
// the concurrency slot when done.
func (s *Server) runTerminalSession(reqCtx context.Context, ws *websocket.Conn, tok *connectToken, cols, rows int) {
	defer s.releaseTerminalSlot()
	dctx, dcancel := context.WithTimeout(reqCtx, 20*time.Second)
	dialed, err := sshclient.Dial(dctx, sshclient.DialOptions{
		Host:               tok.host,
		Port:               tok.port,
		Username:           tok.username,
		Creds:              tok.creds,
		TrustedFingerprint: tok.fingerprint,
		TrustHostKey:       tok.trustHostKey,
	})
	dcancel()
	if err != nil {
		writeWSMessage(ws, wsServerMsg{Type: "error", Error: friendlyDialError(err)})
		return
	}
	defer dialed.Client.Close()
	shell, err := sshclient.StartShell(dialed.Client, sshclient.ShellOptions{
		Term: termOrDefault(tok.term), Cols: cols, Rows: rows,
	})
	if err != nil {
		writeWSMessage(ws, wsServerMsg{Type: "error", Error: "启动远端 Shell 失败: " + err.Error()})
		return
	}
	writeWSMessage(ws, wsServerMsg{Type: "ready"})

	var writeMu sync.Mutex
	send := func(m wsServerMsg) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.WriteJSON(m)
	}

	// WS -> SSH.
	wsDone := make(chan struct{})
	go func() {
		defer close(wsDone)
		for {
			_, data, rerr := ws.ReadMessage()
			if rerr != nil {
				return
			}
			var msg wsClientMsg
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch msg.Type {
			case "data":
				raw, derr := base64.StdEncoding.DecodeString(msg.Data)
				if derr != nil {
					raw, derr = base64.RawStdEncoding.DecodeString(msg.Data)
				}
				if derr != nil || len(raw) == 0 {
					continue
				}
				if _, werr := shell.Write(raw); werr != nil {
					return
				}
			case "resize":
				if msg.Cols > 0 && msg.Rows > 0 {
					_ = shell.Resize(msg.Cols, msg.Rows)
				}
			case "close":
				return
			}
		}
	}()

	// SSH -> WS.
	sshDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, rerr := shell.Read(buf)
			if n > 0 {
				send(wsServerMsg{Type: "data", Data: base64.StdEncoding.EncodeToString(buf[:n])})
			}
			if rerr != nil {
				if rerr == io.EOF {
					sshDone <- nil
				} else {
					sshDone <- rerr
				}
				return
			}
		}
	}()

	var exitCode int
	reason := ""
	select {
	case werr := <-sshDone:
		waitErr := shell.Wait()
		if werr != nil {
			reason = werr.Error()
		}
		exitCode = exitStatusFromErr(waitErr)
		if waitErr != nil && exitCode == 0 {
			reason = waitErr.Error()
		}
	case <-wsDone:
		_ = shell.Close()
		waitErr := shell.Wait()
		exitCode = exitStatusFromErr(waitErr)
		if waitErr != nil && exitCode == 0 {
			reason = waitErr.Error()
		}
	case <-reqCtx.Done():
		_ = shell.Close()
	}
	_ = shell.Close()
	_ = ws.Close()
	send(wsServerMsg{Type: "exit", Code: exitCode, Reason: reason})
}

// writeWSMessage writes one JSON server message, ignoring errors.
func writeWSMessage(ws *websocket.Conn, m wsServerMsg) {
	_ = ws.WriteJSON(m)
}

// exitStatusFromErr extracts the exit code from an ssh Wait error.
func exitStatusFromErr(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := err.(interface{ ExitStatus() int }); ok {
		return ee.ExitStatus()
	}
	return 0
}

func termOrDefault(t string) string {
	if t == "" {
		return "xterm-256color"
	}
	return t
}
