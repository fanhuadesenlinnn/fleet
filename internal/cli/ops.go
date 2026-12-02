package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/deploy"
	"github.com/fanhuadesenlinnn/fleet/internal/i18n"
	"github.com/fanhuadesenlinnn/fleet/internal/runner"
	"github.com/fanhuadesenlinnn/fleet/internal/target"
	"github.com/fanhuadesenlinnn/fleet/internal/transport"
	"github.com/fanhuadesenlinnn/fleet/internal/trust"
	"github.com/fanhuadesenlinnn/fleet/internal/ui"
	"github.com/spf13/cobra"
)

func newSSHCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "ssh <host>",
		Short: i18n.T("cmd.ssh.short"),
		Example: `  fleet ssh web01
  fleet web01                   # 简写，直接登录
  fleet ssh db01 --tofu         # 首次连接自动记录主机指纹`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			return app.runSSH(cmd.Context(), args[0])
		},
	}
}

func newExecCmd(app *App) *cobra.Command {
	var (
		parallel       int
		serial         int
		failFast       bool
		maxFail        int
		maxFailPercent int
		exclude        string
	)
	cmd := &cobra.Command{
		Use:   "exec <target> [--] <cmd>",
		Short: i18n.T("cmd.exec.short"),
		Example: `  fleet exec web01 "uptime"
  fleet exec @prod "df -h"
  fleet exec @prod -s "bash /tmp/install.sh"     # 逐台实时流式输出
  fleet exec @all --exclude db01 -- "uname -a"   # 复杂命令用 -- 分隔
  fleet -c ./hosts.yaml exec "hostname"          # 临时清单模式可省略目标`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			var targetExpr, remoteCmd string
			if app.Store.Ephemeral && len(args) == 1 {
				targetExpr = ""
				remoteCmd = args[0]
			} else {
				if len(args) < 2 {
					return &ExitError{Code: runner.ExitConfigError, Err: fmt.Errorf("请提供要执行的远程命令，例如: fleet exec %s \"uptime\"", args[0])}
				}
				targetExpr = args[0]
				remoteCmd = strings.Join(args[1:], " ")
			}

			hosts, err := target.Resolve(&app.Store.Cfg, targetExpr, exclude, app.Store.Ephemeral)
			if err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}
			ok, err := ui.ConfirmBatch(fmt.Sprintf("exec %q", remoteCmd), hosts, app.Yes)
			if err != nil || !ok {
				return nil
			}
			if err := app.preUnlockIfNeeded(hosts); err != nil {
				return err
			}

			// Single host defaults to live streaming unless user explicitly wants otherwise.
			stream := app.Stream || len(hosts) == 1
			if parallel <= 0 {
				parallel = app.Store.Cfg.EffectiveConcurrency()
			}

			results := runner.Run(cmd.Context(), hosts, runner.Options{
				Parallel:       parallel,
				Serial:         serial,
				Stream:         stream,
				FailFast:       failFast,
				MaxFail:        maxFail,
				MaxFailPercent: maxFailPercent,
				OnStart: func(h config.ResolvedHost, i, total int) {
					if stream && total > 1 {
						fmt.Fprintf(os.Stdout, "\n%s [%d/%d] %s\n", ui.Cyan("==>"), i+1, total, ui.Bold(h.Name))
					}
				},
			}, func(ctx context.Context, h config.ResolvedHost) runner.HostResult {
				start := time.Now()
				client, err := transport.Dial(ctx, h, app.dialOptions())
				if err != nil {
					return runner.HostResult{Status: runner.StatusUnreachable, Err: err, Duration: time.Since(start)}
				}
				defer client.Close()

				var res *transport.ExecResult
				if stream {
					res, err = client.ExecStream(ctx, remoteCmd, os.Stdout, os.Stderr)
				} else {
					res, err = client.Exec(ctx, remoteCmd)
				}
				if err != nil {
					code := 1
					var out, errOut string
					if res != nil {
						code, out, errOut = res.ExitCode, res.Stdout, res.Stderr
					}
					return runner.HostResult{
						Status:   runner.StatusFailed,
						ExitCode: code,
						Stdout:   out,
						Stderr:   errOut,
						Err:      err,
						Duration: time.Since(start),
					}
				}
				return runner.HostResult{
					Status:   runner.StatusOK,
					ExitCode: res.ExitCode,
					Stdout:   res.Stdout,
					Stderr:   res.Stderr,
					Duration: time.Since(start),
				}
			})

			ui.PrintBatchResults(os.Stdout, results, stream)
			if code := runner.ComputeExitCode(cmd.Context(), results); code != runner.ExitOK {
				return &ExitError{Code: code}
			}
			return nil
		},
	}

	cmd.Flags().IntVarP(&parallel, "parallel", "p", 0, "并发数（默认读取配置 defaults.concurrency）")
	cmd.Flags().IntVar(&serial, "serial", 0, "滚动批次大小（每次只跑 N 台）")
	cmd.Flags().BoolVar(&failFast, "fail-fast", false, "任意一台失败立即停止后续主机")
	cmd.Flags().IntVar(&maxFail, "max-fail", 0, "最大允许失败主机数")
	cmd.Flags().IntVar(&maxFailPercent, "max-fail-percent", 0, "最大允许失败百分比 (1-100)")
	cmd.Flags().StringVar(&exclude, "exclude", "", "排除指定主机或标签（如 db01,@legacy）")
	return cmd
}

