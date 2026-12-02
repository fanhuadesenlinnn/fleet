package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/i18n"
	"github.com/fanhuadesenlinnn/fleet/internal/runner"
	"golang.org/x/term"
)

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

var (
	ansiRe    = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	asciiMode atomic.Int32 // 0 = auto, 1 = force ascii, -1 = force unicode
)

// SetASCII explicitly enables or disables pure ASCII rendering.
func SetASCII(force bool) {
	if force {
		asciiMode.Store(1)
	} else {
		asciiMode.Store(-1)
	}
}

// ResetASCII restores automatic terminal capability detection.
func ResetASCII() {
	asciiMode.Store(0)
}

// IsASCII reports whether pure ASCII symbols should be used.
func IsASCII() bool {
	switch asciiMode.Load() {
	case 1:
		return true
	case -1:
		return false
	default:
		return i18n.IsMinimalTerminal()
	}
}

// Theme holds box drawing and status symbols for either Unicode or pure ASCII terminals.
type Theme struct {
	TL, TR, BL, BR, ML, MR, H, V string
	OK, Err, Warn, Dot           string
}

// Symbols returns the active symbol set (Unicode or pure ASCII fallback).
func Symbols() Theme {
	if IsASCII() {
		return Theme{
			TL: "+", TR: "+", BL: "+", BR: "+", ML: "+", MR: "+", H: "-", V: "|",
			OK: "[OK]", Err: "[ERR]", Warn: "[!]", Dot: "|",
		}
	}
	return Theme{
		TL: "┌", TR: "┐", BL: "└", BR: "┘", ML: "├", MR: "┤", H: "─", V: "│",
		OK: "✓", Err: "✗", Warn: "!", Dot: "·",
	}
}

// DisplayWidth calculates terminal column width ignoring ANSI escape codes.
func DisplayWidth(s string) int {
	plain := ansiRe.ReplaceAllString(s, "")
	w := 0
	for _, r := range plain {
		if isWideRune(r) {
			w += 2
		} else {
			w += 1
		}
	}
	return w
}

func isWideRune(r rune) bool {
	if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hangul, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
		return true
	}
	return (r >= 0x3000 && r <= 0x303F) ||
		(r >= 0xFF00 && r <= 0xFFEF) ||
		(r >= 0xFE30 && r <= 0xFE4F) ||
		(r >= 0x2E80 && r <= 0x2EFF)
}

