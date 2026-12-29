package sshclient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/auth"
	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// TempCreds is a one-shot credential supplied with an HTTP request for a
// connection with no saved secret.
type TempCreds struct {
	Password   string
	PrivateKey string
	Passphrase string
}

// Present reports whether the caller supplied any temporary credential.
func (t *TempCreds) Present() bool {
	return t != nil && (t.Password != "" || t.PrivateKey != "")
}

// ErrNoCredential is returned when neither a saved secret nor a temporary
// credential is available for a connection.
var ErrNoCredential = errors.New("未提供登录凭据")

// ErrHostEmpty is returned when a connection has no resolvable host.
var ErrHostEmpty = errors.New("未配置主机地址")

// ResolveDial loads the device association (if any), resolves the effective
// host and builds DialOptions with credentials from the saved (encrypted)
// secret, the vault, or temporary credentials. The returned connection may be
// nil only when trustedFingerprint is empty and the caller just needs the
// effective host; callers with a connection handle pass it in.
func ResolveDial(ctx context.Context, st *store.Store, vault *auth.Vault, conn store.SSHConnection, temp *TempCreds, trustHostKey bool) (connCopy store.SSHConnection, opts DialOptions, err error) {
	connCopy = conn
	var dev *scanner.Device
	if conn.DeviceID != nil {
		if d, derr := st.GetDevice(ctx, *conn.DeviceID); derr == nil {
			dev = &d
		} else if !errors.Is(derr, store.ErrNotFound) {
			return connCopy, DialOptions{}, derr
		}
	}
	_, effective := EffectiveHost(conn.Host, dev)
	if effective == "" {
		return connCopy, DialOptions{}, ErrHostEmpty
	}
	creds, err := resolveCreds(conn, vault, temp)
	if err != nil {
		return connCopy, DialOptions{}, err
	}
	port := conn.Port
	if port <= 0 {
		port = 22
	}
	opts = DialOptions{
		Host:               effective,
		Port:               port,
		Username:           conn.Username,
		Creds:              creds,
		TrustedFingerprint: conn.HostKeyFingerprint,
		TrustHostKey:       trustHostKey,
	}
	connCopy.Port = port
	connCopy.Host = effective
	return connCopy, opts, nil
}

// resolveCreds picks temporary credentials when present, otherwise decrypts
// the saved secret via the vault.
func resolveCreds(conn store.SSHConnection, vault *auth.Vault, temp *TempCreds) (Credentials, error) {
	if temp.Present() {
		if temp.PrivateKey != "" {
			if _, _, err := ParsePrivateKey(temp.PrivateKey, temp.Passphrase); err != nil {
				return Credentials{}, err
			}
			return Credentials{AuthType: "key", PrivateKeyPEM: temp.PrivateKey, Passphrase: temp.Passphrase}, nil
		}
		return Credentials{AuthType: "password", Password: temp.Password}, nil
	}
	if len(conn.Secret) == 0 {
		return Credentials{}, ErrNoCredential
	}
	if vault == nil {
		return Credentials{}, auth.ErrVaultLocked
	}
	plain, err := vault.Decrypt(conn.Secret)
	if err != nil {
		return Credentials{}, err
	}
	creds, err := ParseSecret(conn.AuthType, plain)
	if err != nil {
		return Credentials{}, err
	}
	if creds.AuthType == "key" {
		if _, _, err := ParsePrivateKey(creds.PrivateKeyPEM, creds.Passphrase); err != nil {
			return Credentials{}, err
		}
	}
	return creds, nil
}

// SaveHostKeyIfTrusted persists a newly trusted host key fingerprint when the
// connection had none and the caller passed trustHostKey. It returns whether
// the store was updated.
func SaveHostKeyIfTrusted(ctx context.Context, st *store.Store, conn store.SSHConnection, obs HostKeyObserved, trustHostKey bool) bool {
	if !trustHostKey || conn.HostKeyFingerprint != "" || obs.Fingerprint == "" {
		return false
	}
	if err := st.UpdateSSHConnectionHostKey(ctx, conn.ID, obs.Fingerprint, obs.Algo); err != nil {
		return false
	}
	return true
}

