# fleet

`fleet` 是一个单二进制、本地优先的 SSH 主机管理与轻量部署指挥台。

- **一文件走天下**：默认配置位于 `~/.config/fleet/config.yaml`，换电脑只需拷走这一个文件（含内嵌加密的密码和托管 SSH 密钥），即可完整还原环境。
- **手写即加密**：支持直接编辑 YAML 批量增删主机；写了明文 `password`，软件启动后自动原地加密并改名为 `password_enc`（完整保留你的注释与排版）。
- **心智极简**：只有 5 个核心动词（`ssh` / `exec` / `push` / `pull` / `trust` / `deploy`）和 1 套目标规则（`web01` / `@prod` / `@all`）。
- **指挥舱内置控制台**：直接敲 `fleet` 进入交互控制台，支持编号/别名秒连、`use @prod` 上下文锁定、Tab 补全，语法与命令行 100% 同构。
- **实用多步骤部署**：扁平化 `steps` 声明式 YAML，支持 `--plan`、`--check --diff`、`when`/`register`、灰度 `--serial` 与实时流式 `-s`。

---

## 快速开始

### 一键安装

macOS / Linux：

```bash
curl -fsSL https://raw.githubusercontent.com/fanhuadesenlinnn/fleet/main/scripts/install.sh | sh
```

Windows PowerShell：

```powershell
irm https://raw.githubusercontent.com/fanhuadesenlinnn/fleet/main/scripts/install.ps1 | iex
```

或从源码构建：

```bash
go build -o fleet ./cmd/fleet
```

### 1. 初始化配置（或直接手写 4 行配置）

```bash
fleet init
```

最小可用 `~/.config/fleet/config.yaml` 只需 4 行：

```yaml
hosts:
  - host: 10.0.0.11
    password: "your-password" # 启动 fleet 后会自动原地加密为 password_enc
```

### 2. 常用命令

```bash
# 进入内置交互控制台（支持编号直连、use @prod 上下文、Tab 补全）
fleet

# 直接 SSH 登录
fleet web01

# 单机/批量执行命令（多机加 -s 逐台实时看输出）
fleet exec @prod "uptime"
fleet exec @prod -s "bash /tmp/install.sh"

# 安全文件上传/下载（SHA-256 校验 + 原子替换，支持 auto/sftp/rsync）
fleet push @prod ./dist/app /opt/app --backup
fleet pull web01 /etc/nginx/nginx.conf ./nginx.conf

# 一键批量打通免密（默认使用配置内嵌的加密托管密钥），用完可精准撤回
SSHPASS=xxx fleet trust @new --tofu
fleet trust @new --remove

# 临时项目清单（不污染主配置，目标可省略默认全选）
fleet -c ./customer.yaml exec "hostname"
fleet -c ./customer.yaml deploy ./setup.yaml --check --diff
```

### 3. 多步骤 Deploy 示例

```yaml
name: 部署 Web 服务
target: "@prod"
vars:
  app_dir: /opt/app

steps:
  - name: 确保目录存在
    file: { path: "{{ app_dir }}", state: directory, mode: "0755" }

  - name: 上传程序
    copy: { src: ./dist/app, dst: "{{ app_dir }}/app", mode: "0755" }

  - name: 渲染配置
    template: { src: ./nginx.conf.tmpl, dst: /etc/nginx/conf.d/app.conf }
    register: cfg

  - name: 重载 Nginx
    service: { name: nginx, state: reloaded }
    when: cfg.changed
    sudo: true

  - name: 等待端口就绪
    wait_for: { port: 8080, timeout: 15s }
```

运行部署：

```bash
fleet deploy ./setup.yaml --plan            # 静态预览计划（不连机器）
fleet deploy ./setup.yaml --check --diff    # 只读预演 + 展示 Diff
fleet deploy ./setup.yaml --serial 1        # 逐台灰度滚发
```

详细架构与安全边界见 [DESIGN.md](DESIGN.md)。