func newPushCmd(app *App) *cobra.Command {
	var (
		method    string
		overwrite bool
		backup    bool
		parallel  int
		exclude   string
	)
	cmd := &cobra.Command{
		Use:   "push <target> <src> <dst>",
		Short: i18n.T("cmd.push.short"),
		Example: `  fleet push web01 ./app.tar.gz /opt/app.tar.gz
  fleet push @prod ./dist /opt/app --backup
  fleet push @prod ./dist /opt/app --method auto --overwrite -y
  fleet -c ./hosts.yaml push ./pkg /opt/pkg --overwrite`,
		Args: cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			var targetExpr, src, dst string
			if len(args) == 2 && app.Store.Ephemeral {
				src, dst = args[0], args[1]
			} else if len(args) == 3 {
				targetExpr, src, dst = args[0], args[1], args[2]
			} else {
				return &ExitError{Code: runner.ExitConfigError, Err: fmt.Errorf("用法: fleet push <目标> <本地路径> <远端绝对路径>")}
			}

			hosts, err := target.Resolve(&app.Store.Cfg, targetExpr, exclude, app.Store.Ephemeral)
			if err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}
			ok, err := ui.ConfirmBatch(fmt.Sprintf("push %s -> %s", src, dst), hosts, app.Yes)
			if err != nil || !ok {
				return nil
			}
			if err := app.preUnlockIfNeeded(hosts); err != nil {
				return err
			}
			if parallel <= 0 {
				parallel = app.Store.Cfg.EffectiveConcurrency()
			}

			tOpts := transport.TransferOptions{
				Method:    transport.TransferMethod(method),
				Overwrite: overwrite,
				Backup:    backup,
			}

			results := runner.Run(cmd.Context(), hosts, runner.Options{
				Parallel: parallel,
				Stream:   app.Stream,
			}, func(ctx context.Context, h config.ResolvedHost) runner.HostResult {
				start := time.Now()
				client, err := transport.Dial(ctx, h, app.dialOptions())
				if err != nil {
					return runner.HostResult{Status: runner.StatusUnreachable, Err: err, Duration: time.Since(start)}
				}
				defer client.Close()

				res, err := client.Push(ctx, src, dst, tOpts)
				if err != nil {
					return runner.HostResult{Status: runner.StatusFailed, Err: err, Duration: time.Since(start)}
				}
				st := runner.StatusOK
				if res.Changed {
					st = runner.StatusChanged
				}
				return runner.HostResult{
					Status:   st,
					Summary:  fmt.Sprintf("[%s] %s", res.Method, res.Summary),
					Duration: time.Since(start),
				}
			})

			ui.PrintBatchResults(os.Stdout, results, false)
			if code := runner.ComputeExitCode(cmd.Context(), results); code != runner.ExitOK {
				return &ExitError{Code: code}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&method, "method", "auto", "传输方式: auto | sftp | rsync")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "目标内容不同时允许覆盖")
	cmd.Flags().BoolVar(&backup, "backup", false, "覆盖前自动在远端备份原文件")
	cmd.Flags().IntVarP(&parallel, "parallel", "p", 0, "并发数")
	cmd.Flags().StringVar(&exclude, "exclude", "", "排除指定主机或标签")
	return cmd
}

