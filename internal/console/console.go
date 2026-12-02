package console

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/i18n"
	"github.com/fanhuadesenlinnn/fleet/internal/target"
	"github.com/fanhuadesenlinnn/fleet/internal/ui"
	"github.com/fanhuadesenlinnn/fleet/internal/vault"
)

// DispatchFunc executes a CLI-equivalent argument slice (without "fleet").
type DispatchFunc func(args []string) error

// Console implements the interactive fleet> command deck.
type Console struct {
	Store    *config.Store
	Session  *vault.Session
	Dispatch DispatchFunc
	ctxScope string // active `use <target>` context (e.g., "@prod", "web01")
}

// Run starts the interactive REPL loop.
func (c *Console) Run() error {
	fmt.Fprintf(os.Stdout, "\n%s %s\n", ui.Bold(ui.Cyan("fleet")), ui.Dim(i18n.T("console.title")))
	if c.Store.Ephemeral {
		fmt.Fprintf(os.Stdout, "%s %s\n", ui.Dim(i18n.T("console.config")), ui.Yellow(c.Store.Path))
	}
	fmt.Fprintln(os.Stdout)
	ui.PrintHostsTable(os.Stdout, &c.Store.Cfg)
	fmt.Fprintf(os.Stdout, "\n%s\n\n", ui.Dim(i18n.T("console.hint")))

	editor := NewLineEditor(c.complete)
	for {
		line, err := editor.ReadLine(c.prompt())
		if err != nil {
			if errors.Is(err, io.EOF) {
				fmt.Fprintln(os.Stdout, ui.Dim(i18n.T("console.bye")))
				return nil
			}
			return err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		editor.AddHistory(line)

		if err := c.handleLine(line); err != nil {
			if errors.Is(err, errExit) {
				fmt.Fprintln(os.Stdout, ui.Dim(i18n.T("console.bye")))
				return nil
			}
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red(i18n.T("app.error_prefix")), err)
		}
	}
}

var errExit = errors.New("exit")

func (c *Console) prompt() string {
	var parts []string
	parts = append(parts, ui.Bold(ui.Cyan("fleet")))
	if c.Store.Ephemeral {
		parts = append(parts, ui.Dim("("+filepath.Base(c.Store.Path)+")"))
	}
	if c.ctxScope != "" {
		count := 0
		if hosts, err := target.Resolve(&c.Store.Cfg, c.ctxScope, "", false); err == nil {
			count = len(hosts)
		}
		parts = append(parts, ui.Yellow(fmt.Sprintf("[%s %s %d]", c.ctxScope, ui.Symbols().Dot, count)))
	}
	if c.Session != nil && c.Session.IsUnlocked() {
		parts = append(parts, ui.Green("[unlocked]"))
	}
	return strings.Join(parts, " ") + ui.Bold("> ")
}

func (c *Console) handleLine(line string) error {
	args, err := splitShellArgs(line)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return nil
	}

	cmd := args[0]
	switch cmd {
	case "exit", "quit", "q":
		return errExit
	case "?", "help":
		c.printQuickHelp()
		return nil
	case "ls", "list":
		ui.PrintHostsTable(os.Stdout, &c.Store.Cfg)
		return nil
	case "clear":
		fmt.Fprint(os.Stdout, "\033[2J\033[H")
		return nil
	case "lock":
		if c.Session != nil {
			c.Session.Lock()
			fmt.Fprintln(os.Stdout, ui.Dim(i18n.T("console.locked")))
		}
		return nil
	case "lang":
		if len(args) == 1 {
			fmt.Fprintf(os.Stdout, "current: %s (available: %s)\n", i18n.Current(), strings.Join(i18n.Available(), ", "))
			return nil
		}
		if !i18n.Set(args[1]) {
			return fmt.Errorf(i18n.T("console.lang_invalid"), args[1], strings.Join(i18n.Available(), ", "))
		}
		fmt.Fprintln(os.Stdout, ui.Green(fmt.Sprintf(i18n.T("console.lang_set"), i18n.Current())))
		return nil
	case "use":
		if len(args) == 1 {
			c.ctxScope = ""
			fmt.Fprintln(os.Stdout, ui.Dim(i18n.T("console.ctx_cleared")))
			return nil
		}
		scope := args[1]
		hosts, err := target.Resolve(&c.Store.Cfg, scope, "", false)
		if err != nil {
			return err
		}
		c.ctxScope = scope
		fmt.Fprintf(os.Stdout, i18n.T("console.ctx_set")+"\n", ui.Yellow(scope), len(hosts))
		return nil
	}

	// Direct connect by 1-based list index
	if len(args) == 1 {
		if idx, err := strconv.Atoi(cmd); err == nil && idx >= 1 && idx <= len(c.Store.Cfg.Hosts) {
			name := c.Store.Cfg.Hosts[idx-1].EffectiveName()
			return c.Dispatch([]string{"ssh", name})
		}
		// Direct connect by exact host alias or IP
		if h, ok := c.Store.Cfg.FindHost(cmd); ok {
			return c.Dispatch([]string{"ssh", h.EffectiveName()})
		}
	}

	// Inject active `use` context target when user omits explicit target for target-taking verbs.
	if c.ctxScope != "" {
		args = c.injectContextTarget(args)
	}
	return c.Dispatch(args)
}