// --- Transfer manager ---

// Transfer validation / admission errors.
var (
	ErrTransferSamePath     = errors.New("源路径与目标路径相同")
	ErrTransferRunning      = errors.New("相同传输正在进行中")
	ErrTransferTooMany      = errors.New("传输任务过多")
	ErrTransferNeedsSecret  = errors.New("设备间传输需要已保存凭据的连接")
	ErrTransferNotFoundConn = errors.New("连接不存在")
)

// TransferRequest is a device-to-device transfer request.
type TransferRequest struct {
	SrcConnectionID int64
	SrcPath         string
	DstConnectionID int64
	DstPath         string
	Mode            string // copy | move
	Overwrite       bool
	TrustSrcHostKey bool
	TrustDstHostKey bool
}

// TransferError wraps a host key error or remote error with context.
type TransferError struct {
	Err error
	// Phase is "src" or "dst" when the error belongs to one endpoint.
	Phase string
}

func (e *TransferError) Error() string { return e.Err.Error() }
func (e *TransferError) Unwrap() error { return e.Err }

// MaxConcurrentTransfers is the global running transfer limit.
const MaxConcurrentTransfers = 2

// ManagerOptions configures a TransferManager.
type ManagerOptions struct {
	Store  *store.Store
	Center *notify.Center
	Vault  *auth.Vault
	Logger *slog.Logger
	// Now overrides the clock (tests).
	Now func() time.Time
}

type activeTransfer struct {
	id      int64
	cancel  context.CancelFunc
	mu      sync.Mutex
	closers []func()
	done    chan struct{}
}

type TransferManager struct {
	store  *store.Store
	center *notify.Center
	vault  *auth.Vault
	log    *slog.Logger
	now    func() time.Time

	mu      sync.Mutex
	active  map[int64]*activeTransfer
	pending int
	maxConc int
}

// NewTransferManager creates a transfer manager. It does not start anything;
// call FailRunningTransfers on the store at startup for crash recovery.
func NewTransferManager(opts ManagerOptions) *TransferManager {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &TransferManager{
		store:   opts.Store,
		center:  opts.Center,
		vault:   opts.Vault,
		log:     log,
		now:     now,
		active:  make(map[int64]*activeTransfer),
		maxConc: MaxConcurrentTransfers,
	}
}

// RunningCount reports the number of active transfers.
func (m *TransferManager) RunningCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.active)
}

