package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/fanhuadesenlinnn/fleet/internal/cli"
	"github.com/fanhuadesenlinnn/fleet/internal/i18n"
	"github.com/fanhuadesenlinnn/fleet/internal/runner"
	"github.com/fanhuadesenlinnn/fleet/internal/ui"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app := cli.NewApp()
	root := cli.NewRootCmd(app)

	if err := root.ExecuteContext(ctx); err != nil {
		var exitErr *cli.ExitError
		if errors.As(err, &exitErr) {
			if exitErr.Err != nil {
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red(i18n.T("app.error_prefix")), exitErr.Err)
			}
			os.Exit(exitErr.Code)
		}
		if errors.Is(err, context.Canceled) {
			os.Exit(runner.ExitInterrupted)
		}
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red(i18n.T("app.error_prefix")), err)
		os.Exit(runner.ExitFailed)
	}
}
