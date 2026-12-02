package transport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/vault"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/term"
)

// DialOptions controls SSH dialing and host key verification.
type DialOptions struct {
	Store          *config.Store
	VaultSession   *vault.Session
	PolicyOverride string // "", "strict", "tofu", "insecure"
	Timeout        time.Duration
	TrustPrompter  func(addr, fingerprint string) (bool, error)
}

// Client wraps an active SSH client (and optional jump parent client).
type Client struct {
	Host   config.ResolvedHost
	SSH    *ssh.Client
	parent *ssh.Client
}

// Close closes the SSH connection and any parent jump connection.
func (c *Client) Close() error {
	var err1, err2 error
	if c.SSH != nil {
		err1 = c.SSH.Close()
	}
	if c.parent != nil {
		err2 = c.parent.Close()
	}
	if err1 != nil {
		return err1
	}
	return err2
}

// ExecResult holds the output and exit status of a remote command.
type ExecResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Duration time.Duration
}

// Dial connects to host (optionally via single-hop Jump host).
func Dial(ctx context.Context, host config.ResolvedHost, opts DialOptions) (*Client, error) {
	if host.Jump != "" {
		if opts.Store == nil {
			return nil, fmt.Errorf("主机 %s 配置了跳板机 %s，但未提供配置上下文", host.Name, host.Jump)
		}
		jumpCfg, ok := opts.Store.Cfg.FindHost(host.Jump)
		if !ok {
			return nil, fmt.Errorf("未找到跳板机 %q", host.Jump)
		}
		jumpResolved := opts.Store.Cfg.ResolveHost(jumpCfg)
		jumpClient, err := dialDirect(ctx, jumpResolved, opts)
		if err != nil {
			return nil, fmt.Errorf("连接跳板机 %s 失败: %w", jumpResolved.Name, err)
		}
		targetClient, err := dialViaJump(ctx, jumpClient.SSH, host, opts)
		if err != nil {
			_ = jumpClient.Close()
			return nil, err
		}
		targetClient.parent = jumpClient.SSH
		return targetClient, nil
	}
	return dialDirect(ctx, host, opts)
}

