package deploy

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fanhuadesenlinnn/fleet/internal/config"
	"github.com/fanhuadesenlinnn/fleet/internal/runner"
	"github.com/fanhuadesenlinnn/fleet/internal/shellquote"
	"github.com/fanhuadesenlinnn/fleet/internal/transport"
	"github.com/fanhuadesenlinnn/fleet/internal/ui"
)

// RunOptions configures a deployment execution.
type RunOptions struct {
	DialOpts  transport.DialOptions
	ExtraVars map[string]string
	Check     bool
	Diff      bool
	Stream    bool
	Parallel  int
	Serial    int
	FailFast  bool
	Out       io.Writer
}

// StepResult records the result of one step on one host.
type StepResult struct {
	StepName string
	Module   string
	Status   runner.Status
	Changed  bool
	ExitCode int
	Stdout   string
	Stderr   string
	Diff     string
	Summary  string
	Err      error
}

// Execute runs plan across hosts using the shared runner.
func Execute(ctx context.Context, plan *Plan, hosts []config.ResolvedHost, opts RunOptions) []runner.HostResult {
	return runner.Run(ctx, hosts, runner.Options{
		Parallel: opts.Parallel,
		Serial:   opts.Serial,
		Stream:   opts.Stream,
		FailFast: opts.FailFast,
	}, func(hCtx context.Context, h config.ResolvedHost) runner.HostResult {
		start := time.Now()
		client, err := transport.Dial(hCtx, h, opts.DialOpts)
		if err != nil {
			return runner.HostResult{
				Host:     h,
				Status:   runner.StatusUnreachable,
				Err:      err,
				Duration: time.Since(start),
			}
		}
		defer client.Close()

		hostVars := buildHostVars(plan.Vars, opts.ExtraVars, h)
		anyChanged := false
		var logs strings.Builder

		for i, step := range plan.Steps {
			stepLabel := step.Name
			if stepLabel == "" {
				stepLabel = fmt.Sprintf("step-%d (%s)", i+1, step.ModuleName())
			}

			if step.When != "" {
				ok, err := EvalWhen(step.When, hostVars)
				if err != nil {
					return runner.HostResult{
						Host:     h,
						Status:   runner.StatusFailed,
						Stdout:   logs.String(),
						Err:      fmt.Errorf("步骤 [%s] when 条件错误: %w", stepLabel, err),
						Duration: time.Since(start),
					}
				}
				if !ok {
					fmt.Fprintf(&logs, "  - %s [SKIP] (when: %s)\n", ui.PadRight(stepLabel, 24), step.When)
					if opts.Stream && opts.Out != nil {
						fmt.Fprintf(opts.Out, "[%s] %s SKIP\n", h.Name, ui.PadRight(stepLabel, 24))
					}
					continue
				}
			}

			if opts.Stream && opts.Out != nil {
				fmt.Fprintf(opts.Out, "[%s] ==> %s (%s)\n", h.Name, stepLabel, step.ModuleName())
			}

			sr := runStep(hCtx, client, plan.BaseDir, step, hostVars, opts)
			if step.Register != "" {
				hostVars[step.Register] = map[string]any{
					"changed": sr.Changed,
					"rc":      sr.ExitCode,
					"stdout":  strings.TrimSpace(sr.Stdout),
					"stderr":  strings.TrimSpace(sr.Stderr),
					"failed":  sr.Err != nil,
				}
			}

			if sr.Changed {
				anyChanged = true
			}

			badge := strings.ToUpper(string(sr.Status))
			fmt.Fprintf(&logs, "  - %s [%s] %s\n", ui.PadRight(stepLabel, 24), badge, sr.Summary)
			if sr.Diff != "" && opts.Diff {
				logs.WriteString(sr.Diff)
				if !strings.HasSuffix(sr.Diff, "\n") {
					logs.WriteString("\n")
				}
			}
			if opts.Stream && opts.Out != nil {
				fmt.Fprintf(opts.Out, "[%s] <== %s [%s] %s\n", h.Name, stepLabel, badge, sr.Summary)
			}

			if sr.Err != nil && !step.IgnoreErrors {
				return runner.HostResult{
					Host:     h,
					Status:   runner.StatusFailed,
					ExitCode: sr.ExitCode,
					Stdout:   logs.String(),
					Stderr:   sr.Stderr,
					Err:      fmt.Errorf("步骤 [%s] 失败: %w", stepLabel, sr.Err),
					Duration: time.Since(start),
				}
			}
		}

		finalStatus := runner.StatusOK
		if anyChanged {
			if opts.Check {
				finalStatus = runner.StatusWouldChange
			} else {
				finalStatus = runner.StatusChanged
			}
		}
		return runner.HostResult{
			Host:     h,
			Status:   finalStatus,
			Stdout:   logs.String(),
			Summary:  fmt.Sprintf("%d steps completed", len(plan.Steps)),
			Duration: time.Since(start),
		}
	})
}

