package config

// DefaultTemplate returns a clean, minimal starter config.yaml with helpful comments.
func DefaultTemplate() string {
	return `# fleet 主配置文件 (~/.config/fleet/config.yaml)
# 换电脑时只需拷贝此单文件（含内嵌加密的密码与托管密钥），即可完整还原环境。
# 支持直接编辑此文件批量增删主机；写了明文 password 后，软件启动会自动转为 password_enc 加密保存。

version: 1

defaults:
  user: root
  port: 22
  # key: ~/.ssh/id_ed25519      # 使用本机私钥；若使用软件托管密钥则写 managed_key: default
  password_env: SSHPASS         # 临时环境变量密码兜底
  concurrency: 5
  timeout: 30s
  host_key_policy: strict       # strict（严格）| tofu（首次自动信任并记录）| insecure（跳过）

hosts: []
  # 示例 1：最简主机（继承 defaults 的用户、端口、密钥）
  # - name: web01
  #   host: 10.0.0.11
  #   tags: [prod, web]
  #
  # 示例 2：手写明文密码（启动 fleet 后会自动原地加密为 password_enc）
  # - name: db01
  #   host: 10.0.0.21
  #   port: 2222
  #   tags: [prod, db]
  #   password: "your-password"
  #
  # 示例 3：跳板机 + 独立本机私钥
  # - name: app01
  #   host: 10.0.1.10
  #   jump: web01
  #   key: ~/.ssh/legacy_rsa
`
}
