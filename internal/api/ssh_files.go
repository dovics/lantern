package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/sshclient"
	"github.com/dovics/lantern/internal/store"
)

// fsCredRequest captures the optional credential/trust inputs shared by the
// file endpoints (query params or JSON body fields).
type fsCredRequest struct {
	TrustHostKey bool   `json:"trust_host_key"`
	Password     string `json:"password"`
	PrivateKey   string `json:"private_key"`
	Passphrase   string `json:"passphrase"`
}

// fsQueryTrust reports whether trust_host_key=1/true is in the query string.
func fsQueryTrust(r *http.Request) bool {
	v := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("trust_host_key")))
	return v == "1" || v == "true" || v == "yes"
}

// openFsSession resolves the connection, dials SSH and starts SFTP for a
// file endpoint. It writes the error response and returns nil on failure.
func (s *Server) openFsSession(w http.ResponseWriter, r *http.Request, temp *sshclient.TempCreds, trust bool) (*sshclient.Session, *store.SSHConnection) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的连接 id")
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	c, err := s.store.GetSSHConnection(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "SSH 连接不存在")
			return nil, nil
		}
		s.log.Error("fs: get connection", "err", err)
		writeError(w, http.StatusInternalServerError, "读取 SSH 连接失败")
		return nil, nil
	}
	resolved, opts, err := sshclient.ResolveDial(ctx, s.store, s.vault, c, temp, trust)
	if err != nil {
		if s.writeSSHError(w, err, true) {
			return nil, nil
		}
		writeError(w, http.StatusInternalServerError, "解析连接配置失败")
		return nil, nil
	}
	sess, err := sshclient.OpenSession(ctx, opts)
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
			return nil, nil
		}
		if errors.Is(err, sshclient.ErrInvalidPrivateKey) {
			writeError(w, http.StatusBadRequest, "私钥格式无法识别或口令错误")
			return nil, nil
		}
		if errors.Is(err, sshclient.ErrNoCredential) {
			writeError(w, http.StatusBadRequest, "该连接未保存凭据，请提供一次性密码或私钥")
			return nil, nil
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": friendlyDialError(err), "code": "connect_failed"})
		return nil, nil
	}
	if trust && c.HostKeyFingerprint == "" && sess.Observed.Fingerprint != "" {
		_ = s.store.UpdateSSHConnectionHostKey(context.Background(), c.ID, sess.Observed.Fingerprint, sess.Observed.Algo)
	}
	return sess, &resolved
}

// resolveFsPath cleans p (rejecting NUL); empty falls back to defaultDir then
// the SFTP login directory.
func resolveFsPath(sf *sshclient.SFTP, p, defaultDir string) (string, error) {
	cleaned, err := sshclient.CleanRemotePath(p)
	if err != nil {
		return "", err
	}
	if cleaned == "" {
		if dd, derr := sshclient.CleanRemotePath(defaultDir); derr == nil && dd != "" {
			return dd, nil
		}
		return sf.HomeDir()
	}
	return cleaned, nil
}

// fsErrorStatus maps common SFTP errors to HTTP statuses and Chinese messages.
func fsErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return http.StatusNotFound, "路径不存在"
	case errors.Is(err, os.ErrPermission):
		return http.StatusForbidden, "没有权限"
	case errors.Is(err, sshclient.ErrExists):
		return http.StatusConflict, "目标已存在"
	case errors.Is(err, sshclient.ErrNotEmpty):
		return http.StatusConflict, "目录非空（需要 recursive:true）"
	case errors.Is(err, sshclient.ErrNotDir):
		return http.StatusBadRequest, "目标是目录"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "操作超时"
	}
	return http.StatusBadGateway, "远端操作失败"
}

func writeFsError(w http.ResponseWriter, err error, code string) {
	status, msg := fsErrorStatus(err)
	if status == http.StatusConflict {
		writeJSON(w, status, map[string]any{"error": msg, "code": code})
		return
	}
	writeError(w, status, msg)
}

