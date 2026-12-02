package transport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/shellquote"
	"github.com/pkg/sftp"
)

// TransferMethod selects the transport mechanism for push/pull.
type TransferMethod string

const (
	MethodAuto  TransferMethod = "auto"
	MethodSFTP  TransferMethod = "sftp"
	MethodRsync TransferMethod = "rsync"
)

// TransferOptions configures push/pull safety and conflict policies.
type TransferOptions struct {
	Method    TransferMethod
	Overwrite bool
	Backup    bool
	Mode      os.FileMode // optional explicit file mode for remote target
	CheckOnly bool
}

// TransferResult summarizes a push or pull operation on one host.
type TransferResult struct {
	Changed   bool
	Method    TransferMethod
	Files     int
	Bytes     int64
	BackupAt  string
	Summary   string
}

// ValidateRemotePath rejects empty, root, tilde, or parent-traversal remote paths.
func ValidateRemotePath(p string) error {
	p = strings.TrimSpace(p)
	if p == "" {
		return errors.New("远端路径不能为空")
	}
	if strings.HasPrefix(p, "~") {
		return fmt.Errorf("远端路径 %q 不能使用 '~'，请写明确绝对路径", p)
	}
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("远端路径 %q 必须是绝对路径", p)
	}
	cleaned := path.Clean(p)
	if cleaned == "/" {
		return errors.New("拒绝直接操作根目录 '/'")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return fmt.Errorf("远端路径 %q 不能包含上级目录 '..'", p)
		}
	}
	return nil
}

