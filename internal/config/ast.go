package config

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/fanhuadesenlinnn/fleet/internal/safefile"
	"github.com/fanhuadesenlinnn/fleet/internal/vault"
	"gopkg.in/yaml.v3"
)

// Save writes the current YAML AST back to disk atomically with 0600 permissions,
// preserving all user comments and formatting.
func (s *Store) Save() error {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(s.Doc); err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}
	if err := enc.Close(); err != nil {
		return err
	}
	return safefile.WriteAtomic(s.Path, buf.Bytes(), 0o600)
}

func (s *Store) rootMapping() *yaml.Node {
	if s.Doc == nil || len(s.Doc.Content) == 0 {
		s.Doc = &yaml.Node{
			Kind:    yaml.DocumentNode,
			Content: []*yaml.Node{{Kind: yaml.MappingNode}},
		}
	}
	root := s.Doc.Content[0]
	if root.Kind != yaml.MappingNode {
		root = &yaml.Node{Kind: yaml.MappingNode}
		s.Doc.Content[0] = root
	}
	return root
}

func findMapKeyIndex(m *yaml.Node, key string) int {
	if m == nil || m.Kind != yaml.MappingNode {
		return -1
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}
	return -1
}

func getOrCreateMapChild(parent *yaml.Node, key string, kind yaml.Kind) *yaml.Node {
	if idx := findMapKeyIndex(parent, key); idx >= 0 {
		return parent.Content[idx+1]
	}
	kNode := &yaml.Node{Kind: yaml.ScalarNode, Value: key}
	vNode := &yaml.Node{Kind: kind}
	parent.Content = append(parent.Content, kNode, vNode)
	return vNode
}

func setScalarField(m *yaml.Node, key, val string) {
	if idx := findMapKeyIndex(m, key); idx >= 0 {
		m.Content[idx+1].Kind = yaml.ScalarNode
		m.Content[idx+1].Tag = "!!str"
		m.Content[idx+1].Value = val
		return
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val},
	)
}

func deleteMapKey(m *yaml.Node, key string) bool {
	idx := findMapKeyIndex(m, key)
	if idx < 0 {
		return false
	}
	m.Content = append(m.Content[:idx], m.Content[idx+2:]...)
	return true
}

func (s *Store) upsertVaultMetaNode(meta vault.Meta) {
	root := s.rootMapping()
	var vNode *yaml.Node
	if idx := findMapKeyIndex(root, "vault"); idx >= 0 {
		vNode = root.Content[idx+1]
		if vNode.Kind != yaml.MappingNode {
			vNode.Kind = yaml.MappingNode
			vNode.Content = nil
		}
	} else {
		// Insert vault near the top (right after version if present).
		kNode := &yaml.Node{Kind: yaml.ScalarNode, Value: "vault"}
		vNode = &yaml.Node{Kind: yaml.MappingNode}
		insertAt := 0
		if vIdx := findMapKeyIndex(root, "version"); vIdx >= 0 {
			insertAt = vIdx + 2
		}
		tail := append([]*yaml.Node{kNode, vNode}, root.Content[insertAt:]...)
		root.Content = append(root.Content[:insertAt], tail...)
	}
	setScalarField(vNode, "kdf", meta.KDF)
	setScalarField(vNode, "salt", meta.Salt)
	setScalarField(vNode, "check", meta.Check)
}

// AutoEncryptPlaintext scans defaults.password and hosts[*].password, encrypts any
// plaintext passwords in-place (renaming the YAML key to password_enc while preserving
// comments), and atomically writes the config back to disk.
func (s *Store) AutoEncryptPlaintext(sess *vault.Session) (int, error) {
	if !s.Cfg.HasPlaintextPasswords() {
		return 0, nil
	}

	var meta vault.Meta
	if s.Cfg.Vault != nil {
		meta = *s.Cfg.Vault
	}
	key, initialized, err := sess.EnsureKey(&meta)
	if err != nil {
		return 0, err
	}
	if initialized || s.Cfg.Vault == nil {
		mCopy := meta
		s.Cfg.Vault = &mCopy
		s.upsertVaultMetaNode(meta)
	}

	root := s.rootMapping()
	count := 0

	// 1. Encrypt defaults.password if present.
	if s.Cfg.Defaults.Password != "" {
		encVal, err := vault.Encrypt(key, s.Cfg.Defaults.Password)
		if err != nil {
			return 0, err
		}
		if dIdx := findMapKeyIndex(root, "defaults"); dIdx >= 0 {
			dNode := root.Content[dIdx+1]
			if pIdx := findMapKeyIndex(dNode, "password"); pIdx >= 0 {
				dNode.Content[pIdx].Value = "password_enc"
				dNode.Content[pIdx+1].Value = encVal
				dNode.Content[pIdx+1].Style = yaml.DoubleQuotedStyle
			}
		}
		s.Cfg.Defaults.Password = ""
		s.Cfg.Defaults.PasswordEnc = encVal
		count++
	}

	// 2. Encrypt hosts[i].password if present.
	if hIdx := findMapKeyIndex(root, "hosts"); hIdx >= 0 {
		seq := root.Content[hIdx+1]
		if seq.Kind == yaml.SequenceNode {
			for i, item := range seq.Content {
				if i >= len(s.Cfg.Hosts) || s.Cfg.Hosts[i].Password == "" {
					continue
				}
				encVal, err := vault.Encrypt(key, s.Cfg.Hosts[i].Password)
				if err != nil {
					return 0, err
				}
				if pIdx := findMapKeyIndex(item, "password"); pIdx >= 0 {
					item.Content[pIdx].Value = "password_enc"
					item.Content[pIdx+1].Value = encVal
					item.Content[pIdx+1].Style = yaml.DoubleQuotedStyle
				}
				s.Cfg.Hosts[i].Password = ""
				s.Cfg.Hosts[i].PasswordEnc = encVal
				count++
			}
		}
	}

	if count > 0 {
		if err := s.Save(); err != nil {
			return 0, fmt.Errorf("自动加密写回配置失败: %w", err)
		}
	}
	return count, nil
}

