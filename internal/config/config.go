package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fanhuadesenlinnn/fleet/internal/vault"
	"gopkg.in/yaml.v3"
)

const (
	CurrentVersion = 1
	PolicyStrict   = "strict"
	PolicyTOFU     = "tofu"
	PolicyInsecure = "insecure"
)

// Duration wraps time.Duration for clean YAML marshaling/unmarshaling.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return err
	}
	s = strings.TrimSpace(s)
	if s == "" {
		*d = 0
		return nil
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("无效的时间格式 %q（示例: 10s, 2m, 1h）: %w", s, err)
	}
	*d = Duration(parsed)
	return nil
}

func (d Duration) MarshalYAML() (any, error) {
	return time.Duration(d).String(), nil
}

func (d Duration) Duration() time.Duration {
	return time.Duration(d)
}

// Config is the single-file portable configuration for fleet.
type Config struct {
	Version    int                   `yaml:"version,omitempty"`
	Vault      *vault.Meta           `yaml:"vault,omitempty"`
	Defaults   Defaults              `yaml:"defaults,omitempty"`
	Keys       map[string]ManagedKey `yaml:"keys,omitempty"`
	KnownHosts map[string]string     `yaml:"known_hosts,omitempty"`
	Hosts      []HostConfig          `yaml:"hosts,omitempty"`
}

// Defaults defines inherited settings for all hosts.
type Defaults struct {
	User          string   `yaml:"user,omitempty"`
	Port          int      `yaml:"port,omitempty"`
	Key           string   `yaml:"key,omitempty"`
	ManagedKey    string   `yaml:"managed_key,omitempty"`
	Password      string   `yaml:"password,omitempty"`
	PasswordEnc   string   `yaml:"password_enc,omitempty"`
	PasswordEnv   string   `yaml:"password_env,omitempty"`
	Concurrency   int      `yaml:"concurrency,omitempty"`
	Timeout       Duration `yaml:"timeout,omitempty"`
	HostKeyPolicy string   `yaml:"host_key_policy,omitempty"`
	Lang          string   `yaml:"lang,omitempty"`
	ASCII         bool     `yaml:"ascii,omitempty"`
}

// ManagedKey stores a fleet-managed SSH keypair embedded inside config.yaml.
type ManagedKey struct {
	Comment       string `yaml:"comment,omitempty"`
	PublicKey     string `yaml:"public_key"`
	PrivateKeyEnc string `yaml:"private_key_enc"`
}

// HostConfig defines a single host entry in config.yaml.
type HostConfig struct {
	Name        string   `yaml:"name,omitempty"`
	Host        string   `yaml:"host"`
	User        string   `yaml:"user,omitempty"`
	Port        int      `yaml:"port,omitempty"`
	Tags        []string `yaml:"tags,omitempty"`
	Key         string   `yaml:"key,omitempty"`
	ManagedKey  string   `yaml:"managed_key,omitempty"`
	Password    string   `yaml:"password,omitempty"`
	PasswordEnc string   `yaml:"password_enc,omitempty"`
	PasswordEnv string   `yaml:"password_env,omitempty"`
	Jump        string   `yaml:"jump,omitempty"`
	Note        string   `yaml:"note,omitempty"`
}

// EffectiveName returns Name if set, otherwise Host.
func (h HostConfig) EffectiveName() string {
	if strings.TrimSpace(h.Name) != "" {
		return strings.TrimSpace(h.Name)
	}
	return strings.TrimSpace(h.Host)
}

// ResolvedHost is a host with all Defaults applied.
type ResolvedHost struct {
	Name          string
	Host          string
	User          string
	Port          int
	Tags          []string
	Key           string
	ManagedKey    string
	PasswordEnc   string
	PasswordEnv   string
	Jump          string
	Note          string
	Timeout       time.Duration
	HostKeyPolicy string
}

// Address returns host:port.
func (r ResolvedHost) Address() string {
	return fmt.Sprintf("%s:%d", r.Host, r.Port)
}

// DefaultConfigDir returns ~/.config/fleet (honoring XDG_CONFIG_HOME).
func DefaultConfigDir() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "fleet"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("无法获取用户主目录: %w", err)
	}
	return filepath.Join(home, ".config", "fleet"), nil
}

