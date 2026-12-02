package trust

import (
	"strings"
	"testing"

	"github.com/fanhuadesenlinnn/fleet/internal/vault"
	"golang.org/x/crypto/ssh"
)

func TestGenerateKeyPairRoundTrip(t *testing.T) {
	_, vKey, err := vault.InitMeta("master")
	if err != nil {
		t.Fatal(err)
	}
	mk, err := GenerateKeyPair("default", vKey)
	if err != nil {
		t.Fatalf("GenerateKeyPair failed: %v", err)
	}
	if !strings.Contains(mk.PublicKey, "fleet-managed:default") {
		t.Fatalf("expected marker in public key, got %q", mk.PublicKey)
	}
	pemText, err := vault.Decrypt(vKey, mk.PrivateKeyEnc)
	if err != nil {
		t.Fatalf("decrypt private key failed: %v", err)
	}
	if _, err := ssh.ParsePrivateKey([]byte(pemText)); err != nil {
		t.Fatalf("parse decrypted private key failed: %v", err)
	}
}
