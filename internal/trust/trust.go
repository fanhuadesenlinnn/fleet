package trust

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"os"
	"strings"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/shellquote"
	"github.com/fanhuadesenlinnn/fleet/internal/transport"
	"github.com/fanhuadesenlinnn/fleet/internal/vault"
	"golang.org/x/crypto/ssh"
)

const MarkerPrefix = "fleet-managed:"

// GenerateKeyPair creates a new Ed25519 keypair, encrypts the private key with vaultKey,
// and returns a ManagedKey ready to embed in config.yaml.
func GenerateKeyPair(keyName string, vaultKey []byte) (config.ManagedKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return config.ManagedKey{}, fmt.Errorf("生成 Ed25519 密钥失败: %w", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return config.ManagedKey{}, fmt.Errorf("转换公钥失败: %w", err)
	}
	pemBlock, err := ssh.MarshalPrivateKey(priv, MarkerPrefix+keyName)
	if err != nil {
		return config.ManagedKey{}, fmt.Errorf("编码私钥失败: %w", err)
	}
	pemBytes := pem.EncodeToMemory(pemBlock)
	encPriv, err := vault.Encrypt(vaultKey, string(pemBytes))
	if err != nil {
		return config.ManagedKey{}, fmt.Errorf("加密私钥失败: %w", err)
	}

	comment := MarkerPrefix + keyName
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " " + comment
	return config.ManagedKey{
		Comment:       comment,
		PublicKey:     pubLine,
		PrivateKeyEnc: encPriv,
	}, nil
}

// ImportLocalKey imports a local private key file into an encrypted ManagedKey.
func ImportLocalKey(keyName, localPrivPath string, vaultKey []byte) (config.ManagedKey, error) {
	raw, err := os.ReadFile(config.ExpandPath(localPrivPath))
	if err != nil {
		return config.ManagedKey{}, fmt.Errorf("读取本机私钥 %s 失败: %w", localPrivPath, err)
	}
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		return config.ManagedKey{}, fmt.Errorf("解析本机私钥失败（若私钥带密码保护请先解密）: %w", err)
	}
	encPriv, err := vault.Encrypt(vaultKey, string(raw))
	if err != nil {
		return config.ManagedKey{}, err
	}
	comment := MarkerPrefix + keyName
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " " + comment
	return config.ManagedKey{
		Comment:       comment,
		PublicKey:     pubLine,
		PrivateKeyEnc: encPriv,
	}, nil
}

// EnsureManagedKey returns the named ManagedKey from store, generating it if absent.
func EnsureManagedKey(store *config.Store, sess *vault.Session, keyName string) (config.ManagedKey, bool, error) {
	if mk, ok := store.Cfg.Keys[keyName]; ok {
		return mk, false, nil
	}
	var meta vault.Meta
	if store.Cfg.Vault != nil {
		meta = *store.Cfg.Vault
	}
	vKey, _, err := sess.EnsureKey(&meta)
	if err != nil {
		return config.ManagedKey{}, false, err
	}
	mk, err := GenerateKeyPair(keyName, vKey)
	if err != nil {
		return config.ManagedKey{}, false, err
	}
	if err := store.UpsertManagedKey(keyName, mk, meta, true); err != nil {
		return config.ManagedKey{}, false, err
	}
	return mk, true, nil
}

// AddKeyToRemote idempotently appends pubKeyLine to remote ~/.ssh/authorized_keys.
func AddKeyToRemote(ctx context.Context, client *transport.Client, pubKeyLine string) (bool, error) {
	line := strings.TrimSpace(pubKeyLine)
	if line == "" {
		return false, fmt.Errorf("公钥不能为空")
	}
	// Idempotent POSIX shell script: creates ~/.ssh (0700), authorized_keys (0600),
	// and appends the exact line only if not already present.
	script := fmt.Sprintf(`set -e
mkdir -p "$HOME/.ssh"
chmod 700 "$HOME/.ssh"
AK="$HOME/.ssh/authorized_keys"
touch "$AK"
chmod 600 "$AK"
KEY=%s
if grep -Fqx "$KEY" "$AK"; then
  echo "ALREADY_PRESENT"
else
  printf '%%s\n' "$KEY" >> "$AK"
  echo "ADDED"
fi`, shellquote.Quote(line))

	res, err := client.Exec(ctx, script)
	if err != nil {
		return false, fmt.Errorf("写入远端 authorized_keys 失败: %w (%s)", err, strings.TrimSpace(res.Stderr))
	}
	return strings.Contains(res.Stdout, "ADDED"), nil
}

// RemoveKeyFromRemote removes lines matching marker (or exact pubKeyLine) from remote ~/.ssh/authorized_keys.
func RemoveKeyFromRemote(ctx context.Context, client *transport.Client, marker string) (bool, error) {
	marker = strings.TrimSpace(marker)
	if marker == "" {
		return false, fmt.Errorf("删除标记不能为空")
	}
	script := fmt.Sprintf(`set -e
AK="$HOME/.ssh/authorized_keys"
if [ ! -f "$AK" ]; then
  echo "NOT_FOUND"
  exit 0
fi
MARKER=%s
if ! grep -Fq "$MARKER" "$AK"; then
  echo "NOT_FOUND"
  exit 0
fi
TMP="$AK.fleet-tmp.$$"
grep -Fv "$MARKER" "$AK" > "$TMP" || true
chmod 600 "$TMP"
mv "$TMP" "$AK"
echo "REMOVED"`, shellquote.Quote(marker))

	res, err := client.Exec(ctx, script)
	if err != nil {
		return false, fmt.Errorf("清理远端 authorized_keys 失败: %w (%s)", err, strings.TrimSpace(res.Stderr))
	}
	return strings.Contains(res.Stdout, "REMOVED"), nil
}
