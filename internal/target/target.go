package target

import (
	"fmt"
	"strings"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
)

// Resolve resolves a unified target expression against cfg.
//
// Rules:
//   - "web01" or "web01,web02": specific hosts (by name or IP)
//   - "@prod": hosts with tag "prod"
//   - "@all": all hosts in cfg
//   - "" when allowEmptyAll is true (e.g. -c ephemeral config): all hosts in cfg
//   - exclude follows the same syntax (host names and/or @tags separated by commas)
func Resolve(cfg *config.Config, expr string, exclude string, allowEmptyAll bool) ([]config.ResolvedHost, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		if allowEmptyAll {
			expr = "@all"
		} else {
			return nil, fmt.Errorf("请指定目标（例如: web01、@prod 或 @all）")
		}
	}

	selected, err := selectHosts(cfg, expr)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(exclude) != "" {
		excludedList, err := selectHosts(cfg, exclude)
		if err != nil {
			return nil, fmt.Errorf("无效的 --exclude 目标: %w", err)
		}
		exSet := make(map[string]struct{}, len(excludedList))
		for _, h := range excludedList {
			exSet[h.Name] = struct{}{}
		}
		var filtered []config.ResolvedHost
		for _, h := range selected {
			if _, drop := exSet[h.Name]; !drop {
				filtered = append(filtered, h)
			}
		}
		selected = filtered
	}

	if len(selected) == 0 {
		return nil, fmt.Errorf("目标 %q 未匹配到任何主机", expr)
	}
	return selected, nil
}

func selectHosts(cfg *config.Config, expr string) ([]config.ResolvedHost, error) {
	parts := strings.Split(expr, ",")
	seen := make(map[string]struct{})
	var result []config.ResolvedHost

	addHost := func(h config.HostConfig) {
		r := cfg.ResolveHost(h)
		if _, ok := seen[r.Name]; !ok {
			seen[r.Name] = struct{}{}
			result = append(result, r)
		}
	}

	for _, raw := range parts {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		if strings.HasPrefix(tok, "@") {
			tag := strings.TrimPrefix(tok, "@")
			if tag == "" {
				return nil, fmt.Errorf("标签名不能为空: %q", tok)
			}
			if tag == "all" {
				for _, h := range cfg.Hosts {
					addHost(h)
				}
				continue
			}
			matched := false
			for _, h := range cfg.Hosts {
				for _, ht := range h.Tags {
					if ht == tag {
						addHost(h)
						matched = true
						break
					}
				}
			}
			if !matched {
				allTags := cfg.AllTags()
				if len(allTags) > 0 {
					return nil, fmt.Errorf("未找到标签 %q（可用标签: @%s）", tok, strings.Join(allTags, ", @"))
				}
				return nil, fmt.Errorf("未找到标签 %q（当前配置尚未定义任何标签）", tok)
			}
			continue
		}

		// Exact match by name or IP
		if h, ok := cfg.FindHost(tok); ok {
			addHost(h)
			continue
		}
		return nil, fmt.Errorf("未找到主机 %q（用 fleet host list 查看可用主机）", tok)
	}
	return result, nil
}
