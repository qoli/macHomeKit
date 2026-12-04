package main

import (
	"context"
	"flag"
	"fmt"
	runtime "macHomeKit/internal/runtime"
	"macHomeKit/internal/web"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: macHomeKit setup|serve [--data PATH]; macHomeKit devices|adapters <command>")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	if os.Args[1] == "adapters" {
		err = adapterCommand(ctx, os.Args[2:], os.Stdout, os.Stderr)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Args[1] == "devices" {
		err = deviceCommand(ctx, os.Args[2:], os.Stdout)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	dir := fs.String("data", runtime.DefaultDir(), "Persistent application data")
	fs.Parse(os.Args[2:])
	switch os.Args[1] {
	case "setup":
		err = runtime.Setup(ctx, *dir, os.Stdout)
	case "serve":
		err = web.Serve(ctx, *dir)
	default:
		err = fmt.Errorf("unknown command %s", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
