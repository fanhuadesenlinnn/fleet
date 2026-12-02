package deploy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadPlanAndExpr(t *testing.T) {
	dir := t.TempDir()
	planFile := filepath.Join(dir, "setup.yaml")
	raw := `name: 部署 Nginx
target: "@prod"
vars:
  app_dir: /opt/app
steps:
  - name: 创建目录
    file: { path: "{{ app_dir }}", state: directory, mode: "0755" }
  - name: 重载服务
    service: { name: nginx, state: reloaded }
    when: cfg.changed and env == 'prod'
`
	if err := os.WriteFile(planFile, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	plan, err := LoadPlan(planFile)
	if err != nil {
		t.Fatalf("LoadPlan failed: %v", err)
	}
	if len(plan.Steps) != 2 || plan.Steps[0].ModuleName() != "file" || plan.Steps[1].ModuleName() != "service" {
		t.Fatalf("unexpected plan steps: %+v", plan.Steps)
	}

	rendered, err := RenderString("{{ app_dir }}/bin/{{ host.name }}", map[string]any{
		"app_dir": "/opt/app",
		"host":    map[string]any{"name": "web01"},
	})
	if err != nil || rendered != "/opt/app/bin/web01" {
		t.Fatalf("RenderString = %q, %v", rendered, err)
	}

	vars := map[string]any{
		"cfg": map[string]any{"changed": true},
		"env": "prod",
	}
	ok, err := EvalWhen("cfg.changed and env == 'prod'", vars)
	if err != nil || !ok {
		t.Fatalf("EvalWhen expected true, got %v (%v)", ok, err)
	}
	ok2, err := EvalWhen("optional_var is defined and optional_var == '1'", vars)
	if err != nil || ok2 {
		t.Fatalf("EvalWhen short-circuit expected false without error, got %v (%v)", ok2, err)
	}
}
