package sshclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// ListLimit is the maximum number of directory entries returned by List.
const ListLimit = 500

// ErrNotDir is returned when listing a non-directory.
var ErrNotDir = errors.New("不是目录")

// ErrExists is returned when a destination already exists.
var ErrExists = errors.New("目标已存在")

// ErrNotEmpty is returned by Delete on a non-empty directory without recursive.
var ErrNotEmpty = errors.New("目录非空")

// Entry is one directory entry returned by List.
type Entry struct {
	Name      string `json:"name"`
	IsDir     bool   `json:"is_dir"`
	Size      int64  `json:"size"`
	Mode      uint32 `json:"mode"`
	Mtime     int64  `json:"mtime"`
	IsSymlink bool   `json:"is_symlink"`
}

// StatInfo is the JSON shape of Stat.
type StatInfo struct {
	Exists    bool   `json:"exists"`
	IsDir     bool   `json:"is_dir"`
	Size      int64  `json:"size"`
	Mode      uint32 `json:"mode"`
	Mtime     int64  `json:"mtime"`
	IsSymlink bool   `json:"is_symlink,omitempty"`
}

// SFTP is a thin wrapper over a pkg/sftp client bound to one SSH connection.
type SFTP struct {
	Client *sftp.Client
}

// NewSFTP opens an SFTP subsystem on client.
func NewSFTP(client *ssh.Client) (*SFTP, error) {
	sc, err := sftp.NewClient(client)
	if err != nil {
		return nil, fmt.Errorf("启动 SFTP 会话失败: %w", err)
	}
	return &SFTP{Client: sc}, nil
}

// Close closes the SFTP subsystem (not the underlying SSH client).
func (f *SFTP) Close() error {
	if f == nil || f.Client == nil {
		return nil
	}
	return f.Client.Close()
}

// CleanRemotePath validates and normalizes a remote path: rejects NUL bytes
// and normalizes with path.Clean. An empty path is returned unchanged.
func CleanRemotePath(p string) (string, error) {
	if strings.ContainsRune(p, 0) {
		return "", errors.New("路径包含非法字符")
	}
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	return path.Clean(p), nil
}

// List returns up to ListLimit entries of dir sorted directories first, then
// case-insensitively by name. truncated reports whether more entries existed.
func (f *SFTP) List(dir string) (entries []Entry, truncated bool, err error) {
	if dir == "" {
		if dir, err = f.HomeDir(); err != nil {
			return nil, false, err
		}
	}
	infos, err := f.Client.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, os.ErrNotExist
		}
		return nil, false, err
	}
	out := make([]Entry, 0, len(infos))
	for _, fi := range infos {
		e := Entry{
			Name:      fi.Name(),
			IsDir:     fi.IsDir(),
			Size:      fi.Size(),
			Mode:      uint32(fi.Mode().Perm()),
			Mtime:     fi.ModTime().Unix(),
			IsSymlink: fi.Mode()&os.ModeSymlink != 0,
		}
		if e.IsSymlink {
			// ReadDir returns lstat-like info from pkg/sftp's FileInfo; keep
			// IsDir false for symlinks unless we can cheaply resolve it.
			e.IsDir = false
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > ListLimit {
		out = out[:ListLimit]
		truncated = true
	}
	return out, truncated, nil
}

// HomeDir returns the SFTP working directory (the login directory).
func (f *SFTP) HomeDir() (string, error) {
	wd, err := f.Client.Getwd()
	if err != nil {
		return "/", nil
	}
	if wd == "" {
		return "/", nil
	}
	return path.Clean(wd), nil
}

// Stat returns lstat-style metadata for p. Missing paths return Exists=false
// with a nil error.
func (f *SFTP) Stat(p string) (StatInfo, error) {
	fi, err := f.Client.Lstat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return StatInfo{Exists: false}, nil
		}
		return StatInfo{}, err
	}
	return StatInfo{
		Exists:    true,
		IsDir:     fi.IsDir(),
		Size:      fi.Size(),
		Mode:      uint32(fi.Mode().Perm()),
		Mtime:     fi.ModTime().Unix(),
		IsSymlink: fi.Mode()&os.ModeSymlink != 0,
	}, nil
}

// Mkdir creates a single directory. An existing directory is an ErrExists.
func (f *SFTP) Mkdir(p string) error {
	if _, err := f.Client.Lstat(p); err == nil {
		return ErrExists
	} else if !os.IsNotExist(err) {
		return err
	}
	return f.Client.Mkdir(p)
}

// Rename renames oldpath to newpath, refusing to overwrite an existing target.
func (f *SFTP) Rename(oldpath, newpath string) error {
	if _, err := f.Client.Lstat(newpath); err == nil {
		return ErrExists
	} else if !os.IsNotExist(err) {
		return err
	}
	return f.Client.Rename(oldpath, newpath)
}