// handleFsList serves GET /api/ssh/connections/{id}/fs?path=.
func (s *Server) handleFsList(w http.ResponseWriter, r *http.Request) {
	temp := sshTempCreds(r, "", "", "")
	sess, conn := s.openFsSession(w, r, temp, fsQueryTrust(r))
	if sess == nil {
		return
	}
	defer sess.Close()
	dir, err := resolveFsPath(sess.SFTP, r.URL.Query().Get("path"), conn.DefaultDir)
	if err != nil {
		writeError(w, http.StatusBadRequest, "路径非法")
		return
	}
	fi, err := sess.SFTP.Stat(dir)
	if err != nil {
		writeFsError(w, err, "sftp")
		return
	}
	if !fi.Exists {
		writeError(w, http.StatusNotFound, "目录不存在")
		return
	}
	if !fi.IsDir {
		writeError(w, http.StatusBadRequest, "不是目录")
		return
	}
	entries, truncated, err := sess.SFTP.List(dir)
	if err != nil {
		writeFsError(w, err, "sftp")
		return
	}
	parent := ""
	if dir != "/" {
		parent = path.Dir(dir)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":      dir,
		"parent":    parent,
		"entries":   entries,
		"truncated": truncated,
	})
}

// handleFsStat serves GET /api/ssh/connections/{id}/fs/stat?path=.
func (s *Server) handleFsStat(w http.ResponseWriter, r *http.Request) {
	temp := sshTempCreds(r, "", "", "")
	sess, conn := s.openFsSession(w, r, temp, fsQueryTrust(r))
	if sess == nil {
		return
	}
	defer sess.Close()
	p, err := resolveFsPath(sess.SFTP, r.URL.Query().Get("path"), conn.DefaultDir)
	if err != nil {
		writeError(w, http.StatusBadRequest, "路径非法")
		return
	}
	st, err := sess.SFTP.Stat(p)
	if err != nil {
		writeFsError(w, err, "sftp")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

type fsMkdirRequest struct {
	Path string `json:"path"`
	Dir  string `json:"dir"`
	fsCredRequest
}

// handleFsMkdir serves POST /api/ssh/connections/{id}/fs/mkdir {path, dir?}.
func (s *Server) handleFsMkdir(w http.ResponseWriter, r *http.Request) {
	var req fsMkdirRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	temp := sshTempCreds(r, req.Password, req.PrivateKey, req.Passphrase)
	sess, conn := s.openFsSession(w, r, temp, req.TrustHostKey || fsQueryTrust(r))
	if sess == nil {
		return
	}
	defer sess.Close()
	base, err := resolveFsPath(sess.SFTP, req.Path, conn.DefaultDir)
	if err != nil {
		writeError(w, http.StatusBadRequest, "路径非法")
		return
	}
	dirName := req.Dir
	if dirName == "" {
		// Accept either {path:"/parent/newdir"} or {path:"/parent", dir:"newdir"}.
		// When dir is empty and path has a basename, treat path as the target.
		base = path.Clean(base)
	} else {
		if strings.ContainsRune(dirName, 0) || strings.ContainsAny(dirName, "/\\") || dirName == "." || dirName == ".." {
			writeError(w, http.StatusBadRequest, "非法目录名")
			return
		}
		base = path.Join(base, dirName)
	}
	if err := sess.SFTP.Mkdir(base); err != nil {
		writeFsError(w, err, "exists")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"path": base})
}

type fsRenameRequest struct {
	From string `json:"from"`
	To   string `json:"to"`
	fsCredRequest
}

// handleFsRename serves POST /api/ssh/connections/{id}/fs/rename {from, to}.
func (s *Server) handleFsRename(w http.ResponseWriter, r *http.Request) {
	var req fsRenameRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	temp := sshTempCreds(r, req.Password, req.PrivateKey, req.Passphrase)
	sess, _ := s.openFsSession(w, r, temp, req.TrustHostKey || fsQueryTrust(r))
	if sess == nil {
		return
	}
	defer sess.Close()
	from, err := resolveFsPath(sess.SFTP, req.From, "")
	if err != nil || from == "" {
		writeError(w, http.StatusBadRequest, "源路径非法")
		return
	}
	to, err := resolveFsPath(sess.SFTP, req.To, "")
	if err != nil || to == "" {
		writeError(w, http.StatusBadRequest, "目标路径非法")
		return
	}
	if err := sess.SFTP.Rename(from, to); err != nil {
		writeFsError(w, err, "exists")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type fsDeleteRequest struct {
	Paths     []string `json:"paths"`
	Recursive bool     `json:"recursive"`
	fsCredRequest
}

// handleFsDelete serves POST /api/ssh/connections/{id}/fs/delete {paths, recursive?}.
func (s *Server) handleFsDelete(w http.ResponseWriter, r *http.Request) {
	var req fsDeleteRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Paths) == 0 {
		writeError(w, http.StatusBadRequest, "paths 不能为空")
		return
	}
	temp := sshTempCreds(r, req.Password, req.PrivateKey, req.Passphrase)
	sess, _ := s.openFsSession(w, r, temp, req.TrustHostKey || fsQueryTrust(r))
	if sess == nil {
		return
	}
	defer sess.Close()
	cleaned := make([]string, 0, len(req.Paths))
	for _, p := range req.Paths {
		c, err := sshclient.CleanRemotePath(p)
		if err != nil || c == "" {
			writeError(w, http.StatusBadRequest, "路径非法")
			return
		}
		if c == "/" {
			writeError(w, http.StatusBadRequest, "不能删除根目录")
			return
		}
		cleaned = append(cleaned, c)
	}
	for _, p := range cleaned {
		if err := sess.SFTP.Delete(p, req.Recursive); err != nil {
			writeFsError(w, err, "exists")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleFsUpload serves POST /api/ssh/connections/{id}/fs/upload?path=<dir>&name=<file>[&overwrite=1].
// The request body is streamed directly to the remote file without touching
// local disk; a partial file is removed on failure.
func (s *Server) handleFsUpload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := q.Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "缺少 name 参数")
		return
	}
	if strings.ContainsAny(name, "/\\") || name == "." || name == ".." || strings.ContainsRune(name, 0) {
		writeError(w, http.StatusBadRequest, "非法文件名")
		return
	}
	overwrite := false
	if v := strings.ToLower(strings.TrimSpace(q.Get("overwrite"))); v == "1" || v == "true" || v == "yes" {
		overwrite = true
	}
	temp := sshTempCreds(r, "", "", "")
	sess, conn := s.openFsSession(w, r, temp, fsQueryTrust(r))
	if sess == nil {
		return
	}
	defer sess.Close()
	dir, err := resolveFsPath(sess.SFTP, q.Get("path"), conn.DefaultDir)
	if err != nil {
		writeError(w, http.StatusBadRequest, "路径非法")
		return
	}
	full, size, err := sess.SFTP.Upload(r.Context(), dir, name, r.Body, overwrite)
	if err != nil {
		if errors.Is(err, sshclient.ErrExists) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "目标已存在", "code": "exists"})
			return
		}
		if r.Context().Err() != nil {
			return
		}
		status, msg := fsErrorStatus(err)
		if status == http.StatusBadGateway {
			msg = "上传失败"
		}
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"path": full, "size": size})
}