// DefaultConfigPath returns the authoritative default config path.
func DefaultConfigPath() (string, error) {
	if env := strings.TrimSpace(os.Getenv("FLEET_CONFIG")); env != "" {
		return ExpandPath(env), nil
	}
	dir, err := DefaultConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.yaml"), nil
}

// DefaultLogsDir returns ~/.config/fleet/logs.
func DefaultLogsDir() (string, error) {
	dir, err := DefaultConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "logs"), nil
}

// ExpandPath expands leading ~/ to the user's home directory.
func ExpandPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

// Store holds both the parsed Config and its raw YAML AST for lossless updates.
type Store struct {
	Path      string
	Ephemeral bool // true when loaded via explicit -c flag
	Doc       *yaml.Node
	Cfg       Config
}

// Load reads, decodes, and validates a fleet configuration file.
func Load(path string, ephemeral bool) (*Store, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var doc yaml.Node
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("解析配置文件 %s 失败: %w", path, err)
		}
	} else {
		doc = yaml.Node{
			Kind: yaml.DocumentNode,
			Content: []*yaml.Node{
				{Kind: yaml.MappingNode},
			},
		}
	}

	var cfg Config
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("配置文件 %s 格式校验失败: %w", path, err)
		}
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("配置文件 %s 校验失败: %w", path, err)
	}

	return &Store{
		Path:      path,
		Ephemeral: ephemeral,
		Doc:       &doc,
		Cfg:       cfg,
	}, nil
}

// Validate checks semantic invariants of Config.
func (c *Config) Validate() error {
	if c.Version != 0 && c.Version != CurrentVersion {
		return fmt.Errorf("不支持的配置版本 version: %d（当前仅支持 version: %d）", c.Version, CurrentVersion)
	}

	if c.Defaults.Password != "" && c.Defaults.PasswordEnc != "" {
		return errors.New("defaults 不能同时设置 password 和 password_enc，请删掉旧的 password_enc 后再写新密码")
	}
	if c.Defaults.Key != "" && c.Defaults.ManagedKey != "" {
		return errors.New("defaults 不能同时设置 key 和 managed_key")
	}
	if c.Defaults.ManagedKey != "" {
		if _, ok := c.Keys[c.Defaults.ManagedKey]; !ok {
			return fmt.Errorf("defaults.managed_key 引用了不存在的托管密钥 %q", c.Defaults.ManagedKey)
		}
	}
	if c.Defaults.HostKeyPolicy != "" {
		switch c.Defaults.HostKeyPolicy {
		case PolicyStrict, PolicyTOFU, PolicyInsecure:
		default:
			return fmt.Errorf("无效的 defaults.host_key_policy: %q（可选: strict, tofu, insecure）", c.Defaults.HostKeyPolicy)
		}
	}

	seen := make(map[string]struct{}, len(c.Hosts))
	for i, h := range c.Hosts {
		if strings.TrimSpace(h.Host) == "" {
			return fmt.Errorf("hosts[%d] 缺少 host 地址", i)
		}
		name := h.EffectiveName()
		if strings.HasPrefix(name, "@") {
			return fmt.Errorf("主机名 %q 不能以 '@' 开头（'@' 保留给标签选择器）", name)
		}
		if strings.ContainsAny(name, ", \t\n\r") {
			return fmt.Errorf("主机名 %q 不能包含逗号或空白字符", name)
		}
		if _, dup := seen[name]; dup {
			return fmt.Errorf("存在重复的主机名 %q", name)
		}
		seen[name] = struct{}{}

		if h.Password != "" && h.PasswordEnc != "" {
			return fmt.Errorf("主机 %q 不能同时设置 password 和 password_enc，请删掉旧的 password_enc 后再写新密码", name)
		}
		if h.Key != "" && h.ManagedKey != "" {
			return fmt.Errorf("主机 %q 不能同时设置 key 和 managed_key", name)
		}
		if h.ManagedKey != "" {
			if _, ok := c.Keys[h.ManagedKey]; !ok {
				return fmt.Errorf("主机 %q 引用了不存在的托管密钥 %q", name, h.ManagedKey)
			}
		}
		for _, tag := range h.Tags {
			t := strings.TrimSpace(tag)
			if t == "" || t == "all" || strings.HasPrefix(t, "@") {
				return fmt.Errorf("主机 %q 包含无效标签 %q（不能为 'all' 或以 '@' 开头）", name, tag)
			}
		}
	}

	// Validate jump host references.
	for _, h := range c.Hosts {
		if h.Jump == "" {
			continue
		}
		if h.Jump == h.EffectiveName() {
			return fmt.Errorf("主机 %q 的跳板机不能指向自己", h.EffectiveName())
		}
		if _, ok := seen[h.Jump]; !ok {
			return fmt.Errorf("主机 %q 引用的跳板机 %q 不存在", h.EffectiveName(), h.Jump)
		}
	}

	return nil
}

