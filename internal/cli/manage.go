package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/i18n"
	"github.com/fanhuadesenlinnn/fleet/internal/runner"
	"github.com/fanhuadesenlinnn/fleet/internal/safefile"
	"github.com/fanhuadesenlinnn/fleet/internal/target"
	"github.com/fanhuadesenlinnn/fleet/internal/transport"
	"github.com/fanhuadesenlinnn/fleet/internal/trust"
	"github.com/fanhuadesenlinnn/fleet/internal/ui"
	"github.com/fanhuadesenlinnn/fleet/internal/vault"
	"github.com/spf13/cobra"
)

func newHostCmd(app *App) *cobra.Command {
	hostCmd := &cobra.Command{
		Use:   "host",
		Short: i18n.T("cmd.host.short"),
		Example: `  fleet host list
  fleet host add web01 root@10.0.0.11 --tags prod,web
  fleet host passwd web01
  fleet host ping @prod
  fleet host rm web01`,
	}

	// host list
	hostCmd.AddCommand(&cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "列出所有主机",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			ui.PrintHostsTable(os.Stdout, &app.Store.Cfg)
			return nil
		},
	})

	// host add
	var (
		addTags       string
		addPort       int
		addKey        string
		addManagedKey string
		addJump       string
		addNote       string
		addAskPass    bool
	)
	addCmd := &cobra.Command{
		Use:   "add <别名> <[user@]host[:port]>",
		Short: "添加一台主机到配置文件",
		Example: `  fleet host add web01 root@10.0.0.11 --tags prod,web
  fleet host add db01 10.0.0.21:2222 --tags prod,db --ask-password`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			name := args[0]
			user, host, port, err := parseHostSpec(args[1])
			if err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}
			if addPort > 0 {
				port = addPort
			}
			var tags []string
			for _, t := range strings.Split(addTags, ",") {
				if tt := strings.TrimSpace(t); tt != "" {
					tags = append(tags, tt)
				}
			}

			hc := config.HostConfig{
				Name:       name,
				Host:       host,
				User:       user,
				Port:       port,
				Tags:       tags,
				Key:        addKey,
				ManagedKey: addManagedKey,
				Jump:       addJump,
				Note:       addNote,
			}

			if addAskPass {
				pw, err := ui.PromptSecret(fmt.Sprintf("请输入主机 %s 的 SSH 密码: ", name))
				if err != nil {
					return err
				}
				var meta vault.Meta
				if app.Store.Cfg.Vault != nil {
					meta = *app.Store.Cfg.Vault
				}
				vKey, _, err := app.Session.EnsureKey(&meta)
				if err != nil {
					return &ExitError{Code: runner.ExitAuthBlocked, Err: err}
				}
				enc, err := vault.Encrypt(vKey, pw)
				if err != nil {
					return err
				}
				hc.PasswordEnc = enc
				if app.Store.Cfg.Vault == nil {
					mCopy := meta
					app.Store.Cfg.Vault = &mCopy
				}
			}

			if err := app.Store.AddHost(hc); err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}
			if addAskPass && app.Store.Cfg.Vault != nil {
				// Ensure vault metadata is written if newly initialized
				_ = app.Store.SetHostPasswordEnc(name, hc.PasswordEnc, *app.Store.Cfg.Vault)
			}
			fmt.Fprintf(os.Stdout, "%s "+i18n.T("msg.host.added")+"\n", ui.Green(ui.Symbols().OK), ui.Bold(name), host)
			return nil
		},
	}
	addCmd.Flags().StringVar(&addTags, "tags", "", "逗号分隔标签（如 prod,web）")
	addCmd.Flags().IntVar(&addPort, "port", 0, "SSH 端口（默认继承 defaults.port）")
	addCmd.Flags().StringVar(&addKey, "key", "", "本机私钥文件路径")
	addCmd.Flags().StringVar(&addManagedKey, "managed-key", "", "配置内托管密钥名")
	addCmd.Flags().StringVar(&addJump, "jump", "", "跳板机别名")
	addCmd.Flags().StringVar(&addNote, "note", "", "备注")
	addCmd.Flags().BoolVar(&addAskPass, "ask-password", false, "交互输入密码并加密保存为 password_enc")
	hostCmd.AddCommand(addCmd)

	// host rm
	hostCmd.AddCommand(&cobra.Command{
		Use:     "rm <别名>",
		Aliases: []string{"delete", "del"},
		Short:   "从配置中删除一台主机",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			if err := app.Store.RemoveHost(args[0]); err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}
			fmt.Fprintf(os.Stdout, "%s "+i18n.T("msg.host.removed")+"\n", ui.Green(ui.Symbols().OK), ui.Bold(args[0]))
			return nil
		},
	})

	// host passwd
	hostCmd.AddCommand(&cobra.Command{
		Use:   "passwd <目标>",
		Short: "为单台或多台主机加密设置 password_enc",
		Example: `  fleet host passwd web01
  fleet host passwd @prod`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			hosts, err := target.Resolve(&app.Store.Cfg, args[0], "", false)
			if err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}
			pw, err := ui.PromptSecret(fmt.Sprintf("请输入 %d 台主机的 SSH 密码: ", len(hosts)))
			if err != nil {
				return err
			}
			var meta vault.Meta
			if app.Store.Cfg.Vault != nil {
				meta = *app.Store.Cfg.Vault
			}
			vKey, _, err := app.Session.EnsureKey(&meta)
			if err != nil {
				return &ExitError{Code: runner.ExitAuthBlocked, Err: err}
			}
			for _, h := range hosts {
				enc, err := vault.Encrypt(vKey, pw)
				if err != nil {
					return err
				}
				if err := app.Store.SetHostPasswordEnc(h.Name, enc, meta); err != nil {
					return err
				}
			}
			fmt.Fprintf(os.Stdout, "%s "+i18n.T("msg.host.passwd_saved")+"\n", ui.Green(ui.Symbols().OK), len(hosts))
			return nil
		},
	})

	// host ping
	hostCmd.AddCommand(&cobra.Command{
		Use:   "ping <目标>",
		Short: "测试主机 SSH 连通性与认证是否正常",
		Example: `  fleet host ping web01
  fleet host ping @all`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			expr := "@all"
			if len(args) == 1 {
				expr = args[0]
			}
			hosts, err := target.Resolve(&app.Store.Cfg, expr, "", true)
			if err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}
			if err := app.preUnlockIfNeeded(hosts); err != nil {
				return err
			}
			results := runner.Run(cmd.Context(), hosts, runner.Options{
				Parallel: app.Store.Cfg.EffectiveConcurrency(),
			}, func(ctx context.Context, h config.ResolvedHost) runner.HostResult {
				start := time.Now()
				client, err := transport.Dial(ctx, h, app.dialOptions())
				if err != nil {
					return runner.HostResult{Status: runner.StatusUnreachable, Err: err, Duration: time.Since(start)}
				}
				_ = client.Close()
				return runner.HostResult{Status: runner.StatusOK, Summary: "SSH 连通正常", Duration: time.Since(start)}
			})
			ui.PrintBatchResults(os.Stdout, results, false)
			if code := runner.ComputeExitCode(cmd.Context(), results); code != runner.ExitOK {
				return &ExitError{Code: code}
			}
			return nil
		},
	})

	return hostCmd
}

