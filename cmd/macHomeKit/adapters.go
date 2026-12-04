package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"macHomeKit/internal/adapters"
	runtime "macHomeKit/internal/runtime"
)

func adapterCommand(ctx context.Context, args []string, out, diagnostics io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: macHomeKit adapters validate|install --dir PATH [--data PATH]; adapters status|restart [--server URL] [--device ID]")
	}
	fs := flag.NewFlagSet("adapters "+args[0], flag.ContinueOnError)
	fs.SetOutput(diagnostics)
	dir := fs.String("dir", "", "Adapter package directory")
	data := fs.String("data", runtime.DefaultDir(), "Target installation data directory (local install)")
	server := fs.String("server", "http://127.0.0.1:18124", "Running macHomeKit server")
	device := fs.String("device", "", "Active Python device ID to restart")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	var value any
	switch args[0] {
	case "validate":
		if *dir == "" {
			return fmt.Errorf("--dir is required")
		}
		p, err := adapters.Check(*dir)
		if err != nil {
			return err
		}
		value = p
	case "install":
		if *dir == "" {
			return fmt.Errorf("--dir is required")
		}
		p, err := (adapters.Installer{Data: *data}).Install(ctx, *dir, diagnostics)
		if err != nil {
			return err
		}
		value = p
	case "status", "restart":
		path := "/api/v1/adapters"
		method := http.MethodGet
		if args[0] == "restart" {
			if *device == "" {
				return fmt.Errorf("--device is required for restart")
			}
			path += "/" + url.PathEscape(*device) + "/restart"
			method = http.MethodPost
		}
		request, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(*server, "/")+path, nil)
		if err != nil {
			return err
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			return err
		}
		if response.StatusCode >= 300 {
			return fmt.Errorf("macHomeKit HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(raw)))
		}
		var pretty bytes.Buffer
		if err = json.Indent(&pretty, raw, "", "  "); err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, pretty.String())
		return err
	default:
		return fmt.Errorf("unknown adapters command %q", args[0])
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
