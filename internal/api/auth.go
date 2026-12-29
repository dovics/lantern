package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/auth"
	"github.com/dovics/lantern/internal/store"
)

// SessionCookieName is the login session cookie (spec §2).
const SessionCookieName = "lantern_session"

// CsrfHeader is required on every non-GET/HEAD/OPTIONS /api/* request.
const CsrfHeader = "X-Lantern-Csrf"

// authDisabledUserID marks requests passed through when AuthDisabled is set.
const authDisabledSessionMarker = "auth-disabled"

// errAuthNotReady is returned when the auth components are missing.
var errAuthNotReady = errors.New("auth not configured")

// TrustedProxyHeaders may carry the real client IP behind a reverse proxy.
var clientIPHeaders = []string{"X-Forwarded-For", "X-Real-IP"}

// clientIP extracts the caller's IP for the login rate limiter.
func clientIP(r *http.Request) string {
	for _, h := range []string{"X-Real-IP"} {
		if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
			return v
		}
	}
	if v := r.Header.Get("X-Forwarded-For"); v != "" {
		if first, _, ok := strings.Cut(v, ","); ok {
			if s := strings.TrimSpace(first); s != "" {
				return s
			}
		} else if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	host, _, err := splitHostPortLoose(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func splitHostPortLoose(addr string) (string, string, error) {
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		// Handle [::1]:1234.
		if strings.HasPrefix(addr, "[") {
			if j := strings.Index(addr, "]"); j > 0 {
				return addr[1:j], addr[j+1:], nil
			}
		}
		return addr[:i], addr[i+1:], nil
	}
	return addr, "", errors.New("no port")
}

// --- middleware ---

// isPublicAPIPath reports whether path is exempt from login.
func isPublicAPIPath(p string) bool {
	if p == "/api/health" {
		return true
	}
	return p == "/api/auth" || strings.HasPrefix(p, "/api/auth/")
}

// authMiddleware enforces login, CSRF and vault lock policy for /api/* paths.
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.authDisabled {
			next.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			// Static frontend resources are public.
			next.ServeHTTP(w, r)
			return
		}
		if !isPublicAPIPath(r.URL.Path) {
			if !s.authenticated(r) {
				writeError(w, http.StatusUnauthorized, "未登录")
				return
			}
		}
		// CSRF: every mutating /api/* request must carry X-Lantern-Csrf: 1,
		// including /api/auth/* (login/setup are cross-site form-postable too).
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if r.Header.Get(CsrfHeader) != "1" {
				writeError(w, http.StatusForbidden, "缺少 CSRF 校验头")
				return
			}
		}
		// Vault lock: SSH operational endpoints answer 423 when the vault has
		// no KEK. Connection CRUD/list stay readable; saving a secret does not.
		if s.vaultLocked(r) && sshNeedsVault(r) {
			writeJSON(w, http.StatusLocked, map[string]any{
				"error": "需要重新输入密码解锁凭据", "code": "locked",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sshNeedsVault reports whether the request targets an SSH endpoint that
// requires decrypted credentials (or encrypting new credentials). Pure
// configuration endpoints (GET/POST/PUT/DELETE /api/ssh/connections and
// host-key) stay usable while locked, except POST/PUT that carry a secret
// (handled inside the handlers via s.vault.Locked()).
func sshNeedsVault(r *http.Request) bool {
	p := r.URL.Path
	if !strings.HasPrefix(p, "/api/ssh/") {
		return false
	}
	rest := strings.TrimPrefix(p, "/api/ssh/")
	switch rest {
	case "connections", "transfers":
		// POST /api/ssh/transfers always needs the vault; POST connections only
		// needs it when it carries a secret (checked in the handler).
		if rest == "transfers" {
			return true
		}
		return false
	}
	// Connection sub-resources:
	//   connections/{id}/test
	//   connections/{id}/host-key   (no vault needed: probes host key only)
	//   connections/{id}/terminal...  (prepare needs vault; WS token was issued after prepare)
	//   connections/{id}/fs...
	if strings.HasSuffix(rest, "/host-key") {
		return false
	}
	if strings.Contains(rest, "/terminal") {
		// WS upgrade with a valid token does not need the vault (credentials
		// are not in the token; the connection is dialed with the saved secret
		// or the temp creds sealed at prepare time... see ssh_terminal.go).
		// Keep prepare locked.
		return strings.HasSuffix(rest, "/prepare")
	}
	if strings.HasSuffix(rest, "/test") || strings.HasPrefix(rest, "connections/") {
		return true
	}
	return false
}

// vaultLocked reports whether the credential vault is currently locked.
func (s *Server) vaultLocked(r *http.Request) bool {
	if s.authDisabled || s.vault == nil {
		return false
	}
	return s.vault.Locked()
}

// authenticated checks the session cookie (or the AuthDisabled bypass).
func (s *Server) authenticated(r *http.Request) bool {
	if s.authDisabled {
		return true
	}
	if s.sessions == nil {
		return false
	}
	_, ok := s.sessionFromRequest(r)
	return ok
}

// sessionFromRequest validates the session cookie and returns the session.
func (s *Server) sessionFromRequest(r *http.Request) (store.AuthSession, bool) {
	if s.authDisabled || s.sessions == nil {
		return store.AuthSession{}, false
	}
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return store.AuthSession{}, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	sess, err := s.sessions.Validate(ctx, c.Value)
	if err != nil {
		return store.AuthSession{}, false
	}
	return sess, true
}

// setSessionCookie writes the login cookie with the spec attributes.
func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expiresAt time.Time) {
	ttl := int(s.sessionTTL().Seconds())
	if ttl < 1 {
		ttl = 60
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   ttl,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) sessionTTL() time.Duration {
	if s.sessions != nil {
		if ttl := s.sessions.TTL(); ttl > 0 {
			return ttl
		}
	}
	return auth.DefaultSessionTTL
}

// --- handlers ---

type authStatusResponse struct {
	Authenticated bool `json:"authenticated"`
	SetupRequired bool `json:"setup_required"`
	Unlocked      bool `json:"unlocked"`
}

// handleAuthStatus serves GET /api/auth/status.
func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	resp := authStatusResponse{}
	if s.authDisabled {
		resp.Authenticated = true
		resp.Unlocked = true
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if s.store != nil {
		if _, err := s.store.GetAuthUser(ctx); errors.Is(err, store.ErrNotFound) {
			resp.SetupRequired = true
		} else if err != nil {
			s.log.Error("auth status: get user", "err", err)
			writeError(w, http.StatusInternalServerError, "读取登录状态失败")
			return
		}
	}
	if resp.SetupRequired {
		// No admin account yet: no session can exist.
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if sess, ok := s.sessionFromRequest(r); ok {
		resp.Authenticated = true
		_ = sess
	}
	if s.vault != nil && !s.vault.Locked() {
		resp.Unlocked = true
	}
	writeJSON(w, http.StatusOK, resp)
}

type authPasswordRequest struct {
	Password string `json:"password"`
}

const minPasswordLen = 8

// handleAuthSetup serves POST /api/auth/setup: create the admin account and
// log in directly. Returns 409 when an account already exists.
func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	if s.authDisabled {
		writeError(w, http.StatusConflict, "认证已禁用")
		return
	}
	var req authPasswordRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len([]rune(req.Password)) < minPasswordLen {
		writeError(w, http.StatusBadRequest, "密码至少需要 8 个字符")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if _, err := s.store.GetAuthUser(ctx); err == nil {
		writeError(w, http.StatusConflict, "管理员账号已存在")
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		s.log.Error("auth setup: get user", "err", err)
		writeError(w, http.StatusInternalServerError, "创建管理员账号失败")
		return
	}
	salt, err := auth.GenerateSalt()
	if err != nil {
		s.log.Error("auth setup: salt", "err", err)
		writeError(w, http.StatusInternalServerError, "创建管理员账号失败")
		return
	}
	hash := auth.HashPasswordWithSalt(req.Password, salt)
	if _, err := s.store.CreateAuthUser(ctx, hash, salt); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") || strings.Contains(strings.ToLower(err.Error()), "constraint") {
			writeError(w, http.StatusConflict, "管理员账号已存在")
			return
		}
		s.log.Error("auth setup: create user", "err", err)
		writeError(w, http.StatusInternalServerError, "创建管理员账号失败")
		return
	}
	if err := s.vault.SetKEK(auth.DeriveKEK(req.Password, salt)); err != nil {
		s.log.Error("auth setup: vault", "err", err)
	}
	token, exp, err := s.sessions.Create(ctx)
	if err != nil {
		s.log.Error("auth setup: create session", "err", err)
		writeError(w, http.StatusInternalServerError, "创建会话失败")
		return
	}
	s.setSessionCookie(w, r, token, exp)
	writeJSON(w, http.StatusOK, authStatusResponse{Authenticated: true, SetupRequired: false, Unlocked: true})
}

// handleAuthLogin serves POST /api/auth/login: verify the admin password,
// derive the KEK into the vault and issue a new session. Rate-limited per
// client IP (5 failures / 15 min -> 429 + Retry-After). When called with an
// existing valid session (unlock flow), the same session is kept and renewed.
func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if s.authDisabled {
		writeJSON(w, http.StatusOK, authStatusResponse{Authenticated: true, Unlocked: true})
		return
	}
	ip := clientIP(r)
	if s.limiter != nil {
		if ok, retry := s.limiter.Allow(ip); !ok {
			secs := int(retry.Seconds())
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"error": "登录失败次数过多，请稍后再试", "retry_after": secs,
			})
			return
		}
	}
	var req authPasswordRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Password == "" {
		writeError(w, http.StatusBadRequest, "密码不能为空")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	user, err := s.store.GetAuthUser(ctx)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "尚未设置管理员密码", "code": "setup_required"})
			return
		}
		s.log.Error("auth login: get user", "err", err)
		writeError(w, http.StatusInternalServerError, "登录失败")
		return
	}
	ok, err := auth.VerifyPassword(user.PasswordHash, req.Password)
	if err != nil {
		s.log.Error("auth login: verify hash", "err", err)
		writeError(w, http.StatusInternalServerError, "登录失败")
		return
	}
	if !ok {
		if s.limiter != nil {
			s.limiter.Fail(ip)
		}
		writeError(w, http.StatusUnauthorized, "密码错误")
		return
	}
	if s.limiter != nil {
		s.limiter.Success(ip)
	}
	if err := s.vault.SetKEK(auth.DeriveKEK(req.Password, user.KdfSalt)); err != nil {
		s.log.Error("auth login: vault", "err", err)
		writeError(w, http.StatusInternalServerError, "解锁凭据失败")
		return
	}
	// Unlock flow reuses the valid session when present; otherwise create one.
	if c, cerr := r.Cookie(SessionCookieName); cerr == nil && c.Value != "" {
		if _, verr := s.sessions.Validate(ctx, c.Value); verr == nil {
			writeJSON(w, http.StatusOK, authStatusResponse{Authenticated: true, Unlocked: true, SetupRequired: false})
			return
		}
	}
	token, exp, err := s.sessions.Create(ctx)
	if err != nil {
		s.log.Error("auth login: create session", "err", err)
		writeError(w, http.StatusInternalServerError, "创建会话失败")
		return
	}
	s.setSessionCookie(w, r, token, exp)
	writeJSON(w, http.StatusOK, authStatusResponse{Authenticated: true, Unlocked: true, SetupRequired: false})
}

