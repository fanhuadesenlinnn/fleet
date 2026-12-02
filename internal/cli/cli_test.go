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
	// Test Chinese help
	appZh := NewApp()
	rootZh := NewRootCmd(appZh)
	var bufZh bytes.Buffer
	rootZh.SetOut(&bufZh)
	rootZh.SetArgs([]string{"--lang", "zh", "--help"})
	if err := rootZh.Execute(); err != nil {
		t.Fatalf("root --lang zh --help failed: %v", err)
	}
	outZh := bufZh.String()
	for _, want := range []string{"核心命令:", "资产管理:", "常用示例:", "目标怎么写:", "fleet exec @prod"} {
		if !strings.Contains(outZh, want) {
			t.Errorf("zh root help missing %q:\n%s", want, outZh)
		}
	}

	// Test English + ASCII minimal mode help
	appEn := NewApp()
	rootEn := NewRootCmd(appEn)
	var bufEn bytes.Buffer
	rootEn.SetOut(&bufEn)
	rootEn.SetArgs([]string{"--lang", "en", "--ascii", "--help"})
	if err := rootEn.Execute(); err != nil {
		t.Fatalf("root --lang en --ascii --help failed: %v", err)
	}
	outEn := bufEn.String()
	for _, want := range []string{"Core Commands:", "Asset Management:", "Examples:", "How Targets Work:"} {
		if !strings.Contains(outEn, want) {
			t.Errorf("en root help missing %q:\n%s", want, outEn)
		}
	}
	if strings.Contains(outEn, "—") {
		t.Errorf("ASCII mode help should not contain em-dash:\n%s", outEn)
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
