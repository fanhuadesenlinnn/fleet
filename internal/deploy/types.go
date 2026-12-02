package deploy

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Plan is a flat, human-friendly multi-step deployment document.
type Plan struct {
	Name    string            `yaml:"name"`
	Target  string            `yaml:"target,omitempty"`
	Vars    map[string]any    `yaml:"vars,omitempty"`
	Steps   []Step            `yaml:"steps"`
	BaseDir string            `yaml:"-"`
	File    string            `yaml:"-"`
}

// Step represents a single deployment action.
type Step struct {
	Name         string        `yaml:"name"`
	When         string        `yaml:"when,omitempty"`
	Register     string        `yaml:"register,omitempty"`
	IgnoreErrors bool          `yaml:"ignore_errors,omitempty"`
	Sudo         bool          `yaml:"sudo,omitempty"`
	CheckSafe    bool          `yaml:"check_safe,omitempty"`

	// Exactly one module should be configured per step:
	Copy      *CopySpec      `yaml:"copy,omitempty"`
	Template  *TemplateSpec  `yaml:"template,omitempty"`
	File      *FileSpec      `yaml:"file,omitempty"`
	Command   string         `yaml:"command,omitempty"`
	Shell     string         `yaml:"shell,omitempty"`
	Service   *ServiceSpec   `yaml:"service,omitempty"`
	WaitFor   *WaitForSpec   `yaml:"wait_for,omitempty"`
	Unarchive *UnarchiveSpec `yaml:"unarchive,omitempty"`
	Fetch     *FetchSpec     `yaml:"fetch,omitempty"`
	Sleep     string         `yaml:"sleep,omitempty"`
}

type CopySpec struct {
	Src    string `yaml:"src"`
	Dst    string `yaml:"dst"`
	Mode   string `yaml:"mode,omitempty"`
	Backup bool   `yaml:"backup,omitempty"`
	Method string `yaml:"method,omitempty"`
}

type TemplateSpec struct {
	Src    string `yaml:"src"`
	Dst    string `yaml:"dst"`
	Mode   string `yaml:"mode,omitempty"`
	Backup bool   `yaml:"backup,omitempty"`
}

type FileSpec struct {
	Path  string `yaml:"path"`
	State string `yaml:"state"` // directory | file | absent
	Mode  string `yaml:"mode,omitempty"`
}

type ServiceSpec struct {
	Name    string `yaml:"name"`
	State   string `yaml:"state"` // started | stopped | restarted | reloaded
	Enabled *bool  `yaml:"enabled,omitempty"`
}

type WaitForSpec struct {
	Host    string `yaml:"host,omitempty"` // defaults to 127.0.0.1 on remote
	Port    int    `yaml:"port,omitempty"`
	Path    string `yaml:"path,omitempty"`
	Timeout string `yaml:"timeout,omitempty"`
}

type UnarchiveSpec struct {
	Src string `yaml:"src"`
	Dst string `yaml:"dst"`
}

type FetchSpec struct {
	Src string `yaml:"src"`
	Dst string `yaml:"dst"`
}

// ModuleName returns the active module type of this step.
func (s Step) ModuleName() string {
	switch {
	case s.Copy != nil:
		return "copy"
	case s.Template != nil:
		return "template"
	case s.File != nil:
		return "file"
	case s.Command != "":
		return "command"
	case s.Shell != "":
		return "shell"
	case s.Service != nil:
		return "service"
	case s.WaitFor != nil:
		return "wait_for"
	case s.Unarchive != nil:
		return "unarchive"
	case s.Fetch != nil:
		return "fetch"
	case s.Sleep != "":
		return "sleep"
	default:
		return ""
	}
}

// LoadPlan parses and validates a deployment YAML file.
func LoadPlan(filePath string) (*Plan, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("读取部署文件 %s 失败: %w", filePath, err)
	}
	var p Plan
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("解析部署文件 %s 失败: %w", filePath, err)
	}
	abs, err := filepath.Abs(filePath)
	if err != nil {
		abs = filePath
	}
	p.File = abs
	p.BaseDir = filepath.Dir(abs)
	if strings.TrimSpace(p.Name) == "" {
		p.Name = filepath.Base(filePath)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// Validate verifies that each step defines exactly one valid module.
func (p *Plan) Validate() error {
	if len(p.Steps) == 0 {
		return errors.New("部署文件至少需要包含 1 个 step")
	}
	for i, s := range p.Steps {
		count := 0
		if s.Copy != nil {
			count++
		}
		if s.Template != nil {
			count++
		}
		if s.File != nil {
			count++
		}
		if s.Command != "" {
			count++
		}
		if s.Shell != "" {
			count++
		}
		if s.Service != nil {
			count++
		}
		if s.WaitFor != nil {
			count++
		}
		if s.Unarchive != nil {
			count++
		}
		if s.Fetch != nil {
			count++
		}
		if s.Sleep != "" {
			count++
		}
		label := s.Name
		if label == "" {
			label = fmt.Sprintf("steps[%d]", i)
		}
		if count == 0 {
			return fmt.Errorf("步骤 %q 未配置任何模块（支持: copy, template, file, command, shell, service, wait_for, unarchive, fetch, sleep）", label)
		}
		if count > 1 {
			return fmt.Errorf("步骤 %q 只能配置 1 个模块，当前配置了 %d 个", label, count)
		}
	}
	return nil
}