// EffectiveConcurrency returns configured concurrency or default 5.
func (c *Config) EffectiveConcurrency() int {
	if c.Defaults.Concurrency > 0 {
		return c.Defaults.Concurrency
	}
	return 5
}

// EffectiveTimeout returns configured timeout or default 30s.
func (c *Config) EffectiveTimeout() time.Duration {
	if c.Defaults.Timeout.Duration() > 0 {
		return c.Defaults.Timeout.Duration()
	}
	return 30 * time.Second
}

// EffectivePolicy returns configured host key policy or strict.
func (c *Config) EffectivePolicy() string {
	if c.Defaults.HostKeyPolicy != "" {
		return c.Defaults.HostKeyPolicy
	}
	return PolicyStrict
}

// ResolveHost merges Defaults into a HostConfig.
func (c *Config) ResolveHost(h HostConfig) ResolvedHost {
	r := ResolvedHost{
		Name:          h.EffectiveName(),
		Host:          strings.TrimSpace(h.Host),
		User:          strings.TrimSpace(h.User),
		Port:          h.Port,
		Tags:          append([]string(nil), h.Tags...),
		Key:           strings.TrimSpace(h.Key),
		ManagedKey:    strings.TrimSpace(h.ManagedKey),
		PasswordEnc:   h.PasswordEnc,
		PasswordEnv:   strings.TrimSpace(h.PasswordEnv),
		Jump:          strings.TrimSpace(h.Jump),
		Note:          h.Note,
		Timeout:       c.EffectiveTimeout(),
		HostKeyPolicy: c.EffectivePolicy(),
	}
	if r.User == "" {
		if strings.TrimSpace(c.Defaults.User) != "" {
			r.User = strings.TrimSpace(c.Defaults.User)
		} else {
			r.User = "root"
		}
	}
	if r.Port <= 0 {
		if c.Defaults.Port > 0 {
			r.Port = c.Defaults.Port
		} else {
			r.Port = 22
		}
	}
	// Host-level key/managed_key overrides defaults key/managed_key cleanly.
	if r.Key == "" && r.ManagedKey == "" {
		r.Key = strings.TrimSpace(c.Defaults.Key)
		r.ManagedKey = strings.TrimSpace(c.Defaults.ManagedKey)
	}
	if r.PasswordEnc == "" {
		r.PasswordEnc = c.Defaults.PasswordEnc
	}
	if r.PasswordEnv == "" {
		r.PasswordEnv = strings.TrimSpace(c.Defaults.PasswordEnv)
	}
	return r
}

// FindHost looks up a host by name or IP.
func (c *Config) FindHost(nameOrIP string) (HostConfig, bool) {
	for _, h := range c.Hosts {
		if h.EffectiveName() == nameOrIP || h.Host == nameOrIP {
			return h, true
		}
	}
	return HostConfig{}, false
}

// HasPlaintextPasswords reports whether defaults or any host contains a plaintext password.
func (c *Config) HasPlaintextPasswords() bool {
	if c.Defaults.Password != "" {
		return true
	}
	for _, h := range c.Hosts {
		if h.Password != "" {
			return true
		}
	}
	return false
}

// AllTags returns a sorted-by-appearance unique list of tags.
func (c *Config) AllTags() []string {
	seen := make(map[string]struct{})
	var out []string
	for _, h := range c.Hosts {
		for _, t := range h.Tags {
			if _, ok := seen[t]; !ok {
				seen[t] = struct{}{}
				out = append(out, t)
			}
		}
	}
	return out
}