// Push safely uploads a local file or directory to remoteDst on c.
func (c *Client) Push(ctx context.Context, localSrc, remoteDst string, opts TransferOptions) (*TransferResult, error) {
	if opts.Overwrite && opts.Backup {
		return nil, errors.New("--overwrite 和 --backup 不能同时使用")
	}
	if err := ValidateRemotePath(remoteDst); err != nil {
		return nil, err
	}
	if opts.Method == "" {
		opts.Method = MethodAuto
	}

	fi, err := os.Lstat(localSrc)
	if err != nil {
		return nil, fmt.Errorf("读取本地路径 %s 失败: %w", localSrc, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("安全策略拒绝传输符号链接: %s", localSrc)
	}
	if !fi.Mode().IsRegular() && !fi.IsDir() {
		return nil, fmt.Errorf("安全策略拒绝传输特殊文件: %s", localSrc)
	}

	// Attempt rsync acceleration if requested/auto and conditions match.
	if opts.Method == MethodRsync || opts.Method == MethodAuto {
		if canUseRsync(c.Host, opts) {
			res, rerr := c.pushViaRsync(ctx, localSrc, remoteDst, fi.IsDir(), opts)
			if rerr == nil {
				return res, nil
			}
			if opts.Method == MethodRsync {
				return nil, fmt.Errorf("rsync 传输失败: %w", rerr)
			}
			// auto falls back seamlessly to SFTP
		} else if opts.Method == MethodRsync {
			return nil, errors.New("当前环境不满足 rsync 条件（需要本机安装 rsync、使用本机私钥且无跳板机），请改用 --method auto 或 --method sftp")
		}
	}

	sc, err := sftp.NewClient(c.SSH)
	if err != nil {
		return nil, fmt.Errorf("打开 SFTP 会话失败: %w", err)
	}
	defer sc.Close()

	if fi.IsDir() {
		return c.pushDirSFTP(ctx, sc, localSrc, remoteDst, opts)
	}
	return c.pushFileSFTP(ctx, sc, localSrc, remoteDst, fi, opts)
}

func (c *Client) pushFileSFTP(ctx context.Context, sc *sftp.Client, localSrc, remoteDst string, fi os.FileInfo, opts TransferOptions) (*TransferResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	localHash, err := hashLocalFile(localSrc)
	if err != nil {
		return nil, err
	}

	// If remoteDst is an existing directory, place file inside it using basename.
	targetPath := path.Clean(remoteDst)
	if rfi, err := sc.Stat(targetPath); err == nil && rfi.IsDir() {
		targetPath = path.Join(targetPath, filepath.Base(localSrc))
	}

	var backupPath string
	if rfi, err := sc.Lstat(targetPath); err == nil {
		if rfi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("远端目标 %s 是符号链接，拒绝覆盖", targetPath)
		}
		if rfi.IsDir() {
			return nil, fmt.Errorf("远端目标 %s 是目录，无法用文件覆盖", targetPath)
		}
		remoteHash, herr := hashRemoteFile(sc, targetPath)
		if herr == nil && remoteHash == localHash {
			// Check mode if explicitly requested
			if opts.Mode != 0 && rfi.Mode().Perm() != opts.Mode.Perm() {
				if opts.CheckOnly {
					return &TransferResult{Changed: true, Method: MethodSFTP, Files: 1, Summary: "would update mode"}, nil
				}
				if err := sc.Chmod(targetPath, opts.Mode.Perm()); err != nil {
					return nil, err
				}
				return &TransferResult{Changed: true, Method: MethodSFTP, Files: 1, Summary: "mode updated"}, nil
			}
			return &TransferResult{Changed: false, Method: MethodSFTP, Files: 1, Bytes: fi.Size(), Summary: "up to date"}, nil
		}
		if !opts.Overwrite && !opts.Backup {
			return nil, fmt.Errorf("远端文件 %s 已存在且内容不同（请加 --overwrite 覆盖或 --backup 备份后覆盖）", targetPath)
		}
		if opts.Backup {
			backupPath = fmt.Sprintf("%s.bak.%s", targetPath, time.Now().Format("20060102-150405"))
		}
	}

	if opts.CheckOnly {
		return &TransferResult{Changed: true, Method: MethodSFTP, Files: 1, Bytes: fi.Size(), Summary: "would upload"}, nil
	}

	parentDir := path.Dir(targetPath)
	if err := sc.MkdirAll(parentDir); err != nil {
		return nil, fmt.Errorf("创建远端目录 %s 失败: %w", parentDir, err)
	}

	tmpPath := fmt.Sprintf("%s/.fleet-tmp-%d", parentDir, time.Now().UnixNano())
	rf, err := sc.Create(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("创建远端临时文件失败: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = sc.Remove(tmpPath)
		}
	}()

	lf, err := os.Open(localSrc)
	if err != nil {
		_ = rf.Close()
		return nil, err
	}
	written, err := io.Copy(rf, lf)
	_ = lf.Close()
	if closeErr := rf.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, fmt.Errorf("上传文件失败: %w", err)
	}

	// Verify SHA-256 on remote temp file before atomic swap.
	remoteHash, err := hashRemoteFile(sc, tmpPath)
	if err != nil {
		return nil, fmt.Errorf("校验远端临时文件失败: %w", err)
	}
	if remoteHash != localHash {
		return nil, fmt.Errorf("SHA-256 校验不一致（本地 %s != 远端 %s）", localHash[:12], remoteHash[:12])
	}

	mode := fi.Mode().Perm()
	if opts.Mode != 0 {
		mode = opts.Mode.Perm()
	}
	_ = sc.Chmod(tmpPath, mode)

	if backupPath != "" {
		if err := sc.PosixRename(targetPath, backupPath); err != nil {
			_ = sc.Rename(targetPath, backupPath)
		}
	}
	if err := sc.PosixRename(tmpPath, targetPath); err != nil {
		_ = sc.Remove(targetPath)
		if err2 := sc.Rename(tmpPath, targetPath); err2 != nil {
			return nil, fmt.Errorf("原子替换远端目标 %s 失败: %w", targetPath, err2)
		}
	}
	cleanup = false

	return &TransferResult{
		Changed:  true,
		Method:   MethodSFTP,
		Files:    1,
		Bytes:    written,
		BackupAt: backupPath,
		Summary:  fmt.Sprintf("uploaded (%d bytes)", written),
	}, nil
}