func newPullCmd(app *App) *cobra.Command {
	var (
		overwrite bool
		backup    bool
		parallel  int
		exclude   string
	)
	cmd := &cobra.Command{
		Use:   "pull <target> <remote> <local>",
		Short: i18n.T("cmd.pull.short"),
		Example: `  fleet pull web01 /etc/nginx/nginx.conf ./nginx.conf
  fleet pull @prod /etc/nginx ./backups --overwrite   # 多机自动按主机名分目录`,
		Args: cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			var targetExpr, remoteSrc, localDst string
			if len(args) == 2 && app.Store.Ephemeral {
				remoteSrc, localDst = args[0], args[1]
			} else if len(args) == 3 {
				targetExpr, remoteSrc, localDst = args[0], args[1], args[2]
			} else {
				return &ExitError{Code: runner.ExitConfigError, Err: fmt.Errorf("用法: fleet pull <目标> <远端路径> <本地路径>")}
			}

			hosts, err := target.Resolve(&app.Store.Cfg, targetExpr, exclude, app.Store.Ephemeral)
			if err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}
			if err := app.preUnlockIfNeeded(hosts); err != nil {
				return err
			}
			if parallel <= 0 {
				parallel = app.Store.Cfg.EffectiveConcurrency()
			}
			multi := len(hosts) > 1

			results := runner.Run(cmd.Context(), hosts, runner.Options{
				Parallel: parallel,
			}, func(ctx context.Context, h config.ResolvedHost) runner.HostResult {
				start := time.Now()
				client, err := transport.Dial(ctx, h, app.dialOptions())
				if err != nil {
					return runner.HostResult{Status: runner.StatusUnreachable, Err: err, Duration: time.Since(start)}
				}
				defer client.Close()

				dst := localDst
				if multi {
					dst = filepath.Join(localDst, h.Name, filepath.Base(remoteSrc))
				}
				res, err := client.Pull(ctx, remoteSrc, dst, transport.TransferOptions{
					Overwrite: overwrite,
					Backup:    backup,
				})
				if err != nil {
					return runner.HostResult{Status: runner.StatusFailed, Err: err, Duration: time.Since(start)}
				}
				st := runner.StatusOK
				if res.Changed {
					st = runner.StatusChanged
				}
				return runner.HostResult{
					Status:   st,
					Summary:  fmt.Sprintf("%s -> %s", res.Summary, dst),
					Duration: time.Since(start),
				}
			})

			ui.PrintBatchResults(os.Stdout, results, false)
			if code := runner.ComputeExitCode(cmd.Context(), results); code != runner.ExitOK {
				return &ExitError{Code: code}
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "本地文件不同时允许覆盖")
	cmd.Flags().BoolVar(&backup, "backup", false, "覆盖前备份本地原文件")
	cmd.Flags().IntVarP(&parallel, "parallel", "p", 0, "并发数")
	cmd.Flags().StringVar(&exclude, "exclude", "", "排除指定主机或标签")
	return cmd
}