// handleFsDownload serves GET /api/ssh/connections/{id}/fs/download?path=<file>.
// Only regular files are allowed; the response is streamed with attachment
// headers and nosniff.
func (s *Server) handleFsDownload(w http.ResponseWriter, r *http.Request) {
	temp := sshTempCreds(r, "", "", "")
	sess, conn := s.openFsSession(w, r, temp, fsQueryTrust(r))
	if sess == nil {
		return
	}
	defer sess.Close()
	p, err := resolveFsPath(sess.SFTP, r.URL.Query().Get("path"), conn.DefaultDir)
	if err != nil {
		writeError(w, http.StatusBadRequest, "路径非法")
		return
	}
	st, err := sess.SFTP.Stat(p)
	if err != nil {
		writeFsError(w, err, "sftp")
		return
	}
	if !st.Exists {
		writeError(w, http.StatusNotFound, "文件不存在")
		return
	}
	if st.IsDir {
		writeError(w, http.StatusBadRequest, "目录不能直接下载")
		return
	}
	f, err := sess.SFTP.OpenRead(p)
	if err != nil {
		writeFsError(w, err, "sftp")
		return
	}
	defer f.Close()
	name := path.Base(p)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", formatAttachmentDisposition(name))
	if st.Size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(st.Size, 10))
	}
	w.WriteHeader(http.StatusOK)
	buf := make([]byte, 32*1024)
	for {
		if r.Context().Err() != nil {
			return
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
		}
		if rerr != nil {
			return
		}
	}
}

// formatAttachmentDisposition builds: attachment; filename="fallback";
// filename*=UTF-8''<pct-encoded>. The ASCII fallback strips quotes/controls.
func formatAttachmentDisposition(name string) string {
	fallback := make([]rune, 0, len(name))
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' || r > 0x7e {
			fallback = append(fallback, '_')
			continue
		}
		fallback = append(fallback, r)
	}
	fb := string(fallback)
	if fb == "" {
		fb = "download"
	}
	encoded := url.PathEscape(name)
	encoded = strings.ReplaceAll(encoded, "+", "%20")
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fb, encoded)
}

// ensure encoding/json stays referenced if only used via helpers above.
var _ = json.Valid
var _ = mime.TypeByExtension
