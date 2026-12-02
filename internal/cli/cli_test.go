package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fanhuadesenlinnn/fleet/internal/vault"
)

func TestFriendlyHelpOutput(t *testing.T) {
	app := NewApp()
	root := NewRootCmd(app)
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("root --help failed: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"核心命令:", "资产管理:", "常用示例:", "目标规则:", "fleet exec @prod"} {
		if !strings.Contains(out, want) {
			t.Errorf("root help missing %q:\n%s", want, out)
		}
	}
}

func TestCLIInitHostKeyAndPlanWorkflow(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	newTestApp := func() *App {
		return &App{
			ConfigPath: cfgPath,
			Session: vault.NewSession(func(initNew bool) (string, error) {
				return "test-master-pass", nil
			}),
		}
	}

	// 1. init
	app := newTestApp()
	root := NewRootCmd(app)
	root.SetArgs([]string{"-c", cfgPath, "init"})
	if err := root.Execute(); err != nil {
		t.Fatalf("init failed: %v", err)
	}

	// 2. host add
	app = newTestApp()
	root = NewRootCmd(app)
	root.SetArgs([]string{"-c", cfgPath, "host", "add", "web01", "root@10.0.0.11", "--tags", "prod,web"})
	if err := root.Execute(); err != nil {
		t.Fatalf("host add failed: %v", err)
	}

	// 3. key gen
	app = newTestApp()
	root = NewRootCmd(app)
	root.SetArgs([]string{"-c", cfgPath, "key", "gen", "default"})
	if err := root.Execute(); err != nil {
		t.Fatalf("key gen failed: %v", err)
	}

	// 4. deploy --plan
	planPath := filepath.Join(dir, "deploy.yaml")
	planYAML := `name: 演示部署
target: "@prod"
steps:
  - name: 创建目录
    file: { path: /opt/demo, state: directory }
  - name: 检查状态
    command: "uptime"
`
	if err := os.WriteFile(planPath, []byte(planYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	app = newTestApp()
	root = NewRootCmd(app)
	root.SetArgs([]string{"-c", cfgPath, "deploy", planPath, "--plan"})
	if err := root.Execute(); err != nil {
		t.Fatalf("deploy --plan failed: %v", err)
	}
}
