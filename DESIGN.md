# fleet 设计文档

`fleet` 是一个单二进制、本地优先的 SSH 主机管理与轻量部署工具。
它融合了轻量批量初始化工具的**低摩擦便携体验**与专业运维工具的**安全工程底座**：日常是顺手的 SSH 指挥台，干活时是锋利的批量执行与多步骤部署器。

---

## 1. 核心设计原则

1. **一文件走天下**：默认主配置位于 `~/.config/fleet/config.yaml`（遵循 XDG，可用 `-c` 或 `FLEET_CONFIG` 覆盖）。换电脑只需拷走这一个文件（含内嵌加密的密码与托管密钥），即可还原全部环境。
2. **心智极简**：最小可用配置仅需 4 行；全软件收敛为 5 个核心动词 + 1 套统一目标规则（主机名 / `@标签` / `@all`）。
3. **手写友好且无损**：支持直接编辑 YAML 批量增删改主机；软件写回配置时使用 `yaml.v3` AST（`yaml.Node`），完整保留用户注释与排版。
4. **默认安全，初始化不添堵**：明文密码启动自动就地加密；默认安全校验与原子写入，同时对内网新机提供显式 `--tofu` / `--insecure` 与一键免密。
5. **CLI 与内置控制台 100% 同构**：控制台不是第二套语法，并通过 `use @tag` 上下文锁定与 Tab 补全消除重复输入。
6. **帮助与报错极其友好**：所有 `--help` 按场景分组并附可直接复制的示例；报错说人话并给出修复建议。

---

## 2. 配置文件与安全模型

### 2.1 路径约定
- 默认主配置：`$XDG_CONFIG_HOME/fleet/config.yaml`（未设置时为 `~/.config/fleet/config.yaml`）。
- 临时/项目配置：`fleet -c ./hosts.yaml ...`（独立运行，不污染主配置，无需初始化全局目录）。
- 默认日志目录：`~/.config/fleet/logs/`（`-c` 模式下可通过 `--log-file` 指定，权限 `0700`/`0600`）。

### 2.2 最小配置示例
```yaml
hosts:
  - host: 10.0.0.11
    password: "123"
```
未填字段自动使用内置默认值：`user: root`、`port: 22`、`name: <host>`、`concurrency: 5`、`timeout: 30s`、`host_key_policy: strict`。

### 2.3 完整配置结构
```yaml
version: 1

# 首次存在加密字段时自动生成；纯本机密钥/环境变量场景不出现
vault:
  kdf: argon2id
  salt: "..."
  check: "v1:AESGCM:..."

defaults:
  user: root
  port: 22
  managed_key: default          # 引用 keys 中的托管密钥
  # key: ~/.ssh/id_ed25519      # 或使用本机私钥路径（与 managed_key 互斥）
  password_env: SSHPASS         # 临时环境变量密码兜底
  concurrency: 5
  timeout: 30s
  host_key_policy: strict       # strict | tofu | insecure

# 软件托管密钥（私钥加密内嵌，随单文件迁移）
keys:
  default:
    comment: "fleet-managed:default"
    public_key: "ssh-ed25519 AAAA..."
    private_key_enc: "v1:AESGCM:..."

# 主机清单（无需手写内部 ID）
hosts:
  - name: web01
    host: 10.0.0.11
    tags: [prod, web]

  - name: web02
    host: 10.0.0.12
    tags: [prod, web]
    key: ~/.ssh/legacy_rsa      # 单机覆盖为本机私钥

  - name: db01
    host: 10.0.0.21
    port: 2222
    tags: [prod, db]
    jump: web01                 # 单级跳板机，引用主机名
    password_enc: "v1:AESGCM:..." # 原手写 password 字段，启动后自动替换
```

### 2.4 明文密码自动加密规则
- 用户在 `defaults` 或任意 `hosts` 条目中写入明文 `password: "..."`。
- 软件加载本地可写配置时，检测到明文 `password`，按需解锁/初始化主密码（支持交互输入或 `FLEET_VAULT_PASSWORD`），使用 Argon2id + AES-256-GCM 加密后，通过 AST 原地将键名替换为 `password_enc: "v1:AESGCM:..."` 并原子写回（临时文件 + `0600` + rename），终端给出明确提示。
- 同一节点同时出现 `password` 与 `password_enc` 时直接报错，防止静默误覆盖。
- 仅使用本机私钥或 `password_env`、且配置中无明文密码时，**不触发主密码解锁**。

### 2.5 密钥关联与认证优先级
- `key`（本机文件路径）与 `managed_key`（`keys` 区块中的名字）分离命名，同层级互斥。
- 关联优先级：`host` 显式配置 > `defaults` 继承。
- 连接认证尝试顺序：
  1. 显式密钥（`managed_key` 或 `key`）
  2. 密码（`password_enc` 或 `password_env`）
  3. 若未显式配置密钥与密码，尝试本机 `ssh-agent`
- 删除被主机引用的托管密钥时拦截并列出受影响主机。

---

## 3. 命令体系与目标规则

