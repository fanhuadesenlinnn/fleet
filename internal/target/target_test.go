package target

import (
	"testing"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
)

func TestResolveTargets(t *testing.T) {
	cfg := &config.Config{
		Hosts: []config.HostConfig{
			{Name: "web01", Host: "10.0.0.11", Tags: []string{"prod", "web"}},
			{Name: "web02", Host: "10.0.0.12", Tags: []string{"prod", "web"}},
			{Name: "db01", Host: "10.0.0.21", Tags: []string{"prod", "db"}},
			{Name: "dev01", Host: "10.0.1.10", Tags: []string{"dev"}},
		},
	}

	got, err := Resolve(cfg, "@prod", "db01", false)
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if len(got) != 2 || got[0].Name != "web01" || got[1].Name != "web02" {
		t.Fatalf("unexpected result: %+v", got)
	}

	all, err := Resolve(cfg, "", "", true)
	if err != nil || len(all) != 4 {
		t.Fatalf("expected 4 hosts for empty ephemeral target, got %d (%v)", len(all), err)
	}

	if _, err := Resolve(cfg, "@missing", "", false); err == nil {
		t.Fatal("expected error for unknown tag")
	}
}
