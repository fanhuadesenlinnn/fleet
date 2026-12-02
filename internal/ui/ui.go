package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/runner"
	"golang.org/x/term"
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// DisplayWidth calculates terminal column width ignoring ANSI escape codes.
func DisplayWidth(s string) int {
	plain := ansiRe.ReplaceAllString(s, "")
	w := 0
	for _, r := range plain {
		if unicode.Is(unicode.Han, r) ||
			(r >= 0x3000 && r <= 0x303F) ||
			(r >= 0xFF00 && r <= 0xFFEF) ||
			(r >= 0xFE30 && r <= 0xFE4F) {
			w += 2
		} else {
			w += 1
		}
	}
	return w
}

// PadRight pads s with trailing spaces to reach the target terminal display width.
func PadRight(s string, width int) string {
	w := DisplayWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

const (
	cReset  = "\033[0m"
	cBold   = "\033[1m"
	cDim    = "\033[2m"
	cRed    = "\033[31m"
	cGreen  = "\033[32m"
	cYellow = "\033[33m"
	cBlue   = "\033[34m"
	cCyan   = "\033[36m"
)

// ColorEnabled reports whether ANSI colors should be emitted.
func ColorEnabled() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	return term.IsTerminal(int(os.Stdout.Fd()))
}

func paint(color, s string) string {
	if !ColorEnabled() {
		return s
	}
	return color + s + cReset
}

func Bold(s string) string   { return paint(cBold, s) }
func Dim(s string) string    { return paint(cDim, s) }
func Green(s string) string  { return paint(cGreen, s) }
func Red(s string) string    { return paint(cRed, s) }
func Yellow(s string) string { return paint(cYellow, s) }
func Cyan(s string) string   { return paint(cCyan, s) }
func Blue(s string) string   { return paint(cBlue, s) }

// StatusBadge returns a colored status tag.
func StatusBadge(st runner.Status) string {
	switch st {
	case runner.StatusOK:
		return Green("OK")
	case runner.StatusChanged:
		return Cyan("CHANGED")
	case runner.StatusWouldChange:
		return Yellow("WOULD-CHANGE")
	case runner.StatusSkipped:
		return Dim("SKIP")
	case runner.StatusUnreachable:
		return Red("UNREACHABLE")
	case runner.StatusFailed:
		return Red("FAILED")
	default:
		return string(st)
	}
}

// PrintHostsTable renders a clean numbered host overview table.
func PrintHostsTable(w io.Writer, cfg *config.Config) {
	if len(cfg.Hosts) == 0 {
		fmt.Fprintln(w, Dim("  （暂无主机。可直接编辑配置文件，或运行 fleet host add web01 root@10.0.0.11）"))
		return
	}
	fmt.Fprintf(w, "  %s  %s %s %s %s %s\n",
		PadRight(Dim("#"), 2),
		PadRight(Bold("主机"), 14),
		PadRight(Bold("地址"), 24),
		PadRight(Bold("标签"), 16),
		PadRight(Bold("认证"), 15),
		Bold("备注"),
	)
	fmt.Fprintf(w, "  %s\n", Dim(strings.Repeat("─", 86)))
	for i, h := range cfg.Hosts {
		r := cfg.ResolveHost(h)
		tags := "-"
		if len(r.Tags) > 0 {
			tags = "@" + strings.Join(r.Tags, ",@")
		}
		auth := authSummary(r)
		addr := fmt.Sprintf("%s@%s", r.User, r.Host)
		if r.Port != 22 {
			addr = fmt.Sprintf("%s:%d", addr, r.Port)
		}
		if r.Jump != "" {
			addr += " -> " + r.Jump
		}
		fmt.Fprintf(w, "  %s  %s %s %s %s %s\n",
			Cyan(fmt.Sprintf("%2d", i+1)),
			PadRight(Bold(r.Name), 14),
			PadRight(addr, 24),
			PadRight(Dim(tags), 16),
			PadRight(Dim(auth), 15),
			Dim(r.Note),
		)
	}
}

func authSummary(r config.ResolvedHost) string {
	switch {
	case r.ManagedKey != "":
		return "key:" + r.ManagedKey
	case r.Key != "":
		return "local-key"
	case r.PasswordEnc != "":
		return "password(enc)"
	case r.PasswordEnv != "":
		return "env:" + r.PasswordEnv
	default:
		return "ssh-agent"
	}
}