// StartTransfer validates the request, probes both endpoints synchronously
// (host keys, existence, kind, conflict) and starts the background copy. On
// success it returns the created transfer record (status running).
func (m *TransferManager) StartTransfer(ctx context.Context, req TransferRequest) (store.SSHTransfer, error) {
	if req.Mode != "move" {
		req.Mode = "copy"
	}
	if _, err := CleanRemotePath(req.SrcPath); err != nil {
		return store.SSHTransfer{}, err
	}
	if _, err := CleanRemotePath(req.DstPath); err != nil {
		return store.SSHTransfer{}, err
	}
	srcConn, err := m.store.GetSSHConnection(ctx, req.SrcConnectionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.SSHTransfer{}, ErrTransferNotFoundConn
		}
		return store.SSHTransfer{}, err
	}
	dstConn, err := m.store.GetSSHConnection(ctx, req.DstConnectionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.SSHTransfer{}, ErrTransferNotFoundConn
		}
		return store.SSHTransfer{}, err
	}
	if len(srcConn.Secret) == 0 || len(dstConn.Secret) == 0 {
		return store.SSHTransfer{}, ErrTransferNeedsSecret
	}
	if srcConn.ID == dstConn.ID {
		srcPath, _ := CleanRemotePath(req.SrcPath)
		dstPath, _ := CleanRemotePath(req.DstPath)
		// Resolve empty paths to the same default? Empty is handled by the
		// API layer (a transfer requires non-empty paths). Compare cleaned.
		if srcPath == dstPath {
			return store.SSHTransfer{}, ErrTransferSamePath
		}
	}
	// Same source/target/path already running.
	srcID, dstID := req.SrcConnectionID, req.DstConnectionID
	if running, err := m.store.HasRunningSSHTransfer(ctx, &srcID, req.SrcPath, &dstID, req.DstPath); err != nil {
		return store.SSHTransfer{}, err
	} else if running {
		return store.SSHTransfer{}, ErrTransferRunning
	}
	m.mu.Lock()
	if len(m.active)+m.pending >= m.maxConc {
		m.mu.Unlock()
		return store.SSHTransfer{}, ErrTransferTooMany
	}
	m.mu.Unlock()

	// Resolve and dial both endpoints synchronously to validate host keys and
	// discover the source kind / detect target conflicts before acknowledging.
	srcResolved, srcOpts, err := ResolveDial(ctx, m.store, m.vault, srcConn, nil, req.TrustSrcHostKey)
	if err != nil {
		return store.SSHTransfer{}, &TransferError{Err: err, Phase: "src"}
	}
	dstResolved, dstOpts, err := ResolveDial(ctx, m.store, m.vault, dstConn, nil, req.TrustDstHostKey)
	if err != nil {
		return store.SSHTransfer{}, &TransferError{Err: err, Phase: "dst"}
	}
	srcSess, err := OpenSession(ctx, srcOpts)
	if err != nil {
		return store.SSHTransfer{}, &TransferError{Err: err, Phase: "src"}
	}
	defer func() {
		if srcSess != nil {
			srcSess.Close()
		}
	}()
	dstSess, err := OpenSession(ctx, dstOpts)
	if err != nil {
		return store.SSHTransfer{}, &TransferError{Err: err, Phase: "dst"}
	}
	defer func() {
		if dstSess != nil {
			dstSess.Close()
		}
	}()
	// Persist newly trusted host keys only after successful dials.
	SaveHostKeyIfTrusted(ctx, m.store, srcResolved, srcSess.Observed, req.TrustSrcHostKey)
	SaveHostKeyIfTrusted(ctx, m.store, dstResolved, dstSess.Observed, req.TrustDstHostKey)

	srcPath, _ := CleanRemotePath(req.SrcPath)
	dstPath, _ := CleanRemotePath(req.DstPath)
	if srcPath == "" || dstPath == "" {
		return store.SSHTransfer{}, errors.New("源路径和目标路径不能为空")
	}
	srcInfo, err := srcSess.SFTP.Stat(srcPath)
	if err != nil {
		return store.SSHTransfer{}, &TransferError{Err: fmt.Errorf("读取源路径失败: %w", err), Phase: "src"}
	}
	if !srcInfo.Exists {
		return store.SSHTransfer{}, &TransferError{Err: os.ErrNotExist, Phase: "src"}
	}
	if srcInfo.IsSymlink {
		return store.SSHTransfer{}, &TransferError{Err: errors.New("源路径是符号链接，不支持传输"), Phase: "src"}
	}
	kind := "file"
	if srcInfo.IsDir {
		kind = "dir"
	}
	dstInfo, err := dstSess.SFTP.Stat(dstPath)
	if err != nil {
		return store.SSHTransfer{}, &TransferError{Err: fmt.Errorf("读取目标路径失败: %w", err), Phase: "dst"}
	}
	if dstInfo.Exists && !req.Overwrite {
		return store.SSHTransfer{}, ErrExists
	}
	// A same-connection move is a rename; target must not be an existing
	// directory for a file or vice versa (checked when launching).
	total := int64(0)
	if kind == "file" {
		total = srcInfo.Size
	} else {
		total = walkTotal(ctx, srcSess.SFTP, srcPath)
	}

	direction := req.Mode
	t := store.SSHTransfer{
		ConnectionID:     &req.SrcConnectionID,
		Direction:        direction,
		SrcKind:          "sftp",
		SrcConnectionID:  &req.SrcConnectionID,
		SrcPath:          srcPath,
		DstKind:          "sftp",
		DstConnectionID:  &req.DstConnectionID,
		DstPath:          dstPath,
		Kind:             kind,
		TotalBytes:       total,
		TransferredBytes: 0,
		Status:           "running",
		CreatedAt:        m.now().Unix(),
	}
	// Re-check the duplicate/concurrency window right before inserting to keep
	// the admission atomic across the synchronous probe.
	m.mu.Lock()
	if len(m.active)+m.pending >= m.maxConc {
		m.mu.Unlock()
		return store.SSHTransfer{}, ErrTransferTooMany
	}
	if running, rerr := m.store.HasRunningSSHTransfer(ctx, &srcID, srcPath, &dstID, dstPath); rerr == nil && running {
		m.mu.Unlock()
		return store.SSHTransfer{}, ErrTransferRunning
	}
	// Reserve a slot while inserting so concurrent requests cannot exceed the
	// limit. Reservations are tracked in pendingCount.
	m.pending++
	m.mu.Unlock()

	created, err := m.store.CreateSSHTransfer(ctx, t)
	if err != nil {
		m.mu.Lock()
		m.pending--
		m.mu.Unlock()
		return store.SSHTransfer{}, err
	}
	tctx, cancel := context.WithCancel(context.Background())
	slot := &activeTransfer{id: created.ID, cancel: cancel, done: make(chan struct{})}
	slot.closers = append(slot.closers, srcSess.Close, dstSess.Close)

	m.mu.Lock()
	m.pending--
	m.active[created.ID] = slot
	m.mu.Unlock()

	// Ownership of both sessions passes to the background goroutine.
	ownedSrc, ownedDst := srcSess, dstSess
	srcSess, dstSess = nil, nil
	go m.run(tctx, slot, created, req, ownedSrc, ownedDst)
	return created, nil
}

