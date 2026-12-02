package runner

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
)

// Status represents a per-host execution status.
type Status string

const (
	StatusOK          Status = "ok"
	StatusChanged     Status = "changed"
	StatusWouldChange Status = "would-change"
	StatusFailed      Status = "failed"
	StatusUnreachable Status = "unreachable"
	StatusSkipped     Status = "skipped"
)

// Exit codes aligned with clear automation semantics.
const (
	ExitOK          = 0
	ExitFailed      = 1
	ExitUnreachable = 2
	ExitConfigError = 3
	ExitAuthBlocked = 4
	ExitInterrupted = 130
)

// Options controls batch scheduling and failure thresholds.
type Options struct {
	Parallel       int
	Serial         int
	Stream         bool
	FailFast       bool
	MaxFail        int
	MaxFailPercent int
	OnStart        func(host config.ResolvedHost, index, total int)
	OnFinish       func(res HostResult, index, total int)
}

// HostResult captures the outcome of running an action on one host.
type HostResult struct {
	Host     config.ResolvedHost
	Status   Status
	ExitCode int
	Stdout   string
	Stderr   string
	Summary  string
	Err      error
	Duration time.Duration
}

// Run executes fn across hosts with stable ordering, serial/parallel control,
// failure thresholds, and graceful context cancellation.
func Run(ctx context.Context, hosts []config.ResolvedHost, opts Options, fn func(ctx context.Context, h config.ResolvedHost) HostResult) []HostResult {
	total := len(hosts)
	results := make([]HostResult, total)
	if total == 0 {
		return results
	}

	parallel := opts.Parallel
	if parallel <= 0 {
		parallel = 5
	}
	serial := opts.Serial
	if opts.Stream {
		// Stream mode always runs one host at a time for clean live terminal output.
		serial = 1
		parallel = 1
	}
	if serial <= 0 || serial > total {
		serial = total
	}
	if parallel > serial {
		parallel = serial
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		mu       sync.Mutex
		failures int
		aborted  bool
	)

	checkThreshold := func() bool {
		if opts.FailFast && failures > 0 {
			return true
		}
		if opts.MaxFail > 0 && failures >= opts.MaxFail {
			return true
		}
		if opts.MaxFailPercent > 0 && (failures*100)/total >= opts.MaxFailPercent {
			return true
		}
		return false
	}

	for batchStart := 0; batchStart < total; batchStart += serial {
		batchEnd := batchStart + serial
		if batchEnd > total {
			batchEnd = total
		}

		// Check if aborted or canceled before starting this serial batch.
		mu.Lock()
		stopBatch := aborted || runCtx.Err() != nil
		mu.Unlock()
		if stopBatch {
			for i := batchStart; i < batchEnd; i++ {
				results[i] = HostResult{
					Host:   hosts[i],
					Status: StatusSkipped,
				}
				if opts.OnFinish != nil {
					opts.OnFinish(results[i], i, total)
				}
			}
			continue
		}

		sem := make(chan struct{}, parallel)
		var wg sync.WaitGroup

		for idx := batchStart; idx < batchEnd; idx++ {
			i := idx
			h := hosts[i]

			wg.Add(1)
			go func() {
				defer wg.Done()

				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-runCtx.Done():
					results[i] = HostResult{Host: h, Status: StatusSkipped}
					if opts.OnFinish != nil {
						opts.OnFinish(results[i], i, total)
					}
					return
				}

				mu.Lock()
				shouldSkip := aborted || runCtx.Err() != nil
				mu.Unlock()
				if shouldSkip {
					results[i] = HostResult{Host: h, Status: StatusSkipped}
					if opts.OnFinish != nil {
						opts.OnFinish(results[i], i, total)
					}
					return
				}

				if opts.OnStart != nil {
					opts.OnStart(h, i, total)
				}

				start := time.Now()
				res := fn(runCtx, h)
				res.Host = h
				if res.Duration == 0 {
					res.Duration = time.Since(start)
				}
				results[i] = res

				mu.Lock()
				if res.Status == StatusFailed || res.Status == StatusUnreachable {
					failures++
					if checkThreshold() {
						aborted = true
						cancel()
					}
				}
				mu.Unlock()

				if opts.OnFinish != nil {
					opts.OnFinish(res, i, total)
				}
			}()
		}

		wg.Wait()
	}

	return results
}

// ComputeExitCode determines the standard process exit code from batch results.
func ComputeExitCode(ctx context.Context, results []HostResult) int {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ExitInterrupted
	}
	hasFailed := false
	hasUnreachable := false
	hasSkipped := false
	for _, r := range results {
		switch r.Status {
		case StatusFailed:
			hasFailed = true
		case StatusUnreachable:
			hasUnreachable = true
		case StatusSkipped:
			hasSkipped = true
		}
	}
	if hasFailed || (hasSkipped && (hasFailed || hasUnreachable)) {
		return ExitFailed
	}
	if hasUnreachable {
		return ExitUnreachable
	}
	return ExitOK
}