func newTrustCmd(app *App) *cobra.Command {
	var (
		keyName string
		pubFile string
		remove  bool
		exclude string
	)
	cmd := &cobra.Command{
		Use:   "trust <target>",
		Short: i18n.T("cmd.trust.short"),
		Example: `  SSHPASS=xxx fleet trust @new --tofu           # 用默认托管密钥一键打通免密
  fleet trust @prod --key prod                  # 用指定托管密钥打通免密
  fleet trust @new --pub ~/.ssh/id_ed25519.pub  # 下发本机公钥
  fleet trust @new --remove                     # 精准撤回由 fleet 写入的免密公钥`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			targetExpr := ""
			if len(args) == 1 {
				targetExpr = args[0]
			}
			hosts, err := target.Resolve(&app.Store.Cfg, targetExpr, exclude, app.Store.Ephemeral)
			if err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}

			var pubLine, marker string
			usingManaged := false

			if pubFile != "" {
				raw, err := os.ReadFile(config.ExpandPath(pubFile))
				if err != nil {
					return &ExitError{Code: runner.ExitConfigError, Err: fmt.Errorf("读取公钥文件 %s 失败: %w", pubFile, err)}
				}
				pubLine = strings.TrimSpace(string(raw))
				marker = pubLine
			} else {
				usingManaged = true
				if keyName == "" {
					if app.Store.Cfg.Defaults.ManagedKey != "" {
						keyName = app.Store.Cfg.Defaults.ManagedKey
					} else {
						keyName = "default"
					}
				}
				if remove {
					marker = trust.MarkerPrefix + keyName
				} else {
					mk, created, err := trust.EnsureManagedKey(app.Store, app.Session, keyName)
					if err != nil {
						return &ExitError{Code: runner.ExitAuthBlocked, Err: err}
					}
					if created {
						fmt.Fprintf(os.Stderr, "%s 已自动生成托管密钥 %q 并加密存入 %s\n", ui.Green("[key]"), keyName, app.Store.Path)
					}
					pubLine = mk.PublicKey
				}
			}

			actLabel := "trust add"
			if remove {
				actLabel = "trust remove"
			}
			ok, err := ui.ConfirmBatch(actLabel, hosts, app.Yes)
			if err != nil || !ok {
				return nil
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
				defer client.Close()

				if remove {
					removed, err := trust.RemoveKeyFromRemote(ctx, client, marker)
					if err != nil {
						return runner.HostResult{Status: runner.StatusFailed, Err: err, Duration: time.Since(start)}
					}
					st := runner.StatusOK
					msg := "未找到对应标记公钥"
					if removed {
						st = runner.StatusChanged
						msg = "已撤回免密公钥"
					}
					return runner.HostResult{Status: st, Summary: msg, Duration: time.Since(start)}
				}

				added, err := trust.AddKeyToRemote(ctx, client, pubLine)
				if err != nil {
					return runner.HostResult{Status: runner.StatusFailed, Err: err, Duration: time.Since(start)}
				}
				st := runner.StatusOK
				msg := "免密已存在"
				if added {
					st = runner.StatusChanged
					msg = "已写入免密公钥"
				}
				return runner.HostResult{Status: st, Summary: msg, Duration: time.Since(start)}
			})

			// Update local config managed_key bindings only for hosts that succeeded remotely.
			if usingManaged && !app.Store.Ephemeral {
				for _, r := range results {
					if r.Status != runner.StatusOK && r.Status != runner.StatusChanged {
						continue
					}
					if remove {
						_ = app.Store.ClearHostManagedKey(r.Host.Name, keyName)
					} else {
						_ = app.Store.SetHostManagedKey(r.Host.Name, keyName)
					}
				}
			}

			ui.PrintBatchResults(os.Stdout, results, false)
			if code := runner.ComputeExitCode(cmd.Context(), results); code != runner.ExitOK {
				return &ExitError{Code: code}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&keyName, "key", "", "指定配置内托管密钥名（默认 default）")
	cmd.Flags().StringVar(&pubFile, "pub", "", "指定本机公钥文件路径（不走托管密钥）")
	cmd.Flags().BoolVar(&remove, "remove", false, "精准撤回已配置的免密公钥")
	cmd.Flags().StringVar(&exclude, "exclude", "", "排除指定主机或标签")
	return cmd
}

