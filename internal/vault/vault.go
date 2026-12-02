package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

const (
	EncPrefix   = "v1:AESGCM:"
	checkMarker = "fleet-vault-v1-ok"
	saltSize    = 16
	keySize     = 32
	argonTime   = 3
	argonMemory = 64 * 1024
	argonThread = 4
)

var (
	ErrWrongPassword = errors.New("主密码不正确")
	ErrLocked        = errors.New("Vault 尚未解锁")
	ErrInvalidCipher = errors.New("无效的密文格式")
)

// Meta stores KDF metadata embedded directly inside config.yaml.
type Meta struct {
	KDF   string `yaml:"kdf"`
	Salt  string `yaml:"salt"`
	Check string `yaml:"check"`
}

// IsEncrypted reports whether s uses fleet's encrypted value prefix.
func IsEncrypted(s string) bool {
	return strings.HasPrefix(s, EncPrefix)
}

// InitMeta creates fresh Argon2id metadata and derives the master key.
func InitMeta(masterPassword string) (Meta, []byte, error) {
	if masterPassword == "" {
		return Meta{}, nil, errors.New("主密码不能为空")
	}
	salt := make([]byte, saltSize)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return Meta{}, nil, fmt.Errorf("generate salt: %w", err)
	}
	key := deriveKey(masterPassword, salt)
	check, err := Encrypt(key, checkMarker)
	if err != nil {
		return Meta{}, nil, err
	}
	return Meta{
		KDF:   "argon2id",
		Salt:  base64.StdEncoding.EncodeToString(salt),
		Check: check,
	}, key, nil
}

// Unlock derives and verifies the master key against Meta.
func Unlock(meta Meta, masterPassword string) ([]byte, error) {
	if meta.KDF != "" && meta.KDF != "argon2id" {
		return nil, fmt.Errorf("不支持的 KDF 算法: %s", meta.KDF)
	}
	salt, err := base64.StdEncoding.DecodeString(meta.Salt)
	if err != nil || len(salt) == 0 {
		return nil, errors.New("配置中的 vault.salt 无效")
	}
	key := deriveKey(masterPassword, salt)
	plain, err := Decrypt(key, meta.Check)
	if err != nil || plain != checkMarker {
		wipe(key)
		return nil, ErrWrongPassword
	}
	return key, nil
}

// Encrypt encrypts plaintext into "v1:AESGCM:<base64(nonce|ciphertext)>".
func Encrypt(key []byte, plaintext string) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("aes gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("random nonce: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return EncPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt decrypts a "v1:AESGCM:..." string using key.
func Decrypt(key []byte, encoded string) (string, error) {
	if !IsEncrypted(encoded) {
		return "", ErrInvalidCipher
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, EncPrefix))
	if err != nil {
		return "", ErrInvalidCipher
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("aes gcm: %w", err)
	}
	ns := gcm.NonceSize()
	if len(raw) < ns+gcm.Overhead() {
		return "", ErrInvalidCipher
	}
	plain, err := gcm.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", ErrWrongPassword
	}
	return string(plain), nil
}

func deriveKey(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThread, keySize)
}

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// Session holds an in-memory unlocked master key for the lifetime of the current process.
type Session struct {
	mu       sync.Mutex
	key      []byte
	prompter func(initNew bool) (string, error)
}

// NewSession creates a new vault session with a password prompt callback.
func NewSession(prompter func(initNew bool) (string, error)) *Session {
	return &Session{prompter: prompter}
}

// IsUnlocked reports whether a master key is currently cached in memory.
func (s *Session) IsUnlocked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.key) > 0
}

// Lock zeroes and clears the cached master key.
func (s *Session) Lock() {
	s.mu.Lock()
	defer s.mu.Unlock()
	wipe(s.key)
	s.key = nil
}

// EnsureKey returns the cached key, or unlocks/initializes meta via the prompter.
// When meta is empty (Salt == ""), it initializes a new Meta and returns initialized=true.
func (s *Session) EnsureKey(meta *Meta) (key []byte, initialized bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.key) > 0 {
		if meta.Salt == "" {
			// Already have an unlocked key in session; initialize meta with random salt?
			// Keep consistent: derive from existing key only if meta already exists.
		} else {
			// Verify cached key works for this config's meta
			if plain, derr := Decrypt(s.key, meta.Check); derr == nil && plain == checkMarker {
				cp := make([]byte, len(s.key))
				copy(cp, s.key)
				return cp, false, nil
			}
		}
	}

	if s.prompter == nil {
		return nil, false, ErrLocked
	}

	isInit := meta.Salt == ""
	pw, err := s.prompter(isInit)
	if err != nil {
		return nil, false, err
	}

	if isInit {
		newMeta, derived, err := InitMeta(pw)
		if err != nil {
			return nil, false, err
		}
		*meta = newMeta
		wipe(s.key)
		s.key = derived
		cp := make([]byte, len(derived))
		copy(cp, derived)
		return cp, true, nil
	}

	derived, err := Unlock(*meta, pw)
	if err != nil {
		return nil, false, err
	}
	wipe(s.key)
	s.key = derived
	cp := make([]byte, len(derived))
	copy(cp, derived)
	return cp, false, nil
}
