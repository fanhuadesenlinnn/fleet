package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/console"
	"github.com/fanhuadesenlinnn/fleet/internal/runner"
	"github.com/fanhuadesenlinnn/fleet/internal/transport"
	"github.com/fanhuadesenlinnn/fleet/internal/ui"
	"github.com/fanhuadesenlinnn/fleet/internal/vault"
	"github.com/spf13/cobra"
)

const Version = "v0.1.0"

// ExitError carries a specific process exit code without duplicating stderr output.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return ""
}

func (e *ExitError) Unwrap() error { return e.Err }

// App holds shared runtime state across a CLI invocation or interactive console session.
type App struct {
	ConfigPath string
	Yes        bool
	Stream     bool
	Verbose    bool
	TOFU       bool
	Insecure   bool

	Store   *config.Store
	Session *vault.Session
}

// NewApp constructs a fresh App with interactive vault prompt support.
func NewApp() *App {
	return &App{
		Session: vault.NewSession(ui.PromptVaultPassword),
	}
}

// NewRootCmd builds the root Cobra command tree with friendly grouped help.
func NewRootCmd(app *App) *cobra.Command {
	root := &cobra.Command{
		Use:           "fleet",
		Short:         "极简 SSH 主机管理与轻量部署指挥台",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Direct connect shortcut: `fleet web01`
			if len(args) == 1 {
				if err := app.ensureLoaded(); err != nil {
					return err
				}
				if _, ok := app.Store.Cfg.FindHost(args[0]); ok {
					return app.runSSH(cmd.Context(), args[0])
				}
				return fmt.Errorf("未知命令或主机 %q\n提示: 运行 fleet --help 查看命令，或 fleet host list 查看可用主机", args[0])
			}
			if len(args) > 1 {
				return fmt.Errorf("未知命令 %q（运行 fleet --help 查看用法）", args[0])
			}

			// No arguments -> enter interactive console
			if err := app.ensureLoaded(); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					fmt.Fprintf(os.Stdout, "%s 尚未初始化配置文件。\n  运行 %s 生成默认配置，或用 %s 指定临时清单。\n",
						ui.Yellow("欢迎使用 fleet!"),
						ui.Cyan("fleet init"),
						ui.Cyan("fleet -c ./hosts.yaml"),
					)
					return nil
				}
				return err
			}
			c := &console.Console{
				Store:   app.Store,
				Session: app.Session,
				Dispatch: func(subArgs []string) error {
					sub := NewRootCmd(app)
					sub.SetArgs(subArgs)
					return sub.ExecuteContext(cmd.Context())
				},
			}
			return c.Run()
		},
	}

	root.PersistentFlags().StringVarP(&app.ConfigPath, "config", "c", "", "指定配置文件路径（临时项目清单，不污染主配置）")
	root.PersistentFlags().BoolVarP(&app.Yes, "yes", "y", false, "跳过批量操作确认")
	root.PersistentFlags().BoolVarP(&app.Stream, "stream", "s", false, "逐台实时流式输出（适合安装/初始化脚本）")
	root.PersistentFlags().BoolVarP(&app.Verbose, "verbose", "v", false, "输出详细调试信息")
	root.PersistentFlags().BoolVar(&app.TOFU, "tofu", false, "首次连接自动信任并记录主机指纹")
	root.PersistentFlags().BoolVar(&app.Insecure, "insecure", false, "临时跳过主机指纹校验（仅建议内网初始化使用）")

	root.AddCommand(
		newSSHCmd(app),
		newExecCmd(app),
		newPushCmd(app),
		newPullCmd(app),
		newTrustCmd(app),
		newDeployCmd(app),
		newHostCmd(app),
		newKeyCmd(app),
		newInitCmd(app),
		newDoctorCmd(app),
		newVersionCmd(),
	)

	root.PersistentFlags().BoolP("help", "h", false, "查看帮助信息")

	// Custom friendly grouped help for root command.
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if cmd == root {
			printRootHelp(cmd, app)
			return
		}
		printSubcommandHelp(cmd)
	})

	return root
}

func printRootHelp(cmd *cobra.Command, app *App) {
	cfgPath := app.ConfigPath
	if cfgPath == "" {
		if p, err := config.DefaultConfigPath(); err == nil {
			cfgPath = p
		} else {
			cfgPath = "~/.config/fleet/config.yaml"
		}
	}

	fmt.Fprintf(cmd.OutOrStdout(), `%s — 极简 SSH 主机管理与轻量部署指挥台

%s
  fleet                         进入内置交互控制台
  fleet <host>                  直接 SSH 登录主机
  fleet <命令> <目标> [参数]     执行批量运维或部署任务

%s
  ssh     <host>                交互式 SSH 登录
  exec    <目标> <命令>          单机/批量执行命令（多机加 -s 实时看输出）
  push    <目标> <本地> <远端>   安全上传文件或目录（支持 sftp / rsync / auto）
  pull    <目标> <远端> <本地>   安全下载文件或目录
  trust   <目标>                批量配置免密登录（加 --remove 精准撤回）
  deploy  <文件> [目标]          执行多步骤部署（支持 --plan / --check --diff）

%s
  host    主机增删改查、改密与连通性测试（也可直接编辑 config.yaml）
  key     管理配置内嵌的加密 SSH 密钥（换电脑单文件带走）
  init    生成默认配置文件
  doctor  检查配置与本机运行环境
  version 查看版本信息

%s
  fleet web01                                 # 直接登录 web01
  fleet exec @prod "uptime"                   # 并发巡检 prod 分组
  fleet exec @prod -s "bash /tmp/install.sh"  # 逐台实时看安装脚本输出
  fleet push @prod ./app /opt/app --backup    # 批量上传并自动备份旧文件
  fleet trust @new                            # 给新机器一键打通免密
  fleet -c ./hosts.yaml deploy ./setup.yaml   # 用临时项目配置直接部署

%s
  <主机名>        操作单台主机（如 web01；多台用逗号隔开: web01,web02）
  @<标签名>       按配置里 tags 写的分组名批量操作（如 @prod；@all 表示全部主机）
  当前配置文件: %s（可用 -c <文件> 临时切换）

%s
%s`,
		ui.Bold(ui.Cyan("fleet")),
		ui.Bold("用法:"),
		ui.Bold("核心命令:"),
		ui.Bold("资产管理:"),
		ui.Bold("常用示例:"),
		ui.Bold("目标规则:"),
		ui.Cyan(cfgPath),
		ui.Bold("全局选项:"),
		cmd.PersistentFlags().FlagUsages(),
	)
}

