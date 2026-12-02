package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/console"
	"github.com/fanhuadesenlinnn/fleet/internal/i18n"
	"github.com/fanhuadesenlinnn/fleet/internal/runner"
	"github.com/fanhuadesenlinnn/fleet/internal/transport"
	"github.com/fanhuadesenlinnn/fleet/internal/ui"
	"github.com/fanhuadesenlinnn/fleet/internal/vault"
	"github.com/spf13/cobra"
)

var (
	Version   = "dev"
	Commit    = ""
	BuildDate = ""
)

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
	Lang       string
	ASCII      bool

	Store   *config.Store
	Session *vault.Session
}

// NewApp constructs a fresh App with interactive vault prompt support.
func NewApp() *App {
	return &App{
		Session: vault.NewSession(ui.PromptVaultPassword),
	}
}

func (a *App) applyDisplayPrefs() {
	if a.ASCII {
		ui.SetASCII(true)
	}
	if strings.TrimSpace(a.Lang) != "" {
		i18n.Set(a.Lang)
	}
}

// NewRootCmd builds the root Cobra command tree with friendly grouped help.
func NewRootCmd(app *App) *cobra.Command {
	root := &cobra.Command{
		Use:           "fleet",
		Short:         i18n.T("app.tagline"),
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			app.applyDisplayPrefs()
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			// Direct connect shortcut: `fleet web01`
			if len(args) == 1 {
				if err := app.ensureLoaded(); err != nil {
					return err
				}
				if _, ok := app.Store.Cfg.FindHost(args[0]); ok {
					return app.runSSH(cmd.Context(), args[0])
				}
				return fmt.Errorf("unknown command or host %q (run 'fleet --help' or 'fleet host list')", args[0])
			}
			if len(args) > 1 {
				return fmt.Errorf("unknown command %q (run 'fleet --help')", args[0])
			}

			// No arguments -> enter interactive console
			if err := app.ensureLoaded(); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					fmt.Fprintf(os.Stdout, "%s %s\n  "+i18n.T("ui.welcome.hint")+"\n",
						ui.Yellow("fleet:"),
						i18n.T("ui.welcome.no_cfg"),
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

	root.PersistentFlags().StringVarP(&app.ConfigPath, "config", "c", "", i18n.T("flag.config"))
	root.PersistentFlags().BoolVarP(&app.Yes, "yes", "y", false, i18n.T("flag.yes"))
	root.PersistentFlags().BoolVarP(&app.Stream, "stream", "s", false, i18n.T("flag.stream"))
	root.PersistentFlags().BoolVarP(&app.Verbose, "verbose", "v", false, i18n.T("flag.verbose"))
	root.PersistentFlags().BoolVar(&app.TOFU, "tofu", false, i18n.T("flag.tofu"))
	root.PersistentFlags().BoolVar(&app.Insecure, "insecure", false, i18n.T("flag.insecure"))
	root.PersistentFlags().StringVar(&app.Lang, "lang", "", i18n.T("flag.lang"))
	root.PersistentFlags().BoolVar(&app.ASCII, "ascii", false, i18n.T("flag.ascii"))
	root.PersistentFlags().BoolP("help", "h", false, i18n.T("help.flag_help"))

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

	// Custom friendly grouped help for root and subcommands.
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		app.applyDisplayPrefs()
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

	coreRows := [][2]string{
		{"ssh     <host>", i18n.T("cmd.ssh.short")},
		{"exec    <target> <cmd>", i18n.T("cmd.exec.short")},
		{"push    <target> <src> <dst>", i18n.T("cmd.push.short")},
		{"pull    <target> <src> <dst>", i18n.T("cmd.pull.short")},
		{"trust   <target>", i18n.T("cmd.trust.short")},
		{"deploy  <file> [target]", i18n.T("cmd.deploy.short")},
	}
	manageRows := [][2]string{
		{"host", i18n.T("cmd.host.short")},
		{"key", i18n.T("cmd.key.short")},
		{"init", i18n.T("cmd.init.short")},
		{"doctor", i18n.T("cmd.doctor.short")},
		{"version", i18n.T("cmd.version.short")},
	}

	w := cmd.OutOrStdout()
	sep := "—"
	if ui.IsASCII() {
		sep = "-"
	}
	fmt.Fprintf(w, "%s %s %s\n\n", ui.Bold(ui.Cyan("fleet")), sep, i18n.T("app.tagline"))
	fmt.Fprintf(w, "%s\n  %s\n  %s\n  %s\n\n",
		ui.Bold(i18n.T("help.usage")),
		i18n.T("help.root.usage_1"),
		i18n.T("help.root.usage_2"),
		i18n.T("help.root.usage_3"),
	)

	fmt.Fprintln(w, ui.Bold(i18n.T("help.core_cmds")))
	for _, r := range coreRows {
		fmt.Fprintf(w, "  %s  %s\n", ui.PadRight(r[0], 28), r[1])
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, ui.Bold(i18n.T("help.manage_cmds")))
	for _, r := range manageRows {
		fmt.Fprintf(w, "  %s  %s\n", ui.PadRight(r[0], 10), r[1])
	}
	fmt.Fprintln(w)

	fmt.Fprintf(w, `%s
  fleet web01
  fleet exec @prod "uptime"
  fleet exec @prod -s "bash /tmp/install.sh"
  fleet push @prod ./app /opt/app --backup
  fleet trust @new --tofu
  fleet -c ./hosts.yaml deploy ./setup.yaml --plan

%s
  %s
  %s
  %s

%s
%s`,
		ui.Bold(i18n.T("help.examples")),
		ui.Bold(i18n.T("help.target_rules")),
		i18n.T("help.root.target_1"),
		i18n.T("help.root.target_2"),
		fmt.Sprintf(i18n.T("help.config_path"), ui.Cyan(cfgPath)),
		ui.Bold(i18n.T("help.global_flags")),
		cmd.PersistentFlags().FlagUsages(),
	)
}

func printSubcommandHelp(cmd *cobra.Command) {
	w := cmd.OutOrStdout()
	useLine := strings.TrimSuffix(cmd.UseLine(), " [flags]")
	sep := "—"
	if ui.IsASCII() {
		sep = "-"
	}
	fmt.Fprintf(w, "%s %s %s\n\n", ui.Bold(ui.Cyan(cmd.CommandPath())), sep, cmd.Short)
	fmt.Fprintf(w, "%s\n  %s\n", ui.Bold(i18n.T("help.usage")), useLine)
	if cmd.Long != "" {
		fmt.Fprintf(w, "\n%s\n", cmd.Long)
	}
	if cmd.HasAvailableSubCommands() {
		fmt.Fprintf(w, "\n%s\n", ui.Bold(i18n.T("help.subcommands")))
		maxName := 0
		for _, sub := range cmd.Commands() {
			if sub.IsAvailableCommand() {
				if dw := ui.DisplayWidth(sub.Name()); dw > maxName {
					maxName = dw
				}
			}
		}
		for _, sub := range cmd.Commands() {
			if sub.IsAvailableCommand() {
				fmt.Fprintf(w, "  %s  %s\n", ui.PadRight(sub.Name(), maxName+2), sub.Short)
			}
		}
	}
	if cmd.Example != "" {
		fmt.Fprintf(w, "\n%s\n%s\n", ui.Bold(i18n.T("help.examples")), cmd.Example)
	}
	if flags := cmd.LocalFlags().FlagUsages(); strings.TrimSpace(flags) != "" {
		fmt.Fprintf(w, "\n%s\n%s", ui.Bold(i18n.T("help.flags")), flags)
	}
	if gflags := cmd.InheritedFlags().FlagUsages(); strings.TrimSpace(gflags) != "" {
		fmt.Fprintf(w, "\n%s\n%s", ui.Bold(i18n.T("help.global_flags")), gflags)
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
	// Apply config defaults for lang/ascii unless explicitly overridden on CLI.
	if a.Lang == "" && store.Cfg.Defaults.Lang != "" {
		i18n.Set(store.Cfg.Defaults.Lang)
	}
	if !a.ASCII && store.Cfg.Defaults.ASCII {
		ui.SetASCII(true)
	}

	if store.Cfg.HasPlaintextPasswords() {
		n, err := store.AutoEncryptPlaintext(a.Session)
		if err != nil {
			return &ExitError{Code: runner.ExitAuthBlocked, Err: fmt.Errorf("auto-encrypt plaintext password failed: %w", err)}
		}
		if n > 0 {
			fmt.Fprintf(os.Stderr, "%s "+i18n.T("ui.vault.auto_enc")+"\n",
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
		return &ExitError{Code: runner.ExitConfigError, Err: fmt.Errorf("host %q not found (run 'fleet host list')", hostName)}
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