func (c *Client) pushDirSFTP(ctx context.Context, sc *sftp.Client, localDir, remoteDst string, opts TransferOptions) (*TransferResult, error) {
	total := &TransferResult{Method: MethodSFTP}
	baseRemote := path.Clean(remoteDst)

	err := filepath.WalkDir(localDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("安全策略拒绝传输符号链接: %s", p)
		}
		rel, err := filepath.Rel(localDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			if !opts.CheckOnly {
				return sc.MkdirAll(baseRemote)
			}
			return nil
		}
		rPath := path.Join(baseRemote, filepath.ToSlash(rel))
		if d.IsDir() {
			if !opts.CheckOnly {
				return sc.MkdirAll(rPath)
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("安全策略拒绝传输特殊文件: %s", p)
		}
		res, err := c.pushFileSFTP(ctx, sc, p, rPath, fi, opts)
		if err != nil {
			return err
		}
		total.Files++
		total.Bytes += res.Bytes
		if res.Changed {
			total.Changed = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if total.Changed {
		total.Summary = fmt.Sprintf("synced %d files (%d bytes)", total.Files, total.Bytes)
	} else {
		total.Summary = fmt.Sprintf("all %d files up to date", total.Files)
	}
	return total, nil
}

// Pull safely downloads a remote file or directory to localDst.
func (c *Client) Pull(ctx context.Context, remoteSrc, localDst string, opts TransferOptions) (*TransferResult, error) {
	if opts.Overwrite && opts.Backup {
		return nil, errors.New("--overwrite 和 --backup 不能同时使用")
	}
	if err := ValidateRemotePath(remoteSrc); err != nil {
		return nil, err
	}

	sc, err := sftp.NewClient(c.SSH)
	if err != nil {
		return nil, fmt.Errorf("打开 SFTP 会话失败: %w", err)
	}
	defer sc.Close()

	rfi, err := sc.Lstat(remoteSrc)
	if err != nil {
		return nil, fmt.Errorf("读取远端路径 %s 失败: %w", remoteSrc, err)
	}
	if rfi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("安全策略拒绝拉取符号链接: %s", remoteSrc)
	}
	if !rfi.Mode().IsRegular() && !rfi.IsDir() {
		return nil, fmt.Errorf("安全策略拒绝拉取特殊文件: %s", remoteSrc)
	}

	if rfi.IsDir() {
		return c.pullDirSFTP(ctx, sc, remoteSrc, localDst, opts)
	}
	return c.pullFileSFTP(ctx, sc, remoteSrc, localDst, rfi, opts)
}

func (c *Client) pullFileSFTP(ctx context.Context, sc *sftp.Client, remoteSrc, localDst string, rfi os.FileInfo, opts TransferOptions) (*TransferResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	targetLocal := localDst
	if lfi, err := os.Stat(targetLocal); err == nil && lfi.IsDir() {
		targetLocal = filepath.Join(targetLocal, path.Base(remoteSrc))
	}

	remoteHash, err := hashRemoteFile(sc, remoteSrc)
	if err != nil {
		return nil, err
	}

	var backupPath string
	if lfi, err := os.Lstat(targetLocal); err == nil {
		if lfi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("本地目标 %s 是符号链接，拒绝覆盖", targetLocal)
		}
		if lfi.IsDir() {
			return nil, fmt.Errorf("本地目标 %s 是目录，无法覆盖为文件", targetLocal)
		}
		localHash, herr := hashLocalFile(targetLocal)
		if herr == nil && localHash == remoteHash {
			return &TransferResult{Changed: false, Method: MethodSFTP, Files: 1, Bytes: rfi.Size(), Summary: "up to date"}, nil
		}
		if !opts.Overwrite && !opts.Backup {
			return nil, fmt.Errorf("本地文件 %s 已存在且内容不同（请加 --overwrite 或 --backup）", targetLocal)
		}
		if opts.Backup {
			backupPath = fmt.Sprintf("%s.bak.%s", targetLocal, time.Now().Format("20060102-150405"))
		}
	}

	parent := filepath.Dir(targetLocal)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(parent, ".fleet-pull-*")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	rf, err := sc.Open(remoteSrc)
	if err != nil {
		_ = tmp.Close()
		return nil, err
	}
	written, err := io.Copy(tmp, rf)
	_ = rf.Close()
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("下载文件失败: %w", err)
	}

	gotHash, err := hashLocalFile(tmpPath)
	if err != nil {
		return nil, err
	}
	if gotHash != remoteHash {
		return nil, fmt.Errorf("SHA-256 校验不一致")
	}
	_ = os.Chmod(tmpPath, rfi.Mode().Perm())

	if backupPath != "" {
		if err := os.Rename(targetLocal, backupPath); err != nil {
			return nil, err
		}
	}
	if err := os.Rename(tmpPath, targetLocal); err != nil {
		return nil, err
	}
	cleanup = false

	return &TransferResult{
		Changed:  true,
		Method:   MethodSFTP,
		Files:    1,
		Bytes:    written,
		BackupAt: backupPath,
		Summary:  fmt.Sprintf("downloaded (%d bytes)", written),
	}, nil
}