// AddHost appends a host entry to the AST and saves.
func (s *Store) AddHost(h HostConfig) error {
	name := h.EffectiveName()
	if _, exists := s.Cfg.FindHost(name); exists {
		return fmt.Errorf("主机 %q 已存在", name)
	}
	s.Cfg.Hosts = append(s.Cfg.Hosts, h)
	if err := s.Cfg.Validate(); err != nil {
		s.Cfg.Hosts = s.Cfg.Hosts[:len(s.Cfg.Hosts)-1]
		return err
	}

	root := s.rootMapping()
	seq := getOrCreateMapChild(root, "hosts", yaml.SequenceNode)
	node := &yaml.Node{Kind: yaml.MappingNode}
	if h.Name != "" {
		setScalarField(node, "name", h.Name)
	}
	setScalarField(node, "host", h.Host)
	if h.User != "" {
		setScalarField(node, "user", h.User)
	}
	if h.Port > 0 {
		node.Content = append(node.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "port"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprintf("%d", h.Port)},
		)
	}
	if len(h.Tags) > 0 {
		tSeq := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
		for _, t := range h.Tags {
			tSeq.Content = append(tSeq.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: t})
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "tags"}, tSeq)
	}
	if h.Key != "" {
		setScalarField(node, "key", h.Key)
	}
	if h.ManagedKey != "" {
		setScalarField(node, "managed_key", h.ManagedKey)
	}
	if h.PasswordEnc != "" {
		setScalarField(node, "password_enc", h.PasswordEnc)
	}
	if h.Jump != "" {
		setScalarField(node, "jump", h.Jump)
	}
	if h.Note != "" {
		setScalarField(node, "note", h.Note)
	}
	seq.Content = append(seq.Content, node)
	return s.Save()
}