func (c *Console) injectContextTarget(args []string) []string {
	if len(args) == 0 {
		return args
	}
	switch args[0] {
	case "exec":
		if len(args) >= 2 && !looksLikeTarget(&c.Store.Cfg, args[1]) && !strings.HasPrefix(args[1], "-") {
			return append([]string{"exec", c.ctxScope, "--"}, args[1:]...)
		}
		if len(args) >= 2 && args[1] == "--" {
			return append([]string{"exec", c.ctxScope}, args[1:]...)
		}
	case "push", "pull":
		if len(args) >= 3 && !looksLikeTarget(&c.Store.Cfg, args[1]) {
			return append([]string{args[0], c.ctxScope}, args[1:]...)
		}
	case "trust":
		if len(args) == 1 || (len(args) >= 2 && strings.HasPrefix(args[1], "-")) {
			return append([]string{"trust", c.ctxScope}, args[1:]...)
		}
	case "deploy":
		if len(args) == 2 && !strings.HasPrefix(args[1], "-") {
			return []string{"deploy", args[1], c.ctxScope}
		}
	}
	return args
}

func looksLikeTarget(cfg *config.Config, tok string) bool {
	if strings.HasPrefix(tok, "@") {
		return true
	}
	if _, ok := cfg.FindHost(tok); ok {
		return true
	}
	if strings.Contains(tok, ",") {
		first := strings.Split(tok, ",")[0]
		if strings.HasPrefix(first, "@") {
			return true
		}
		if _, ok := cfg.FindHost(first); ok {
			return true
		}
	}
	return false
}

func (c *Console) complete(line string) []string {
	fields := strings.Fields(line)
	trailingSpace := strings.HasSuffix(line, " ")
	var prefix string
	if !trailingSpace && len(fields) > 0 {
		prefix = fields[len(fields)-1]
	}

	builtins := []string{"ssh", "exec", "push", "pull", "trust", "deploy", "host", "key", "use", "ls", "lang", "lock", "doctor", "help", "exit"}
	var pool []string

	if len(fields) == 0 || (len(fields) == 1 && !trailingSpace) {
		pool = append(pool, builtins...)
		for _, h := range c.Store.Cfg.Hosts {
			pool = append(pool, h.EffectiveName())
		}
	} else {
		pool = append(pool, "@all")
		for _, t := range c.Store.Cfg.AllTags() {
			pool = append(pool, "@"+t)
		}
		for _, h := range c.Store.Cfg.Hosts {
			pool = append(pool, h.EffectiveName())
		}
	}

	var matches []string
	seen := make(map[string]struct{})
	for _, item := range pool {
		if strings.HasPrefix(item, prefix) {
			if _, ok := seen[item]; !ok {
				seen[item] = struct{}{}
				matches = append(matches, item)
			}
		}
	}
	return matches
}

func (c *Console) printQuickHelp() {
	rules := []string{
		i18n.T("console.help.rule_1"),
		i18n.T("console.help.rule_2"),
	}

	items := make([][2]string, 10)
	maxLeft := 0
	for i := 1; i <= 10; i++ {
		k := i18n.T(fmt.Sprintf("console.help.item_%d_k", i))
		v := i18n.T(fmt.Sprintf("console.help.item_%d_v", i))
		items[i-1] = [2]string{k, v}
		if dw := ui.DisplayWidth(k); dw > maxLeft {
			maxLeft = dw
		}
	}
	leftCol := maxLeft + 3

	lines := make([]string, len(items))
	for i, it := range items {
		lines[i] = " " + ui.PadRight(it[0], leftCol) + it[1]
	}

	ui.PrintBox(os.Stdout, i18n.T("console.help.title"), [][]string{rules, lines})
}

func splitShellArgs(line string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	hasToken := false

	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			hasToken = true
			continue
		}
		if ch == '\\' && !inSingle {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			hasToken = true
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			hasToken = true
			continue
		}
		if !inSingle && !inDouble && (ch == ' ' || ch == '\t') {
			if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}
		cur.WriteByte(ch)
		hasToken = true
	}
	if inSingle || inDouble {
		return nil, errors.New("unclosed quote in command")
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args, nil
}