### 3.1 统一目标规则
- `web01`：单台主机（按别名或 IP 匹配）
- `web01,web02`：多台主机
- `@prod`：指定标签组
- `@all`：全部主机
- 支持 `--exclude <target>` 排除特定主机或标签
- 使用 `-c <file>` 临时清单时，目标参数可省略（默认作用于清单内全部主机）

### 3.2 核心命令树（固定语序：`动作 + 目标 + 内容`）
- **日常高频**：
  - `fleet`：进入内置控制台
  - `fleet <host>` / `fleet ssh <host>`：交互式 SSH 直连
  - `fleet exec <target> [--] <cmd>`：单机/批量执行命令（单机默认流式，多机默认并发，`-s/--stream` 强制逐台实时流式）
  - `fleet push <target> <src> <dst>`：安全上传文件/目录（`--method auto|sftp|rsync`、`--overwrite`/`--backup`）
  - `fleet pull <target> <remote> <local>`：安全下载文件/目录（多机自动按主机名分子目录）
  - `fleet trust <target>`：批量下发免密公钥（默认用 `keys.default`，无则自动生成；`--key` 可指定托管密钥或本机公钥；`--remove` 精准撤回并仅解绑成功主机）
  - `fleet deploy <file> [target]`：多步骤部署（`--plan`、`--check`、`--diff`、`--serial`、`--stream`）
- **资产与诊断**：
  - `fleet host list|add|edit|rm|ping`：主机管理与连通性测试
  - `fleet key list|gen|import|rm`：托管密钥管理
  - `fleet init`：生成带友好注释的默认配置
  - `fleet doctor`：检查配置、权限、本地 rsync 与环境健康度

### 3.3 友好 `--help` 规范
- 根命令与子命令均采用**分组帮助模板**：核心命令 / 资产管理 / 全局参数分块呈现。
- 每个命令都附带 **3-5 条真实可复制的示例**（覆盖单机、标签、`-c` 临时配置、`-s` 流式模式）。
- 根命令 `--help` 底部固定展示一行“目标语法速查”和当前生效的配置文件路径。
- 拼写错误或参数错误时给出纠错提示和具体 `--help` 引导。

---

## 4. 内置控制台（`fleet>`）

- **进门即速览**：展示带序号的主机列表（序号 / 别名 / 地址 / 标签）与一行简短操作提示。
- **零学习成本**：
  - 输入序号或主机名回车 → 直接 SSH 登录，退出后回到控制台。
  - 输入 `use @prod` / `use web01` → 锁定上下文，提示符变为 `fleet [@prod · 6]>`，后续 `exec` / `push` / `deploy` 自动省略目标；`use` 清空上下文。
  - 其余命令与 CLI 100% 同构（去掉 `fleet` 前缀直接输入）。
- **交互体验**：全链路 Tab 补全（命令、主机名、`@标签`、本地路径）、上下键历史、`?` 一页速查卡、进程内按需解锁主密码（`lock` 可手动加锁）。

---

## 5. 执行、传输与多步骤 Deploy

### 5.1 执行与传输底座
- 原生 Go SSH/SFTP + 单级 `jump` 跳板机 + `rsync` 自动回退（保持相同安全语义）。
- 传输默认 SHA-256 校验、先写临时文件校验再原子 rename、默认防误覆盖、拒绝危险路径（`~`、根路径、`..`）与特殊文件。
- 统一调度器支持 `parallel`、`serial`、`fail-fast`、`max-fail`、`max-fail-percent`、`Ctrl+C` 优雅取消（未执行标为 `skipped`）与统一退出码（`0` 成功、`1` 失败、`2` 不可达、`3` 配置/参数错误、`4` 认证/Vault 阻断、`130` 中断）。

### 5.2 扁平化多步骤 Deploy
采用扁平的 `vars` + `steps` 结构，避免多层嵌套：
- 核心幂等模块：`copy`、`template`、`file`、`command`、`shell`、`service`、`wait_for`、`unarchive`、`fetch`、`sleep`。
- 流程控制：`{{ }}` 变量插值、`register` + `when` 条件表达式、`ignore_errors`、`sudo` 提权、`confirm` 批次确认门禁。
- 演练与灰度：`--plan`（不连远端）、`--check --diff`（只读预览彩色 diff）、`--serial N` 滚动发布。

---

## 6. 目录结构规划

```text
fleet/
├── cmd/fleet/main.go        # 程序入口
├── internal/
│   ├── config/              # 配置加载、AST 无损写回、defaults 继承、校验
│   ├── vault/               # Argon2id + AES-256-GCM 加解密、明文自动转换、主密码会话
│   ├── target/              # 统一目标解析器（host / @tag / @all / --exclude）
│   ├── transport/           # 原生 SSH/SFTP、ProxyJump、Host Trust、rsync auto、安全传输
│   ├── runner/              # 统一调度器（Batch 并发/分批 + Stream 实时流式）
│   ├── trust/               # 免密公钥生成、带标记下发与精准撤回
│   ├── deploy/              # 扁平化多步骤编排引擎与幂等模块
│   ├── console/             # 内置控制台（use 上下文、Tab 补全、历史、速查）
│   ├── ui/                  # 终端排版、进度、汇总表、彩色 Diff、友好 Help 模板
│   └── cli/                 # Cobra 命令树与正交命令实现
├── DESIGN.md
└── go.mod
```