// PadRight pads s with trailing spaces to reach the target terminal display width.
func PadRight(s string, width int) string {
	w := DisplayWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

// PadLeft pads s with leading spaces to reach the target terminal display width.
func PadLeft(s string, width int) string {
	w := DisplayWidth(s)
	if w >= width {
		return s
	}
	return strings.Repeat(" ", width-w) + s
}

// ColorEnabled reports whether ANSI colors should be emitted.
func ColorEnabled() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	if strings.EqualFold(os.Getenv("TERM"), "dumb") {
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

// PrintTable renders a dynamically sized, display-width-aligned table with clean dividers.
func PrintTable(w io.Writer, headers []string, rows [][]string, rightAlignCols map[int]bool) {
	if len(headers) == 0 {
		return
	}
	widths := make([]int, len(headers))
	for c, h := range headers {
		widths[c] = DisplayWidth(h)
	}
	for _, row := range rows {
		for c := 0; c < len(headers) && c < len(row); c++ {
			if dw := DisplayWidth(row[c]); dw > widths[c] {
				widths[c] = dw
			}
		}
	}

	const gap = "  "
	var hb strings.Builder
	hb.WriteString("  ")
	totalWidth := 0
	for c, h := range headers {
		cell := Bold(h)
		if c < len(headers)-1 {
			if rightAlignCols[c] {
				hb.WriteString(PadLeft(cell, widths[c]))
			} else {
				hb.WriteString(PadRight(cell, widths[c]))
			}
			hb.WriteString(gap)
			totalWidth += widths[c] + len(gap)
		} else {
			hb.WriteString(cell)
			totalWidth += widths[c]
		}
	}
	fmt.Fprintln(w, hb.String())

	sym := Symbols()
	if totalWidth < 40 {
		totalWidth = 40
	}
	fmt.Fprintf(w, "  %s\n", Dim(strings.Repeat(sym.H, totalWidth)))

	for _, row := range rows {
		var rb strings.Builder
		rb.WriteString("  ")
		for c := 0; c < len(headers); c++ {
			val := ""
			if c < len(row) {
				val = row[c]
			}
			if c < len(headers)-1 {
				if rightAlignCols[c] {
					rb.WriteString(PadLeft(val, widths[c]))
				} else {
					rb.WriteString(PadRight(val, widths[c]))
				}
				rb.WriteString(gap)
			} else {
				rb.WriteString(val)
			}
		}
		fmt.Fprintln(w, rb.String())
	}
}

// PrintBox renders a multi-section framed box that dynamically computes exact display width
// and automatically degrades to pure ASCII on minimal terminals.
func PrintBox(w io.Writer, title string, sections [][]string) {
	innerWidth := DisplayWidth(title)
	for _, sec := range sections {
		for _, line := range sec {
			if dw := DisplayWidth(line); dw > innerWidth {
				innerWidth = dw
			}
		}
	}
	innerWidth += 2

	sym := Symbols()
	border := strings.Repeat(sym.H, innerWidth+2)
	fmt.Fprintf(w, "\n  %s%s%s\n", sym.TL, border, sym.TR)
	fmt.Fprintf(w, "  %s %s %s\n", sym.V, PadRight(title, innerWidth), sym.V)
	for _, sec := range sections {
		if len(sec) == 0 {
			continue
		}
		fmt.Fprintf(w, "  %s%s%s\n", sym.ML, border, sym.MR)
		for _, line := range sec {
			fmt.Fprintf(w, "  %s %s %s\n", sym.V, PadRight(line, innerWidth), sym.V)
		}
	}
	fmt.Fprintf(w, "  %s%s%s\n\n", sym.BL, border, sym.BR)
}

// PrintHostsTable renders a clean, dynamically aligned numbered host overview table.
func PrintHostsTable(w io.Writer, cfg *config.Config) {
	if len(cfg.Hosts) == 0 {
		fmt.Fprintf(w, "  %s\n", Dim(i18n.T("ui.no_hosts")))
		return
	}
	headers := []string{
		i18n.T("ui.col.num"),
		i18n.T("ui.col.host"),
		i18n.T("ui.col.addr"),
		i18n.T("ui.col.tags"),
		i18n.T("ui.col.auth"),
		i18n.T("ui.col.note"),
	}
	rows := make([][]string, 0, len(cfg.Hosts))
	for i, h := range cfg.Hosts {
		r := cfg.ResolveHost(h)
		tags := "-"
		if len(r.Tags) > 0 {
			tags = "@" + strings.Join(r.Tags, ",@")
		}
		addr := fmt.Sprintf("%s@%s", r.User, r.Host)
		if r.Port != 22 {
			addr = fmt.Sprintf("%s:%d", addr, r.Port)
		}
		if r.Jump != "" {
			addr += " -> " + r.Jump
		}
		rows = append(rows, []string{
			Cyan(fmt.Sprintf("%d", i+1)),
			Bold(r.Name),
			addr,
			Dim(tags),
			Dim(authSummary(r)),
			Dim(r.Note),
		})
	}
	PrintTable(w, headers, rows, map[int]bool{0: true})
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
		sym := Symbols()
		fmt.Fprintln(w, Dim(strings.Repeat(sym.H, 64)))
		fmt.Fprintf(w, i18n.T("ui.summary.line"),
			Bold(i18n.T("ui.summary.label")),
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
	fmt.Fprintf(os.Stderr, i18n.T("ui.confirm.header"),
		Yellow(Symbols().Warn),
		Bold(action),
		Bold(fmt.Sprintf("%d", len(hosts))),
		strings.Join(names, ", "),
	)
	fmt.Fprint(os.Stderr, i18n.T("ui.confirm.prompt"))
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return false, err
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes", nil
}

// PromptVaultPassword reads a master password without echoing (or from FLEET_VAULT_PASSWORD).
func PromptVaultPassword(initNew bool) (string, error) {
	if env := os.Getenv("FLEET_VAULT_PASSWORD"); env != "" {
		return env, nil
	}
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", fmt.Errorf("non-interactive terminal: set FLEET_VAULT_PASSWORD environment variable")
	}

	if initNew {
		fmt.Fprint(os.Stderr, Yellow("[vault] ")+i18n.T("ui.vault.init_1"))
		b1, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		pw1 := string(b1)
		if pw1 == "" {
			return "", fmt.Errorf("master password cannot be empty")
		}
		fmt.Fprint(os.Stderr, Yellow("[vault] ")+i18n.T("ui.vault.init_2"))
		b2, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		if pw1 != string(b2) {
			return "", fmt.Errorf("master passwords do not match")
		}
		return pw1, nil
	}

	fmt.Fprint(os.Stderr, Yellow("[vault] ")+i18n.T("ui.vault.unlock"))
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// PromptSecret reads a secret string without echoing.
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
	fmt.Fprintf(os.Stderr, Yellow("[host-trust] ")+i18n.T("ui.trust.prompt"), Bold(addr), Cyan(fp))
	r := bufio.NewReader(os.Stdin)
	line, err := r.ReadString('\n')
	if err != nil && err != io.EOF {
		return false, err
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes", nil
}
