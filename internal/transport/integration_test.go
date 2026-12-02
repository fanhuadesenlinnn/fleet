package transport_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/transport"
	"github.com/fanhuadesenlinnn/fleet/internal/trust"
	"github.com/fanhuadesenlinnn/fleet/internal/vault"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func startMockSSHServer(t *testing.T, expectedUser, expectedPass string, allowedPubKey ssh.PublicKey) (string, int, func()) {
	t.Helper()

	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}

	srvCfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == expectedUser && string(pass) == expectedPass {
				return &ssh.Permissions{}, nil
			}
			return nil, os.ErrPermission
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if allowedPubKey != nil && c.User() == expectedUser && bytes.Equal(key.Marshal(), allowedPubKey.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, os.ErrPermission
		},
	}
	srvCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handleSSHConn(conn, srvCfg)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return host, port, func() { _ = ln.Close() }
}

func handleSSHConn(conn net.Conn, cfg *ssh.ServerConfig) {
	sconn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		_ = conn.Close()
		return
	}
	defer sconn.Close()
	go ssh.DiscardRequests(reqs)

	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		ch, requests, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func(ch ssh.Channel, in <-chan *ssh.Request) {
			defer ch.Close()
			for req := range in {
				switch req.Type {
				case "exec":
					if len(req.Payload) < 4 {
						_ = req.Reply(false, nil)
						return
					}
					cmdLen := binary.BigEndian.Uint32(req.Payload[:4])
					cmdStr := string(req.Payload[4 : 4+cmdLen])
					_ = req.Reply(true, nil)

					cmd := exec.Command("sh", "-c", cmdStr)
					cmd.Stdout = ch
					cmd.Stderr = ch.Stderr()
					exitCode := uint32(0)
					if err := cmd.Run(); err != nil {
						if ee, ok := err.(*exec.ExitError); ok {
							exitCode = uint32(ee.ExitCode())
						} else {
							exitCode = 1
						}
					}
					var status [4]byte
					binary.BigEndian.PutUint32(status[:], exitCode)
					_, _ = ch.SendRequest("exit-status", false, status[:])
					return

				case "subsystem":
					if len(req.Payload) >= 4 {
						subLen := binary.BigEndian.Uint32(req.Payload[:4])
						sub := string(req.Payload[4 : 4+subLen])
						if sub == "sftp" {
							_ = req.Reply(true, nil)
							srv, err := sftp.NewServer(ch)
							if err == nil {
								_ = srv.Serve()
								_ = srv.Close()
							}
							return
						}
					}
					_ = req.Reply(false, nil)
				default:
					_ = req.Reply(false, nil)
				}
			}
		}(ch, requests)
	}
}