func (c *Client) pullDirSFTP(ctx context.Context, sc *sftp.Client, remoteDir, localDst string, opts TransferOptions) (*TransferResult, error) {
	total := &TransferResult{Method: MethodSFTP}
	walker := sc.Walk(remoteDir)
	for walker.Step() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := walker.Err(); err != nil {
			return nil, err
		}
		rPath := walker.Path()
		rfi := walker.Stat()
		if rfi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("安全策略拒绝拉取符号链接: %s", rPath)
		}
		rel := strings.TrimPrefix(rPath, path.Clean(remoteDir))
		rel = strings.TrimPrefix(rel, "/")
		lPath := localDst
		if rel != "" {
			lPath = filepath.Join(localDst, filepath.FromSlash(rel))
		}
		if rfi.IsDir() {
			if err := os.MkdirAll(lPath, 0o755); err != nil {
				return nil, err
			}
			continue
		}
		if !rfi.Mode().IsRegular() {
			continue
		}
		res, err := c.pullFileSFTP(ctx, sc, rPath, lPath, rfi, opts)
		if err != nil {
			return nil, err
		}
		total.Files++
		total.Bytes += res.Bytes
		if res.Changed {
			total.Changed = true
		}
	}
	total.Summary = fmt.Sprintf("pulled %d files (%d bytes)", total.Files, total.Bytes)
	return total, nil
}

func canUseRsync(host config.ResolvedHost, opts TransferOptions) bool {
	if opts.CheckOnly || opts.Backup || !opts.Overwrite {
		// Preserve strict no-overwrite & backup semantics via SFTP.
		return false
	}
	if host.Jump != "" || host.Key == "" {
		return false
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		return false
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		return false
	}
	return true
}

func (c *Client) pushViaRsync(ctx context.Context, localSrc, remoteDst string, isDir bool, opts TransferOptions) (*TransferResult, error) {
	// Verify remote rsync exists
	res, err := c.Exec(ctx, "command -v rsync")
	if err != nil || res.ExitCode != 0 {
		return nil, errors.New("远端未安装 rsync")
	}

	sshArgs := []string{"ssh", "-p", fmt.Sprintf("%d", c.Host.Port), "-i", config.ExpandPath(c.Host.Key), "-o", "BatchMode=yes"}
	if c.Host.HostKeyPolicy == config.PolicyInsecure {
		sshArgs = append(sshArgs, "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null")
	}
	srcArg := localSrc
	if isDir && !strings.HasSuffix(srcArg, "/") {
		srcArg += "/"
	}
	args := []string{"-az", "--checksum", "-e", shellquote.Join(sshArgs...), srcArg, fmt.Sprintf("%s@%s:%s", c.Host.User, c.Host.Host, remoteDst)}
	cmd := exec.CommandContext(ctx, "rsync", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return &TransferResult{
		Changed: true,
		Method:  MethodRsync,
		Summary: "synced via rsync",
	}, nil
}

func hashLocalFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashRemoteFile(sc *sftp.Client, p string) (string, error) {
	f, err := sc.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