func dialDirect(ctx context.Context, host config.ResolvedHost, opts DialOptions) (*Client, error) {
	sshCfg, err := buildSSHConfig(host, opts)
	if err != nil {
		return nil, err
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = host.Timeout
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", host.Address())
	if err != nil {
		return nil, fmt.Errorf("无法连接 %s (%s): %w", host.Name, host.Address(), err)
	}

	c, chans, reqs, err := newClientConnWithContext(ctx, conn, host.Address(), sshCfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("SSH 握手/认证失败 %s (%s): %w", host.Name, host.Address(), err)
	}
	return &Client{Host: host, SSH: ssh.NewClient(c, chans, reqs)}, nil
}

func dialViaJump(ctx context.Context, jump *ssh.Client, host config.ResolvedHost, opts DialOptions) (*Client, error) {
	sshCfg, err := buildSSHConfig(host, opts)
	if err != nil {
		return nil, err
	}
	conn, err := jump.Dial("tcp", host.Address())
	if err != nil {
		return nil, fmt.Errorf("经跳板机连接 %s (%s) 失败: %w", host.Name, host.Address(), err)
	}
	c, chans, reqs, err := newClientConnWithContext(ctx, conn, host.Address(), sshCfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("SSH 握手/认证失败 %s (%s): %w", host.Name, host.Address(), err)
	}
	return &Client{Host: host, SSH: ssh.NewClient(c, chans, reqs)}, nil
}

func newClientConnWithContext(ctx context.Context, conn net.Conn, addr string, cfg *ssh.ClientConfig) (ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	type res struct {
		c     ssh.Conn
		chans <-chan ssh.NewChannel
		reqs  <-chan *ssh.Request
		err   error
	}
	ch := make(chan res, 1)
	go func() {
		c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
		ch <- res{c, chans, reqs, err}
	}()
	select {
	case <-ctx.Done():
		_ = conn.Close()
		return nil, nil, nil, ctx.Err()
	case r := <-ch:
		return r.c, r.chans, r.reqs, r.err
	}
}

func buildSSHConfig(host config.ResolvedHost, opts DialOptions) (*ssh.ClientConfig, error) {
	authMethods, err := resolveAuthMethods(host, opts)
	if err != nil {
		return nil, err
	}
	if len(authMethods) == 0 {
		return nil, fmt.Errorf("主机 %s 未找到可用认证方式（请配置 managed_key、key、password 或设置环境变量 %s）", host.Name, host.PasswordEnv)
	}

	policy := host.HostKeyPolicy
	if opts.PolicyOverride != "" {
		policy = opts.PolicyOverride
	}
	if policy == "" {
		policy = config.PolicyStrict
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = host.Timeout
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}

	return &ssh.ClientConfig{
		User:            host.User,
		Auth:            authMethods,
		HostKeyCallback: buildHostKeyCallback(host.Address(), policy, opts),
		Timeout:         timeout,
	}, nil
}

func resolveAuthMethods(host config.ResolvedHost, opts DialOptions) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod
	explicitAuth := false

	// 1. Managed key from config.yaml
	if host.ManagedKey != "" && opts.Store != nil {
		explicitAuth = true
		mk, ok := opts.Store.Cfg.Keys[host.ManagedKey]
		if !ok {
			return nil, fmt.Errorf("主机 %s 引用的托管密钥 %q 不存在", host.Name, host.ManagedKey)
		}
		if opts.Store.Cfg.Vault == nil || opts.VaultSession == nil {
			return nil, fmt.Errorf("解密托管密钥 %q 需要解锁 Vault", host.ManagedKey)
		}
		vKey, _, err := opts.VaultSession.EnsureKey(opts.Store.Cfg.Vault)
		if err != nil {
			return nil, err
		}
		pemText, err := vault.Decrypt(vKey, mk.PrivateKeyEnc)
		if err != nil {
			return nil, fmt.Errorf("解密托管密钥 %q 失败: %w", host.ManagedKey, err)
		}
		signer, err := ssh.ParsePrivateKey([]byte(pemText))
		if err != nil {
			return nil, fmt.Errorf("解析托管密钥 %q 失败: %w", host.ManagedKey, err)
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}

	// 2. Local key file
	if host.Key != "" {
		explicitAuth = true
		keyPath := config.ExpandPath(host.Key)
		pemBytes, err := os.ReadFile(keyPath)
		if err == nil {
			signer, perr := ssh.ParsePrivateKey(pemBytes)
			if perr == nil {
				methods = append(methods, ssh.PublicKeys(signer))
			}
		}
	}

	// 3. Encrypted password in config.yaml
	if host.PasswordEnc != "" && opts.Store != nil && opts.Store.Cfg.Vault != nil && opts.VaultSession != nil {
		explicitAuth = true
		vKey, _, err := opts.VaultSession.EnsureKey(opts.Store.Cfg.Vault)
		if err != nil {
			return nil, err
		}
		pw, err := vault.Decrypt(vKey, host.PasswordEnc)
		if err != nil {
			return nil, fmt.Errorf("解密主机 %s 密码失败: %w", host.Name, err)
		}
		methods = append(methods, ssh.Password(pw), keyboardInteractivePassword(pw))
	}

	// 4. Environment variable password fallback
	if host.PasswordEnv != "" {
		if pw := os.Getenv(host.PasswordEnv); pw != "" {
			explicitAuth = true
			methods = append(methods, ssh.Password(pw), keyboardInteractivePassword(pw))
		}
	}

	// 5. ssh-agent fallback when no explicit auth or alongside key auth
	if !explicitAuth || len(methods) == 0 {
		if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
			if conn, err := net.Dial("unix", sock); err == nil {
				ag := agent.NewClient(conn)
				methods = append(methods, ssh.PublicKeysCallback(ag.Signers))
			}
		}
	}

	return methods, nil
}

func keyboardInteractivePassword(pw string) ssh.AuthMethod {
	return ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
		ans := make([]string, len(questions))
		for i := range questions {
			ans[i] = pw
		}
		return ans, nil
	})
}

var knownHostsMu sync.Mutex

func buildHostKeyCallback(addr, policy string, opts DialOptions) ssh.HostKeyCallback {
	if policy == config.PolicyInsecure {
		return ssh.InsecureIgnoreHostKey()
	}

	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		knownHostsMu.Lock()
		defer knownHostsMu.Unlock()

		presented := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
		fp := ssh.FingerprintSHA256(key)

		if opts.Store != nil && opts.Store.Cfg.KnownHosts != nil {
			if saved, ok := opts.Store.Cfg.KnownHosts[addr]; ok {
				if strings.TrimSpace(saved) == presented {
					return nil
				}
				return fmt.Errorf("主机 %s 指纹发生变化（当前: %s）！如确认重装系统，请先从配置 known_hosts 中删除该条目", addr, fp)
			}
		}

		// Unknown host key
		if policy == config.PolicyTOFU {
			if opts.Store != nil && !opts.Store.Ephemeral {
				_ = opts.Store.SetKnownHost(addr, presented)
			}
			return nil
		}

		// Strict policy: ask user if interactive prompter is provided
		if opts.TrustPrompter != nil {
			ok, err := opts.TrustPrompter(addr, fp)
			if err != nil {
				return err
			}
			if ok {
				if opts.Store != nil && !opts.Store.Ephemeral {
					_ = opts.Store.SetKnownHost(addr, presented)
				}
				return nil
			}
		}

		return fmt.Errorf("未知主机指纹 %s (%s)。首次连接请加 --tofu 自动记录指纹，或改用 --insecure 临时跳过", addr, fp)
	}
}

