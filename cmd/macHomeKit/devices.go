package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"

	"macHomeKit/internal/devices"
)

func deviceCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: macHomeKit devices list|config|profiles|schema|inventory|validate|apply [--server URL] [--dir PATH | --file PATH]")
	}
	fs := flag.NewFlagSet("devices "+args[0], flag.ContinueOnError)
	server := fs.String("server", "http://127.0.0.1:18124", "Running macHomeKit HTTP server")
	file := fs.String("file", "", "Device definition to validate or apply")
	dir := fs.String("dir", "", "Directory of per-device JSON sources to validate or apply")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	path := map[string]string{"list": "/api/v1/devices", "config": "/api/v1/configuration", "profiles": "/api/v1/profiles", "schema": "/api/v1/schema", "inventory": "/api/v1/ha/inventory", "validate": "/api/v1/configuration/validate", "apply": "/api/v1/configuration/apply"}[args[0]]
	if path == "" {
		return fmt.Errorf("unknown devices command %q", args[0])
	}
	method := http.MethodGet
	var body io.Reader
	if args[0] == "validate" || args[0] == "apply" {
		if (*file == "") == (*dir == "") {
			return fmt.Errorf("exactly one of --dir or --file is required for %s", args[0])
		}
		var definition devices.Definition
		var err error
		if *dir != "" {
			definition, err = devices.ReadDirectory(*dir)
		} else {
			definition, err = devices.ReadDefinition(*file)
		}
		if err != nil {
			return err
		}
		data, err := json.Marshal(definition)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
		method = http.MethodPost
	}
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(*server, "/")+path, body)
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode >= 300 {
		return fmt.Errorf("macHomeKit HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(data)))
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, data, "", "  "); err != nil {
		return fmt.Errorf("invalid server response: %w", err)
	}
	_, err = fmt.Fprintln(out, pretty.String())
	return err
}