func newDeployCmd(app *App) *cobra.Command {
	var (
		planOnly  bool
		checkOnly bool
		showDiff  bool
		parallel  int
		serial    int
		failFast  bool
		exclude   string
		extraVars []string
	)
	cmd := &cobra.Command{
		Use:   "deploy <file.yaml> [target]",
		Short: i18n.T("cmd.deploy.short"),
		Example: `  fleet deploy ./setup.yaml --plan                 # 静态预览执行计划（不连机器）
  fleet deploy ./setup.yaml @prod --check --diff   # 只读预演并展示配置 Diff
  fleet deploy ./setup.yaml @prod --serial 1       # 逐台灰度滚发
  fleet deploy ./setup.yaml @prod --var env=prod   # 覆盖变量
  fleet -c ./hosts.yaml deploy ./setup.yaml -s     # 临时清单 + 实时流式输出`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ensureLoaded(); err != nil {
				return err
			}
			plan, err := deploy.LoadPlan(args[0])
			if err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}

			targetExpr := plan.Target
			if len(args) == 2 {
				targetExpr = args[1]
			}
			hosts, err := target.Resolve(&app.Store.Cfg, targetExpr, exclude, app.Store.Ephemeral)
			if err != nil {
				return &ExitError{Code: runner.ExitConfigError, Err: err}
			}

			if planOnly {
				fmt.Fprintf(os.Stdout, "%s %s (%s)\n", ui.Bold(i18n.T("deploy.plan.title")), ui.Cyan(plan.Name), ui.Dim(plan.File))
				names := make([]string, len(hosts))
				for i, h := range hosts {
					names[i] = h.Name
				}
				fmt.Fprintf(os.Stdout, "%s "+i18n.T("deploy.plan.hosts_unit")+"\n", ui.Bold(i18n.T("deploy.plan.targets")), len(hosts), strings.Join(names, ", "))
				fmt.Fprintf(os.Stdout, "%s\n", ui.Bold(i18n.T("deploy.plan.steps")))
				maxLabel := 0
				for _, st := range plan.Steps {
					label := st.Name
					if label == "" {
						label = st.ModuleName()
					}
					if dw := ui.DisplayWidth(label); dw > maxLabel {
						maxLabel = dw
					}
				}
				if maxLabel < 16 {
					maxLabel = 16
				}
				for i, st := range plan.Steps {
					label := st.Name
					if label == "" {
						label = st.ModuleName()
					}
					extra := ""
					if st.When != "" {
						extra += " " + ui.Dim("(when: "+st.When+")")
					}
					if st.Sudo {
						extra += " " + ui.Yellow("[sudo]")
					}
					fmt.Fprintf(os.Stdout, "  %2d. %s  %s%s\n", i+1, ui.PadRight(label, maxLabel), ui.Dim("["+st.ModuleName()+"]"), extra)
				}
				return nil
			}

			varsMap := make(map[string]string, len(extraVars))
			for _, kv := range extraVars {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || strings.TrimSpace(k) == "" {
					return &ExitError{Code: runner.ExitConfigError, Err: fmt.Errorf("无效的 --var 参数 %q（格式应为 key=value）", kv)}
				}
				varsMap[strings.TrimSpace(k)] = v
			}

			if !checkOnly {
				ok, err := ui.ConfirmBatch(fmt.Sprintf("deploy %q (%d steps)", plan.Name, len(plan.Steps)), hosts, app.Yes)
				if err != nil || !ok {
					return nil
				}
			}
			if err := app.preUnlockIfNeeded(hosts); err != nil {
				return err
			}
			if parallel <= 0 {
				parallel = app.Store.Cfg.EffectiveConcurrency()
			}

			results := deploy.Execute(cmd.Context(), plan, hosts, deploy.RunOptions{
				DialOpts:  app.dialOptions(),
				ExtraVars: varsMap,
				Check:     checkOnly,
				Diff:      showDiff,
				Stream:    app.Stream,
				Parallel:  parallel,
				Serial:    serial,
				FailFast:  failFast,
				Out:       os.Stdout,
			})

			ui.PrintBatchResults(os.Stdout, results, false)
			if code := runner.ComputeExitCode(cmd.Context(), results); code != runner.ExitOK {
				return &ExitError{Code: code}
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&planOnly, "plan", false, "仅静态解析并打印执行计划（不连接远端）")
	cmd.Flags().BoolVar(&checkOnly, "check", false, "只读预演模式，不修改远端目标")
	cmd.Flags().BoolVar(&showDiff, "diff", false, "展示模板文件变更 Diff")
	cmd.Flags().IntVarP(&parallel, "parallel", "p", 0, "并发数")
	cmd.Flags().IntVar(&serial, "serial", 0, "滚动批次大小（如 --serial 1 逐台灰度）")
	cmd.Flags().BoolVar(&failFast, "fail-fast", false, "任一主机失败立即停止")
	cmd.Flags().StringVar(&exclude, "exclude", "", "排除指定主机或标签")
	cmd.Flags().StringArrayVar(&extraVars, "var", nil, "传入或覆盖部署变量（可重复，如 --var env=prod）")
	return cmd
}