// Exec runs a command on the remote host and captures stdout/stderr.
func (c *Client) Exec(ctx context.Context, cmd string) (*ExecResult, error) {
	return c.ExecWithInput(ctx, cmd, nil)
}

// ExecWithInput runs a command with optional stdin data.
func (c *Client) ExecWithInput(ctx context.Context, cmd string, stdin io.Reader) (*ExecResult, error) {
	start := time.Now()
	sess, err := c.SSH.NewSession()
	if err != nil {
		return nil, fmt.Errorf("创建 SSH 会话失败: %w", err)
	}
	defer sess.Close()

	var stdout, stderr bytes.Buffer
	sess.Stdout = &stdout
	sess.Stderr = &stderr
	if stdin != nil {
		sess.Stdin = stdin
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- sess.Run(cmd)
	}()

	var runErr error
	select {
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGINT)
		_ = sess.Close()
		return &ExecResult{
			Stdout:   stdout.String(),
			Stderr:   stderr.String(),
			ExitCode: 130,
			Duration: time.Since(start),
		}, ctx.Err()
	case runErr = <-errCh:
	}

	code := 0
	if runErr != nil {
		var exitErr *ssh.ExitError
		if errors.As(runErr, &exitErr) {
			code = exitErr.ExitStatus()
		} else {
			code = 1
		}
	}
	return &ExecResult{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		ExitCode: code,
		Duration: time.Since(start),
	}, runErr
}

// ExecStream runs a command while streaming stdout/stderr live to the provided writers.
func (c *Client) ExecStream(ctx context.Context, cmd string, stdoutW, stderrW io.Writer) (*ExecResult, error) {
	start := time.Now()
	sess, err := c.SSH.NewSession()
	if err != nil {
		return nil, fmt.Errorf("创建 SSH 会话失败: %w", err)
	}
	defer sess.Close()

	var outBuf, errBuf bytes.Buffer
	if stdoutW != nil {
		sess.Stdout = io.MultiWriter(stdoutW, &outBuf)
	} else {
		sess.Stdout = &outBuf
	}
	if stderrW != nil {
		sess.Stderr = io.MultiWriter(stderrW, &errBuf)
	} else {
		sess.Stderr = &errBuf
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- sess.Run(cmd)
	}()

	var runErr error
	select {
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGINT)
		_ = sess.Close()
		return &ExecResult{
			Stdout:   outBuf.String(),
			Stderr:   errBuf.String(),
			ExitCode: 130,
			Duration: time.Since(start),
		}, ctx.Err()
	case runErr = <-errCh:
	}

	code := 0
	if runErr != nil {
		var exitErr *ssh.ExitError
		if errors.As(runErr, &exitErr) {
			code = exitErr.ExitStatus()
		} else {
			code = 1
		}
	}
	return &ExecResult{
		Stdout:   outBuf.String(),
		Stderr:   errBuf.String(),
		ExitCode: code,
		Duration: time.Since(start),
	}, runErr
}

// InteractiveShell opens a full interactive PTY SSH session.
func (c *Client) InteractiveShell() error {
	sess, err := c.SSH.NewSession()
	if err != nil {
		return fmt.Errorf("创建交互会话失败: %w", err)
	}
	defer sess.Close()

	fd := int(os.Stdin.Fd())
	isTerm := term.IsTerminal(fd)
	if isTerm {
		oldState, err := term.MakeRaw(fd)
		if err != nil {
			return fmt.Errorf("切换终端原始模式失败: %w", err)
		}
		defer func() { _ = term.Restore(fd, oldState) }()

		w, h, err := term.GetSize(fd)
		if err != nil || w <= 0 || h <= 0 {
			w, h = 80, 24
		}
		termType := os.Getenv("TERM")
		if termType == "" {
			termType = "xterm-256color"
		}
		modes := ssh.TerminalModes{
			ssh.ECHO:          1,
			ssh.TTY_OP_ISPEED: 14400,
			ssh.TTY_OP_OSPEED: 14400,
		}
		if err := sess.RequestPty(termType, h, w, modes); err != nil {
			return fmt.Errorf("请求 PTY 失败: %w", err)
		}
		stopResize := watchWindowSize(fd, sess)
		defer stopResize()
	}

	sess.Stdin = os.Stdin
	sess.Stdout = os.Stdout
	sess.Stderr = os.Stderr

	if err := sess.Shell(); err != nil {
		return fmt.Errorf("启动远端 Shell 失败: %w", err)
	}
	err = sess.Wait()
	var exitErr *ssh.ExitError
	if errors.As(err, &exitErr) {
		return nil
	}
	return err
}
