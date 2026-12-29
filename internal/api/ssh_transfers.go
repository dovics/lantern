package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/sshclient"
	"github.com/dovics/lantern/internal/store"
)

// sshTransferView is the transfer JSON with connection names for display.
type sshTransferView struct {
	store.SSHTransfer
	SrcConnectionName string `json:"src_connection_name"`
	DstConnectionName string `json:"dst_connection_name"`
}

type transferCreateRequest struct {
	SrcConnectionID int64  `json:"src_connection_id"`
	SrcPath         string `json:"src_path"`
	DstConnectionID int64  `json:"dst_connection_id"`
	DstPath         string `json:"dst_path"`
	Mode            string `json:"mode"`
	Overwrite       bool   `json:"overwrite"`
	TrustSrcHostKey bool   `json:"trust_src_host_key"`
	TrustDstHostKey bool   `json:"trust_dst_host_key"`
}

// transferError writes the HTTP response for a transfer admission error.
func (s *Server) writeTransferError(w http.ResponseWriter, err error) {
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
	switch {
	case errors.Is(err, sshclient.ErrTransferSamePath):
		writeError(w, http.StatusBadRequest, "源路径与目标路径相同")
	case errors.Is(err, sshclient.ErrTransferNeedsSecret):
		writeError(w, http.StatusBadRequest, "设备间传输需要已保存凭据的连接")
	case errors.Is(err, sshclient.ErrTransferNotFoundConn):
		writeError(w, http.StatusBadRequest, "源或目标连接不存在")
	case errors.Is(err, sshclient.ErrTransferRunning):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "相同传输正在进行中", "code": "duplicate"})
	case errors.Is(err, sshclient.ErrTransferTooMany):
		writeError(w, http.StatusTooManyRequests, "传输任务过多")
	case errors.Is(err, sshclient.ErrExists):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "目标已存在", "code": "exists"})
	case errors.Is(err, sshclient.ErrNoCredential), errors.Is(err, sshclient.ErrInvalidPrivateKey):
		writeError(w, http.StatusBadRequest, "连接凭据无效")
	case errors.Is(err, sshclient.ErrHostEmpty):
		writeError(w, http.StatusBadRequest, "连接没有可用的主机地址")
	default:
		var te *sshclient.TransferError
		if errors.As(err, &te) {
			if errors.Is(te.Err, context.Canceled) {
				writeError(w, http.StatusGatewayTimeout, "连接超时")
				return
			}
			writeError(w, http.StatusBadGateway, te.Error())
			return
		}
		var ve interface{ Error() string }
		_ = ve
		msg := err.Error()
		if strings.Contains(msg, "路径") {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		s.log.Error("transfer error", "err", err)
		writeError(w, http.StatusInternalServerError, "创建传输任务失败")
	}
}

// handleCreateTransfer serves POST /api/ssh/transfers.
func (s *Server) handleCreateTransfer(w http.ResponseWriter, r *http.Request) {
	var req transferCreateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.SrcConnectionID <= 0 || req.DstConnectionID <= 0 {
		writeError(w, http.StatusBadRequest, "需要 src_connection_id 与 dst_connection_id")
		return
	}
	srcPath, err := sshclient.CleanRemotePath(req.SrcPath)
	if err != nil || srcPath == "" {
		writeError(w, http.StatusBadRequest, "源路径非法或为空")
		return
	}
	dstPath, err := sshclient.CleanRemotePath(req.DstPath)
	if err != nil || dstPath == "" {
		writeError(w, http.StatusBadRequest, "目标路径非法或为空")
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "copy"
	}
	if mode != "copy" && mode != "move" {
		writeError(w, http.StatusBadRequest, "mode 必须是 copy 或 move")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	tr, err := s.transfers.StartTransfer(ctx, sshclient.TransferRequest{
		SrcConnectionID: req.SrcConnectionID,
		SrcPath:         srcPath,
		DstConnectionID: req.DstConnectionID,
		DstPath:         dstPath,
		Mode:            mode,
		Overwrite:       req.Overwrite,
		TrustSrcHostKey: req.TrustSrcHostKey,
		TrustDstHostKey: req.TrustDstHostKey,
	})
	if err != nil {
		s.writeTransferError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"transfer_id": tr.ID,
		"status":      tr.Status,
		"kind":        tr.Kind,
	})
}

// handleListTransfers serves GET /api/ssh/transfers?limit=20.
func (s *Server) handleListTransfers(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 200 {
		limit = 200
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	list, err := s.store.ListSSHTransfers(ctx, limit)
	if err != nil {
		s.log.Error("list transfers", "err", err)
		writeError(w, http.StatusInternalServerError, "读取传输记录失败")
		return
	}
	// Connection names for display.
	names := map[int64]string{}
	if conns, cerr := s.store.ListSSHConnections(ctx); cerr == nil {
		for _, c := range conns {
			names[c.ID] = c.Name
		}
	}
	out := make([]sshTransferView, 0, len(list))
	for _, t := range list {
		v := sshTransferView{SSHTransfer: t}
		if t.SrcConnectionID != nil {
			v.SrcConnectionName = names[*t.SrcConnectionID]
		}
		if t.DstConnectionID != nil {
			v.DstConnectionName = names[*t.DstConnectionID]
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"transfers": out, "count": len(out)})
}

// handleCancelTransfer serves POST /api/ssh/transfers/{id}/cancel.
func (s *Server) handleCancelTransfer(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的传输 id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	tr, err := s.store.GetSSHTransfer(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "传输记录不存在")
			return
		}
		s.log.Error("cancel transfer: get", "err", err)
		writeError(w, http.StatusInternalServerError, "读取传输记录失败")
		return
	}
	if tr.Status != "running" {
		writeError(w, http.StatusConflict, "任务已结束")
		return
	}
	if !s.transfers.Cancel(id) {
		// Row says running but the manager has no active goroutine (e.g. after a
		// restart before recovery ran): mark it failed.
		tr.Status = "failed"
		tr.Error = "传输任务已不在运行"
		tr.FinishedAt = time.Now().Unix()
		_ = s.store.UpdateSSHTransfer(ctx, tr)
		writeError(w, http.StatusConflict, "任务已结束")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleDeleteTransfer serves DELETE /api/ssh/transfers/{id}: only finished
// records can be deleted (running -> 409).
func (s *Server) handleDeleteTransfer(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "无效的传输 id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	tr, err := s.store.GetSSHTransfer(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "传输记录不存在")
			return
		}
		s.log.Error("delete transfer: get", "err", err)
		writeError(w, http.StatusInternalServerError, "读取传输记录失败")
		return
	}
	if tr.Status == "running" {
		writeError(w, http.StatusConflict, "任务仍在进行中，请先取消")
		return
	}
	if err := s.store.DeleteSSHTransfer(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "传输记录不存在")
			return
		}
		s.log.Error("delete transfer", "err", err)
		writeError(w, http.StatusInternalServerError, "删除传输记录失败")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