// walkTotal sums regular file sizes under root (symlinks skipped).
func walkTotal(ctx context.Context, sf *SFTP, root string) int64 {
	var total int64
	var walk func(dir string)
	walk = func(dir string) {
		if ctx.Err() != nil {
			return
		}
		infos, err := sf.Client.ReadDir(dir)
		if err != nil {
			return
		}
		for _, fi := range infos {
			if fi.Mode()&os.ModeSymlink != 0 {
				continue
			}
			full := path.Join(dir, fi.Name())
			if fi.IsDir() {
				walk(full)
			} else {
				total += fi.Size()
			}
		}
	}
	walk(root)
	return total
}

// Cancel asks a running transfer to stop. It returns false when the transfer
// is not active (unknown or already finished).
func (m *TransferManager) Cancel(id int64) bool {
	m.mu.Lock()
	a, ok := m.active[id]
	m.mu.Unlock()
	if !ok {
		return false
	}
	a.mu.Lock()
	cancel := a.cancel
	closers := append([]func(){}, a.closers...)
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// Close the SSH sessions to unblock any pending SFTP I/O.
	for _, fn := range closers {
		if fn != nil {
			fn()
		}
	}
	return true
}

// Wait blocks until the given transfer finishes (tests / graceful shutdown).
func (m *TransferManager) Wait(id int64) {
	m.mu.Lock()
	a, ok := m.active[id]
	m.mu.Unlock()
	if ok {
		<-a.done
	}
}

// WaitAll blocks until no transfer is active.
func (m *TransferManager) WaitAll() {
	for {
		m.mu.Lock()
		list := make([]*activeTransfer, 0, len(m.active))
		for _, a := range m.active {
			list = append(list, a)
		}
		m.mu.Unlock()
		if len(list) == 0 {
			return
		}
		for _, a := range list {
			<-a.done
		}
	}
}