func buildHostVars(planVars map[string]any, extra map[string]string, h config.ResolvedHost) map[string]any {
	m := make(map[string]any, len(planVars)+len(extra)+1)
	for k, v := range planVars {
		m[k] = v
	}
	for k, v := range extra {
		m[k] = v
	}
	m["host"] = map[string]any{
		"name": h.Name,
		"ip":   h.Host,
		"user": h.User,
		"port": h.Port,
	}
	return m
}

func resolveLocalPath(baseDir, raw string) (string, error) {
	if filepath.IsAbs(raw) {
		return raw, nil
	}
	joined := filepath.Join(baseDir, raw)
	return filepath.Clean(joined), nil
}

func parseMode(s string) (os.FileMode, error) {
	if strings.TrimSpace(s) == "" {
		return 0, nil
	}
	v, err := strconv.ParseUint(s, 8, 32)
	if err != nil {
		return 0, fmt.Errorf("无效的文件权限 %q: %w", s, err)
	}
	return os.FileMode(v), nil
}

func runStep(ctx context.Context, client *transport.Client, baseDir string, step Step, vars map[string]any, opts RunOptions) StepResult {
	mod := step.ModuleName()
	switch mod {
	case "copy":
		src, err := RenderString(step.Copy.Src, vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		dst, err := RenderString(step.Copy.Dst, vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		localPath, err := resolveLocalPath(baseDir, src)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		mode, err := parseMode(step.Copy.Mode)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		tOpts := transport.TransferOptions{
			Method:    transport.TransferMethod(step.Copy.Method),
			Overwrite: !step.Copy.Backup,
			Backup:    step.Copy.Backup,
			Mode:      mode,
			CheckOnly: opts.Check,
		}
		res, err := client.Push(ctx, localPath, dst, tOpts)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		st := runner.StatusOK
		if res.Changed {
			if opts.Check {
				st = runner.StatusWouldChange
			} else {
				st = runner.StatusChanged
			}
		}
		return StepResult{Module: mod, Status: st, Changed: res.Changed, Summary: res.Summary}

	case "template":
		src, err := RenderString(step.Template.Src, vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		dst, err := RenderString(step.Template.Dst, vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		localPath, err := resolveLocalPath(baseDir, src)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		rawTmpl, err := os.ReadFile(localPath)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		rendered, err := RenderString(string(rawTmpl), vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		tmpFile, err := os.CreateTemp("", "fleet-tmpl-*")
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		tmpPath := tmpFile.Name()
		defer os.Remove(tmpPath)
		if _, err := tmpFile.WriteString(rendered); err != nil {
			_ = tmpFile.Close()
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		_ = tmpFile.Close()

		var diffText string
		if opts.Diff {
			if cur, cerr := client.Exec(ctx, "cat "+shellquote.Quote(dst)); cerr == nil && cur.ExitCode == 0 {
				diffText = simpleLineDiff(dst, cur.Stdout, rendered)
			} else {
				diffText = simpleLineDiff(dst, "", rendered)
			}
		}

		mode, err := parseMode(step.Template.Mode)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		res, err := client.Push(ctx, tmpPath, dst, transport.TransferOptions{
			Method:    transport.MethodSFTP,
			Overwrite: !step.Template.Backup,
			Backup:    step.Template.Backup,
			Mode:      mode,
			CheckOnly: opts.Check,
		})
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		st := runner.StatusOK
		if res.Changed {
			if opts.Check {
				st = runner.StatusWouldChange
			} else {
				st = runner.StatusChanged
			}
		}
		return StepResult{Module: mod, Status: st, Changed: res.Changed, Diff: diffText, Summary: res.Summary}

	case "file":
		p, err := RenderString(step.File.Path, vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		if err := transport.ValidateRemotePath(p); err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		if opts.Check {
			return StepResult{Module: mod, Status: runner.StatusWouldChange, Changed: true, Summary: fmt.Sprintf("would ensure %s (%s)", p, step.File.State)}
		}
		var cmd string
		qp := shellquote.Quote(p)
		switch step.File.State {
		case "directory", "dir", "":
			cmd = "mkdir -p " + qp
		case "file", "touch":
			cmd = fmt.Sprintf("mkdir -p $(dirname %s) && touch %s", qp, qp)
		case "absent":
			cmd = "rm -rf " + qp
		default:
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: fmt.Errorf("未知的 file.state: %s", step.File.State)}
		}
		if step.File.Mode != "" && step.File.State != "absent" {
			cmd += " && chmod " + shellquote.Quote(step.File.Mode) + " " + qp
		}
		return execRemoteStep(ctx, client, mod, cmd, step.Sudo, opts)

	case "command", "shell":
		rawCmd := step.Command
		if mod == "shell" {
			rawCmd = step.Shell
		}
		cmd, err := RenderString(rawCmd, vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		if opts.Check && !step.CheckSafe {
			return StepResult{Module: mod, Status: runner.StatusSkipped, Summary: "skipped in --check mode"}
		}
		return execRemoteStep(ctx, client, mod, cmd, step.Sudo, opts)

	case "service":
		svcName, err := RenderString(step.Service.Name, vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		if opts.Check {
			return StepResult{Module: mod, Status: runner.StatusWouldChange, Changed: true, Summary: fmt.Sprintf("would set service %s -> %s", svcName, step.Service.State)}
		}
		actionMap := map[string]string{
			"started":   "start",
			"stopped":   "stop",
			"restarted": "restart",
			"reloaded":  "reload",
		}
		act, ok := actionMap[step.Service.State]
		if !ok {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: fmt.Errorf("无效的 service.state: %s", step.Service.State)}
		}
		cmd := fmt.Sprintf("systemctl %s %s", act, shellquote.Quote(svcName))
		if step.Service.Enabled != nil {
			if *step.Service.Enabled {
				cmd += " && systemctl enable " + shellquote.Quote(svcName)
			} else {
				cmd += " && systemctl disable " + shellquote.Quote(svcName)
			}
		}
		return execRemoteStep(ctx, client, mod, cmd, step.Sudo, opts)

	case "wait_for":
		timeout := 30 * time.Second
		if step.WaitFor.Timeout != "" {
			if d, err := time.ParseDuration(step.WaitFor.Timeout); err == nil && d > 0 {
				timeout = d
			}
		}
		if opts.Check {
			return StepResult{Module: mod, Status: runner.StatusOK, Summary: "skipped in --check mode"}
		}
		deadline := time.Now().Add(timeout)
		host := step.WaitFor.Host
		if host == "" {
			host = "127.0.0.1"
		}
		var checkCmd string
		if step.WaitFor.Port > 0 {
			checkCmd = fmt.Sprintf("bash -c 'exec 3<>/dev/tcp/%s/%d' 2>/dev/null || nc -z %s %d 2>/dev/null", host, step.WaitFor.Port, host, step.WaitFor.Port)
		} else if step.WaitFor.Path != "" {
			p, _ := RenderString(step.WaitFor.Path, vars)
			checkCmd = "test -e " + shellquote.Quote(p)
		} else {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: fmt.Errorf("wait_for 需要指定 port 或 path")}
		}
		for {
			res, err := client.Exec(ctx, checkCmd)
			if err == nil && res.ExitCode == 0 {
				return StepResult{Module: mod, Status: runner.StatusOK, Summary: "ready"}
			}
			if time.Now().After(deadline) {
				return StepResult{Module: mod, Status: runner.StatusFailed, Err: fmt.Errorf("等待超时 (%s)", timeout)}
			}
			select {
			case <-ctx.Done():
				return StepResult{Module: mod, Status: runner.StatusSkipped, Err: ctx.Err()}
			case <-time.After(1 * time.Second):
			}
		}

	case "unarchive":
		src, err := RenderString(step.Unarchive.Src, vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		dst, err := RenderString(step.Unarchive.Dst, vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		if err := transport.ValidateRemotePath(dst); err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		if opts.Check {
			return StepResult{Module: mod, Status: runner.StatusWouldChange, Changed: true, Summary: fmt.Sprintf("would unarchive %s -> %s", src, dst)}
		}
		localPath, err := resolveLocalPath(baseDir, src)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		remoteTmp := fmt.Sprintf("/tmp/.fleet-archive-%d-%s", time.Now().UnixNano(), filepath.Base(localPath))
		if _, err := client.Push(ctx, localPath, remoteTmp, transport.TransferOptions{Method: transport.MethodSFTP, Overwrite: true}); err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		var extractCmd string
		lower := strings.ToLower(localPath)
		if strings.HasSuffix(lower, ".zip") {
			extractCmd = fmt.Sprintf("mkdir -p %s && unzip -o %s -d %s && rm -f %s", shellquote.Quote(dst), shellquote.Quote(remoteTmp), shellquote.Quote(dst), shellquote.Quote(remoteTmp))
		} else {
			extractCmd = fmt.Sprintf("mkdir -p %s && tar -xf %s -C %s && rm -f %s", shellquote.Quote(dst), shellquote.Quote(remoteTmp), shellquote.Quote(dst), shellquote.Quote(remoteTmp))
		}
		return execRemoteStep(ctx, client, mod, extractCmd, step.Sudo, opts)

	case "fetch":
		src, err := RenderString(step.Fetch.Src, vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		dst, err := RenderString(step.Fetch.Dst, vars)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		if opts.Check {
			return StepResult{Module: mod, Status: runner.StatusOK, Summary: fmt.Sprintf("would fetch %s -> %s", src, dst)}
		}
		localDst, err := resolveLocalPath(baseDir, dst)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		res, err := client.Pull(ctx, src, localDst, transport.TransferOptions{Overwrite: true})
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		return StepResult{Module: mod, Status: runner.StatusChanged, Changed: res.Changed, Summary: res.Summary}

	case "sleep":
		if opts.Check {
			return StepResult{Module: mod, Status: runner.StatusOK, Summary: "skipped in --check mode"}
		}
		d, err := time.ParseDuration(step.Sleep)
		if err != nil {
			return StepResult{Module: mod, Status: runner.StatusFailed, Err: err}
		}
		select {
		case <-ctx.Done():
			return StepResult{Module: mod, Status: runner.StatusSkipped, Err: ctx.Err()}
		case <-time.After(d):
			return StepResult{Module: mod, Status: runner.StatusOK, Summary: fmt.Sprintf("slept %s", d)}
		}
	}
	return StepResult{Module: mod, Status: runner.StatusFailed, Err: fmt.Errorf("不支持的模块: %s", mod)}
}

func execRemoteStep(ctx context.Context, client *transport.Client, mod, cmd string, useSudo bool, opts RunOptions) StepResult {
	finalCmd := cmd
	var stdin io.Reader
	if useSudo {
		if pw := os.Getenv("FLEET_SUDO_PASSWORD"); pw != "" {
			finalCmd = "sudo -S -p '' sh -c " + shellquote.Quote(cmd)
			stdin = strings.NewReader(pw + "\n")
		} else {
			finalCmd = "sudo -n sh -c " + shellquote.Quote(cmd)
		}
	}

	var (
		res *transport.ExecResult
		err error
	)
	if opts.Stream && opts.Out != nil && stdin == nil {
		res, err = client.ExecStream(ctx, finalCmd, opts.Out, opts.Out)
	} else {
		res, err = client.ExecWithInput(ctx, finalCmd, stdin)
	}
	if err != nil {
		code := 1
		var stdout, stderr string
		if res != nil {
			code = res.ExitCode
			stdout = res.Stdout
			stderr = res.Stderr
		}
		return StepResult{
			Module:   mod,
			Status:   runner.StatusFailed,
			ExitCode: code,
			Stdout:   stdout,
			Stderr:   stderr,
			Err:      err,
			Summary:  fmt.Sprintf("exit %d", code),
		}
	}
	st := runner.StatusChanged
	if opts.Check {
		st = runner.StatusOK
	}
	return StepResult{
		Module:   mod,
		Status:   st,
		Changed:  !opts.Check,
		ExitCode: res.ExitCode,
		Stdout:   res.Stdout,
		Stderr:   res.Stderr,
		Summary:  "done",
	}
}

func simpleLineDiff(name, oldText, newText string) string {
	if oldText == newText {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "    --- %s (remote)\n    +++ %s (rendered)\n", name, name)
	oldLines := strings.Split(oldText, "\n")
	newLines := strings.Split(newText, "\n")
	maxLen := len(oldLines)
	if len(newLines) > maxLen {
		maxLen = len(newLines)
	}
	shown := 0
	for i := 0; i < maxLen && shown < 40; i++ {
		var o, n string
		if i < len(oldLines) {
			o = oldLines[i]
		}
		if i < len(newLines) {
			n = newLines[i]
		}
		if o != n {
			if i < len(oldLines) && oldText != "" {
				fmt.Fprintf(&b, "    - %s\n", o)
				shown++
			}
			if i < len(newLines) {
				fmt.Fprintf(&b, "    + %s\n", n)
				shown++
			}
		}
	}
	return b.String()
}