func newKeyCmd(app *App) *cobra.Command {
	keyCmd := &cobra.Command{
		Use:   "key",
		Short: "管理配置内嵌的加密 SSH 托管密钥",
		Example: `  fleet key list
  fleet key gen default
  fleet key import prod ~/.ssh/prod_ed25519
  fleet key rm old`,
	}

	keyCmd.AddCommand(&cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "列出所有托管密钥",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			if len(app.Store.Cfg.Keys) == 0 {
				fmt.Fprintln(os.Stdout, ui.Dim(i18n.T("msg.key.none")))
				return nil
			}
			names := make([]string, 0, len(app.Store.Cfg.Keys))
			for k := range app.Store.Cfg.Keys {
				names = append(names, k)
			}
			sort.Strings(names)
			rows := make([][]string, 0, len(names))
			for _, name := range names {
				mk := app.Store.Cfg.Keys[name]
				role := ""
				if app.Store.Cfg.Defaults.ManagedKey == name {
					role = ui.Green(i18n.T("msg.key.default_tag"))
				}
				pub := mk.PublicKey
				if len(pub) > 56 {
					pub = pub[:56] + "..."
				}
				rows = append(rows, []string{ui.Bold(name), role, ui.Dim(pub)})
			}
			ui.PrintTable(os.Stdout, []string{"Key", "Default", "Public Key"}, rows, nil)
			return nil
		},
	})

	keyCmd.AddCommand(&cobra.Command{
		Use:   "gen [密钥名]",
		Short: "生成新的 Ed25519 托管密钥并加密嵌入配置",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			name := "default"
			if len(args) == 1 {
				name = args[0]
			}
			if _, exists := app.Store.Cfg.Keys[name]; exists {
				return &ExitError{Code: runner.ExitConfigError, Err: fmt.Errorf("托管密钥 %q 已存在", name)}
			}
			_, _, err := trust.EnsureManagedKey(app.Store, app.Session, name)
			if err != nil {
				return &ExitError{Code: runner.ExitAuthBlocked, Err: err}
			}
			fmt.Fprintf(os.Stdout, "%s "+i18n.T("msg.key.generated")+"\n", ui.Green(ui.Symbols().OK), ui.Bold(name), app.Store.Path)
			return nil
		},
	})

	keyCmd.AddCommand(&cobra.Command{
		Use:   "import <密钥名> <本机私钥路径>",
		Short: "将本机私钥加密导入配置，随单文件迁移",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			name, privPath := args[0], args[1]
			var meta vault.Meta
			if app.Store.Cfg.Vault != nil {
				meta = *app.Store.Cfg.Vault
			}
			vKey, _, err := app.Session.EnsureKey(&meta)
			if err != nil {
				return &ExitError{Code: runner.ExitAuthBlocked, Err: err}
			}
			mk, err := trust.ImportLocalKey(name, privPath, vKey)
			if err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}
			if err := app.Store.UpsertManagedKey(name, mk, meta, true); err != nil {
				return err
			}
			fmt.Fprintf(os.Stdout, "%s "+i18n.T("msg.key.imported")+"\n", ui.Green(ui.Symbols().OK), privPath, ui.Bold(name))
			return nil
		},
	})

	keyCmd.AddCommand(&cobra.Command{
		Use:     "rm <密钥名>",
		Aliases: []string{"delete"},
		Short:   "删除未被主机引用的托管密钥",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			if err := app.Store.RemoveManagedKey(args[0]); err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}
			fmt.Fprintf(os.Stdout, "%s "+i18n.T("msg.key.removed")+"\n", ui.Green(ui.Symbols().OK), ui.Bold(args[0]))
			return nil
		},
	})

	return keyCmd
}