type progressBroadcaster struct {
	center   *notify.Center
	transfer store.SSHTransfer
	lastAt   time.Time
	lastPct  int
	lastSent int64
	now      func() time.Time
	store    *store.Store
	log      *slog.Logger
}

func (p *progressBroadcaster) emit(t store.SSHTransfer, final bool) {
	now := p.now()
	pct := 0
	if t.TotalBytes > 0 {
		pct = int(t.TransferredBytes * 100 / t.TotalBytes)
		if pct > 100 {
			pct = 100
		}
	}
	if !final {
		if now.Sub(p.lastAt) < 250*time.Millisecond && pct-p.lastPct < 1 && t.TransferredBytes-p.lastSent < 32*1024 {
			return
		}
	}
	p.lastAt = now
	p.lastPct = pct
	p.lastSent = t.TransferredBytes
	p.transfer = t
	if p.store != nil {
		if err := p.store.UpdateSSHTransfer(context.Background(), t); err != nil {
			p.log.Warn("ssh transfer: update progress", "id", t.ID, "err", err)
		}
	}
	if p.center != nil {
		p.center.Broadcast(notify.Event{
			Type: notify.EventSSHTransfer,
			Payload: map[string]any{
				"transfer_id":       t.ID,
				"status":            t.Status,
				"total_bytes":       t.TotalBytes,
				"transferred_bytes": t.TransferredBytes,
				"error":             t.Error,
				"finished_at":       t.FinishedAt,
			},
		})
	}
}

func (m *TransferManager) run(ctx context.Context, slot *activeTransfer, t store.SSHTransfer, req TransferRequest, src, dst *Session) {
	defer func() {
		src.Close()
		dst.Close()
		m.mu.Lock()
		delete(m.active, t.ID)
		m.mu.Unlock()
		close(slot.done)
	}()

	pb := &progressBroadcaster{
		center:   m.center,
		transfer: t,
		lastAt:   time.Time{},
		lastPct:  -1,
		now:      m.now,
		store:    m.store,
		log:      m.log,
	}
	t.TransferredBytes = 0
	pb.emit(t, true)

	var warnings []string
	var runErr error
	if req.Mode == "move" && req.SrcConnectionID == req.DstConnectionID {
		// Same-connection move is an atomic rename.
		runErr = ctx.Err()
		if runErr == nil {
			if req.Overwrite {
				runErr = renameOverwrite(src.SFTP, t.SrcPath, t.DstPath)
			} else {
				runErr = src.SFTP.Rename(t.SrcPath, t.DstPath)
			}
			if runErr == nil {
				t.TransferredBytes = t.TotalBytes
			}
		}
	} else {
		onBytes := func(n int64) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			t.TransferredBytes += n
			pb.emit(t, false)
			return nil
		}
		if t.Kind == "dir" {
			warnings, runErr = copyTree(ctx, src.SFTP, dst.SFTP, t.SrcPath, t.DstPath, req.Overwrite, onBytes)
		} else {
			runErr = copyFile(ctx, src.SFTP, dst.SFTP, t.SrcPath, t.DstPath, req.Overwrite, onBytes)
		}
		if runErr == nil && req.Mode == "move" {
			if err := ctx.Err(); err != nil {
				runErr = err
			} else if err := deleteTree(src.SFTP, t.SrcPath, t.Kind == "dir"); err != nil {
				runErr = fmt.Errorf("复制完成但删除源失败: %w", err)
			}
		}
	}
	// Terminal state.
	nowUnix := m.now().Unix()
	t.FinishedAt = nowUnix
	switch {
	case ctx.Err() != nil || errors.Is(runErr, context.Canceled):
		t.Status = "canceled"
		t.Error = ""
	case runErr != nil:
		t.Status = "failed"
		t.Error = runErr.Error()
	default:
		t.Status = "done"
		if len(warnings) > 0 {
			t.Error = fmt.Sprintf("已跳过符号链接: %v", warnings)
		}
		if t.Kind == "dir" && t.TotalBytes > 0 && t.TransferredBytes < t.TotalBytes {
			// Some files may be skipped or changed size; leave the count as-is.
		}
	}
	pb.emit(t, true)
}