// RemoveHost removes a host by name or IP from the AST and saves.
func (s *Store) RemoveHost(nameOrIP string) error {
	targetIdx := -1
	for i, h := range s.Cfg.Hosts {
		if h.EffectiveName() == nameOrIP || h.Host == nameOrIP {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		return fmt.Errorf("未找到主机 %q", nameOrIP)
	}
	removedName := s.Cfg.Hosts[targetIdx].EffectiveName()
	for _, h := range s.Cfg.Hosts {
		if h.Jump == removedName {
			return fmt.Errorf("无法删除 %q：主机 %q 正将其作为跳板机 (jump)", removedName, h.EffectiveName())
		}
	}

	s.Cfg.Hosts = append(s.Cfg.Hosts[:targetIdx], s.Cfg.Hosts[targetIdx+1:]...)
	root := s.rootMapping()
	if hIdx := findMapKeyIndex(root, "hosts"); hIdx >= 0 {
		seq := root.Content[hIdx+1]
		if seq.Kind == yaml.SequenceNode && targetIdx < len(seq.Content) {
			seq.Content = append(seq.Content[:targetIdx], seq.Content[targetIdx+1:]...)
		}
	}
	return s.Save()
}

func (s *Store) findHostNode(name string) (int, *yaml.Node) {
	root := s.rootMapping()
	hIdx := findMapKeyIndex(root, "hosts")
	if hIdx < 0 {
		return -1, nil
	}
	seq := root.Content[hIdx+1]
	if seq.Kind != yaml.SequenceNode {
		return -1, nil
	}
	for i, h := range s.Cfg.Hosts {
		if h.EffectiveName() == name && i < len(seq.Content) {
			return i, seq.Content[i]
		}
	}
	return -1, nil
}

// SetHostManagedKey binds a host to a managed key (clearing host.key if set).
func (s *Store) SetHostManagedKey(hostName, keyName string) error {
	idx, node := s.findHostNode(hostName)
	if idx < 0 {
		return fmt.Errorf("未找到主机 %q", hostName)
	}
	// If defaults.managed_key already matches and host has no overriding key, keep host clean.
	if s.Cfg.Defaults.ManagedKey == keyName && s.Cfg.Hosts[idx].Key == "" && s.Cfg.Hosts[idx].ManagedKey == "" {
		return nil
	}
	deleteMapKey(node, "key")
	setScalarField(node, "managed_key", keyName)
	s.Cfg.Hosts[idx].Key = ""
	s.Cfg.Hosts[idx].ManagedKey = keyName
	return s.Save()
}

// ClearHostManagedKey removes a specific managed_key binding from a host.
func (s *Store) ClearHostManagedKey(hostName, keyName string) error {
	idx, node := s.findHostNode(hostName)
	if idx < 0 {
		return nil
	}
	if s.Cfg.Hosts[idx].ManagedKey != keyName {
		return nil
	}
	deleteMapKey(node, "managed_key")
	s.Cfg.Hosts[idx].ManagedKey = ""
	return s.Save()
}

// SetHostPasswordEnc sets password_enc on a host (and ensures vault metadata is stored).
func (s *Store) SetHostPasswordEnc(hostName, encVal string, meta vault.Meta) error {
	idx, node := s.findHostNode(hostName)
	if idx < 0 {
		return fmt.Errorf("未找到主机 %q", hostName)
	}
	if s.Cfg.Vault == nil {
		mCopy := meta
		s.Cfg.Vault = &mCopy
		s.upsertVaultMetaNode(meta)
	}
	deleteMapKey(node, "password")
	setScalarField(node, "password_enc", encVal)
	s.Cfg.Hosts[idx].Password = ""
	s.Cfg.Hosts[idx].PasswordEnc = encVal
	return s.Save()
}

// UpsertManagedKey inserts or updates a managed key inside config.yaml's keys section.
func (s *Store) UpsertManagedKey(name string, mk ManagedKey, meta vault.Meta, setDefaultIfEmpty bool) error {
	if s.Cfg.Vault == nil {
		mCopy := meta
		s.Cfg.Vault = &mCopy
		s.upsertVaultMetaNode(meta)
	}
	if s.Cfg.Keys == nil {
		s.Cfg.Keys = make(map[string]ManagedKey)
	}
	s.Cfg.Keys[name] = mk

	root := s.rootMapping()
	keysNode := getOrCreateMapChild(root, "keys", yaml.MappingNode)
	kMap := getOrCreateMapChild(keysNode, name, yaml.MappingNode)
	if mk.Comment != "" {
		setScalarField(kMap, "comment", mk.Comment)
	}
	setScalarField(kMap, "public_key", strings.TrimSpace(mk.PublicKey))
	setScalarField(kMap, "private_key_enc", mk.PrivateKeyEnc)

	if setDefaultIfEmpty && s.Cfg.Defaults.ManagedKey == "" && s.Cfg.Defaults.Key == "" {
		dNode := getOrCreateMapChild(root, "defaults", yaml.MappingNode)
		setScalarField(dNode, "managed_key", name)
		s.Cfg.Defaults.ManagedKey = name
	}
	return s.Save()
}

// RemoveManagedKey deletes a managed key if no host or defaults references it.
func (s *Store) RemoveManagedKey(name string) error {
	if _, ok := s.Cfg.Keys[name]; !ok {
		return fmt.Errorf("未找到托管密钥 %q", name)
	}
	var refs []string
	if s.Cfg.Defaults.ManagedKey == name {
		refs = append(refs, "defaults")
	}
	for _, h := range s.Cfg.Hosts {
		if h.ManagedKey == name {
			refs = append(refs, h.EffectiveName())
		}
	}
	if len(refs) > 0 {
		return fmt.Errorf("无法删除密钥 %q，仍被以下项引用: %s", name, strings.Join(refs, ", "))
	}

	delete(s.Cfg.Keys, name)
	root := s.rootMapping()
	if kIdx := findMapKeyIndex(root, "keys"); kIdx >= 0 {
		deleteMapKey(root.Content[kIdx+1], name)
	}
	return s.Save()
}

// SetKnownHost records a trusted host public key line in config.yaml.
func (s *Store) SetKnownHost(addr, pubKeyLine string) error {
	if s.Cfg.KnownHosts == nil {
		s.Cfg.KnownHosts = make(map[string]string)
	}
	s.Cfg.KnownHosts[addr] = strings.TrimSpace(pubKeyLine)

	root := s.rootMapping()
	khNode := getOrCreateMapChild(root, "known_hosts", yaml.MappingNode)
	setScalarField(khNode, addr, strings.TrimSpace(pubKeyLine))
	return s.Save()
}
