package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Yui100901/veyops/internal/apptransfer"
	"github.com/Yui100901/veyops/internal/backup"
	"github.com/Yui100901/veyops/internal/bootstrap"
	"github.com/Yui100901/veyops/internal/control"
	"github.com/Yui100901/veyops/internal/flowjoin"
	"github.com/Yui100901/veyops/internal/flowruntime"
	"github.com/Yui100901/veyops/internal/graphwebhook"
	"github.com/Yui100901/veyops/internal/imagebuild"
	"github.com/Yui100901/veyops/internal/pgarchive"
	"github.com/Yui100901/veyops/internal/targetgit"
	"github.com/Yui100901/veyops/internal/workspace"
	"github.com/Yui100901/veyops/internal/workspaceexec"
)

func run(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "modules" {
		return moduleCommand(args[1:], os.Stdout)
	}
	if (len(args) == 4 || len(args) == 5) && (args[0] == "activate-release" || args[0] == "verify-release") {
		var expected *string
		if len(args) == 5 {
			expected = &args[4]
		}
		return switchRelease(ctx, args[0], args[1], args[2], args[3], expected)
	}
	if len(args) == 2 && args[0] == "import-dm-media" {
		dir, err := os.Getwd()
		if err != nil {
			return err
		}
		return control.ImportMedia(ctx, dir, args[1], os.Stdin)
	}
	if len(args) == 5 && args[0] == "graph-cron" {
		return graphCronSlots(args[1:], os.Stdout)
	}
	if len(args) == 1 && args[0] == "verify-graph-webhook" {
		return graphwebhook.Verify(os.Stdin, os.Stdout, time.Now())
	}
	if len(args) == 2 && args[0] == "release-worker" {
		return runReleaseWorker(ctx, args[1], os.Stdin, os.Stdout)
	}
	if len(args) >= 3 && args[0] == "directory-digest" && (args[1] == "strict" || args[1] == "export") {
		result, e := workspace.Directory(ctx, args[2], args[1] == "export", args[3:])
		if e != nil {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	}
	if len(args) > 0 && args[0] == "checkout" {
		return checkout(ctx, args[1:])
	}
	if len(args) == 3 && args[0] == "backup" {
		c, e := backup.Environment()
		if e != nil {
			return e
		}
		var m backup.Manifest
		switch args[1] {
		case "create":
			m, e = backup.Create(ctx, c, args[2])
		case "verify":
			m, e = backup.Verify(ctx, args[2], c.Key)
		case "restore":
			m, e = backup.Restore(ctx, c, args[2])
		default:
			return fmt.Errorf("usage: veyops backup create|verify|restore DIRECTORY")
		}
		if e != nil {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(m)
	}
	if len(args) == 2 && args[0] == "serve" && args[1] == "--standalone" {
		return bootstrap.ServeStandalone(ctx)
	}
	if len(args) == 0 {
		args = []string{"serve"}
	}
	if len(args) == 1 {
		switch args[0] {
		case "workspace-command":
			return workspaceexec.Run(ctx, os.Stdin, os.Stdout)
		case "build-image":
			return imagebuild.Run(ctx, os.Stdin, os.Stdout)
		case "serve":
			return bootstrap.Serve(ctx)
		case "graph-runtime":
			return flowruntime.Serve(os.Stdin, os.Stdout)
		case "graph-join":
			return flowjoin.Serve(os.Stdin, os.Stdout)
		case "check-standalone":
			return bootstrap.CheckStandalone(ctx)
		case "migrate":
			return bootstrap.Migrate(ctx)
		case "release-journal":
			return bootstrap.ReleaseJournal(ctx, os.Stdin, os.Stdout)
		case "artifact-retention":
			return bootstrap.ArtifactRetention(ctx, os.Stdin, os.Stdout)
		case "apply-decision":
			return bootstrap.ApplyDecision(ctx, os.Stdin, os.Stdout)
		case "resolve-build-args":
			return bootstrap.BuildArgs(ctx, os.Stdin, os.Stdout)
		case "tool-receipt":
			return bootstrap.ToolReceipt(ctx, os.Stdin, os.Stdout)
		case "app-volume-copy":
			return apptransfer.Run(ctx, os.Stdin, os.Stdout)
		case "pg-archive-transfer":
			return pgarchive.Run(ctx, os.Stdin)
		case "target-git":
			return targetgit.Run(ctx, os.Stdin, os.Stdout)
		case "address-probe":
			return probeAddress(ctx)
		case "routes":
			return bootstrap.WriteRoutes(os.Stdout)
		case "version":
			fmt.Println(bootstrap.Version)
			return nil
		}
	}
	return fmt.Errorf("usage: veyops [serve [--standalone]|migrate|check-standalone|modules presets|plan|install|check|routes|version|backup create|verify|restore DIRECTORY]")
}
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	// A supervising process can hold an input pipe open for the lifetime of
	// serve. On Windows SIGTERM would bypass graceful worker/lease shutdown.
	if len(os.Args) > 1 && os.Args[1] == "serve" && os.Getenv("VEYOPS_SHUTDOWN_ON_STDIN_CLOSE") == "1" {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			cancel()
		}()
	}
	if e := run(ctx, os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