// PrintBatchResults prints per-host output (when not streamed) and a clean summary footer.
func PrintBatchResults(w io.Writer, results []runner.HostResult, streamed bool) {
	var okCnt, chgCnt, skipCnt, failCnt, unreachCnt int
	var totalDur time.Duration

	for _, r := range results {
		totalDur += r.Duration
		switch r.Status {
		case runner.StatusOK:
			okCnt++
		case runner.StatusChanged, runner.StatusWouldChange:
			chgCnt++
		case runner.StatusSkipped:
			skipCnt++
		case runner.StatusUnreachable:
			unreachCnt++
		case runner.StatusFailed:
			failCnt++
		}

		if !streamed {
			header := fmt.Sprintf("[%s] %s %s", Bold(r.Host.Name), StatusBadge(r.Status), Dim(fmt.Sprintf("(%s)", r.Duration.Round(time.Millisecond))))
			if r.Summary != "" {
				header += "  " + Dim(r.Summary)
			}
			fmt.Fprintln(w, header)
			if out := strings.TrimRight(r.Stdout, "\n"); out != "" {
				for _, line := range strings.Split(out, "\n") {
					fmt.Fprintf(w, "  %s\n", line)
				}
			}
			if errOut := strings.TrimRight(r.Stderr, "\n"); errOut != "" {
				for _, line := range strings.Split(errOut, "\n") {
					fmt.Fprintf(w, "  %s\n", Red(line))
				}
			}
			if r.Err != nil && r.Stderr == "" {
				fmt.Fprintf(w, "  %s\n", Red(r.Err.Error()))
			}
		} else if r.Err != nil {
			fmt.Fprintf(w, "[%s] %s %s\n", Bold(r.Host.Name), StatusBadge(r.Status), Red(r.Err.Error()))
		}
	}

	if len(results) > 1 {
		fmt.Fprintln(w, Dim(strings.Repeat("─", 64)))
		fmt.Fprintf(w, "%s  总计 %d 台 · %s %d · %s %d · %s %d · %s %d · %s %d\n",
			Bold("汇总"),
			len(results),
			Green("OK"), okCnt,
			Cyan("CHANGED"), chgCnt,
			Dim("SKIP"), skipCnt,
			Red("FAIL"), failCnt,
			Red("UNREACH"), unreachCnt,
		)
	}
}

// ConfirmBatch prompts the user before running a multi-host operation unless skipYes is true.
func ConfirmBatch(action string, hosts []config.ResolvedHost, skipYes bool) (bool, error) {
	if skipYes || len(hosts) <= 1 {
		return true, nil
	}
	names := make([]string, len(hosts))
	for i, h := range hosts {
		names[i] = h.Name
	}
	fmt.Fprintf(os.Stderr, "%s 将对 %s 台主机执行 %s:\n  %s\n",
		Yellow("确认"),
		Bold(fmt.Sprintf("%d", len(hosts))),
		Bold(action),
		strings.Join(names, ", "),
	)
	fmt.Fprint(os.Stderr, "继续执行？[y/N]: ")
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return false, err
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes", nil
}

// PromptPassword reads a password without echoing (or from FLEET_VAULT_PASSWORD env var).
func PromptVaultPassword(initNew bool) (string, error) {
	if env := os.Getenv("FLEET_VAULT_PASSWORD"); env != "" {
		return env, nil
	}
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", fmt.Errorf("非交互终端无法输入主密码，请设置环境变量 FLEET_VAULT_PASSWORD")
	}

	if initNew {
		fmt.Fprint(os.Stderr, Yellow("[vault] ")+"首次加密配置，请设置主密码: ")
		b1, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		pw1 := string(b1)
		if pw1 == "" {
			return "", fmt.Errorf("主密码不能为空")
		}
		fmt.Fprint(os.Stderr, Yellow("[vault] ")+"请再次确认主密码: ")
		b2, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		if pw1 != string(b2) {
			return "", fmt.Errorf("两次输入的主密码不一致")
		}
		return pw1, nil
	}

	fmt.Fprint(os.Stderr, Yellow("[vault] ")+"请输入主密码解锁: ")
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// PromptSecret reads a secret string (e.g. host password) without echoing.
func PromptSecret(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		r := bufio.NewReader(os.Stdin)
		line, err := r.ReadString('\n')
		if err != nil && err != io.EOF {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// PromptTrustHost asks the user whether to trust an unknown host fingerprint.
func PromptTrustHost(addr, fp string) (bool, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false, nil
	}
	fmt.Fprintf(os.Stderr, "%s 首次连接 %s\n  SHA256 指纹: %s\n信任并记录到配置？[y/N]: ",
		Yellow("[host-trust]"), Bold(addr), Cyan(fp))
	r := bufio.NewReader(os.Stdin)
	line, err := r.ReadString('\n')
	if err != nil && err != io.EOF {
		return false, err
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes", nil
}
