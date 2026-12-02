package vault

import "testing"

func TestVaultRoundTrip(t *testing.T) {
	meta, key, err := InitMeta("super-secret-master")
	if err != nil {
		t.Fatalf("InitMeta failed: %v", err)
	}
	if meta.KDF != "argon2id" || meta.Salt == "" || !IsEncrypted(meta.Check) {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	enc, err := Encrypt(key, "db-pass-123!")
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}
	if !IsEncrypted(enc) {
		t.Fatalf("expected encrypted prefix, got %q", enc)
	}

	unlocked, err := Unlock(meta, "super-secret-master")
	if err != nil {
		t.Fatalf("Unlock failed: %v", err)
	}
	plain, err := Decrypt(unlocked, enc)
	if err != nil {
		t.Fatalf("Decrypt failed: %v", err)
	}
	if plain != "db-pass-123!" {
		t.Fatalf("got %q, want %q", plain, "db-pass-123!")
	}

	if _, err := Unlock(meta, "wrong-password"); err != ErrWrongPassword {
		t.Fatalf("expected ErrWrongPassword, got %v", err)
	}
}