// OpenRead opens a remote file for reading. Directories return ErrNotDir.
func (f *SFTP) OpenRead(p string) (*sftp.File, error) {
	fi, err := f.Client.Stat(p)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, ErrNotDir
	}
	return f.Client.Open(p)
}

// Delete removes a file or, with recursive=true, a directory tree. A
// non-empty directory without recursive returns ErrNotEmpty.
func (f *SFTP) Delete(p string, recursive bool) error {
	fi, err := f.Client.Lstat(p)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return f.Client.Remove(p)
	}
	if !recursive {
		ok, err := f.isEmptyDir(p)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotEmpty
		}
		return f.Client.RemoveDirectory(p)
	}
	return f.removeTree(p)
}

func (f *SFTP) isEmptyDir(p string) (bool, error) {
	infos, err := f.Client.ReadDir(p)
	if err != nil {
		return false, err
	}
	return len(infos) == 0, nil
}

func (f *SFTP) removeTree(p string) error {
	infos, err := f.Client.ReadDir(p)
	if err != nil {
		return err
	}
	for _, fi := range infos {
		child := path.Join(p, fi.Name())
		mode := fi.Mode()
		if mode&os.ModeSymlink != 0 || !fi.IsDir() {
			if err := f.Client.Remove(child); err != nil {
				return err
			}
			continue
		}
		if err := f.removeTree(child); err != nil {
			return err
		}
	}
	return f.Client.RemoveDirectory(p)
}

// Upload streams r into dir/name. With overwrite=false an existing target is
// ErrExists (the remote file is created with O_EXCL); with overwrite=true it
// is truncated. A partial file is removed when the copy fails. It returns the
// normalized remote path and the number of bytes written.
func (f *SFTP) Upload(ctx context.Context, dir, name string, r io.Reader, overwrite bool) (string, int64, error) {
	if name == "" || strings.ContainsRune(name, 0) || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
		return "", 0, errors.New("非法文件名")
	}
	if dir == "" {
		var err error
		if dir, err = f.HomeDir(); err != nil {
			return "", 0, err
		}
	}
	full := path.Join(dir, name)
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if overwrite {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	dst, err := f.Client.OpenFile(full, flags)
	if err != nil {
		if os.IsExist(err) || strings.Contains(strings.ToLower(err.Error()), "exist") {
			return "", 0, ErrExists
		}
		return "", 0, err
	}
	n, copyErr := copyWithContext(ctx, dst, r)
	closeErr := dst.Close()
	if copyErr == nil && closeErr != nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		_ = f.Client.Remove(full)
		return "", 0, copyErr
	}
	return full, n, nil
}

// copyWithContext copies src to dst in 32 KiB chunks, checking ctx for
// cancellation between chunks.
func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	buf := make([]byte, 32*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		nr, rerr := src.Read(buf)
		if nr > 0 {
			nw, werr := dst.Write(buf[:nr])
			written += int64(nw)
			if werr != nil {
				return written, werr
			}
			if nw != nr {
				return written, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				return written, nil
			}
			return written, rerr
		}
	}
}

// StreamCopy copies a single remote file from src to dst in 32 KiB chunks,
// calling onBytes with the cumulative byte count after each chunk. Existing
// dst is an ErrExists unless overwrite is true.
func StreamCopy(ctx context.Context, src, dst *SFTP, srcPath, dstPath string, overwrite bool, onBytes func(int64) error) error {
	fi, err := src.Client.Stat(srcPath)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		return ErrNotDir
	}
	if overwrite {
		if _, err := dst.Client.Lstat(dstPath); err == nil {
			// overwrite allowed
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	in, err := src.Client.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if overwrite {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	out, err := dst.Client.OpenFile(dstPath, flags)
	if err != nil {
		if os.IsExist(err) || strings.Contains(strings.ToLower(err.Error()), "exist") {
			return ErrExists
		}
		return err
	}
	if err := copyFileChunks(ctx, in, out, onBytes, fi.ModTime()); err != nil {
		_ = out.Close()
		_ = dst.Client.Remove(dstPath)
		return err
	}
	if err := out.Close(); err != nil {
		_ = dst.Client.Remove(dstPath)
		return err
	}
	return nil
}

// copyFileChunks copies in->out in 32 KiB chunks. It returns total bytes.
func copyFileChunks(ctx context.Context, in io.Reader, out io.Writer, onBytes func(int64) error, mtime time.Time) error {
	var total int64
	buf := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		nr, rerr := in.Read(buf)
		if nr > 0 {
			if _, werr := out.Write(buf[:nr]); werr != nil {
				return werr
			}
			total += int64(nr)
			if onBytes != nil {
				if err := onBytes(total); err != nil {
					return err
				}
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				return nil
			}
			return rerr
		}
	}
}