func renameOverwrite(sf *SFTP, src, dst string) error {
	if _, err := sf.Client.Lstat(dst); err == nil {
		if err := sf.Delete(dst, true); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return sf.Client.Rename(src, dst)
}

// copyFile copies one remote file with chunked progress. Existing destination
// with overwrite=false returns ErrExists.
func copyFile(ctx context.Context, src, dst *SFTP, srcPath, dstPath string, overwrite bool, onBytes func(int64) error) error {
	return StreamCopy(ctx, src, dst, srcPath, dstPath, overwrite, onBytes)
}

// copyTree recursively copies srcDir to dstDir. Symlinks are skipped and
// reported in warnings. Existing destination files with overwrite=false abort
// the transfer with ErrExists.
func copyTree(ctx context.Context, src, dst *SFTP, srcDir, dstDir string, overwrite bool, onBytes func(int64) error) (warnings []string, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Ensure destination directory exists (and is a directory).
	if fi, statErr := dst.Client.Lstat(dstDir); statErr == nil {
		if !fi.IsDir() {
			return nil, fmt.Errorf("%w: %s", ErrExists, dstDir)
		}
	} else if os.IsNotExist(statErr) {
		if mkErr := dst.Client.MkdirAll(dstDir); mkErr != nil {
			return nil, mkErr
		}
	} else {
		return nil, statErr
	}
	infos, err := src.Client.ReadDir(srcDir)
	if err != nil {
		return nil, err
	}
	for _, fi := range infos {
		if err := ctx.Err(); err != nil {
			return warnings, err
		}
		name := fi.Name()
		sp := path.Join(srcDir, name)
		dp := path.Join(dstDir, name)
		mode := fi.Mode()
		if mode&os.ModeSymlink != 0 {
			warnings = append(warnings, sp)
			continue
		}
		// Re-Lstat to be sure about symlink/dir/file (ReadDir info should be
		// lstat-like, but be defensive).
		li, lerr := src.Client.Lstat(sp)
		if lerr != nil {
			return warnings, lerr
		}
		if li.Mode()&os.ModeSymlink != 0 {
			warnings = append(warnings, sp)
			continue
		}
		if li.IsDir() {
			w, cerr := copyTree(ctx, src, dst, sp, dp, overwrite, onBytes)
			warnings = append(warnings, w...)
			if cerr != nil {
				return warnings, cerr
			}
			continue
		}
		if err := copyFile(ctx, src, dst, sp, dp, overwrite, onBytes); err != nil {
			if errors.Is(err, ErrExists) {
				return warnings, fmt.Errorf("%w: %s", ErrExists, dp)
			}
			return warnings, err
		}
	}
	return warnings, nil
}

// deleteTree removes a remote file or directory tree.
func deleteTree(sf *SFTP, p string, isDir bool) error {
	if !isDir {
		return sf.Client.Remove(p)
	}
	return sf.Delete(p, true)
}

// SetTestActiveSlots reserves n fake active slots (tests only; n=0 clears
// them). It is used to exercise the global concurrency limit without slow
// endpoints.
func (m *TransferManager) SetTestActiveSlots(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := int64(900000); id < 900000+int64(n); id++ {
		if _, ok := m.active[id]; !ok {
			m.active[id] = &activeTransfer{id: id, done: make(chan struct{})}
		}
	}
	if n == 0 {
		for id := int64(900000); id < 900100; id++ {
			if a, ok := m.active[id]; ok && a.cancel == nil && len(a.closers) == 0 {
				delete(m.active, id)
				close(a.done)
			}
		}
	}
}