// handleAuthLogout serves POST /api/auth/logout: revoke the current session
// and clear the cookie. When no sessions remain, the vault is locked.
func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if s.authDisabled {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	token := ""
	if c, err := r.Cookie(SessionCookieName); err == nil {
		token = c.Value
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if token != "" && s.sessions != nil {
		if err := s.sessions.Revoke(ctx, token); err != nil {
			s.log.Warn("auth logout: revoke", "err", err)
		}
	}
	s.clearSessionCookie(w)
	if n, err := s.store.CountAuthSessions(ctx); err == nil && n == 0 && s.vault != nil {
		s.vault.Clear()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type changePasswordRequest struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

// handleAuthPassword serves POST /api/auth/password: verify the current
// password (wrong -> 403), re-encrypt every saved connection secret with the
// new KEK, update the password hash/salt and revoke all other sessions.
func (s *Server) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	if s.authDisabled {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reencrypted": 0})
		return
	}
	var req changePasswordRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len([]rune(req.New)) < minPasswordLen {
		writeError(w, http.StatusBadRequest, "新密码至少需要 8 个字符")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	user, err := s.store.GetAuthUser(ctx)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusConflict, "尚未设置管理员密码")
			return
		}
		s.log.Error("auth password: get user", "err", err)
		writeError(w, http.StatusInternalServerError, "修改密码失败")
		return
	}
	ok, err := auth.VerifyPassword(user.PasswordHash, req.Current)
	if err != nil {
		s.log.Error("auth password: verify", "err", err)
		writeError(w, http.StatusInternalServerError, "修改密码失败")
		return
	}
	if !ok {
		writeError(w, http.StatusForbidden, "当前密码错误")
		return
	}
	// Decrypt every stored secret with the old KEK (must be unlocked) and
	// re-encrypt with the new one.
	if s.vault.Locked() {
		writeJSON(w, http.StatusLocked, map[string]any{"error": "需要重新输入密码解锁凭据", "code": "locked"})
		return
	}
	conns, err := s.store.ListSSHConnections(ctx)
	if err != nil {
		s.log.Error("auth password: list connections", "err", err)
		writeError(w, http.StatusInternalServerError, "修改密码失败")
		return
	}
	newSalt, err := auth.GenerateSalt()
	if err != nil {
		s.log.Error("auth password: salt", "err", err)
		writeError(w, http.StatusInternalServerError, "修改密码失败")
		return
	}
	newKEK := auth.DeriveKEK(req.New, newSalt)
	newSecrets := make(map[int64][]byte)
	for _, c := range conns {
		if len(c.Secret) == 0 {
			continue
		}
		plain, derr := s.vault.Decrypt(c.Secret)
		if derr != nil {
			s.log.Warn("auth password: decrypt connection secret", "id", c.ID, "err", derr)
			writeError(w, http.StatusInternalServerError, "旧凭据解密失败，无法重新加密")
			return
		}
		enc, eerr := auth.EncryptWithKEK(newKEK, plain)
		if eerr != nil {
			s.log.Error("auth password: encrypt", "err", eerr)
			writeError(w, http.StatusInternalServerError, "重新加密凭据失败")
			return
		}
		newSecrets[c.ID] = enc
	}
	newHash := auth.HashPasswordWithSalt(req.New, newSalt)
	if err := s.store.ChangeAuthPassword(ctx, newHash, newSalt, newSecrets); err != nil {
		s.log.Error("auth password: store update", "err", err)
		writeError(w, http.StatusInternalServerError, "修改密码失败")
		return
	}
	if err := s.vault.SetKEK(newKEK); err != nil {
		s.log.Error("auth password: vault", "err", err)
	}
	// Revoke every other session.
	token := ""
	if c, cerr := r.Cookie(SessionCookieName); cerr == nil {
		token = c.Value
	}
	if err := s.sessions.RevokeOtherThan(ctx, token); err != nil {
		s.log.Warn("auth password: revoke others", "err", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reencrypted": len(newSecrets)})
}