func TestEndToEndSSHExecSFTPAndHostTrust(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	var allowedPub ssh.PublicKey
	host, port, stop := startMockSSHServer(t, "tester", "secret-pw", nil)
	defer stop()

	// Write minimal config with plaintext password (auto-encrypted on load).
	rawCfg := "version: 1\nhosts:\n  - name: local1\n    host: " + host + "\n    port: " + strconv.Itoa(port) + "\n    user: tester\n    password: \"secret-pw\"\n"
	if err := os.WriteFile(cfgPath, []byte(rawCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := config.Load(cfgPath, false)
	if err != nil {
		t.Fatal(err)
	}
	sess := vault.NewSession(func(initNew bool) (string, error) { return "master-secret", nil })
	if n, err := store.AutoEncryptPlaintext(sess); err != nil || n != 1 {
		t.Fatalf("AutoEncryptPlaintext = %d, %v", n, err)
	}

	// Generate managed key using the same store vault.
	mk, created, err := trust.EnsureManagedKey(store, sess, "default")
	if err != nil || !created {
		t.Fatalf("EnsureManagedKey = %v, %v", created, err)
	}
	allowedPub, _, _, _, err = ssh.ParseAuthorizedKey([]byte(mk.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	// Start a second server that accepts the generated managed key.
	host2, port2, stop2 := startMockSSHServer(t, "tester", "wrong-pw", allowedPub)
	defer stop2()

	resolved := store.Cfg.ResolveHost(store.Cfg.Hosts[0])
	ctx := context.Background()

	// 1. Strict policy rejects unknown host fingerprint.
	if _, err := transport.Dial(ctx, resolved, transport.DialOptions{
		Store:        store,
		VaultSession: sess,
	}); err == nil {
		t.Fatal("expected strict host trust to reject unknown host")
	}

	// 2. TOFU connects and persists known_hosts into config.yaml.
	client, err := transport.Dial(ctx, resolved, transport.DialOptions{
		Store:          store,
		VaultSession:   sess,
		PolicyOverride: config.PolicyTOFU,
	})
	if err != nil {
		t.Fatalf("TOFU dial failed: %v", err)
	}

	// 3. Exec & ExecStream work.
	res, err := client.Exec(ctx, "echo hello-fleet")
	if err != nil || strings.TrimSpace(res.Stdout) != "hello-fleet" {
		t.Fatalf("Exec got %+v, err=%v", res, err)
	}
	var streamBuf bytes.Buffer
	sres, err := client.ExecStream(ctx, "echo stream-ok", &streamBuf, io.Discard)
	if err != nil || sres.ExitCode != 0 || strings.TrimSpace(streamBuf.String()) != "stream-ok" {
		t.Fatalf("ExecStream got %q, err=%v", streamBuf.String(), err)
	}

	// 4. Push (first upload -> idempotent skip -> reject overwrite -> backup overwrite) & Pull.
	localSrc := filepath.Join(dir, "app.txt")
	remoteDst := filepath.Join(dir, "remote-dir", "app.txt")
	if err := os.WriteFile(localSrc, []byte("v1-content\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	p1, err := client.Push(ctx, localSrc, remoteDst, transport.TransferOptions{Method: transport.MethodSFTP})
	if err != nil || !p1.Changed {
		t.Fatalf("first push failed: %+v, %v", p1, err)
	}
	p2, err := client.Push(ctx, localSrc, remoteDst, transport.TransferOptions{Method: transport.MethodSFTP})
	if err != nil || p2.Changed {
		t.Fatalf("second identical push should be idempotent (Changed=false): %+v, %v", p2, err)
	}

	if err := os.WriteFile(localSrc, []byte("v2-content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Push(ctx, localSrc, remoteDst, transport.TransferOptions{Method: transport.MethodSFTP}); err == nil {
		t.Fatal("expected push to refuse overwriting different content without --overwrite/--backup")
	}
	p3, err := client.Push(ctx, localSrc, remoteDst, transport.TransferOptions{Method: transport.MethodSFTP, Backup: true})
	if err != nil || !p3.Changed || p3.BackupAt == "" {
		t.Fatalf("backup push failed: %+v, %v", p3, err)
	}

	pulled := filepath.Join(dir, "pulled.txt")
	pullRes, err := client.Pull(ctx, remoteDst, pulled, transport.TransferOptions{})
	if err != nil || !pullRes.Changed {
		t.Fatalf("pull failed: %+v, %v", pullRes, err)
	}
	gotBytes, _ := os.ReadFile(pulled)
	if string(gotBytes) != "v2-content\n" {
		t.Fatalf("pulled content = %q, want %q", string(gotBytes), "v2-content\n")
	}
	_ = client.Close()

	// 5. Subsequent strict dial succeeds automatically using saved known_hosts.
	reloaded, err := config.Load(cfgPath, false)
	if err != nil {
		t.Fatal(err)
	}
	strictClient, err := transport.Dial(ctx, reloaded.Cfg.ResolveHost(reloaded.Cfg.Hosts[0]), transport.DialOptions{
		Store:        reloaded,
		VaultSession: sess,
	})
	if err != nil {
		t.Fatalf("strict dial with saved known_hosts failed: %v", err)
	}
	_ = strictClient.Close()

	// 6. Managed key authentication succeeds against server accepting only the managed key.
	keyHost := config.ResolvedHost{
		Name:          "keynode",
		Host:          host2,
		Port:          port2,
		User:          "tester",
		ManagedKey:    "default",
		HostKeyPolicy: config.PolicyTOFU,
	}
	keyClient, err := transport.Dial(ctx, keyHost, transport.DialOptions{
		Store:        reloaded,
		VaultSession: sess,
	})
	if err != nil {
		t.Fatalf("managed_key dial failed: %v", err)
	}
	_ = keyClient.Close()
}
