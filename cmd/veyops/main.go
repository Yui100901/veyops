package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Yui100901/veyops/internal/bootstrap"
)

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		args = []string{"serve"}
	}
	if len(args) == 1 {
		switch args[0] {
		case "serve":
			return bootstrap.Serve(ctx)
		case "migrate":
			return bootstrap.Migrate(ctx)
		case "version":
			fmt.Println(bootstrap.Version)
			return nil
		}
	}
	return fmt.Errorf("usage: veyops [serve|migrate|version]")
}
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if e := run(ctx, os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