func newInitCmd(app *App) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "在 ~/.config/fleet/config.yaml 生成默认配置文件",
		Example: `  fleet init
  fleet init -c ./project.yaml    # 在当前目录生成临时项目配置
  fleet init --force              # 覆盖已有配置`,
		RunE: func(cmd *cobra.Command, args []string) error {
			path, _, err := app.resolveConfigPath()
			if err != nil {
				return err
			}
			if !force {
				if _, err := os.Stat(path); err == nil {
					return &ExitError{Code: runner.ExitConfigError, Err: fmt.Errorf("配置文件 %s 已存在（如需覆盖请加 --force）", path)}
				}
			}
			if err := safefile.WriteAtomic(path, []byte(config.DefaultTemplate()), 0o600); err != nil {
				return err
			}
			fmt.Fprintf(os.Stdout, "%s "+i18n.T("msg.init.created")+"\n", ui.Green(ui.Symbols().OK), ui.Cyan(path))
			fmt.Fprintf(os.Stdout, "  "+i18n.T("msg.init.next")+"\n", ui.Cyan("fleet host add web01 root@10.0.0.11"))
			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "强制覆盖已有配置文件")
	return cmd
}

func newDoctorCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "检查配置文件、权限与本机运行环境",
		RunE: func(cmd *cobra.Command, args []string) error {
			path, _, err := app.resolveConfigPath()
			if err != nil {
				return err
			}
			sym := ui.Symbols()
			fmt.Fprintf(os.Stdout, "%s %s\n", ui.Bold(i18n.T("msg.doctor.cfg")), path)
			fi, err := os.Stat(path)
			if err != nil {
				fmt.Fprintf(os.Stdout, "  %s %s\n", ui.Yellow(sym.Warn), i18n.T("msg.doctor.missing"))
			} else {
				perm := fi.Mode().Perm()
				if perm&0o077 != 0 {
					fmt.Fprintf(os.Stdout, "  %s "+i18n.T("msg.doctor.perm_warn")+"\n", ui.Yellow(sym.Warn), perm, path)
				} else {
					fmt.Fprintf(os.Stdout, "  %s "+i18n.T("msg.doctor.perm_ok")+"\n", ui.Green(sym.OK), perm)
				}
				if store, lerr := config.Load(path, false); lerr != nil {
					fmt.Fprintf(os.Stdout, "  %s %v\n", ui.Red(sym.Err), lerr)
				} else {
					fmt.Fprintf(os.Stdout, "  %s "+i18n.T("msg.doctor.valid")+"\n", ui.Green(sym.OK), len(store.Cfg.Hosts), len(store.Cfg.Keys))
					if store.Cfg.HasPlaintextPasswords() {
						fmt.Fprintf(os.Stdout, "  %s %s\n", ui.Yellow(sym.Warn), i18n.T("msg.doctor.plain_warn"))
					}
				}
			}

			if p, err := exec.LookPath("rsync"); err == nil {
				fmt.Fprintf(os.Stdout, "%s "+i18n.T("msg.doctor.rsync_ok")+"\n", ui.Green(sym.OK), p)
			} else {
				fmt.Fprintf(os.Stdout, "%s %s\n", ui.Dim("-"), i18n.T("msg.doctor.rsync_no"))
			}
			return nil
		},
	}
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: i18n.T("cmd.version.short"),
		Run: func(cmd *cobra.Command, args []string) {
			if Commit != "" && BuildDate != "" {
				fmt.Fprintf(os.Stdout, "fleet %s (%s, %s)\n", Version, Commit, BuildDate)
				return
			}
			fmt.Fprintf(os.Stdout, "fleet %s\n", Version)
		},
	}
}

func parseHostSpec(spec string) (user, host string, port int, err error) {
	rest := strings.TrimSpace(spec)
	if u, after, ok := strings.Cut(rest, "@"); ok {
		user = strings.TrimSpace(u)
		rest = after
	}
	if h, pStr, ok := strings.Cut(rest, ":"); ok {
		host = strings.TrimSpace(h)
		p, perr := strconv.Atoi(strings.TrimSpace(pStr))
		if perr != nil || p <= 0 || p > 65535 {
			return "", "", 0, fmt.Errorf("无效端口 %q", pStr)
		}
		port = p
	} else {
		host = strings.TrimSpace(rest)
	}
	if host == "" {
		return "", "", 0, fmt.Errorf("无效主机地址 %q（示例: root@10.0.0.11 或 10.0.0.11:2222）", spec)
	}
	return user, host, port, nil
}
