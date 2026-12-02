package deploy

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"text/template"

	"github.com/fanhuadesenlinnn/fleet/internal/shellquote"
)

var bareVarRe = regexp.MustCompile(`\{\{\s*([a-zA-Z_][a-zA-Z0-9_.]*)\s*\}\}`)

// RenderString interpolates {{ var }} and Go template expressions using vars.
func RenderString(input string, vars map[string]any) (string, error) {
	if !strings.Contains(input, "{{") {
		return input, nil
	}
	// Convert friendly {{ var_name }} or {{ host.name }} into Go template {{ .var_name }}.
	normalized := bareVarRe.ReplaceAllString(input, "{{ .$1 }}")

	funcs := template.FuncMap{
		"default": func(def, val any) any {
			if val == nil || val == "" {
				return def
			}
			return val
		},
		"upper":      strings.ToUpper,
		"lower":      strings.ToLower,
		"trim":       strings.TrimSpace,
		"replace":    strings.ReplaceAll,
		"shellquote": shellquote.Quote,
	}

	tmpl, err := template.New("expr").Option("missingkey=error").Funcs(funcs).Parse(normalized)
	if err != nil {
		return "", fmt.Errorf("模板语法错误 %q: %w", input, err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, vars); err != nil {
		return "", fmt.Errorf("模板渲染失败 %q: %w", input, err)
	}
	return buf.String(), nil
}

// EvalWhen evaluates a concise boolean condition expression against vars and registered results.
// Supports:
//   - var.path, !var.path, not var.path
//   - a == b, a != b
//   - expr and expr / expr && expr
//   - expr or expr / expr || expr
//   - var is defined / var is not defined
func EvalWhen(expr string, vars map[string]any) (bool, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return true, nil
	}
	return evalOr(expr, vars)
}

func evalOr(expr string, vars map[string]any) (bool, error) {
	parts := splitLogical(expr, "||", "or")
	if len(parts) > 1 {
		for _, p := range parts {
			v, err := evalAnd(p, vars)
			if err != nil {
				return false, err
			}
			if v {
				return true, nil
			}
		}
		return false, nil
	}
	return evalAnd(expr, vars)
}

func evalAnd(expr string, vars map[string]any) (bool, error) {
	parts := splitLogical(expr, "&&", "and")
	if len(parts) > 1 {
		for _, p := range parts {
			v, err := evalAtom(p, vars)
			if err != nil {
				return false, err
			}
			if !v {
				return false, nil
			}
		}
		return true, nil
	}
	return evalAtom(expr, vars)
}

func evalAtom(expr string, vars map[string]any) (bool, error) {
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "(") && strings.HasSuffix(expr, ")") {
		return evalOr(expr[1:len(expr)-1], vars)
	}
	if strings.HasPrefix(expr, "!") {
		v, err := evalAtom(expr[1:], vars)
		return !v, err
	}
	if strings.HasPrefix(expr, "not ") {
		v, err := evalAtom(expr[4:], vars)
		return !v, err
	}
	if strings.HasSuffix(expr, " is not defined") {
		path := strings.TrimSpace(strings.TrimSuffix(expr, " is not defined"))
		_, ok := lookupPath(vars, path)
		return !ok, nil
	}
	if strings.HasSuffix(expr, " is defined") {
		path := strings.TrimSpace(strings.TrimSuffix(expr, " is defined"))
		_, ok := lookupPath(vars, path)
		return ok, nil
	}
	if idx := strings.Index(expr, "=="); idx >= 0 {
		l, err := resolveValue(expr[:idx], vars)
		if err != nil {
			return false, err
		}
		r, err := resolveValue(expr[idx+2:], vars)
		if err != nil {
			return false, err
		}
		return fmt.Sprint(l) == fmt.Sprint(r), nil
	}
	if idx := strings.Index(expr, "!="); idx >= 0 {
		l, err := resolveValue(expr[:idx], vars)
		if err != nil {
			return false, err
		}
		r, err := resolveValue(expr[idx+2:], vars)
		if err != nil {
			return false, err
		}
		return fmt.Sprint(l) != fmt.Sprint(r), nil
	}

	val, err := resolveValue(expr, vars)
	if err != nil {
		return false, err
	}
	return isTruthy(val), nil
}

func resolveValue(tok string, vars map[string]any) (any, error) {
	tok = strings.TrimSpace(tok)
	if tok == "true" {
		return true, nil
	}
	if tok == "false" {
		return false, nil
	}
	if (strings.HasPrefix(tok, "'") && strings.HasSuffix(tok, "'")) ||
		(strings.HasPrefix(tok, `"`) && strings.HasSuffix(tok, `"`)) {
		return tok[1 : len(tok)-1], nil
	}
	if v, ok := lookupPath(vars, tok); ok {
		return v, nil
	}
	// If literal digits, treat as string/number literal.
	allDigit := len(tok) > 0
	for _, r := range tok {
		if r < '0' || r > '9' {
			allDigit = false
			break
		}
	}
	if allDigit {
		return tok, nil
	}
	return nil, fmt.Errorf("when 条件引用了未定义变量 %q（可选变量请使用 '%s is defined'）", tok, tok)
}

func lookupPath(vars map[string]any, path string) (any, bool) {
	segs := strings.Split(path, ".")
	var cur any = vars
	for _, seg := range segs {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[seg]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func isTruthy(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != "" && x != "false" && x != "0"
	case int:
		return x != 0
	default:
		return true
	}
}

func splitLogical(expr, sym, word string) []string {
	var parts []string
	depth := 0
	inQuote := byte(0)
	start := 0
	for i := 0; i < len(expr); i++ {
		c := expr[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			inQuote = c
			continue
		}
		if c == '(' {
			depth++
			continue
		}
		if c == ')' && depth > 0 {
			depth--
			continue
		}
		if depth != 0 {
			continue
		}
		if strings.HasPrefix(expr[i:], sym) {
			parts = append(parts, expr[start:i])
			i += len(sym) - 1
			start = i + 1
			continue
		}
		spaced := " " + word + " "
		if strings.HasPrefix(expr[i:], spaced) {
			parts = append(parts, expr[start:i])
			i += len(spaced) - 1
			start = i + 1
		}
	}
	parts = append(parts, expr[start:])
	return parts
}
