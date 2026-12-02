package runner

import (
	"context"
	"testing"
	"time"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
)

func TestRunnerFailFastAndOrder(t *testing.T) {
	hosts := []config.ResolvedHost{
		{Name: "h1", Host: "10.0.0.1"},
		{Name: "h2", Host: "10.0.0.2"},
		{Name: "h3", Host: "10.0.0.3"},
	}

	res := Run(context.Background(), hosts, Options{
		Serial:   1,
		FailFast: true,
	}, func(ctx context.Context, h config.ResolvedHost) HostResult {
		if h.Name == "h2" {
			return HostResult{Status: StatusFailed, ExitCode: 1}
		}
		return HostResult{Status: StatusOK}
	})

	if res[0].Status != StatusOK || res[1].Status != StatusFailed || res[2].Status != StatusSkipped {
		t.Fatalf("unexpected statuses: %+v", res)
	}
	if code := ComputeExitCode(context.Background(), res); code != ExitFailed {
		t.Fatalf("exit code = %d, want %d", code, ExitFailed)
	}
}

func TestRunnerStreamForcesSequential(t *testing.T) {
	hosts := []config.ResolvedHost{
		{Name: "a", Host: "10.0.0.1"},
		{Name: "b", Host: "10.0.0.2"},
	}
	var order []string
	Run(context.Background(), hosts, Options{
		Parallel: 5,
		Stream:   true,
	}, func(ctx context.Context, h config.ResolvedHost) HostResult {
		time.Sleep(10 * time.Millisecond)
		order = append(order, h.Name)
		return HostResult{Status: StatusOK}
	})
	if len(order) != 2 || order[0] != "a" || order[1] != "b" {
		t.Fatalf("expected sequential order [a b], got %v", order)
	}
}