func printSubcommandHelp(cmd *cobra.Command) {
	w := cmd.OutOrStdout()
	useLine := strings.TrimSuffix(cmd.UseLine(), " [flags]")
	fmt.Fprintf(w, "%s — %s\n\n", ui.Bold(ui.Cyan(cmd.CommandPath())), cmd.Short)
	fmt.Fprintf(w, "%s\n  %s\n", ui.Bold("用法:"), useLine)
	if cmd.Long != "" {
		fmt.Fprintf(w, "\n%s\n", cmd.Long)
	}
	if cmd.HasAvailableSubCommands() {
		fmt.Fprintf(w, "\n%s\n", ui.Bold("子命令:"))
		for _, sub := range cmd.Commands() {
			if sub.IsAvailableCommand() {
				fmt.Fprintf(w, "  %-12s  %s\n", sub.Name(), sub.Short)
			}
		}
	}
	if cmd.Example != "" {
		fmt.Fprintf(w, "\n%s\n%s\n", ui.Bold("示例:"), cmd.Example)
	}
	if flags := cmd.LocalFlags().FlagUsages(); strings.TrimSpace(flags) != "" {
		fmt.Fprintf(w, "\n%s\n%s", ui.Bold("选项:"), flags)
	}
	if gflags := cmd.InheritedFlags().FlagUsages(); strings.TrimSpace(gflags) != "" {
		fmt.Fprintf(w, "\n%s\n%s", ui.Bold("全局选项:"), gflags)
	}
}

func (a *App) resolveConfigPath() (string, bool, error) {
	if strings.TrimSpace(a.ConfigPath) != "" {
		return config.ExpandPath(a.ConfigPath), true, nil
	}
	p, err := config.DefaultConfigPath()
	if err != nil {
		return "", false, err
	}
	return p, false, nil
}

// ensureLoaded loads config.yaml (if not already loaded) and automatically encrypts
// any plaintext `password` fields into `password_enc` in-place.
func (a *App) ensureLoaded() error {
	path, ephemeral, err := a.resolveConfigPath()
	if err != nil {
		return &ExitError{Code: runner.ExitConfigError, Err: err}
	}
	if a.Store != nil && a.Store.Path == path {
		return nil
	}
	store, err := config.Load(path, ephemeral)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return err
		}
		return &ExitError{Code: runner.ExitConfigError, Err: err}
	}
	if store.Cfg.HasPlaintextPasswords() {
		n, err := store.AutoEncryptPlaintext(a.Session)
		if err != nil {
			return &ExitError{Code: runner.ExitAuthBlocked, Err: fmt.Errorf("自动加密明文密码失败: %w", err)}
		}
		if n > 0 {
			fmt.Fprintf(os.Stderr, "%s 已自动将 %d 处明文 password 加密为 password_enc 并写回 %s\n",
				ui.Green("[vault]"), n, store.Path)
		}
	}
	a.Store = store
	return nil
}

func (a *App) dialOptions() transport.DialOptions {
	policy := ""
	if a.Insecure {
		policy = config.PolicyInsecure
	} else if a.TOFU {
		policy = config.PolicyTOFU
	}
	return transport.DialOptions{
		Store:          a.Store,
		VaultSession:   a.Session,
		PolicyOverride: policy,
		TrustPrompter:  ui.PromptTrustHost,
	}
}

// preUnlockIfNeeded unlocks the vault once before spawning concurrent batch goroutines.
func (a *App) preUnlockIfNeeded(hosts []config.ResolvedHost) error {
	if a.Store == nil || a.Store.Cfg.Vault == nil {
		return nil
	}
	needsVault := false
	for _, h := range hosts {
		if h.ManagedKey != "" || h.PasswordEnc != "" {
			needsVault = true
			break
		}
	}
	if !needsVault {
		return nil
	}
	if _, _, err := a.Session.EnsureKey(a.Store.Cfg.Vault); err != nil {
		return &ExitError{Code: runner.ExitAuthBlocked, Err: err}
	}
	return nil
}

func (a *App) runSSH(ctx context.Context, hostName string) error {
	hCfg, ok := a.Store.Cfg.FindHost(hostName)
	if !ok {
		return &ExitError{Code: runner.ExitConfigError, Err: fmt.Errorf("未找到主机 %q（运行 fleet host list 查看）", hostName)}
	}
	resolved := a.Store.Cfg.ResolveHost(hCfg)
	if err := a.preUnlockIfNeeded([]config.ResolvedHost{resolved}); err != nil {
		return err
	}
	client, err := transport.Dial(ctx, resolved, a.dialOptions())
	if err != nil {
		return &ExitError{Code: runner.ExitUnreachable, Err: err}
	}
	defer client.Close()
	return client.InteractiveShell()
}
